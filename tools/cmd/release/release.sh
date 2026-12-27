#!/bin/bash
# Native gap: GitHub makes a release of a tag or commit it is told, and reads no version file.
# Releases each version of $GITHUB_SHA that is newer than its component's newest tag.

set -euo pipefail

number='(0|[1-9][0-9]{0,8})'
semver="v${number}[.]${number}[.]$number(-(alpha|beta|rc)[.]$number)?"
function blob() {
  gh api -H 'Accept: application/vnd.github.raw+json' "repos/$GH_REPO/git/blobs/$1"
}
# sort -V puts a pre-release before its release only where a tilde starts it.
function newest() {
  tr - '~' | sort -V | tail -n 1 | tr '~' -
}
# Writes what the version after $1 brings, from the commits below the folder $2 where there is one.
# GitHub compares up to 250 commits, and lists 100 of a folder's a page. This many commits
# need two seconds: a text that needs ten leaves the notes empty and the others their time.
function notes() {
  local comparison near=null home="$GITHUB_SERVER_URL/$GH_REPO"
  if [[ -n "$2" ]]; then
    near="$(for page in 1 2 3; do
      gh api -X GET "repos/$GH_REPO/commits" -f "sha=$GITHUB_SHA" -f "path=$2" -f per_page=100 -f "page=$page" --jq '.[].sha' || exit
    done | jq -Rn '[inputs]')" || return
  fi
  comparison="$(gh api "repos/$GH_REPO/compare/$1...$GITHUB_SHA")" || return
  timeout 10 jq -r -f "${BASH_SOURCE[0]%/*}/notes.jq" \
    --arg previous "$1" --argjson near "$near" --arg sha "$GITHUB_SHA" --arg home "$home" \
    --arg run "$home/actions/runs/$GITHUB_RUN_ID" \
    --slurpfile files <(jq '[.tree[] | {(.path): true}] | add' <<< "$tree") <<< "$comparison"
}
failed=0
function refuse() {
  echo "::error::$1"
  failed=1
}
tree="$(gh api "repos/$GH_REPO/git/trees/$GITHUB_SHA?recursive=1")"
marker="$(jq -r '.tree[] | select(.path == ".keroack/project.toml").sha' <<< "$tree")"
components="$(blob "$marker" | yq -p toml -o json '.components // {}')"
# The root's version.txt, then the one beside each component, under the component's name. No
# component is named deliver: a tag below it asks for a delivery (Infra, docs/container-builds.md).
versions="$(jq -r --argjson components "$components" '
  if .truncated then error("GitHub listed only a part of the tree") end
  | (.tree | map({key: .path, value: .}) | from_entries) as $at
  | ["version.txt", ""], ($components | to_entries[]
    | if .key | test("\\A[a-z0-9]+(-[a-z0-9]+)*\\z") and . != "deliver" then .
      else error("no component name: \(.key)") end
    | (.value.path // "." | if $at[.].type == "blob" then sub("/?[^/]*$"; "") end) as $folder
    | ["\($folder)/version.txt", .key + "/", $folder])
  | [$at[.[0]].sha, .[1:][]] | select(.[0]) | @tsv' <<< "$tree")"
tags="$(gh api --paginate "repos/$GH_REPO/git/matching-refs/tags/" --jq '.[].ref | ltrimstr("refs/tags/")')"
while IFS=$'\t' read -r file component folder && [[ -n "$file" ]]; do
  version="$(blob "$file" |
    jq -Rrs --arg semver "$semver" 'select(test("\\A\($semver)\n?\\z")) | rtrimstr("\n")')" || version=""
  if [[ -z "$version" ]]; then
    refuse "no version could be read for ${component:-the root}"
    continue
  fi
  tag="$component$version"
  previous="$(sed -nE "\\%^$component$semver\$%p" <<< "$tags" | newest)"
  if [[ "$(printf '%s\n' "$tag" "$previous" | newest)" == "$previous" ]]; then continue; fi
  notes=""
  if [[ -n "$previous" ]]; then notes="$(notes "$previous" "$folder")" || notes=""; fi
  # GitHub takes 125000 characters, and notes cut short could leave markup open.
  if ((${#notes} > 120000)); then notes=""; fi
  flags=()
  if [[ "$version" == *-* ]]; then flags+=(--prerelease); fi
  gh release create "$tag" --target "$GITHUB_SHA" --title "$tag" --notes-file - "${flags[@]}" <<< "$notes" ||
    refuse "$tag is not released"
done <<< "$versions"
exit "$failed"
