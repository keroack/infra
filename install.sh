#!/bin/sh
# Native gap: A fresh host needs the catalog's Go and a cached engine built before provisioning can run.

set -eu

# The bound on a Go archive whose catalog entry names no size.
MAX_GO_BYTES=268435456
# Engine folders untouched this many days, other than the current engine's and Go's, go when
# another engine is built: the platform row names which (SWEPT_ENGINES). Linux's systemd-tmpfiles
# ages engine builds file by file and leaves an extracted Go, which works only whole, to this.
STALE_DAYS=14

CHECKOUT=""
FILE_BACKED=0
SCRIPT_DIR=""
PLATFORM=""
GO_OS=""
GO_ARCH=""
EXE=""
LAUNCHER_KIND=""
SWEPT_ENGINES=""
WORKDIR=""
ACTIVE_PRODUCER_PID=""
ACTIVE_CONSUMER_PID=""
ACTIVE_LOCK=""
ACTIVE_STAGED=""
GO_URL=""
GO_SHA256=""
GO_SIZE=""
GO_ARCHIVE=""
GO_ARCHIVE_PATH=""
ENGINE=""

fail() {
  printf 'error: %s\n' "$1" >&2
  exit 1
}

cleanup() {
  status=$?
  trap - EXIT HUP INT TERM
  if [ -n "$ACTIVE_PRODUCER_PID" ]; then
    kill "$ACTIVE_PRODUCER_PID" 2> /dev/null || true
    wait "$ACTIVE_PRODUCER_PID" 2> /dev/null || true
    ACTIVE_PRODUCER_PID=""
  fi
  if [ -n "$ACTIVE_CONSUMER_PID" ]; then
    kill "$ACTIVE_CONSUMER_PID" 2> /dev/null || true
    wait "$ACTIVE_CONSUMER_PID" 2> /dev/null || true
    ACTIVE_CONSUMER_PID=""
  fi
  if [ -n "$ACTIVE_LOCK" ]; then
    rm -rf -- "$ACTIVE_LOCK"
    ACTIVE_LOCK=""
  fi
  if [ -n "$ACTIVE_STAGED" ]; then
    rm -rf -- "$ACTIVE_STAGED"
    ACTIVE_STAGED=""
  fi
  if [ -n "$WORKDIR" ]; then
    rm -rf -- "$WORKDIR"
    WORKDIR=""
  fi
  exit "$status"
}

stop_active_producer() {
  if [ -n "$ACTIVE_PRODUCER_PID" ]; then
    kill "$ACTIVE_PRODUCER_PID" 2> /dev/null || true
    wait "$ACTIVE_PRODUCER_PID" 2> /dev/null || true
    ACTIVE_PRODUCER_PID=""
  fi
}

usage() {
  printf '%s\n' \
    "Package provisioning trampoline" \
    "" \
    "Builds the checkout's engine with the catalog's Go on first use, then runs it." \
    "" \
    "Usage: install.sh [--checkout PATH]" \
    "                  install|verify|plan [--capability NAME... | PACKAGE [VERSION] | all]" \
    "                                      [--root INSTALL_UNIT=ABSOLUTE_PATH]..." \
    "                                      [--package-execution host|ci] (host by default)" \
    "                  install: --elevation ask|never|allow; plan: --format human|json" \
    "                  env [--format json|nul] [--cache] [--package-execution host|ci]" \
    "                  config|cache ... (config help)" \
    "                  lock [--wait SECONDS] ABSOLUTE_PATH -- COMMAND [ARGUMENT]..." \
    "                  confine [--network off] -- COMMAND [ARGUMENT]..." \
    "                  hook HARNESS --root PROJECT_ROOT (an event on standard input)" \
    "                  project|act ... (project help, act help)" \
    "                  catalog outdated (each recorded version against its upstream's newest)" \
    "                  engine-path (the engine's path, built first when absent)" \
    "                  engine-info (NUL tag/value pairs: engine, key, platform, go, repeated relative input)"
}

is_help() {
  [ "$1" = help ] || [ "$1" = -h ] || [ "$1" = --help ]
}

require_option_value() {
  option=$1
  value=$2
  if [ -z "$value" ]; then
    fail "$option requires a value"
  fi
  case $value in
    --*) fail "$option requires a value" ;;
  esac
}

path_is_absolute() {
  case $1 in
    /*) return 0 ;;
    [A-Za-z]:[\\/]*) return 0 ;;
    *) return 1 ;;
  esac
}

normalize_path() (
  path=$1
  if [ "$LAUNCHER_KIND" != git-bash ]; then
    printf '%s\n' "$path"
    return
  fi
  case $path in
    *[[:cntrl:]]*) fail "path contains an unsafe component: $path" ;;
    \\\\* | //*) ;;
    \\* | /\\*) fail "path must be absolute: $path" ;;
  esac
  path=$(printf '%s' "$path" | tr '\134' '/')
  path_is_absolute "$path" || fail "path must be absolute: $path"
  case $path in
    [A-Za-z]:/*) rest=${path#??/} ;;
    //*)
      rest=${path#//}
      case $rest in
        */?*) ;;
        *) fail "UNC path must name an absolute server/share: $path" ;;
      esac
      ;;
    *) rest=${path#/} ;;
  esac
  case /$rest/ in
    //) ;;
    *//* | */./* | */../*) fail "path contains an unsafe component: $path" ;;
  esac
  case $rest/ in
    *[:\*\?\"\<\>\|[:cntrl:]]* | *./* | *' '/*) fail "path contains an unsafe component: $path" ;;
  esac
  path=$(cygpath -u "$path") || fail "could not normalize path: $path"
  [ "$path" = / ] || path=${path%/}
  printf '%s\n' "$path"
)

require_physical_ancestors() (
  path=$1
  if ! path_is_absolute "$path"; then
    fail "path must be absolute: $path"
  fi
  rest=${path#/}
  current=""
  case $LAUNCHER_KIND:$path in
    git-bash://*)
      rest=${path#//}
      server=${rest%%/*}
      rest=${rest#*/}
      share=${rest%%/*}
      current="//$server/$share"
      if [ "$share" = "$rest" ]; then rest=""; else rest=${rest#*/}; fi
      ;;
  esac
  while [ -n "$rest" ]; do
    component=${rest%%/*}
    if [ "$component" = "$rest" ]; then
      rest=""
    else
      rest=${rest#*/}
    fi
    if [ -z "$component" ] || [ "$component" = "." ] || [ "$component" = ".." ]; then
      fail "path contains an unsafe component: $path"
    fi
    current="$current/$component"
    if [ -L "$current" ]; then
      fail "path contains a symbolic link: $current"
    fi
  done
  if [ "$LAUNCHER_KIND" = git-bash ]; then
    # -L does not expose every Windows reparse point (including some junctions).
    # shellcheck disable=SC2016
    KEROACK_INSTALL_PATH=$(native_path "$path") powershell.exe -NoProfile -NonInteractive -Command '
      $ErrorActionPreference = "Stop"
      $path = $env:KEROACK_INSTALL_PATH
      while (-not [string]::IsNullOrEmpty($path)) {
        try {
          if (([IO.File]::GetAttributes($path) -band [IO.FileAttributes]::ReparsePoint) -ne 0) { exit 1 }
        } catch [IO.FileNotFoundException] {
        } catch [IO.DirectoryNotFoundException] {
        }
        $path = [IO.Path]::GetDirectoryName($path)
      }
    ' || fail "path contains a reparse point or inaccessible ancestor: $path"
  fi
)

require_physical_regular_file() {
  path=$1
  label=$2
  if ! path_is_absolute "$path"; then
    fail "$label must be absolute: $path"
  fi
  require_physical_ancestors "$path"
  if [ ! -f "$path" ] || [ -L "$path" ]; then
    fail "$label must be a physical regular file: $path"
  fi
}

require_physical_directory() {
  path=$1
  label=$2
  if ! path_is_absolute "$path"; then
    fail "$label must be absolute: $path"
  fi
  require_physical_ancestors "$path"
  if [ ! -d "$path" ] || [ -L "$path" ]; then
    fail "$label must be a physical directory: $path"
  fi
}

detect_file_backed() {
  self=$0
  if [ "$LAUNCHER_KIND" = git-bash ]; then
    case $self in
      /* | \\\\* | [A-Za-z]:[\\/]*) ;;
      *) self="$PWD/${self#./}" ;;
    esac
    self=$(normalize_path "$self")
  fi
  base=$(basename "$self")
  if [ "$base" != install.sh ]; then
    FILE_BACKED=0
    SCRIPT_DIR=""
    return
  fi
  if [ -L "$self" ] || [ ! -f "$self" ]; then
    fail "install trampoline must be a physical regular file: $self"
  fi
  if [ "$LAUNCHER_KIND" = git-bash ]; then require_physical_ancestors "$self"; fi
  dir=$(dirname "$self")
  SCRIPT_DIR=$(CDPATH='' cd -- "$dir" && pwd) || fail "trampoline directory is unavailable"
  resolved="$SCRIPT_DIR/$base"
  require_physical_regular_file "$resolved" "install trampoline"
  FILE_BACKED=1
}

detect_host() {
  operating_system=$(command -p uname -s)
  architecture=$(command -p uname -m)
  case $operating_system in
    Darwin)
      if [ "$(/usr/sbin/sysctl -n hw.optional.arm64 2> /dev/null)" = 1 ]; then architecture=arm64; fi
      ;;
    MINGW* | MSYS* | CYGWIN*)
      # ShellCheck must leave PowerShell expressions for PowerShell to expand.
      # shellcheck disable=SC2016
      native_facts=$(powershell.exe -NoProfile -NonInteractive -Command '
        $ErrorActionPreference = "Stop"
        [Console]::OutputEncoding = New-Object Text.UTF8Encoding $false
        Add-Type -MemberDefinition "[DllImport(`"kernel32.dll`")] public static extern bool IsWow64Process2(IntPtr process, out ushort current, out ushort native);" -Name NativeArchitecture -Namespace KeroackInstall
        [uint16] $currentMachine = 0; [uint16] $nativeMachine = 0
        $process = [Diagnostics.Process]::GetCurrentProcess()
        try {
          if (-not [KeroackInstall.NativeArchitecture]::IsWow64Process2($process.Handle, [ref] $currentMachine, [ref] $nativeMachine)) { exit 1 }
          [Console]::WriteLine($nativeMachine)
          [Console]::Write([Environment]::GetFolderPath("LocalApplicationData"))
        } finally { $process.Dispose() }
      ') || fail 'native Windows facts could not be determined'
      native_facts=$(printf '%s' "$native_facts" | tr -d '\r')
      native_machine=${native_facts%%
*}
      WINDOWS_LOCAL_APP_DATA=${native_facts#*
}
      [ "$WINDOWS_LOCAL_APP_DATA" != "$native_facts" ] && [ -n "$WINDOWS_LOCAL_APP_DATA" ] ||
        fail 'Windows LocalApplicationData could not be determined'
      case $native_machine in
        34404) architecture=x86_64 ;;
        43620) architecture=arm64 ;;
        *) fail "unsupported native Windows architecture: $native_machine" ;;
      esac
      ;;
  esac
  case $operating_system:$architecture in
    Linux:x86_64 | Linux:amd64) set -- linux-x64 linux amd64 "" sh 'go-*' ;;
    Linux:arm64 | Linux:aarch64) set -- linux-arm64 linux arm64 "" sh 'go-*' ;;
    Darwin:x86_64 | Darwin:amd64) set -- macos-x64 darwin amd64 "" sh '*' ;;
    Darwin:arm64 | Darwin:aarch64) set -- macos-arm64 darwin arm64 "" sh '*' ;;
    MINGW*:x86_64 | MSYS*:x86_64 | CYGWIN*:x86_64) set -- windows-x64 windows amd64 .exe git-bash '*' ;;
    MINGW*:aarch64 | MSYS*:aarch64 | CYGWIN*:aarch64 | MINGW*:arm64 | MSYS*:arm64 | CYGWIN*:arm64)
      set -- windows-arm64 windows arm64 .exe git-bash '*'
      ;;
    *) fail "unsupported trampoline platform: $operating_system/$architecture" ;;
  esac
  PLATFORM=$1
  GO_OS=$2
  GO_ARCH=$3
  EXE=$4
  LAUNCHER_KIND=$5
  SWEPT_ENGINES=$6
}

sha256_of_stdin() {
  if command -v sha256sum > /dev/null 2>&1; then
    sha256sum | awk '{print $1}'
    return
  fi
  if command -v shasum > /dev/null 2>&1; then
    shasum -a 256 | awk '{print $1}'
    return
  fi
  fail "sha256sum or shasum is required"
}

hex_digest() {
  sha256_of_stdin < "$1"
}

is_sha256() {
  digest=$1
  [ ${#digest} -eq 64 ] || return 1
  case $digest in
    *[!0123456789abcdef]*) return 1 ;;
  esac
}

# A path as the native Windows engine and Go read it; the same path elsewhere.
native_path() {
  if [ "$LAUNCHER_KIND" = git-bash ]; then
    cygpath -w "$1"
  else
    printf '%s\n' "$1"
  fi
}

download_https() {
  url=$1
  dest=$2
  maximum=$3
  label=$4
  fifo="$dest.pipe"
  limit=$((maximum + 1))
  mkfifo "$fifo" || fail "could not create a bounded download pipe"
  if command -v curl > /dev/null 2>&1; then
    curl --disable --fail --location --silent --show-error --proto '=https' \
      --proto-redir '=https' --connect-timeout 30 --max-time 600 "$url" > "$fifo" &
  elif command -v wget > /dev/null 2>&1; then
    wget --no-config --https-only --timeout=60 --tries=1 --quiet \
      --output-document=- "$url" > "$fifo" &
  else
    rm -f -- "$fifo"
    fail "curl or wget is required to download $label"
  fi
  ACTIVE_PRODUCER_PID=$!
  head -c "$limit" < "$fifo" > "$dest" &
  ACTIVE_CONSUMER_PID=$!
  if wait "$ACTIVE_CONSUMER_PID"; then
    consumer_status=0
  else
    consumer_status=$?
  fi
  ACTIVE_CONSUMER_PID=""
  if [ "$consumer_status" -ne 0 ]; then
    stop_active_producer
    rm -f -- "$fifo"
    fail "$label download could not be bounded"
  fi
  size=$(wc -c < "$dest")
  size=$(printf '%s' "$size" | tr -d ' [:space:]')
  if [ -n "$size" ] && [ "$size" -gt "$maximum" ]; then
    stop_active_producer
    rm -f -- "$fifo"
    fail "$label download size is outside the allowed bound"
  fi
  if wait "$ACTIVE_PRODUCER_PID"; then
    producer_status=0
  else
    producer_status=$?
  fi
  ACTIVE_PRODUCER_PID=""
  rm -f -- "$fifo"
  if [ "$producer_status" -ne 0 ]; then
    fail "could not download: $url"
  fi
  if [ -z "$size" ] || [ "$size" -le 0 ]; then
    fail "$label download size is outside the allowed bound"
  fi
}

start_workdir() {
  [ -z "$WORKDIR" ] || return 0
  temporary_root=$(CDPATH='' cd -- "${TMPDIR:-/tmp}" && pwd -P) || fail "temporary directory is unavailable"
  WORKDIR=$(mktemp -d "$temporary_root/keroack-provision.XXXXXX") || fail "could not create a temporary directory"
  trap cleanup EXIT
  trap 'exit 129' HUP
  trap 'exit 130' INT
  trap 'exit 143' TERM
}

# The catalog's Go for this platform: its URL, SHA-256, size and archive format. The catalog is
# generated with one field per line, which awk reads without a JSON parser.
read_catalog_go() {
  catalog="$1/provision/catalog.json"
  require_physical_regular_file "$catalog" "provision catalog"
  fields=$(awk -v id="go-$PLATFORM" '
    index($0, "\"id\": \"" id "\"") { found = 1; next }
    found && /^[[:space:]]*}/ { exit }
    found {
      line = $0
      sub(/^[[:space:]]*"/, "", line)
      key = line
      sub(/".*/, "", key)
      value = line
      sub(/^[^:]*:[[:space:]]*/, "", value)
      sub(/,[[:space:]]*$/, "", value)
      gsub(/"/, "", value)
      if (key == "url" || key == "sha256" || key == "size" || key == "archive") print key, value
    }' "$catalog")
  [ -n "$fields" ] || fail "the catalog names no go-$PLATFORM to build the engine with"
  while read -r key value; do
    case $key in
      url) GO_URL=$value ;;
      sha256) GO_SHA256=$value ;;
      size) GO_SIZE=$value ;;
      archive) GO_ARCHIVE=$value ;;
    esac
  done << EOF
$fields
EOF
  case $GO_URL in
    https://*) ;;
    *) fail "go-$PLATFORM's URL must be https: $GO_URL" ;;
  esac
  is_sha256 "$GO_SHA256" || fail "go-$PLATFORM's SHA-256 is invalid"
  case $GO_SIZE in
    null | "") GO_SIZE=$MAX_GO_BYTES ;;
    *[!0123456789]*) fail "go-$PLATFORM's size is invalid: $GO_SIZE" ;;
  esac
  case $GO_ARCHIVE in
    tar-gz | zip) ;;
    *) fail "go-$PLATFORM's archive format is unsupported: $GO_ARCHIVE" ;;
  esac
}

# The engine's inputs (sources without tests, embedded files, go.mod, go.sum) by relative
# path and content: the one input selection its key and its provenance query both read.
# Callers capture its output by command substitution, so its checks fail the trampoline.
engine_input_records() {
  root=$1
  for input in provision/cmd provision/internal go.mod go.sum; do
    [ -e "$root/$input" ] || fail "the checkout lacks the engine's $input: $root"
  done
  records=$(
    cd "$root" || exit 1
    if command -v sha256sum > /dev/null 2>&1; then
      find provision/cmd provision/internal go.mod go.sum -type f ! -name '*_test.go' ! -path '*/testdata/*' \
        -exec sha256sum {} +
    else
      find provision/cmd provision/internal go.mod go.sum -type f ! -name '*_test.go' ! -path '*/testdata/*' \
        -exec shasum -a 256 {} +
    fi
  ) || fail "could not read engine inputs: $root"
  printf '%s\n' "$records" | LC_ALL=C sort -k 2
}

# The engine's identity: its input records, with the toolchain and platform that build it.
engine_key() {
  root=$1
  records=$(engine_input_records "$root")
  {
    printf 'platform %s\ngo %s\n' "$PLATFORM" "$GO_SHA256"
    [ -z "$records" ] || printf '%s\n' "$records"
  } | sha256_of_stdin
}

# The resolved engine's provenance as NUL-delimited tagged records: its path, cache key,
# platform, toolchain artifact and each checkout-relative input, so image recipes and
# qualification consume the exact identity without eval or another parser. Like engine-path,
# it builds the engine when absent and never runs it.
engine_info() {
  root=$1
  records=$(engine_input_records "$root")
  printf 'engine\0%s\0key\0%s\0platform\0%s\0go\0%s\0' \
    "$ENGINE" "$ENGINE_KEY" "$PLATFORM" "$GO_SHA256"
  # Checksum tools prefix escaped records with a backslash and escape backslash/newline.
  printf '%s\n' "$records" | while IFS= read -r record; do
    path=${record#* ?}
    case $record in
      \\*) printf 'input\0%b\0' "$path" ;;
      *) printf 'input\0%s\0' "$path" ;;
    esac
  done
}

# Go extraction keeps this job's verified private copy; a corrupt regular cache entry downloads once.
# It runs in the trampoline's own shell, whose traps stop a download.
obtain_go_archive() {
  downloads=$1
  archive="$downloads/go-$PLATFORM-$GO_SHA256"
  start_workdir
  staged="$WORKDIR/go-archive"
  GO_ARCHIVE_PATH=$staged
  if [ -e "$archive" ] || [ -L "$archive" ]; then
    require_physical_regular_file "$archive" "cached Go archive"
    head -c "$GO_SIZE" < "$archive" > "$staged"
    if [ "$(hex_digest "$staged")" = "$GO_SHA256" ]; then return; fi
    printf 'cached Go archive failed SHA-256 verification: %s; downloading once\n' "$archive" >&2
  fi
  download_https "$GO_URL" "$staged" "$GO_SIZE" "the Go archive"
  [ "$(hex_digest "$staged")" = "$GO_SHA256" ] || fail "downloaded Go archive failed SHA-256 verification: $GO_URL"
  mkdir -p "$downloads"
  require_physical_directory "$downloads" "download cache"
  cp "$staged" "$WORKDIR/go-archive-publish" || fail "could not stage the Go archive"
  mv -f "$WORKDIR/go-archive-publish" "$archive.keroack-$$" || fail "could not stage the Go archive"
  mv -f "$archive.keroack-$$" "$archive"
}

extract_go() {
  archive=$1
  toolchain=$2
  [ ! -x "$toolchain/go/bin/go$EXE" ] || return 0
  start_workdir
  unpacked="$WORKDIR/go-toolchain"
  mkdir -p "$unpacked"
  case $GO_ARCHIVE in
    tar-gz) tar -xzf "$archive" -C "$unpacked" ;;
    zip)
      command -v unzip > /dev/null 2>&1 || fail "unzip is required from full Git for Windows to extract the Go archive"
      unzip -q "$archive" -d "$unpacked" >&2 ||
        fail "could not extract the Go archive"
      ;;
  esac
  [ -f "$unpacked/go/bin/go$EXE" ] && [ -x "$unpacked/go/bin/go$EXE" ] && [ ! -L "$unpacked/go/bin/go$EXE" ] ||
    fail "the Go archive holds no go/bin/go$EXE"
  mkdir -p "$(dirname "$toolchain")"
  staged="$toolchain.keroack-$$"
  rm -rf -- "$staged"
  ACTIVE_STAGED=$staged
  mv "$unpacked" "$staged"
  lock="$toolchain.lock"
  lock_held=0
  tries=0
  while [ ! -x "$toolchain/go/bin/go$EXE" ]; do
    if mkdir "$lock" 2> /dev/null; then
      lock_held=1
      ACTIVE_LOCK=$lock
      break
    fi
    tries=$((tries + 1))
    [ "$tries" -lt 50 ] || break
    if command -v sleep > /dev/null 2>&1; then sleep 0.1 2> /dev/null || sleep 1; fi
  done
  if [ "$lock_held" -eq 1 ]; then
    if [ ! -e "$toolchain" ] && [ ! -L "$toolchain" ]; then
      mv "$staged" "$toolchain" 2> /dev/null || true
    fi
    rm -rf -- "$lock"
    ACTIVE_LOCK=""
  fi
  rm -rf -- "$staged"
  ACTIVE_STAGED=""
  [ -x "$toolchain/go/bin/go$EXE" ] || fail "could not place the Go toolchain: $toolchain"
}

# The engine the checkout's sources build, built with the catalog's Go on first use: Go's own
# content-addressed caches make a rebuild after a change recompile the changed packages only.
# It sets ENGINE and runs in the trampoline's own shell, as its traps must.
obtain_engine() {
  root=$1
  read_catalog_go "$root"
  case $LAUNCHER_KIND in
    git-bash)
      default_root="$WINDOWS_LOCAL_APP_DATA/Keroack/Cache"
      state="$WINDOWS_LOCAL_APP_DATA/Keroack/State"
      ;;
    *)
      [ -n "${HOME-}" ] || fail "HOME is required"
      if [ "$GO_OS" = darwin ]; then
        default_root="$HOME/Library/Caches/xyz.keroack.infra"
        state="$HOME/Library/Application Support/xyz.keroack.infra"
      else
        default_root="${XDG_CACHE_HOME:-$HOME/.cache}/keroack"
        state="${XDG_STATE_HOME:-$HOME/.local/state}/keroack/infra"
      fi
      ;;
  esac
  # The cache placement config apply renders from the machine configuration, which the engine
  # resolves: each line's folder verbatim. An exported KEROACK_CACHE_ROOT naming another root sets
  # it aside, as a host without one places every folder beneath its root.
  placed_root="" placed_downloads="" go_build="" go_mod="" engines=""
  placement=$(normalize_path "$state/cache-placement.env")
  if [ -f "$placement" ]; then
    while IFS='=' read -r name value; do
      case $name in
        KEROACK_CACHE_ROOT) placed_root=$value ;;
        KEROACK_CACHE_DOWNLOADS_PATH) placed_downloads=$value ;;
        KEROACK_CACHE_GO_BUILD_PATH) go_build=$value ;;
        KEROACK_CACHE_GO_MOD_PATH) go_mod=$value ;;
        KEROACK_ENGINE_CACHE) engines=$value ;;
      esac
    done < "$placement"
  fi
  if [ "${KEROACK_CACHE_ROOT:-$placed_root}" != "$placed_root" ]; then
    placed_root=$KEROACK_CACHE_ROOT placed_downloads="" go_build="" go_mod="" engines=""
  fi
  cache_root=$(normalize_path "${placed_root:-$default_root}")
  downloads=$(normalize_path "${placed_downloads:-${KEROACK_DOWNLOAD_CACHE:-$cache_root/infra}}")
  engines=$(normalize_path "${KEROACK_ENGINE_CACHE:-${engines:-$cache_root/engine}}")
  for path in "$cache_root" "$downloads" "$engines"; do
    path_is_absolute "$path" || fail "cache paths must be absolute: $path"
    require_physical_ancestors "$path"
  done
  key=$(engine_key "$root")
  ENGINE_KEY=$key
  ENGINE="$engines/$key/keroack-provision$EXE"
  if [ "${KEROACK_JOB_IMAGE_CATALOG+x}" ] && { [ -e "$ENGINE" ] || [ -L "$ENGINE" ]; }; then
    require_physical_regular_file "$ENGINE" "cached provision engine"
    [ -x "$ENGINE" ] || fail "cached provision engine is not executable: $ENGINE"
    return
  fi
  if [ -f "$ENGINE" ] && [ -x "$ENGINE" ]; then
    return
  fi
  obtain_go_archive "$downloads"
  toolchain="$engines/go-$GO_SHA256"
  extract_go "$GO_ARCHIVE_PATH" "$toolchain"
  mkdir -p "$engines/$key"
  require_physical_directory "$engines/$key" "engine cache"
  building="$engines/$key/.keroack-build-$$$EXE"
  (
    cd "$root"
    env -u GOFLAGS -u GOEXPERIMENT -u GOAMD64 -u GOARM64 -u GOROOT CGO_ENABLED=0 GOOS="$GO_OS" GOARCH="$GO_ARCH" \
      GOENV=off GOWORK=off GOTOOLCHAIN=local GOCACHE="$(native_path "${GOCACHE:-${go_build:-$cache_root/go-build}}")" \
      GOMODCACHE="$(native_path "${GOMODCACHE:-${go_mod:-$cache_root/go-mod}}")" \
      "$toolchain/go/bin/go$EXE" build -trimpath -buildvcs=false -ldflags '-s -w -buildid=' \
      -o "$(native_path "$building")" ./provision/cmd/keroack-provision
  ) >&2 || {
    rm -f -- "$building"
    fail "could not build the provision engine"
  }
  if ! mv -f "$building" "$ENGINE" 2> /dev/null; then
    rm -f -- "$building"
    [ -f "$ENGINE" ] && [ -x "$ENGINE" ] && [ ! -L "$ENGINE" ] ||
      fail "could not place the provision engine: $ENGINE"
  fi
  if [ "${KEROACK_JOB_IMAGE_CATALOG+x}" ]; then
    printf '%s\n' '::notice::provision engine built in this job: its image holds none for this key' >&2
  fi
  find "$engines" -mindepth 1 -maxdepth 1 -type d -name "$SWEPT_ENGINES" -mtime +"$STALE_DAYS" ! -name "$key" \
    ! -name "go-$GO_SHA256" -exec rm -rf {} + 2> /dev/null || true
  if [ -n "$WORKDIR" ]; then
    rm -rf -- "$WORKDIR"
    WORKDIR=""
  fi
  trap - EXIT HUP INT TERM
}

main() {
  CHECKOUT=""
  while [ $# -gt 0 ]; do
    argument=$1
    case $argument in
      --checkout)
        [ $# -ge 2 ] || fail "$argument requires a value"
        require_option_value "$argument" "$2"
        CHECKOUT=$2
        shift 2
        ;;
      --checkout=*)
        CHECKOUT=${argument#--checkout=}
        require_option_value --checkout "$CHECKOUT"
        shift
        ;;
      --)
        shift
        break
        ;;
      *)
        break
        ;;
    esac
  done
  if [ $# -eq 0 ]; then
    usage >&2
    fail "install or verify requires an explicit package, capability, or all selection"
  fi
  action=$1
  if is_help "$action" || [ "$action" = engine-path ] || [ "$action" = engine-info ]; then
    if [ $# -ne 1 ]; then
      fail "$action does not take additional arguments"
    fi
  elif [ "$action" != install ] && [ "$action" != verify ] && [ "$action" != plan ] && [ "$action" != env ] &&
    [ "$action" != config ] && [ "$action" != cache ] && [ "$action" != lock ] && [ "$action" != confine ] &&
    [ "$action" != hook ] && [ "$action" != project ] && [ "$action" != act ] && [ "$action" != catalog ]; then
    usage >&2
    fail "public package action must be install, verify, plan, env, config, cache, lock, confine, hook, project, act, or catalog"
  fi
  if is_help "$1" && [ -z "$CHECKOUT" ]; then
    usage
    exit 0
  fi
  detect_host
  detect_file_backed
  if [ -n "$CHECKOUT" ]; then
    root=$CHECKOUT
  elif [ "$FILE_BACKED" -eq 1 ]; then
    root=$SCRIPT_DIR
  else
    fail "install.sh builds a checkout's engine: run it from the checkout, or pass --checkout PATH"
  fi
  root=$(normalize_path "$root")
  require_physical_directory "$root" "checkout"
  obtain_engine "$root"
  if [ "$action" = engine-path ]; then
    printf '%s\n' "$ENGINE"
    exit 0
  fi
  if [ "$action" = engine-info ]; then
    engine_info "$root"
    exit 0
  fi
  # The engine reads a placement's downloads itself, as a caller's own KEROACK_DOWNLOAD_CACHE.
  [ -n "$placed_downloads" ] || KEROACK_DOWNLOAD_CACHE=$(native_path "$downloads")
  export KEROACK_PROVISION_LAUNCHER="$LAUNCHER_KIND" KEROACK_DOWNLOAD_CACHE
  exec "$ENGINE" --infra "$(native_path "$root")" "$@"
}

main "$@"
