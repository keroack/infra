# Native gap: The catalog's apt bindings select packages by Ubuntu release.
# shellcheck shell=bash
. /etc/os-release
case "${VERSION_CODENAME:-}" in
  noble) set -- bash bubblewrap ca-certificates clang cmake fonts-liberation git libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libayatana-appindicator3-dev libc6 libcairo2 libcups2t64 libcurl4t64 libdbus-1-3 libexpat1 libgbm1 libgcc-s1 libglib2.0-0t64 libgssapi-krb5-2 libgtk-3-0t64 libgtk-3-dev libgtk-layer-shell-dev libicu74 libnspr4 libnss3 libnss3-tools libpango-1.0-0 libsecret-1-dev libsecret-tools libssl3t64 libstdc++-12-dev libstdc++6 libudev1 libvulkan1 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 ninja-build pkg-config rsync sqlite3 tzdata wget xdg-utils zlib1g ;;
  resolute) set -- bash bubblewrap ca-certificates clang cmake fonts-liberation git libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libayatana-appindicator3-dev libc6 libcairo2 libcups2t64 libcurl4t64 libdbus-1-3 libexpat1 libgbm1 libgcc-s1 libglib2.0-0t64 libgssapi-krb5-2 libgtk-3-0t64 libgtk-3-dev libgtk-layer-shell-dev libicu78 libnspr4 libnss3 libnss3-tools libpango-1.0-0 libsecret-1-dev libsecret-tools libssl3t64 libstdc++-12-dev libstdc++6 libudev1 libvulkan1 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 ninja-build pkg-config rsync sqlite3 tzdata wget xdg-utils zlib1g ;;
  *) set -- bash bubblewrap ca-certificates clang cmake fonts-liberation git libasound2t64 libatk-bridge2.0-0t64 libatk1.0-0t64 libatspi2.0-0t64 libayatana-appindicator3-dev libc6 libcairo2 libcups2t64 libcurl4t64 libdbus-1-3 libexpat1 libgbm1 libgcc-s1 libglib2.0-0t64 libgssapi-krb5-2 libgtk-3-0t64 libgtk-3-dev libgtk-layer-shell-dev libicu74 libnspr4 libnss3 libnss3-tools libpango-1.0-0 libsecret-1-dev libsecret-tools libssl3t64 libstdc++-12-dev libstdc++6 libudev1 libvulkan1 libx11-6 libxcb1 libxcomposite1 libxdamage1 libxext6 libxfixes3 libxkbcommon0 libxrandr2 ninja-build pkg-config rsync sqlite3 tzdata wget xdg-utils zlib1g ;;
esac
export DEBIAN_FRONTEND=noninteractive
snapshot_sources=$(mktemp --suffix=.sources) || exit
function clean_snapshot() {
  local status=$?
  if ! unlink -- "$snapshot_sources" && ((status == 0)); then status=1; fi
  exit "$status"
}
trap clean_snapshot EXIT
awk -v uri='https://snapshot.ubuntu.com/ubuntu/20261119T000000Z/' '
  tolower($0) ~ /^uris[[:blank:]]*:/ { print "URIs: " uri; folded = 1; next }
  /^#/ { print; next }
  folded && /^[[:blank:]]/ { next }
  { folded = 0; print }
' /etc/apt/sources.list.d/ubuntu.sources > "$snapshot_sources" || exit
function apt_get() {
  apt-get -o Dir::Etc::sourcelist="$snapshot_sources" -o Dir::Etc::sourceparts=- -o APT::Update::Error-Mode=any "$@"
}
apt_get install -y -qq --no-install-recommends "$@" > /dev/null ||
  { apt_get update -qq && apt_get install -y -qq --no-install-recommends "$@" > /dev/null; }
