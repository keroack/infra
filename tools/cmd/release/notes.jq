# Release notes from GitHub's comparison of two commits, whose messages follow Conventional Commits.
# $previous is the version before, $near the commits that touch the component released, or null for
# the whole repository, $files[0] what $sha holds by path, $home the repository's address and $run
# that of the run whose checks passed.

# Text shows as it was written, in Markdown and within HTML alike. A character that could make markup
# or a list is a character reference; one that GitHub would still read as a mention, an issue, an
# emoji, an address, a checkbox or a formula stands beside a space of no width.
def reference: "&#\(explode[0]);";
def escaped: gsub("(?<c>[@#\\[]|:(?=\\S)|(?i:gh-|/issues/|/pull/|/discussions/)(?=[0-9])|(?i:www)(?=[.]))"; "\(.c)\u200b") | gsub("[$]"; "\u200b$")
  | gsub("(?<c>[\\\\*_\\[\\]<>&`~|!]|^[-+=])"; .c | reference) | sub("^(?<n>[0-9]+)(?<c>[.)])"; "\(.n)\(.c | reference)");
def line: gsub("[\\s\\p{Cc}\u202a-\u202e\u2066-\u2069]+"; " ") | sub("^ "; "") | sub(" $"; "");
def text: line | escaped;
def code: if $files[0][.] then "[`\(.)`](\($home)/blob/\($sha)/\(split("/") | map(@uri) | join("/")))" else "`\(.)`" end;
# Code is what stands between single backticks, and what plainly is a flag, an image, a file or an identifier.
def prose: line | [match("(?<!`)`(?<quoted>[^`]+)`(?!`)|(?<![\\w./`-])(?<plain>--[a-z][a-z0-9-]*(?:=[\\w./-]*\\w)?|[\\w-]+/[\\w-]+@[0-9a-f]{7,}"
  + "|(?:[.]?\\w[\\w-]*/)*[.]?\\w[\\w-]*[.](?:md|json|ya?ml|toml|sh|txt|go|rs|dart|m?[jt]s|sql)\\b"
  + "|[A-Za-z0-9]+(?:_[A-Za-z0-9]+)+|[a-z]{2,}[A-Z][a-z]\\w*(?:[.]\\w+)*)"; "g")] as $codes | . as $text
  | [foreach ($codes[], null) as $match ({end: 0}; {start: .end, end: (if $match then $match.offset + $match.length else null end), $match};
      ($text[.start:$match.offset // null] | escaped), (.match // empty | first(.captures[].string // empty) | code))] | join("");
def capital: (.[:1] | ascii_upcase) + .[1:];
def sentence: if test("^[a-z]+([ ,']|$)") then capital else . end | prose;
def many($one; $more): "\(length) \(if length == 1 then $one else $more end)";
def names: if length > 1 then "\(.[:-1] | join(", ")) and \(.[-1])" else .[0] // "" end;
def authors: group_by(if .at == "" then .name else .at end) | map(.[0] | if .at == "" then .name | text else "[\(.name | text)](\(.at))" end) | names;
def scopes: group_by(.scope) | sort_by(-length);
def areas: length as $all | [scopes[] | select(.[0].scope)][:3] | (map("\(.[0].scope | text) \(length)")
  + ($all - (map(length) | add // 0) | if . > 0 then ["\(.) in other areas"] else [] end)) | join(", ");
# An example of each of the three busiest areas, but for a change that a later one took up again.
def words: [.what | ascii_downcase | scan("[a-z]{4,}")] | unique;
def examples($news): [scopes[] | first(.[] | . as $one | words as $words
  | select(all($news[:$news | map(.sha) | index($one.sha)][] | select(.scope == $one.scope); [words[] | select(IN($words[]))] | length < 2)))][:3];

def folded($title; list): "\n<details>\n<summary>\($title)</summary>\n", list, "\n</details>";
def asked: .change // "" | if . == "" then "**The commit gives no upgrade instructions.**" else "**When you update:** \(sentence)" end;
def link: "[`\(.sha[:7])`](\(.url))";
def entry($label): "- \(if $label then "**\($label | text):** " else "" end)\(.what | sentence) · \(link)"
  + if .kind == "breaking" then "\\\n  \(asked)\(if (.change // "") != "" then "" else " \(.whole | prose)" end)" elif .told then "\\\n  \(.told | sentence)" else "" end;
def entries: (map(.scope) | unique | length > 1) as $scoped | .[] | entry(if $scoped then .scope else null end);
def grouped: scopes[] | if length > 1 and .[0].scope then "- **\(.[0].scope | text)**", (.[] | "  " + entry(null)) else .[] | entry(.scope) end;

"(?i:co-authored-by|signed-off-by|reviewed-by|acked-by|tested-by|reported-by|suggested-by|replaces):" as $trailer
# What a breaking change asks for ends at the next such paragraph, or at a trailer.
| "(?s)(?<=\n)BREAKING[ -]CHANGE:(.*?)(?=\n(?:BREAKING[ -]CHANGE:|\($trailer))|\\z)" as $breaking
| [.commits | reverse[] | (.commit.message | gsub("\r"; "")) as $message | ($message | split("\n")[0] // "" | line) as $subject
  | [$message | gsub($breaking; "") | split("\n\n")[1:][] | select(test("\\A\\s*(\($trailer)|\\z|Bumps? [\\w/.-]*version[.]txt)") | not)
    | split("\n- ")[0] | line | sub("^[-*] "; "") | sub(":$"; ".")] as $reasons
  | ($subject | capture("^(?<type>[a-z]+)(\\((?<scope>[^)]*[^)\\s][^)]*)\\))?(?<bang>!)?: *(?<what>.+)$") // {type: "", what: $subject})
  + {sha, url: .html_url, person: (.author.type != "Bot"), at: (.author.html_url // ""), name: .commit.author.name,
     helpers: [$message | scan("(?i)(?<=\n)co-authored-by:[^\\S\n]*([^<\n]*[^<\\s])")[0] | text],
     change: ([$message | match($breaking; "g").captures[0].string | gsub("(?<=\n)[-*] "; "· ") | line | ltrimstr("· ")] | if . == [] then null else join(" · ") end),
     why: $reasons[0], whole: ($reasons | join(" "))}
  # A reason of over 45 words shows its first sentence, unless that is as long, and folds the rest away.
  | (.why // "" | [capture("^(?<told>.+?[.]) (?=[A-Z`])(?<rest>.+)$"), {told: "", rest: .}] as $parts
    | first({told: .}, $parts[] | select(.told | split(" ") | length <= 45))) as $reason
  | .told = ($reason.told | if . == "" then null else . end) | .rest = $reason.rest
  | .kind = if .bang or (.change != null) then "breaking" elif IN(.type; "feat", "fix", "perf") then .type
      elif $subject | test("\\[(skip ci|ci skip)\\]") then "automatic" else "other" end] as $all
| ($all | map(select($near == null or IN(.sha; $near[])))) as $own
| ($own | map(select(IN(.kind; "breaking", "feat", "fix", "perf")))) as $news
| ($news | length <= 1 or length <= 5 and all(.kind != "breaking")) as $short
| (if $near then $previous | sub("/v.*"; "") else null end) as $component
| [["breaking", "breaking change", "breaking changes"], ["feat", "feature", "features"],
   ["fix", "fix", "fixes"], ["perf", "performance change", "performance changes"]
   | . as [$kind, $one, $more] | $news | map(select(.kind == $kind)) | select(length > 0)
   | {$kind, $one, $more, of: ., count: many($one; $more)}] as $kinds
| ($own | map(select(.kind == "other") | .told = null)) as $other
| ($own | map(select(.kind == "automatic"))) as $automatic
| ($all - $own | map(.told = null | .kind = "other")) as $elsewhere
| ("**\(if $news == [] then "Maintenance" elif $news | length == 1 then "\($kinds[0].one | capital)\($news[0].scope | if . and . != $component then " in \(text)" else "" end)"
    else [$kinds[].count] | join(" · ") end)**") as $counts
| "since [\($previous | text)](\($home)/releases/tag/\($previous | @uri)) · [Compare \(if $near then "the whole repository" else "changes" end)](\(.html_url))" as $since
| " · [Checks passed](\($run))" as $checks
| ("\\\nBy \(first(($own | map(select(.person))), $own, $all | select(length > 0)) | authors)" + ([$own[].helpers[]] | unique | names | if . == "" then "" else ", assisted by " + . end)
    + if .total_commits > ($all | length) then " · These are the newest \($all | length) of \(.total_commits) commits" else "" end + "</sub>") as $by
| if $short then
    ($news | if length == 1 then .[0] | "### \(if .kind == "breaking" then "⚠️ Breaking: " else "" end)\(.what | sentence)",
        (select(.kind == "breaking") | "\n\(asked)"), (.told // empty | "\n\(sentence)"), (.rest // empty | folded("Technical details"; prose))
      elif ($kinds | length) == 1 then entries
      else $kinds[] | (.one | capital) as $label | .of[] | .told = null | entry($label) end),
    "\(if $news == [] then "" else "\n" end)<sub>\($counts) \($since)\($news | if length == 1 and .[0].sha != $sha then " · [\($kinds[0].one | capital) commit](\(.[0].url))" else "" end)\($checks)\($by)"
  else "\($counts)\\\n<sub>\($own | many("commit"; "commits"))\(if $near then " to \($component)" else "" end)\($other + $automatic | if length > 0 then ", \(length) of them maintenance," else "" end) \($since)\($checks)\($by)",
    ($kinds[] | .kind as $kind | .more as $more | "\n### \(if $kind == "breaking" then "⚠️ " else "" end)\($more | capital)\n", (.of | map(.told = null)
      | if $kind != "breaking" and length > 8
        then examples($news) as $some | ($some | entries), (. - $some | folded("\(length) more \($more): \(areas)"; grouped))
        else entries end)) end,
  ($other + $automatic | many("maintenance change"; "maintenance changes")) as $maintenance
  | (if $own | length > ($news | length) then [$maintenance] else [] end + if $elsewhere == [] then [] else ["\($elsewhere | length) outside \($component)"] end
    | select(length > 0) | folded(join(" · "); ($other | grouped),
      ($automatic | if length > 0 then "- \(many("automatic commit"; "automatic commits")) by \(authors): \(map(link) | join(", "))" else empty end),
      ($elsewhere | if length > 0 then "\nOutside \($component):\n", grouped else empty end)))
