#!/bin/sh
# Native gap: stable Cargo tells changed sources by their dates, which a build does not keep.
#
# mark-changed.sh FOLDER KEPT dates new, among FOLDER's files, those that differ from the list KEPT and
# every file of a package where one was changed, added or removed, then lists FOLDER there. The rest get
# an old date. Without a list, or when a file outside every package is gone, every file is new.
set -eu
folder=$1 kept=$2
files() { find "$folder" -name target -prune -o -type f "$@"; }

files -exec touch {} +
mkdir -p "$(dirname "$kept")"
files -exec sha256sum {} + | sort > "$kept.now"
if [ -f "$kept" ]; then
  {
    files -name Cargo.toml -exec grep -l '^\[package\]' {} + | sed 's|/Cargo\.toml$||; s|^|package |'
    cut -c67- "$kept.now" | sed 's|^|file |'
    sort "$kept" "$kept.now" | uniq -u | cut -c67- | sed 's|^|changed |'
  } | awk '
    function owner(path) {
      while (path != "" && !(path in packages)) sub(/\/[^\/]*$/, "", path)
      return path
    }
    { kind = $1; sub(/^[a-z]+ /, "") }
    kind == "package" { packages[$0] }
    kind == "file" { present[$0] }
    kind == "changed" && owner($0) != "" { changed[owner($0)]; next }
    kind == "changed" && ($0 in present) { changed[$0]; next }
    kind == "changed" { everything = 1 }
    END { if (!everything) for (path in present) if (!(path in changed) && !(owner(path) in changed)) print path }
  ' | xargs -r -d '\n' touch -d @0
fi
mv "$kept.now" "$kept"
