#!/bin/bash
# Native gap: Harness project hooks cannot run the Infra commit the invoking checkout records.
# Infra owns this file: `bash setup.sh refresh` rewrites it. Each harness's project hook runs it
# with the harness's name, and the Infra commit this checkout selects answers the event: the
# gitlink its index records, held by the store its own Git directory keeps for the submodule
# keroack/infra, or the HEAD of Infra's own repository, which its committed marker names. The
# commit runs from a view exported once into that Git directory: nothing below the pin's
# directory is read and no Git runs there. Git opens the checkout's .git by name and discovers
# no repository. The adapter refuses a project that records no gitlink and, when no view exists
# yet, a store that cannot export the commit. An existing view is used as it is. A checkout that is
# no project answers nothing. Started with `view` in place of a harness's name, it prints where the
# selected commit's view is kept, makes the view where it is absent, and runs nothing: direnv's
# .envrc loads Infra's library from there.
set -euo pipefail
unset CDPATH
function refuse() {
  echo "keroack hook: $*; refused" >&2
  exit 1
}

root="$(cd -- "${BASH_SOURCE[0]%/*}/../.." && pwd -P)"
# PATH keeps its absolute entries that lie outside this checkout, by their physical names: a
# session may write the checkout, so no program is looked up in it.
kept='' rest="${PATH-}:"
while [[ -n "$rest" ]]; do
  directory="${rest%%:*}" rest="${rest#*:}"
  if [[ "$directory" == /* ]] && directory="$(cd -- "$directory" 2> /dev/null && pwd -P)" &&
    [[ "$directory/" != "$root/"* ]]; then
    kept+=":$directory"
  fi
done
[[ -n "$kept" ]] || refuse "PATH names no absolute directory outside this checkout"
export PATH="${kept#:}"
readonly root pin=third_party/keroack/infra entry=provision/packages.sh marker=.keroack/project.toml

# Nothing from here on inherits the repository, index or objects the caller's environment names,
# and no Git call fetches. Git opens the root's .git by name, or the store its arguments name,
# and discovers no repository, so nothing written beside .git is taken for one; it runs without
# replacement objects, optional locks or maintenance. The configuration files the environment
# names (GIT_CONFIG_GLOBAL, GIT_CONFIG_SYSTEM) still apply.
# shellcheck disable=SC2046
unset $(git rev-parse --local-env-vars)
export GIT_NO_LAZY_FETCH=1
function root_git() {
  git --no-replace-objects --no-optional-locks -c maintenance.auto=false -c gc.auto=0 \
    -C "$root" --git-dir=.git "$@"
}

# The index and HEAD are read only where the root's .git is a repository.
gitlink='' own=''
if root_git rev-parse 2> /dev/null; then
  own=yes gitlink="$(root_git ls-files --stage -- "$pin")"
fi
if [[ -n "$gitlink" ]]; then
  [[ "$gitlink" == "160000 "*" 0"$'\t'"$pin" && "$gitlink" != *$'\n'* ]] ||
    refuse "$pin is not one stage-zero gitlink in this checkout's index"
  commit="${gitlink#160000 }"
  commit="${commit%% *}"
  store="$(root_git rev-parse --path-format=absolute --git-path modules/keroack/infra)"
elif [[ -e "$root/$pin" || -L "$root/$pin" ]]; then
  refuse "$pin is present but this checkout's index records no gitlink for it"
elif [[ -n "$own" && "$(root_git config --blob "HEAD:$marker" --get project.id 2> /dev/null)" == keroack-infra ]]; then
  # Infra's own committed marker names it: Git reads the line as the configuration it also is.
  commit="$(root_git rev-parse --verify HEAD)"
  store="$(root_git rev-parse --absolute-git-dir)"
elif [[ -e "$root/$marker" || -L "$root/$marker" ]]; then
  refuse "$marker marks this checkout a project, and it records no $pin gitlink"
else
  echo "keroack hook: this checkout selects no Infra; nothing checked" >&2
  exit 0
fi
# A view is the commit's files, whole or absent: exported beside its place and renamed into it,
# never written again. Git opens the store by name with the store as its work tree, since the
# one the store's configuration names is the pin's directory, which Git would enter.
readonly views="$store/keroack-hook"
# direnv's .envrc asks where the view is kept. It is said before the view is made, so that a
# refusal still names the store direnv watches.
[[ "$1" != view ]] || printf '%s\n' "$views/$commit"
if [[ ! -d "$views/$commit" ]]; then
  root_git --git-dir="$store" --work-tree="$store" cat-file -e "$commit^{commit}" 2> /dev/null ||
    refuse "this checkout's Git directory holds no commit $commit for its submodule keroack/infra; run: git submodule update --init --recursive"
  mkdir -p "$views"
  staging="$(mktemp -d "$views/.staging.XXXXXX")"
  mkdir "$staging/$commit"
  # Another export of the same commit may win the rename: mv then fails on its view, which stays.
  if root_git --git-dir="$store" --work-tree="$store" archive --format=tar "$commit" |
    tar -xf - -C "$staging/$commit"; then
    mv -- "$staging/$commit" "$views/" 2> /dev/null || true
  fi
  rm -rf -- "$staging"
  [[ -d "$views/$commit" ]] || refuse "this checkout's Git directory could not export the commit $commit to $views, and the hook's Git fetches nothing; run: git submodule update --init --recursive"
  # A new view retires the views and interrupted exports made days before it.
  find "$views" -mindepth 1 -maxdepth 1 -mtime +1 ! -name "$commit" -exec rm -rf -- {} + 2> /dev/null || true
fi
touch -c -- "$views/$commit" 2> /dev/null || true
[[ -f "$views/$commit/$entry" && ! -L "$views/$commit/$entry" ]] || refuse "the selected Infra holds no $entry"
[[ "$1" != view ]] || exit 0
exec bash "$views/$commit/$entry" hook "$1" --root "$root"
