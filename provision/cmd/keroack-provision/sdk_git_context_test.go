package main_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/keroack/infra/internal/infratest"
	"github.com/keroack/infra/provision/internal/project"
	"go.yaml.in/yaml/v3"
)

var sdkGitContextVars = []string{
	"GIT_ALTERNATE_OBJECT_DIRECTORIES",
	"GIT_CONFIG",
	"GIT_CONFIG_PARAMETERS",
	"GIT_CONFIG_COUNT",
	"GIT_OBJECT_DIRECTORY",
	"GIT_DIR",
	"GIT_WORK_TREE",
	"GIT_IMPLICIT_WORK_TREE",
	"GIT_GRAFT_FILE",
	"GIT_INDEX_FILE",
	"GIT_NO_REPLACE_OBJECTS",
	"GIT_REPLACE_REF_BASE",
	"GIT_PREFIX",
	"GIT_INTERNAL_SUPER_PREFIX",
	"GIT_SHALLOW_FILE",
	"GIT_COMMON_DIR",
	"GIT_QUARANTINE_PATH",
}

var sdkGitFlutterPlatforms = []string{"android", "ios", "linux", "macos", "web", "windows"}

type sdkGitCallRecord struct {
	Tool                     string   `json:"tool"`
	Argv                     []string `json:"argv"`
	Proof                    bool     `json:"proof"`
	Cwd                      string   `json:"cwd"`
	Identity                 string   `json:"identity"`
	ContextPresent           []string `json:"context_present"`
	Sentinel                 string   `json:"sentinel"`
	TransportProtocol        *string  `json:"transport_protocol"`
	PreparedTransportPresent bool     `json:"prepared_transport_present"`
	TestConfig               *string  `json:"test_config"`
	Chrome                   *string  `json:"chrome"`
}

type sdkGitFixtureData struct {
	application string
	sdk         string
	tools       string
	capture     string
	env         map[string]string
	sdkHead     string
}

func sdkGitNewFixture(t testing.TB) sdkGitFixtureData {
	t.Helper()
	infratest.RequireBash(t)
	realGit := infratest.RequireExecutable(t, "git", "git is required")
	jqPath := infratest.RequireExecutable(t, "jq", "jq is required")

	tmpDir := t.TempDir()
	application := filepath.Join(tmpDir, "application with spaces")
	infratest.InitGitRepo(t, application, map[string]string{"README.md": "application staged input\n"})

	sdk := filepath.Join(tmpDir, "selected SDK with spaces")
	sdkHead := infratest.InitGitRepo(t, sdk, map[string]string{"README.md": "different SDK input\n"})

	tools := filepath.Join(tmpDir, "selected SDK tools")
	// The fake SDK captures its calls in its own cache, which a read-only lane leaves writable.
	if err := os.MkdirAll(filepath.Join(tools, "cache"), 0o755); err != nil {
		t.Fatalf("mkdir tools cache: %v", err)
	}
	capture := filepath.Join(tools, "cache", "SDK calls.jsonl")

	ctxJSONBytes, err := json.Marshal(sdkGitContextVars)
	if err != nil {
		t.Fatalf("marshal context vars: %v", err)
	}
	stubScript := fmt.Sprintf(`#!/bin/bash
set -euo pipefail
identity="$(%s -C %s rev-parse HEAD)"
proof=0
if [[ "${1:-}" == "test" && -z "${KEROACK_REPORT+set}" ]]; then
  for arg in "$@"; do
    if [[ "$arg" == "--run-skipped" ]]; then
      proof=1
      break
    fi
  done
fi
prepared_present=0
if [[ -e "$PWD/prepared transport" ]]; then
  prepared_present=1
fi
cwd="$(pwd -P)"
tool="${0##*/}"
%s -nc \
  --arg tool "$tool" \
  --arg proof "$proof" \
  --arg cwd "$cwd" \
  --arg identity "$identity" \
  --arg prepared_present "$prepared_present" \
  --argjson git_context %s \
  '{
    tool: $tool,
    argv: $ARGS.positional,
    proof: ($proof == "1"),
    cwd: $cwd,
    identity: $identity,
    context_present: ($git_context | map(select(. as $k | env | has($k)))),
    sentinel: env.SDK_SENTINEL,
    transport_protocol: (if (env | has("GIT_ALLOW_PROTOCOL")) then env.GIT_ALLOW_PROTOCOL else null end),
    prepared_transport_present: ($prepared_present == "1"),
    test_config: (if (env | has("DART_TEST_CONFIG")) then env.DART_TEST_CONFIG else null end),
    chrome: (if (env | has("CHROME_EXECUTABLE")) then env.CHROME_EXECUTABLE else null end)
  }' --args -- "$@" >> "$SDK_CAPTURE"
if [[ "${1:-}" == "compile" && "${2:-}" == "exe" ]]; then
  out=""
  ver=""
  prev=""
  for arg in "$@"; do
    if [[ "$prev" == "-o" ]]; then
      out="$arg"
    fi
    case "$arg" in
      -DPROJECT_VERSION=*) ver="${arg#-DPROJECT_VERSION=}" ;;
    esac
    prev="$arg"
  done
  mkdir -p -- "$(dirname -- "$out")"
  printf '#!/bin/bash\n[[ "${1:-}" != --version ]] || printf '\''%%s\\n'\'' %%q\nexit 0\n' "$ver" > "$out"
  chmod 0755 "$out"
fi
printf 'fake SDK stdout\n'
printf 'fake SDK stderr\n' >&2
if [[ "$proof" -eq 1 ]]; then
  exit 79
fi
exit "${SDK_EXIT:-0}"
`, infratest.ShellQuote(realGit), infratest.ShellQuote(sdk), infratest.ShellQuote(jqPath), infratest.ShellQuote(string(ctxJSONBytes)))

	for _, name := range []string{"dart", "flutter"} {
		infratest.WriteStub(t, tools, name, stubScript)
	}

	index := filepath.Join(application, ".git", "alternate application index")
	origIndex, err := os.ReadFile(filepath.Join(application, ".git", "index"))
	if err != nil {
		t.Fatalf("read git index: %v", err)
	}
	infratest.WriteFile(t, index, origIndex, 0o644)

	env := map[string]string{
		"PATH":                 tools + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_DIR":              infratest.PosixPath(filepath.Join(application, ".git")),
		"GIT_WORK_TREE":        infratest.PosixPath(application),
		"GIT_INDEX_FILE":       infratest.PosixPath(index),
		"GIT_COMMON_DIR":       infratest.PosixPath(filepath.Join(application, ".git")),
		"GIT_OBJECT_DIRECTORY": infratest.PosixPath(filepath.Join(application, ".git", "objects")),
		"SDK_SENTINEL":         "unrelated synthetic value with spaces",
		"SDK_CAPTURE":          capture,
	}
	return sdkGitFixtureData{
		application: application,
		sdk:         sdk,
		tools:       tools,
		capture:     capture,
		env:         env,
		sdkHead:     sdkHead,
	}
}

func sdkGitReadCalls(t testing.TB, capture string) []sdkGitCallRecord {
	t.Helper()
	text := infratest.ReadText(t, capture)
	var records []sdkGitCallRecord
	for line := range strings.SplitSeq(strings.TrimRight(text, "\r\n"), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec sdkGitCallRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode SDK call record %q: %v", line, err)
		}
		records = append(records, rec)
	}
	return records
}

func sdkGitAdapterPath(t testing.TB) string {
	t.Helper()
	return infratest.RepoPath(t, "tools", "cmd", "project", "run-sdk.sh")
}

func sdkGitEngineRoute(t testing.TB) string {
	t.Helper()
	return fmt.Sprintf(
		"[[ \"${1:-}\" != project && \"${1:-}\" != confine && \"${1:-}\" != cache ]] || "+
			"exec \"%s\" --infra \"$(cd \"${0%%/*}/..\" && pwd)\" \"$@\"\n",
		infratest.PosixPath(infratest.HostEngine(t)),
	)
}

func sdkGitInstallCanonicalInfra(t testing.TB, tmpDir, proj string, files map[string]string, modes map[string]os.FileMode) string {
	t.Helper()
	upstream := filepath.Join(tmpDir, "infra-upstream")
	infratest.InitGitRepo(t, upstream, files)
	for rel, mode := range modes {
		if err := os.Chmod(filepath.Join(upstream, filepath.FromSlash(rel)), mode); err != nil {
			t.Fatalf("chmod %s: %v", rel, err)
		}
	}
	infratest.Git(t, upstream, "add", "-A")
	infratest.Git(t, upstream, "commit", "-qm", "canonical infra", "--allow-empty")
	infratest.Git(t, proj, "submodule", "add", "-q", "--name", "keroack/infra", "--", infratest.PosixPath(upstream), "third_party/keroack/infra")
	infratest.Git(t, proj, "config", "-f", ".gitmodules", "submodule.keroack/infra.url", "https://github.com/keroack/infra.git")
	return filepath.Join(proj, "third_party", "keroack", "infra")
}

func sdkGitWriteMarker(t testing.TB, proj, starter string, platforms []string) {
	t.Helper()
	infratest.WriteText(t, filepath.Join(proj, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"sdk-consumer\"\n")
	files := infratest.StartedFiles(t, starter, strings.Join(platforms, " "), "sdk_consumer")
	keys := make([]string, 0, len(files))
	for rel, content := range files {
		infratest.WriteText(t, filepath.Join(proj, filepath.FromSlash(rel)), content)
		keys = append(keys, rel)
	}
	infratest.WriteText(t, filepath.Join(proj, "version.txt"), "v0.1.0\n")
	addArgs := append([]string{"add", "--"}, keys...)
	infratest.Git(t, proj, addArgs...)
}

func TestHeavySdkGitUsesOwnGitAndPreservesParentIndexCwdArgumentsAndEnvironment(t *testing.T) {
	for _, tool := range []string{"dart", "flutter"} {
		t.Run(tool, func(t *testing.T) {
			fixture := sdkGitNewFixture(t)
			env := maps.Clone(fixture.env)
			index := filepath.Join(fixture.application, ".git", "alternate application index")
			beforeIndex, err := os.ReadFile(index)
			if err != nil {
				t.Fatalf("read index: %v", err)
			}
			parentHead := strings.TrimSpace(infratest.Git(t, fixture.application, "rev-parse", "HEAD").Stdout)
			bash := infratest.RequireBash(t)
			script := fmt.Sprintf(
				`before=$(git rev-parse HEAD); before_index=$GIT_INDEX_FILE; bash %s %s 'argument with spaces' '--literal=$not_expanded'; [[ "$before" == "$(git rev-parse HEAD)" && "$before_index" == "$GIT_INDEX_FILE" ]]`,
				infratest.ShellQuote(infratest.PosixPath(sdkGitAdapterPath(t))),
				tool,
			)
			result := infratest.RunCmd(t, infratest.CmdOptions{Dir: fixture.application, Env: env}, bash, "-c", script)
			if result.Stdout != "fake SDK stdout\n" {
				t.Fatalf("stdout = %q, want %q", result.Stdout, "fake SDK stdout\n")
			}
			if result.Stderr != "fake SDK stderr\n" {
				t.Fatalf("stderr = %q, want %q", result.Stderr, "fake SDK stderr\n")
			}
			records := sdkGitReadCalls(t, fixture.capture)
			if len(records) != 1 {
				t.Fatalf("expected 1 SDK call, got %d", len(records))
			}
			rec := records[0]
			if rec.Identity != fixture.sdkHead || fixture.sdkHead == parentHead {
				t.Fatalf("identity = %q, sdkHead = %q, parentHead = %q", rec.Identity, fixture.sdkHead, parentHead)
			}
			if len(rec.ContextPresent) != 0 {
				t.Fatalf("expected no leaked Git context vars, got %v", rec.ContextPresent)
			}
			if rec.Cwd != infratest.PosixPath(fixture.application) {
				t.Fatalf("cwd = %q, want %q", rec.Cwd, infratest.PosixPath(fixture.application))
			}
			wantArgv := []string{"argument with spaces", "--literal=$not_expanded"}
			if !slices.Equal(rec.Argv, wantArgv) {
				t.Fatalf("argv = %v, want %v", rec.Argv, wantArgv)
			}
			if rec.Sentinel != env["SDK_SENTINEL"] {
				t.Fatalf("sentinel = %q, want %q", rec.Sentinel, env["SDK_SENTINEL"])
			}
			afterIndex, err := os.ReadFile(index)
			if err != nil || !bytes.Equal(beforeIndex, afterIndex) {
				t.Fatalf("parent alternate index mutated (err=%v)", err)
			}
			if !maps.Equal(fixture.env, env) {
				t.Fatalf("caller env map mutated")
			}
		})
	}
}

func TestHeavySdkGitRepositoryLocalControlRemovedBeforeSdkGit(t *testing.T) {
	for _, variable := range sdkGitContextVars {
		t.Run(variable, func(t *testing.T) {
			fixture := sdkGitNewFixture(t)
			env := infratest.MergeEnv(fixture.env, map[string]string{
				variable: "synthetic invalid routing value",
			})
			result := infratest.TryBash(t, infratest.CmdOptions{Dir: fixture.application, Env: env}, sdkGitAdapterPath(t), "flutter")
			if result.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d:\n%s%s", result.ExitCode, result.Stdout, result.Stderr)
			}
			records := sdkGitReadCalls(t, fixture.capture)
			if len(records) != 1 {
				t.Fatalf("expected 1 record, got %d", len(records))
			}
			if records[0].Identity != fixture.sdkHead {
				t.Fatalf("identity = %q, want %q", records[0].Identity, fixture.sdkHead)
			}
			if len(records[0].ContextPresent) != 0 {
				t.Fatalf("leaked context vars: %v", records[0].ContextPresent)
			}
		})
	}
}

func TestHeavySdkGitExitAndBothStreamsPreserved(t *testing.T) {
	for _, tool := range []string{"dart", "flutter"} {
		for _, exitCode := range []int{1, 73} {
			t.Run(fmt.Sprintf("%s-%d", tool, exitCode), func(t *testing.T) {
				fixture := sdkGitNewFixture(t)
				env := infratest.MergeEnv(fixture.env, map[string]string{
					"SDK_EXIT": fmt.Sprintf("%d", exitCode),
				})
				result := infratest.TryBash(t, infratest.CmdOptions{Dir: fixture.application, Env: env}, sdkGitAdapterPath(t), tool)
				if result.ExitCode != exitCode {
					t.Fatalf("exit code = %d, want %d", result.ExitCode, exitCode)
				}
				if result.Stdout != "fake SDK stdout\n" {
					t.Fatalf("stdout = %q, want %q", result.Stdout, "fake SDK stdout\n")
				}
				if result.Stderr != "fake SDK stderr\n" {
					t.Fatalf("stderr = %q, want %q", result.Stderr, "fake SDK stderr\n")
				}
			})
		}
	}
}

func TestHeavySdkGitInvalidCommandRefusesBeforeLaunch(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"empty", nil},
		{"git", []string{"git"}},
		{"absolute-path", []string{"/fake/flutter"}},
		{"command-with-flag", []string{"flutter --version"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := sdkGitNewFixture(t)
			result := infratest.TryBash(t, infratest.CmdOptions{Dir: fixture.application, Env: fixture.env}, sdkGitAdapterPath(t), tc.args...)
			if result.ExitCode != 2 {
				t.Fatalf("exit code = %d, want 2 (stderr=%q)", result.ExitCode, result.Stderr)
			}
			if !strings.Contains(result.Stderr, "expected dart or flutter") {
				t.Fatalf("stderr = %q, missing 'expected dart or flutter'", result.Stderr)
			}
			if _, err := os.Stat(fixture.capture); !os.IsNotExist(err) {
				t.Fatalf("expected capture not to exist, got err=%v", err)
			}
		})
	}
}

func TestHeavySdkGitMissingSdkDoesNotFallBack(t *testing.T) {
	for _, tool := range []string{"dart", "flutter"} {
		t.Run(tool, func(t *testing.T) {
			fixture := sdkGitNewFixture(t)
			if err := os.Remove(filepath.Join(fixture.tools, tool)); err != nil {
				t.Fatalf("remove %s: %v", tool, err)
			}
			env := infratest.MergeEnv(fixture.env, map[string]string{
				"PATH": fixture.tools,
			})
			result := infratest.TryBash(t, infratest.CmdOptions{Dir: fixture.application, Env: env}, sdkGitAdapterPath(t), tool)
			if result.ExitCode != 127 {
				t.Fatalf("exit code = %d, want 127 (stderr=%q)", result.ExitCode, result.Stderr)
			}
			if _, err := os.Stat(fixture.capture); !os.IsNotExist(err) {
				t.Fatalf("expected capture not to exist, got err=%v", err)
			}
		})
	}
}

func TestSdkGitRenderedHooksRunThroughPinnedRunner(t *testing.T) {
	t.Parallel()
	infraRoot := infratest.RepoRoot(t)
	reg, err := project.LoadRegistry(infratest.RepoPath(t, "scaffold", "templates", "registry.toml"))
	if err != nil {
		t.Fatalf("load registry: %v", err)
	}
	const runner = "bash third_party/keroack/infra/tools/cmd/project/run-sdk.sh "

	for _, toolchain := range []string{"dart", "flutter"} {
		t.Run(toolchain, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			infratest.WriteText(t, filepath.Join(dir, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"rendered\"\n")
			for name, content := range infratest.ToolchainFiles(t, toolchain) {
				infratest.WriteText(t, filepath.Join(dir, filepath.FromSlash(name)), content)
			}
			rendered, err := reg.PreCommit(dir, infraRoot)
			if err != nil {
				t.Fatalf("render pre-commit for %s: %v", toolchain, err)
			}
			var cfg struct {
				Repos []struct {
					Hooks []struct {
						ID    string `yaml:"id"`
						Entry string `yaml:"entry"`
					} `yaml:"hooks"`
				} `yaml:"repos"`
			}
			if err := yaml.Unmarshal([]byte(rendered), &cfg); err != nil {
				t.Fatalf("unmarshal rendered pre-commit for %s: %v", toolchain, err)
			}
			var sdkEntries []string
			for _, repo := range cfg.Repos {
				for _, hook := range repo.Hooks {
					if strings.HasPrefix(hook.ID, toolchain) || strings.HasPrefix(hook.ID, "dart") {
						sdkEntries = append(sdkEntries, hook.Entry)
						if !strings.Contains(hook.Entry, runner) {
							t.Fatalf("hook %q entry %q does not use %q", hook.ID, hook.Entry, runner)
						}
					}
				}
			}
			if len(sdkEntries) == 0 {
				t.Fatalf("expected at least one SDK hook in rendered %s pre-commit", toolchain)
			}
		})
	}
}

func TestHeavySdkGitNormalSetupCallsSdkChildrenWithApplicationContextUntouched(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	for _, starter := range []string{"dart-tui", "flutter-app"} {
		for _, adapterState := range []string{"regular", "prepared"} {
			t.Run(starter+"-"+adapterState, func(t *testing.T) {
				fixture := sdkGitNewFixture(t)
				proj := fixture.application
				tmpDir := filepath.Dir(proj)
				pythonPath := infratest.ShellQuote(infratest.PosixPath(pyVerPython(t)))
				infraFiles := map[string]string{
					"tools/cmd/project/setup.sh":             infratest.ReadText(t, infratest.RepoPath(t, "tools", "cmd", "project", "setup.sh")),
					"tools/cmd/project/install-git-hooks.py": "fixture\n",
					"provision/packages.sh": "#!/bin/bash\n" +
						sdkGitEngineRoute(t) +
						fmt.Sprintf("[[ \"$1\" != env ]] || echo \"export UV_PYTHON=%s\"\n", pythonPath) +
						"[[ \"$1\" != cache ]] || printf \"DONE\\0\\0\"\n",
					"install.sh":                       "fixture\n",
					"provision/catalog.json":           infratest.ReadText(t, infratest.RepoPath(t, "provision", "catalog.json")),
					"scaffold/templates/registry.toml": infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml")),
				}
				infra := sdkGitInstallCanonicalInfra(t, tmpDir, proj, infraFiles, map[string]os.FileMode{
					"provision/packages.sh": 0o755,
				})
				origIndex, err := os.ReadFile(filepath.Join(proj, ".git", "index"))
				if err != nil {
					t.Fatalf("read git index: %v", err)
				}
				infratest.WriteFile(t, filepath.Join(proj, ".git", "alternate application index"), origIndex, 0o644)

				scripts := filepath.Join(infra, "tools", "cmd", "project")
				// The sync runs without the application's Git context.
				infratest.WriteStub(t, fixture.tools, "uv",
					"#!/bin/bash\nif [[ \"$1\" == sync ]]; then [[ -z ${GIT_DIR+set} ]]; fi\n")

				platforms := []string{"linux"}
				if starter == "flutter-app" {
					platforms = []string{"web"}
				}
				sdkGitWriteMarker(t, proj, starter, platforms)
				names := []string{
					"pyproject.toml",
					"uv.lock",
					".pre-commit-config.yaml",
					"pubspec.lock",
					"analysis_options.yaml",
				}
				if starter == "flutter-app" {
					names = append(names, "l10n.yaml", "lib/l10n/app_en.arb", ".metadata")
				}
				for _, name := range names {
					infratest.WriteText(t, filepath.Join(proj, filepath.FromSlash(name)), "fixture\n")
				}
				fixture.env["KEROACK_OFFLINE"] = ""
				if adapterState == "prepared" {
					fixture.env["GIT_ALLOW_PROTOCOL"] = "https"
					infratest.WriteStub(t, fixture.tools, "uv", `#!/bin/bash
set -euo pipefail
if [[ "$1" == sync ]]; then
  [[ "$GIT_DIR" == 'synthetic prepared Git directory' && "$GIT_CONFIG_COUNT" == 1 ]]
  [[ "$GIT_ALLOW_PROTOCOL" == file && -d "$PREPARED_DIR" ]]
else
  [[ "$GIT_DIR" == "$PWD/.git" && "$GIT_CONFIG_COUNT" == 3 ]]
  [[ "$GIT_ALLOW_PROTOCOL" == https && ! -e 'prepared transport' ]]
fi
`)
					infratest.WriteText(t, filepath.Join(proj, "tools", "prepare-python-dependencies.sh"),
						"PREPARED_DIR=\"$PWD/prepared transport\"\n"+
							"mkdir -- \"$PREPARED_DIR\"\n"+
							"trap 'rm -rf -- \"$PREPARED_DIR\"' EXIT\n"+
							"export PREPARED_DIR GIT_DIR=\"synthetic prepared Git directory\"\n"+
							"export GIT_CONFIG_COUNT=1 GIT_ALLOW_PROTOCOL=file\n")
				}

				result := infratest.TryBash(t, infratest.CmdOptions{Dir: proj, Env: fixture.env},
					filepath.Join(scripts, "setup.sh"), infratest.PosixPath(proj), "development")
				if result.ExitCode != 0 {
					t.Fatalf("setup failed (exit %d):\nstdout:\n%s\nstderr:\n%s", result.ExitCode, result.Stdout, result.Stderr)
				}
				if _, err := os.Stat(filepath.Join(proj, "prepared transport")); !os.IsNotExist(err) {
					t.Fatalf("prepared transport directory was not cleaned up")
				}
				if !strings.Contains(result.Stdout, "Development environment ready.") {
					t.Fatalf("stdout missing 'Development environment ready.':\n%s", result.Stdout)
				}
				calls := sdkGitReadCalls(t, fixture.capture)
				if adapterState == "prepared" {
					for _, call := range calls {
						if call.TransportProtocol == nil || *call.TransportProtocol != "https" || call.PreparedTransportPresent {
							t.Fatalf("prepared transport leaked into SDK call: %+v", call)
						}
					}
				}
				var gotArgvs [][]string
				for _, call := range calls {
					gotArgvs = append(gotArgvs, call.Argv)
					if call.Identity != fixture.sdkHead || len(call.ContextPresent) != 0 || call.Cwd != infratest.PosixPath(proj) {
						t.Fatalf("unexpected SDK call metadata: %+v", call)
					}
				}
				wantArgvs := [][]string{{"pub", "get", "--enforce-lockfile"}}
				if starter == "flutter-app" {
					wantArgvs = append(wantArgvs, []string{"gen-l10n"})
				}
				if len(gotArgvs) != len(wantArgvs) {
					t.Fatalf("SDK calls = %v, want %v", gotArgvs, wantArgvs)
				}
				for i := range wantArgvs {
					if !slices.Equal(gotArgvs[i], wantArgvs[i]) {
						t.Fatalf("SDK call[%d] = %v, want %v", i, gotArgvs[i], wantArgvs[i])
					}
				}
			})
		}
	}
}

func TestHeavySdkGitLaneDispatchesSdkChildrenWithOwnGit(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq is not installed")
	}
	type laneCase struct {
		starter  string
		lane     string
		expected [][]string
	}
	cases := []laneCase{
		{
			starter:  "dart-tui",
			lane:     "quality",
			expected: [][]string{{"pub", "get", "--enforce-lockfile"}, {"analyze"}},
		},
		{
			starter: "dart-tui",
			lane:    "verify-linux",
			expected: [][]string{
				{"pub", "get", "--enforce-lockfile"},
				{"compile", "exe", "-DPROJECT_VERSION={version}", "bin/sdk_consumer.dart", "-o", "build/sdk_consumer"},
				// Built again in place, the executable must be the same bytes.
				{"compile", "exe", "-DPROJECT_VERSION={version}", "bin/sdk_consumer.dart", "-o", "build/sdk_consumer.again"},
				{"test", "--concurrency", "4", "--file-reporter", "json:.cache/lanes/verify-linux.json.raw"},
			},
		},
		{
			starter:  "flutter-app",
			lane:     "quality",
			expected: [][]string{{"pub", "get", "--enforce-lockfile"}, {"gen-l10n"}, {"analyze", "--no-pub"}},
		},
		{
			starter: "flutter-app",
			lane:    "quality-flutter",
			expected: [][]string{
				{"pub", "get", "--enforce-lockfile"},
				{"gen-l10n"},
				{"test", "--no-pub", "--concurrency", "4", "--file-reporter", "json:.cache/lanes/quality-flutter.json.raw"},
			},
		},
		{
			starter: "flutter-app",
			lane:    "test-flutter-light-web-shard-1",
			expected: [][]string{
				{"pub", "get", "--enforce-lockfile"},
				{"gen-l10n"},
				{
					"test", "--platform", "chrome", "--no-pub",
					"--dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true",
					"--concurrency=1", "--fail-fast", "--reporter", "expanded",
					"--file-reporter", "json:.cache/lanes/test-flutter-light-web-shard-1.json.raw",
					"test/app screens/widget_test.dart",
				},
			},
		},
	}
	for _, build := range []struct {
		platform string
		target   string
		extra    []string
	}{
		{"android", "apk", nil},
		{"ios", "ios", []string{"--no-codesign"}},
		{"linux", "linux", nil},
		{"macos", "macos", nil},
		{"web", "web", nil},
		{"windows", "windows", nil},
	} {
		buildCmd := append([]string{"build", build.target, "--release"}, build.extra...)
		buildCmd = append(buildCmd, "--no-pub", "--build-name={release}", "--build-number={build}", "--dart-define=PROJECT_VERSION={version}")
		cases = append(cases, laneCase{
			starter: "flutter-app",
			lane:    "build-" + build.platform,
			expected: [][]string{
				{"pub", "get", "--enforce-lockfile"},
				{"gen-l10n"},
				buildCmd,
			},
		})
	}

	for _, offline := range []bool{false, true} {
		for _, tc := range cases {
			modeName := "online"
			if offline {
				modeName = "offline"
			}
			t.Run(fmt.Sprintf("%s-%s-%s", modeName, tc.starter, tc.lane), func(t *testing.T) {
				fixture := sdkGitNewFixture(t)
				proj := fixture.application
				tmpDir := filepath.Dir(proj)
				sdkGitInstallCanonicalInfra(t, tmpDir, proj, map[string]string{
					"provision/packages.sh":            "#!/bin/bash\n" + sdkGitEngineRoute(t) + "exit 90\n",
					"provision/catalog.json":           infratest.ReadText(t, infratest.RepoPath(t, "provision", "catalog.json")),
					"scaffold/templates/registry.toml": infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "registry.toml")),
				}, map[string]os.FileMode{
					"provision/packages.sh": 0o755,
				})
				platforms := []string{"linux"}
				if tc.starter == "flutter-app" {
					platforms = sdkGitFlutterPlatforms
				}
				sdkGitWriteMarker(t, proj, tc.starter, platforms)
				infratest.WriteText(t, filepath.Join(proj, "test", "app screens", "widget_test.dart"), "void main() {}\n")
				infratest.Git(t, proj, "add", "-A")
				infratest.Git(t, proj, "commit", "-qm", "an SDK consumer")
				infratest.WriteStub(t, fixture.tools, "uv", "#!/bin/bash\nexit 0\n")

				// A lane runs in a job of its own, never within a Git hook's context.
				env := map[string]string{}
				for k, v := range fixture.env {
					if !strings.HasPrefix(k, "GIT_") {
						env[k] = v
					}
				}
				env["KEROACK_OFFLINE"] = ""
				// A caller's CPU share never reaches SDK tests: they run the registry's count.
				env["PYTEST_XDIST_AUTO_NUM_WORKERS"] = "2"

				expected := make([][]string, len(tc.expected))
				for i, row := range tc.expected {
					expected[i] = slices.Clone(row)
				}
				if offline {
					// Infra's offline cache env: pub resolves from its cache alone.
					env["KEROACK_OFFLINE"] = "1"
					for i, argv := range expected {
						if len(argv) >= 2 && argv[0] == "pub" && argv[1] == "get" {
							expected[i] = append(argv, "--offline")
						}
					}
				}

				commit := strings.TrimSpace(infratest.Git(t, proj, "rev-parse", "--short", "HEAD").Stdout)
				dirty := ""
				if strings.TrimSpace(infratest.Git(t, proj, "status", "--porcelain").Stdout) != "" {
					dirty = ".dirty"
				}
				buildCount := strings.TrimSpace(infratest.Git(t, proj, "rev-list", "--count", "HEAD").Stdout)
				replacer := strings.NewReplacer(
					"{release}", "0.1.0",
					"{version}", fmt.Sprintf("0.1.0+%s%s", commit, dirty),
					"{build}", buildCount,
				)
				for i, argv := range expected {
					for j, word := range argv {
						expected[i][j] = replacer.Replace(word)
					}
				}

				result := infratest.RunLaneAction(t, proj, env, tc.lane, infratest.LaneOptions{Act: false})
				if result.ExitCode != 0 {
					t.Fatalf("lane %s failed (exit %d):\nstdout:\n%s\nstderr:\n%s", tc.lane, result.ExitCode, result.Stdout, result.Stderr)
				}
				calls := sdkGitReadCalls(t, fixture.capture)
				var nonProof [][]string
				proofCount := 0
				var testCalls []sdkGitCallRecord
				for _, call := range calls {
					if call.Identity != fixture.sdkHead || call.Cwd != infratest.PosixPath(proj) {
						t.Fatalf("unexpected SDK call metadata: %+v", call)
					}
					if call.Proof {
						proofCount++
					} else {
						nonProof = append(nonProof, call.Argv)
					}
					if len(call.Argv) > 0 && call.Argv[0] == "test" {
						testCalls = append(testCalls, call)
					}
				}
				if len(nonProof) != len(expected) {
					t.Fatalf("non-proof calls = %v, want %v", nonProof, expected)
				}
				for i := range expected {
					if !slices.Equal(nonProof[i], expected[i]) {
						t.Fatalf("call[%d] = %v, want %v", i, nonProof[i], expected[i])
					}
				}
				wantProof := 0
				if tc.lane == "verify-linux" || tc.lane == "quality-flutter" {
					wantProof = 1
				}
				if proofCount != wantProof {
					t.Fatalf("proof call count = %d, want %d", proofCount, wantProof)
				}
				// A lane's tests run the bare command, and its environment names no global test
				// configuration that could select others.
				for _, call := range testCalls {
					if call.TestConfig == nil || *call.TestConfig != "" {
						t.Fatalf("expected DART_TEST_CONFIG='' on test call, got %v", call.TestConfig)
					}
				}
				if tc.lane == "test-flutter-light-web-shard-1" {
					if len(testCalls) == 0 || testCalls[len(testCalls)-1].Chrome == nil || *testCalls[len(testCalls)-1].Chrome != "chrome" {
						t.Fatalf("expected CHROME_EXECUTABLE=chrome on web shard call, got %+v", testCalls)
					}
				}
			})
		}
	}
}
