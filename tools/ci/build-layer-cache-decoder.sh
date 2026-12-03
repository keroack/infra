#!/bin/bash
# Native gap: Go does not verify the source export and toolchain archives before producing pinned client assets.
set -euo pipefail

[[ $# == 4 ]] || {
  echo 'Usage: build-layer-cache-decoder.sh PRODUCER_OID GO_ARCHIVE BUILDKIT_ARCHIVE OUTPUT_DIR' >&2
  exit 2
}
root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)"
producer="$1" go_archive="$2" source_archive="$3" output="$4"
[[ "$producer" =~ ^[0-9a-f]{40}$ && "$go_archive" == /* && "$source_archive" == /* && "$output" == /* ]]
[[ "$(uname -s):$(uname -m)" == Linux:x86_64 ]]
export GIT_NO_LAZY_FETCH=1
source_ref="$producer"
if ! git -C "$root" cat-file -e "${producer}^{commit}" 2> /dev/null; then
  source_ref=HEAD
fi
[[ "$(git -C "$root" cat-file -t "$source_ref")" == commit ]]
umask 077
mkdir -- "$output"
work="" completed=false
function cleanup() {
  [[ -z "$work" ]] || rm -rf -- "$work"
  [[ "$completed" == true ]] || rm -rf -- "$output"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
work="$(mktemp -d "${output%/*}/.decoder-build.XXXXXXXX")"
module="tools/native/layer-cache-decoder"
mkdir -- "$work/src"
git -C "$root" archive "$source_ref" -- version.txt provision/catalog.json "$module" | tar -x -C "$work/src"
if [[ "$source_ref" == "$producer" ]]; then
  project_version="$(
    cat -- "$work/src/version.txt"
    printf .
  )"
  project_version="${project_version%.}"
  project_version="${project_version%$'\n'}"
  [[ "$project_version" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$ ]]
  version="${project_version#v}+$producer"
else
  version="$(jq -er --arg producer "$producer" '
    .layer_cache_decoder
    | select(.producer == $producer)
    | .version
    | select(test("\\A(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)\\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\\.(0|[1-9][0-9]*))?[+]" + $producer + "\\z"))
  ' "$root/tools/internal/images/toolchain.json")"
fi
catalog="$work/src/provision/catalog.json"
go_pin="$(jq -ce '[.. | objects | select(.id == "go-linux-x64")] | select(length == 1) | .[0]' "$catalog")"
expected="$(jq -er .sha256 <<< "$go_pin")"
size="$(jq -er .size <<< "$go_pin")"
head -c "$((size + 1))" -- "$go_archive" > "$work/go.tar.gz"
[[ "$(wc -c < "$work/go.tar.gz")" -eq "$size" ]]
actual="$(sha256sum < "$work/go.tar.gz")"
[[ "${actual%% *}" == "$expected" ]]
tar -xzf "$work/go.tar.gz" -C "$work"
go_binary="$work/go/bin/go"
go_version="$(jq -er .version <<< "$go_pin")"
[[ "$("$go_binary" version)" == "go version go$go_version linux/amd64" ]]
cd -- "$work/src/$module"
export GOCACHE="${GOCACHE:-$work/go-cache}"
python3 prepare-vendor.py "$go_binary" "$source_archive" "$work/deps"
cmp go.mod "$work/deps/go.mod"
cmp go.sum "$work/deps/go.sum"
mv -- "$work/deps/vendor" vendor
{
  printf 'Go %s\n\n' "$go_version"
  cat -- "$work/go/LICENSE" "$work/go/PATENTS"
  printf '\n'
  cat -- "$work/deps/NOTICES.txt"
} | LC_ALL=C sed 's/[[:blank:]]*$//' > "$output/NOTICES.txt"
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  name="layer-cache-decoder-${target%/*}-${target#*/}"
  [[ "$target" != windows/* ]] || name+=.exe
  env -i PATH="$PATH" HOME="$work" GOCACHE="$GOCACHE" GOPROXY=off GOSUMDB=off \
    GOTOOLCHAIN=local GOENV=off GOWORK=off CGO_ENABLED=0 GOFLAGS=-short \
    GOOS="${target%/*}" GOARCH="${target#*/}" GOAMD64=v1 GOARM64=v8.0 \
    "$go_binary" build -p 3 -mod=vendor -trimpath -buildvcs=false \
    -ldflags="-s -w -X main.version=$version" -o "$output/$name" .
  actual="$(sha256sum < "$output/$name")"
  jq -nc --arg target "$target" --arg sha256 "${actual%% *}" \
    --argjson size "$(wc -c < "$output/$name")" '{key:$target, value:{$sha256,$size}}'
done > "$work/platforms.json"
go_mod="$(sha256sum < go.mod)" go_sum="$(sha256sum < go.sum)"
actual="$(sha256sum < "$output/NOTICES.txt")"
jq -Sn --arg producer "$producer" --arg version "$version" --arg go_version "$go_version" \
  --arg go_sha256 "$expected" --arg mod_sha256 "${go_mod%% *}" --arg sum_sha256 "${go_sum%% *}" \
  --arg notices_sha256 "${actual%% *}" --slurpfile source source.lock.json --slurpfile platforms "$work/platforms.json" \
  '{$producer,$version,go:{version:$go_version,archive_sha256:$go_sha256},
    source:($source[0] + {go_mod_sha256:$mod_sha256,go_sum_sha256:$sum_sha256}),
    $notices_sha256,platforms:($platforms|from_entries)}' > "$output/lock.json"
completed=true
