package workflowtest_test

import (
	"cmp"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
	"go.yaml.in/yaml/v3"
)

// releaseGH answers `gh api` from the files below $API and writes each release it is asked for, one
// argument a line, to $API/released. No file name holds a question mark, which Windows refuses.
const releaseGH = `#!/bin/bash
set -euo pipefail
if [[ $1 == release ]]; then
  if [[ $3 == core/v0.0.1 ]]; then echo "refused $3"; exit 1; fi
  { printf '%s\n' "$@"; cat; } >> "$API/released"
  exit
fi
filter=.
raw=
query=
for ((i = 2; i <= $#; i++)); do
  case "${!i}" in
    --jq) i=$((i + 1)); filter="${!i}" ;;
    -H) i=$((i + 1)); raw=1 ;;
    --paginate) ;;
    -X) i=$((i + 1)); [[ "${!i}" == GET ]] ;;
    -f) i=$((i + 1)); query+="_${!i}" ;;
    */tags/) file="$API/${!i}all" ;;
    *) file="$API/${!i/\?/_}" ;;
  esac
done
file+="$query"
if [[ ! -e "$file" ]]; then echo '{"message":"Service Unavailable"}'; exit 1; fi
if [[ -n "$raw" ]]; then exec cat "$file"; fi
exec jq -r "$filter" "$file"
`

// releaseYQ reads the marker's components: the CI image of this test has no yq.
const releaseYQ = `#!/bin/bash
set -euo pipefail
[[ "$*" == '-p toml -o json .components // {}' ]]
cat > /dev/null
exec cat "$API/components"
`

// releaseTimeout stands in for time that passes, so that no test waits for it.
const releaseTimeout = `#!/bin/bash
[[ $1 -le 10 && ! -e "$API/slow" ]] || exit 124
exec "${@:2}"
`

const releaseCommit = "1111111111111111111111111111111111111111"

func TestAGreenCommitOfMainReleasesItsNewVersions(t *testing.T) {
	bash := infratest.RequireBash(t)
	var workflow struct {
		Jobs map[string]struct {
			Permissions map[string]string
			Steps       []struct {
				Name, If, Run string
				Continue      bool `yaml:"continue-on-error"`
				Timeout       int  `yaml:"timeout-minutes"`
			}
		}
	}
	template := infratest.RepoPath(t, "scaffold", "templates", "toolchain", "bake", ".github", "workflows", "quality.yaml")
	data, err := os.ReadFile(template)
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	steps := workflow.Jobs["quality"].Steps
	if len(steps) != 2 || steps[0].Name != "Require selected Bake checks" {
		t.Fatalf("the release does not follow the verdict on the checks: %v", steps)
	}
	step := steps[1]
	if step.If != "github.event_name == 'push' && github.ref == 'refs/heads/main'" || !step.Continue || step.Timeout == 0 {
		t.Errorf("if %q, continue-on-error %v, timeout %d: only main releases, and no release holds up the verdict",
			step.If, step.Continue, step.Timeout)
	}
	// The step fetches its script by itself: an action would be fetched before the verdict, and fail it.
	if want := `gh api "repos/keroack/infra/tarball/__INFRA_COMMIT__" |
  tar -xz --strip-components=1 --wildcards '*/tools/cmd/release/*'
bash tools/cmd/release/release.sh
`; step.Run != want {
		t.Errorf("the release runs %q, want %q", step.Run, want)
	}
	for name, job := range workflow.Jobs {
		if (job.Permissions["contents"] == "write") != (name == "quality") {
			t.Errorf("job %s has the permissions %v: only the one that checks nothing out may write", name, job.Permissions)
		}
	}

	const components = `{"core": {"path": "services/core/Cargo.toml"}, "pytest-modes": {"path": "tools/pytest"},
		"contracts": {"path": "contracts/Cargo.toml"}, "gone": {"path": "services/gone/Cargo.toml"},
		"repository": {"path": ".gitleaks.toml"}, "whole": {}, "odd": {"path": "odd?ref=old#"}}`
	for _, tt := range []struct {
		name       string
		components string // of the marker, as JSON
		files      map[string]string
		tags       string
		previous   string   // the tag whose changes the notes list
		last       string   // the message of the last change
		isSlow     bool     // whether the notes take longer than they may
		want       []string // each release's tag, then its further flags
		near       string   // the folder whose commits GitHub lists
		missing    int      // the page of them that it does not
		notes      string   // the first release's, whole
		within     string   // the first release's, in part
		fails      string   // what the step ends with
	}{
		{
			name: "a new version", files: map[string]string{"version.txt": "v0.10.0\n"},
			tags: `[{"ref":"refs/tags/deliver/abc"},{"ref":"refs/tags/v0.9.0-rc.1"},{"ref":"refs/tags/v0.9.0"}]`,
			want: []string{"v0.10.0"}, previous: "v0.9.0",
			notes: "- **Feature:** The first · [`0000001`](https://github.com/c/1)\n" +
				"- **Fix:** The last, of [`version.txt`](https://github.com/keroack/example/blob/" + releaseCommit + "/version.txt) · [`0000002`](https://github.com/c/2)\n\n" +
				"<sub>**1 feature · 1 fix** since [v0.9.0](https://github.com/keroack/example/releases/tag/v0.9.0) · [Compare changes](https://github.com/compare)" +
				" · [Checks passed](https://github.com/keroack/example/actions/runs/7)\\\nBy [Ada Lovelace](https://github.com/User)</sub>",
		},
		{
			name: "a version that has its tag", files: map[string]string{"version.txt": "v0.10.0\n"},
			tags: `[{"ref":"refs/tags/v0.10.0"}]`,
		},
		{
			name: "a pre-release", files: map[string]string{"version.txt": "v1.0.0-rc.2\n"},
			tags: `[]`, want: []string{"v1.0.0-rc.2 --prerelease"},
		},
		{
			name: "components, each by its name, and no version file that none declares", components: components,
			files: map[string]string{
				"services/core/version.txt": "v0.30.0\n", "tools/pytest/version.txt": "v0.2.0\n",
				"contracts/product/version.txt": "0.24.0\n", "services/version.txt": "v0.1.0\n",
				"odd?ref=old#/version.txt": "v0.1.0",
			},
			tags:     `[{"ref":"refs/tags/services/core/v0.30.0"},{"ref":"refs/tags/core/v0.29.0"},{"ref":"refs/tags/v0.31.0"}]`,
			previous: "core/v0.29.0", near: "services/core", within: "### The first\n\n<sub>**Feature** since [core/v0.29.0]",
			want: []string{"core/v0.30.0", "pytest-modes/v0.2.0", "odd/v0.1.0"},
		},
		{
			name: "a component's new version whose commits GitHub does not list", components: components,
			files:    map[string]string{"services/core/version.txt": "v0.30.0\n"},
			tags:     `[{"ref":"refs/tags/core/v0.29.0"}]`,
			previous: "core/v0.29.0", near: "services/core", missing: 2, want: []string{"core/v0.30.0"},
		},
		{
			name: "one tag for the root's version, also where components lie at the root", components: components,
			files: map[string]string{"version.txt": "v0.3.0\n"}, tags: `[]`, want: []string{"v0.3.0"},
		},
		{
			name: "a version older than its newest tag", files: map[string]string{"version.txt": "v0.9.0\n"},
			tags: `[{"ref":"refs/tags/v0.10.0"}]`,
		},
		{
			name: "a pre-release of what is released", files: map[string]string{"version.txt": "v0.10.0-rc.1\n"},
			tags: `[{"ref":"refs/tags/v0.10.0"}]`,
		},
		{
			name: "a new version whose changes GitHub does not list", files: map[string]string{"version.txt": "v0.10.0\n"},
			tags: `[{"ref":"refs/tags/v0.9.0"},{"ref":"refs/tags/v9-trial"}]`, want: []string{"v0.10.0"},
		},
		{
			name: "a new version whose notes GitHub would refuse", files: map[string]string{"version.txt": "v0.10.0\n"},
			tags: `[{"ref":"refs/tags/v0.9.0"}]`, want: []string{"v0.10.0"}, previous: "v0.9.0",
			last: "fix: " + strings.Repeat("<", 25000),
		},
		{
			name: "the others, where one's notes take too long", components: components, isSlow: true,
			files: map[string]string{"services/core/version.txt": "v0.30.0\n", "tools/pytest/version.txt": "v0.2.0\n"},
			tags:  `[{"ref":"refs/tags/core/v0.29.0"}]`, previous: "core/v0.29.0", near: "services/core",
			want: []string{"core/v0.30.0", "pytest-modes/v0.2.0"},
		},
		{
			name: "a project without a version", tags: `[]`,
		},
		{
			name: "a number that no version may hold", files: map[string]string{"version.txt": "v18446744073709551616.0.0\n"},
			tags: `[]`, fails: "no version could be read for the root",
		},
		{
			name: "the others, where GitHub refuses one", components: components,
			files: map[string]string{"services/core/version.txt": "v0.0.1\n", "tools/pytest/version.txt": "v0.2.0\n"},
			tags:  `[]`, want: []string{"pytest-modes/v0.2.0"}, fails: "::error::core/v0.0.1 is not released",
		},
		{
			name: "the others, where one holds no version, as where it is a link", components: components,
			files: map[string]string{"services/core/version.txt": "../../version.txt", "tools/pytest/version.txt": "v0.2.0\n"},
			tags:  `[]`, want: []string{"pytest-modes/v0.2.0"}, fails: "no version could be read for core/",
		},
		{
			name: "the others, where one is not read", components: components,
			files: map[string]string{"services/core/version.txt": "", "tools/pytest/version.txt": "v0.2.0\n"},
			tags:  `[]`, want: []string{"pytest-modes/v0.2.0"}, fails: "no version could be read for core/",
		},
		{
			name: "what is no version", files: map[string]string{"version.txt": "v01.2.3\n"}, tags: `[]`,
			fails: "no version could be read for the root",
		},
		{
			name: "tags that GitHub does not list", files: map[string]string{"version.txt": "v0.3.0\n"}, tags: `{`,
			fails: "parse error",
		},
		{
			name: "a name that holds more than a name", components: `{"core|e": {"path": "services/core"}}`,
			files: map[string]string{"services/core/version.txt": "v0.3.0\n"}, tags: `[]`,
			fails: "no component name: core|e",
		},
		{
			name: "a component whose tags would ask for deliveries", components: `{"deliver": {"path": "services/core"}}`,
			files: map[string]string{"services/core/version.txt": "v0.3.0\n"}, tags: `[]`,
			fails: "no component name: deliver",
		},
		{
			name: "a tree that GitHub lists in part", files: map[string]string{"version.txt": "v0.3.0\n", "truncated": ""},
			tags: `[]`, fails: "only a part of the tree",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			api := t.TempDir()
			repository := filepath.Join(api, "repos", "keroack", "example")
			write := func(name, text string) {
				t.Helper()
				file := filepath.Join(repository, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			tree := []string{`{"path":"tools/pytest","type":"tree"}`, `{"path":"services/core/Cargo.toml","type":"blob"}`,
				`{"path":"contracts/Cargo.toml","type":"blob"}`, `{"path":".gitleaks.toml","type":"blob"}`,
				`{"path":".keroack/project.toml","type":"blob","sha":"marker"}`}
			for i, name := range slices.Sorted(maps.Keys(tt.files)) {
				if tt.files[name] != "" {
					write(fmt.Sprint("git/blobs/", i), tt.files[name])
				}
				tree = append(tree, fmt.Sprintf(`{"path":%q,"type":"blob","sha":"%d"}`, name, i))
			}
			_, truncated := tt.files["truncated"]
			write("git/blobs/marker", "schema = 1\n")
			write("git/trees/"+releaseCommit+"_recursive=1",
				fmt.Sprintf(`{"tree":[%s],"truncated":%v}`, strings.Join(tree, ","), truncated))
			write("git/matching-refs/tags/all", tt.tags)
			write("compare/"+tt.previous+"..."+releaseCommit, releaseCommits(t, 0, "feat: the first", cmp.Or(tt.last, "fix: the last, of version.txt")))
			if tt.near != "" {
				for page, commits := range []string{"[]", "[]", `[{"sha":"0000001000000000000000000000000000000000"}]`} {
					if page+1 != tt.missing {
						write(fmt.Sprintf("commits_sha=%s_path=%s_per_page=100_page=%d", releaseCommit, tt.near, page+1), commits)
					}
				}
			}
			bin := t.TempDir()
			for file, text := range map[string]string{
				filepath.Join(bin, "gh"): releaseGH, filepath.Join(bin, "yq"): releaseYQ, filepath.Join(bin, "timeout"): releaseTimeout,
				filepath.Join(api, "components"): cmp.Or(tt.components, "{}"),
			} {
				if err := os.WriteFile(file, []byte(text), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			if tt.isSlow {
				write("../../../slow", "")
			}
			command := exec.Command(bash, infratest.RepoPath(t, "tools", "cmd", "release", "release.sh"))
			command.Env = append(os.Environ(), "API="+api, "GH_REPO=keroack/example", "GITHUB_SHA="+releaseCommit,
				"GITHUB_SERVER_URL=https://github.com", "GITHUB_RUN_ID=7",
				"PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			output, err := command.CombinedOutput()
			if (err != nil) != (tt.fails != "") || !strings.Contains(string(output), tt.fails) {
				t.Fatalf("the step ended with %v, wanted the failure %q\n%s", err, tt.fails, output)
			}
			released, _ := os.ReadFile(filepath.Join(api, "released"))
			var got []string
			for _, release := range strings.Split(string(released), "release\ncreate\n")[1:] {
				tag, rest, _ := strings.Cut(release, "\n")
				rest, isAt := strings.CutPrefix(rest, "--target\n"+releaseCommit+"\n--title\n"+tag+"\n--notes-file\n-\n")
				if !isAt {
					t.Fatalf("a release of something else: %s", release)
				}
				if notes, isPre := strings.CutPrefix(rest, "--prerelease\n"); isPre {
					tag, rest = tag+" --prerelease", notes
				}
				if notes := strings.TrimSuffix(rest, "\n"); len(got) == 0 && (tt.within == "" && notes != tt.notes || !strings.Contains(notes, tt.within)) {
					t.Errorf("notes:\n%s\nwant:\n%s%s", notes, tt.notes, tt.within)
				}
				got = append(got, tag)
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("released %q, want %q\n%s", got, tt.want, output)
			}
		})
	}
}
