package project

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/keroack/infra/provision/internal/config"
)

type goOperatorRow struct {
	Package string   `toml:"package"`
	Tests   []string `toml:"tests"`
}

type goOperatorTests []goOperatorRow

var (
	goImportPath = regexp.MustCompile(`^(?:[A-Za-z0-9._~+-]*[A-Za-z0-9_~+-]/)*[A-Za-z0-9._~+-]*[A-Za-z0-9_~+-]$`)
	goE2EName    = regexp.MustCompile(`\ATestE2E[\p{L}\p{Nd}_]*\z`) // codespell:ignore nd
)

func (tests goOperatorTests) validate() error {
	seen := map[[2]string]bool{}
	for index, row := range tests {
		pkg := row.Package
		if !fs.ValidPath(pkg) || !goImportPath.MatchString(pkg) || strings.HasPrefix(pkg, "-") ||
			strings.Contains(pkg, "...") || slices.Contains([]string{"all", "std", "cmd", "tool", "work"}, pkg) {
			return fmt.Errorf("go-operator-e2e row %d needs a literal Go import path: %q", index+1, pkg)
		}
		if len(row.Tests) == 0 {
			return fmt.Errorf("go-operator-e2e package %s needs at least one test", pkg)
		}
		for _, name := range row.Tests {
			if !goE2EName.MatchString(name) {
				return fmt.Errorf("go-operator-e2e package %s needs a literal top-level TestE2E identifier: %q", pkg, name)
			}
			pair := [2]string{pkg, name}
			if seen[pair] {
				return fmt.Errorf("duplicate go-operator-e2e identity %s::%s", pkg, name)
			}
			seen[pair] = true
		}
	}
	return nil
}

func (m *Marker) goOperatorE2E(component string) goOperatorTests {
	if component != "" {
		return nil
	}
	return m.Project.GoOperatorE2E
}

func (tests goOperatorTests) inventory() string {
	names := map[string][]string{}
	for _, row := range tests {
		names[row.Package] = append(names[row.Package], row.Tests...)
	}
	for _, names := range names {
		slices.Sort(names)
	}
	encoded, _ := json.Marshal(names)
	return config.ShellQuote(string(encoded))
}

// goInventoryProbe emits the same exact-match check for whole-project and selected-package
// listing. Keep duplicate native records until their identities have been counted.
func goInventoryProbe(selector, flags, finding string, announce bool) string {
	return "go_list_tests() { go test " + flags + " -count=1 -json -list " + config.ShellQuote(selector) + " \"$@\"; }\n" +
		`go_check_inventory() {
  jq -nr --argjson operator "$1" --arg name ` + config.ShellQuote(goE2EName.String()) +
		" --argjson announce " + fmt.Sprint(announce) + " --arg finding " + config.ShellQuote(finding) + ` '
    [inputs | select(.Action == "output" and (.Test // "") == "" and .Package)
      | .Package as $package | .Output | rtrimstr("\n") | select(test($name)) | [$package, .]] as $listed
    | ($listed | group_by(.) | map({key: (.[0] | join("::")), value: length}) | from_entries) as $counts
    | [$operator | to_entries[] | .key as $package | .value[] | [$package, .]] as $expected
    | [$expected[] | join("::") | select($counts[.] != 1)] as $invalid
    | ($listed - $expected | unique | map(join("::"))) as $ordinary
    | ($finding != "" and ($ordinary | length > 0)) as $undeclared
    | (if $announce then
        $expected[] | join("::") | select($counts[.] == 1) | "operator-only proof outstanding: \(.)\n" | stderr | empty
      else empty end),
      ($invalid[] | (if $counts[.] then "ambiguous" else "stale" end) + " go-operator-e2e identity: \(.)\n" | stderr | empty),
      (if $undeclared then ($finding + "\n" + ($ordinary | join("\n")) + "\n" | stderr | empty) else empty end),
      (if ($invalid | length > 0) or $undeclared then "" | halt_error(1) else empty end)
  '
}
`
}

// proof checks the whole native inventory even when ordinary E2E is declared. It shares the
// light proof's failure flag and leaves the report alone.
func (tests goOperatorTests) proof(selector, finding string) string {
	return goInventoryProbe(selector, "", finding, true) +
		`listed=$(go_list_tests ./...) || { code=$?; jq -Rrj '. as $line | (fromjson? // {Output: ($line + "\n")}) | .Output // empty' <<< "$listed" >&2; exit "$code"; }` + "\n" +
		"go_check_inventory " + tests.inventory() + " <<< \"$listed\" || failed=1\n"
}

// command keeps the registry's test and report options and runs the native command once per
// distinct exclusion set. The caller's diagnostic still receives the original package operands.
func (tests goOperatorTests) command(command, record, selector string) (string, error) {
	args, native := strings.CutPrefix(command, "go test ")
	flags, tail, selected := strings.Cut(args, " {selected} {report}")
	reportFlags, pipeline, piped := strings.Cut(record, " | ")
	if !native || !selected || !piped {
		return "", fmt.Errorf("go-operator-e2e needs a native go test command with package selection and a piped JSON report")
	}
	return "# Native gap: go test applies one skip expression to every package in its invocation.\n" +
		goInventoryProbe(selector, flags, "", false) +
		"go_run() { go test " + flags + " " + reportFlags + " \"$@\"; }\n" +
		`go_check_package() {
  local listed code
  if listed=$(go_list_tests "$1"); then
    go_check_inventory "$2" <<< "$listed"
  else
    code=$?
    # Native setup and compile failures enter the ordinary report and the build-cause check.
    [[ -z $listed ]] || printf '%s\n' "$listed"
    return "$code"
  fi
}
go_partition() {
  local listed flags inherited_skip skip operand status=0 code i=0
  local -a groups packages
  (( $# )) || return 1
  listed=$(go list -m=false -e -deps=false -test=false -find=false -json=ImportPath,Match,Error,Module "$@") || return "$?"
  flags=$(go env -json GOFLAGS GOMOD) || return "$?"
  # GOFLAGS quotes whole words without escapes. Go takes the last value of -skip.
  inherited_skip=$(jq -r '
    [.GOFLAGS | scan("\"[^\"]*\"|\u0027[^\u0027]*\u0027|[^ \t\r\n]+")
      | if startswith("\"") or startswith("\u0027") then .[1:-1] else . end
      | select(test("^--?(test\\.)?skip=")) | sub("^[^=]*="; "")]
    | .[-1] // ""
  ' <<< "$flags") || return "$?"
  mapfile -d '' -t groups < <(jq -nj --argjson names ` + tests.inventory() + ` --argjson env "$flags" '
    def literal: (contains("...") or IN("all", "std", "cmd", "tool", "work")) | not;
    def operand:
      first(.Match[]? | select(literal)) // (.ImportPath | select(literal))
      // (select(.Module.GoMod == $env.GOMOD) | .Module.Path as $module
          | ("." + (.ImportPath | ltrimstr($module))) | select(literal))
      // error(.Error.Err // ("Go returned no literal operand for " + .ImportPath));
    [inputs] | unique_by(.ImportPath) | group_by($names[.ImportPath] // [])[]
    | ($names[.[0].ImportPath] // []) as $tests
    | (if $tests == [] then "" else "^(" + ($tests | join("|")) + ")$" end),
      (.[] | operand, ({(.ImportPath): $tests} | tojson)), ""
    | . + "\u0000"
  ' <<< "$listed")
  wait "$!" || return "$?"
  if (( ! ${#groups[@]} )); then
    printf '%s\n' 'go test selected no packages' >&2
    return 1
  fi
  while (( i < ${#groups[@]} )); do
    skip=${groups[i++]}
    packages=()
    while [[ -n ${groups[i]} ]]; do
      operand=${groups[i++]}
      if [[ -z $skip ]] || go_check_package "$operand" "${groups[i]}"; then
        packages+=("$operand")
      else
        code=$?
        (( status != 0 )) || status=$code
      fi
      i=$((i + 1))
    done
    i=$((i + 1))
    if (( ${#packages[@]} )); then
      [[ -z $skip ]] || packages=(-skip "$skip${inherited_skip:+|$inherited_skip}" "${packages[@]}")
      go_run "${packages[@]}" || { code=$?; (( status != 0 )) || status=$code; }
    fi
  done
  return "$status"
}
go_report() {
  go_partition "$@" | ` + pipeline + ` || {
    local -a exits=("$?" "${PIPESTATUS[@]}")
    return "$(( exits[1] ? exits[1] : exits[0] ))"
  }
}
go_report {selected}` + tail, nil
}
