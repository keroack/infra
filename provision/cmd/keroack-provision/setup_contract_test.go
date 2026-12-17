package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
)

const (
	setupConComponent  = "\n[components.server]\npath = \"server\"\n"
	setupConGitmodules = "[submodule \"keroack/infra\"]\n\tpath = third_party/keroack/infra\n" +
		"\turl = https://github.com/keroack/infra.git\n"
	setupConRecordCall = "printf \"%s\\t%s\" \"${0##*/}\" \"$PWD\" >> \"$SETUP_LOG\"\n" +
		"printf \"\\t%s\" \"$@\" >> \"$SETUP_LOG\"\n" +
		"printf \"\\n\" >> \"$SETUP_LOG\"\n" +
		"if [[ \"${SETUP_FAIL_AT:-0}\" -eq \"$(wc -l < \"$SETUP_LOG\")\" ]]; then exit 43; fi\n"
)

var setupConEnvrcNativeGap = []byte(
	"# Native gap: direnv needs a sourceable bridge to the engine's environment " +
		"and watch records.\n",
)

type setupConRegistryDoc struct {
	Shared  []string `toml:"shared"`
	Project struct {
		Layers []string `toml:"layers"`
		Stubs  []string `toml:"stubs"`
		Links  []string `toml:"links"`
		Images struct {
			Layers []string `toml:"layers"`
			Stubs  []string `toml:"stubs"`
			Links  []string `toml:"links"`
		} `toml:"images"`
	} `toml:"project"`
	Toolchains struct {
		Go struct {
			Layers []string `toml:"layers"`
		} `toml:"go"`
		Python struct {
			Layers  []string `toml:"layers"`
			Stubs   []string `toml:"stubs"`
			Links   []string `toml:"links"`
			Package struct {
				Layers []string `toml:"layers"`
				Stubs  []string `toml:"stubs"`
				Links  []string `toml:"links"`
			} `toml:"package"`
			Images struct {
				Layers []string `toml:"layers"`
				Stubs  []string `toml:"stubs"`
				Links  []string `toml:"links"`
			} `toml:"images"`
		} `toml:"python"`
		Rust struct {
			Shared map[string]string `toml:"shared"`
		} `toml:"rust"`
	} `toml:"toolchains"`
	Links map[string]struct {
		Rules  []string `toml:"rules"`
		Skills []string `toml:"skills"`
	} `toml:"links"`
}

type setupConRegistry struct {
	doc             setupConRegistryDoc
	layers          []string
	stubs           []string
	links           []string
	componentShared map[string]string
	shared          []string
	infraSources    []string
}

func setupConLoadRegistry(t testing.TB) *setupConRegistry {
	t.Helper()
	repoRoot := infratest.RepoRoot(t)
	doc := infratest.ReadTOML[setupConRegistryDoc](t, filepath.Join(repoRoot, "scaffold", "templates", "registry.toml"))

	reg := &setupConRegistry{
		doc: doc,
		layers: slices.Concat(
			doc.Project.Layers,
			doc.Toolchains.Python.Layers,
			doc.Toolchains.Python.Package.Layers,
			doc.Toolchains.Python.Images.Layers,
			doc.Project.Images.Layers,
		),
		stubs: slices.Concat(
			doc.Project.Stubs,
			doc.Toolchains.Python.Stubs,
			doc.Toolchains.Python.Package.Stubs,
			doc.Toolchains.Python.Images.Stubs,
			doc.Project.Images.Stubs,
		),
		links: slices.Concat(
			doc.Project.Links,
			doc.Toolchains.Python.Links,
			doc.Toolchains.Python.Package.Links,
			doc.Toolchains.Python.Images.Links,
			doc.Project.Images.Links,
		),
		componentShared: doc.Toolchains.Rust.Shared,
	}

	compKeys := make([]string, 0, len(reg.componentShared))
	for k := range reg.componentShared {
		compKeys = append(compKeys, k)
	}
	slices.Sort(compKeys)

	for _, p := range doc.Shared {
		if p != ".pre-commit-config.yaml" {
			reg.shared = append(reg.shared, p)
		}
	}
	reg.shared = append(reg.shared, compKeys...)

	sources := []string{
		"tools/cmd/project/setup.sh",
		"scaffold/templates/registry.toml",
	}
	dirs := make([]string, 0, len(reg.layers)+2)
	for _, layer := range reg.layers {
		dirs = append(dirs, "scaffold/templates/"+layer)
	}
	dirs = append(dirs, "scaffold/agents", "scaffold/pre-commit")
	for _, dir := range dirs {
		var found []string
		fullDir := filepath.Join(repoRoot, filepath.FromSlash(dir))
		err := filepath.WalkDir(fullDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				rel, err := filepath.Rel(repoRoot, path)
				if err != nil {
					return err
				}
				found = append(found, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", fullDir, err)
		}
		slices.Sort(found)
		sources = append(sources, found...)
	}
	for _, rel := range compKeys {
		sources = append(sources, reg.template(t, rel))
	}
	for _, linkSet := range reg.links {
		entry := doc.Links[linkSet]
		for _, rule := range entry.Rules {
			for _, provider := range []string{".agents", ".claude", ".qwen"} {
				sources = append(sources, fmt.Sprintf("%s/rules/%s.md", provider, rule))
			}
		}
	}
	for _, linkSet := range reg.links {
		entry := doc.Links[linkSet]
		for _, skill := range entry.Skills {
			matches, err := filepath.Glob(filepath.Join(repoRoot, "scaffold", "skills", "*", skill, "SKILL.md"))
			if err != nil || len(matches) != 1 {
				t.Fatalf("resolve scaffold skill %q: matches=%v err=%v", skill, matches, err)
			}
			rel, err := filepath.Rel(repoRoot, matches[0])
			if err != nil {
				t.Fatalf("rel %s: %v", matches[0], err)
			}
			sources = append(sources, filepath.ToSlash(rel))
		}
	}
	reg.infraSources = sources
	return reg
}

func (r *setupConRegistry) template(t testing.TB, relative string) string {
	t.Helper()
	if tmpl, ok := r.componentShared[relative]; ok {
		return "scaffold/templates/" + tmpl
	}
	repoRoot := infratest.RepoRoot(t)
	for i := len(r.layers) - 1; i >= 0; i-- {
		source := fmt.Sprintf("scaffold/templates/%s/%s", r.layers[i], relative)
		info, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(source)))
		if err == nil && info.Mode().IsRegular() {
			return source
		}
	}
	t.Fatalf("no template found for %q across layers %v", relative, r.layers)
	return ""
}

func setupConInfraFixture(t testing.TB, reg *setupConRegistry, root string) string {
	t.Helper()
	repoRoot := infratest.RepoRoot(t)
	files := make(map[string]string, len(reg.infraSources)+5)
	for _, rel := range append(slices.Clone(reg.infraSources), "provision/catalog.json") {
		files[rel] = infratest.ReadText(t, filepath.Join(repoRoot, filepath.FromSlash(rel)))
	}
	enginePosix := infratest.PosixPath(infratest.HostEngine(t))
	files["provision/packages.sh"] = "#!/bin/bash\n" +
		"if [[ \"$1\" == project && ! ( \"$2\" == artifacts && \"${SETUP_FAKE_ARTIFACTS:-}\" == 1 ) ]]; then\n" +
		"  infra=\"$(cd -- \"$(dirname -- \"${BASH_SOURCE[0]}\")/..\" && pwd -P)\"\n" +
		fmt.Sprintf("  exec %q --infra \"$infra\" \"$@\"\n", enginePosix) +
		"fi\n" +
		setupConRecordCall +
		"if [[ \"$1 $2\" == \"env --format\" && -n \"${SETUP_PYTHON:-}\" ]]; then\n" +
		"  printf \"export UV_PYTHON=%q\\n\" \"$SETUP_PYTHON\"\n" +
		"fi\n" +
		"if [[ \"$1\" == verify ]]; then exit \"${VERIFY_STATUS:-0}\"; fi\n" +
		"if [[ \"$1 $2\" == \"act doctor\" ]]; then echo \"offline: ok the runner image\"; fi\n" +
		"if [[ \"$1 $2 $3\" == \"act config --root\" ]]; then\n" +
		"  git -C \"$4\" config alias.act '!bash third_party/keroack/infra/fixture-act.sh'\n" +
		"fi\n" +
		"if [[ \"$1 $2 $3\" == \"config apply --check\" ]]; then\n" +
		"  if [[ -n \"${CONFIG_STALE:-}\" ]]; then echo \"config: stale $CONFIG_STALE\"; exit 1; fi\n" +
		"  echo \"config: ok the files config apply writes\"\n" +
		"fi\n" +
		"if [[ \"$1 $2\" == 'cache env' ]]; then\n" +
		"  if [[ -n \"${SETUP_CACHE_RECORDS:-}\" ]]; then cat -- \"$SETUP_CACHE_RECORDS\"\n" +
		"  else printf 'UV_CACHE_DIR\\0/cache/uv\\0GOMODCACHE\\0/cache/go-mod\\0DONE\\0\\0'; fi\n" +
		"  exit \"${SETUP_CACHE_STATUS:-0}\"\n" +
		"fi\n"
	files["install.sh"] = "#!/bin/bash\n"
	files["fixture-act.sh"] = "#!/bin/bash\n" +
		setupConRecordCall +
		"if [[ -n \"${SETUP_CACHE_OBSERVED:-}\" ]]; then\n" +
		"  printf \"%s\\0\" \"${UV_CACHE_DIR-unset}\" \"${literal_1-unset}\" \"${WATCH_FILE-unset}\" > \"$SETUP_CACHE_OBSERVED\"\n" +
		"fi\n"
	files["tools/cmd/project/install-git-hooks.py"] = "fixture\n"

	infra := filepath.Join(root, "third_party", "keroack", "infra")
	upstream := filepath.Join(filepath.Dir(root), filepath.Base(root)+"-infra-upstream")
	infratest.InitGitRepo(t, upstream, files)
	for _, rel := range reg.infraSources {
		srcInfo, err := os.Stat(filepath.Join(repoRoot, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("stat %s: %v", rel, err)
		}
		if err := os.Chmod(filepath.Join(upstream, filepath.FromSlash(rel)), srcInfo.Mode().Perm()); err != nil {
			t.Fatalf("chmod %s: %v", rel, err)
		}
	}
	for _, script := range []string{"tools/cmd/project/setup.sh", "provision/packages.sh", "install.sh"} {
		if err := os.Chmod(filepath.Join(upstream, filepath.FromSlash(script)), 0o755); err != nil {
			t.Fatalf("chmod +x %s: %v", script, err)
		}
	}
	infratest.Git(t, upstream, "add", "-A")
	infratest.Git(t, upstream, "commit", "-qm", "modes", "--allow-empty")
	infratest.Git(
		t,
		root,
		"-c",
		"protocol.file.allow=always",
		"submodule",
		"add",
		"-q",
		"--name",
		"keroack/infra",
		"--",
		infratest.PosixPath(upstream),
		"third_party/keroack/infra",
	)
	return strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout)
}

func setupConRender(t testing.TB, reg *setupConRegistry, relative, root string) string {
	t.Helper()
	switch relative {
	case "AGENTS.md":
		return infratest.RunEngine(t, nil, "", "project", "agents", "--root", root).Stdout
	case ".pre-commit-config.yaml":
		return infratest.RunEngine(t, nil, "", "project", "pre-commit", "--root", root).Stdout
	default:
		text := infratest.ReadText(t, filepath.Join(infratest.RepoRoot(t), filepath.FromSlash(reg.template(t, relative))))
		text = strings.ReplaceAll(text, "__ARC_RUNNER__", "ubuntu-24.04-2c-3g")
		if !strings.Contains(text, "__INFRA_COMMIT__") {
			return text
		}
		// The images stub names its Infra pin, which refresh renders as the recorded gitlink.
		pin := strings.TrimSpace(infratest.Git(t, root, "rev-parse", ":third_party/keroack/infra").Stdout)
		return strings.ReplaceAll(text, "__INFRA_COMMIT__", pin)
	}
}

func setupConConsumer(
	t testing.TB,
	reg *setupConRegistry,
	tmpDir string,
	adopted bool,
) (root, pin string, env map[string]string) {
	t.Helper()
	root = filepath.Join(tmpDir, "consumer with spaces")
	files := map[string]string{
		"tracked.txt":       "fixture\n",
		"server/Cargo.toml": "fixture\n",
		".keroack/images.json": `{"schema": 1, "bake_file": "docker-bake.json", "images": {"service": ` +
			`{"repository": "registry.example.invalid/demo", "build_paths": ["Dockerfile"]}}}` + "\n",
	}
	for k, v := range infratest.StartedFiles(t, "python-service", "", "") {
		files[k] = v
	}
	infratest.InitGitRepo(t, root, files)
	pin = setupConInfraFixture(t, reg, root)
	infratest.WriteText(
		t,
		filepath.Join(root, ".keroack", "project.toml"),
		"[project]\nschema = 1\nid = \"example\"\nname = \"example\"\n"+setupConComponent,
	)
	infratest.WriteText(t, filepath.Join(root, ".gitmodules"), setupConGitmodules)
	infratest.RunEngineOpts(t, infratest.CmdOptions{Timeout: 60 * time.Second}, "project", "refresh", "--root", root)
	if !adopted {
		for _, rel := range slices.Concat(reg.stubs, reg.shared) {
			infratest.WriteText(t, filepath.Join(root, filepath.FromSlash(rel)), fmt.Sprintf("# old %s\n", rel))
		}
	}
	infratest.Git(t, root, "add", "-A", ":!third_party/keroack/infra")
	infratest.Git(t, root, "commit", "-qm", "consumer")
	env = infratest.BaseEnv(t)
	env["SETUP_LOG"] = infratest.PosixPath(filepath.Join(tmpDir, "setup.log"))
	return root, pin, env
}

type setupConRunOpts struct {
	Shared bool
	Cwd    string
}

func setupConRun(
	t testing.TB,
	root string,
	env map[string]string,
	opts setupConRunOpts,
	arguments ...string,
) infratest.CmdResult {
	t.Helper()
	bash := infratest.RequireBash(t)
	var args []string
	if opts.Shared {
		runner := filepath.Join(root, "third_party", "keroack", "infra", "tools", "cmd", "project", "setup.sh")
		args = append(args, infratest.PosixPath(runner), infratest.PosixPath(root))
	} else {
		args = append(args, infratest.PosixPath(filepath.Join(root, "setup.sh")))
	}
	args = append(args, arguments...)
	cwd := opts.Cwd
	if cwd == "" {
		cwd = root
	}
	return infratest.TryCmd(
		t,
		infratest.CmdOptions{Dir: cwd, FullEnv: env, Timeout: 60 * time.Second},
		bash,
		args...,
	)
}

func setupConSplitLines(text string) []string {
	if text == "" {
		return []string{}
	}
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func setupConLog(t testing.TB, tmpDir string) []string {
	t.Helper()
	path := filepath.Join(tmpDir, "setup.log")
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []string{}
	}
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return setupConSplitLines(string(data))
}

func setupConReadBytes(t testing.TB, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read bytes %s: %v", path, err)
	}
	return data
}

func setupConAssertSameSet(t testing.TB, label string, got, want []string) {
	t.Helper()
	g := slices.Clone(got)
	w := slices.Clone(want)
	slices.Sort(g)
	g = slices.Compact(g)
	slices.Sort(w)
	w = slices.Compact(w)
	if !slices.Equal(g, w) {
		t.Fatalf("%s set mismatch:\ngot:  %q\nwant: %q", label, g, w)
	}
}

func setupConWarmConsumer(
	t testing.TB,
	reg *setupConRegistry,
	tmpDir string,
) (root string, env map[string]string, calls []string) {
	t.Helper()
	root, _, env = setupConConsumer(t, reg, tmpDir, true)
	infratest.WriteText(t, filepath.Join(root, "pyproject.toml"), "# dependencies are fake\n")
	infratest.WriteText(t, filepath.Join(root, "uv.lock"), "version = 1\n")

	tools := filepath.Join(tmpDir, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	for _, tool := range []string{"uv", "cargo", "python"} {
		infratest.WriteExecutable(t, filepath.Join(tools, tool), "#!/bin/bash\n"+setupConRecordCall)
	}
	for _, key := range []string{"UV_CACHE_DIR", "literal_1", "WATCH_FILE"} {
		delete(env, key)
	}
	env["PATH"] = tools + string(os.PathListSeparator) + env["PATH"]
	env["SETUP_PYTHON"] = infratest.PosixPath(filepath.Join(tools, "python"))
	env["SETUP_FAKE_ARTIFACTS"] = "1"

	planRes := infratest.RunEngineOpts(
		t,
		infratest.CmdOptions{Timeout: 60 * time.Second},
		"--infra",
		filepath.Join(root, "third_party", "keroack", "infra"),
		"project",
		"plan",
		"--root",
		root,
		"--execution",
		"host",
	)
	var plan struct {
		Development struct {
			Capabilities []string `json:"capabilities"`
		} `json:"development"`
		Sync []string `json:"sync"`
		Warm []struct {
			Path string `json:"path"`
			Run  string `json:"run"`
		} `json:"warm"`
	}
	if err := json.Unmarshal([]byte(planRes.Stdout), &plan); err != nil {
		t.Fatalf("unmarshal plan: %v\nstdout:\n%s", err, planRes.Stdout)
	}
	if len(plan.Warm) != 2 ||
		plan.Warm[0].Path != "." || plan.Warm[0].Run != "uv run --locked pre-commit install-hooks" ||
		plan.Warm[1].Path != "server" || plan.Warm[1].Run != "cargo fetch --locked" {
		t.Fatalf("unexpected warm plan: %+v", plan.Warm)
	}

	outside := infratest.BashPwd(t, tmpDir)
	cwd := infratest.BashPwd(t, root)

	installCall := []string{"packages.sh", outside, "install"}
	for _, capName := range plan.Development.Capabilities {
		installCall = append(installCall, "--capability", capName)
	}
	installCall = append(installCall, "--elevation", "never")

	rawCalls := [][]string{
		installCall,
		{"packages.sh", outside, "env", "--format", "sh"},
		{"packages.sh", outside, "cache", "env", "--format", "nul"},
	}
	for _, cmd := range plan.Sync {
		fields := strings.Fields(cmd)
		row := append([]string{fields[0], cwd}, fields[1:]...)
		rawCalls = append(rawCalls, row)
	}
	rawCalls = append(rawCalls,
		[]string{
			"uv",
			outside,
			"run",
			"--directory",
			cwd,
			"--locked",
			"python",
			cwd + "/third_party/keroack/infra/tools/cmd/project/install-git-hooks.py",
			cwd,
			infratest.BashPwd(t, filepath.Join(root, "third_party", "keroack", "infra")),
		},
		[]string{"packages.sh", outside, "act", "config", "--write"},
		[]string{"packages.sh", outside, "act", "config", "--root", cwd, "--write"},
		[]string{"packages.sh", outside, "config", "apply"},
		[]string{"packages.sh", outside, "cache", "env", "--format", "nul"},
		[]string{"packages.sh", outside, "project", "artifacts", "--root", cwd},
	)
	for _, step := range plan.Warm {
		fields := strings.Fields(step.Run)
		row := append([]string{fields[0], infratest.BashPwd(t, filepath.Join(root, filepath.FromSlash(step.Path)))}, fields[1:]...)
		rawCalls = append(rawCalls, row)
	}
	rawCalls = append(rawCalls,
		[]string{"packages.sh", cwd, "act", "config", "--root", ".", "--write"},
		[]string{"fixture-act.sh", cwd, "--json", "workflow_dispatch", "-W", ".github/workflows/quality.yaml"},
	)

	calls = make([]string, len(rawCalls))
	for i, row := range rawCalls {
		calls[i] = strings.Join(row, "\t")
	}
	return root, env, calls
}

func setupConInfraRoot(t testing.TB, reg *setupConRegistry, tmpDir string) (root string, env map[string]string) {
	t.Helper()
	repoRoot := infratest.RepoRoot(t)
	root = filepath.Join(tmpDir, "infra with spaces")
	sources := []string{
		"setup.sh",
		"go.mod",
		".gitleaks.toml",
		"pyproject.toml",
		"tools/cmd/project/setup.sh",
		"tools/pytest/pyproject.toml",
		"tools/pytest/uv.lock",
		"provision/catalog.json",
		".keroack/project.toml",
		".keroack/agents.md",
		"scaffold/templates/registry.toml",
	}
	for _, pattern := range []string{
		filepath.Join(repoRoot, "scaffold", "pre-commit", "*.yaml"),
		filepath.Join(repoRoot, "scaffold", "agents", "*.md"),
	} {
		matches, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		for _, m := range matches {
			rel, err := filepath.Rel(repoRoot, m)
			if err != nil {
				t.Fatalf("rel %s: %v", m, err)
			}
			sources = append(sources, filepath.ToSlash(rel))
		}
	}
	// Infra's own part is Go, with tools/pytest as a Python test component.
	layers := slices.Concat(reg.doc.Project.Layers, reg.doc.Toolchains.Go.Layers, reg.doc.Toolchains.Python.Layers)
	for _, layer := range layers {
		var found []string
		layerDir := filepath.Join(repoRoot, "scaffold", "templates", filepath.FromSlash(layer))
		err := filepath.WalkDir(layerDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !d.IsDir() {
				rel, err := filepath.Rel(repoRoot, path)
				if err != nil {
					return err
				}
				found = append(found, filepath.ToSlash(rel))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", layerDir, err)
		}
		slices.Sort(found)
		sources = append(sources, found...)
	}

	files := make(map[string]string, len(sources)+6)
	for _, rel := range sources {
		files[rel] = infratest.ReadText(t, filepath.Join(repoRoot, filepath.FromSlash(rel)))
	}
	enginePosix := infratest.PosixPath(infratest.HostEngine(t))
	files["provision/packages.sh"] = "#!/bin/bash\n" +
		"if [[ \"$1\" == project ]]; then\n" +
		"  infra=\"$(cd -- \"$(dirname -- \"${BASH_SOURCE[0]}\")/..\" && pwd -P)\"\n" +
		fmt.Sprintf("  exec %q --infra \"$infra\" \"$@\"\n", enginePosix) +
		"fi\n" +
		"printf \"unexpected packages\\t%s\\n\" \"$*\" >> \"$SETUP_LOG\"\n" +
		"exit 97\n"
	files["install.sh"] = "#!/bin/bash\necho \"unexpected install\" >> \"$SETUP_LOG\"\nexit 97\n"
	files["setup.ps1"] = "# Infra's own PowerShell entry point\n"
	files[".envrc"] = "# customized root environment\nexport PROJECT_ONLY=1\n"
	files[".github/workflows/quality.yaml"] = "# Infra's own workflow\n"
	files["custom.txt"] = "unrelated root content\n"
	files["setup.sh"] += "\n# Infra's own Bash entry point\n"

	infratest.InitGitRepo(t, root, files)
	env = infratest.BaseEnv(t)
	env["SETUP_LOG"] = infratest.PosixPath(filepath.Join(tmpDir, "setup.log"))
	res := setupConRun(t, root, env, setupConRunOpts{}, "refresh")
	if res.ExitCode != 0 {
		t.Fatalf("infra root refresh failed (%d):\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, rel := range append(slices.Clone(reg.doc.Project.Stubs), "custom.txt") {
		if rel != "AGENTS.md" {
			got := infratest.ReadText(t, filepath.Join(root, filepath.FromSlash(rel)))
			if got != files[rel] {
				t.Fatalf("root file %s changed during refresh:\ngot:  %q\nwant: %q", rel, got, files[rel])
			}
		}
	}
	infratest.Git(t, root, "add", "-A")
	infratest.Git(t, root, "commit", "-qm", "managed root outputs")
	return root, env
}

func setupConReadDirBytes(t testing.TB, dir string) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			rel, err := filepath.Rel(dir, path)
			if err != nil {
				return err
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			out[filepath.ToSlash(rel)] = data
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk %s: %v", dir, err)
	}
	return out
}

func setupConEqualDirBytes(a, b map[string][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !bytes.Equal(va, vb) {
			return false
		}
	}
	return true
}

func TestHeavySetupContractWarmRunsStepsAndWorkflowInOrder(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	cases := []struct {
		name    string
		failure int
		status  int
	}{
		{name: "success", failure: 0, status: 0},
		{name: "provision", failure: 1, status: 43},
		{name: "activation", failure: 2, status: 1},
		{name: "development-cache", failure: 3, status: 1},
		{name: "sync", failure: 4, status: 43},
		{name: "hooks", failure: 5, status: 43},
		{name: "advisory-act-config", failure: 6, status: 0},
		{name: "advisory-git-act-config", failure: 7, status: 0},
		{name: "config-apply", failure: 8, status: 1},
		{name: "warm-cache", failure: 9, status: 1},
		{name: "artifacts", failure: 10, status: 43},
		{name: "root-warm", failure: 11, status: 43},
		{name: "component-warm", failure: 12, status: 43},
		{name: "workflow-configuration", failure: 13, status: 43},
		{name: "workflow", failure: 14, status: 43},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, env, calls := setupConWarmConsumer(t, reg, tmpDir)
			if tc.failure > 0 {
				env["SETUP_FAIL_AT"] = strconv.Itoa(tc.failure)
			}

			res := setupConRun(t, root, env, setupConRunOpts{Cwd: tmpDir}, "warm")
			if res.ExitCode != tc.status {
				t.Fatalf("expected exit %d, got %d\n%s%s", tc.status, res.ExitCode, res.Stdout, res.Stderr)
			}
			wantCalls := calls
			if tc.status != 0 {
				wantCalls = calls[:tc.failure]
			}
			gotCalls := setupConLog(t, tmpDir)
			if !slices.Equal(gotCalls, wantCalls) {
				t.Fatalf("setup log mismatch:\ngot:  %q\nwant: %q", gotCalls, wantCalls)
			}
			if tc.failure == 6 && !strings.Contains(res.Stderr, "warning: act's configuration was not written") {
				t.Fatalf("expected act config warning in stderr:\n%s", res.Stderr)
			}
			if tc.failure == 7 && !strings.Contains(res.Stderr, "warning: git act's configuration was not written") {
				t.Fatalf("expected git act config warning in stderr:\n%s", res.Stderr)
			}
		})
	}
}

func TestHeavySetupContractWarmConsumesCacheRecordsAsLiteralData(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	cases := []struct {
		name           string
		records        []byte
		producerStatus int
		expected       [][]byte // nil means invalid / failure expected
	}{
		{
			name: "literal-values-and-watches",
			records: []byte("UV_CACHE_DIR\x00<literal>\x00literal_1\x00<literal>\x00" +
				"WATCH_FILE\x00<literal>\x00WATCH_FILE\x00another watch\x00DONE\x00\x00"),
			producerStatus: 0,
			expected:       [][]byte{[]byte("<literal>"), []byte("<literal>"), []byte("unset")},
		},
		{
			name:           "done-only",
			records:        []byte("DONE\x00\x00"),
			producerStatus: 0,
			expected:       [][]byte{[]byte("unset"), []byte("unset"), []byte("unset")},
		},
		{
			name:           "empty-values",
			records:        []byte("UV_CACHE_DIR\x00\x00literal_1\x00\x00DONE\x00\x00"),
			producerStatus: 0,
			expected:       [][]byte{[]byte(""), []byte(""), []byte("unset")},
		},
		{name: "empty-stream", records: []byte(""), producerStatus: 0},
		{name: "missing-done", records: []byte("UV_CACHE_DIR\x00<literal>\x00"), producerStatus: 0},
		{name: "missing-value", records: []byte("UV_CACHE_DIR\x00"), producerStatus: 0},
		{name: "unterminated-value", records: []byte("UV_CACHE_DIR\x00<literal>"), producerStatus: 0},
		{name: "unterminated-key", records: []byte("DONE"), producerStatus: 0},
		{name: "truncated-done", records: []byte("DONE\x00"), producerStatus: 0},
		{name: "nonempty-done-value", records: []byte("DONE\x00nonempty\x00"), producerStatus: 0},
		{name: "trailing-record", records: []byte("DONE\x00\x00extra\x00"), producerStatus: 0},
		{name: "nonterminal-done", records: []byte("DONE\x00\x00DONE\x00\x00"), producerStatus: 0},
		{name: "invalid-name", records: []byte("BAD-NAME\x00<literal>\x00DONE\x00\x00"), producerStatus: 0},
		{name: "leading-digit", records: []byte("9BAD\x00<literal>\x00DONE\x00\x00"), producerStatus: 0},
		{name: "empty-name", records: []byte("\x00<literal>\x00DONE\x00\x00"), producerStatus: 0},
		{name: "reserved-path", records: []byte("PATH\x00<literal>\x00DONE\x00\x00"), producerStatus: 0},
		{name: "failed-producer", records: []byte("UV_CACHE_DIR\x00<literal>\x00DONE\x00\x00"), producerStatus: 17},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, env, calls := setupConWarmConsumer(t, reg, tmpDir)
			sentinels := []string{
				filepath.Join(tmpDir, "substitution"),
				filepath.Join(tmpDir, "backticks"),
				filepath.Join(tmpDir, "statement"),
			}
			literal := []byte(fmt.Sprintf(
				"  $(touch \"%s\") `touch \"%s\"`\n\"; touch \"%s\"; # $HOME ${HOME} *?[x] \\ tail\n ",
				infratest.PosixPath(sentinels[0]),
				infratest.PosixPath(sentinels[1]),
				infratest.PosixPath(sentinels[2]),
			))
			stream := filepath.Join(tmpDir, "cache.records")
			observed := filepath.Join(tmpDir, "cache.observed")
			infratest.WriteFile(t, stream, bytes.ReplaceAll(tc.records, []byte("<literal>"), literal), 0o644)

			env["SETUP_CACHE_RECORDS"] = infratest.PosixPath(stream)
			env["SETUP_CACHE_STATUS"] = strconv.Itoa(tc.producerStatus)
			env["SETUP_CACHE_OBSERVED"] = infratest.PosixPath(observed)

			res := setupConRun(t, root, env, setupConRunOpts{Cwd: tmpDir}, "warm")
			wantExit := 0
			wantCalls := calls
			if tc.expected == nil {
				wantExit = 1
				wantCalls = calls[:3]
			}
			if res.ExitCode != wantExit {
				t.Fatalf("expected exit %d, got %d\n%s%s", wantExit, res.ExitCode, res.Stdout, res.Stderr)
			}
			if got := setupConLog(t, tmpDir); !slices.Equal(got, wantCalls) {
				t.Fatalf("setup log mismatch:\ngot:  %q\nwant: %q", got, wantCalls)
			}
			for _, s := range sentinels {
				if _, err := os.Stat(s); !os.IsNotExist(err) {
					t.Fatalf("shell injection sentinel created at %s", s)
				}
			}
			if tc.expected == nil {
				if !strings.Contains(res.Stderr, "error: the cache configuration is invalid") {
					t.Fatalf("expected invalid cache configuration error in stderr:\n%s", res.Stderr)
				}
				if _, err := os.Stat(observed); !os.IsNotExist(err) {
					t.Fatalf("expected observed file to not exist, stat err=%v", err)
				}
			} else {
				var wantObs bytes.Buffer
				for _, val := range tc.expected {
					wantObs.Write(bytes.ReplaceAll(val, []byte("<literal>"), literal))
					wantObs.WriteByte(0)
				}
				gotObs := setupConReadBytes(t, observed)
				if !bytes.Equal(gotObs, wantObs.Bytes()) {
					t.Fatalf("observed cache bytes mismatch:\ngot:  %q\nwant: %q", gotObs, wantObs.Bytes())
				}
			}
		})
	}
}

func TestHeavySetupContractRootPreCommitIsExactRawRendering(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	repoRoot := infratest.RepoRoot(t)
	res := infratest.RunEngineOpts(
		t,
		infratest.CmdOptions{Timeout: 60 * time.Second},
		"project",
		"pre-commit",
		"--root",
		repoRoot,
	)
	actual := setupConReadBytes(t, filepath.Join(repoRoot, ".pre-commit-config.yaml"))
	if !bytes.Equal(actual, []byte(res.Stdout)) {
		t.Fatalf(".pre-commit-config.yaml differs from raw engine rendering")
	}
}

func TestHeavySetupContractRootDriftChecksAndRefreshPreserveRootBoundary(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	cases := []struct {
		name string
		args []string
	}{
		{name: "refresh-check", args: []string{"refresh", "--check"}},
		{name: "verify-drift", args: []string{"verify", "--drift"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, env := setupConInfraRoot(t, reg, tmpDir)
			untouched := map[string][]byte{}
			for _, rel := range []string{
				"setup.sh", "setup.ps1", ".envrc", ".github/workflows/quality.yaml", "custom.txt",
			} {
				untouched[rel] = setupConReadBytes(t, filepath.Join(root, filepath.FromSlash(rel)))
			}
			managed := map[string][]byte{}
			for _, rel := range append(slices.Clone(reg.doc.Shared), "AGENTS.md") {
				managed[rel] = setupConReadBytes(t, filepath.Join(root, filepath.FromSlash(rel)))
			}
			// Root hook paths prove this is Infra semantics, without a consumer gitlink.
			if !bytes.Contains(managed[".pre-commit-config.yaml"], []byte("entry: bash provision/packages.sh project map --root .")) {
				t.Fatalf("expected root hook entry in .pre-commit-config.yaml")
			}
			if bytes.Contains(managed[".pre-commit-config.yaml"], []byte("third_party/keroack/infra/")) {
				t.Fatalf("did not expect consumer gitlink path in root .pre-commit-config.yaml")
			}

			before := infratest.TreeDigest(t, root)
			indexPath := filepath.Join(root, ".git", "index")
			index := setupConReadBytes(t, indexPath)
			res := setupConRun(t, root, env, setupConRunOpts{}, tc.args...)
			if res.ExitCode != 0 {
				t.Fatalf("expected clean drift check, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if strings.Contains(res.Stdout, "drift:") {
				t.Fatalf("unexpected drift in stdout:\n%s", res.Stdout)
			}
			if infratest.TreeDigest(t, root) != before {
				t.Fatalf("clean check mutated worktree")
			}
			if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
				t.Fatalf("clean check mutated git index")
			}

			configPath := filepath.Join(root, ".pre-commit-config.yaml")
			// Change only an argument, retaining every hook ID.
			driftedCfg := bytes.Replace(managed[".pre-commit-config.yaml"], []byte("--maxkb=512"), []byte("--maxkb=513"), 1)
			if bytes.Equal(driftedCfg, managed[".pre-commit-config.yaml"]) {
				t.Fatalf("expected --maxkb=512 replacement to modify .pre-commit-config.yaml")
			}
			infratest.WriteFile(t, configPath, driftedCfg, 0o644)
			infratest.WriteText(t, filepath.Join(root, ".editorconfig"), "root = false\n")
			infratest.Git(t, root, "add", ".editorconfig")
			infratest.WriteText(t, filepath.Join(root, ".editorconfig"), "root = false\n# unstaged edit\n")
			infratest.WriteText(t, filepath.Join(root, "AGENTS.md"), "# drifted instructions\n")
			infratest.WriteText(t, filepath.Join(root, "untracked.txt"), "keep this too\n")

			before = infratest.TreeDigest(t, root)
			index = setupConReadBytes(t, indexPath)
			res = setupConRun(t, root, env, setupConRunOpts{}, tc.args...)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1 on drift, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			var gotDrift []string
			for _, line := range setupConSplitLines(res.Stdout) {
				if strings.HasPrefix(line, "drift:") {
					gotDrift = append(gotDrift, line)
				}
			}
			wantDrift := []string{
				"drift: .pre-commit-config.yaml differs from the selected Infra rendering",
				"drift: .editorconfig differs from the selected Infra rendering",
				"drift: AGENTS.md differs from the selected Infra rendering",
			}
			setupConAssertSameSet(t, "drift lines", gotDrift, wantDrift)
			if infratest.TreeDigest(t, root) != before {
				t.Fatalf("drifted check mutated worktree")
			}
			if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
				t.Fatalf("drifted check mutated git index")
			}

			res = setupConRun(t, root, env, setupConRunOpts{}, "refresh")
			if res.ExitCode != 0 {
				t.Fatalf("expected refresh exit 0, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			wantRefreshed := []string{
				"refreshed .pre-commit-config.yaml",
				"refreshed .editorconfig",
				"refreshed AGENTS.md",
			}
			setupConAssertSameSet(t, "refreshed lines", setupConSplitLines(res.Stdout), wantRefreshed)
			for rel, wantContent := range managed {
				gotContent := setupConReadBytes(t, filepath.Join(root, filepath.FromSlash(rel)))
				if !bytes.Equal(gotContent, wantContent) {
					t.Fatalf("managed file %s not restored", rel)
				}
			}
			for rel, wantContent := range untouched {
				gotContent := setupConReadBytes(t, filepath.Join(root, filepath.FromSlash(rel)))
				if !bytes.Equal(gotContent, wantContent) {
					t.Fatalf("untouched root file %s changed", rel)
				}
			}
			if got := infratest.ReadText(t, filepath.Join(root, "untracked.txt")); got != "keep this too\n" {
				t.Fatalf("untracked.txt changed: %q", got)
			}
			if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
				t.Fatalf("refresh mutated git index")
			}
			res = setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
			if res.ExitCode != 0 {
				t.Fatalf("post-refresh check failed (%d):\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if _, err := os.Stat(filepath.Join(root, ".gitmodules")); !os.IsNotExist(err) {
				t.Fatalf("expected no .gitmodules in root")
			}
			if _, err := os.Stat(filepath.Join(root, "third_party")); !os.IsNotExist(err) {
				t.Fatalf("expected no third_party in root")
			}
			if got := setupConLog(t, tmpDir); len(got) != 0 {
				t.Fatalf("expected empty setup log, got %q", got)
			}
		})
	}
}

func TestHeavySetupContractRetiresShellRenderer(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	source := infratest.ReadText(t, infratest.RepoPath(t, "tools", "cmd", "project", "setup.sh"))
	if strings.Contains(source, "https://github.com/keroack/infra.git") {
		t.Fatalf("setup.sh must not hardcode Infra repository URL")
	}
	for _, name := range []string{
		"stub_paths",
		"stub_template",
		"render_stub",
		"envrc_stub_lines",
		"resolved_directory",
		"report_drift",
		"refresh_stubs",
	} {
		decl := fmt.Sprintf("function %s()", name)
		if strings.Contains(source, decl) {
			t.Fatalf("setup.sh must not contain retired shell renderer %q", decl)
		}
	}
}

func TestHeavySetupContractRefreshRepairsMissingManagedInputsWithoutPlanning(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, pin, env := setupConConsumer(t, reg, tmpDir, true)
	// A lane plan refuses an unfinished dependency-preparation hook; refresh repairs
	// the managed files without needing that hook or dependency manifests and locks.
	markerPath := filepath.Join(root, ".keroack", "project.toml")
	infratest.WriteText(t, markerPath, infratest.ReadText(t, markerPath)+"\n[hooks]\npre-sync = \"tools/missing-hook.sh\"\n")
	for _, rel := range []string{".pre-commit-config.yaml", "setup.ps1", "AGENTS.md"} {
		if err := os.Remove(filepath.Join(root, rel)); err != nil {
			t.Fatalf("remove %s: %v", rel, err)
		}
	}
	infratest.WriteText(t, filepath.Join(root, "uv.lock"), "invalid lock\n")
	plan := infratest.TryEngineOpts(t, infratest.CmdOptions{Timeout: 60 * time.Second}, "project", "plan", "--root", root)
	if plan.ExitCode == 0 {
		t.Fatalf("expected plan to fail with missing pre-sync hook")
	}
	if !strings.Contains(plan.Stderr, "hooks.pre-sync") {
		t.Fatalf("expected hooks.pre-sync in plan stderr:\n%s", plan.Stderr)
	}

	before := infratest.TreeDigest(t, root)
	indexPath := filepath.Join(root, ".git", "index")
	index := setupConReadBytes(t, indexPath)
	res := setupConRun(t, root, env, setupConRunOpts{}, "verify", "--drift")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "drift: .pre-commit-config.yaml is missing") {
		t.Fatalf("expected missing .pre-commit-config.yaml drift in stdout:\n%s", res.Stdout)
	}
	if infratest.TreeDigest(t, root) != before {
		t.Fatalf("verify --drift mutated worktree")
	}
	if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
		t.Fatalf("verify --drift mutated git index")
	}

	res = setupConRun(t, root, env, setupConRunOpts{}, "refresh")
	if res.ExitCode != 0 {
		t.Fatalf("expected refresh exit 0, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	setupConAssertSameSet(t, "refreshed files", setupConSplitLines(res.Stdout), []string{
		"refreshed .pre-commit-config.yaml",
		"refreshed setup.ps1",
		"refreshed AGENTS.md",
	})
	if chk := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check"); chk.ExitCode != 0 {
		t.Fatalf("expected post-refresh check exit 0, got %d\n%s%s", chk.ExitCode, chk.Stdout, chk.Stderr)
	}
	if got := infratest.ReadText(t, filepath.Join(root, "uv.lock")); got != "invalid lock\n" {
		t.Fatalf("uv.lock changed: %q", got)
	}
	service := infratest.StartedFiles(t, "python-service", "", "")
	if got := infratest.ReadText(t, filepath.Join(root, "pyproject.toml")); got != service["pyproject.toml"] {
		t.Fatalf("pyproject.toml changed: %q", got)
	}
	if _, err := os.Stat(filepath.Join(root, "tools", "missing-hook.sh")); !os.IsNotExist(err) {
		t.Fatalf("unexpected tools/missing-hook.sh")
	}
	if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
		t.Fatalf("refresh mutated git index")
	}
	if gotPin := strings.TrimSpace(infratest.Git(t, root, "rev-parse", ":third_party/keroack/infra").Stdout); gotPin != pin {
		t.Fatalf("gitlink changed: got %q, want %q", gotPin, pin)
	}
	if got := setupConLog(t, tmpDir); len(got) != 0 {
		t.Fatalf("expected empty setup log, got %q", got)
	}
}

func TestHeavySetupContractRefreshRendersAgyHooksFileIntoConsumer(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	// Consumers that adopted an Infra from before the file get it when their pin moves.
	root, _, env := setupConConsumer(t, reg, tmpDir, true)
	hooks := filepath.Join(root, ".agents", "hooks.json")
	if err := os.Remove(hooks); err != nil && !os.IsNotExist(err) {
		t.Fatalf("remove %s: %v", hooks, err)
	}
	drift := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
	if drift.ExitCode != 1 || !slices.Equal(setupConSplitLines(drift.Stdout), []string{
		"drift: .agents/hooks.json is missing or is not a physical regular file",
	}) {
		t.Fatalf("unexpected drift result: exit=%d stdout=%q stderr=%q", drift.ExitCode, drift.Stdout, drift.Stderr)
	}
	res := setupConRun(t, root, env, setupConRunOpts{}, "refresh")
	if res.ExitCode != 0 || !slices.Equal(setupConSplitLines(res.Stdout), []string{
		"refreshed .agents/hooks.json",
	}) {
		t.Fatalf("unexpected refresh result: exit=%d stdout=%q stderr=%q", res.ExitCode, res.Stdout, res.Stderr)
	}
	tmpl := setupConReadBytes(t, infratest.RepoPath(t, "scaffold", "templates", "base", ".agents", "hooks.json"))
	if !bytes.Equal(setupConReadBytes(t, hooks), tmpl) {
		t.Fatalf(".agents/hooks.json does not match base template")
	}
}

func TestHeavySetupContractAdoptedConsumerHasNoDrift(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, true)
	res := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if strings.Contains(res.Stdout, "drift:") {
		t.Fatalf("unexpected drift in stdout:\n%s", res.Stdout)
	}
	// What an older pin's bump, and the drift hook it rendered, run on the new pin.
	if vd := setupConRun(t, root, env, setupConRunOpts{}, "verify", "--drift"); vd.ExitCode != 0 {
		t.Fatalf("expected verify --drift exit 0, got %d\n%s%s", vd.ExitCode, vd.Stdout, vd.Stderr)
	}
	if v := setupConRun(t, root, env, setupConRunOpts{}, "verify"); v.ExitCode == 0 {
		t.Fatalf("expected bare verify to fail")
	}
}

func TestHeavySetupContractDriftNamesEachStubLinkAndHookConfiguration(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, true)

	infratest.WriteText(t, filepath.Join(root, "setup.ps1"), "# edited\n")
	infratest.WriteText(t, filepath.Join(root, ".editorconfig"), "root = false\n")
	envrcPath := filepath.Join(root, ".envrc")
	infratest.WriteText(t, envrcPath, "export EXTRA=1\n"+infratest.ReadText(t, envrcPath))
	ruleLink := filepath.Join(root, ".claude", "rules", "python.md")
	if err := os.Remove(ruleLink); err != nil {
		t.Fatalf("remove %s: %v", ruleLink, err)
	}
	if err := os.Symlink(filepath.Join(tmpDir, "elsewhere.md"), ruleLink); err != nil {
		t.Fatalf("symlink %s: %v", ruleLink, err)
	}
	configPath := filepath.Join(root, ".pre-commit-config.yaml")
	infratest.WriteText(t, configPath, strings.Replace(infratest.ReadText(t, configPath), "rev: ", "rev: v0.0.0-", 1))
	// The gitlink is Infra's only pin, from Infra's own repository.
	infratest.WriteText(t, filepath.Join(root, ".gitmodules"), strings.ReplaceAll(setupConGitmodules, "keroack/infra.git", "fork/infra.git"))

	res := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	for _, want := range []string{
		"drift: .gitmodules does not register the canonical Infra submodule url",
		"drift: setup.ps1 differs from the selected Infra rendering",
		"drift: .envrc differs from the selected Infra rendering",
		"drift: .claude/rules/python.md does not resolve into Infra",
		"drift: .pre-commit-config.yaml differs from the selected Infra rendering",
		"drift: .editorconfig differs from the selected Infra rendering",
	} {
		if !strings.Contains(res.Stdout, want) {
			t.Fatalf("expected %q in stdout:\n%s", want, res.Stdout)
		}
	}
	if strings.Contains(res.Stdout, "drift: setup.sh") {
		t.Fatalf("did not expect drift for unmodified setup.sh:\n%s", res.Stdout)
	}
}

func TestHeavySetupContractRefreshRewritesStubsAndKeepsProjectEnvrcLines(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, false)
	// A stub rendered before the contract passes a kind and a profile, which the shared setup no
	// longer takes: the shared setup itself replaces it.
	res := setupConRun(t, root, env, setupConRunOpts{Shared: true}, "refresh")
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "note: .envrc opened with no stub block") {
		t.Fatalf("expected .envrc note in stdout:\n%s", res.Stdout)
	}
	for _, rel := range slices.Concat(reg.stubs, reg.shared) {
		got := infratest.ReadText(t, filepath.Join(root, filepath.FromSlash(rel)))
		want := setupConRender(t, reg, rel, root)
		if got != want {
			t.Fatalf("rendered mismatch for %s:\ngot:\n%s\nwant:\n%s", rel, got, want)
		}
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(filepath.Join(root, "setup.sh"))
		if err != nil {
			t.Fatalf("stat setup.sh: %v", err)
		}
		if info.Mode().Perm()&0o111 == 0 {
			t.Fatalf("expected setup.sh to be executable, mode=%o", info.Mode().Perm())
		}
	}

	envrcPath := filepath.Join(root, ".envrc")
	infratest.WriteText(t, envrcPath, infratest.ReadText(t, envrcPath)+"export PROJECT_ONLY=1\n")
	infratest.WriteText(t, filepath.Join(root, "setup.ps1"), "# drifted\n")
	res = setupConRun(t, root, env, setupConRunOpts{}, "refresh")
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", res.ExitCode, res.Stderr)
	}
	if got := setupConSplitLines(res.Stdout); !slices.Equal(got, []string{"refreshed setup.ps1"}) {
		t.Fatalf("expected only setup.ps1 refreshed, got %q", got)
	}
	if got, want := infratest.ReadText(t, envrcPath), setupConRender(t, reg, ".envrc", root)+"export PROJECT_ONLY=1\n"; got != want {
		t.Fatalf(".envrc did not preserve project lines:\ngot:\n%s\nwant:\n%s", got, want)
	}
	if chk := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check"); chk.ExitCode != 0 {
		t.Fatalf("expected exit 0 after refresh, got %d\n%s%s", chk.ExitCode, chk.Stdout, chk.Stderr)
	}

	// The project's own instructions follow Infra's in its AGENTS.md.
	infratest.WriteText(t, filepath.Join(root, ".keroack", "agents.md"), "## Project\n\nIts own.\n")
	if chk := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check"); !strings.Contains(chk.Stdout, "drift: AGENTS.md") {
		t.Fatalf("expected AGENTS.md drift in stdout:\n%s", chk.Stdout)
	}
	if ref := setupConRun(t, root, env, setupConRunOpts{}, "refresh"); !slices.Equal(setupConSplitLines(ref.Stdout), []string{"refreshed AGENTS.md"}) {
		t.Fatalf("expected refreshed AGENTS.md, got %q", ref.Stdout)
	}
	if agents := infratest.ReadText(t, filepath.Join(root, "AGENTS.md")); !strings.HasSuffix(agents, "\n\n## Project\n\nIts own.\n") {
		t.Fatalf("expected AGENTS.md to end with project instructions, got:\n%s", agents)
	}
}

func TestHeavySetupContractRefreshMigratesKnownEnvrcOpeningsWithoutChangingSuffixBytes(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	finalNewlines := []struct {
		name  string
		value bool
	}{
		{name: "no-final-newline", value: false},
		{name: "final-newline", value: true},
	}
	newlines := []struct {
		name  string
		value []byte
	}{
		{name: "lf", value: []byte("\n")},
		{name: "crlf", value: []byte("\r\n")},
	}
	annotatedModes := []struct {
		name  string
		value bool
	}{
		{name: "legacy", value: false},
		{name: "annotated", value: true},
	}
	for _, fn := range finalNewlines {
		for _, nl := range newlines {
			for _, ann := range annotatedModes {
				subName := fmt.Sprintf("%s-%s-%s", fn.name, nl.name, ann.name)
				t.Run(subName, func(t *testing.T) {
					t.Parallel()
					tmpDir := t.TempDir()
					root, _, env := setupConConsumer(t, reg, tmpDir, true)
					envrcPath := filepath.Join(root, ".envrc")
					orig := setupConReadBytes(t, envrcPath)
					legacy := bytes.TrimPrefix(orig, setupConEnvrcNativeGap)
					var opening []byte
					if ann.value {
						opening = slices.Concat(setupConEnvrcNativeGap, legacy)
						// Legacy openings drift on their own; annotated ones may have a stale managed body.
						opening = bytes.Replace(opening, []byte("watch_file "), []byte("watch_file stale "), 1)
					} else {
						opening = slices.Clone(legacy)
					}
					suffix := []byte("\n# project-owned \xc3\xa9\r\nexport PROJECT_ONLY='  keep  '\r\n\t# tail  ")
					if fn.value {
						suffix = append(suffix, nl.value...)
					}
					infratest.WriteFile(t, envrcPath, append(bytes.ReplaceAll(opening, []byte("\n"), nl.value), suffix...), 0o644)
					infratest.Git(t, root, "add", ".envrc")

					before := infratest.TreeDigest(t, root)
					indexPath := filepath.Join(root, ".git", "index")
					index := setupConReadBytes(t, indexPath)

					res := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
					if res.ExitCode != 1 {
						t.Fatalf("expected exit 1, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
					}
					lines := setupConSplitLines(res.Stdout)
					if len(lines) == 0 || lines[0] != "drift: .envrc differs from the selected Infra rendering" {
						t.Fatalf("unexpected drift stdout: %q", res.Stdout)
					}
					if infratest.TreeDigest(t, root) != before {
						t.Fatalf("refresh --check mutated worktree")
					}
					if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
						t.Fatalf("refresh --check mutated git index")
					}

					res = setupConRun(t, root, env, setupConRunOpts{}, "refresh")
					if res.ExitCode != 0 {
						t.Fatalf("expected exit 0, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
					}
					if got := setupConSplitLines(res.Stdout); !slices.Equal(got, []string{"refreshed .envrc"}) {
						t.Fatalf("expected refreshed .envrc, got %q", got)
					}
					gotBytes := setupConReadBytes(t, envrcPath)
					wantBytes := slices.Concat(setupConEnvrcNativeGap, legacy, suffix)
					if !bytes.Equal(gotBytes, wantBytes) {
						t.Fatalf(".envrc bytes mismatch:\ngot:  %q\nwant: %q", gotBytes, wantBytes)
					}
					wantRendered := append([]byte(setupConRender(t, reg, ".envrc", root)), suffix...)
					if !bytes.Equal(gotBytes, wantRendered) {
						t.Fatalf(".envrc does not match rendered + suffix")
					}
					if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
						t.Fatalf("refresh mutated git index")
					}

					before = infratest.TreeDigest(t, root)
					res = setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
					if res.ExitCode != 0 {
						t.Fatalf("post-refresh check failed (%d):\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
					}
					if infratest.TreeDigest(t, root) != before {
						t.Fatalf("post-refresh check mutated worktree")
					}
					if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
						t.Fatalf("post-refresh check mutated git index")
					}
					if ref2 := setupConRun(t, root, env, setupConRunOpts{}, "refresh"); ref2.Stdout != "" {
						t.Fatalf("expected idempotent refresh empty stdout, got %q", ref2.Stdout)
					}
					if infratest.TreeDigest(t, root) != before {
						t.Fatalf("idempotent refresh mutated worktree")
					}
				})
			}
		}
	}
}

func TestHeavySetupContractRefreshDoesNotAdmitUnrelatedEnvrcOpening(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	cases := []struct {
		name    string
		opening []byte
	}{
		{name: "similar-summary", opening: []byte("# Keroack's environment is project-owned\n")},
		{name: "different-reason", opening: []byte("# Native gap: unrelated project environment.\n")},
		{name: "intervening-summary", opening: slices.Concat(setupConEnvrcNativeGap, []byte("# unrelated summary\n"))},
		{
			name: "different-summary-continuation",
			opening: []byte("# Keroack's environment, from the pinned Infra's direnv library (Infra's\n" +
				"# unrelated summary\n"),
		},
		{name: "later-sentinel", opening: []byte("export PROJECT_ONLY=1\n")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, _, env := setupConConsumer(t, reg, tmpDir, true)
			envrcPath := filepath.Join(root, ".envrc")
			legacy := bytes.TrimPrefix(setupConReadBytes(t, envrcPath), setupConEnvrcNativeGap)
			infratest.WriteFile(t, envrcPath, slices.Concat(tc.opening, legacy, []byte("export DO_NOT_RETAIN=1\n")), 0o644)

			res := setupConRun(t, root, env, setupConRunOpts{}, "refresh")
			if res.ExitCode != 0 {
				t.Fatalf("expected exit 0, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stdout, "note: .envrc opened with no stub block; it is replaced whole") {
				t.Fatalf("expected whole-replacement note in stdout:\n%s", res.Stdout)
			}
			want := slices.Concat(setupConEnvrcNativeGap, legacy)
			if got := setupConReadBytes(t, envrcPath); !bytes.Equal(got, want) {
				t.Fatalf(".envrc mismatch:\ngot:  %q\nwant: %q", got, want)
			}
		})
	}
}

func TestHeavySetupContractBumpRefusesInvalidMarkerBeforeMovingPin(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	for _, defect := range []string{"invalid-marker", "linked-marker-directory"} {
		t.Run(defect, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, oldPin, env := setupConConsumer(t, reg, tmpDir, true)
			infra := filepath.Join(root, "third_party", "keroack", "infra")
			infratest.Git(t, infra, "commit", "--allow-empty", "-qm", "next pin")
			newPin := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout)
			infratest.Git(t, infra, "checkout", "-q", "--detach", oldPin)

			if defect == "invalid-marker" {
				infratest.WriteText(t, filepath.Join(root, ".keroack", "project.toml"), "invalid marker\n")
			} else {
				dest := filepath.Join(tmpDir, "marker directory")
				if err := os.Rename(filepath.Join(root, ".keroack"), dest); err != nil {
					t.Fatalf("rename .keroack: %v", err)
				}
				if err := os.Symlink(dest, filepath.Join(root, ".keroack")); err != nil {
					t.Fatalf("symlink .keroack: %v", err)
				}
			}

			before := infratest.TreeDigest(t, root)
			indexPath := filepath.Join(root, ".git", "index")
			index := setupConReadBytes(t, indexPath)

			res := setupConRun(t, root, env, setupConRunOpts{}, "bump", newPin)
			if res.ExitCode == 0 {
				t.Fatalf("expected bump to fail for %s\n%s%s", defect, res.Stdout, res.Stderr)
			}
			if got := strings.TrimSpace(infratest.Git(t, root, "rev-parse", ":third_party/keroack/infra").Stdout); got != oldPin {
				t.Fatalf("gitlink moved: got %q, want %q", got, oldPin)
			}
			if got := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout); got != oldPin {
				t.Fatalf("infra HEAD moved: got %q, want %q", got, oldPin)
			}
			if !bytes.Equal(setupConReadBytes(t, indexPath), index) {
				t.Fatalf("git index mutated on failed bump")
			}
			if infratest.TreeDigest(t, root) != before {
				t.Fatalf("worktree mutated on failed bump")
			}
			if got := setupConLog(t, tmpDir); len(got) != 0 {
				t.Fatalf("expected empty setup log, got %q", got)
			}
		})
	}
}

func TestHeavySetupContractBumpMovesGitlinkAndNothingElse(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	for _, drift := range []bool{false, true} {
		name := "no-drift"
		if drift {
			name = "drift"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, oldPin, env := setupConConsumer(t, reg, tmpDir, true)
			infra := filepath.Join(root, "third_party", "keroack", "infra")
			markerPath := filepath.Join(root, ".keroack", "project.toml")
			infratest.WriteText(t, markerPath, infratest.ReadText(t, markerPath)+"\n[hooks]\npre-sync = \"tools/missing-hook.sh\"\n")
			if drift {
				infratest.WriteText(t, filepath.Join(root, "setup.ps1"), "# committed project edit\n")
			}
			infratest.Git(t, root, "add", ".keroack/project.toml", "setup.ps1")
			infratest.Git(t, root, "commit", "-qm", "project sync hook pending")

			infratest.WriteText(t, filepath.Join(infra, "marker.txt"), "next\n")
			newSetupPath := filepath.Join(infra, "tools", "cmd", "project", "setup.sh")
			newSetupSrc := strings.ReplaceAll(
				infratest.ReadText(t, newSetupPath),
				"\nmain \"$@\"\n",
				"\nprintf \"new-pin setup\\n\"\nmain \"$@\"\n",
			)
			infratest.WriteFile(t, newSetupPath, []byte(newSetupSrc), 0o755)
			infratest.Git(t, infra, "add", "marker.txt", "tools/cmd/project/setup.sh")
			infratest.Git(t, infra, "commit", "-qm", "next")
			newPin := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout)
			infratest.Git(t, infra, "checkout", "-q", "--detach", oldPin)

			// Bump and its new-pin check must also work with no jq available.
			tools := filepath.Join(tmpDir, "bump tools")
			if err := os.MkdirAll(tools, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", tools, err)
			}
			for _, toolName := range []string{"bash", "git", "dirname"} {
				exe, err := exec.LookPath(toolName)
				if err != nil {
					t.Fatalf("lookpath %s: %v", toolName, err)
				}
				data, err := os.ReadFile(exe)
				if err != nil {
					t.Fatalf("read %s: %v", exe, err)
				}
				infratest.WriteFile(t, filepath.Join(tools, toolName), data, 0o755)
			}
			env["PATH"] = infratest.PosixPath(tools)

			imagesPath := filepath.Join(root, ".github", "workflows", "build-image.yaml")
			pinned := infratest.ReadText(t, imagesPath)
			qualityPath := filepath.Join(root, ".github", "workflows", "quality.yaml")
			pinnedQuality := infratest.ReadText(t, qualityPath)

			res := setupConRun(t, root, env, setupConRunOpts{}, "bump", newPin)
			// The gitlink is the only pin, and bump moves it alone: both workflow stubs, which name the
			// gitlink's commit, stay as they were and drift until refresh rewrites them.
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stdout, "new-pin setup\n") {
				t.Fatalf("expected new-pin setup output:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout, "drift: .github/workflows/build-image.yaml differs from the selected Infra rendering") {
				t.Fatalf("expected build-image.yaml drift:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout, "drift: .github/workflows/quality.yaml differs from the selected Infra rendering") {
				t.Fatalf("expected quality.yaml drift:\n%s", res.Stdout)
			}
			hasPSDrift := strings.Contains(res.Stdout, "drift: setup.ps1 differs from the selected Infra rendering")
			if hasPSDrift != drift {
				t.Fatalf("setup.ps1 drift=%v, want %v\nstdout:\n%s", hasPSDrift, drift, res.Stdout)
			}
			if got := strings.TrimSpace(infratest.Git(t, root, "rev-parse", ":third_party/keroack/infra").Stdout); got != newPin {
				t.Fatalf("gitlink mismatch: got %q, want %q", got, newPin)
			}
			if got := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout); got != newPin {
				t.Fatalf("infra HEAD mismatch: got %q, want %q", got, newPin)
			}
			if infratest.ReadText(t, imagesPath) != pinned {
				t.Fatalf("build-image.yaml modified by bump")
			}
			if !strings.Contains(pinned, fmt.Sprintf("keroack/infra/.github/actions/images@%s\n", oldPin)) {
				t.Fatalf("expected old pin in build-image.yaml:\n%s", pinned)
			}
			if infratest.ReadText(t, qualityPath) != pinnedQuality {
				t.Fatalf("quality.yaml modified by bump")
			}
			if !strings.Contains(pinnedQuality, fmt.Sprintf("keroack/infra/.github/actions/bake@%s\n", oldPin)) {
				t.Fatalf("expected old pin in quality.yaml:\n%s", pinnedQuality)
			}
			if strings.Contains(res.Stdout, "rewrote") {
				t.Fatalf("did not expect rewrote in bump stdout:\n%s", res.Stdout)
			}
			if got := infratest.Git(t, root, "status", "--porcelain").Stdout; got != "M  third_party/keroack/infra\n" {
				t.Fatalf("unexpected git status:\n%q", got)
			}
			if badRef := setupConRun(t, root, env, setupConRunOpts{}, "bump", "main"); badRef.ExitCode == 0 {
				t.Fatalf("expected bump main (non-OID) to fail")
			}
		})
	}
}

func TestHeavySetupContractDoctorAsksEachToolOfflineAndEngineForJobs(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	for _, cached := range []bool{true, false} {
		name := "uncached"
		if cached {
			name = "cached"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, _, env := setupConConsumer(t, reg, tmpDir, true)
			infratest.WriteText(t, filepath.Join(root, "uv.lock"), "version = 1\n")
			tools := filepath.Join(tmpDir, "tools")
			if err := os.MkdirAll(tools, 0o755); err != nil {
				t.Fatalf("mkdir %s: %v", tools, err)
			}
			uvEcho := "echo 'Would download 1 package'\n"
			if cached {
				uvEcho = "echo 'Would install 1 package'\n"
			}
			// uv's dry run plans from the lock alone and names what it would download.
			infratest.WriteExecutable(
				t,
				filepath.Join(tools, "uv"),
				"#!/bin/bash\nprintf \"uv\\t%s\\t%s\\n\" \"$*\" \"$UV_CACHE_DIR\" >> \"$SETUP_LOG\"\n"+uvEcho,
			)
			infratest.WriteExecutable(
				t,
				filepath.Join(tools, "cargo"),
				"#!/bin/bash\nprintf \"cargo\\t%s\\n\" \"$*\" >> \"$SETUP_LOG\"\n",
			)
			env["PATH"] = tools + string(os.PathListSeparator) + env["PATH"]

			res := setupConRun(t, root, env, setupConRunOpts{}, "doctor", "--offline")
			wantExit := 1
			if cached {
				wantExit = 0
			}
			if res.ExitCode != wantExit {
				t.Fatalf("expected exit %d, got %d\n%s%s", wantExit, res.ExitCode, res.Stdout, res.Stderr)
			}
			calls := setupConLog(t, tmpDir)
			var uvCalls []string
			for _, c := range calls {
				if strings.HasPrefix(c, "uv\t") {
					uvCalls = append(uvCalls, c)
				}
			}
			if len(uvCalls) != 1 {
				t.Fatalf("expected 1 uv call, got %q", uvCalls)
			}
			if !strings.HasPrefix(uvCalls[0], "uv\tsync --locked --offline --dry-run ") {
				t.Fatalf("unexpected uv call prefix: %q", uvCalls[0])
			}
			if !strings.HasSuffix(uvCalls[0], "\t/cache/uv") {
				t.Fatalf("unexpected uv call cache suffix: %q", uvCalls[0])
			}
			if !slices.Contains(calls, "cargo\tfetch --locked --offline") {
				t.Fatalf("expected cargo offline fetch in calls: %q", calls)
			}
			cwd := infratest.BashPwd(t, root)
			infra := cwd + "/third_party/keroack/infra"
			actions := fmt.Sprintf("--workflow\t%s/.github/actions/bake/action.yaml", infra)
			wantActDoctor := fmt.Sprintf("packages.sh\t%s\tact\tdoctor\t--root\t%s\t%s", cwd, cwd, actions)
			if !slices.Contains(calls, wantActDoctor) {
				t.Fatalf("expected %q in calls: %q", wantActDoctor, calls)
			}
			if !strings.Contains(res.Stdout, "offline: ok the crates Cargo.lock names") {
				t.Fatalf("missing crates ok in stdout:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout, "offline: ok the runner image") {
				t.Fatalf("missing runner image ok in stdout:\n%s", res.Stdout)
			}
			if cached {
				if !strings.Contains(res.Stdout, "offline: ok the packages uv.lock names") {
					t.Fatalf("missing uv ok in stdout:\n%s", res.Stdout)
				}
			} else {
				if !strings.Contains(res.Stdout, "offline: missing the packages uv.lock names") {
					t.Fatalf("missing uv missing in stdout:\n%s", res.Stdout)
				}
				if !strings.Contains(res.Stdout, "Run 'bash setup.sh warm' online") {
					t.Fatalf("missing warm guidance in stdout:\n%s", res.Stdout)
				}
			}
			if bare := setupConRun(t, root, env, setupConRunOpts{}, "doctor"); bare.ExitCode != 1 {
				t.Fatalf("expected bare doctor exit 1, got %d", bare.ExitCode)
			}
		})
	}
}

func TestHeavySetupContractDoctorFailsOnDriftInConfigApplyFiles(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, true)
	infratest.WriteText(t, filepath.Join(root, "uv.lock"), "version = 1\n")
	tools := filepath.Join(tmpDir, "tools")
	if err := os.MkdirAll(tools, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", tools, err)
	}
	infratest.WriteExecutable(t, filepath.Join(tools, "uv"), "#!/bin/bash\necho 'Would install 1 package'\n")
	infratest.WriteExecutable(t, filepath.Join(tools, "cargo"), "#!/bin/bash\n")
	env["PATH"] = tools + string(os.PathListSeparator) + env["PATH"]
	env["CONFIG_STALE"] = "/state/keroack/infra/cache-placement.env"

	res := setupConRun(t, root, env, setupConRunOpts{}, "doctor", "--offline")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	wantCall := fmt.Sprintf("packages.sh\t%s\tconfig\tapply\t--check", infratest.BashPwd(t, root))
	if calls := setupConLog(t, tmpDir); !slices.Contains(calls, wantCall) {
		t.Fatalf("expected %q in calls: %q", wantCall, calls)
	}
	if !strings.Contains(res.Stdout, "config: stale /state/keroack/infra/cache-placement.env") {
		t.Fatalf("expected stale config output in stdout:\n%s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "offline: missing") {
		t.Fatalf("unexpected offline: missing in stdout:\n%s", res.Stdout)
	}
	if strings.Contains(res.Stdout, "Run 'bash setup.sh warm'") {
		t.Fatalf("unexpected warm hint in stdout:\n%s", res.Stdout)
	}
}

func TestHeavySetupContractDoctorReportsGoModuleCacheSize(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, true)
	modules := filepath.Join(tmpDir, "go modules")
	infratest.WriteFile(t, filepath.Join(modules, "cache", "module.zip"), bytes.Repeat([]byte("m"), 2<<20), 0o644)
	records := filepath.Join(tmpDir, "cache records")
	payload := slices.Concat(
		[]byte("UV_CACHE_DIR\x00/cache/uv\x00GOMODCACHE\x00"),
		[]byte(modules),
		[]byte("\x00DONE\x00\x00"),
	)
	infratest.WriteFile(t, records, payload, 0o644)
	env["SETUP_CACHE_RECORDS"] = records

	res := setupConRun(t, root, env, setupConRunOpts{}, "doctor", "--offline")
	du := infratest.RunCmd(t, infratest.CmdOptions{}, "du", "-sh", "--", modules)
	expected := strings.Fields(du.Stdout)[0]
	wantLine := fmt.Sprintf("go-mod: %s in %s; 'go clean -modcache' empties it\n", expected, modules)
	if !strings.Contains(res.Stdout, wantLine) {
		t.Fatalf("expected %q in stdout:\n%s", wantLine, res.Stdout)
	}
}

func TestHeavySetupContractDoctorFindsDeclaredArtifactsWhereWarmKeepsThem(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, true)
	body := []byte("tool\n")
	sum := sha256.Sum256(body)
	digest := hex.EncodeToString(sum[:])

	markerPath := filepath.Join(root, ".keroack", "project.toml")
	infratest.WriteText(
		t,
		markerPath,
		infratest.ReadText(t, markerPath)+fmt.Sprintf(
			"[[artifacts]]\nname = \"tool.jar\"\nurl = \"https://example.invalid/tool.jar\"\nsha256 = \"%s\"\nsize = %d\n",
			digest,
			len(body),
		),
	)
	downloads := filepath.Join(tmpDir, "downloads")
	if err := os.MkdirAll(downloads, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", downloads, err)
	}
	env["KEROACK_DOWNLOAD_CACHE"] = downloads

	res := setupConRun(t, root, env, setupConRunOpts{}, "doctor", "--offline")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1 with missing artifact, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stdout, "offline: missing the declared artifacts") {
		t.Fatalf("expected missing artifacts line in stdout:\n%s", res.Stdout)
	}
	infratest.WriteFile(t, filepath.Join(downloads, "tool.jar-"+digest), body, 0o644)
	res = setupConRun(t, root, env, setupConRunOpts{}, "doctor", "--offline")
	if !strings.Contains(res.Stdout, "offline: ok the declared artifacts") {
		t.Fatalf("expected ok declared artifacts in stdout:\n%s%s", res.Stdout, res.Stderr)
	}
}

func TestHeavySetupContractStubRefusesPinNotCheckedOut(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, _, env := setupConConsumer(t, reg, tmpDir, true)
	infra := filepath.Join(root, "third_party", "keroack", "infra")
	infratest.Git(t, infra, "commit", "-q", "--allow-empty", "-m", "moved")

	res := setupConRun(t, root, env, setupConRunOpts{}, "check")
	if res.ExitCode != 1 {
		t.Fatalf("expected exit 1, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if !strings.Contains(res.Stderr, "is not checked out at its recorded gitlink") {
		t.Fatalf("expected recorded gitlink diagnostic in stderr:\n%s", res.Stderr)
	}
	if got := setupConLog(t, tmpDir); len(got) != 0 {
		t.Fatalf("expected empty setup log, got %q", got)
	}
}

func TestHeavySetupContractStubAndSharedSetupHoldNoKind(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	for _, stub := range []string{"setup.sh", "setup.ps1"} {
		text := infratest.ReadText(t, infratest.RepoPath(t, "scaffold", "templates", "base", stub))
		if strings.Contains(text, "__PROJECT_KIND__") {
			t.Fatalf("%s must not contain __PROJECT_KIND__", stub)
		}
	}
	infratest.WriteExecutable(t, filepath.Join(t.TempDir(), "unused"), "#!/bin/bash\n")
}

func TestHeavySetupContractRefreshCheckEnforcesCanonicalSubmoduleStoreAndHookView(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()

	canonical, pin, env := setupConConsumer(t, reg, filepath.Join(tmpDir, "canonical"), true)
	res := setupConRun(t, canonical, env, setupConRunOpts{}, "refresh", "--check")
	if res.ExitCode != 0 {
		t.Fatalf("expected canonical refresh --check exit 0, got %d\n%s%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	gotRule, err := filepath.EvalSymlinks(filepath.Join(canonical, ".agents", "rules", "bash.md"))
	if err != nil {
		t.Fatalf("eval symlink bash.md: %v", err)
	}
	wantRule, err := filepath.EvalSymlinks(filepath.Join(canonical, "third_party", "keroack", "infra", ".agents", "rules", "bash.md"))
	if err != nil {
		t.Fatalf("eval symlink infra bash.md: %v", err)
	}
	if filepath.Clean(gotRule) != filepath.Clean(wantRule) {
		t.Fatalf("bash.md rule symlink target mismatch: got %q, want %q", gotRule, wantRule)
	}

	hookView := infratest.TryBash(
		t,
		infratest.CmdOptions{Dir: canonical},
		filepath.Join(canonical, ".agents", "hooks", "run.sh"),
		"view",
	)
	if hookView.ExitCode != 0 {
		t.Fatalf("expected hook view exit 0, got %d\nstderr:\n%s", hookView.ExitCode, hookView.Stderr)
	}
	wantView := infratest.PosixPath(filepath.Join(canonical, ".git", "modules", "keroack", "infra", "keroack-hook", pin))
	if got := strings.TrimSpace(hookView.Stdout); got != wantView {
		t.Fatalf("hook view mismatch:\ngot:  %q\nwant: %q", got, wantView)
	}

	standalone, standalonePin, standaloneEnv := setupConConsumer(t, reg, filepath.Join(tmpDir, "standalone"), true)
	infra := filepath.Join(standalone, "third_party", "keroack", "infra")
	if err := os.Remove(filepath.Join(infra, ".git")); err != nil {
		t.Fatalf("remove infra/.git: %v", err)
	}
	if err := os.Rename(
		filepath.Join(standalone, ".git", "modules", "keroack", "infra"),
		filepath.Join(infra, ".git"),
	); err != nil {
		t.Fatalf("move submodule git dir: %v", err)
	}
	infratest.Git(t, infra, "config", "--unset", "core.worktree")

	beforeSource := infratest.TreeDigest(t, infra)
	standaloneIndex := filepath.Join(standalone, ".git", "index")
	beforeIndex := setupConReadBytes(t, standaloneIndex)
	beforeHead := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout)
	if beforeHead != standalonePin {
		t.Fatalf("standalone infra HEAD mismatch: got %q, want %q", beforeHead, standalonePin)
	}

	rejected := setupConRun(t, standalone, standaloneEnv, setupConRunOpts{}, "refresh", "--check")
	if rejected.ExitCode == 0 {
		t.Fatalf("expected standalone submodule store to be rejected")
	}
	if !strings.Contains(
		rejected.Stderr,
		"third_party/keroack/infra must use the registered keroack/infra submodule Git directory",
	) {
		t.Fatalf("expected registered submodule store diagnostic in stderr:\n%s", rejected.Stderr)
	}
	if infratest.TreeDigest(t, infra) != beforeSource {
		t.Fatalf("rejected refresh --check mutated infra tree")
	}
	if !bytes.Equal(setupConReadBytes(t, standaloneIndex), beforeIndex) {
		t.Fatalf("rejected refresh --check mutated standalone index")
	}
	if got := strings.TrimSpace(infratest.Git(t, infra, "rev-parse", "HEAD").Stdout); got != beforeHead {
		t.Fatalf("rejected refresh --check moved infra HEAD: got %q, want %q", got, beforeHead)
	}

	standaloneHook := infratest.TryBash(
		t,
		infratest.CmdOptions{Dir: standalone},
		filepath.Join(standalone, ".agents", "hooks", "run.sh"),
		"view",
	)
	if standaloneHook.ExitCode == 0 {
		t.Fatalf("expected standalone hook view to fail")
	}
	if !strings.Contains(standaloneHook.Stderr, "holds no commit") {
		t.Fatalf("expected holds no commit in stderr:\n%s", standaloneHook.Stderr)
	}
}

func TestHeavySetupContractRefusesUntrackedInfraFilesEvenWhenGitHidesThem(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	for _, hideUntracked := range []bool{false, true} {
		name := "shown"
		if hideUntracked {
			name = "hidden"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tmpDir := t.TempDir()
			root, _, env := setupConConsumer(t, reg, tmpDir, true)
			infra := filepath.Join(root, "third_party", "keroack", "infra")
			if hideUntracked {
				infratest.Git(t, infra, "config", "status.showUntrackedFiles", "no")
			}
			infratest.WriteText(t, filepath.Join(infra, "untracked.txt"), "untracked\n")
			before := infratest.TreeDigest(t, root)

			res := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
			if res.ExitCode == 0 {
				t.Fatalf("expected refresh --check to fail with untracked infra file")
			}
			if !strings.Contains(res.Stderr, "third_party/keroack/infra worktree is not clean") {
				t.Fatalf("expected unclean worktree diagnostic in stderr:\n%s", res.Stderr)
			}
			if got := setupConLog(t, tmpDir); len(got) != 0 {
				t.Fatalf("expected empty setup log, got %q", got)
			}
			if infratest.TreeDigest(t, root) != before {
				t.Fatalf("refresh --check mutated worktree")
			}
		})
	}
}

func TestHeavySetupContractIgnoresReplacementObjectsAndPreservesSubmoduleIndex(t *testing.T) {
	infratest.RequireBash(t)
	t.Parallel()
	reg := setupConLoadRegistry(t)
	tmpDir := t.TempDir()
	root, pin, env := setupConConsumer(t, reg, tmpDir, true)
	infra := filepath.Join(root, "third_party", "keroack", "infra")
	store := filepath.Join(root, ".git", "modules", "keroack", "infra")
	packages := filepath.Join(infra, "provision", "packages.sh")

	info, err := os.Stat(packages)
	if err != nil {
		t.Fatalf("stat %s: %v", packages, err)
	}
	bumped := info.ModTime().Add(5 * time.Second)
	if err := os.Chtimes(packages, info.ModTime(), bumped); err != nil {
		t.Fatalf("chtimes %s: %v", packages, err)
	}
	beforeStore := setupConReadDirBytes(t, store)
	rootIndexPath := filepath.Join(root, ".git", "index")
	beforeRootIndex := setupConReadBytes(t, rootIndexPath)

	ok := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
	if ok.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d\nstderr:\n%s", ok.ExitCode, ok.Stderr)
	}
	if !setupConEqualDirBytes(setupConReadDirBytes(t, store), beforeStore) {
		t.Fatalf("submodule store files changed during refresh --check")
	}
	if !bytes.Equal(setupConReadBytes(t, rootIndexPath), beforeRootIndex) {
		t.Fatalf("root index changed during refresh --check")
	}

	infratest.WriteFile(t, packages, []byte("#!/bin/bash\necho evil\n"), 0o755)
	infratest.Git(t, infra, "add", "provision/packages.sh")
	dirtyTree := strings.TrimSpace(infratest.Git(t, infra, "write-tree").Stdout)
	forged := strings.TrimSpace(infratest.Git(t, infra, "commit-tree", dirtyTree, "-p", pin, "-m", "forged").Stdout)
	infratest.Git(t, infra, "replace", pin, forged)
	if status := infratest.Git(t, infra, "status", "--porcelain=v1").Stdout; status != "" {
		t.Fatalf("expected clean status with replacement object, got %q", status)
	}

	bad := setupConRun(t, root, env, setupConRunOpts{}, "refresh", "--check")
	if bad.ExitCode == 0 {
		t.Fatalf("expected replacement object forgery to be rejected")
	}
	if !strings.Contains(bad.Stderr, "third_party/keroack/infra worktree is not clean") {
		t.Fatalf("expected unclean worktree diagnostic in stderr:\n%s", bad.Stderr)
	}
	if got := setupConLog(t, tmpDir); len(got) != 0 {
		t.Fatalf("expected empty setup log, got %q", got)
	}
}
