package infratest

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// GeneratedStarters lists every starter project kind supported by Infra scaffolding.
var GeneratedStarters = []string{
	"python-workspace",
	"python-library",
	"python-service",
	"dart-tui",
	"flutter-app",
	"go-module",
	"rust-workspace",
	"cmake-project",
}

// IsolatedSourcePaths lists the subset of Infra files copied by MakeIsolatedSource
// when callers request the minimal pre-commit/scaffolding surface.
var IsolatedSourcePaths = []string{
	".yamllint.yaml",
	".github/actionlint.yaml",
	".github/zizmor.yml",
	"tools/cmd/project/run-sdk.sh",
	"install.sh",
	"provision/catalog.json",
	"provision/packages.sh",
	"provision/cmd",
	"provision/internal",
	"go.mod",
	"go.sum",
	"scaffold/agents",
	"scaffold/pre-commit",
	"tools/internal/lib/lib.sh",
	"tools/internal/lib/temporary.sh",
	"tools/cmd/project/lint-powershell.ps1",
	"tools/cmd/project/setup.sh",
	"scaffold/skills",
	"scaffold/templates",
	".agents/rules",
	".agents/skills",
	".claude/rules",
	".qwen/rules",
	"tools/pytest/keroack_pytest_modes.py",
}

var toolchainMarkerFiles = map[string]map[string]string{
	"python":  {"pytest.ini": "[pytest]\n"},
	"dart":    {"pubspec.yaml": "name: rendered\n"},
	"flutter": {"pubspec.yaml": "name: rendered\ndependencies:\n  flutter:\n    sdk: flutter\n"},
	"go":      {"go.mod": "module rendered\n"},
	"rust":    {"Cargo.toml": "[workspace]\n"},
	"cmake":   {"CMakePresets.json": "{}\n"},
}

// ToolchainFiles returns a fresh map of marker files that identify toolchain to Infra.
func ToolchainFiles(t testing.TB, toolchain string) map[string]string {
	t.Helper()
	files, ok := toolchainMarkerFiles[toolchain]
	if !ok {
		t.Fatalf("unknown toolchain %q", toolchain)
	}
	return maps.Clone(files)
}

// StartedFiles returns the marker files that identify starter (with optional
// space-separated platforms and package name, defaulting pkg to "rendered").
func StartedFiles(t testing.TB, starter, platforms, pkg string) map[string]string {
	t.Helper()
	if pkg == "" {
		pkg = "rendered"
	}
	listed := strings.Fields(platforms)
	switch starter {
	case "python-workspace":
		return map[string]string{"pytest.ini": "[pytest]\n"}
	case "python-library":
		return map[string]string{
			"pytest.ini":     "[pytest]\n",
			"pyproject.toml": "[tool.hatch.version]\npath = \"version.py\"\n",
		}
	case "python-service":
		return map[string]string{
			"pytest.ini":       "[pytest]\n",
			"pyproject.toml":   "[tool.hatch.version]\npath = \"version.py\"\n",
			"docker-bake.json": "{\"target\": {\"image\": {}}}\n",
		}
	case "dart-tui":
		var field strings.Builder
		if len(listed) > 0 {
			field.WriteString("platforms:\n")
			for _, p := range listed {
				fmt.Fprintf(&field, "  %s:\n", p)
			}
		}
		return map[string]string{"pubspec.yaml": fmt.Sprintf("name: %s\n%s", pkg, field.String())}
	case "flutter-app":
		out := map[string]string{
			"pubspec.yaml": fmt.Sprintf("name: %s\ndependencies:\n  flutter:\n    sdk: flutter\n", pkg),
		}
		for _, p := range listed {
			out[p+"/.gitkeep"] = ""
		}
		return out
	case "go-module":
		return map[string]string{"go.mod": fmt.Sprintf("module %s\n", pkg)}
	case "rust-workspace":
		return map[string]string{"Cargo.toml": "[workspace]\n"}
	case "cmake-project":
		return map[string]string{"CMakePresets.json": "{}\n"}
	default:
		t.Fatalf("unknown starter %q", starter)
		return nil
	}
}

var (
	renderedPreCommitMu    sync.Mutex
	renderedPreCommitCache = map[string]string{}
	renderedPreCommitRe    = regexp.MustCompile(`^# Infra renders this file from its pre-commit layers \(base, [^)]+\);\n`)
)

// RenderedPreCommit renders and caches the .pre-commit-config.yaml file the
// engine generates for toolchain in an isolated temp directory outside Git.
func RenderedPreCommit(t testing.TB, toolchain string) string {
	t.Helper()
	renderedPreCommitMu.Lock()
	defer renderedPreCommitMu.Unlock()
	if cached, ok := renderedPreCommitCache[toolchain]; ok {
		return cached
	}
	files := ToolchainFiles(t, toolchain)
	dir, err := os.MkdirTemp("", fmt.Sprintf("rendered-%s-*", toolchain))
	if err != nil {
		t.Fatalf("mktemp rendered pre-commit %s: %v", toolchain, err)
	}
	WriteText(t, filepath.Join(dir, ".keroack", "project.toml"), "[project]\nschema = 1\nname = \"rendered\"\n")
	for name, content := range files {
		WriteText(t, filepath.Join(dir, filepath.FromSlash(name)), content)
	}
	res := RunEngine(t, nil, dir, "project", "pre-commit", "--root", dir)
	if !renderedPreCommitRe.MatchString(res.Stdout) {
		t.Fatalf("rendered %s fixture at %s detected no toolchain (is TMPDIR inside a Git checkout?):\n%s",
			toolchain, dir, res.Stdout)
	}
	cfgPath := filepath.Join(dir, ".pre-commit-config.yaml")
	WriteText(t, cfgPath, res.Stdout)
	renderedPreCommitCache[toolchain] = cfgPath
	return cfgPath
}

// MakeIsolatedSource commits a standalone Git snapshot of the current Infra
// worktree under parent/name (defaulting name to "isolated infra").
// Pass paths == nil to snapshot every tracked and non-ignored file, or pass
// IsolatedSourcePaths for the slim scaffolding/pre-commit subset.
func MakeIsolatedSource(t testing.TB, parent, name string, paths []string) string {
	t.Helper()
	return MakeIsolatedSourceFrom(t, RepoRoot(t), parent, name, paths)
}

// MakeIsolatedSourceFrom commits a standalone Git snapshot of repoRoot under
// parent/name (defaulting name to "isolated infra").
func MakeIsolatedSourceFrom(t testing.TB, repoRoot, parent, name string, paths []string) string {
	t.Helper()
	if name == "" {
		name = "isolated infra"
	}
	root := repoRoot
	source := filepath.Join(parent, name)
	args := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}
	if paths != nil {
		args = append(args, "--")
		args = append(args, paths...)
	}
	listed := Git(t, root, args...).Stdout
	var scripts []string
	for rel := range strings.SplitSeq(listed, "\x00") {
		if rel == "" {
			continue
		}
		orig := filepath.Join(root, filepath.FromSlash(rel))
		dst := filepath.Join(source, filepath.FromSlash(rel))
		info, err := os.Lstat(orig)
		if err != nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir parent of %s: %v", dst, err)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(orig)
			if err != nil {
				t.Fatalf("readlink %s: %v", orig, err)
			}
			if err := os.Symlink(target, dst); err != nil {
				t.Fatalf("symlink %s -> %s: %v", dst, target, err)
			}
			continue
		}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(orig)
			if err != nil {
				t.Fatalf("read %s: %v", orig, err)
			}
			if err := os.WriteFile(dst, data, info.Mode().Perm()); err != nil {
				t.Fatalf("write %s: %v", dst, err)
			}
			if strings.HasSuffix(rel, ".sh") {
				scripts = append(scripts, rel)
			}
		}
	}
	Git(t, source, "init", "-q", "-b", "main")
	Git(t, source, "add", "--all")
	if len(scripts) > 0 {
		chmodArgs := append([]string{"update-index", "--chmod=+x", "--"}, scripts...)
		Git(t, source, chmodArgs...)
	}
	Git(t, source, "commit", "-q", "-m", "isolated scaffold source")
	return source
}

// IsolatedCreateOptions configures IsolatedCreate.
type IsolatedCreateOptions struct {
	Env          map[string]string
	AllowFailure bool
	// Platforms sets `--platforms` for dart-tui and flutter-app. When nil, defaults to "all".
	// Pass a pointer to empty string to omit `--platforms`.
	Platforms *string
	Name      string
}

// IsolatedCreate invokes `keroack-provision --infra source project create` for starter.
func IsolatedCreate(t testing.TB, source, destination, starter string, opts IsolatedCreateOptions) CmdResult {
	t.Helper()
	args := []string{
		"--infra", source,
		"project", "create",
		"--root", filepath.ToSlash(destination),
		"--starter", starter,
	}
	if starter == "dart-tui" || starter == "flutter-app" {
		if opts.Platforms == nil {
			args = append(args, "--platforms", "all")
		} else if *opts.Platforms != "" {
			args = append(args, "--platforms", *opts.Platforms)
		}
	}
	if opts.Name != "" {
		args = append(args, "--name", opts.Name)
	}
	if opts.AllowFailure {
		return TryEngine(t, opts.Env, source, args...)
	}
	return RunEngine(t, opts.Env, source, args...)
}

const fleetBuildTimeout = 15 * time.Minute

var fleetHexDigestRe = regexp.MustCompile(`^[0-9a-f]{64}$`)

// FleetOptions customizes a GeneratedFleet for tests exercising fleet locking,
// snapshotting, and publication semantics.
type FleetOptions struct {
	// SourceRepo overrides the repository snapshotted by Source (defaults to RepoRoot).
	SourceRepo string
	// Timeout overrides how long obtain waits for another worker's build lock (defaults to 15m).
	Timeout *time.Duration
	// BuildStarter overrides starter creation when non-nil.
	BuildStarter func(t testing.TB, starter string) string
	// Sleep overrides polling sleep between lock checks when non-nil.
	Sleep func(time.Duration)
}

// GeneratedFleet manages scaffolded sample projects built once per test run
// from a committed snapshot of the current worktree (matching conftest.GeneratedFleet).
type GeneratedFleet struct {
	root     string
	opts     FleetOptions
	mu       sync.Mutex
	source   string
	projects map[string]string
}

// NewGeneratedFleet creates a GeneratedFleet rooted at root.
func NewGeneratedFleet(root string) *GeneratedFleet {
	return NewGeneratedFleetWithOptions(root, FleetOptions{})
}

// NewGeneratedFleetWithOptions creates a GeneratedFleet rooted at root with custom options.
func NewGeneratedFleetWithOptions(root string, opts FleetOptions) *GeneratedFleet {
	return &GeneratedFleet{
		root:     root,
		opts:     opts,
		projects: map[string]string{},
	}
}

type sharedFleetResult struct {
	fleet *GeneratedFleet
	err   error
}

var defaultSharedFleet = sync.OnceValue(func() sharedFleetResult {
	dir, err := os.MkdirTemp("", "keroack-generated-fleet-*")
	if err != nil {
		return sharedFleetResult{err: fmt.Errorf("mktemp generated fleet: %w", err)}
	}
	return sharedFleetResult{fleet: NewGeneratedFleet(dir)}
})

// SharedFleet returns a process-wide GeneratedFleet created lazily via sync.OnceValue.
func SharedFleet(t testing.TB) *GeneratedFleet {
	t.Helper()
	RequireBash(t)
	res := defaultSharedFleet()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.fleet
}

// Source returns the path to the isolated Infra source snapshot, building it once.
func (f *GeneratedFleet) Source(t testing.TB) string {
	t.Helper()
	f.mu.Lock()
	if f.source != "" {
		src := f.source
		f.mu.Unlock()
		return src
	}
	f.mu.Unlock()

	artifact := filepath.Join(f.root, "isolated-source", "isolated infra")
	built := f.obtain(t, "isolated-source", artifact, func() (string, error) {
		repoRoot := f.opts.SourceRepo
		if repoRoot == "" {
			repoRoot = RepoRoot(t)
		}
		return MakeIsolatedSourceFrom(t, repoRoot, filepath.Join(f.root, "isolated-source"), "", nil), nil
	})
	f.mu.Lock()
	f.source = built
	f.mu.Unlock()
	return built
}

// Project returns the path to the read-only scaffolded project for starter, building it once.
func (f *GeneratedFleet) Project(t testing.TB, starter string) string {
	t.Helper()
	f.mu.Lock()
	if cached, ok := f.projects[starter]; ok {
		f.mu.Unlock()
		return cached
	}
	f.mu.Unlock()

	artifact := filepath.Join(f.root, "projects", starter, "parent with spaces", "sample-"+starter)
	built := f.obtain(t, starter, artifact, func() (string, error) {
		if f.opts.BuildStarter != nil {
			return f.opts.BuildStarter(t, starter), nil
		}
		return f.buildStarter(t, starter), nil
	})
	f.mu.Lock()
	f.projects[starter] = built
	f.mu.Unlock()
	return built
}

func (f *GeneratedFleet) obtain(t testing.TB, name, artifact string, build func() (string, error)) string {
	t.Helper()
	ready := filepath.Join(f.root, "ready", name+".ok")
	failure := filepath.Join(f.root, "failed", name+".err")
	lockDir := filepath.Join(f.root, "locks", name)
	timeout := fleetBuildTimeout
	if f.opts.Timeout != nil {
		timeout = *f.opts.Timeout
	}
	sleepFn := time.Sleep
	if f.opts.Sleep != nil {
		sleepFn = f.opts.Sleep
	}
	deadline := time.Now().Add(timeout)

	for {
		if _, err := os.Stat(ready); err == nil {
			break
		}
		if _, err := os.Stat(failure); err == nil {
			t.Fatalf("generated fleet %q build failed in another worker:\n%s", name, ReadText(t, failure))
		}
		if err := os.MkdirAll(filepath.Dir(lockDir), 0o755); err != nil {
			t.Fatalf("mkdir fleet locks parent: %v", err)
		}
		if err := os.Mkdir(lockDir, 0o755); err == nil {
			published, err := build()
			if err != nil {
				WriteText(t, failure, err.Error()+"\n")
				t.Fatalf("generated fleet %q build failed: %v", name, err)
			}
			digest, err := ComputeTreeDigest(published)
			if err != nil {
				WriteText(t, failure, err.Error()+"\n")
				t.Fatalf("generated fleet %q digest failed: %v", name, err)
			}
			tmpReady := fmt.Sprintf("%s.%d.tmp", ready, os.Getpid())
			WriteText(t, tmpReady, digest+"\n")
			if err := os.Rename(tmpReady, ready); err != nil {
				t.Fatalf("publish ready marker %s: %v", ready, err)
			}
			break
		} else if !errors.Is(err, os.ErrExist) {
			t.Fatalf("lock %s: %v", lockDir, err)
		}
		if timeout <= 0 || time.Now().After(deadline) {
			t.Fatalf("timed out waiting for generated fleet %q build; preserved builder state at %s", name, f.root)
		}
		sleepFn(500 * time.Millisecond)
	}

	info, err := os.Lstat(ready)
	if err != nil || info.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("generated fleet %q has an invalid ready marker", name)
	}
	expected := strings.TrimSpace(ReadText(t, ready))
	if !fleetHexDigestRe.MatchString(expected) {
		t.Fatalf("generated fleet %q has an invalid ready marker digest %q", name, expected)
	}
	artInfo, err := os.Lstat(artifact)
	if err != nil || !artInfo.IsDir() || artInfo.Mode()&os.ModeSymlink != 0 || TreeDigest(t, artifact) != expected {
		t.Fatalf("generated fleet %q does not match its ready marker", name)
	}
	return artifact
}

func (f *GeneratedFleet) buildStarter(t testing.TB, starter string) string {
	t.Helper()
	source := f.Source(t)
	staging := filepath.Join(f.root, "staging", starter)
	if err := os.MkdirAll(staging, 0o755); err != nil {
		t.Fatalf("mkdir staging %s: %v", staging, err)
	}
	fakeSDKBin := filepath.Join(staging, "failing SDK commands")
	for _, command := range []string{"dart", "flutter"} {
		WriteStub(t, fakeSDKBin, command, fmt.Sprintf("#!/bin/sh\necho '%s must not run while scaffolding' >&2\nexit 97\n", command))
	}
	destination := filepath.Join(staging, "parent with spaces", "sample-"+starter)
	IsolatedCreate(t, source, destination, starter, IsolatedCreateOptions{
		Env: map[string]string{
			"PATH": fakeSDKBin + string(os.PathListSeparator) + os.Getenv("PATH"),
		},
	})
	GitCommitAll(t, destination, "scaffold "+starter)
	publishedRoot := filepath.Join(f.root, "projects")
	if err := os.MkdirAll(publishedRoot, 0o755); err != nil {
		t.Fatalf("mkdir projects root: %v", err)
	}
	target := filepath.Join(publishedRoot, starter)
	if err := os.Rename(staging, target); err != nil {
		t.Fatalf("publish starter %s: %v", starter, err)
	}
	return filepath.Join(target, "parent with spaces", "sample-"+starter)
}

// LaneConfinement builds the `keroack-provision confine ... --` command prefix
// from scaffold/templates/registry.toml for toolchain and mode
// (matching conftest.lane_confinement).
func LaneConfinement(t testing.TB, toolchain, mode, root string, env map[string]string, writable ...string) []string {
	t.Helper()
	var registry struct {
		Modes []struct {
			Name     string `toml:"name"`
			Offline  bool   `toml:"offline"`
			ReadOnly bool   `toml:"read-only"`
		} `toml:"modes"`
		Toolchains map[string]struct {
			Scratch   []string `toml:"scratch"`
			Temporary []string `toml:"temporary"`
		} `toml:"toolchains"`
	}
	registry = ReadTOML[struct {
		Modes []struct {
			Name     string `toml:"name"`
			Offline  bool   `toml:"offline"`
			ReadOnly bool   `toml:"read-only"`
		} `toml:"modes"`
		Toolchains map[string]struct {
			Scratch   []string `toml:"scratch"`
			Temporary []string `toml:"temporary"`
		} `toml:"toolchains"`
	}](t, RepoPath(t, "scaffold", "templates", "registry.toml"))

	foundMode := false
	var offline, readOnly bool
	for _, rule := range registry.Modes {
		if rule.Name == mode {
			foundMode = true
			offline = rule.Offline
			readOnly = rule.ReadOnly
			break
		}
	}
	if !foundMode {
		t.Fatalf("unknown test mode %q in registry.toml", mode)
	}
	def, ok := registry.Toolchains[toolchain]
	if !ok {
		t.Fatalf("unknown toolchain %q in registry.toml", toolchain)
	}
	confine := []string{HostEngineWrapper(t), "confine"}
	if offline {
		confine = append(confine, "--network", "off")
	}
	if readOnly {
		confine = append(confine, "--read-only")
		for _, p := range writable {
			confine = append(confine, "--writable", p)
		}
		bash := RequireBash(t)
		for _, word := range def.Scratch {
			res := RunCmd(t, CmdOptions{Dir: root, FullEnv: MergeEnv(env)}, bash, "-euo", "pipefail", "-c", fmt.Sprintf(`printf "%%s" "%s"`, word))
			if res.Stdout != "" {
				confine = append(confine, "--writable", res.Stdout)
			}
		}
		for _, variable := range def.Temporary {
			confine = append(confine, "--temporary", variable)
		}
	}
	return append(confine, "--")
}

// LaneOptions configures PlannedLanes and RunLaneAction.
type LaneOptions struct {
	Act       bool
	Trigger   string
	Base      string
	Workspace string
}

var semverLineRe = regexp.MustCompile(`^v((0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?)$`)

// PlannedLanes returns the lanes planned by the pinned engine in root for opts.
func PlannedLanes(t testing.TB, root string, env map[string]string, opts LaneOptions) ([]map[string]any, CmdResult) {
	t.Helper()
	trigger := opts.Trigger
	if trigger == "" {
		trigger = "candidate"
	}
	packages := filepath.Join(root, "third_party", "keroack", "infra", "provision", "packages.sh")
	actVal := ""
	if opts.Act {
		actVal = "true"
	}
	execEnv := MergeEnv(env, map[string]string{"ACT": actVal})
	executed := TryBash(t, CmdOptions{Dir: root, Env: execEnv}, packages, "project", "execution")
	if executed.ExitCode != 0 {
		return nil, executed
	}
	execution := strings.TrimSpace(executed.Stdout)
	args := []string{"project", "plan", "--root", root, "--execution", execution, "--trigger", trigger}
	if lane := env["KEROACK_LANE"]; lane != "" {
		args = append(args, "--lane", lane)
	} else if opts.Base != "" {
		args = append(args, "--base", opts.Base)
	}
	planned := TryBash(t, CmdOptions{Dir: root, Env: execEnv}, packages, args...)
	if planned.ExitCode != 0 {
		return nil, planned
	}
	var doc struct {
		Lanes []map[string]any `json:"lanes"`
	}
	if err := json.Unmarshal([]byte(planned.Stdout), &doc); err != nil {
		t.Fatalf("decode planned lanes json: %v\nstdout: %s", err, planned.Stdout)
	}
	return doc.Lanes, planned
}

// RunLaneAction executes one planned lane natively through the pinned engine
// (plan, sync, collect, select, confine, commands, tests, check-run, impact merge),
// matching conftest.run_lane_action.
func RunLaneAction(t testing.TB, root string, env map[string]string, lane string, opts LaneOptions) CmdResult {
	t.Helper()
	lanes, planned := PlannedLanes(t, root, env, opts)
	var entry map[string]any
	for _, each := range lanes {
		if strVal(each["id"]) == lane {
			entry = each
			break
		}
	}
	if entry == nil {
		t.Fatalf("lane %q not found in planned lanes:\nstdout:\n%s\nstderr:\n%s", lane, planned.Stdout, planned.Stderr)
	}
	packages := filepath.Join(root, "third_party", "keroack", "infra", "provision", "packages.sh")
	entryPath := strVal(entry["path"])
	laneDir := filepath.Join(root, filepath.FromSlash(entryPath))
	keroackRoot, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("abs %s: %v", root, err)
	}
	if resolved, err := filepath.EvalSymlinks(keroackRoot); err == nil {
		keroackRoot = resolved
	}
	entryEnv := stringMap(entry["env"])
	reportRel := entryEnv["KEROACK_REPORT"]
	if reportRel != "" {
		for _, suffix := range []string{"", ".raw"} {
			_ = os.Remove(filepath.Join(laneDir, filepath.FromSlash(reportRel+suffix)))
		}
	}
	actVal := ""
	if opts.Act {
		actVal = "true"
	}
	workspace := opts.Workspace
	if workspace == "" {
		workspace = root
	}
	runEnv := MergeEnv(env, map[string]string{
		"ACT":                  actVal,
		"RUNNER_TEMP":          filepath.Dir(root),
		"GITHUB_WORKSPACE":     workspace,
		"KEROACK_RELEASE":      "",
		"KEROACK_VERSION":      "",
		"KEROACK_BUILD_NUMBER": "",
	}, entryEnv)

	versionPath := filepath.Join(laneDir, "version.txt")
	if _, err := os.Stat(versionPath); err != nil {
		versionPath = filepath.Join(root, "version.txt")
	}
	if info, err := os.Stat(versionPath); err == nil && !info.IsDir() {
		line := strings.TrimSuffix(ReadText(t, versionPath), "\n")
		m := semverLineRe.FindStringSubmatch(line)
		if m == nil {
			return CmdResult{
				ExitCode: 1,
				Stderr:   "error: version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line\n",
			}
		}
		release := m[1]
		oid := strings.TrimSpace(Git(t, root, "rev-parse", "--short", "HEAD").Stdout)
		if strings.TrimSpace(Git(t, root, "status", "--porcelain").Stdout) != "" {
			oid += ".dirty"
		}
		count := strings.TrimSpace(Git(t, root, "rev-list", "--count", "HEAD").Stdout)
		runEnv["KEROACK_RELEASE"] = release
		runEnv["KEROACK_VERSION"] = release + "+" + oid
		runEnv["KEROACK_BUILD_NUMBER"] = count
	}
	runEnv["SOURCE_DATE_EPOCH"] = strings.TrimSpace(Git(t, root, "log", "-1", "--format=%ct").Stdout)
	runEnv["KEROACK_ROOT"] = keroackRoot

	var stdout, stderr strings.Builder
	bash := RequireBash(t)
	syncCmds := stringSlice(entry["sync"])
	for _, command := range syncCmds {
		fmt.Fprintf(&stderr, "lane: %s\n", command)
		res := TryCmd(t, CmdOptions{Dir: laneDir, Env: runEnv}, bash, "-euo", "pipefail", "-c", command)
		stdout.WriteString(res.Stdout)
		stderr.WriteString(res.Stderr)
		if res.ExitCode != 0 {
			return CmdResult{Args: res.Args, ExitCode: res.ExitCode, Stdout: stdout.String(), Stderr: stderr.String(), Err: res.Err}
		}
	}

	if reportRel != "" {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(laneDir, filepath.FromSlash(reportRel))), 0o755); err != nil {
			t.Fatalf("mkdir report dir: %v", err)
		}
	}
	confineCfg, _ := entry["confine"].(map[string]any)
	var confineArgs []string
	if boolVal(confineCfg["read_only"]) {
		confineArgs = append(confineArgs, "--read-only")
		if reportRel != "" {
			confineArgs = append(confineArgs, "--writable", filepath.Dir(filepath.Join(laneDir, filepath.FromSlash(reportRel))))
		}
		for _, word := range stringSlice(confineCfg["writable"]) {
			resolved := RunCmd(t, CmdOptions{Dir: laneDir, Env: runEnv}, bash, "-euo", "pipefail", "-c", fmt.Sprintf(`printf "%%s" "%s"`, word)).Stdout
			if resolved != "" {
				confineArgs = append(confineArgs, "--writable", resolved)
			}
		}
		for _, variable := range stringSlice(confineCfg["temporary"]) {
			confineArgs = append(confineArgs, "--temporary", variable)
		}
	}
	if boolVal(confineCfg["offline"]) {
		confineArgs = append(confineArgs, "--network", "off")
	}

	var execFlag []string
	if ex := strVal(entry["execution"]); ex != "" {
		execFlag = []string{"--execution", ex}
	}
	collectArgs := append([]string{"project", "collect", "--root", keroackRoot, "--lane", strVal(entry["id"]), "--trigger", strVal(entry["trigger"])}, execFlag...)
	collected := TryBash(t, CmdOptions{Dir: laneDir, Env: runEnv}, packages, collectArgs...)
	if collected.ExitCode != 0 {
		return CmdResult{
			Args:     collected.Args,
			ExitCode: collected.ExitCode,
			Stdout:   stdout.String() + collected.Stdout,
			Stderr:   stderr.String() + collected.Stderr,
			Err:      collected.Err,
		}
	}
	testsCmds := stringSlice(entry["tests"])
	if strings.TrimSpace(collected.Stdout) != "" {
		collectEnv := MergeEnv(runEnv)
		delete(collectEnv, "KEROACK_REPORT")
		for line := range strings.SplitSeq(collected.Stdout, "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				collectEnv[k] = v
			}
		}
		collectConfine := slices.Clone(confineArgs)
		if len(collectConfine) > 0 && collectConfine[0] == "--read-only" {
			collectEnv["KEROACK_READ_ONLY"] = "1"
			collectConfine = append(collectConfine, "--writable", collectEnv["KEROACK_IMPACT_COLLECTION_RECORD"])
		}
		var prefix []string
		if len(collectConfine) > 0 {
			prefix = append([]string{bash, packages, "confine"}, collectConfine...)
			prefix = append(prefix, "--")
		} else {
			prefix = []string{bash, "-euo", "pipefail", "-c", `status=0; "$@" || status=$?; exit "$status"`, "bash"}
		}
		for _, testCmd := range testsCmds {
			argv := append(slices.Clone(prefix), bash, "-euo", "pipefail", "-c", strings.ReplaceAll(testCmd, "{selected}", ""))
			res := TryCmd(t, CmdOptions{Dir: laneDir, Env: collectEnv}, argv[0], argv[1:]...)
			stdout.WriteString(res.Stdout)
			stderr.WriteString(res.Stderr)
		}
	}

	selectArgs := append([]string{"project", "select", "--root", keroackRoot, "--lane", strVal(entry["id"]), "--trigger", strVal(entry["trigger"]), "--base", strVal(entry["base"])}, execFlag...)
	selectedProc := TryBash(t, CmdOptions{Dir: laneDir, Env: runEnv}, packages, selectArgs...)
	stderr.WriteString(selectedProc.Stderr)
	if selectedProc.ExitCode != 0 && selectedProc.ExitCode != 3 {
		return CmdResult{
			Args:     selectedProc.Args,
			ExitCode: selectedProc.ExitCode,
			Stdout:   stdout.String() + selectedProc.Stdout,
			Stderr:   stderr.String(),
			Err:      selectedProc.Err,
		}
	}
	runTests := selectedProc.ExitCode == 0
	selOut := ParseGitHubLines(selectedProc.Stdout)
	hooks := selOut["hooks"]
	selected := selOut["selected"]
	record := selOut["record"]
	contextVal := selOut["context"]

	allCmds := stringSlice(entry["commands"])
	for _, command := range allCmds[min(len(syncCmds), len(allCmds)):] {
		cmd := strings.ReplaceAll(command, "{hooks}", hooks)
		fmt.Fprintf(&stderr, "lane: %s\n", cmd)
		res := TryCmd(t, CmdOptions{Dir: laneDir, Env: runEnv}, bash, "-euo", "pipefail", "-c", cmd)
		stdout.WriteString(res.Stdout)
		stderr.WriteString(res.Stderr)
		if res.ExitCode != 0 {
			return CmdResult{Args: res.Args, ExitCode: res.ExitCode, Stdout: stdout.String(), Stderr: stderr.String(), Err: res.Err}
		}
	}

	if len(testsCmds) > 0 {
		testEnv := MergeEnv(runEnv, map[string]string{"KEROACK_IMPACT_CONTEXT": contextVal})
		testConfine := slices.Clone(confineArgs)
		if len(testConfine) > 0 && testConfine[0] == "--read-only" {
			testEnv["KEROACK_READ_ONLY"] = "1"
			if record != "" {
				testConfine = append(testConfine, "--writable", record)
			}
		}
		if record != "" {
			if err := os.MkdirAll(record, 0o755); err != nil {
				t.Fatalf("mkdir impact record %s: %v", record, err)
			}
			testEnv["KEROACK_IMPACT_RECORD"] = record
			testEnv["KEROACK_IMPACT_ROOT"] = keroackRoot
			testEnv["KEROACK_IMPACT_COMPONENT"] = strVal(entry["component"])
			testEnv["KEROACK_IMPACT_MODE"] = strVal(entry["mode"])
		} else {
			delete(testEnv, "KEROACK_IMPACT_RECORD")
		}
		confineReportPath := filepath.Join(filepath.Dir(root), "confine.report")
		_ = os.Remove(confineReportPath)
		var testPrefix []string
		if len(testConfine) > 0 {
			testPrefix = append([]string{"env", "KEROACK_CONFINE_REPORT=" + confineReportPath, bash, packages, "confine"}, testConfine...)
			testPrefix = append(testPrefix, "--")
		} else {
			testPrefix = []string{bash, "-euo", "pipefail", "-c", `status=0; "$@" || status=$?; exit "$status"`, "bash"}
		}
		status := 0
		var exits []int
		noTestsExit := intVal(entry["no_tests_exit"])
		if runTests {
			for index, testCmd := range testsCmds {
				cmd := strings.ReplaceAll(testCmd, "{selected}", selected)
				fmt.Fprintf(&stderr, "lane: %s\n", cmd)
				argv := append(slices.Clone(testPrefix), bash, "-euo", "pipefail", "-c", cmd)
				res := TryCmd(t, CmdOptions{Dir: laneDir, Env: MergeEnv(testEnv, map[string]string{"KEROACK_IMPACT_COMMAND": strconv.Itoa(index)})}, argv[0], argv[1:]...)
				stdout.WriteString(res.Stdout)
				stderr.WriteString(res.Stderr)
				status = res.ExitCode
				exits = append(exits, status)
				if status != 0 && status != noTestsExit {
					break
				}
			}
		}
		proofStatus := 0
		if proof := strVal(entry["mode_check"]); proof != "" {
			argv := append(slices.Clone(testPrefix), bash, "-euo", "pipefail", "-c", proof)
			res := TryCmd(t, CmdOptions{Dir: laneDir, Env: testEnv}, argv[0], argv[1:]...)
			stdout.WriteString(res.Stdout)
			stderr.WriteString(res.Stderr)
			proofStatus = res.ExitCode
		}
		if reportRel != "" {
			reportPath := filepath.Join(laneDir, filepath.FromSlash(reportRel))
			rawPath := filepath.Join(laneDir, filepath.FromSlash(reportRel+".raw"))
			if info, err := os.Stat(rawPath); err == nil && !info.IsDir() {
				resolvedLaneDir := PosixPath(laneDir) + "/"
				filtered := RunCmd(t, CmdOptions{Dir: laneDir, Env: testEnv}, "jq", "-nR", "--arg", "checkout", resolvedLaneDir, strVal(entry["report"]), rawPath)
				WriteText(t, reportPath, filtered.Stdout)
				_ = os.Remove(rawPath)
			}
			if info, err := os.Stat(reportPath); err == nil && !info.IsDir() {
				doc := ReadJSONMap(t, reportPath)
				if entryPath != "." {
					partPrefix := entryPath + "/"
					if items, ok := doc["tests"].([]any); ok {
						for _, rawItem := range items {
							if item, ok := rawItem.(map[string]any); ok {
								item["id"] = partPrefix + strVal(item["id"])
							}
						}
					}
					if flaky, ok := doc["flaky"].([]any); ok {
						for i, rawItem := range flaky {
							flaky[i] = partPrefix + strVal(rawItem)
						}
					}
				}
				doc["test_exits"] = exits
				if cInfo, err := os.Stat(confineReportPath); err == nil && cInfo.Size() > 0 {
					doc["confine"] = ReadJSON[any](t, confineReportPath)
				} else {
					delete(doc, "confine")
				}
				_ = os.Remove(confineReportPath)
				WriteJSON(t, reportPath, doc)
			}
		}
		if status == noTestsExit {
			status = 0
		}
		if status == 0 && runTests && selected == "" {
			checkArgs := append([]string{"project", "check-run", "--root", keroackRoot, "--lane", strVal(entry["id"])}, execFlag...)
			checked := TryBash(t, CmdOptions{Dir: laneDir, Env: testEnv}, packages, checkArgs...)
			stdout.WriteString(checked.Stdout)
			stderr.WriteString(checked.Stderr)
			status = checked.ExitCode
		}
		if status == 0 {
			status = proofStatus
		}
		blocking := true
		if b, ok := entry["blocking"].(bool); ok {
			blocking = b
		}
		if status != 0 && blocking {
			return CmdResult{ExitCode: status, Stdout: stdout.String(), Stderr: stderr.String()}
		}
	}

	if record != "" {
		merged := TryBash(t, CmdOptions{Dir: root, Env: runEnv}, packages,
			"project", "impact", "--root", keroackRoot,
			"--trigger", strVal(entry["trigger"]),
			"--merge", filepath.Dir(filepath.Dir(record)))
		if merged.ExitCode == 0 {
			fmt.Fprintf(&stderr, "impact %s\n", strings.TrimSpace(merged.Stdout))
		} else {
			reason := strings.ReplaceAll(merged.Stderr, "\n", " ")
			if len(reason) > 300 {
				reason = reason[:300]
			}
			fmt.Fprintf(&stderr, "map not recorded (%s)\n", reason)
		}
	}
	return CmdResult{ExitCode: 0, Stdout: stdout.String(), Stderr: stderr.String()}
}

// CacheDecoderArtifact returns the layer-cache-decoder executable path from
// KEROACK_TEST_CACHE_DECODER or the repository's bundled Linux amd64 binary.
func CacheDecoderArtifact(t testing.TB) string {
	t.Helper()
	if configured := os.Getenv("KEROACK_TEST_CACHE_DECODER"); configured != "" {
		return configured
	}
	return RepoPath(t, ".github", "actions", "images", "bin", "layer-cache-decoder-linux-amd64")
}

// CacheDecoderOptions returns `--cache-decoder <bash-physical-path>` flags when
// artifact (or KEROACK_TEST_CACHE_DECODER) is configured.
func CacheDecoderOptions(t testing.TB, artifact string) []string {
	t.Helper()
	if artifact == "" {
		artifact = os.Getenv("KEROACK_TEST_CACHE_DECODER")
		if artifact == "" {
			return nil
		}
	}
	parent := strings.TrimRight(BashPwd(t, filepath.Dir(artifact)), "/")
	return []string{"--cache-decoder", parent + "/" + filepath.Base(artifact)}
}

// ThinImageTools copies tools/cmd/images, tools/internal/images, and
// tools/internal/lib into a temporary checkout with no Action-bundled binary.
func ThinImageTools(t testing.TB) string {
	t.Helper()
	infra := filepath.Join(t.TempDir(), "infra")
	for _, dir := range []string{"tools/cmd/images", "tools/internal/images", "tools/internal/lib"} {
		CopyTree(t, RepoPath(t, filepath.FromSlash(dir)), filepath.Join(infra, filepath.FromSlash(dir)))
	}
	return infra
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func intVal(v any) int {
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return 0
	}
}

func stringSlice(v any) []string {
	items, ok := v.([]any)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, strVal(item))
	}
	return out
}

func stringMap(v any) map[string]string {
	raw, ok := v.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(raw))
	for k, val := range raw {
		out[k] = strVal(val)
	}
	return out
}
