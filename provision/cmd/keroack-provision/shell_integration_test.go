package main_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/keroack/infra/internal/infratest"
	"github.com/keroack/infra/provision/internal/catalog"
)

func shellIntRequireRedirectableHome(t testing.TB) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the Windows engine ignores a redirected HOME")
	}
}

var shellIntResolveEngineCache = sync.OnceValue(func() string {
	if val := os.Getenv("KEROACK_ENGINE_CACHE"); val != "" {
		return val
	}
	root, err := infratest.FindRepoRoot()
	if err != nil {
		return ""
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		return ""
	}
	cmd := exec.Command(sh, filepath.Join(root, "install.sh"), "engine-path")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	enginePath := strings.TrimSpace(string(out))
	if enginePath == "" {
		return ""
	}
	return filepath.Dir(filepath.Dir(enginePath))
})

func shellIntHost(t testing.TB) (string, map[string]string) {
	t.Helper()
	home := filepath.Join(t.TempDir(), "developer home with spaces")
	data := filepath.Join(home, "share")
	config := filepath.Join(home, "config")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", data, err)
	}
	env := map[string]string{}
	for _, name := range []string{"PATH", "PATHEXT", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "WINDIR", "KEROACK_ENGINE_CACHE"} {
		if val, ok := os.LookupEnv(name); ok {
			env[name] = val
		}
	}
	if env["KEROACK_ENGINE_CACHE"] == "" {
		if cache := shellIntResolveEngineCache(); cache != "" {
			env["KEROACK_ENGINE_CACHE"] = cache
		}
	}
	env["HOME"] = home
	env["XDG_DATA_HOME"] = data
	env["XDG_CONFIG_HOME"] = config
	env["XDG_STATE_HOME"] = filepath.Join(home, "state")
	env["XDG_CACHE_HOME"] = filepath.Join(home, "cache")
	return home, env
}

func shellIntPlatformArtifactID(t testing.TB) string {
	t.Helper()
	var arch string
	switch runtime.GOARCH {
	case "amd64":
		arch = "x64"
	case "arm64":
		arch = "arm64"
	default:
		t.Fatalf("unsupported test architecture: %s", runtime.GOARCH)
	}
	system := "linux"
	switch runtime.GOOS {
	case "windows":
		system = "windows"
	case "darwin":
		system = "macos"
	}
	return fmt.Sprintf("direnv-%s-%s", system, arch)
}

func shellIntVerifiedPinnedDirenv(t testing.TB) string {
	t.Helper()
	cat := infratest.LoadCatalog(t)
	wantVersion := cat.Package(t, "direnv").EffectivePin("linux-x64")
	executable, err := exec.LookPath("direnv")
	if err != nil {
		t.Fatalf("direnv %s is required: %v", wantVersion, err)
	}
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil {
		resolved = executable
	}
	selected := cat.Artifact(t, shellIntPlatformArtifactID(t))
	if got := infratest.FileSHA256(t, resolved); got != selected.SHA256 {
		t.Fatalf("direnv sha256 = %s, want %s", got, selected.SHA256)
	}
	res := infratest.TryCmd(t, infratest.CmdOptions{Dir: infratest.RepoRoot(t)}, executable, "version")
	if res.ExitCode != 0 {
		t.Fatalf("direnv version failed (%d): %s", res.ExitCode, res.Stderr)
	}
	if strings.TrimSpace(res.Stdout) != wantVersion {
		t.Fatalf("direnv version = %q, want %q", strings.TrimSpace(res.Stdout), wantVersion)
	}
	return resolved
}

func shellIntHostPackages(home string) string {
	return filepath.Join(home, "share", "keroack", "packages")
}

func shellIntPrimaryProfile(home string) (string, string) {
	if runtime.GOOS == "darwin" {
		return filepath.Join(home, ".zshrc"), "zsh"
	}
	return filepath.Join(home, ".bashrc"), "bash"
}

func shellIntSeedInstalledDirenv(t testing.TB, packages string) string {
	t.Helper()
	raw := infratest.LoadCatalogRaw(t)
	cat, err := catalog.Load(infratest.RepoPath(t, "provision", "catalog.json"))
	if err != nil {
		t.Fatalf("catalog.Load: %v", err)
	}
	artID := shellIntPlatformArtifactID(t)
	selected, ok := cat.Artifacts[artID]
	if !ok {
		t.Fatalf("artifact %q not found", artID)
	}
	pkg, ok := cat.Packages["direnv"]
	if !ok {
		t.Fatalf("package direnv not found")
	}
	pin := ""
	if pkg.Pin != nil {
		pin = *pkg.Pin
	}
	root := filepath.Join(packages, "direnv", pin)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", root, err)
	}
	direnvSrc := shellIntVerifiedPinnedDirenv(t)
	data, err := os.ReadFile(direnvSrc)
	if err != nil {
		t.Fatalf("read %s: %v", direnvSrc, err)
	}
	srcInfo, err := os.Stat(direnvSrc)
	if err != nil {
		t.Fatalf("stat %s: %v", direnvSrc, err)
	}
	executable := filepath.Join(root, *selected.InstalledExecutable)
	infratest.WriteFile(t, executable, data, srcInfo.Mode().Perm())
	infratest.WriteFile(t, filepath.Join(root, "receipt"), []byte(selected.SHA256+"\n"), 0o644)

	// Verify platform_bindings keys match expected schema fields.
	var rawBinding map[string]any
	for _, entry := range raw["packages"].([]any) {
		p := entry.(map[string]any)
		if p["id"] == "direnv" {
			rawBinding = p["platform_bindings"].(map[string]any)[selected.Platform].(map[string]any)
			break
		}
	}
	bindingFields := []string{
		"backend", "install_ids", "environment_activation", "observe_id",
		"installer_profile", "install_scope", "docker_apt_repository", "disk_destinations",
	}
	if len(rawBinding) != len(bindingFields) {
		t.Fatalf("binding keys = %v, want %v", rawBinding, bindingFields)
	}
	for _, field := range bindingFields {
		if _, ok := rawBinding[field]; !ok {
			t.Fatalf("binding missing field %q", field)
		}
	}

	encoded, err := json.Marshal(struct {
		Version         string
		Probe           catalog.Probe
		Binding         catalog.PlatformBinding
		Artifacts       []catalog.Artifact
		GeneratedCaches []catalog.GeneratedCachePolicy
	}{pin, pkg.Probe, pkg.PlatformBindings[selected.Platform], []catalog.Artifact{selected}, pkg.GeneratedCaches})
	if err != nil {
		t.Fatalf("marshal identity: %v", err)
	}
	identitySum := sha256.Sum256(encoded)

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("readdir %s: %v", root, err)
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	type ownerFile struct {
		Path   string `json:"path"`
		Mode   uint32 `json:"mode"`
		Digest string `json:"digest"`
	}
	files := make([]ownerFile, 0, len(entries))
	for _, entry := range entries {
		p := filepath.Join(root, entry.Name())
		info, err := os.Stat(p)
		if err != nil {
			t.Fatalf("stat %s: %v", p, err)
		}
		files = append(files, ownerFile{
			Path:   entry.Name(),
			Mode:   uint32(info.Mode().Perm()),
			Digest: infratest.FileSHA256(t, p),
		})
	}
	owner := struct {
		Schema      int         `json:"schema"`
		Package     string      `json:"package"`
		Unit        string      `json:"unit"`
		Platform    string      `json:"platform"`
		Version     string      `json:"version"`
		Identity    string      `json:"identity"`
		Transaction string      `json:"transaction"`
		Files       []ownerFile `json:"files"`
	}{
		Schema:      2,
		Package:     "direnv",
		Unit:        "direnv",
		Platform:    selected.Platform,
		Version:     pin,
		Identity:    hex.EncodeToString(identitySum[:]),
		Transaction: "shell-integration-fixture",
		Files:       files,
	}
	ownerBytes, err := json.Marshal(owner)
	if err != nil {
		t.Fatalf("marshal owner: %v", err)
	}
	ownerBytes = append(ownerBytes, '\n')
	infratest.WriteFile(t, filepath.Join(root, ".keroack-managed.json"), ownerBytes, 0o644)
	return root
}

func shellIntInvoke(t testing.TB, env map[string]string, cwd string) infratest.CmdResult {
	t.Helper()
	return infratest.TryEngineOpts(t, infratest.CmdOptions{
		Dir:     cwd,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}, "install", "direnv")
}

func shellIntInstall(t testing.TB, env map[string]string, cwd string) infratest.CmdResult {
	t.Helper()
	res := shellIntInvoke(t, env, cwd)
	if res.ExitCode != 0 {
		t.Fatalf("engine failed (%d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	return res
}

func TestHeavyShellIntCommittedEnvironmentCommandAndDirenvLoaderArePassive(t *testing.T) {
	shellIntRequireRedirectableHome(t)
	home, env := shellIntHost(t)
	root := shellIntSeedInstalledDirenv(t, shellIntHostPackages(home))
	before := infratest.TreeDigest(t, home)
	tmpDir := t.TempDir()

	res := infratest.TryEngineOpts(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}, "env")
	if res.ExitCode != 0 {
		t.Fatalf("engine env failed (%d): %s", res.ExitCode, res.Stderr)
	}
	var exported struct {
		Paths      []string `json:"paths"`
		WatchFiles []string `json:"watch_files"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &exported); err != nil {
		t.Fatalf("unmarshal env: %v", err)
	}
	if !slices.Contains(exported.Paths, root) {
		t.Fatalf("exported paths %v missing %s", exported.Paths, root)
	}
	if !slices.Contains(exported.WatchFiles, filepath.Join(root, "receipt")) {
		t.Fatalf("exported watch_files %v missing receipt", exported.WatchFiles)
	}
	if infratest.TreeDigest(t, home) != before {
		t.Fatalf("engine env mutated home")
	}

	bash := infratest.RequireBash(t)
	launcher := infratest.RepoPath(t, "provision", "packages.sh")
	script := fmt.Sprintf("packages=\"$(bash %s env --format sh)\" || exit 1\neval \"$packages\"\ncommand -v direnv\n",
		infratest.ShellQuote(launcher))
	loaded := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}, bash, "--noprofile", "--norc", "-c", script)
	if loaded.ExitCode != 0 {
		t.Fatalf("packages.sh env --format sh failed (%d): %s", loaded.ExitCode, loaded.Stderr)
	}
	if strings.TrimSpace(loaded.Stdout) != filepath.Join(root, "direnv") {
		t.Fatalf("command -v direnv = %q, want %q", strings.TrimSpace(loaded.Stdout), filepath.Join(root, "direnv"))
	}
	if infratest.TreeDigest(t, home) != before {
		t.Fatalf("packages.sh env mutated home")
	}

	var rootState string
	for _, p := range exported.WatchFiles {
		if strings.HasPrefix(filepath.Base(p), "root-overrides-") {
			rootState = p
			break
		}
	}
	if rootState == "" {
		t.Fatalf("root-overrides-* not found in watch_files %v", exported.WatchFiles)
	}
	infratest.WriteText(t, rootState, "{malformed\n")
	before = infratest.TreeDigest(t, home)
	rejected := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}, bash, "--noprofile", "--norc", "-c", script)
	if rejected.ExitCode != 1 {
		t.Fatalf("expected exit 1 for malformed root-overrides, got %d", rejected.ExitCode)
	}
	if !strings.Contains(rejected.Stderr, "error:") {
		t.Fatalf("stderr %q missing error:", rejected.Stderr)
	}
	reported := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}, bash, launcher, "env", "--format", "direnv")
	if reported.ExitCode != 0 {
		t.Fatalf("env --format direnv failed (%d): %s", reported.ExitCode, reported.Stderr)
	}
	firstLine, _, _ := strings.Cut(reported.Stdout, "\n")
	if !strings.Contains(firstLine, infratest.ShellQuote(rootState)) {
		t.Fatalf("first line %q missing watched %q", firstLine, infratest.ShellQuote(rootState))
	}
	if !strings.Contains(reported.Stdout, "log_status 'package defaults unavailable") {
		t.Fatalf("stdout %q missing log_status", reported.Stdout)
	}
	if infratest.TreeDigest(t, home) != before {
		t.Fatalf("broken state check mutated home")
	}
}

func TestHeavyShellIntForgedDirenvReceiptIsRejectedWithoutMutation(t *testing.T) {
	shellIntRequireRedirectableHome(t)
	home, env := shellIntHost(t)
	cat := infratest.LoadCatalog(t)
	selected := cat.Artifact(t, shellIntPlatformArtifactID(t))
	pin := cat.Package(t, "direnv").EffectivePin("linux-x64")
	root := filepath.Join(shellIntHostPackages(home), "direnv", pin)
	executable := filepath.Join(root, *selected.InstalledExecutable)
	infratest.WriteExecutable(t, executable, "#!/bin/sh\nexit 0\n")
	receipt := filepath.Join(root, "receipt")
	infratest.WriteFile(t, receipt, []byte(strings.Repeat("0", 64)+"\n"), 0o644)
	exeBefore, _ := os.ReadFile(executable)
	recBefore, _ := os.ReadFile(receipt)

	res := shellIntInvoke(t, env, infratest.RepoRoot(t))
	if res.ExitCode == 0 {
		t.Fatalf("expected forged receipt to fail")
	}
	if !strings.Contains(res.Stdout+res.Stderr, "unowned managed root") {
		t.Fatalf("output missing 'unowned managed root': stdout=%q stderr=%q", res.Stdout, res.Stderr)
	}
	if got, _ := os.ReadFile(executable); !bytes.Equal(got, exeBefore) {
		t.Fatalf("executable mutated")
	}
	if got, _ := os.ReadFile(receipt); !bytes.Equal(got, recBefore) {
		t.Fatalf("receipt mutated")
	}
	for _, profile := range []string{".bashrc", ".bash_profile", ".zshrc"} {
		if _, err := os.Stat(filepath.Join(home, profile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("profile %s should not exist", profile)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "config", "direnv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config/direnv should not exist")
	}
}

func TestHeavyShellIntInstalledDirenvPublishesHookButNotConfiguration(t *testing.T) {
	shellIntRequireRedirectableHome(t)
	home, env := shellIntHost(t)
	root := shellIntSeedInstalledDirenv(t, shellIntHostPackages(home))

	shellIntInstall(t, env, infratest.RepoRoot(t))

	profilePath, shellName := shellIntPrimaryProfile(home)
	profile := infratest.ReadText(t, profilePath)
	for _, want := range []string{
		"# >>> keroack direnv >>>",
		"# <<< keroack direnv <<<",
		root,
		fmt.Sprintf(`eval "$('%s' hook %s)"`, filepath.Join(root, "direnv"), shellName),
	} {
		if !strings.Contains(profile, want) {
			t.Fatalf("profile missing %q:\n%s", want, profile)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "config", "direnv", "direnv.toml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("install should not write direnv.toml")
	}
}

func TestHeavyShellIntDirenvStartsBashConfigApplyNamesNotOnePlantedOnPath(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux's /bin/bash is verified")
	}
	home, env := shellIntHost(t)
	direnvBin := shellIntVerifiedPinnedDirenv(t)
	tmpDir := t.TempDir()
	applied := infratest.TryEngineOpts(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: env,
		Timeout: 60 * time.Second,
	}, "config", "apply")
	if applied.ExitCode != 0 {
		t.Fatalf("config apply failed (%d): %s", applied.ExitCode, applied.Stderr)
	}
	project := filepath.Join(tmpDir, "project")
	venvBin := filepath.Join(project, ".venv", "bin")
	infratest.WriteText(t, filepath.Join(project, ".envrc"), "export ENVRC_PROBE=loaded\n")
	planted := filepath.Join(tmpDir, "planted-ran")
	infratest.WriteStub(t, venvBin, "bash", fmt.Sprintf("#!/bin/sh\n: > %s\nexec /bin/bash \"$@\"\n", infratest.ShellQuote(planted)))
	infratest.RunCmd(t, infratest.CmdOptions{Dir: project, FullEnv: env}, direnvBin, "allow", ".")

	envWithVenv := maps.Clone(env)
	envWithVenv["PATH"] = venvBin + string(os.PathListSeparator) + env["PATH"]
	loaded := infratest.TryCmd(t, infratest.CmdOptions{
		Dir:     project,
		FullEnv: envWithVenv,
		Timeout: 30 * time.Second,
	}, direnvBin, "export", "json")
	if loaded.ExitCode != 0 {
		t.Fatalf("direnv export json failed (%d): %s", loaded.ExitCode, loaded.Stderr)
	}
	var exported map[string]any
	if err := json.Unmarshal([]byte(loaded.Stdout), &exported); err != nil {
		t.Fatalf("unmarshal direnv export: %v", err)
	}
	if exported["ENVRC_PROBE"] != "loaded" {
		t.Fatalf("ENVRC_PROBE = %v, want loaded", exported["ENVRC_PROBE"])
	}
	if _, err := os.Stat(planted); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("planted bash on PATH ran")
	}
	cfg := infratest.ReadTOMLMap(t, filepath.Join(home, "config", "direnv", "direnv.toml"))
	globalCfg, _ := cfg["global"].(map[string]any)
	if globalCfg["bash_path"] != "/bin/bash" {
		t.Fatalf("direnv.toml global.bash_path = %v, want /bin/bash", globalCfg["bash_path"])
	}
}

func TestHeavyShellIntDirenvAllowAdmitsDirectoryAndNotSibling(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux's /bin/bash is verified")
	}
	_, env := shellIntHost(t)
	direnvBin := shellIntVerifiedPinnedDirenv(t)
	tmpDir := t.TempDir()
	work := filepath.Join(tmpDir, "work")
	sibling := filepath.Join(tmpDir, "work-old")
	applyEnv := maps.Clone(env)
	applyEnv["KEROACK_DIRENV_ALLOW"] = work
	applied := infratest.TryEngineOpts(t, infratest.CmdOptions{
		Dir:     tmpDir,
		FullEnv: applyEnv,
		Timeout: 60 * time.Second,
	}, "config", "apply")
	if applied.ExitCode != 0 {
		t.Fatalf("config apply failed (%d): %s", applied.ExitCode, applied.Stderr)
	}
	results := map[string]infratest.CmdResult{}
	for _, dir := range []string{work, sibling} {
		infratest.WriteText(t, filepath.Join(dir, ".envrc"), "export ENVRC_PROBE=loaded\n")
		results[dir] = infratest.TryCmd(t, infratest.CmdOptions{
			Dir:     dir,
			FullEnv: env,
			Timeout: 30 * time.Second,
		}, direnvBin, "export", "json")
	}
	if results[work].ExitCode != 0 {
		t.Fatalf("work direnv export failed (%d): %s", results[work].ExitCode, results[work].Stderr)
	}
	var workDoc map[string]any
	if err := json.Unmarshal([]byte(results[work].Stdout), &workDoc); err != nil {
		t.Fatalf("unmarshal work export: %v", err)
	}
	if workDoc["ENVRC_PROBE"] != "loaded" {
		t.Fatalf("work ENVRC_PROBE = %v, want loaded", workDoc["ENVRC_PROBE"])
	}
	siblingOut := strings.TrimSpace(results[sibling].Stdout)
	if siblingOut != "" {
		var sibDoc map[string]any
		if err := json.Unmarshal([]byte(siblingOut), &sibDoc); err != nil {
			t.Fatalf("unmarshal sibling export: %v", err)
		}
		if _, ok := sibDoc["ENVRC_PROBE"]; ok {
			t.Fatalf("sibling should not have loaded ENVRC_PROBE")
		}
	}
	wantBlocked := fmt.Sprintf("%s is blocked", filepath.Join(sibling, ".envrc"))
	if !strings.Contains(results[sibling].Stderr, wantBlocked) {
		t.Fatalf("sibling stderr %q missing %q", results[sibling].Stderr, wantBlocked)
	}
}

func TestHeavyShellIntPublicationConvergesOnAlreadyHookedProfile(t *testing.T) {
	shellIntRequireRedirectableHome(t)
	home, env := shellIntHost(t)
	shellIntSeedInstalledDirenv(t, shellIntHostPackages(home))

	repoRoot := infratest.RepoRoot(t)
	shellIntInstall(t, env, repoRoot)
	profilePath, _ := shellIntPrimaryProfile(home)
	first := infratest.ReadText(t, profilePath)
	shellIntInstall(t, env, repoRoot)
	second := infratest.ReadText(t, profilePath)

	if first != second {
		t.Fatalf("profile did not converge:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
	if count := strings.Count(first, "# >>> keroack direnv >>>"); count != 1 {
		t.Fatalf("hook block count = %d, want 1", count)
	}
}

func TestHeavyShellIntPublicationPreservesUnrelatedProfileContent(t *testing.T) {
	shellIntRequireRedirectableHome(t)
	home, env := shellIntHost(t)
	shellIntSeedInstalledDirenv(t, shellIntHostPackages(home))
	profilePath, _ := shellIntPrimaryProfile(home)
	infratest.WriteText(t, profilePath, "alias ll='ls -l'\nexport EDITOR=vi\n")

	shellIntInstall(t, env, infratest.RepoRoot(t))

	profile := infratest.ReadText(t, profilePath)
	for _, want := range []string{"alias ll='ls -l'", "export EDITOR=vi", "# >>> keroack direnv >>>"} {
		if !strings.Contains(profile, want) {
			t.Fatalf("profile missing %q:\n%s", want, profile)
		}
	}
}

func TestHeavyShellIntGitHubPublisherUsesHostLayoutWithoutRunnerIdentity(t *testing.T) {
	shellIntRequireRedirectableHome(t)
	home, env := shellIntHost(t)
	events := filepath.Join(t.TempDir(), "events")
	githubEnv := filepath.Join(events, "env")
	githubPath := filepath.Join(events, "path")
	infratest.WriteFile(t, githubEnv, nil, 0o644)
	infratest.WriteFile(t, githubPath, nil, 0o644)
	env["GITHUB_ACTIONS"] = "true"
	env["GITHUB_ENV"] = githubEnv
	env["GITHUB_PATH"] = githubPath
	root := shellIntSeedInstalledDirenv(t, shellIntHostPackages(home))

	shellIntInstall(t, env, infratest.RepoRoot(t))

	if got := infratest.ReadText(t, githubPath); got != root+"\n" {
		t.Fatalf("GITHUB_PATH = %q, want %q", got, root+"\n")
	}
	if got := infratest.ReadText(t, githubEnv); got != "" {
		t.Fatalf("GITHUB_ENV = %q, want empty", got)
	}
	for _, profile := range []string{".bashrc", ".bash_profile", ".zshrc"} {
		if _, err := os.Stat(filepath.Join(home, profile)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("profile %s should not exist in GitHub mode", profile)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "config", "direnv")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("config/direnv should not exist in GitHub mode")
	}
}

func TestShellIntCatalogBindsDirenvShellHooks(t *testing.T) {
	t.Parallel()
	cat := infratest.LoadCatalog(t)
	bindings := cat.Package(t, "direnv").PlatformBindings
	if len(bindings) == 0 {
		t.Fatalf("direnv has no platform_bindings")
	}
	for platformID, binding := range bindings {
		if binding["environment_activation"] != "direnv-shell-hooks" {
			t.Fatalf("direnv platform_bindings[%s].environment_activation = %v, want direnv-shell-hooks", platformID, binding["environment_activation"])
		}
	}
}
