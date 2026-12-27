#!/bin/bash -p
# Native gap: skopeo copies images and GitHub's REST API lists runs and artifacts, but neither binds an archive to its run, checks its OCI closure, nor keeps Harbor and the mirror reconciled under the estate's delivery rules.
# shellcheck disable=SC2016 # Single-quoted jq programs name jq's own $variables.

set +xa
if [[ ${_DELIVER_CLEAN-} != 1 || ${_DELIVER_CLEAN@a} == *x* ]]; then
  keep=()
  for name in PATH HOME; do
    [[ ! -v $name ]] || keep+=("$name=${!name}")
  done
  exec env -i "${keep[@]}" /bin/bash -p -c '_DELIVER_CLEAN=1; shopt -u sourcepath; source "$0" "$@"' "${BASH_SOURCE[0]}" "$@"
fi
set -euo pipefail
shopt -s inherit_errexit

DESCRIPTOR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)/descriptor.jq"
readonly DESCRIPTOR
# Each step's own flags, the credential it alone holds first; --restore takes no value.
declare -rA STEP_FLAGS=(
  [survey]='--mirror-authfile --table --work --restore --restore-commit --restore-digests'
  [fetch]='--github-token-file --table --work --github-api'
  [import]='--harbor-authfile --table --work --restore'
  [mirror]='--mirror-authfile --table --work'
)
declare -rA STEP_TOOLS=([survey]='curl skopeo' [fetch]='curl tar' [import]='skopeo crane' [mirror]='skopeo crane')
# Predecessors, required modes and traversed arrays; fetch's result has no mode.
declare -rA STEP_NEEDS=(
  ["fetch:pass"]='survey:pass:words,records,restores'
  ["import:pass"]='survey:pass:words,restores fetch:any:words,sets'
  ["import:restore"]='survey:restore:words,restores'
  ["mirror:pass"]='survey:pass:words fetch:any:words,sets import:pass:words,imported'
)
readonly CREDENTIALS=' --mirror-authfile --github-token-file --harbor-authfile '
readonly TABLE_KEYS=(harbor mirror max-archive-bytes stale-after cluster images builder)
readonly PROFILE_ROW='^profile ([a-z0-9]+([._-][a-z0-9]+)*) dual$'
readonly REGISTRY_ROW='^(source-registry|restore-peer-registry) ([a-z0-9.-]+(:[0-9]+)?)$'
readonly STAGE_ROW='^stage ([a-z0-9]+([._-][a-z0-9]+)*(/[a-z0-9]+([._-][a-z0-9]+)*)*)$'
readonly ACCEPT_ROW='^accept (([a-z0-9]+([._-][a-z0-9]+)*):[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}) (sha256:[0-9a-f]{64})$'
readonly EQUIVALENT_ROW='^accept-equivalent (([a-z0-9]+([._-][a-z0-9]+)*):[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}) (sha256:[0-9a-f]{64}) (sha256:[0-9a-f]{64})$'
readonly ACCEPTED_TEXT='accepted by the delivery table, nothing written'
declare -rA TABLE_PATTERN=(
  [harbor]='^harbor (https?)://([a-z0-9.-]+(:[0-9]+)?) ([a-z0-9]+([._-][a-z0-9]+)*)$'
  [mirror]='^mirror ([a-z0-9.-]+(:[0-9]+)?/([a-z0-9-]+)) (private|public [A-Za-z0-9+/=._-]+)$'
  ["max-archive-bytes"]='^max-archive-bytes ([1-9][0-9]{0,11})$'
  ["stale-after"]='^stale-after ([1-9][0-9]{0,6})$'
  [cluster]='^cluster ([0-9a-f]{40})$'
  [images]='^images ([^ @]+@sha256:[0-9a-f]{64}) ([^ @]+@sha256:[0-9a-f]{64})$'
  [builder]='^builder ([A-Za-z0-9-]+/[A-Za-z0-9._-]+) (\.github/workflows/[A-Za-z0-9._-]+\.ya?ml) (\.github/workflows/[A-Za-z0-9._-]+\.ya?ml|none) ((push|workflow_dispatch|workflow_run)(,(push|workflow_dispatch|workflow_run)){0,2}) ([a-z0-9]+([._-][a-z0-9]+)*(,[a-z0-9]+([._-][a-z0-9]+)*)*)$'
)
readonly ABSENT='(^|[^[:alnum:]])name unknown|repository name not known|(repository|artifact) [^ ]+ not found'
readonly DENIED='unauthorized|denied|forbidden'
# A commit as tags and GitHub's answers name it, a tag of a commit's set, and a record's tag.
readonly COMMIT='[0-9a-f]{40}'
readonly COMMIT_TAG="^($COMMIT)(\.delivery)?$"
readonly RECORD_TAG="^$COMMIT\.delivery$"
# A record's second tag at Harbor, by which the region says that it deleted the record's old image.
readonly RETIRED_TAG="^$COMMIT\.retired$"
readonly OCI_LAYOUT='{"imageLayoutVersion":"1.0.0"}'
readonly OCI_INDEX=application/vnd.oci.image.index.v1+json
readonly OCI_MANIFEST=application/vnd.oci.image.manifest.v1+json
readonly DELIVERY_TYPE=application/vnd.keroack.delivery.v1+json
readonly RECEIPT_TYPE=application/vnd.keroack.image-receipt.v1+json
readonly STATEMENT="Qualified by the success on main of each run named here, of the builder's build workflow and, \
where the delivery table names one, its checks workflow: conclusions of runs whose workflows the builder's authors control."
readonly EMPTY_DIGEST=sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a
readonly COUNT='type == "number" and . == floor and . >= 0'
readonly DESCRIBED="def described: type == \"object\" and (.digest | type == \"string\"
  and test(\"^sha256:[0-9a-f]{64}\$\")) and (.size | $COUNT);"
# A key Go's encoding/json, with which the copy tool and the registries decode, reads as an OCI field
# when no key matches the field exactly (R77-02): the first key of a manifest or a configuration, at
# any depth but inside the annotations and labels that are data, that folds as Go folds to a field
# it is not.
readonly EXACT='def fold: ascii_downcase | gsub("\u017f"; "s") | gsub("\u212a"; "k");
  def named: if type == "object" then to_entries[] | .key, (select(.key | IN("annotations", "Labels") | not)
      | .value | named)
    elif type == "array" then .[] | named else empty end;
  ("schemaVersion manifests mediaType artifactType config layers subject annotations digest size urls data platform"
    + " architecture os os.version os.features variant created author rootfs history type diff_ids created_by"
    + " comment empty_layer User ExposedPorts Env Entrypoint Cmd Volumes WorkingDir Labels StopSignal ArgsEscaped"
    | split(" ")) as $fields
  | first(named | select((IN($fields[]) | not) and (fold | IN($fields[] | fold))))
  | "\($noun) has the key \(tojson), an OCI field in another case"'
# A configuration read as one object: its keys exact, then its platform linux/amd64.
readonly CONFIG="($EXACT) // "'("\(.os)/\(.architecture)" | select(. != "linux/amd64") | "its platform is \(.)")'
declare -rA CONFIG_PROGRAM=([image]="$CONFIG" [record]="$EXACT" [other]="$EXACT")
readonly RUNNABLE='def runnable: type == "object" and .os == "linux" and
  ((.architecture == "amd64" and (has("variant") | not))
    or (.architecture == "arm64" and ((has("variant") | not) or .variant == "v8")));'
readonly IMAGE_MANIFEST="$DESCRIBED"' def layer: "application/vnd.oci.image.layer.v1.tar"; first(
  (select(.schemaVersion != 2 or .mediaType != $manifest
    or .config.mediaType != "application/vnd.oci.image.config.v1+json"
    or (.layers | type) != "array" or .layers == [] or any(.config, .layers[]; described | not)
    or ($dual and (has("artifactType") or has("subject") or has("manifests")
      or any(.config, .layers[]; has("data")))))
    | "the manifest is not an OCI image manifest"),
  (.config, .layers[] | select(has("urls")) | "\(.digest) names external URLs"),
  (.layers[] | select(.mediaType | IN(layer, layer + "+gzip", layer + "+zstd") | not)
    | "layer \(.digest) has the media type \(.mediaType)")) // ""'
# What a bounded pull refuses before any blob moves, first fault first; an image's configuration is
# read apart.
readonly BOUNDS='
  def oci: "application/vnd.oci.";
  first(
    (select(.mediaType != oci + "image.manifest.v1+json") | "its media type is \(.mediaType)"),
    (select(any(.config, .layers[]; has("urls"))) | "a descriptor names external URLs"),
    (select(any(.config, .layers[]; .size | '"$COUNT"' | not)) | "a descriptor'\''s size is not a non-negative integer"),
    ([.config.size, .layers[].size] | add | select(. > ($max | tonumber)) | "its blobs hold \(.) bytes, over \($max)"),
    (select($kind == "image" and .config.mediaType != oci + "image.config.v1+json")
      | "its config is \(.config.mediaType)"),
    (select($kind == "record") | (
      (select(.artifactType != $delivery) | "its artifact type is \(.artifactType)"),
      (select(.config | {mediaType, digest, size} != {mediaType: (oci + "empty.v1+json"), digest: $empty, size: 2})
        | "its config is not the empty descriptor"),
      (.layers | length | select(. < 1 or . > 2) | "it has \(.) layers"),
      (.layers[] | select((.mediaType | IN($delivery, $receipt) | not) or .size > 1048576)
        | "layer \(.digest) is outside a delivery record")))
  ) // ""'
# Rules 2 to 5 of a bound run (7.1): the first a run fails, as [field, value, expected], or null.
readonly RULES='
  def unbound($builder; $workflow; $events): first(
    (select(.path != $workflow) | ["path", .path, $workflow]),
    (select(.head_branch != "main") | ["head_branch", .head_branch, "main"]),
    (select(.event | IN($events | split(",")[]) | not) | ["event", .event, $events]),
    (.repository.full_name, .head_repository.full_name) as $name
      | select(($name // "" | ascii_downcase) != ($builder | ascii_downcase))
      | [if $name == .repository.full_name then "repository" else "head_repository" end + ".full_name",
         $name, $builder]) // null;'
# The run 7.3 chooses for a commit from its bound build runs' artifacts, or the refusal that says
# why none is chosen.
readonly CHOOSE='
  def latest($run): select(.workflow_run.id == $run.id and .workflow_run.head_sha == $commit
    and (.created_at | fromdateiso8601) >= ($run.run_started_at | fromdateiso8601));
  def prefix($run): "\($builder)@\($commit) run \($run.id): ";
  def sealed: .digest | type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
  def whole: all(.members[]; .live | length == 1);
  def receipt_fits: .size_in_bytes <= 1048576;
  def archive_ok($dual): whole and (($dual | not) or
    (.receipt | sealed) and all(.members[].live[0]; sealed and .size_in_bytes <= $max));
  def staged_ok: $staged and (.any_archive | not) and (.receipt_live | length == 1)
    and (.receipt != null) and (.receipt | sealed);
  (any($members[]; .dual)) as $dual
  | . as $listed
  | [$runs[] as $run | ($listed["\($run.id)"] | map(latest($run))) as $own
     | any($own[]; .name | endswith(".oci.tar")) as $any_archive
     | ([$own[] | select(.name == "images-receipt.json")]) as $receipt_named
     | ([$receipt_named[] | select(.expired | not)]) as $receipt_live
     | {run: $run,
        any_archive: $any_archive,
        members: [$members[] | .target as $t | . + {named: [$own[] | select(.name == "\($t).oci.tar")]}
          | .live = [.named[] | select(.expired | not)]],
        receipt_named: $receipt_named,
        receipt_live: $receipt_live,
        receipt: ([$receipt_live[] | select($dual or ($staged and ($any_archive | not)) or receipt_fits)]
          | if length == 1 and (.[0] | receipt_fits) then .[0] else null end)}]
  | (first(.[] | select(archive_ok($dual) or staged_ok))
      | if archive_ok($dual) then
          {transport: "archive", run, receipt, members: [.members[] | {target, name, artifact: .live[0]} +
            (if .dual then {dual: true} else {} end)]}
        else
          {transport: "staged", run, receipt, members: [.members[] | {target, name} +
            (if .dual then {dual: true} else {} end)]}
        end)
    // (first(.[] | select($dual and whole)) | {outcome: "refused", refusal: (prefix(.run) +
        (if .receipt | sealed then "an archive has no valid digest or exceeds its byte bound"
         else "a declared dual image requires a same-attempt producer receipt" end) + ": refused")})
    // (([.[] | select(all(.members[]; .named | length > 0)) | .run.id] | max) as $rerun
      | first(.[] | select(any(.members[]; .live | length > 1) or all(.members[]; .named | length > 0))) | .run as $run
      | (first(.members[] | select(.live | length > 1))
          | {outcome: "refused", refusal: (prefix($run)
            + "GitHub lists \(.live | length) artifacts named \(.target).oci.tar for its latest attempt: refused")})
        // (first(.members[] | select(.live == [])) | {outcome: "refused", refusal: (prefix($run)
            + "artifact \(.named[0].name) has expired: a full re-run of run \($rerun) of \($workflow), where GitHub "
            + "still allows one, builds it again")}))
    // (first(.[] | select($staged and (.any_archive | not) and (.receipt_named | length > 0)))
      | .run as $run
      | if (.receipt_live | length) > 1 then
          {outcome: "refused", refusal: (prefix($run)
            + "GitHub lists \(.receipt_live | length) artifacts named images-receipt.json for its latest attempt: refused")}
        elif (.receipt_live | length) == 1 then
          {outcome: "refused", refusal: (prefix($run)
            + "staged receipt images-receipt.json has no valid digest or exceeds its byte bound: refused")}
        else
          {outcome: "refused", refusal: (prefix($run)
            + "artifact images-receipt.json has expired: a full re-run of run \($run.id) of \($workflow), where GitHub "
            + "still allows one, builds it again")}
        end)
    // (.[0] | {outcome: "partial", refusal: (prefix(.run) + ".keroack/images.json declares \([.members[].target]
      | join(", ")) and the run holds no artifact for \([.members[] | select(.named == []) | .target] | join(", "))"
      + ": a partial set, nothing imported")})'
# F15's slots (3.4) for one of a pending commit's records, read against the record this pass binds,
# or nothing when it stands: it lies under a name its set writes, reads, equals that record but for
# supersedes and publisher, which are trusted to whoever holds the product's push robot, and has
# the first record's digest.
readonly STANDS='([$images[].name] | sort) as $members | del(.supersedes, .publisher) as $bound
  | if ($name | IN($members[]) | not) then "a record under \($name)", "the names \($members | join(", "))"
    elif $recorded == [] then "an unreadable record", $bound
    else ($recorded[0] | del(.supersedes, .publisher)) as $recorded
    | ([$recorded, $bound | keys[]] | unique | map(select($recorded[.] != $bound[.]))) as $differ
    | if $differ != [] then ($recorded, $bound | with_entries(select(.key | IN($differ[]))))
      elif $record != $first then "the record \($record)", "the record \($first)" else empty end end'
readonly IDENTIFIER="$COUNT and . > 0"
readonly HEX40="type == \"string\" and length == 40 and test(\"^$COMMIT\$\")"
# One structural boundary for fetched bindings, before either step visits a destination.
readonly WHOLE_SET='
  def nonempty: type == "string" and length > 0;
  def member_fault:
    if type != "object" then "is not an object with non-empty name, digest and layout strings"
    elif has("layout") and has("staged") then "cannot name both layout and staged"
    elif has("staged") then
      (if all(.name, .digest, .staged; nonempty) then "" else "is not an object with non-empty name, digest and staged strings" end)
    else
      (if all(.name, .digest, .layout; nonempty) then "" else "is not an object with non-empty name, digest and layout strings" end)
    end;
  . as $binding | (if type == "object" then . else {} end) as $entry
  | ($ARGS.positional | . as $pairs | [range(0; length; 2)
      | {key: $pairs[.], value: $pairs[. + 1]}] | from_entries) as $owners
  | (if ($entry.builder | nonempty) and ($entry.builder | IN($owners[])) then $entry.builder
     else [$entry.members | arrays | .[] | objects | .name | strings | $owners[.] // empty]
       | unique | if length == 1 then .[0] else null end end) as $owner
  | {set: (if $owner != null and ($entry.commit | '"$HEX40"') then "\($owner)@\($entry.commit)"
           else "fetch.json" end),
     reason: (if ($binding | type) != "object" then "the binding is not an object"
       elif ($entry.builder | nonempty | not) then "builder is not a non-empty string"
       elif ($entry.builder | IN($owners[]) | not) then "builder \($entry.builder) owns no name of the table"
       elif ($entry.commit | '"$HEX40"' | not) then "commit is not forty lowercase hex"
       elif ($entry.members | type != "array" or length == 0) then "members is not a non-empty array"
       else (first($entry.members | to_entries[] | (.value | member_fault) as $fault | select($fault != "")
           | "members[\(.key)] \($fault)")
         // (if ($entry.record | type != "object" or (all(.digest, .layout; nonempty) | not))
             then "record is not an object with non-empty digest and layout strings" else "" end)) end)}'
readonly TIME='type == "string" and (try fromdateiso8601 catch null | type == "number")'
# One JSON value in $document, its leaves counted again from the --stream inputs: no key repeated.
readonly ONE='($document | length == 1) and ((reduce inputs as $part (0; . + ($part | if length == 2 then 1 else 0 end)))
  == ([$document[0] | .. | select(type != "array" and type != "object" or length == 0)] | length))'
# A page of commits from its anchor, each once, none against the first parent a page already gave.
readonly COMMITS_SHAPE="type == \"array\" and all(.[]; (.sha | $HEX40)
  and (.parents | type == \"array\" and all(.[]; .sha | $HEX40))) and any(.[]; .sha == \$head)
  and (map(.sha) | length == (unique | length)) and all(.[]; .sha as \$sha | .parents[0].sha as \$parent
    | (\$known[0][\$sha] // {}) | (has(\"parent\") | not) or .parent == \$parent)"
readonly COMMIT_FACTS='.[] | {sha, type: "commit", parent: .parents[0].sha}, (.parents[] | {sha, type: "commit"})'
readonly REF_NAME='type == "string" and startswith("refs/tags/") and (endswith(".") | not)
  and (test("[\u0000-\u0020\u007f~^:?*\\[\\\\]|\\.\\.|@\\{") | not)
  and (split("/") | all(.[]; length > 0 and (startswith(".") or endswith(".lock") | not)))'
readonly OBJECT="(.object.type | IN(\"commit\", \"tag\", \"tree\", \"blob\")) and (.object.sha | $HEX40)"
readonly REFS_SHAPE="type == \"array\" and all(.[]; (.ref | $REF_NAME) and $OBJECT)
  and (map(.ref) | length == (unique | length))"
# Resolve immutable tag edges and place terminal objects on the row-backed path (A18 §2).
readonly PLACE='def target($sha; $seen):
    $facts[0][$sha] as $object | {sha: $sha, type: $object.type} as $target | ($seen | index($sha)) as $at
    | if $object.type != "tag" then $target
      elif $at != null then $target + {cycle: ($seen[$at:] | sort)}
      elif $object.target != null then target($object.target; $seen + [$sha]) else $target end;
  ($ARGS.positional | map({key: ., value: true}) | from_entries) as $mirrored | $facts[0] as $known
  | [limit($known | length + 1; $head | recurse($known[.].parent
      | select(. != null and ($known[.] | has("parent")))))] as $path
  | if $path | length > ($known | length) then error("a cycle") else . end
  | (first(range($path | length) | select($mirrored[$path[.]])) // infinite) as $m
  | $known[$path[-1]].parent as $anchor
  | map(.ref[10:] as $name | target(.sha; []) + {label: $name}) as $resolved
  | ($resolved | map(select(.type != "tag")) | group_by(.sha)
    | map(.[0].sha as $sha | $known[$sha].type as $type | ($path | index($sha)) as $i
      | {sha: $sha, type: $type, labels: map(.label), index: $i, boundary: ($path[$m] // "-"), state:
        (if $type != "commit" then "outside" elif $mirrored[$sha] then "met"
         elif $i == null then (if $anchor == null then "outside" else "unplaced" end)
         elif $i < $m then "owed" else "late" end)})) as $targets
  | [($resolved[] | select(.type == "tag")), ($targets[] | select(.state == "unplaced")
     | .labels[] | {type: "commit", sha: $anchor, label: .})] as $pending
  | (first($pending[] | select(.cycle)) // $pending[0]) as $next
  | {path: $path, targets: $targets, owed: ($targets | map(select(.state == "owed")) | max_by(.index)),
    request: [(if $next.cycle then "cycle" else $next.type end), $next.sha], unplaced: [$pending[].label],
    affected: [$pending[] | select(if $next.cycle then .cycle == $next.cycle else .sha == $next.sha end) | .label]}'
# Labels as display data (A18 §4): beyond printable ASCII, and %, percent-encoded; each cut at 64
# characters, five shown at most with how many more.
readonly LABELS='def labels: map(gsub("(?<c>[^!-$&-~])"; .c | @uri) | if length > 64 then .[:61] + "..." else . end)
  | unique | .[:5] + (if length > 5 then ["\(length - 5) more"] else [] end) | join(", ");'
# Why the owed commit has no bound run of a workflow, and what can still give it one (A18 §4): a
# young latest attempt waits, an old or failed one is refused with what can still serve.
readonly OBSTRUCTION='[.[$workflow][] | select(.head_sha == $commit and unbound($builder; $workflow; $events) == null)]
  | max_by(.id) as $run | (($run.run_started_at // "" | try fromdateiso8601 catch 0) + $stale > $now) as $young
  | "only a new commit the owner accepts can carry its change" as $replacement
  | if $run == null then ["refused", "GitHub lists no admitted run of \($workflow) for it: "
      + if $commit == $head and ($events | test("workflow_dispatch")) then "a dispatch of \($workflow) on main, "
        + "while it is the head and if the workflow takes one, can run it" else $replacement end]
    elif $run.status != "completed" then [if $young then "notice" else "refused" end,
      "run \($run.id) of \($workflow) is \($run.status) since \($run.run_started_at): "
      + if $young then "it waits for that run" else "an operator inspects its queue or job" end]
    else ["refused", "run \($run.id) of \($workflow) concluded \($run.conclusion): once its cause is resolved, "
      + "a full re-run of it, where GitHub still allows one, can give it a successful run; otherwise \($replacement)"]
    end | @tsv'
readonly RUNS_SHAPE=".workflow_runs | type == \"array\" and all(.[]; (.id | $IDENTIFIER) and (.head_sha | $HEX40)
  and all(.created_at, .updated_at, .run_started_at; $TIME))"
# One commit's runs whole (A18 §3): all of its SHA, as many as counted, each once, and none the
# listing gives another commit or a later attempt.
readonly TARGETED='.workflow_runs as $runs | .total_count == ($runs | length) and all($runs[]; .head_sha == $sha)
  and ($runs | map(.id) | length == (unique | length)) and all($listed[0][$workflow][] as $seen | $runs[]
    | select(.id == $seen.id) | [$seen, .]; .[0].head_sha == $sha and (.[0].run_attempt // 1) <= (.[1].run_attempt // 1))'
readonly ARTIFACTS_SHAPE="(.artifacts | type == \"array\" and all(.[]; (.id | $IDENTIFIER) and (.name | type == \"string\")
  and (.size_in_bytes | $COUNT) and (.expired | type == \"boolean\")
  and (.created_at | $TIME)
  and (.workflow_run.id | type == \"number\") and (.workflow_run.head_sha | type == \"string\")
  and (.digest | type == \"string\" or type == \"null\")))
  and (.total_count | $COUNT) and .total_count >= (.artifacts | length)"

declare -A ARG=() OWNER=() CHECKS=() EVENTS=() WORKFLOWS=() NAMES_OF=() HELD=() DUAL=() ACCEPTED=() EQUIVALENT=()
declare -a BUILDERS=()
MODE=pass WORDS='[]' STAGE_PREFIX="" HARBOR_AUTHORITY="" SOURCE_AUTHORITY="" RESTORE_PEER_AUTHORITY="" PEER_FOLLOWER=false

function die() {
  printf '%s\n' "$*" >&2
  exit 1
}

function usage() {
  printf '%s\n' \
    'Usage: deliver.sh survey --table FILE --work DIRECTORY --mirror-authfile FILE [--restore [--restore-commit SHA [--restore-digests FILE]]]' \
    '       deliver.sh fetch  --table FILE --work DIRECTORY --github-token-file FILE [--github-api URL]' \
    '       deliver.sh import --table FILE --work DIRECTORY --harbor-authfile FILE [--restore]' \
    '       deliver.sh mirror --table FILE --work DIRECTORY --mirror-authfile FILE' \
    "The delivery table holds one line per key, builder at least once: ${TABLE_KEYS[*]}" \
    'An optional profile NAME dual line selects the dual image profile for a table name.' \
    'An optional source-registry AUTHORITY line sets the producer registry named in descriptors and receipts.' \
    'An optional restore-peer-registry AUTHORITY line admits peer records in explicit restore mode, enables peer-follower passes when it matches a non-local source-registry, and admits peer-staged promotion when paired with stage.' \
    'An optional stage PREFIX line enables Harbor LAN staging under the harbor authority (or restore-peer-registry when declared).' \
    'An optional accept NAME:TAG DIGEST line accepts the hold on that tag while only one registry serves it at DIGEST.' \
    'An optional accept-equivalent NAME:TAG HARBOR MIRROR line accepts that conflict while the indexes differ only in child zstd annotations.'
}

# One word of the pass: on standard error as it is decided, and in the step's file.
function word() { # kind set text [fence]
  printf '%s\n' "$3" >&2
  WORDS="$(jq -c --arg kind "$1" --arg set "$2" --rawfile text <(printf '%s' "$3") --argjson fence "${4:-false}" \
    '. + [{kind: $kind, set: ($set | select(. != "") // null), text: $text} + (if $fence then {fence: true} else {} end)]' <<< "$WORDS")"
  if [[ "$1" == held || "$1" == accepted ]]; then HELD["$2"]="$1"; fi
}

# F16: a pending commit's record held, with why no run binds it again; accepted when no run was
# refused and the table accepts, at the digest Harbor serves, every record Harbor lists for the set
# and the mirror lacks, whether survey pulled it or not.
function hold_record() { # set why [refusal]
  local kind=held settle="held, nothing written; an operator decides whether it stands"
  if [[ -z "${3:-}" ]] && jq -e --arg tag "${1#*@}.delivery" --argjson names "${NAMES_OF[${1%@*}]}" --argjson accepted "$(accepted_json)" '
    [.repositories | to_entries[] | select(.key | IN($names[])) | .key as $name | .value
      | select((.harbor | has($tag)) and (.mirror | has($tag) | not)) | {name: $name, digest: .harbor[$tag]}]
    | length > 0 and all(.[]; $accepted["\(.name):\($tag)"] == .digest)' "$WORK/survey.json" > /dev/null; then
    kind=accepted settle="$ACCEPTED_TEXT"
  fi
  word "$kind" "$1" "$1: Harbor holds a delivery record the mirror lacks, and no run binds it again ($2): $settle"
}

function accepted_json() {
  local tag
  for tag in "${!ACCEPTED[@]}"; do printf '%s\t%s\n' "$tag" "${ACCEPTED[$tag]}"; done |
    jq -Rn '[inputs | split("\t") | {(.[0]): .[1]}] | add // {}'
}

# A file written beside its final name and moved into place whole: what jq prints.
function replace() { # file, then jq's arguments
  local file="$1"
  shift
  jq "$@" > "$file.tmp"
  mv -f -- "$file.tmp" "$file"
}

function sha256() {
  local hex _
  read -r hex _ < <(sha256sum -- "$1")
  printf 'sha256:%s' "$hex"
}

# A producer's document has one object, no repeated key, and then the caller's field checks.
function document_fault() { # file [noun program]
  jq -nr --slurpfile document "$1" --stream --arg noun "${2:-}" '
    if '"$ONE"' and ($document[0] | type) == "object"
    then $document[0] | ('"${3:-empty}"') else error("\($noun) is not one JSON object") end' -- "$1" 2> /dev/null
}

function arguments() {
  local step="$1" flag
  shift
  while (($#)); do
    flag="$1"
    if [[ " ${STEP_FLAGS[$step]} " != *" $flag "* ]]; then
      [[ "$CREDENTIALS" != *" $flag "* ]] ||
        die "$flag is not $step's: each command holds its own credential alone"
      die "Unknown argument: $flag"
    fi
    if [[ "$flag" == --restore ]]; then
      MODE=restore
      shift
      continue
    fi
    (($# >= 2)) || die "$flag requires a value."
    ARG["$flag"]="$2"
    shift 2
  done
  if [[ -v 'ARG[--restore-commit]' && ("$MODE" != restore || ! "${ARG["--restore-commit"]}" =~ ^$COMMIT$) ]]; then
    die "--restore-commit requires --restore and a full commit SHA"
  fi
  if [[ -v 'ARG[--restore-digests]' && ! -v 'ARG[--restore-commit]' ]]; then
    die "--restore-digests requires --restore-commit"
  fi
}

function read_table() {
  local path="$1" line key candidate n=0 name repository mirror="" project="" ev
  local -a names evs
  local -A seen=() seen_events=() registries=()
  while IFS= read -r line || [[ -n "$line" ]]; do
    n=$((n + 1)) key=""
    if [[ "$line" =~ $PROFILE_ROW ]]; then
      name="${BASH_REMATCH[1]}"
      [[ ! -v "DUAL[$name]" ]] || die "the delivery table $path names a profile for $name twice: nothing read"
      DUAL["$name"]=1
      continue
    fi
    if [[ "$line" =~ $REGISTRY_ROW ]]; then
      key="${BASH_REMATCH[1]}"
      [[ ! -v "registries[$key]" ]] || die "the delivery table $path names $key twice: nothing read"
      registries["$key"]="${BASH_REMATCH[2]}"
      continue
    fi
    if [[ "$line" =~ $ACCEPT_ROW ]]; then
      [[ ! -v "ACCEPTED[${BASH_REMATCH[1]}]" ]] || die "the delivery table $path accepts ${BASH_REMATCH[1]} twice: nothing read"
      ACCEPTED["${BASH_REMATCH[1]}"]="${BASH_REMATCH[4]}"
      continue
    fi
    if [[ "$line" =~ $EQUIVALENT_ROW ]]; then
      [[ ! -v "EQUIVALENT[${BASH_REMATCH[1]}]" ]] || die "the delivery table $path accepts ${BASH_REMATCH[1]} twice: nothing read"
      EQUIVALENT["${BASH_REMATCH[1]}"]="${BASH_REMATCH[4]} ${BASH_REMATCH[5]}"
      continue
    fi
    if [[ "$line" =~ $STAGE_ROW ]]; then
      [[ -z "$STAGE_PREFIX" ]] || die "the delivery table $path names stage twice: nothing read"
      STAGE_PREFIX="${BASH_REMATCH[1]}"
      continue
    fi
    for candidate in "${TABLE_KEYS[@]}"; do
      if [[ "$line" =~ ${TABLE_PATTERN[$candidate]} ]]; then
        key="$candidate"
        break
      fi
    done
    [[ -n "$key" ]] || die "the delivery table $path line $n is not one the publisher reads: nothing read"
    [[ "$key" == builder || ! -v "seen[$key]" ]] || die "the delivery table $path names $key twice: nothing read"
    seen["$key"]=1
    case "$key" in
      harbor) SCHEME="${BASH_REMATCH[1]}" HARBOR_AUTHORITY="${BASH_REMATCH[2]}" HARBOR="${BASH_REMATCH[2]}/${BASH_REMATCH[4]}" project="${BASH_REMATCH[4]}" ;;
      mirror) mirror="${BASH_REMATCH[1]}" ORG="${BASH_REMATCH[3]}" MIRROR_READER="${BASH_REMATCH[4]}" ;;
      max-archive-bytes) MAX_BYTES="${BASH_REMATCH[1]}" ;;
      stale-after) STALE_AFTER="${BASH_REMATCH[1]}" ;;
      cluster) CLUSTER="${BASH_REMATCH[1]}" ;;
      images) FETCH_IMAGE="${BASH_REMATCH[1]}" COPY_IMAGE="${BASH_REMATCH[2]}" ;;
      builder)
        repository="${BASH_REMATCH[1]}"
        [[ ! -v "seen[$repository]" ]] || die "the delivery table $path names $repository twice: nothing read"
        seen["$repository"]=1 && BUILDERS+=("$repository")
        CHECKS["$repository"]="${BASH_REMATCH[3]}"
        WORKFLOWS["$repository"]="${BASH_REMATCH[2]} ${BASH_REMATCH[3]%none}" EVENTS["$repository"]="${BASH_REMATCH[4]}"
        seen_events=()
        IFS=, read -r -a evs <<< "${BASH_REMATCH[4]}"
        for ev in "${evs[@]}"; do
          [[ ! -v "seen_events[$ev]" ]] || die "the delivery table $path names event $ev twice: nothing read"
          seen_events["$ev"]=1
        done
        IFS=, read -r -a names <<< "${BASH_REMATCH[8]}"
        for name in "${names[@]}"; do
          [[ ! -v "OWNER[$name]" ]] || die "the delivery table $path names $name twice: nothing read"
          OWNER["$name"]="$repository"
        done
        NAMES_OF["$repository"]="$(jq -cn '$ARGS.positional' --args "${names[@]}")"
        ;;
    esac
  done < "$path"
  for key in "${TABLE_KEYS[@]}"; do
    [[ -v "seen[$key]" ]] || die "the delivery table $path has no $key line: nothing read"
  done
  for name in "${!DUAL[@]}"; do
    [[ -v "OWNER[$name]" ]] || die "the delivery table $path names a profile for unowned $name: nothing read"
  done
  for name in "${!ACCEPTED[@]}" "${!EQUIVALENT[@]}"; do
    [[ -v "OWNER[${name%%:*}]" ]] || die "the delivery table $path accepts a tag of unowned ${name%%:*}: nothing read"
  done
  MIRROR="$mirror/$project"
  SOURCE_AUTHORITY="${registries["source-registry"]:-$HARBOR_AUTHORITY}"
  BUILD_HARBOR="$SOURCE_AUTHORITY/$project"
  RESTORE_PEER_AUTHORITY="${registries["restore-peer-registry"]:-}"
  RESTORE_PEER_HARBOR="${RESTORE_PEER_AUTHORITY:+$RESTORE_PEER_AUTHORITY/$project}"
  PEER_FOLLOWER=false
  if [[ "$SOURCE_AUTHORITY" != "$HARBOR_AUTHORITY" && "$RESTORE_PEER_AUTHORITY" == "$SOURCE_AUTHORITY" ]]; then
    PEER_FOLLOWER=true
  fi
}

function prepare() {
  local step="$1" tool credential need predecessor mode arrays
  local -a tools needs
  ((BASH_VERSINFO[0] >= 5)) || die "bash 5 is required."
  read -r -a tools <<< "${STEP_TOOLS[$step]}"
  for tool in jq sha256sum stat mktemp "${tools[@]}"; do
    command -v "$tool" > /dev/null || die "$tool is required."
  done
  WORK="${ARG["--work"]:-}"
  [[ -n "$WORK" && -d "$WORK" && -O "$WORK" && -w "$WORK" && "$(cd -- "$WORK" && pwd -P)" == "$WORK" ]] ||
    die "--work must be an existing directory the caller owns, named by its canonical absolute path"
  credential="${STEP_FLAGS[$step]%% *}"
  for tool in "$credential" --table; do
    [[ -f "${ARG[$tool]:-}" && -r "${ARG[$tool]}" ]] || die "$tool must name a regular file the caller can read"
  done
  read_table "${ARG["--table"]}"
  [[ ! -e "$WORK/$step.json" ]] || die "$step has already run in $WORK: one pass runs each step once"
  read -r -a needs <<< "${STEP_NEEDS["$step:$MODE"]-}"
  for need in "${needs[@]}"; do
    IFS=: read -r predecessor mode arrays <<< "$need"
    jq -se --arg mode "$mode" --arg arrays "$arrays" 'length == 1 and (.[0]
      | type == "object" and ($mode == "any" or .mode == $mode)
        and (. as $document | all($arrays | split(",")[]; $document[.] | type == "array")))' \
      "$WORK/$predecessor.json" > /dev/null 2>&1 ||
      die "$step needs $predecessor.json from $predecessor, which has not run in $WORK: nothing read"
  done
  # A step stopped part-way left no file of its own, and nothing reads what it left.
  STEP_DIR="$WORK/$step"
  rm -rf -- "$STEP_DIR"
  mkdir -- "$STEP_DIR"
}

# skopeo, its standard error kept for the last line a refusal names. The harbor URL's scheme is the
# TLS mode of every read and write at both registries: http, which only a rehearsal uses, verifies
# nothing. One lost connection among hundreds must not end a pass, so a read is tried twice more; skopeo
# repeats no answer that says an image is absent or a key is refused. A copy is never tried again: it
# would replace a tag that another writer set after this pass found it absent.
function copy_tool() {
  local -a options=(--retry-times 2)
  [[ "$1" != copy ]] || options=()
  if [[ "$SCHEME" == http && "$1" == copy ]]; then
    options=(--src-tls-verify=false --dest-tls-verify=false)
  elif [[ "$SCHEME" == http ]]; then
    options+=(--tls-verify=false)
  fi
  registry_tool skopeo "$1" "${options[@]}" "${@:2}"
}

function registry_tool() { # command
  local status=0 line
  "$@" 2> "$STEP_DIR/tool.err" < /dev/null || status=$?
  LAST=""
  while IFS= read -r line; do LAST="$line"; done < "$STEP_DIR/tool.err"
  # The query of a layer's address is its signature.
  while [[ "$LAST" =~ \?[^[:space:]\"]* ]]; do LAST="${LAST/"${BASH_REMATCH[0]}"/}"; done
  return "$status"
}

# An image is whole for a reader who gets its manifests and configurations and is told that every layer
# stands. skopeo can learn that of a layer only by downloading it. A registry that is wrong about a layer
# delays the machine that pulls it, which hashes every byte. crane goes by the label of each answer, and
# passes one labelled an index that names no image: asked for a platform, it refuses that one, but checks
# a single image of a true index, so the verified manifest names each here.
function image_stands() { # digest manifest
  local images="$1" image
  local -a tls=()
  [[ "$SCHEME" != http ]] || tls=(--insecure)
  if is_index "$2"; then
    images="$(jq -er '.manifests[].digest' "$2")" || return
  else
    LAST="$(document_fault "$2" "its manifest" "($EXACT)"' // (select((.manifests // []) != []) | "its manifest names other images")')" ||
      LAST="its manifest is not one JSON object"
    [[ -z "$LAST" ]] || return 1
  fi
  while IFS= read -r image; do
    REGISTRY_AUTH_FILE="$KEYS" registry_tool crane validate --fast --platform linux/amd64 "${tls[@]}" --remote "$IMAGE@$image" \
      > /dev/null || return
  done <<< "$images"
}

# Registry reads, with the table's reader form selected only for member verification pulls.
function side() { # side name [reader]
  case "$1" in
    harbor) SIDE=Harbor IMAGE="$HARBOR/$2" KEYS="" READ=(--no-creds) SOURCE=(--src-no-creds) WHO='a reader' ;;
    mirror)
      SIDE="the mirror" IMAGE="$MIRROR/$2" KEYS="${ARG["--mirror-authfile"]}"
      READ=(--authfile "${ARG["--mirror-authfile"]}") SOURCE=(--src-authfile "${ARG["--mirror-authfile"]}")
      if [[ "${3:-}" == reader ]]; then
        READ=("${READER_READ[@]}") SOURCE=("${READER_SOURCE[@]}") WHO="$READER_WHO"
        [[ "$MIRROR_READER" == private ]] || KEYS=""
      fi
      ;;
  esac
}

function refused_by() {
  rm -rf -- "$STEP_DIR/manifests" # an answer may repeat the request's credential
  die "$SIDE refused $1 ($LAST): nothing more is read this pass"
}

function denied() { # the read's reference
  local line="${LAST,,}" image="${1,,}" suffix form
  image="${image#docker://}" suffix="${image##*/}"
  suffix="${suffix#"${suffix%%[:@]*}"}" image="${image%"$suffix"}"
  for form in "docker://$image$suffix" "manifest ${suffix#[:@]} in $image:" " ${image#*/}$suffix " " ${image#*/} "; do
    line="${line//"$form"/ }"
  done
  [[ "$line" =~ $DENIED ]]
}

# One pull token per batch. Only the table's host sees a credential, on stdin, never a redirect.
function manifests() {
  local host="${IMAGE%%/*}" repo="${IMAGE#*/}" endpoint="service/token?service=harbor-registry" basic="" token
  local scheme="$SCHEME"
  local -a request=(curl -q -s --fail --max-time 60 -H @-)
  LAST="no pull token"
  if [[ -n "$KEYS" ]]; then
    scheme=https endpoint="token?service=ghcr.io"
    basic="$(jq -er --arg host "$host" '.auths[$host].auth | select(test("\\A[A-Za-z0-9+/]+=*\\z"))' "$KEYS" 2> /dev/null)" || return
    basic="Authorization: Basic $basic"
  elif [[ -f "/etc/containers/certs.d/$host/ca.crt" ]]; then
    request+=(--cacert "/etc/containers/certs.d/$host/ca.crt")
  fi
  token="$(printf '%s\n' "$basic" | "${request[@]}" --max-filesize 65536 -w '\n%{http_code}' "$scheme://$host/$endpoint&scope=repository:$repo:pull" |
    jq -esr 'select(length == 2 and .[1] == 200) | .[0].token | select(test("\\A[A-Za-z0-9._~+/-]+=*\\z"))' 2> /dev/null)" || return
  LAST="an unreadable answer"
  local base="$scheme://$host/v2/$repo/manifests/"
  printf 'Authorization: Bearer %s\n' "$token" | "${request[@]}" --max-filesize 4194304 --parallel --parallel-immediate --parallel-max 32 \
    -H "Accept: $OCI_MANIFEST, $OCI_INDEX, application/vnd.docker.distribution.manifest.v2+json, application/vnd.docker.distribution.manifest.list.v2+json" \
    --remote-name-all --output-dir "$STEP_DIR/manifests" -w '%{url_effective} %{http_code} %{exitcode} [%header{content-encoding:all:|}] %header{docker-content-digest:all:|}\n' "${@/#/$base}"
}
function read_side() { # side name [again]
  local tag url code encoding digest try status=0 gone="" dir="$STEP_DIR/manifests"
  local -a tags lost whole=() served=()
  local -A answers=()
  side "$1" "$2"
  copy_tool list-tags "${READ[@]}" "docker://$IMAGE" > "$STEP_DIR/tags.json" || status=$?
  if ((status)); then
    denied "$IMAGE" || [[ ! "${LAST,,}" =~ $ABSENT ]] || return 0
    refused_by "$IMAGE"
  fi
  LAST="an unreadable tag list"
  jq -sr --arg commit "${ARG["--restore-commit"]:-}" '
    if length == 1 and (.[0] | has("Tags")) and (.[0].Tags | . == null or (type == "array" and all(.[]; test("\\A[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}\\z"))))
    then .[0].Tags // [] | unique[] | select($commit == "" or . == $commit or . == ($commit + ".delivery"))
    else error("tags") end' "$STEP_DIR/tags.json" > "$STEP_DIR/tags" 2> /dev/null || refused_by "$IMAGE"
  mapfile -t tags < "$STEP_DIR/tags"
  mkdir -m 700 -- "$dir"
  : > "$STEP_DIR/digests"
  if ((${#tags[@]} > 1)); then
    # Tries are made here: curl 8.18 hangs when it retries a lost connection among parallel ones, and a
    # retried token request would leave the failed answer in the pipe.
    for try in 0 1 2; do
      lost=()
      for tag in "${tags[@]}"; do
        [[ "${answers[$tag]-}" == [234]?? && "${answers[$tag]}" != 429 ]] || lost+=("$tag")
      done
      ((${#lost[@]})) || break
      sleep "$try"
      manifests "${lost[@]}" > "$dir/.answers" || :
      while read -r url code status encoding digest; do
        tag="${url##*/}" answers["${url##*/}"]="$code"
        if [[ "$status" != 0 && "$status" != 22 ]]; then
          answers["$tag"]="$code, curl $status"
        elif [[ "$code" == 200 && ! "$encoding $digest" =~ ^\[\]\ sha256:[0-9a-f]{64}$ ]]; then
          answers["$tag"]="200 without a digest, or encoded"
        elif [[ "$code" == 200 ]]; then
          whole+=("$tag")
          printf '%s  %s\n' "${digest#sha256:}" "$tag" >> "$STEP_DIR/digests"
        fi
      done < "$dir/.answers"
    done
    ((${#answers[@]} == ${#tags[@]})) || refused_by "$IMAGE"
    LAST="a manifest that is not whole, or not the one the registry names"
    ((${#whole[@]} == 0)) || (cd "$dir" && sha256sum --check --strict --status "$STEP_DIR/digests") || refused_by "$IMAGE"
    for tag in "${whole[@]}"; do # each by itself: jq joins what one file leaves open with the next
      jq -es 'length == 1 and (.[0] | type == "object")' "$dir/$tag" > /dev/null 2>&1 || refused_by "$IMAGE:$tag"
    done
  fi
  for tag in "${tags[@]}"; do
    case "${answers[$tag]-}" in
      200) ;;
      "" | 404)
        # Let skopeo distinguish a lost tag from a refusal, as for an individual read.
        status=0
        copy_tool inspect --raw "${READ[@]}" "docker://$IMAGE:$tag" > "$dir/$tag" || status=$?
        if ((status == 0)); then
          served+=("$tag")
        elif [[ "$MODE $1 ${3:-}" == "pass harbor " ]] && { ((status == 2)) || { ! denied "$IMAGE:$tag" && [[ "${LAST,,}" =~ $ABSENT ]]; }; }; then
          gone=true
        elif [[ "$1 $status" == "harbor 2" ]]; then
          printf '%s\n' "$LAST" >&2
          printf '%s\t\n' "$tag" >> "$STEP_DIR/digests"
        else
          refused_by "$IMAGE:$tag"
        fi
        ;;
      *) LAST="HTTP ${answers[$tag]}" refused_by "$IMAGE:$tag" ;;
    esac
  done
  LAST="an unreadable answer"
  ((${#served[@]} == 0)) || (cd "$dir" && sha256sum -- "${served[@]}") >> "$STEP_DIR/digests" || refused_by "$IMAGE"
  rm -rf -- "$dir"
  if [[ -n "$gone" ]]; then
    read_side "$1" "$2" again
    return
  fi
  REPOSITORIES="$(jq -c --arg name "$2" --arg side "$1" --rawfile digests "$STEP_DIR/digests" '.[$name][$side] = ($digests
    | [splits("\n") | select(. != "") | if endswith("\t") then {key: rtrimstr("\t"), value: null}
      else split("  ") | {key: .[1], value: ("sha256:" + .[0])} end] | sort_by(.key) | from_entries)' <<< "$REPOSITORIES")"
}

function set_of() { # name tag
  if [[ "$2" =~ $COMMIT_TAG ]]; then
    printf '%s@%s' "${OWNER[$1]}" "${BASH_REMATCH[1]}"
  else
    printf '%s:%s' "$1" "$2"
  fi
}

function manifest_bounds() { # manifest kind
  jq -r --arg max "$MAX_BYTES" --arg kind "$2" --arg delivery "$DELIVERY_TYPE" --arg receipt "$RECEIPT_TYPE" \
    --arg empty "$EMPTY_DIGEST" "$BOUNDS" "$1" 2> /dev/null
}

function survey_refused() { # name tag text
  local fence=false
  if [[ "$2" =~ $RECORD_TAG ]]; then fence=true; fi
  word refused "$(set_of "$1" "$2")" "$3" "$fence"
}

# A pull bounded before any blob moves, for restores and records alike: its layout joins the list.
function bounded_pull() { # side name tag reference list
  local name="$2" tag="$3" fault="" kind=other digest="" directory dual=false FAULT CLOSURE
  local -a platforms=()
  side "$1" "$name"
  directory="$STEP_DIR/pull/$name/$tag"
  [[ "$MODE" == pass || "$tag" =~ $COMMIT_TAG ]] || fault="its tag names no commit"
  if [[ -z "$fault" ]]; then
    copy_tool inspect --raw "${READ[@]}" "docker://$IMAGE$4" > "$STEP_DIR/manifest" || refused_by "$IMAGE$4"
    digest="$(sha256 "$STEP_DIR/manifest")"
    [[ ! "$tag" =~ ^$COMMIT$ ]] || kind=image
    [[ ! "$tag" =~ $RECORD_TAG ]] || kind=record
    fault="$(document_fault "$STEP_DIR/manifest" "its manifest" "$EXACT")" || fault="its manifest is not one JSON object"
    if [[ -z "$fault" && "$digest" != "${4#@}" ]]; then
      fault="the manifest does not hash to ${4#@}"
    elif [[ -z "$fault" && "$kind" == image ]] && is_index "$STEP_DIR/manifest"; then
      dual=true platforms=(--all)
      registry_dual "$STEP_DIR/manifest" "$digest"
      fault="$FAULT"
    fi
    [[ -n "$fault" || "$dual" == true ]] || fault="$(manifest_bounds "$STEP_DIR/manifest" "$kind")" ||
      fault="its manifest is not an OCI image manifest"
  fi
  if [[ -z "$fault" && "$dual" == false ]]; then
    # A read that fails once the manifest has been read refuses the tag, and the survey reads on.
    copy_tool inspect --raw --config "${READ[@]}" "docker://$IMAGE@$digest" > "$STEP_DIR/config" ||
      fault="the copy tool could not pull it ($LAST)"
    [[ -n "$fault" ]] || fault="$(document_fault "$STEP_DIR/config" "its config" "${CONFIG_PROGRAM[$kind]}")" ||
      fault="its config is not one JSON object"
  fi
  if [[ -z "$fault" ]]; then
    mkdir -p -- "$directory"
    copy_tool copy "${platforms[@]}" --preserve-digests "${SOURCE[@]}" "docker://$IMAGE@$digest" "oci:$directory" > /dev/null ||
      fault="the copy tool could not pull it ($LAST)"
    [[ -n "$fault" ]] || document_fault "$directory/index.json" || fault="index.json is not one JSON object"
    [[ -n "$fault" ]] || jq -e --arg digest "$digest" '[.manifests[].digest] == [$digest]' "$directory/index.json" \
      > /dev/null 2>&1 || fault="the copy changed its digest"
    if [[ -z "$fault" && "$dual" == true ]]; then
      verify_copied_dual "$directory" "$digest"
      fault="$FAULT"
    fi
  fi
  if [[ -n "$fault" ]]; then
    rm -rf -- "$directory"
    survey_refused "$name" "$tag" "$IMAGE:$tag: $fault, outside the bounds a restore may copy: refused"
    return 0
  fi
  PULLS["$5"]="$(jq -c --arg name "$name" --arg tag "$tag" --arg digest "$digest" --arg layout "$directory" \
    --arg list "$5" '. + [{name: $name} + (if $list == "records" then {commit: $tag[:40]} else {tag: $tag} end)
      + {digest: $digest, layout: $layout}]' <<< "${PULLS[$5]}")"
}

# Both indexes read again by digest, each one JSON object hashing to its digest, equal but for annotations.
function equivalent_indexes() { # name Harbor digest mirror digest
  local side digest file
  local -a files=()
  for side in harbor mirror; do
    digest="$2" file="$STEP_DIR/equivalent-$side"
    [[ "$side" == harbor ]] || digest="$3"
    side "$side" "$1"
    copy_tool inspect --raw "${READ[@]}" "docker://$IMAGE@$digest" > "$file" && [[ "$(sha256 "$file")" == "$digest" ]] &&
      document_fault "$file" > /dev/null && is_index "$file" || return 1
    files+=("$file")
  done
  jq -es 'map(.manifests[] |= (del(.annotations."io.github.containers.compression.zstd") | with_entries(select(.key != "annotations" or .value != {})))) | .[0] == .[1]' "${files[@]}" > /dev/null
}

# survey (4.1, 6): both registries read, each tag decided, and what import and fetch need pulled.
function survey() {
  local name tag harbor mirror hs ms retired digest held_set commit="${ARG["--restore-commit"]:-}"
  local known approved="" file fault missing
  local -a names
  local -A PULLS=([restores]='[]' [records]='[]')
  REPOSITORIES='{}'
  known="$(jq -cn '$ARGS.positional | sort' --args "${!OWNER[@]}")"
  if [[ -v 'ARG[--restore-digests]' ]]; then
    file="${ARG["--restore-digests"]}"
    if [[ ! -f "$file" || ! -r "$file" ]] || ! fault="$(document_fault "$file")" || [[ -n "$fault" ]] ||
      ! approved="$(jq -ce --argjson known "$known" 'select(length > 0 and all(to_entries[];
        .key as $name | ($known | index($name)) != null
        and (.value | type == "string" and test("\\Asha256:[0-9a-f]{64}\\z"))))' "$file")"; then
      die "--restore-digests must be one nonempty JSON object mapping table image names to SHA-256 digests"
    fi
    known="$(jq -c 'keys' <<< "$approved")"
  fi
  mapfile -t names < <(jq -r '.[]' <<< "$known")
  for name in "${names[@]}"; do
    REPOSITORIES="$(jq -c --arg name "$name" '.[$name] = {harbor: {}, mirror: {}}' <<< "$REPOSITORIES")"
    read_side harbor "$name"
    read_side mirror "$name"
  done
  if [[ -n "$approved" ]]; then
    missing="$(jq -r --arg commit "$commit" --argjson approved "$approved" '
      . as $repositories | [$approved | to_entries[] | $repositories[.key] as $repo |
        select((($repo.harbor | has($commit)) and $repo.harbor[$commit] != .value) or
          ($repo.mirror[$commit] != null and $repo.mirror[$commit] != .value) or
          ($repo.harbor[$commit] == null and $repo.mirror[$commit] == null)) |
        "\(.key)@\(.value)"] | join(", ")' <<< "$REPOSITORIES")"
    [[ -z "$missing" ]] || die "$commit has images not available at the approved digest: $missing"
  elif [[ -n "$commit" ]] && ! jq -e --arg commit "$commit" 'any(.[]; .harbor[$commit] != null or
    (.mirror[$commit] != null and (.harbor | has($commit) | not)))' <<< "$REPOSITORIES" > /dev/null; then
    die "$commit has no readable Harbor image or restorable mirror image in this delivery table"
  fi
  for name in "${names[@]}"; do
    while IFS=$'\t' read -r tag hs harbor ms mirror retired; do
      case "$MODE $hs $ms" in
        "pass served served" | "restore served served")
          if [[ "$harbor" == "$mirror" ]]; then
            :
          elif [[ "$MODE" == pass && "${EQUIVALENT["$name:$tag"]:-}" == "$harbor $mirror" ]] && equivalent_indexes "$name" "$harbor" "$mirror"; then
            word accepted "$(set_of "$name" "$tag")" "$HARBOR/$name:$tag is $harbor in Harbor and $mirror in the mirror, \
indexes that differ only in child zstd annotations: $ACCEPTED_TEXT"
          else
            word held "$(set_of "$name" "$tag")" "$HARBOR/$name:$tag is $harbor in Harbor and $mirror in the mirror: held, \
nothing written; an operator decides which digest stands and deletes the tag at the other registry"
          fi
          ;;
        "pass lost served") bounded_pull mirror "$name" "$tag" "@$mirror" restores ;;
        "pass lost absent")
          survey_refused "$name" "$tag" \
            "$HARBOR/$name:$tag: Harbor lists it and neither Harbor nor the mirror serves it: lost"
          ;;
        "pass absent served")
          if [[ "$retired" == true ]]; then
            :
          elif [[ "${ACCEPTED["$name:$tag"]:-}" == "$mirror" ]]; then
            word accepted "$(set_of "$name" "$tag")" "$HARBOR/$name:$tag is $mirror in the mirror and Harbor does not \
list it: $ACCEPTED_TEXT"
          elif [[ "$PEER_FOLLOWER" == true && "$tag" =~ $COMMIT_TAG && ! -v "ACCEPTED[$name:$tag]" ]]; then
            bounded_pull mirror "$name" "$tag" "@$mirror" restores
          else
            word held "$(set_of "$name" "$tag")" "$HARBOR/$name:$tag is $mirror in the mirror and Harbor does not \
list it: held, nothing written; an operator restores it into Harbor, because the mirror may hold the last copy"
          fi
          ;;
        "restore absent served") bounded_pull mirror "$name" "$tag" "@$mirror" restores ;;
        "pass served absent" | "restore served absent" | "restore lost served" | "restore lost absent") ;;
      esac
    done < <(jq -r --arg name "$name" --arg retired "$RETIRED_TAG" '.[$name] as $r
      | ($r.harbor | with_entries(select(.key | test($retired) | not))) + $r.mirror | keys[] as $tag
      | [$tag, ($r.harbor | if has($tag) then (if .[$tag] then "served", .[$tag] else "lost", "-" end) else "absent", "-" end),
         ($r.mirror | if has($tag) then "served", .[$tag] else "absent", "-" end),
         ($r.harbor[$tag + ".retired"] | . != null and . == $r.harbor[$tag + ".delivery"]
           and . == $r.mirror[$tag + ".delivery"])] | @tsv' <<< "$REPOSITORIES")
  done
  # Each region says it for itself: no later step sees the tag, so none copies it to the mirror.
  REPOSITORIES="$(jq -c --arg retired "$RETIRED_TAG" \
    'map_values(.harbor |= with_entries(select(.key | test($retired) | not)))' <<< "$REPOSITORIES")"
  if [[ -n "$approved" ]]; then
    missing="$(jq -r --arg commit "$commit" --argjson approved "$approved" --argjson restores "${PULLS[restores]}" '
      . as $repositories | [$approved | to_entries[] as $image |
        select($repositories[$image.key].harbor[$commit] != $image.value and
          (any($restores[]; .name == $image.key and .tag == $commit and .digest == $image.value) | not)) |
        "\($image.key)@\($image.value)"] | join(", ")' <<< "$REPOSITORIES")"
    [[ -z "$missing" ]] || die "$commit could not stage all approved images: $missing"
  fi
  if [[ "$MODE" == pass ]]; then
    while IFS=$'\t' read -r name tag digest; do
      held_set="$(set_of "$name" "$tag")"
      case "${HELD[$held_set]:-}" in
        "") bounded_pull harbor "$name" "$tag" "@$digest" records ;;
        accepted)
          if [[ "${ACCEPTED["$name:$tag"]:-}" == "$digest" ]]; then
            word accepted "$held_set" "$HARBOR/$name:$tag is $digest in Harbor and the mirror lacks it: $ACCEPTED_TEXT"
          else
            word held "$held_set" "$HARBOR/$name:$tag is $digest in Harbor and the mirror lacks it, and the delivery \
table does not accept it: held, nothing written; an operator decides whether it stands"
          fi
          ;;
      esac
    done < <(jq -r --arg record "$RECORD_TAG" 'to_entries[] | .key as $name | .value.mirror as $mirror | .value.harbor
      | to_entries[] | .key as $tag | select(($tag | test($record)) and .value != null and ($mirror | has($tag) | not))
      | [$name, .key, .value] | @tsv' <<< "$REPOSITORIES")
  fi
  rm -f -- "$STEP_DIR/tool.err" "$STEP_DIR/tags.json" "$STEP_DIR/tags" "$STEP_DIR/answers" "$STEP_DIR/manifest" "$STEP_DIR/config"
  replace "$WORK/survey.json" -n --arg mode "$MODE" --slurpfile repositories <(printf '%s' "$REPOSITORIES") \
    --slurpfile restores <(printf '%s' "${PULLS[restores]}") --slurpfile records <(printf '%s' "${PULLS[records]}") \
    --slurpfile words <(printf '%s' "$WORDS") \
    '{schema: 1, mode: $mode, repositories: $repositories[0], restores: $restores[0], records: $records[0], words: $words[0]}'
}

# One request to GitHub's API, whose token reaches curl on its standard input alone: the body in
# the file named, the status in STATUS, which reads `<code> (a rate limit)` for a rate limit (3.4)
# and `more bytes than its bound` past curl's --max-filesize; with PAGED set, a read that could run
# past one page, its Link header in LINK. A refused token or a failed transfer stops the pass.
function github() { # path output accept [curl arguments]
  local path="$1" output="$2" accept="$3" code=0 remaining retry token="" fields='%{http_code}\n%header{x-ratelimit-remaining}\n%header{retry-after}'
  shift 3
  [[ -z "${PAGED-}" ]] || fields+='\n%header{link}'
  IFS= read -r token < "${ARG["--github-token-file"]}" || :
  [[ -n "$token" ]] || die "GitHub read token unavailable: nothing changed this pass"
  STATUS="$(printf 'header = "Authorization: Bearer %s"\n' "$token" |
    curl -q --config - -sS -L --max-time 60 -H "Accept: $accept" -H 'X-GitHub-Api-Version: 2026-03-10' \
      -o "$output" -w "$fields" "$@" "$API$path")" || code=$?
  {
    IFS= read -r STATUS
    IFS= read -r remaining || :
    IFS= read -r retry || :
    IFS= read -r LINK || :
  } <<< "$STATUS"
  if [[ "$STATUS" == 429 || ("$STATUS" == 403 && ("$remaining" == 0 || -n "$retry")) ]]; then
    STATUS="$STATUS (a rate limit)"
  elif ((code == 63)) && [[ -z "${PAGED-}" || "$STATUS" == 2?? ]]; then
    STATUS="more bytes than its bound"
  elif ((code != 0 && code != 63)) || [[ "$STATUS" == 000 ]]; then
    die "GitHub answered nothing (curl exit $code) for $path: nothing changed this pass"
  elif [[ "$STATUS" == 401 || "$STATUS" == 403 ]]; then
    die "GitHub refused the read token ($STATUS): nothing read, nothing changed"
  fi
}

# F17 (3.4): what GitHub answered refuses a commit, or with the builder alone that builder's pass.
function unanswered() { # who path
  REFUSAL="$1: GitHub answered $STATUS for $2: refused"
}

# Whether a rate limit ended the pass of a builder whose own request it answered (F17, set null);
# LIMITED says where, and for which commit.
function limited() { # builder path [commit]
  [[ "$STATUS" == *"(a rate limit)" ]] || return 1
  unanswered "$1" "$2"
  word refused "" "$REFUSAL"
  LIMITED="$2${3:+ for $1@$3}"
}

function answered() { # path
  [[ "$STATUS" == 2?? ]] || die "GitHub answered $STATUS for $1: nothing changed this pass"
}

# A download (7.1, request 7): 404 refuses the commit (F17), a rate limit ends the builder's pass,
# and 410 is left to the caller.
function download() { # builder commit path file bound
  github "$3" "$4" application/vnd.github+json --max-time 900 --max-filesize "$5"
  case "$STATUS" in
    404) unanswered "$1@$2" "$3" ;;
    *"(a rate limit)") limited "$1" "$3" "$2" ;;
    410) ;;
    *) answered "$3" ;;
  esac
}

# A JSON answer of the shape the step reads, in ANSWER; under a rate limit, or a 404 with MISSING
# set, no body is read.
function github_json() { # path shape [jq arguments]
  github "$1" "$ANSWER" application/vnd.github+json
  [[ "$STATUS" == *"(a rate limit)" || ("$STATUS" == 404 && -n "${MISSING-}") ]] || readable "$@"
}

# The answer in ANSWER is one JSON value with no repeated key, of the shape the step reads.
function readable() { # path shape [jq arguments]
  local path="$1" shape="$2"
  shift 2
  answered "$path"
  jq -ne --stream --slurpfile document "$ANSWER" "$@" "$ONE and (\$document[0] | $shape)" "$ANSWER" > /dev/null 2>&1 ||
    die "GitHub answered an unreadable body for $path: nothing changed this pass"
}

# Update the builder's facts only after the validated answer agrees with every admitted type.
function admit() { # path jq projection
  local conflict
  jq -c --slurpfile answer "$ANSWER" 'try reduce ($answer[0] | '"$2"') as $fact (.;
    .[$fact.sha].type as $known | if $known != null and $known != $fact.type then
      error("\($fact.sha) (\([$known, $fact.type] | sort | join(", ")))")
    else .[$fact.sha] += ($fact | del(.sha)) end) catch {conflict: .}' "$facts" > "$facts.tmp"
  conflict="$(jq -r '.conflict // empty' "$facts.tmp")"
  [[ -z "$conflict" ]] || die "GitHub answered conflicting object types for $builder@${conflict%% *} at $1 ${conflict#* }: nothing changed this pass"
  mv -f -- "$facts.tmp" "$facts"
}

# The namespace and supplementary reads share the byte bound and preserve unsuccessful statuses.
function metadata() { # path
  PAGED=1 github "$1" "$ANSWER" application/vnd.github+json --max-filesize 1048576
}

function evidence() { # path object type
  ((READS < 8)) || return 1
  READS=$((READS + 1))
  metadata "$1"
  case "$STATUS" in
    2??)
      [[ "$2" == commit || -z "$LINK" ]] && return 0
      GAP="GitHub's $STATUS with a next page for $1"
      ;;
    404 | *"(a rate limit)" | "more bytes than its bound") GAP="GitHub's $STATUS for $1" ;;
    *) answered "$1" ;;
  esac
  return 1
}

# Whether a commit is qualified (7.2): OUTCOME, and the binding 7.3 would make in BINDING, or the
# refusal in REFUSAL and what a pending record's hold says in WHY.
function qualify() { # builder commit
  local builder="$1" commit="$2" path="/repos/$1/contents/.keroack/images.json?ref=$2" why="" run members verdict workflow
  local -a runs
  OUTCOME=unbuilt REFUSAL="" WHY="no bound run of ${LIST[0]}" BINDING=""
  mapfile -t runs < <(jq -c --arg workflow "${LIST[0]}" --arg commit "$commit" \
    '.[$workflow][] | select(.head_sha == $commit)' "$BOUND")
  ((${#runs[@]})) || return 0
  OUTCOME=refused
  github "$path" "$ANSWER" application/vnd.github.raw --max-filesize 1048576
  case "$STATUS" in
    *"(a rate limit)") limited "$builder" "$path" "$commit" ;;
    404) why="GitHub answered 404" ;;
    "more bytes than its bound") why="it is over 1048576 bytes" ;;
    *)
      answered "$path"
      document_fault "$ANSWER" || why="it is not one JSON object"
      [[ -n "$why" ]] || jq -e -f "$DESCRIPTOR" "$ANSWER" > /dev/null 2>&1 || why="descriptor.jq refuses it"
      ;;
  esac
  [[ -z "$why" ]] || REFUSAL="$builder@$commit: .keroack/images.json at this commit is absent or invalid ($why): refused"
  if [[ -n "$REFUSAL" ]]; then
    WHY="$REFUSAL"
    return 0
  fi
  members="$(jq -c --arg prefix "$BUILD_HARBOR/" '[.images | to_entries[]
    | {target: .key, repository: .value.repository, name: (.value.repository | ltrimstr($prefix)),
       dual: (.value | has("platforms"))}] | sort_by(.target)' "$ANSWER")"
  # Check each target in target order against repository ownership and its trusted profile.
  REFUSAL="$(jq -r --arg who "$builder@$commit" --arg builder "$builder" --arg prefix "$BUILD_HARBOR/" \
    --argjson names "${NAMES_OF[$builder]}" --argjson dual "$(jq -cn '$ARGS.positional' --args "${!DUAL[@]}")" '
    . as $members | first(to_entries[] | .key as $i | .value
      | "\($who) target \(.target): its descriptor sends it to \(.repository), "
      + (if .repository | startswith($prefix) | not then "outside \($prefix)"
         elif .name | IN($names[]) | not then "a name the table does not give \($builder)"
         else (.repository as $repository | first($members[:$i][] | select(.repository == $repository)
           | "where it also sends target \(.target)")) //
           (select(.dual != (.name | IN($dual[]))) | "which disagrees with the trusted image profile")
         end) + ": refused") // ""' <<< "$members")" WHY="$REFUSAL"
  [[ -z "$REFUSAL" ]] || return 0
  printf '{}' > "$STEP_DIR/artifacts.json"
  for run in "${runs[@]}"; do
    run="$(jq -r .id <<< "$run")" path="/repos/$builder/actions/runs/$run/artifacts?per_page=100"
    github_json "$path" "$ARTIFACTS_SHAPE"
    [[ "$STATUS" != *"(a rate limit)" ]] || limited "$builder" "$path" "$commit"
    # With MISSING, a run GitHub no longer answers for is this commit's refusal, not the pass's stop.
    [[ "$STATUS" != 404 ]] || REFUSAL="$builder@$commit run $run: GitHub answered 404 for $path, so this pass has no \
evidence of its archives: refused"
    # A run whose artifacts run past one page is refused (F12), the first in ascending id.
    [[ -n "$REFUSAL" ]] || REFUSAL="$(jq -r --arg who "$builder@$commit run $run" 'select(.total_count > (.artifacts
      | length)) | "\($who): GitHub lists \(.total_count) artifacts for it, more than one page: refused"' "$ANSWER")"
    if [[ -n "$REFUSAL" ]]; then
      WHY="$REFUSAL"
      return 0
    fi
    replace "$STEP_DIR/artifacts.json" -c --arg run "$run" --slurpfile answer "$ANSWER" '.[$run] = $answer[0].artifacts' \
      "$STEP_DIR/artifacts.json"
  done
  verdict="$(jq -c --arg builder "$builder" --arg commit "$commit" --arg workflow "${LIST[0]}" \
    --slurpfile runs <(printf '%s\n' "${runs[@]}") --argjson members "$members" --argjson max "$MAX_BYTES" \
    --argjson staged "$([[ -n "$STAGE_PREFIX" ]] && echo true || echo false)" "$CHOOSE" \
    "$STEP_DIR/artifacts.json")"
  OUTCOME="$(jq -r '.outcome // "unchecked"' <<< "$verdict")"
  if [[ "$OUTCOME" != unchecked ]]; then
    REFUSAL="$(jq -r .refusal <<< "$verdict")" WHY="$REFUSAL"
    return 0
  fi
  BINDING="$verdict" REFUSAL=""
  for workflow in "${LIST[@]:1}"; do
    run="$(jq -c --arg workflow "$workflow" --arg commit "$commit" \
      'first(.[$workflow][] | select(.head_sha == $commit)) // empty' "$BOUND")"
    WHY="no bound run of $workflow"
    [[ -n "$run" ]] || return 0
    BINDING="$(jq -c --slurpfile run <(printf '%s' "$run") '.checks = $run[0]' <<< "$BINDING")"
  done
  BINDING="$(jq -c '.checks //= null' <<< "$BINDING")" OUTCOME=qualified WHY=""
}

# Whether a descriptor's blob is present at the expected size and digest.
function check_blob() { # layout descriptor
  local digest size bytes path
  read -r digest size < <(jq -r '"\(.digest) \(.size)"' <<< "$2")
  path="$1/blobs/sha256/${digest#sha256:}"
  if [[ ! "$digest" =~ ^sha256:[0-9a-f]{64}$ || ! "$size" =~ ^[0-9]{1,15}$ || ! -f "$path" ]]; then
    FAULT="blob $digest is missing"
  elif bytes="$(stat -c %s -- "$path")" && ((bytes != size)); then
    FAULT="blob $digest has $bytes bytes, not $size"
  elif [[ "$(sha256 "$path")" != "$digest" ]]; then
    FAULT="blob $digest does not hash to its digest"
  fi
}

function is_index() { # manifest
  jq -e --arg index "$OCI_INDEX" 'objects | .mediaType == $index' "$1" > /dev/null 2>&1
}

function image_manifest_fault() { # manifest dual(boolean)
  jq -r --arg manifest "$OCI_MANIFEST" --argjson dual "$2" "$IMAGE_MANIFEST" "$1" 2> /dev/null
}

function source_link() { # config manifest
  [[ -n "$ORG" ]] || return 0
  jq -rn --arg org "$ORG" --slurpfile config "$1" --slurpfile manifest "$2" 'first(
    ($config[0] | getpath(["config", "Labels", "org.opencontainers.image.source"])?),
    ($manifest[0] | getpath(["annotations", "org.opencontainers.image.source"])?)
    | strings | select(test("^(https?://)?(www\\.)?github\\.com/" + $org + "(/|$)"; "i"))) // ""'
}

# Traverse only the admitted two leaves. In a registry, read immutable metadata before
# permitting the native copy to move layers. The descriptor set also seals the copied layout.
function dual_closure() { # root document, root descriptor, layout, [registry reference], [check-links]
  local root="$1" descriptor="$2" layout="$3" registry="${4:-}" check_links="${5:-}" item digest manifest config architecture
  local -a children=() documents=() configs=() objects=("$descriptor")
  FAULT="" CLOSURE=""
  if (($(stat -c %s -- "$root") > 4194304)); then
    FAULT="the root is not a bounded OCI index"
    return 0
  fi
  FAULT="$(document_fault "$root" "the index" "$EXACT")" || FAULT="the index is not one JSON object"
  [[ -z "$FAULT" ]] || return 0
  FAULT="$(jq -r --arg index "$OCI_INDEX" --arg manifest "$OCI_MANIFEST" "$DESCRIBED $RUNNABLE"'
    if .schemaVersion != 2 or .mediaType != $index or has("artifactType") or has("subject")
       or has("config") or has("layers") or (.manifests | type) != "array" then "the root is not an OCI index"
    elif any(.manifests[]; objects | has("urls")) then "a descriptor names external URLs"
    elif (.manifests | length) != 2
       or any(.manifests[]; (described and .mediaType == $manifest and (has("data") | not)
          and (.platform | runnable and (keys - ["architecture", "os", "variant"] == []))) | not)
       or ([.manifests[].platform.architecture] | sort) != ["amd64", "arm64"]
       or ([.manifests[].digest] | unique | length) != 2 then "the index does not name two runnable platforms"
    else "" end' "$root" 2> /dev/null)" || FAULT="the root is not an OCI index"
  [[ -z "$FAULT" ]] || return 0
  if [[ -z "$registry" || "$check_links" == check-links ]]; then
    LINK="$(source_link /dev/null "$root")"
    [[ -z "$LINK" ]] || return 0
  fi
  mapfile -t children < <(jq -c '.manifests[] | {mediaType, digest, size, architecture: .platform.architecture}' "$root")
  for item in "${children[@]}"; do
    digest="$(jq -r .digest <<< "$item")"
    manifest="$layout/blobs/sha256/${digest#sha256:}"
    if ! jq -e --arg max "$MAX_BYTES" '.size <= 4194304 and .size <= ($max | tonumber)' <<< "$item" > /dev/null; then
      FAULT="the manifest is not a bounded OCI image manifest"
      return 0
    fi
    if [[ -n "$registry" ]] && ! copy_tool inspect --raw "${READ[@]}" "$registry@$digest" > "$manifest"; then
      FAULT="the copy tool could not pull it ($LAST)"
      return 0
    fi
    check_blob "$layout" "$item"
    [[ -z "$FAULT" ]] || return 0
    FAULT="$(document_fault "$manifest" "the manifest" "$EXACT")" || FAULT="the manifest is not one JSON object"
    [[ -n "$FAULT" ]] || FAULT="$(image_manifest_fault "$manifest" true)" || FAULT="the manifest is not an OCI image manifest"
    [[ -z "$FAULT" ]] || return 0
    objects+=("$item")
    mapfile -t -O "${#objects[@]}" objects < <(jq -c '.config, .layers[] | {mediaType, digest, size}' "$manifest")
    documents+=("$manifest")
    configs+=("$(jq -c '.config | {mediaType, digest, size}' "$manifest")")
  done
  CLOSURE="$(printf '%s\n' "${objects[@]}" | jq -sc '
    map({mediaType, digest, size}) | group_by(.digest) | map(unique)')"
  FAULT="$(jq -r --arg max "$MAX_BYTES" 'first(
    (.[] | select(length != 1) | "blob \(.[0].digest) has conflicting descriptors"),
    (map(.[0].size) | add | select(. > ($max | tonumber)) | "its blobs hold \(.) bytes, over \($max)")
    ) // ""' <<< "$CLOSURE")"
  [[ -z "$FAULT" ]] || return 0
  CLOSURE="$(jq -c 'map(.[0])' <<< "$CLOSURE")"
  if [[ -z "$registry" ]]; then check_closure "$layout"; fi
  [[ -z "$FAULT" ]] || return 0
  for item in "${!children[@]}"; do
    descriptor="${configs[$item]}"
    config="$layout/blobs/sha256/$(jq -r '.digest[7:]' <<< "$descriptor")"
    if [[ -n "$registry" ]]; then
      digest="$(jq -r .digest <<< "${children[$item]}")"
      if ! copy_tool inspect --raw --config "${READ[@]}" "$registry@$digest" > "$config"; then
        FAULT="the copy tool could not pull it ($LAST)"
        return 0
      fi
      check_blob "$layout" "$descriptor"
      [[ -z "$FAULT" ]] || return 0
    fi
    architecture="$(jq -r .architecture <<< "${children[$item]}")"
    FAULT="$(document_fault "$config" "the config" "$RUNNABLE"' ('"$EXACT"') // (
      select((runnable and .architecture == "'"$architecture"'") | not)
      | "its platform is \(.os)/\(.architecture)\(if has("variant") then "/\(.variant)" else "" end)")')" ||
      FAULT="the config is not one JSON object"
    [[ -z "$FAULT" ]] || return 0
    if [[ -z "$registry" || "$check_links" == check-links ]]; then
      LINK="$(source_link "$config" "${documents[$item]}")"
      [[ -z "$LINK" ]] || return 0
    fi
  done
}

function check_closure() { # layout; CLOSURE names one descriptor per digest
  local descriptor
  while IFS= read -r descriptor; do
    check_blob "$1" "$descriptor"
    [[ -z "$FAULT" ]] || break
  done < <(jq -c '.[]' <<< "$CLOSURE")
}

function registry_dual() { # root document digest
  local scratch="$STEP_DIR/dual" descriptor
  mkdir -p -- "$scratch/blobs/sha256"
  descriptor="$(jq -cn --arg mediaType "$OCI_INDEX" --arg digest "$2" --argjson size "$(stat -c %s -- "$1")" \
    '{mediaType: $mediaType, digest: $digest, size: $size}')"
  dual_closure "$1" "$descriptor" "$scratch" "docker://$IMAGE"
  rm -rf -- "$scratch"
}

function verify_copied_dual() { # layout digest
  local root
  FAULT=""
  root="$(jq -c --arg digest "$2" '.[] | select(.digest == $digest)' <<< "$CLOSURE")"
  if ! document_fault "$1/index.json" "index.json" "$EXACT" | jq -e -s 'length == 0' > /dev/null ||
    ! jq -e --argjson root "$root" '.schemaVersion == 2 and (.manifests | length) == 1 and
      (.manifests[0] | {mediaType, digest, size} == $root and (has("urls") or has("data") or has("platform") | not))' \
      "$1/index.json" > /dev/null 2>&1; then
    FAULT="the copy changed its index descriptor"
  else
    check_closure "$1"
  fi
}

# The archive's OCI layout (7.3, step 5): FAULT names what is wrong, the first of a closed list, and
# LINK a source label that names a repository of the organization; otherwise the verified layout is
# built and ROOT names it. What a jq here cannot read is a fault, never a stop.
function verify_archive() { # archive scratch layout profile
  local archive="$1" scratch="$2" layout="$3" profile="$4" line mode size date time path listing descriptor manifest config digest listed=0 bytes CLOSURE
  local -A seen=()
  FAULT="" LINK="" ROOT="" CHILDREN=null
  # Numeric owners keep a name holding spaces out of the columns read.
  if ! listing="$(tar --numeric-owner -tvf - < "$archive" 2> /dev/null)"; then
    FAULT="it is not a readable tar"
    return 0
  fi
  while IFS= read -r line; do
    [[ -n "$line" ]] || continue
    read -r mode _ size date time path <<< "$line"
    case "${mode:0:1}" in
      -) [[ "$path" =~ ^(oci-layout|index\.json|blobs/sha256/[0-9a-f]{64})$ ]] ;;
      d) [[ "$path" == blobs/ || "$path" == blobs/sha256/ ]] ;;
      *) path="${path%% -> *}" FAULT="entry ${path%% link to *} is a link or a device" ;;
    esac && [[ "$size" =~ ^[0-9]{1,15}$ && "$date" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ && "$time" =~ ^[0-9]{2}:[0-9]{2}$ ]] ||
      FAULT="${FAULT:-entry $path is not part of an OCI layout}"
    [[ -z "$FAULT" ]] || return 0
    path="${path%/}"
    if [[ -v "seen[$path]" ]]; then
      FAULT="it repeats the tar path $path"
      return 0
    fi
    seen["$path"]=1
    # A sparse member lists its real size (R77-09); the sum stops at 10^18, where bash would wrap.
    listed=$((listed + 10#$size < 10 ** 18 ? listed + 10#$size : 10 ** 18))
  done <<< "$listing"
  bytes="$(stat -c %s -- "$archive")"
  ((listed <= bytes)) || FAULT="its entries list $listed bytes, more than the archive's $bytes"
  [[ -z "$FAULT" ]] || return 0
  mkdir -p -- "$scratch"
  if ! tar -xf - -C "$scratch" --no-same-owner --no-same-permissions < "$archive" 2> /dev/null; then
    FAULT="tar extraction failed"
  fi
  chmod -R u+rwX -- "$scratch"
  [[ -z "$FAULT" ]] || return 0
  document_fault "$scratch/index.json" || FAULT="index.json is not one JSON object"
  [[ -n "$FAULT" ]] || FAULT="$(jq -r 'if .schemaVersion == 2 and (.manifests | type) == "array" then .manifests
    | length else 0 end | select(. != 1) | "index.json lists \(.) manifests"' "$scratch/index.json")" ||
    FAULT="index.json lists 0 manifests"
  [[ -z "$FAULT" ]] || return 0
  descriptor="$(jq -c '.manifests[0]' "$scratch/index.json")"
  FAULT="$(jq -r --arg expected "$profile" --arg manifest "$OCI_MANIFEST" --arg index "$OCI_INDEX" "$DESCRIBED"' first(
    (select(.mediaType != $expected or (described | not) or ($expected == $index and (has("data") or has("platform"))))
      | "the manifest is not an OCI image manifest"),
    (select(has("urls")) | "\(.digest) names external URLs"),
    (select($expected == $manifest) | .platform | select(.) | "\(.os)/\(.architecture)"
      | select(. != "linux/amd64") | "its platform is \(.)")) // ""' \
    <<< "$descriptor" 2> /dev/null)" || FAULT="the manifest is not an OCI image manifest"
  [[ -n "$FAULT" ]] || check_blob "$scratch" "$descriptor"
  [[ -z "$FAULT" ]] || return 0
  descriptor="$(jq -c '{mediaType, digest, size}' <<< "$descriptor")"
  digest="$(jq -r .digest <<< "$descriptor")"
  manifest="$scratch/blobs/sha256/${digest#sha256:}"
  if [[ "$profile" == "$OCI_INDEX" ]]; then
    FAULT="$(document_fault "$scratch/index.json" "index.json" "$EXACT")" || FAULT="index.json is not one JSON object"
    [[ -n "$FAULT" ]] || dual_closure "$manifest" "$descriptor" "$scratch"
    [[ -z "$FAULT" && -z "$LINK" ]] || return 0
    CHILDREN="$(jq -c '.manifests | map({key: ("linux/" + .platform.architecture), value: .digest}) | from_entries' "$manifest")"
  else
    (($(stat -c %s -- "$manifest") <= 4194304)) || FAULT="the manifest is not an OCI image manifest"
    [[ -n "$FAULT" ]] || FAULT="$(document_fault "$manifest" "the manifest" "$EXACT")" ||
      FAULT="the manifest is not one JSON object"
    [[ -n "$FAULT" ]] || FAULT="$(image_manifest_fault "$manifest" false)" ||
      FAULT="the manifest is not an OCI image manifest"
    while IFS= read -r line && [[ -z "$FAULT" ]]; do
      check_blob "$scratch" "$line"
    done < <(jq -c '.config, .layers[]' "$manifest")
    [[ -z "$FAULT" ]] || return 0
    config="$scratch/blobs/sha256/$(jq -r '.config.digest[7:]' "$manifest")"
    FAULT="$(document_fault "$config" "the config" "$CONFIG")" || FAULT="the config is not one JSON object"
    [[ -z "$FAULT" ]] || return 0
    LINK="$(source_link "$config" "$manifest")"
    [[ -z "$LINK" ]] || return 0
    CLOSURE="$(jq -c --argjson root "$descriptor" '[$root, .config, .layers[]] | unique_by(.digest)' "$manifest")"
  fi
  if [[ -n "$layout" ]]; then
    mkdir -p -- "$layout/blobs/sha256"
    printf '%s' "$OCI_LAYOUT" > "$layout/oci-layout"
    jq -c '{schemaVersion: 2, manifests: [{mediaType, digest, size}]}' <<< "$descriptor" > "$layout/index.json"
    while IFS= read -r digest; do
      mv -f -- "$scratch/blobs/sha256/$digest" "$layout/blobs/sha256/$digest"
    done < <(jq -r '.[].digest[7:]' <<< "$CLOSURE")
  fi
  ROOT="sha256:${manifest##*/}"
}

# The producer has no registry authority here. Reuse the receiver's archive closure.
function verify_producer_dual() { # archive empty scratch directory
  [[ $# == 2 && -f "$1" && ! -L "$1" && -d "$2" && ! -L "$2" && -O "$2" && -w "$2" &&
    -z "$(ls -A -- "$2")" ]] || die "Dual verification requires a regular archive and an owned empty scratch directory"
  local ORG="" MAX_BYTES
  MAX_BYTES="$(stat -c %s -- "$1")"
  verify_archive "$1" "$2" "" "$OCI_INDEX"
  [[ -z "$FAULT" && -n "$ROOT" ]] || die "Invalid dual OCI archive ($FAULT)"
  jq -cn --arg digest "$ROOT" --argjson children "$CHILDREN" '{digest: $digest, children: $children}'
}

# A file moved into a layout as a blob: its DIGEST and SIZE.
function store_blob() { # layout file
  DIGEST="$(sha256 "$2")" SIZE="$(stat -c %s -- "$2")"
  mv -f -- "$2" "$1/blobs/sha256/${DIGEST#sha256:}"
}

# A record as survey pulled it (7.3 step 7): RECORDED names its delivery.json when it reads, as one
# manifest whose layers are the delivery document and the receipt it names, every blob checked.
function pulled_record() { # layout digest
  local manifest="$1/blobs/sha256/${2#sha256:}" layer delivery
  local -a layers
  RECORDED="" FAULT=""
  document_fault "$1/index.json" || return 0
  mapfile -t layers < <(jq -c --arg digest "$2" '.manifests | select(type == "array" and length == 1)
    | .[0] | objects | select(.digest == $digest)' "$1/index.json")
  ((${#layers[@]})) || return 0
  check_blob "$1" "${layers[0]}"
  [[ -z "$FAULT" ]] || return 0
  FAULT="$(document_fault "$manifest" "its manifest" "$EXACT")" || FAULT="its manifest is not one JSON object"
  [[ -n "$FAULT" ]] || FAULT="$(manifest_bounds "$manifest" record)" || FAULT="its manifest is not an OCI image manifest"
  [[ -z "$FAULT" ]] || return 0
  mapfile -t layers < <(jq -c --arg delivery "$DELIVERY_TYPE" --arg receipt "$RECEIPT_TYPE" '.layers
    | select(type == "array" and all(.[]; type == "object")
      and (map(.mediaType) | . == [$delivery] or . == [$delivery, $receipt])) | .[]' "$manifest")
  ((${#layers[@]})) || return 0
  for layer in "$(jq -c .config "$manifest")" "${layers[@]}"; do
    check_blob "$1" "$layer"
    [[ -z "$FAULT" ]] || return 0
  done
  delivery="$1/blobs/sha256/$(jq -r '.digest[7:]' <<< "${layers[0]}")"
  document_fault "$delivery" && jq -e --slurpfile delivery "$delivery" '(.layers[1].digest // null)
    == (($delivery[0].receipt | objects | .digest) // null)' "$manifest" > /dev/null || return 0
  # Its bytes are the compact, key-sorted form bind writes: no duplicate key or other spelling.
  [[ "$(sha256 <(jq -cjS . "$delivery"))" == "$(jq -r .digest <<< "${layers[0]}")" ]] || return 0
  jq -e 'all(.. | numbers; tostring | test("^[0-9]+$"))' "$delivery" > /dev/null || return 0
  RECORDED="$delivery"
}

function fetch_receipt() { # builder commit binding dir run declared_dual transport
  local builder="$1" commit="$2" binding="$3" dir="$4" run="$5" declared_dual="$6" transport="$7" id path served digest
  RECEIPT_FILE="" RECEIPT_JSON=null RECEIPT_EXTRA='[]'
  read -r id < <(jq -r '.receipt.id // empty' <<< "$binding") || return 0
  path="/repos/$builder/actions/artifacts/$id/zip"
  download "$builder" "$commit" "$path" "$dir/download/images-receipt.json" 1048576
  if [[ "$STATUS" == 410 && ("$declared_dual" == true || "$transport" == staged) ]]; then
    if [[ "$transport" == staged ]]; then
      REFUSAL="$builder@$commit run $run: the same-attempt staged producer receipt expired: refused"
    else
      REFUSAL="$builder@$commit run $run: the same-attempt dual producer receipt expired: refused"
    fi
  fi
  if [[ "$STATUS" != 410 && -z "$REFUSAL" ]]; then
    served="$(sha256 "$dir/download/images-receipt.json")" digest="$(jq -r '.receipt.digest // "none"' <<< "$binding")"
    [[ "$served" == "$digest" ]] || REFUSAL="$builder@$commit artifact $id images-receipt.json: its bytes hash to $served \
and GitHub records $digest: refused"
  fi
  if [[ -n "$REFUSAL" ]]; then
    WHY="$REFUSAL"
    return 1
  fi
  if [[ "$STATUS" != 410 ]]; then
    mkdir -p -- "$dir/record/blobs/sha256"
    store_blob "$dir/record" "$dir/download/images-receipt.json"
    RECEIPT_FILE="$dir/record/blobs/sha256/${DIGEST#sha256:}"
    RECEIPT_JSON="$(jq -cn --argjson artifact "$id" --arg digest "$DIGEST" '{artifact: $artifact, digest: $digest}')"
    RECEIPT_EXTRA="$(jq -cn --arg type "$RECEIPT_TYPE" --arg digest "$DIGEST" --argjson size "$SIZE" \
      '[{mediaType: $type, digest: $digest, size: $size}]')"
  fi
}

function validate_staged_receipt() { # receipt_file commit stage_base members_json
  [[ -n "$1" ]] && document_fault "$1" &&
    jq -e --arg commit "$2" --arg build_harbor "$BUILD_HARBOR" --arg stage_base "$3" \
      --argjson members "$4" '
      def digest: type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
      . as $root | ($members | map(.target) | sort) as $targets |
      .schema == 1 and .source_commit == $commit and .git_ref == "refs/heads/main" and
      (.images | type == "object" and keys == $targets) and
      (.export | type == "object" and (has("archives") | not) and
        (.staged | type == "object" and keys == $targets) and
        (if any($root.images[]; .source == "built") then
           (.buildkit | type == "string" and test("^v[0-9]+[.][0-9]+[.][0-9]+"))
         else
           (.buildkit == null or (.buildkit | type == "string" and test("^v[0-9]+[.][0-9]+[.][0-9]+")))
         end)) and
      all($members[]; . as $m |
        (.dual == true) as $dual |
        $root.images[$m.target] as $img |
        $root.export.staged[$m.target] as $st |
        ($img | .repository == ($build_harbor + "/" + $m.name) and .container_client == "remote" and
          (.source == "built" or .source == "reused") and .published == false and
          has("digest") and .digest == null and has("reference") and .reference == null and
          (.recipe_sha256 | type == "string" and test("\\A[0-9a-f]{64}\\z")) and
          (if $dual then (has("platform") | not) and .platforms == ["linux/amd64", "linux/arm64"]
           else (has("platforms") | not) and .platform == "linux/amd64" end)) and
        ($st | .ref == ($stage_base + "/" + $m.target + ":build-v2-" + $img.recipe_sha256) and
          (.digest | digest) and
          (if $dual then
             (keys == ["children", "digest", "ref"]) and
             (.children | type == "object" and keys == ["linux/amd64", "linux/arm64"] and
               all(.[]; digest) and ([.[]] | unique | length) == 2)
           else
             (keys == ["digest", "ref"])
           end)))
    ' "$1" > /dev/null 2>&1
}

function resolve_staged_base() { # receipt_file commit builder members_json
  local authority candidate
  local -a authorities=("$HARBOR_AUTHORITY")
  [[ -z "$RESTORE_PEER_AUTHORITY" || "$RESTORE_PEER_AUTHORITY" == "$HARBOR_AUTHORITY" ]] ||
    authorities+=("$RESTORE_PEER_AUTHORITY")
  for authority in "${authorities[@]}"; do
    candidate="${authority}/${STAGE_PREFIX}/${3,,}"
    if validate_staged_receipt "$1" "$2" "$candidate" "$4"; then
      STAGE_BASE="$candidate"
      return 0
    fi
  done
  STAGE_BASE=""
  return 1
}

function verify_peer_layout() { # layout digest dual(true|false) children_json
  local layout="$1" digest="$2" dual="$3" expected_children="$4" manifest config child_digest child_manifest child_config observed_children
  FAULT="" LINK=""
  if ! document_fault "$layout/index.json" ||
    ! jq -e --arg digest "$digest" '(.manifests | type == "array" and length == 1) and .manifests[0].digest == $digest' \
      "$layout/index.json" > /dev/null 2>&1; then
    FAULT="its pulled layout does not name $digest"
    return 0
  fi
  manifest="$layout/blobs/sha256/${digest#sha256:}"
  if [[ ! -f "$manifest" || "$(sha256 "$manifest")" != "$digest" ]]; then
    FAULT="its pulled manifest does not hash to $digest"
    return 0
  fi
  if [[ "$dual" == true ]]; then
    if ! is_index "$manifest"; then
      FAULT="its pulled manifest is not an OCI index"
      return 0
    fi
    observed_children="$(jq -c '.manifests | map({key: ("linux/" + .platform.architecture), value: .digest}) | from_entries' "$manifest" 2> /dev/null)" || {
      FAULT="its pulled index children are unreadable"
      return 0
    }
    if ! jq -ne --argjson a "$observed_children" --argjson b "$expected_children" '$a == $b' > /dev/null 2>&1; then
      FAULT="its pulled dual index children do not match the producer receipt"
      return 0
    fi
    LINK="$(source_link /dev/null "$manifest")"
    [[ -z "$LINK" ]] || return 0
    while IFS= read -r child_digest; do
      child_manifest="$layout/blobs/sha256/${child_digest#sha256:}"
      if [[ ! -f "$child_manifest" ]]; then
        FAULT="child manifest $child_digest is missing"
        return 0
      fi
      child_config="$(jq -r '(.config.digest // "")[7:]' "$child_manifest" 2> /dev/null)" || child_config=""
      if [[ -z "$child_config" || ! -f "$layout/blobs/sha256/$child_config" ]]; then
        FAULT="child config for $child_digest is missing"
        return 0
      fi
      LINK="$(source_link "$layout/blobs/sha256/$child_config" "$child_manifest")"
      [[ -z "$LINK" ]] || return 0
    done < <(jq -r '.manifests[].digest' "$manifest")
  else
    if is_index "$manifest"; then
      FAULT="its pulled manifest is an OCI index where a single image is declared"
      return 0
    fi
    config="$(jq -r '(.config.digest // "")[7:]' "$manifest" 2> /dev/null)" || config=""
    if [[ -z "$config" || ! -f "$layout/blobs/sha256/$config" ]]; then
      FAULT="its pulled config blob is missing"
      return 0
    fi
    LINK="$(source_link "$layout/blobs/sha256/$config" "$manifest")"
  fi
}

function verify_archive_member() { # builder commit run member dir receipt_file layout_dir
  local builder="$1" commit="$2" run="$3" member="$4" dir="$5" receipt_file="$6" layout_dir="$7"
  local target name id artifact bytes digest path served profile shape
  read -r target name < <(jq -r '"\(.target) \(.name)"' <<< "$member")
  read -r id artifact bytes digest < <(jq -r '.artifact | "\(.id) \(.name) \(.size_in_bytes) \(.digest // "none")"' <<< "$member")
  if ((bytes > MAX_BYTES)); then
    REFUSAL="$builder@$commit $artifact: $bytes bytes, over the $MAX_BYTES a delivery may carry: refused"
  else
    path="/repos/$builder/actions/artifacts/$id/zip"
    download "$builder" "$commit" "$path" "$dir/download/$artifact" "$MAX_BYTES"
    case "$STATUS" in
      410) REFUSAL="$builder@$commit run $run: artifact $artifact has expired: a full re-run of run $run of \
${LIST[0]}, where GitHub still allows one, builds it again" ;;
      *)
        if [[ -z "$REFUSAL" ]]; then
          served="$(sha256 "$dir/download/$artifact")"
          [[ "$served" == "$digest" ]] || REFUSAL="$builder@$commit artifact $id $artifact: its bytes hash to $served \
and GitHub records $digest: refused"
        fi
        ;;
    esac
  fi
  if [[ -z "$REFUSAL" ]]; then
    profile="$OCI_MANIFEST" shape="one linux/amd64 image"
    if jq -e '.dual == true' <<< "$member" > /dev/null; then
      profile="$OCI_INDEX" shape="one linux/amd64 and linux/arm64 index"
    fi
    verify_archive "$dir/download/$artifact" "$(mktemp -d -p "$dir/download")" "$layout_dir" "$profile"
    [[ -z "$FAULT" ]] || REFUSAL="$builder@$commit $artifact: not $shape with every blob in the \
archive ($FAULT): refused"
    [[ -z "$LINK" ]] || REFUSAL="$builder@$commit $artifact: its configuration links it to $LINK, a repository of \
$ORG: refused"
    if [[ -z "$REFUSAL" && "$profile" == "$OCI_INDEX" ]]; then
      if ! document_fault "$receipt_file" ||
        ! jq -e --arg commit "$commit" --arg ref refs/heads/main --arg target "$target" --arg repository "$BUILD_HARBOR/$name" \
          --arg root "$ROOT" --arg archive_sha "${digest#sha256:}" --argjson children "$CHILDREN" \
          -f "${DESCRIPTOR%/*}/dual-receipt.jq" "$receipt_file" > /dev/null 2>&1; then
        REFUSAL="$builder@$commit $artifact: its same-attempt producer receipt does not bind the exact dual archive and both children: refused"
      fi
    fi
    rm -rf -- "$dir/download" && mkdir -- "$dir/download"
  fi
  [[ -z "$REFUSAL" ]]
}

function delivery_document() { # builder commit binding images supersedes receipt harbor_prefix
  jq -cjSn --arg builder "$1" --arg commit "$2" --slurpfile binding <(printf '%s' "$3") \
    --argjson images "$4" --argjson supersedes "$5" --argjson receipt "$6" --arg build "${LIST[0]}" \
    --arg checks "${LIST[1]:-}" --arg harbor "$7" --arg mirror "$MIRROR" --arg cluster "$CLUSTER" \
    --arg fetch "$FETCH_IMAGE" --arg copy "$COPY_IMAGE" --arg statement "$STATEMENT" '$binding[0] as $binding | {schema: 1, builder: $builder,
      commit: $commit,
      qualification: {statement: $statement,
        build: {workflow: $build, run: $binding.run.id, event: $binding.run.event},
        checks: ($binding.checks | if . then {workflow: $checks, run: .id, event: .event} else null end)},
      images: [$images[] | ({target, run, digest, harbor: "\($harbor)/\(.name):\($commit)",
        mirror: "\($mirror)/\(.name):\($commit)"} + (if has("staged") then {staged} else {artifact} end))],
      supersedes: $supersedes,
      publisher: {cluster: $cluster, fetch_image: $fetch, copy_image: $copy},
      receipt: $receipt}'
}

# Verify one commit staged from the mirror on a peer-follower against main ancestry, GitHub
# qualification, producer receipt at SOURCE_AUTHORITY or local HARBOR_AUTHORITY, image layout digests, and .delivery records.
function verify_peer_restore() { # builder commit
  local builder="$1" commit="$2" dir binding run transport declared_dual=false STAGE_BASE=""
  local member target name is_dual expected_digest expected_children staged_ref
  local restore_count restore_digest restore_layout harbor_served
  local images='[]' document first="" slots="" rec_name rec_tag rec_digest rec_layout newest_mirrored="" c
  local FAULT="" LINK="" ROOT="" CHILDREN=null RECORDED="" RECEIPT_FILE="" RECEIPT_JSON=null RECEIPT_EXTRA='[]'
  local any_record=false missing_member=false missing_record=false
  local -a members=() restore_rows=() candidate_entries=()
  local -A expected_member=()
  REFUSAL="" WHY=""
  if jq -e --arg set "$builder@$commit" '.words[] | select(.kind == "refused" and .set == $set)' "$WORK/survey.json" > /dev/null; then
    word refused "$builder@$commit" "$builder@$commit: survey refused a mirror tag of this set: refused" true
    return 0
  fi
  if jq -e --arg set "$builder@$commit" '.words[] | select(.kind == "held" and .set == $set)' "$WORK/survey.json" > /dev/null; then
    return 0
  fi
  if [[ " ${chain[*]} " != *" $commit "* ]]; then
    word refused "$builder@$commit" "$builder@$commit: mirror restore commit is not on main's first parents from $head: refused" true
    return 0
  fi
  qualify "$builder" "$commit"
  [[ -z "$LIMITED" ]] || return 0
  if [[ "$OUTCOME" != qualified ]]; then
    word refused "$builder@$commit" "${REFUSAL:-$builder@$commit: $WHY: refused}" true
    return 0
  fi
  binding="$BINDING"
  run="$(jq .run.id <<< "$binding")"
  transport="$(jq -r '.transport // "archive"' <<< "$binding")"
  if jq -e 'any(.members[]; .dual == true)' <<< "$binding" > /dev/null; then declared_dual=true; fi
  dir="$STEP_DIR/$builder/peer-$commit"
  rm -rf -- "$dir"
  mkdir -p -- "$dir/download"
  if ! fetch_receipt "$builder" "$commit" "$binding" "$dir" "$run" "$declared_dual" "$transport"; then
    rm -rf -- "$dir"
    [[ -z "$LIMITED" ]] || return 0
    word refused "$builder@$commit" "$REFUSAL" true
    return 0
  fi
  mapfile -t members < <(jq -c '.members[]' <<< "$binding")
  if [[ "$transport" == staged ]]; then
    if ! resolve_staged_base "$RECEIPT_FILE" "$commit" "$builder" "$(jq -c '.members' <<< "$binding")"; then
      rm -rf -- "$dir"
      word refused "$builder@$commit" "$builder@$commit run $run: its staged producer receipt is invalid or does not match the declared targets: refused" true
      return 0
    fi
    for member in "${members[@]}"; do
      read -r target name is_dual < <(jq -r '"\(.target) \(.name) \(.dual == true)"' <<< "$member")
      ROOT="$(jq -r --arg t "$target" '.export.staged[$t].digest' "$RECEIPT_FILE")"
      CHILDREN="$(jq -c --arg t "$target" '.export.staged[$t].children // null' "$RECEIPT_FILE")"
      staged_ref="$STAGE_BASE/$target@$ROOT"
      images="$(jq -c --arg target "$target" --arg name "$name" --argjson run "$run" --arg digest "$ROOT" \
        --arg staged "$staged_ref" --argjson dual "$is_dual" --argjson children "$CHILDREN" '
        . + [{target: $target, name: $name, run: $run, digest: $digest, staged: $staged, dual: $dual}
          + (if $children == null then {} else {children: $children} end)]' <<< "$images")"
      expected_member["$name"]=1
    done
  else
    for member in "${members[@]}"; do
      read -r target name is_dual < <(jq -r '"\(.target) \(.name) \(.dual == true)"' <<< "$member")
      if ! verify_archive_member "$builder" "$commit" "$run" "$member" "$dir" "$RECEIPT_FILE" ""; then
        rm -rf -- "$dir"
        [[ -z "$LIMITED" ]] || return 0
        word refused "$builder@$commit" "$REFUSAL" true
        return 0
      fi
      images="$(jq -c --argjson member "$member" --argjson run "$run" --arg digest "$ROOT" --argjson dual "$is_dual" \
        --argjson children "$CHILDREN" '. + [$member | {target, name, run: $run,
          artifact: (.artifact | {id, name, digest, bytes: .size_in_bytes}), digest: $digest, dual: $dual}
          + (if $children == null then {} else {children: $children} end)]' <<< "$images")"
      expected_member["$name"]=1
    done
  fi
  rm -rf -- "$dir"
  while IFS=$'\t' read -r rec_name rec_tag; do
    if [[ ! -v "expected_member[$rec_name]" ]]; then
      word refused "$builder@$commit" "$MIRROR/$rec_name:$rec_tag: mirror restore names $rec_name, which $builder@$commit does not declare: refused" true
      return 0
    fi
  done < <(jq -r --arg commit "$commit" --argjson names "${NAMES_OF[$builder]}" '
    (.repositories // {}) as $repos | .restores[] | . as $r
    | select(($r.name | IN($names[])) and ($r.tag == $commit or $r.tag == ($commit + ".delivery"))
      and (($repos[$r.name].harbor // {}) | has($r.tag) | not))
    | [$r.name, $r.tag] | @tsv' "$WORK/survey.json")
  if jq -e --arg tag "$commit.delivery" --argjson names "${NAMES_OF[$builder]}" '
    any((.repositories // {}) | to_entries[] | select(.key | IN($names[])) | .value;
      (.mirror | has($tag)) or (.harbor | has($tag)))' "$WORK/survey.json" > /dev/null; then
    any_record=true
  fi
  while IFS= read -r member; do
    read -r name expected_digest is_dual < <(jq -r '"\(.name) \(.digest) \(.dual == true)"' <<< "$member")
    expected_children="$(jq -c '.children // null' <<< "$member")"
    harbor_served="$(jq -r --arg name "$name" --arg commit "$commit" '(.repositories[$name].harbor[$commit] // "")' "$WORK/survey.json")"
    mapfile -t restore_rows < <(jq -r --arg name "$name" --arg commit "$commit" '
      .restores[] | select(.name == $name and .tag == $commit) | "\(.digest)\t\(.layout)"' "$WORK/survey.json")
    restore_count="${#restore_rows[@]}"
    if ((restore_count > 1)); then
      word refused "$builder@$commit" "$MIRROR/$name:$commit: survey lists $restore_count restore entries for it: refused" true
      return 0
    elif ((restore_count == 1)); then
      IFS=$'\t' read -r restore_digest restore_layout <<< "${restore_rows[0]}"
      if [[ "$restore_digest" != "$expected_digest" ]]; then
        word refused "$builder@$commit" "$MIRROR/$name:$commit is $restore_digest in the mirror and GitHub run $run binds $expected_digest: refused" true
        return 0
      fi
      verify_peer_layout "$restore_layout" "$expected_digest" "$is_dual" "$expected_children"
      if [[ -n "$FAULT" ]]; then
        word refused "$builder@$commit" "$MIRROR/$name:$commit: $FAULT: refused" true
        return 0
      fi
      if [[ -n "$LINK" ]]; then
        word refused "$builder@$commit" "$MIRROR/$name:$commit: its configuration links it to $LINK, a repository of $ORG: refused" true
        return 0
      fi
      candidate_entries+=("$(jq -cn --arg name "$name" --arg tag "$commit" --arg digest "$expected_digest" '{name: $name, tag: $tag, digest: $digest}')")
    elif [[ -n "$harbor_served" ]]; then
      if [[ "$harbor_served" != "$expected_digest" ]]; then
        word refused "$builder@$commit" "$HARBOR/$name:$commit is $harbor_served in Harbor and GitHub run $run binds $expected_digest: refused" true
        return 0
      fi
    else
      missing_member=true
    fi
  done < <(jq -c '.[]' <<< "$images")
  if [[ "$missing_member" == true ]]; then
    if [[ "$any_record" == false && ! -v "mirrored[$commit]" && ! -v "HELD[$builder@$commit]" && " ${walked[*]} " == *" $commit "* ]]; then
      word notice "$builder@$commit" "$builder@$commit: partially mirrored without delivery records yet: waiting for peer publication"
      return 0
    fi
    word refused "$builder@$commit" "$builder@$commit: mirror restore is missing one or more declared member images: refused" true
    return 0
  fi
  document="$(delivery_document "$builder" "$commit" "$binding" "$images" '[]' "$RECEIPT_JSON" "$BUILD_HARBOR")"
  while IFS= read -r member; do
    name="$(jq -r .name <<< "$member")"
    harbor_served="$(jq -r --arg name "$name" --arg tag "$commit.delivery" '(.repositories[$name].harbor[$tag] // "")' "$WORK/survey.json")"
    mapfile -t restore_rows < <(jq -r --arg name "$name" --arg tag "$commit.delivery" '
      .restores[] | select(.name == $name and .tag == $tag) | "\(.digest)\t\(.layout)"' "$WORK/survey.json")
    restore_count="${#restore_rows[@]}"
    if ((restore_count > 1)); then
      word refused "$builder@$commit" "$MIRROR/$name:$commit.delivery: survey lists $restore_count restore entries for it: refused" true
      return 0
    elif ((restore_count == 1)); then
      IFS=$'\t' read -r rec_digest rec_layout <<< "${restore_rows[0]}"
      first="${first:-$rec_digest}"
      pulled_record "$rec_layout" "$rec_digest"
      slots="$(jq -rcS --slurpfile recorded "${RECORDED:-/dev/null}" --arg record "$rec_digest" --arg first "$first" \
        --arg name "$name" --argjson images "$images" "$STANDS" <<< "$document")"
      if [[ -n "$slots" ]]; then
        word refused "$builder@$commit" "$MIRROR/$name:$commit.delivery in the mirror binds ${slots%%$'\n'*} and GitHub run $run binds ${slots#*$'\n'}: refused" true
        return 0
      fi
      candidate_entries+=("$(jq -cn --arg name "$name" --arg tag "$commit.delivery" --arg digest "$rec_digest" '{name: $name, tag: $tag, digest: $digest}')")
    elif [[ -n "$harbor_served" ]]; then
      first="${first:-$harbor_served}"
      if [[ "$harbor_served" != "$first" ]]; then
        word refused "$builder@$commit" "$HARBOR/$name:$commit.delivery is $harbor_served in Harbor and the mirror binds $first: refused" true
        return 0
      fi
    else
      missing_record=true
    fi
  done < <(jq -c '.[]' <<< "$images")
  if [[ "$missing_record" == true ]]; then
    if [[ "$any_record" == false && ! -v "HELD[$builder@$commit]" && " ${walked[*]} " == *" $commit "* ]]; then
      word notice "$builder@$commit" "$builder@$commit: images present in the mirror without delivery records yet: waiting for peer publication"
      return 0
    fi
    for c in "${chain[@]}"; do
      if [[ -v "mirrored[$c]" ]]; then
        newest_mirrored="$c"
        break
      fi
    done
    if [[ -n "$first" && ! -v "HELD[$builder@$commit]" && "$newest_mirrored" == "$commit" ]] &&
      ! jq -e --arg tag "$commit.delivery" --argjson names "${NAMES_OF[$builder]}" '
        any((.repositories // {}) | to_entries[] | select(.key | IN($names[])) | .value.harbor; has($tag))' "$WORK/survey.json" > /dev/null; then
      word notice "$builder@$commit" "$builder@$commit: delivery records partially mirrored: waiting for peer publication"
      return 0
    fi
    word refused "$builder@$commit" "$builder@$commit: mirror restore is missing one or more declared delivery records: refused" true
    return 0
  fi
  if ((${#candidate_entries[@]})); then
    VERIFIED_RESTORES="$(jq -c --slurpfile add <(printf '%s\n' "${candidate_entries[@]}") '. + $add' <<< "$VERIFIED_RESTORES")"
  fi
}

# Validate a newer unmirrored commit on main for a peer-follower: a valid staged or built peer
# candidate waits with a notice instead of failing the pass during the pre-mirror window.
function check_peer_candidate() { # builder commit binding
  local builder="$1" commit="$2" binding="$3" dir run transport declared_dual=false STAGE_BASE=""
  local RECEIPT_FILE="" RECEIPT_JSON=null RECEIPT_EXTRA='[]'
  REFUSAL="" WHY=""
  run="$(jq .run.id <<< "$binding")"
  transport="$(jq -r '.transport // "archive"' <<< "$binding")"
  if [[ "$transport" != staged ]]; then
    word notice "$builder@$commit" "$builder@$commit: built for $SOURCE_AUTHORITY and not yet in the mirror: waiting for peer publication"
    return 0
  fi
  if jq -e 'any(.members[]; .dual == true)' <<< "$binding" > /dev/null; then declared_dual=true; fi
  dir="$STEP_DIR/$builder/peer-wait-$commit"
  rm -rf -- "$dir"
  mkdir -p -- "$dir/download"
  if ! fetch_receipt "$builder" "$commit" "$binding" "$dir" "$run" "$declared_dual" "$transport"; then
    rm -rf -- "$dir"
    return 0
  fi
  if ! resolve_staged_base "$RECEIPT_FILE" "$commit" "$builder" "$(jq -c '.members' <<< "$binding")"; then
    REFUSAL="$builder@$commit run $run: its staged producer receipt is invalid or does not match the declared targets: refused"
    WHY="$REFUSAL"
    rm -rf -- "$dir"
    return 0
  fi
  rm -rf -- "$dir"
  word notice "$builder@$commit" "$builder@$commit: staged at ${STAGE_BASE%%/*} and not yet in the mirror: waiting for peer publication"
}

# Binds a qualified commit (7.3, steps 3 to 7): each member's verified layout and the set's record,
# built for the candidate and Harbor's own for a pending commit, whose supersedes is not computed.
# REFUSAL and WHY say why not.
function bind() { # builder commit binding supersedes (JSON), null for a pending commit
  local builder="$1" commit="$2" binding="$3" dir member target name served receipt=null
  local record="" layout="" images='[]' extra='[]' document first="" pulled="" slots="" run
  local declared_dual=false receipt_file="" transport STAGE_BASE="" staged_ref="" is_dual
  local RECEIPT_FILE="" RECEIPT_JSON=null RECEIPT_EXTRA='[]'
  local -a members
  REFUSAL="" WHY=""
  dir="$STEP_DIR/$builder/$commit"
  run="$(jq .run.id <<< "$binding")"
  transport="$(jq -r '.transport // "archive"' <<< "$binding")"
  rm -rf -- "$dir"
  mkdir -p -- "$dir/download"
  if [[ "$transport" != staged ]]; then
    mkdir -p -- "$dir/images"
  fi
  if jq -e 'any(.members[]; .dual == true)' <<< "$binding" > /dev/null; then declared_dual=true; fi
  if [[ "$4" == null && "$declared_dual" == false && "$transport" != staged ]]; then
    receipt="$(jq -c '.receipt | if .digest then {artifact: .id, digest} else null end' <<< "$binding")"
  else
    if ! fetch_receipt "$builder" "$commit" "$binding" "$dir" "$run" "$declared_dual" "$transport"; then
      rm -rf -- "$dir"
      return 0
    fi
    receipt_file="$RECEIPT_FILE" receipt="$RECEIPT_JSON" extra="$RECEIPT_EXTRA"
  fi
  mapfile -t members < <(jq -c '.members[]' <<< "$binding")
  if [[ "$transport" == staged ]]; then
    if ! resolve_staged_base "$receipt_file" "$commit" "$builder" "$(jq -c '.members' <<< "$binding")"; then
      REFUSAL="$builder@$commit run $run: its staged producer receipt is invalid or does not match the declared targets: refused"
      WHY="$REFUSAL"
      rm -rf -- "$dir"
      return 0
    fi
    for member in "${members[@]}"; do
      read -r target name is_dual < <(jq -r '"\(.target) \(.name) \(.dual == true)"' <<< "$member")
      ROOT="$(jq -r --arg t "$target" '.export.staged[$t].digest' "$receipt_file")"
      CHILDREN="$(jq -c --arg t "$target" '.export.staged[$t].children // null' "$receipt_file")"
      served="$(jq -r --arg name "$name" --arg commit "$commit" '.repositories[$name].harbor[$commit] // ""' "$WORK/survey.json")"
      if [[ -n "$served" && "$served" != "$ROOT" ]]; then
        word held "$builder@$commit" "$HARBOR/$name:$commit is $served in Harbor and run $run built $ROOT, and no \
delivery record at both registries names $served: held, nothing written; an operator decides which digest stands and \
deletes the tag where it does not"
        rm -rf -- "$dir"
        return 0
      fi
      staged_ref="$STAGE_BASE/$target@$ROOT"
      images="$(jq -c --arg target "$target" --arg name "$name" --argjson run "$run" --arg digest "$ROOT" \
        --arg staged "$staged_ref" --argjson dual "$is_dual" --argjson children "$CHILDREN" '
        . + [{target: $target, name: $name, run: $run, digest: $digest, staged: $staged, dual: $dual}
          + (if $children == null then {} else {children: $children} end)]' <<< "$images")"
    done
  else
    for member in "${members[@]}"; do
      read -r target name < <(jq -r '"\(.target) \(.name)"' <<< "$member")
      if ! verify_archive_member "$builder" "$commit" "$run" "$member" "$dir" "$receipt_file" "$dir/images/$target"; then
        WHY="${WHY:-$REFUSAL}"
        rm -rf -- "$dir"
        return 0
      fi
      served="$(jq -r --arg name "$name" --arg commit "$commit" '.repositories[$name].harbor[$commit] // ""' "$WORK/survey.json")"
      if [[ -n "$served" && "$served" != "$ROOT" ]]; then
        word held "$builder@$commit" "$HARBOR/$name:$commit is $served in Harbor and run $run built $ROOT, and no \
delivery record at both registries names $served: held, nothing written; an operator decides which digest stands and \
deletes the tag where it does not"
        rm -rf -- "$dir"
        return 0
      fi
      images="$(jq -c --argjson member "$member" --argjson run "$run" --arg digest "$ROOT" \
        --arg layout "$dir/images/$target" '. + [$member | {target, name, run: $run,
          artifact: (.artifact | {id, name, digest, bytes: .size_in_bytes}), digest: $digest, layout: $layout}]' <<< "$images")"
    done
  fi
  rmdir -- "$dir/download"
  document="$(delivery_document "$builder" "$commit" "$binding" "$images" "$4" "$receipt" "$HARBOR")"
  if [[ "$4" == null ]]; then
    while [[ -z "$slots" ]] && read -r name record layout; do
      first="${first:-$record}" pulled="${pulled:-$layout}"
      pulled_record "$layout" "$record"
      slots="$(jq -rcS --slurpfile recorded "${RECORDED:-/dev/null}" --arg record "$record" --arg first "$first" \
        --arg name "$name" --argjson images "$images" "$STANDS" <<< "$document")"
    done < <(jq -r --arg commit "$commit" --argjson names "${NAMES_OF[$builder]}" '.records
      | map(select(.commit == $commit and (.name | IN($names[])))) | sort_by(.name)[] | "\(.name) \(.digest) \(.layout)"' \
      "$WORK/survey.json")
    if [[ -n "$slots" ]]; then
      word held "$builder@$commit" "$HARBOR/$name:$commit.delivery in Harbor binds ${slots%%$'\n'*} and run $run binds \
${slots#*$'\n'}: held, nothing written; an operator decides whether the record stands"
      rm -rf -- "$dir"
      return 0
    fi
    record="$first" layout="$pulled"
  else
    layout="$dir/record"
    mkdir -p -- "$layout/blobs/sha256"
    printf '%s' "$document" > "$layout/delivery.json"
    store_blob "$layout" "$layout/delivery.json"
    printf '{}' > "$layout/blobs/sha256/${EMPTY_DIGEST#sha256:}"
    jq -cjn --arg type "$DELIVERY_TYPE" --arg empty "$EMPTY_DIGEST" --arg delivery "$DIGEST" --argjson size "$SIZE" \
      --argjson extra "$extra" '{schemaVersion: 2, mediaType: "application/vnd.oci.image.manifest.v1+json",
        artifactType: $type, config: {mediaType: "application/vnd.oci.empty.v1+json", digest: $empty, size: 2},
        layers: ([{mediaType: $type, digest: $delivery, size: $size}] + $extra)}' > "$layout/manifest.json"
    store_blob "$layout" "$layout/manifest.json"
    record="$DIGEST"
    jq -cn --arg type "$DELIVERY_TYPE" --arg digest "$DIGEST" --argjson size "$SIZE" '{schemaVersion: 2,
      manifests: [{mediaType: "application/vnd.oci.image.manifest.v1+json", artifactType: $type, digest: $digest,
        size: $size}]}' > "$layout/index.json"
    printf '%s' "$OCI_LAYOUT" > "$layout/oci-layout"
  fi
  SETS="$(jq -c --arg builder "$builder" --arg commit "$commit" --argjson run "$run" \
    --argjson images "$images" --arg digest "$record" --arg layout "$layout" '. + [{set: "\($builder)@\($commit)",
      builder: $builder, commit: $commit, run: $run,
      members: [$images[] | if has("staged") then
        ({target, name, digest, staged, dual} + (if has("children") then {children} else {} end))
      else
        {target, name, digest, layout}
      end],
      record: {digest: $digest, layout: $layout}}]' <<< "$SETS")"
}

# Whether a GitHub time is at least stale-after seconds before fetch started.
function stale() { # time
  (($(jq -rn --arg time "$1" '$time | fromdateiso8601') + STALE_AFTER <= NOW))
}

# What the owed commit lacks for a workflow said as OBSTRUCTION decides; beside a hold already
# said, a notice.
function obstruction() { # builder commit workflow head [kind]
  local kind text
  IFS=$'\t' read -r kind text < <(jq -r --arg builder "$1" --arg commit "$2" --arg workflow "$3" --arg head "$4" \
    --arg events "${EVENTS[$1]}" --argjson now "$NOW" --argjson stale "$STALE_AFTER" "$RULES$OBSTRUCTION" \
    "$STEP_DIR/$1/runs.json")
  word "${5:-$kind}" "$1@$2" "$1@$2: $text"
}

# One builder's pass (7.1, 7.2): its chain walked newest first, what it binds bound, and what stays
# undelivered named by the row's form.
function fetch_builder() {
  local builder="$1" head commit workflow state candidate="" binding="" met=false candidate_met=false outcome="" clock text
  local supersedes searching=true path index sha type boundary labels cut shape projection gap_labels=affected READS=0 GAP=""
  local declared="$STEP_DIR/$1/declared.json" facts="$STEP_DIR/$1/facts.json" placed="$STEP_DIR/$1/placed.json"
  local -a chain=() walked=() order=() later=() peer_commits=()
  local -A mirrored=() pending=() recorded=() peer_checked=()
  LIMITED="" OWED=""
  read -r -a LIST <<< "${WORKFLOWS[$builder]}"
  BOUND="$STEP_DIR/$builder/bound.json"
  mkdir -p -- "$STEP_DIR/$builder"
  printf '{}' > "$facts"
  path="/repos/$builder/branches/main"
  github_json "$path" ".commit.sha | $HEX40"
  if limited "$builder" "$path"; then return 0; fi
  admit "$path" '.commit | {sha, type: "commit"}'
  head="$(jq -r .commit.sha "$ANSWER")" path="/repos/$builder/commits?sha=$head&per_page=100"
  github_json "$path" "$COMMITS_SHAPE" --arg head "$head" --slurpfile known "$facts"
  if limited "$builder" "$path"; then return 0; fi
  admit "$path" "$COMMIT_FACTS"
  printf '{}' > "$STEP_DIR/$builder/runs.json"
  for workflow in "${LIST[@]}"; do
    path="/repos/$builder/actions/workflows/${workflow##*/}/runs?branch=main&per_page=100"
    github_json "$path" "$RUNS_SHAPE"
    if limited "$builder" "$path"; then return 0; fi
    replace "$STEP_DIR/$builder/runs.json" -c --arg workflow "$workflow" --slurpfile answer "$ANSWER" \
      '.[$workflow] = $answer[0].workflow_runs' "$STEP_DIR/$builder/runs.json"
  done
  # Each commit's state over every name the builder writes: pending where records[] holds it,
  # mirrored where the mirror lists its record, recorded where Harbor lists its record.
  while read -r state commit; do
    case "$state" in
      mirrored) mirrored["$commit"]=1 ;;
      pending)
        [[ -v "pending[$commit]" ]] || order+=("$commit")
        pending["$commit"]=1
        ;;
      recorded) recorded["$commit"]=1 ;;
    esac
  done < <(jq -r --argjson names "${NAMES_OF[$builder]}" --arg record "$RECORD_TAG" '(.repositories | .[$names[]] // empty
    | (.mirror | keys[] | select(test($record) and endswith(".delivery")) | "mirrored \(.[:40])"),
      (.harbor | keys[] | select(test($record)) | "recorded \(.[:40])")),
    (.records[] | select(.name | IN($names[])) | "pending \(.commit)")' "$WORK/survey.json")
  # One complete read of the builder's delivery tags (A18 §1), nothing bound for it otherwise.
  path="/repos/$builder/git/matching-refs/tags/deliver"
  metadata "$path"
  if limited "$builder" "$path"; then return 0; fi
  if [[ "$STATUS" == 2?? && -n "$LINK" ]]; then STATUS+=" with a next page"; fi
  if [[ "$STATUS" == "more bytes than its bound" || "$STATUS" == *" with a next page" ]]; then
    word refused "" "$builder: GitHub answered $STATUS for $path: its delivery tags are \
incomplete, and nothing of $builder is bound this pass: refused"
    return 0
  fi
  readable "$path" "$REFS_SHAPE"
  admit "$path" '.[] | .object | {sha, type}'
  jq -c 'map(select(.ref | startswith("refs/tags/deliver/")) | {ref, sha: .object.sha})' "$ANSWER" > "$declared"
  # Evaluate every declaration before choosing the next actual read or printing placement words.
  while :; do
    jq -c --arg head "$head" --slurpfile facts "$facts" "$PLACE" "$declared" --args "${!mirrored[@]}" > "$placed" ||
      die "GitHub answered first parents of $builder from $head that form a cycle: nothing changed this pass"
    ((${#chain[@]})) || mapfile -t chain < <(jq -r '.path[]' "$placed")
    read -r type sha < <(jq -r '.request | join(" ")' "$placed")
    case "$type" in
      "") break ;;
      cycle)
        GAP="a cycle of tag objects at $sha"
        break
        ;;
      tag)
        path="/repos/$builder/git/tags/$sha" shape=".sha == \$head and $OBJECT"
        projection='{sha, type: "tag", target: .object.sha}, (.object | {sha, type})'
        ;;
      commit) path="/repos/$builder/commits?sha=$sha&per_page=100" shape="$COMMITS_SHAPE" projection="$COMMIT_FACTS" ;;
    esac
    if ! evidence "$path" "$type"; then
      [[ -n "$GAP" ]] || {
        GAP="the bound of 8 further reads"
        gap_labels=unplaced
      }
      break
    fi
    readable "$path" "$shape" --arg head "$sha" --slurpfile known "$facts"
    admit "$path" "$projection"
  done
  if limited "$builder" "$path"; then return 0; fi
  while IFS=$'\t' read -r state sha type boundary labels; do
    case "$state" in
      late) word refused "$builder@$sha" "$builder@$sha: tagged $labels, it is late: main's first parents reach \
$boundary, which the mirror lists, first: refused while the tag stands; a new commit the owner accepts can carry its \
change, or the owner withdraws the tag" ;;
      outside) word notice "" "$builder: the $type $sha, tagged $labels, lies outside main's first parents from $head: \
no delivery waits for it" ;;
      met | owed | unplaced) ;;
    esac
  done < <(jq -r "$LABELS"'.targets[] | [.state, .sha, .type, .boundary, (.labels | labels)] | @tsv' "$placed")
  # The oldest owed commit bounds both binding loops (A18 §3); a path past the first page serves
  # the walk only to reach it, and a newer prefix skipped leaves no newest success to claim.
  read -r cut OWED OWED_LABELS < <(jq -r "$LABELS"'.owed | "\(.index // 0) \(.sha // "") \(.labels // [] | labels)"' "$placed")
  if [[ -n "$GAP" ]]; then
    labels="$(jq -r --arg field "$gap_labels" "$LABELS"'.[$field] | labels' "$placed")"
    word refused "" "$builder: the placement of $labels is unresolved at $GAP, from $head verified to \
$(jq -r '.path[-1]' "$placed"): nothing of $builder is bound this pass: refused"
    return 0
  fi
  ((cut < ${#chain[@]})) || mapfile -t chain < <(jq -r '.path[]' "$placed")
  ((cut == 0)) || met=true
  ((cut == 0)) || word notice "$builder@$head" "$builder@$head: outside this pass's binding range, which ends at \
$OWED, tagged $OWED_LABELS: it waits for that delivery"
  # The owed commit's runs, read by its SHA for each workflow the row names and in every status,
  # replace what the listing showed of them, whole or not at all (A18 §3).
  for workflow in "${LIST[@]}"; do
    [[ -n "$OWED" ]] || break
    path="/repos/$builder/actions/workflows/${workflow##*/}/runs?branch=main&head_sha=$OWED&per_page=100"
    PAGED=1 github_json "$path" "$RUNS_SHAPE"
    if limited "$builder" "$path" "$OWED"; then return 0; fi
    if [[ -n "$LINK" ]] || ! jq -e --arg sha "$OWED" --arg workflow "$workflow" --slurpfile listed \
      "$STEP_DIR/$builder/runs.json" "$TARGETED" "$ANSWER" > /dev/null; then
      word refused "$builder@$OWED" "$builder@$OWED: GitHub's runs of $workflow for it at $path are incomplete or \
contradict its listing: none is taken to be absent, and nothing of $builder is bound this pass: refused"
      return 0
    fi
    replace "$STEP_DIR/$builder/runs.json" -c --arg workflow "$workflow" --arg sha "$OWED" --slurpfile answer "$ANSWER" \
      '.[$workflow] |= map(select(.head_sha != $sha)) + $answer[0].workflow_runs' "$STEP_DIR/$builder/runs.json"
  done
  while IFS=$'\t' read -r commit text; do
    word refused "$builder@$commit" "$text"
  done < <(jq -r --arg builder "$builder" --arg events "${EVENTS[$builder]}" "$RULES"' to_entries[] | .key as $workflow
    | .value[] | select(.status == "completed" and .conclusion == "success") | unbound($builder; $workflow; $events)
    as $field | select($field) | [.head_sha, "\($builder) run \(.id): its \($field[0]) is \($field[1]) where the table "
    + "admits \($field[2]): not bound"] | @tsv' "$STEP_DIR/$builder/runs.json")
  jq -c --arg builder "$builder" --arg events "${EVENTS[$builder]}" "$RULES"' with_entries(.key as $workflow
    | .value |= (map(select(.status == "completed" and .conclusion == "success"
      and unbound($builder; $workflow; $events) == null)) | sort_by(.id)))' "$STEP_DIR/$builder/runs.json" > "$BOUND"
  # The walk ends at the first mirrored commit, once its pending names are bound again: the mirror
  # takes a record only after Harbor's stood, so no pass binds a commit older than it.
  for commit in "${chain[@]}"; do
    [[ ! -v "mirrored[$commit]" || -v "pending[$commit]" ]] || break
    walked+=("$commit")
    [[ ! -v "mirrored[$commit]" ]] || break
  done
  # A rate limit keeps the pending sets already bound, so bind the oldest first.
  for ((index = ${#walked[@]} - 1; index >= cut; index--)); do
    commit="${walked[index]}"
    [[ -v "pending[$commit]" ]] || continue
    if [[ "$PEER_FOLLOWER" == true ]]; then
      hold_record "$builder@$commit" "peer-follower does not publish Harbor pending records"
      continue
    fi
    qualify "$builder" "$commit"
    [[ -z "$LIMITED" ]] || return 0
    [[ "$commit" != "$OWED" || "$OUTCOME" != un* ]] || obstruction "$builder" "$commit" "${WHY#no bound run of }" "$head" notice
    [[ "$commit" != "$head" ]] || outcome="$OUTCOME"
    if [[ "$OUTCOME" == qualified ]]; then
      bind "$builder" "$commit" "$BINDING" null
      [[ -z "$LIMITED" ]] || return 0
    fi
    [[ -z "$WHY" ]] || hold_record "$builder@$commit" "$WHY" "$REFUSAL"
  done
  if [[ "$PEER_FOLLOWER" == true ]]; then
    mapfile -t peer_commits < <(jq -r --argjson names "${NAMES_OF[$builder]}" --arg commit_tag "$COMMIT_TAG" '
      (.repositories // {}) as $repos
      | [.restores[] | . as $r | select(($r.name | IN($names[])) and ($r.tag | type == "string" and test($commit_tag))
          and (($repos[$r.name].harbor // {}) | has($r.tag) | not)) | $r.tag[:40]]
      | unique[]' "$WORK/survey.json")
    for commit in "${peer_commits[@]}"; do
      verify_peer_restore "$builder" "$commit"
      [[ -z "$LIMITED" ]] || return 0
      peer_checked["$commit"]=1
    done
  fi
  for commit in "${walked[@]:cut}"; do
    # supersedes (7.5): the commits walked after the candidate that are neither pending nor recorded.
    [[ -z "$candidate" || -v "pending[$commit]" || -v "recorded[$commit]" ]] || later+=("$commit")
    if [[ -v "peer_checked[$commit]" ]]; then
      met=true
      searching=false
      continue
    fi
    if [[ -v "pending[$commit]" ]]; then
      met=true
      [[ -v "HELD[$builder@$commit]" ]] || searching=false
      continue
    fi
    if [[ -v "HELD[$builder@$commit]" || -v "recorded[$commit]" ]]; then
      met=true
      continue
    fi
    [[ "$searching" == true ]] || continue
    qualify "$builder" "$commit"
    [[ -z "$LIMITED" ]] || return 0
    [[ "$commit" != "$OWED" || "$OUTCOME" != un* ]] || obstruction "$builder" "$commit" "${WHY#no bound run of }" "$head"
    [[ "$commit" != "$head" ]] || outcome="$OUTCOME"
    if [[ -n "$REFUSAL" ]]; then
      word refused "$builder@$commit" "$REFUSAL"
      met=true
    fi
    [[ "$OUTCOME" != qualified ]] || candidate="$commit" binding="$BINDING" candidate_met="$met" searching=false
  done
  # A pending record the walk did not reach is held, once per commit, in the order records[] lists them.
  for commit in "${order[@]}"; do
    [[ " ${walked[*]} " != *" $commit "* ]] || continue
    text="outside the commits of main this pass reads"
    [[ " ${chain[*]} " != *" $commit "* ]] || text="an older set"
    hold_record "$builder@$commit" "$text"
  done
  if [[ -n "$candidate" ]]; then
    if [[ "$PEER_FOLLOWER" == true ]]; then
      check_peer_candidate "$builder" "$candidate" "$binding"
      [[ -z "$LIMITED" ]] || return 0
      [[ -z "$REFUSAL" ]] || word refused "$builder@$candidate" "$REFUSAL"
    else
      supersedes="$(jq -c '. as $bound | $ARGS.positional | map(. as $commit
        | select(all($bound[]; any(.[]; .head_sha == $commit))))' "$BOUND" --args "${later[@]}")"
      bind "$builder" "$candidate" "$binding" "$supersedes"
      [[ -z "$LIMITED" ]] || return 0
      [[ -z "$REFUSAL" ]] || word refused "$builder@$candidate" "$REFUSAL"
    fi
  fi
  case "${CHECKS[$builder]}" in
    none)
      [[ -n "$candidate" && "$candidate_met" == false && ! -v "HELD[$builder@$candidate]" ]] || return 0
      clock="$(jq -r .run.updated_at <<< "$binding")"
      if stale "$clock"; then
        word stale "$builder@$candidate" "$builder: $candidate (run $(jq -r .run.id <<< "$binding")) is the newest \
success of ${LIST[0]} on main and is undelivered since $clock"
      fi
      ;;
    .github/workflows/*)
      [[ ! -v "mirrored[$head]" && ! -v "HELD[$builder@$head]" ]] || return 0
      clock="$(jq -r --arg builder "$builder" --arg events "${EVENTS[$builder]}" --arg head "$head" "$RULES"'
        [to_entries[] | .key as $workflow | .value[] | select(.head_sha == $head
          and unbound($builder; $workflow; $events) == null) | .created_at] | min_by(fromdateiso8601) // ""' \
        "$STEP_DIR/$builder/runs.json")"
      if [[ -n "$clock" ]] && stale "$clock"; then
        # A head the cutoff skipped keeps its own outcome, from metadata read after the bindings.
        if ((cut)); then
          MISSING=1 qualify "$builder" "$head"
          # A limit met here came after every binding: it explains no owed set's.
          if [[ -n "$LIMITED" ]]; then LIMITED="" && return 0; fi
          [[ -z "$REFUSAL" ]] || word refused "$builder@$head" "$REFUSAL"
          outcome="$OUTCOME"
        fi
        case "$outcome" in
          unbuilt | partial)
            word stale "$builder@$head" "$builder: main is at $head and no run of ${LIST[0]} succeeded for it"
            ;;
          unchecked) word stale "$builder@$head" "$builder: main is at $head and ${LIST[1]} did not succeed for it" ;;
          refused | qualified) ;;
        esac
      fi
      ;;
  esac
}

# fetch (4.1, 7): GitHub read under the read token, and each set the walk binds bound.
function fetch() {
  local builder held text rogue_name rogue_tag
  API="${ARG["--github-api"]:-https://api.github.com}" ANSWER="$STEP_DIR/answer" SETS='[]' VERIFIED_RESTORES='[]'
  printf -v NOW '%(%s)T' -1
  while IFS= read -r held; do HELD["$held"]=1; done < <(jq -r '.words[] | select(.kind | IN("held", "accepted")) | .set' "$WORK/survey.json")
  for builder in "${BUILDERS[@]}"; do
    fetch_builder "$builder"
    # An owed set is named with its labels on every pass, bound or not (A18 §4).
    [[ -n "$OWED" ]] || continue
    text="not bound this pass"
    [[ -z "$LIMITED" ]] || text+=": GitHub's rate limit at $LIMITED ended its builder's pass first"
    [[ "$SETS" != *"\"set\":\"$builder@$OWED\""* ]] || text="bound for this pass"
    word notice "$builder@$OWED" "$builder@$OWED: tagged $OWED_LABELS, $text"
  done
  if [[ "$PEER_FOLLOWER" == true ]]; then
    while IFS=$'\t' read -r rogue_name rogue_tag; do
      if [[ -z "$rogue_name" || ! -v "OWNER[$rogue_name]" || ! "$rogue_tag" =~ $COMMIT_TAG ]]; then
        word refused "${rogue_name:-survey}:${rogue_tag:-unknown}" \
          "fetch refused ${rogue_name:-unknown}:${rogue_tag:-unknown}: absent-in-Harbor mirror restore is not a table-owned commit tag: refused" true
      fi
    done < <(jq -r '(.repositories // {}) as $repos | .restores[] | . as $r
      | select((($repos[$r.name].harbor // {}) | has($r.tag) | not))
      | [($r.name // ""), ($r.tag // "")] | @tsv' "$WORK/survey.json")
  fi
  rm -f -- "$ANSWER" "$STEP_DIR/artifacts.json"
  replace "$WORK/fetch.json" -n --slurpfile sets <(printf '%s' "$SETS") --slurpfile words <(printf '%s' "$WORDS") \
    --slurpfile verified_restores <(printf '%s' "$VERIFIED_RESTORES") \
    '{schema: 1, sets: $sets[0], words: $words[0]} + (if ($verified_restores[0] | length) > 0 then {verified_restores: $verified_restores[0]} else {} end)'
}

function earlier_holds() {
  local file kind set
  for file in "$@"; do
    while IFS=$'\t' read -r kind set; do
      case "$kind" in
        held | accepted) HELD["$set"]=1 ;;
        refused) FENCED["$set"]=1 ;;
      esac
    done < <(jq -r --arg step "$file" '.words[]
      | select(.kind == "held" or .kind == "accepted" or (($step == "survey" or $step == "fetch") and .kind == "refused" and .fence == true))
      | select(.set | type == "string" and length > 0) | [.kind, .set] | @tsv' "$WORK/$file.json")
  done
}

# Only the final step counts the pass's words; earlier words stay in their own files.
function delivery_result() {
  local file delivered refused held stale accepted
  local -a files=()
  for file in survey fetch import mirror; do
    [[ ! -f "$WORK/$file.json" ]] || files+=("$WORK/$file.json")
  done
  read -r delivered refused held stale accepted < <(jq -rs '
    ([.[] | .delivered[]?] | unique | length) as $delivered | [.[] | .words[]] as $words
    | [$delivered] + [("refused", "held", "stale", "accepted") as $kind | $words | map(select(.kind == $kind)) | length]
    | @tsv' "${files[@]}")
  ((accepted == 0)) || printf 'delivery of %s: %s accepted by the delivery table\n' "${HARBOR##*/}" "$accepted"
  printf 'delivery of %s: %s delivered, %s refused, %s held, %s stale\n' \
    "${HARBOR##*/}" "$delivered" "$refused" "$held" "$stale"
  ((refused + held + stale == 0))
}

function registry_digest() { # inspect read arguments and reference
  READ_STATUS=0 SERVED=""
  copy_tool inspect --raw "$@" > "$STEP_DIR/manifest" || READ_STATUS=$?
  if ((READ_STATUS == 0)); then
    SERVED="$(sha256 "$STEP_DIR/manifest")"
  elif ((READ_STATUS == 2)) || { ! denied "${!#}" && [[ "${LAST,,}" =~ $ABSENT ]]; }; then
    READ_STATUS=2
  fi
}

function harbor_digest() { # reference
  registry_digest --no-creds "docker://$1"
}

function import_refused() { # reference [pre-write finding]
  if [[ $# == 2 ]]; then
    word refused "$SET_ID" "import refused $1 ($2): the set is not imported"
  else
    word refused "$SET_ID" "Harbor refused $1 ($LAST): the set is not imported"
  fi
}

# Names come from the table, never a delivery document or an output's set string.
function whole_set() { # step binding
  local name verdict reason
  local -a owners=()
  for name in "${!OWNER[@]}"; do owners+=("$name" "${OWNER[$name]}"); done
  verdict="$(jq -c "$WHOLE_SET" --args "${owners[@]}" <<< "$2")"
  SET_ID="$(jq -r .set <<< "$verdict")" reason="$(jq -r .reason <<< "$verdict")"
  [[ -n "$reason" ]] || return 0
  [[ "$SET_ID" == fetch.json ]] || FENCED["$SET_ID"]=1
  word refused "$SET_ID" "$1 refused $SET_ID: its binding in fetch.json is not a whole set ($reason): the set is not ${1}ed"
  return 1
}

function destination_check() { # validation mode name tag builder commit
  local mode="$1" name="$2" tag="$3" builder="$4" why=""
  if [[ -z "$name" || ! -v "OWNER[$name]" || ("$mode" == pass && (-z "$builder" || "${OWNER[$name]}" != "$builder")) ]]; then
    if [[ "$mode" == restore ]]; then
      why="$name is not a name of the table"
    else why="$name is not a name of ${builder:-an empty builder}"; fi
  elif [[ "$mode" == pass && ! "$5" =~ ^$COMMIT$ ]]; then
    why="$5 is not 40 hex"
  fi
  [[ -n "$why" ]] || return 0
  import_refused "$HARBOR/$name:$tag" "$why"
  return 1
}

function layout_check() { # layout digest reference
  local listed=nothing
  if document_fault "$1/index.json"; then
    listed="$(jq -r '[.manifests[]?.digest] | if length == 0 then "nothing" else join(", ") end' \
      "$1/index.json" 2> /dev/null)" || listed=nothing
    if jq -e --arg digest "$2" '(.manifests | type == "array" and length == 1)
      and .manifests[0].digest == $digest' "$1/index.json" > /dev/null 2>&1; then
      return 0
    fi
  fi
  import_refused "$3" "its layout names $listed, not $2"
  return 1
}

function import_conflict() { # reference expected
  word held "$SET_ID" "$1 is $SERVED in Harbor and run $RUN_ID built $2, and no delivery record at both registries \
names $SERVED: held, nothing written; an operator decides which digest stands and deletes the tag where it does not"
}

function verify_staged_member() { # member builder commit
  local member="$1" builder="$2" commit="$3" target name digest staged dual children expected_dual=false
  local reference expected_staged peer_staged="" manifest="$STEP_DIR/staged-manifest" config="$STEP_DIR/staged-config"
  local fault="" expected_cfg_digest expected_cfg_size actual_cfg_size scratch descriptor observed_children
  local FAULT="" LINK="" CLOSURE=""
  local -a READ=(--authfile "${ARG["--harbor-authfile"]}")
  target="$(jq -r '.target // ""' <<< "$member")"
  name="$(jq -r .name <<< "$member")"
  digest="$(jq -r .digest <<< "$member")"
  staged="$(jq -r .staged <<< "$member")"
  dual="$(jq -r 'if .dual == true then "true" elif .dual == false then "false" else "invalid" end' <<< "$member")"
  children="$(jq -c '.children // null' <<< "$member")"
  reference="$HARBOR/$name:$commit"
  destination_check pass "$name" "$commit" "$builder" "$commit" || return 1
  if [[ -z "$STAGE_PREFIX" ]]; then
    import_refused "$reference" "the delivery table declares no stage prefix"
    return 1
  fi
  if [[ ! "$target" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]{0,47}$ || ! "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
    import_refused "$reference" "staged member target or digest is invalid"
    return 1
  fi
  expected_staged="${HARBOR_AUTHORITY}/${STAGE_PREFIX}/${builder,,}/$target@$digest"
  if [[ -n "$RESTORE_PEER_AUTHORITY" && "$RESTORE_PEER_AUTHORITY" != "$HARBOR_AUTHORITY" ]]; then
    peer_staged="${RESTORE_PEER_AUTHORITY}/${STAGE_PREFIX}/${builder,,}/$target@$digest"
  fi
  if [[ "$staged" != "$expected_staged" && (-z "$peer_staged" || "$staged" != "$peer_staged") ]]; then
    import_refused "$reference" "staged reference $staged does not match expected $expected_staged${peer_staged:+ or $peer_staged}"
    return 1
  fi
  if [[ -v "DUAL[$name]" ]]; then expected_dual=true; fi
  if [[ "$dual" != "$expected_dual" ]]; then
    import_refused "$reference" "staged dual flag disagrees with trusted image profile"
    return 1
  fi
  if [[ "$expected_dual" == true ]] && ! jq -ne --argjson c "$children" '
    def digest: type == "string" and test("\\Asha256:[0-9a-f]{64}\\z");
    $c | type == "object" and keys == ["linux/amd64", "linux/arm64"]
      and all(.[]; digest) and ([.[]] | unique | length) == 2
  ' > /dev/null 2>&1; then
    import_refused "$reference" "staged dual member lacks valid receipt children"
    return 1
  fi
  if ! copy_tool inspect --raw "${READ[@]}" "docker://$staged" > "$manifest"; then
    import_refused "$reference" "could not inspect staged manifest $staged ($LAST)"
    return 1
  fi
  if [[ "$(sha256 "$manifest")" != "$digest" ]]; then
    rm -f -- "$manifest"
    import_refused "$reference" "staged manifest does not hash to $digest"
    return 1
  fi
  fault="$(document_fault "$manifest" "its manifest" "$EXACT")" || fault="its manifest is not one JSON object"
  if [[ -z "$fault" && "$expected_dual" == true ]]; then
    if ! is_index "$manifest"; then
      fault="the root is not an OCI index"
    else
      scratch="$STEP_DIR/staged-dual"
      rm -rf -- "$scratch"
      mkdir -p -- "$scratch/blobs/sha256"
      descriptor="$(jq -cn --arg mediaType "$OCI_INDEX" --arg digest "$digest" \
        --argjson size "$(stat -c %s -- "$manifest")" \
        '{mediaType: $mediaType, digest: $digest, size: $size}')"
      dual_closure "$manifest" "$descriptor" "$scratch" "docker://${staged%@*}" check-links
      rm -rf -- "$scratch"
      fault="$FAULT"
      if [[ -z "$fault" && -n "$LINK" ]]; then
        fault="its configuration links it to $LINK, a repository of $ORG"
      elif [[ -z "$fault" ]]; then
        observed_children="$(jq -c '.manifests | map({key: ("linux/" + .platform.architecture), value: .digest}) | from_entries' "$manifest")"
        if ! jq -ne --argjson a "$observed_children" --argjson b "$children" '$a == $b' > /dev/null; then
          fault="staged dual index children do not match receipt children"
        fi
      fi
    fi
  elif [[ -z "$fault" ]]; then
    if (($(stat -c %s -- "$manifest") > 4194304)); then
      fault="the manifest is not a bounded OCI image manifest"
    fi
    [[ -n "$fault" ]] || fault="$(image_manifest_fault "$manifest" false)" || fault="the manifest is not an OCI image manifest"
    [[ -n "$fault" ]] || fault="$(manifest_bounds "$manifest" image)" || fault="the manifest is not an OCI image manifest"
    if [[ -z "$fault" ]]; then
      if ! copy_tool inspect --raw --config "${READ[@]}" "docker://$staged" > "$config"; then
        fault="could not inspect staged config ($LAST)"
      else
        read -r expected_cfg_digest expected_cfg_size < <(jq -r '"\(.config.digest) \(.config.size)"' "$manifest")
        actual_cfg_size="$(stat -c %s -- "$config")"
        if [[ "$actual_cfg_size" != "$expected_cfg_size" || "$(sha256 "$config")" != "$expected_cfg_digest" ]]; then
          fault="staged config blob does not match its manifest descriptor"
        else
          fault="$(document_fault "$config" "its config" "$CONFIG")" || fault="its config is not one JSON object"
          if [[ -z "$fault" ]]; then
            LINK="$(source_link "$config" "$manifest")"
            [[ -z "$LINK" ]] || fault="its configuration links it to $LINK, a repository of $ORG"
          fi
        fi
      fi
    fi
  fi
  rm -f -- "$manifest" "$config"
  if [[ -n "$fault" ]]; then
    import_refused "$reference" "$fault"
    return 1
  fi
}

# A successful copy and an immutable refusal both need the tag read back.
function import_destination() { # name tag digest source builder commit [kind: archive|staged]
  local name="$1" tag="$2" expected="$3" src="$4" builder="$5" commit="$6" kind="${7:-archive}"
  local reference="$HARBOR/$1:$2" status=0 written=""
  local -a src_args=()
  destination_check pass "$name" "$tag" "$builder" "$commit" || return 1
  if [[ "$kind" == staged ]]; then
    src_args=(--src-authfile "${ARG["--harbor-authfile"]}" "docker://$src")
  else
    layout_check "$src" "$expected" "$reference" || return 1
    src_args=("oci:$src")
  fi
  harbor_digest "$reference"
  if ((READ_STATUS == 2)); then
    rm -f -- "$STEP_DIR/digest"
    copy_tool copy --all --preserve-digests --dest-authfile "${ARG["--harbor-authfile"]}" \
      --digestfile "$STEP_DIR/digest" "${src_args[@]}" "docker://$reference" > /dev/null || status=$?
    if ((status == 0)); then
      [[ ! -f "$STEP_DIR/digest" ]] || IFS= read -r written < "$STEP_DIR/digest" || :
      if [[ "$written" != "$expected" ]]; then
        LAST="the copy's digest is ${written:-nothing}, not $expected"
        import_refused "$reference"
        return 1
      fi
    elif [[ "$LAST" != *'configured as immutable'* ]]; then
      import_refused "$reference"
      return 1
    fi
    harbor_digest "$reference"
  fi
  if ((READ_STATUS)); then
    import_refused "$reference"
    return 1
  fi
  if [[ "$SERVED" == "$expected" ]]; then
    import_closure "$name" "$tag" "$expected"
    return
  fi
  import_conflict "$reference" "$expected"
  return 1
}

function is_peer_restore() { # name tag
  [[ "$MODE" == pass && "$PEER_FOLLOWER" == true && ! -v "HARBOR_LISTED[$1:$2]" ]]
}

function import_restore() { # name tag digest layout
  local name="$1" tag="$2" expected="$3" layout="$4" reference="$HARBOR/$1:$2" destination status=0 already=false
  local peer_restore=false
  SET_ID="$name:$tag"
  destination_check restore "$name" "$tag" "" "" || return 0
  SET_ID="$(set_of "$name" "$tag")"
  [[ ! -v "FENCED[$SET_ID]" ]] || return 0
  [[ ! -v "HELD[$SET_ID]" ]] || return 0
  if is_peer_restore "$name" "$tag"; then
    peer_restore=true
    if [[ "${VERIFIED_PEER["$name:$tag"]:-}" != "$expected" ]]; then
      return 0
    fi
  fi
  harbor_digest "$reference"
  if ((READ_STATUS == 0)) && [[ "$SERVED" == "$expected" ]]; then
    already=true
  fi
  if ((READ_STATUS != 0 && READ_STATUS != 2)); then
    import_refused "$reference"
    [[ "$peer_restore" != true ]] || FENCED["$SET_ID"]=1
    return 0
  fi
  destination="$HARBOR/$name@$expected"
  if [[ "$MODE" == restore || "$peer_restore" == true ]]; then
    destination="$reference"
  fi
  if ((READ_STATUS == 2)); then
    layout_check "$layout" "$expected" "$reference" || return 0
    copy_tool copy --all --preserve-digests --dest-authfile "${ARG["--harbor-authfile"]}" \
      "oci:$layout" "docker://$destination" > /dev/null || status=$?
    if ((status)) && [[ "$LAST" != *'configured as immutable'* ]]; then
      import_refused "$reference"
      [[ "$peer_restore" != true ]] || FENCED["$SET_ID"]=1
      return 0
    fi
    harbor_digest "$reference"
  fi
  if ((READ_STATUS != 0 && READ_STATUS != 2)) || { ((READ_STATUS == 2)) && [[ "$peer_restore" == true ]]; }; then
    import_refused "$reference"
    [[ "$peer_restore" != true ]] || FENCED["$SET_ID"]=1
    return 0
  fi
  if ((READ_STATUS == 0)) && [[ "$SERVED" == "$expected" ]]; then
    if [[ "$tag" =~ $RECORD_TAG ]] || { [[ "$tag" =~ ^$COMMIT$ ]] &&
      { [[ "$peer_restore" == true ]] || jq -e --arg index "$OCI_INDEX" '.manifests[0].mediaType == $index' "$layout/index.json" > /dev/null 2>&1; }; }; then
      if ! import_closure "$name" "$tag" "$expected"; then
        if [[ "$tag" =~ $RECORD_TAG || "$peer_restore" == true ]]; then FENCED["$SET_ID"]=1; fi
        return 0
      fi
    fi
    if [[ "$MODE" == restore || "$peer_restore" == true ]]; then
      word notice "$SET_ID" "$reference: restored from the mirror as $expected"
    elif [[ "$already" == false ]]; then
      word notice "$SET_ID" "$HARBOR/$name@$expected: Harbor lists it and serves no manifest: restored from the mirror"
    fi
  elif [[ "$peer_restore" == true ]]; then
    word held "$SET_ID" "$reference is $SERVED in Harbor and the mirror serves $expected: held, nothing written; an operator decides which digest stands"
  else
    word held "$SET_ID" "$reference: Harbor lists it and serves no manifest, and the mirror's $expected does not \
restore it: held, nothing written; an operator decides which digest stands"
  fi
}

function import_closure() { # name tag digest
  if [[ "$2" =~ $RECORD_TAG ]]; then
    reader_pull harbor "$1" "$3" record
  else
    harbor_reader_pull "$1" "$3"
  fi || {
    import_refused "$HARBOR/$1:$2" "an anonymous reader cannot pull it ($LAST)"
    return 1
  }
}

function harbor_reader_pull() { # name digest
  local key="$1@$2"
  if [[ ! -v "pulled_members[$key]" ]]; then
    if reader_pull harbor "$1" "$2"; then
      pulled_members["$key"]=0
    else pulled_members["$key"]="1:$LAST"; fi
  fi
  [[ "${pulled_members[$key]}" != 0 ]] || return 0
  LAST="${pulled_members[$key]#*:}"
  return 1
}

# Restore records depend on the members they name, grouped by the table, not their author.
function restore_record_eligible() { # restore entry
  local name tag digest layout owner commit finding="" member reference expected prefix="$HARBOR/"
  name="$(jq -r .name <<< "$1")" tag="$(jq -r .tag <<< "$1")"
  digest="$(jq -r .digest <<< "$1")" layout="$(jq -r .layout <<< "$1")"
  SET_ID="$name:$tag"
  destination_check restore "$name" "$tag" "" "" || return 1
  SET_ID="$(set_of "$name" "$tag")" owner="${OWNER[$name]}" commit="${tag%.delivery}"
  if [[ "$MODE" == pass && (-v "FENCED[$SET_ID]" || -v "HELD[$SET_ID]") ]]; then return 1; fi
  if is_peer_restore "$name" "$tag" && [[ "${VERIFIED_PEER["$name:$tag"]:-}" != "$digest" ]]; then
    return 1
  fi
  pulled_record "$layout" "$digest"
  if [[ -z "$RECORDED" ]]; then
    finding="its record is unreadable"
  elif ! jq -e '.images | type == "array" and length > 0 and all(.[]; type == "object"
    and all(.harbor, .digest; type == "string" and length > 0))' "$RECORDED" > /dev/null; then
    finding="its record has no non-empty images array of members with harbor and digest"
  else
    if is_peer_restore "$name" "$tag"; then
      prefix="$RESTORE_PEER_HARBOR/"
    elif [[ ("$MODE" == restore || "$PEER_FOLLOWER" == true) && -n "$RESTORE_PEER_HARBOR" ]] &&
      jq -e --arg prefix "$RESTORE_PEER_HARBOR/" '.images[0].harbor | startswith($prefix)' "$RECORDED" > /dev/null; then
      prefix="$RESTORE_PEER_HARBOR/"
    fi
    # Every member must use the same registry and match a literal owned reference.
    reference="$(jq -r --arg prefix "$prefix" --arg commit "$commit" --argjson names "${NAMES_OF[$owner]}" '
      first(.images[].harbor | . as $reference
        | select(any($names[]; $reference == ($prefix + . + ":" + $commit)) | not)) // ""' "$RECORDED")"
    if [[ -n "$reference" ]]; then
      finding="its record names $reference, which is not a member of $SET_ID in the table"
    else
      while IFS= read -r member; do
        reference="$(jq -r --arg prefix "$prefix" --arg commit "$commit" --argjson names "${NAMES_OF[$owner]}" '
          .harbor as $reference | $names[] | select($reference == ($prefix + . + ":" + $commit))' <<< "$member")"
        expected="$(jq -r .digest <<< "$member")"
        harbor_digest "$HARBOR/$reference:$commit"
        if ((READ_STATUS != 0)) || [[ "$SERVED" != "$expected" ]]; then
          finding="its record names $HARBOR/$reference@$expected, which Harbor does not serve at $HARBOR/$reference:$commit after this restore"
          break
        fi
        if ! harbor_reader_pull "$reference" "$expected"; then
          word refused "$SET_ID" "$HARBOR/$name:$tag: its record names $HARBOR/$reference@$expected, whose manifest Harbor serves and which an anonymous reader cannot pull ($LAST): the record is not restored; an operator removes $HARBOR/$reference:$commit before restoring again"
          return 1
        fi
      done < <(jq -c '.images[]' "$RECORDED")
    fi
  fi
  [[ -n "$finding" ]] || return 0
  word refused "$SET_ID" "$HARBOR/$name:$tag: $finding: the record is not restored"
  return 1
}

function import() {
  local entry builder commit name tag digest layout staged bound member complete
  local -a members bindings=() records=()
  local -A FENCED=() pulled_members=() VERIFIED_PEER=() HARBOR_LISTED=()
  if [[ "$MODE" == pass ]]; then
    while IFS= read -r bound; do
      whole_set import "$bound" && bindings+=("$bound")
    done < <(jq -c '.sets[]' "$WORK/fetch.json")
    if [[ "$PEER_FOLLOWER" == true ]]; then
      while IFS=$'\t' read -r name tag; do
        [[ -z "$name" || -z "$tag" ]] || HARBOR_LISTED["$name:$tag"]=1
      done < <(jq -r '(.repositories // {}) | to_entries[] | .key as $name | (.value.harbor // {}) | keys[] | [$name, .] | @tsv' "$WORK/survey.json")
      while IFS=$'\t' read -r name tag digest; do
        if [[ -n "$name" && -v "OWNER[$name]" && "$tag" =~ $COMMIT_TAG && "$digest" =~ ^sha256:[0-9a-f]{64}$ ]]; then
          VERIFIED_PEER["$name:$tag"]="$digest"
        fi
      done < <(jq -r '(.verified_restores // []) | if type == "array" then .[] else empty end | objects
        | select(all(.name, .tag, .digest; type == "string" and length > 0)) | [.name, .tag, .digest] | @tsv' "$WORK/fetch.json")
    fi
  fi
  earlier_holds survey
  [[ "$MODE" != pass ]] || earlier_holds fetch
  : > "$STEP_DIR/imported"
  while IFS= read -r entry; do
    name="$(jq -r .name <<< "$entry")" tag="$(jq -r .tag <<< "$entry")"
    digest="$(jq -r .digest <<< "$entry")" layout="$(jq -r .layout <<< "$entry")"
    import_restore "$name" "$tag" "$digest" "$layout"
  done < <(jq -c '.restores[] | select(.tag | endswith(".delivery") | not)' "$WORK/survey.json")
  while IFS= read -r entry; do
    if restore_record_eligible "$entry"; then
      records+=("$entry")
    else FENCED["$SET_ID"]=1; fi
  done < <(jq -c '.restores[] | select(.tag | endswith(".delivery"))' "$WORK/survey.json")
  for entry in "${records[@]}"; do
    name="$(jq -r .name <<< "$entry")" tag="$(jq -r .tag <<< "$entry")"
    digest="$(jq -r .digest <<< "$entry")" layout="$(jq -r .layout <<< "$entry")"
    import_restore "$name" "$tag" "$digest" "$layout"
  done
  if [[ "$MODE" == pass ]]; then
    for bound in "${bindings[@]}"; do
      builder="$(jq -r .builder <<< "$bound")" commit="$(jq -r .commit <<< "$bound")"
      SET_ID="$builder@$commit" RUN_ID="$(jq -r .run <<< "$bound")" complete=true
      if [[ "$PEER_FOLLOWER" == true ]]; then
        import_refused "$SET_ID" "peer-follower does not import direct build sets"
        continue
      fi
      [[ ! -v "FENCED[$SET_ID]" ]] || continue
      [[ ! -v "HELD[$SET_ID]" ]] || continue
      mapfile -t members < <(jq -c '.members | sort_by(.target)[]' <<< "$bound")
      # A forged set identity cannot bypass a table-owned member's hold.
      for member in "${members[@]}"; do
        name="$(jq -r .name <<< "$member")"
        if [[ -v "OWNER[$name]" && -v "HELD[$(set_of "$name" "$commit")]" ]]; then complete=false; fi
      done
      [[ "$complete" == true ]] || continue
      for member in "${members[@]}"; do
        staged="$(jq -r '.staged // ""' <<< "$member")"
        if [[ -n "$staged" ]]; then
          verify_staged_member "$member" "$builder" "$commit" || {
            complete=false
            break
          }
        fi
      done
      [[ "$complete" == true ]] || continue
      for member in "${members[@]}"; do
        name="$(jq -r .name <<< "$member")" digest="$(jq -r .digest <<< "$member")"
        staged="$(jq -r '.staged // ""' <<< "$member")"
        if [[ -n "$staged" ]]; then
          import_destination "$name" "$commit" "$digest" "$staged" "$builder" "$commit" staged || {
            complete=false
            break
          }
        else
          layout="$(jq -r .layout <<< "$member")"
          import_destination "$name" "$commit" "$digest" "$layout" "$builder" "$commit" archive || {
            complete=false
            break
          }
        fi
      done
      [[ "$complete" == true ]] || continue
      digest="$(jq -r .record.digest <<< "$bound")" layout="$(jq -r .record.layout <<< "$bound")"
      for member in "${members[@]}"; do
        name="$(jq -r .name <<< "$member")"
        import_destination "$name" "$commit.delivery" "$digest" "$layout" "$builder" "$commit" || {
          complete=false
          break
        }
      done
      [[ "$complete" != true ]] || jq -cn --arg set "$SET_ID" '$set' >> "$STEP_DIR/imported"
    done
  fi
  replace "$WORK/import.json" -n --arg mode "$MODE" --slurpfile imported "$STEP_DIR/imported" \
    --slurpfile words <(printf '%s' "$WORDS") '{schema: 1, mode: $mode, imported: $imported, words: $words[0]}'
  [[ "$MODE" != restore ]] || delivery_result
}

function mirror_digest() { # name tag
  registry_digest --authfile "${ARG["--mirror-authfile"]}" "docker://$MIRROR/$1:$2"
}

function mirror_refused() { # name
  word refused "$SET_ID" "the mirror refused $MIRROR/$1 ($LAST): Harbor holds it, the set is not delivered"
}

function mirror_conflict() { # name tag Harbor digest mirror digest
  word held "$SET_ID" "$HARBOR/$1:$2 is $3 in Harbor and $4 in the mirror: held, nothing written; an operator \
decides which digest stands and deletes the tag at the other registry"
}

function bound_harbor() { # name tag bound digest
  harbor_digest "$HARBOR/$1:$2"
  if ((READ_STATUS)); then
    word refused "$SET_ID" "$SET_ID $HARBOR/$1@$3: the publisher cannot pull it from Harbor ($LAST): the set is not delivered"
    return 1
  fi
  [[ "$SERVED" != "$3" ]] || return 0
  word held "$SET_ID" "$HARBOR/$1:$2 is $SERVED in Harbor where this pass binds $3: held, nothing written"
  return 1
}

# Both paths copy Harbor by digest, with independently authenticated destination reads and writes.
function mirror_copy() { # name tag digest
  local name="$1" tag="$2" digest="$3"
  mirror_digest "$name" "$tag"
  if ((READ_STATUS == 0)); then
    [[ "$SERVED" != "$digest" ]] || return 0
    mirror_conflict "$name" "$tag" "$digest" "$SERVED"
    return 1
  elif ((READ_STATUS != 2)); then
    mirror_refused "$name"
    return 1
  fi
  # The immutable source reference is read immediately before the same reference is copied.
  harbor_digest "$HARBOR/$name@$digest"
  if ((READ_STATUS)) || [[ "$SERVED" != "$digest" ]]; then
    mirror_refused "$name"
    return 1
  fi
  copy_tool copy --all --preserve-digests --src-no-creds --dest-authfile "${ARG["--mirror-authfile"]}" \
    "docker://$HARBOR/$name@$digest" "docker://$MIRROR/$name:$tag" > /dev/null || {
      mirror_refused "$name"
      return 1
    }
  mirror_digest "$name" "$tag"
  if ((READ_STATUS)); then
    mirror_refused "$name"
    return 1
  fi
  [[ "$SERVED" != "$digest" ]] || return 0
  mirror_conflict "$name" "$tag" "$digest" "$SERVED"
  return 1
}

function reader_pull() { # side name digest [record]
  local name="$2" digest="$3" kind="${4:-image}" RECORDED
  local directory="$STEP_DIR/check/$2/$1" status=0 manifest="$STEP_DIR/reader-manifest" FAULT CLOSURE
  side "$1" "$name" reader
  copy_tool inspect --raw "${READ[@]}" "docker://$IMAGE@$digest" > "$manifest" || status=$?
  if ((status == 0)); then
    if [[ "$(sha256 "$manifest")" != "$digest" ]]; then
      LAST="the manifest does not hash to $digest"
      return 1
    elif [[ "$kind" == image ]] && is_index "$manifest"; then
      registry_dual "$manifest" "$digest"
      if [[ -n "$FAULT" ]]; then
        LAST="$FAULT"
        return 1
      fi
    fi
  fi
  if ((status == 0)) && [[ "$kind" == image ]]; then
    image_stands "$digest" "$manifest" || status=$?
  elif ((status == 0)); then
    mkdir -p -- "$directory"
    copy_tool copy --all --preserve-digests "${SOURCE[@]}" "docker://$IMAGE@$digest" "oci:$directory" \
      > /dev/null || status=$?
    if ((status == 0)); then
      pulled_record "$directory" "$digest"
      if [[ -z "$RECORDED" ]]; then LAST="${FAULT:-its delivery record is unreadable}" status=1; fi
    fi
    rm -rf -- "$directory"
  fi
  ((status == 0))
}

# Inventory hashing was not validation. Read every forwarded index descendant and configuration
# before the generic path can copy its original digest-addressed bytes.
function forwarded_documents() { # name digest [depth]
  local name="$1" digest="$2" depth="${3:-0}" document config config_digest children_text child
  local -a children=()
  if ((depth == 0)); then
    local -A FORWARDED_VISITED=()
  fi
  if ((depth > 4)); then
    FAULT="its manifest index nesting exceeds the depth bound"
    return 0
  fi
  if [[ -v "FORWARDED_VISITED[$digest]" ]]; then
    return 0
  fi
  FORWARDED_VISITED["$digest"]=1
  document="$(mktemp -p "$STEP_DIR")"
  if ! copy_tool inspect --raw --no-creds "docker://$HARBOR/$name@$digest" > "$document"; then
    FAULT="the copy tool could not pull it ($LAST)"
  elif [[ "$(sha256 "$document")" != "$digest" ]]; then
    FAULT="the manifest does not hash to $digest"
  else
    FAULT="$(document_fault "$document" 'its manifest' "$EXACT")" || FAULT='its manifest is not one JSON object'
  fi
  if [[ -z "$FAULT" ]] && jq -e 'has("manifests")' "$document" > /dev/null; then
    if ! children_text="$(jq -er '
      .manifests
      | if type != "array" or any(.[]; type != "object" or ((.digest | type == "string" and test("^sha256:[0-9a-f]{64}$")) | not))
        then error("invalid manifests")
        else [.[].digest] | join("\n") end' "$document" 2> /dev/null)"; then
      FAULT="its manifest list is invalid"
    elif [[ -n "$children_text" ]]; then
      mapfile -t children <<< "$children_text"
      for child in "${children[@]}"; do
        forwarded_documents "$name" "$child" $((depth + 1))
        [[ -z "$FAULT" ]] || break
      done
    fi
  fi
  if [[ -z "$FAULT" ]] && jq -e 'has("config")' "$document" > /dev/null; then
    if ! config_digest="$(jq -er '.config | select(type == "object") | .digest | select(type == "string" and test("^sha256:[0-9a-f]{64}$"))' "$document" 2> /dev/null)"; then
      FAULT="its config descriptor is invalid"
    else
      config="$(mktemp -p "$STEP_DIR")"
      if ! copy_tool inspect --raw --config --no-creds "docker://$HARBOR/$name@$digest" > "$config"; then
        FAULT="the copy tool could not pull it ($LAST)"
      elif [[ "$(sha256 "$config")" != "$config_digest" ]]; then
        FAULT="the config does not hash to $config_digest"
      else
        FAULT="$(document_fault "$config" 'its config' "$EXACT")" || FAULT='its config is not one JSON object'
      fi
      rm -f -- "$config"
    fi
  fi
  rm -f -- "$document"
}

function mirror_reader_pull() { # side name digest [record]
  reader_pull "$@" || {
    word refused "$SET_ID" "$SET_ID $HARBOR/$2@$3: $WHO cannot pull it from $SIDE ($LAST): the set is not delivered"
    return 1
  }
}

function mirror_set() { # completed fetched set
  local bound="$1" builder commit member name digest image record
  local -a members images=()
  builder="$(jq -r .builder <<< "$bound")" commit="$(jq -r .commit <<< "$bound")"
  SET_ID="$builder@$commit"
  mapfile -t members < <(jq -c '.members | sort_by(.target)[]' <<< "$bound")
  for member in "${members[@]}"; do
    name="$(jq -r .name <<< "$member")"
    destination_check pass "$name" "$commit" "$builder" "$commit" || return 0
    [[ ! -v "HELD[$(set_of "$name" "$commit")]" ]] || return 0
  done
  for member in "${members[@]}"; do
    name="$(jq -r .name <<< "$member")" digest="$(jq -r .digest <<< "$member")"
    bound_harbor "$name" "$commit" "$digest" && mirror_copy "$name" "$commit" "$digest" || return 0
    images+=("$HARBOR/$name@$digest")
  done
  for member in "${members[@]}"; do
    name="$(jq -r .name <<< "$member")" digest="$(jq -r .digest <<< "$member")"
    mirror_reader_pull harbor "$name" "$digest" && mirror_reader_pull mirror "$name" "$digest" || return 0
  done
  record="$(jq -r .record.digest <<< "$bound")"
  for member in "${members[@]}"; do
    name="$(jq -r .name <<< "$member")"
    bound_harbor "$name" "$commit.delivery" "$record" && mirror_reader_pull harbor "$name" "$record" record || return 0
  done
  for member in "${members[@]}"; do
    name="$(jq -r .name <<< "$member")"
    mirror_copy "$name" "$commit.delivery" "$record" && mirror_reader_pull mirror "$name" "$record" record || return 0
  done
  jq -cn --arg set "$SET_ID" '$set' >> "$STEP_DIR/delivered"
  for image in "${images[@]}"; do
    word delivered "$SET_ID" "$SET_ID: delivered, $image and its record $record at both registries"
  done
  complete=true
}

function mirror() {
  local bound builder commit name tag digest handled complete
  local -a bindings=()
  local -A handled_tags=() FENCED=() blocked=()
  while IFS= read -r bound; do
    whole_set mirror "$bound" && bindings+=("$bound")
  done < <(jq -c '.sets[]' "$WORK/fetch.json")
  case "$MIRROR_READER" in
    private)
      READER_READ=(--authfile "${ARG["--mirror-authfile"]}")
      READER_SOURCE=(--src-authfile "${ARG["--mirror-authfile"]}") READER_WHO='the publisher'
      ;;
    public\ *)
      READER_READ=(--registry-token "${MIRROR_READER#public }")
      READER_SOURCE=(--src-registry-token "${MIRROR_READER#public }") READER_WHO='a reader'
      ;;
  esac
  earlier_holds survey fetch import
  : > "$STEP_DIR/delivered"
  # Every fetched member belongs to its bound path, including a set import could not complete.
  while IFS=$'\t' read -r builder name handled; do
    if [[ -n "$builder" && -n "$name" && "${OWNER[$name]:-}" == "$builder" ]]; then handled_tags["$name:$handled"]=1; fi
  done < <(jq -r \
    '.sets[] | objects | select(.commit | type == "string") | select(.builder | type == "string") | . as $set
      | .members | arrays | .[] | objects | .name | strings | [$set.builder, ., $set.commit] | @tsv' "$WORK/fetch.json")
  for bound in "${bindings[@]}"; do
    builder="$(jq -r .builder <<< "$bound")" commit="$(jq -r .commit <<< "$bound")"
    SET_ID="$builder@$commit"
    [[ ! -v "FENCED[$SET_ID]" && ! -v "HELD[$SET_ID]" ]] || continue
    if [[ -v "blocked[$builder]" ]]; then
      word notice "$SET_ID" "$SET_ID: left for the next pass behind ${blocked[$builder]}, which was not delivered"
      continue
    fi
    complete=false
    if jq -e --arg set "$SET_ID" '.imported | index($set) != null' "$WORK/import.json" > /dev/null; then mirror_set "$bound"; fi
    [[ "$complete" == true || -v "HELD[$SET_ID]" ]] || blocked["$builder"]="$SET_ID"
  done
  while IFS=$'\t' read -r name tag; do
    [[ ! "$tag" =~ $RECORD_TAG && ! -v "handled_tags[$name:$tag]" ]] || continue
    SET_ID="$name:$tag"
    if [[ -z "$name" || ! -v "OWNER[$name]" ]]; then
      import_refused "$HARBOR/$name:$tag" "$name is not a name of the table"
      continue
    fi
    SET_ID="$(set_of "$name" "$tag")"
    [[ ! -v "FENCED[$SET_ID]" ]] || continue
    [[ ! -v "HELD[$SET_ID]" ]] || continue
    harbor_digest "$HARBOR/$name:$tag"
    if ((READ_STATUS)); then
      mirror_refused "$name"
      continue
    fi
    digest="$SERVED"
    mirror_digest "$name" "$tag"
    if ((READ_STATUS == 0)); then
      [[ "$SERVED" == "$digest" ]] || mirror_conflict "$name" "$tag" "$digest" "$SERVED"
      continue
    elif ((READ_STATUS != 2)); then
      mirror_refused "$name"
      continue
    fi
    FAULT=""
    forwarded_documents "$name" "$digest"
    if [[ -n "$FAULT" ]]; then
      word refused "$SET_ID" "$HARBOR/$name:$tag: $FAULT, outside the bounds a restore may copy: refused"
      continue
    fi
    mirror_copy "$name" "$tag" "$digest" || :
  done < <(jq -r '.repositories | to_entries[] | .key as $name | .value.mirror as $mirror | .value.harbor | to_entries[]
    | select(.value == null or $mirror[.key] != .value) | [$name, .key] | @tsv' "$WORK/survey.json")
  replace "$WORK/mirror.json" -n --slurpfile delivered "$STEP_DIR/delivered" \
    --slurpfile words <(printf '%s' "$WORDS") '{schema: 1, delivered: $delivered, words: $words[0]}'
  delivery_result
}

function main() {
  local step="${1:-}"
  if [[ "$step" == --help || "$step" == -h ]]; then
    usage
    return
  fi
  if [[ "$step" == verify-dual ]]; then
    shift
    verify_producer_dual "$@"
    return
  fi
  [[ "$step" =~ ^[a-z]+$ && -v "STEP_FLAGS[$step]" ]] || die "Unknown argument: $step"
  shift
  arguments "$step" "$@"
  prepare "$step"
  case "$step" in
    survey) survey ;;
    fetch) fetch ;;
    import) import ;;
    mirror) mirror ;;
  esac
}

main "$@"
