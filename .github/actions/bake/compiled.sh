#!/usr/bin/env bash
# Native gap: Cargo knows no store of compiled files, and stable Cargo tells changed sources by their dates, which a build does not keep.
#
# compiled.sh load NAME TARGET FOLDER  fills TARGET with what main's last passed check NAME compiled, and
#   dates FOLDER's sources so that Cargo compiles again only what differs from it.
# compiled.sh save NAME TARGET  keeps TARGET for later checks, where the builder lets this one, and empties it.
#
# The builder offers the kept files at /kept: main's to write, a pull request's to read, a workstation's not
# at all. Copies share the disk's blocks, so they take no time and no room. KEROACK_FRESH starts from nothing.
set -euo pipefail
step=$1 kept=${KEROACK_KEPT:-/kept}/$2 target=$3

runs() { [[ ! -d $kept ]] || find "$kept" -mindepth 2 -maxdepth 2 -path "$kept/[0-9]*/sources" -type f -printf '%h\n' | sort; }
clear() { find "$1" -mindepth 1 -delete; }

# Only the newest run stays, since each costs the disk several gigabytes. A check may be copying another, so
# that one loses its name first, by which the check knows.
prune() {
  local run
  runs | head -n -1 | while read -r run; do mv "$run" "$kept/old.${run##*/}"; done
  rm -rf "$kept"/{new,old}.*
}

# What Cargo does not see change: the system's packages and the programs on PATH, which build scripts run.
# Infra's frontend to the compile cache, which no such check uses, has another name with each Infra.
system() {
  local folder path
  path=$(sed -E 's|[^:]*/infra/managed-commands/[^:]*:?||g' <<< "$PATH")
  {
    cat /var/lib/dpkg/status
    echo "$path"
    while read -rd : folder; do
      [[ ! -d $folder ]] || (cd "$folder" && find . -maxdepth 1 -xtype f -readable -perm -u+x -exec sha256sum {} +)
    done <<< "$path:"
  } | sort | sha256sum
}

# Dates each of FOLDER's files at the check that first saw its content, which the list keeps, and every file
# of a package at this one where one was changed, added or removed. So a source is newer than all that was
# compiled before its change, which Cargo takes up again when earlier dependencies or flags return. Folders
# are always old, since a build script may watch one. When a file outside every package is gone, every file is new,
# as when one of Clippy's comes there, which says nothing to what was compiled without it.
date_sources() { # folder, list
  files() { find "$folder" -name target -prune -o -type f "$@"; }
  local folder=$1 list=$2 date dates
  # sha256sum writes such a name in another form, which nothing below would find again.
  if [[ -n $(files \( -name '*\\*' -o -name $'*\n*' \) -print -quit) ]]; then
    echo "compiled: a source's name holds a backslash or a line break." >&2
    return 1
  fi
  find "$folder" -name target -prune -o -type d -exec touch -d @0 {} +
  : >> "$list"
  {
    files -name Cargo.toml -exec awk '/^\[package\]/ { print "package " FILENAME; nextfile }' {} +
    sed 's/^/old /' "$list"
    files -exec sha256sum {} + | sed 's/^/new /'
  } | awk -v now="$(date +%s.%N)" '
    function owner(path) {
      while (path != "" && !(path in packages)) sub(/\/[^\/]*$/, "", path)
      return path
    }
    function change(line, path) {
      path = substr(line, 67)
      if (owner(path) != "") changed[owner(path)]
      else if (path in present && path !~ /\/\.?clippy\.toml$/) changed[path]
      else everything = 1
    }
    { kind = $1; sub(/^[a-z]+ /, "") }
    kind == "package" { sub(/\/Cargo\.toml$/, ""); packages[$0] }
    kind == "old" { date = $1; sub(/^[^ ]+ /, ""); old[$0] = date }
    kind == "new" { new[$0]; present[substr($0, 67)] }
    END {
      for (line in new) if (!(line in old)) change(line)
      for (line in old) if (!(line in new)) change(line)
      for (line in new) {
        path = substr(line, 67)
        print (everything || path in changed || owner(path) in changed ? now : old[line]), line
      }
    }
  ' | sort > "$list.now"
  dates=$(cut -d ' ' -f 1 "$list.now" | uniq)
  for date in $dates; do
    sed -n "s/^$date [0-9a-f]*  //p" "$list.now" | xargs -r -d '\n' touch -d "@$date"
  done
  mv "$list.now" "$list"
}

# The new run is on disk before it has a name that checks read: a power cut leaves no half-written run.
keep() {
  local new
  mkdir -p "$kept" &&
    new=$(mktemp -d "$kept/new.XXXXXX") &&
    cp -a --reflink=auto "$target/." "$new/" && sync -f "$new" && mv "$new" "$kept/$(date +%s%N)"
}

case $step in
  load)
    mkdir -p "$target"
    clear "$target"
    system=$(system)
    while last=$(runs | tail -n 1) && [[ -n $last && -z ${KEROACK_FRESH:-} && $(date +%s%N) > ${last##*/} ]]; do
      [[ $system != "$(cat "$last/system")" ]] || cp -a --reflink=auto "$last/." "$target/" || [[ ! -d $last ]]
      # Main's check kept its run meanwhile, and removed this one: what was copied may lack files.
      [[ ! -d $last ]] || break
      clear "$target"
    done
    echo "$system" > "$target/system"
    date_sources "$4" "$target/sources"
    ;;
  save)
    [[ -w ${KEROACK_KEPT:-/kept} ]] || exit 0
    if ! keep; then
      echo "compiled: could not keep these files; the next checks start from an earlier run's." >&2
    fi
    prune || true
    clear "$target"
    ;;
esac
