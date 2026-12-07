package contract_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/keroack/infra/internal/infratest"
)

const psLintAnalyzerStub = "function Invoke-ScriptAnalyzer { param([string] $Path, [string[]] $Severity) }\n"

const psLintSaveModuleStub = `function Install-Module {
  [CmdletBinding(SupportsShouldProcess)]
  param([string] $Name, [string] $RequiredVersion, [string] $Repository,
    [string] $Scope, [switch] $Force)
  throw "Installed $Name for $Scope instead of using the download cache"
}
function Save-Module {
  [CmdletBinding()]
  param([string] $Name, [string] $RequiredVersion, [string] $Repository, [string] $Path,
    [switch] $Force)
  Add-Content -LiteralPath $env:SAVE_MODULE_CALLS -Value "$Name $RequiredVersion $Repository"
  $directory = Join-Path -Path $Path -ChildPath "$Name/$RequiredVersion"
  $null = New-Item -ItemType Directory -Force -Path $directory
  Set-Content -LiteralPath (Join-Path -Path $directory -ChildPath "$Name.psm1") -Value (
    'function Invoke-ScriptAnalyzer { param([string] $Path, [string[]] $Severity) }')
  Set-Content -LiteralPath (Join-Path -Path $directory -ChildPath "$Name.psd1") -Value (
    "@{ ModuleVersion = '$RequiredVersion'; RootModule = '$Name.psm1' }")
}
`

type psLintPythonResult struct {
	exe string
	err error
}

var psLintResolvePython = sync.OnceValue(func() psLintPythonResult {
	root, err := infratest.FindRepoRoot()
	if err != nil {
		return psLintPythonResult{err: err}
	}
	hasPreCommit := func(py string) bool {
		return exec.Command(py, "-c", "import pre_commit").Run() == nil
	}
	venvPy := filepath.Join(root, ".venv", "bin", "python")
	if runtime.GOOS == "windows" {
		venvPy = filepath.Join(root, ".venv", "Scripts", "python.exe")
	}
	if _, err := os.Stat(venvPy); err == nil && hasPreCommit(venvPy) {
		return psLintPythonResult{exe: venvPy}
	}
	for _, name := range []string{"python3", "python"} {
		if path, err := exec.LookPath(name); err == nil && hasPreCommit(path) {
			return psLintPythonResult{exe: path}
		}
	}
	if uvPath, err := exec.LookPath("uv"); err == nil {
		cmd := exec.Command(uvPath, "run", "--directory", root, "--locked", "--offline", "python", "-c", "import sys, pre_commit; print(sys.executable)")
		if out, err := cmd.Output(); err == nil {
			py := strings.TrimSpace(string(out))
			if py != "" {
				return psLintPythonResult{exe: py}
			}
		}
	}
	return psLintPythonResult{err: errors.New("no Python interpreter with pre_commit installed was found")}
})

func psLintPython(t *testing.T) string {
	t.Helper()
	res := psLintResolvePython()
	if res.err != nil {
		t.Fatal(res.err)
	}
	return res.exe
}

func psLintWriteModule(t *testing.T, root, name, version, body string) {
	t.Helper()
	dir := filepath.Join(root, name, version)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", dir, err)
	}
	infratest.WriteText(t, filepath.Join(dir, name+".psm1"), body)
	infratest.WriteText(t, filepath.Join(dir, name+".psd1"),
		fmt.Sprintf("@{ ModuleVersion = '%s'; RootModule = '%s.psm1' }\n", version, name))
}

func psLintPrepareHook(t *testing.T, tmpDir, profile string) (string, map[string]string) {
	t.Helper()
	infratest.RequireExecutable(t, "pwsh", "PowerShell is required for the lint hook")

	source := infratest.RepoPath(t, ".pre-commit-config.yaml")
	if profile != "root" {
		source = infratest.RenderedPreCommit(t, profile)
	}
	cfg := infratest.ReadYAML[map[string]any](t, source)
	var hook map[string]any
	for _, rawRepo := range cfg["repos"].([]any) {
		repo := rawRepo.(map[string]any)
		for _, rawHook := range repo["hooks"].([]any) {
			h := rawHook.(map[string]any)
			if h["id"] == "psscriptanalyzer" {
				hook = h
				break
			}
		}
		if hook != nil {
			break
		}
	}
	if hook == nil {
		t.Fatalf("psscriptanalyzer hook not found in %s", source)
	}

	project := filepath.Join(tmpDir, "project with spaces")
	if err := os.MkdirAll(project, 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", project, err)
	}
	runnerSrc := infratest.RepoPath(t, "tools", "cmd", "project", "lint-powershell.ps1")
	destDir := filepath.Join(project, "tools", "cmd", "project")
	if profile != "root" {
		destDir = filepath.Join(project, "third_party", "keroack", "infra", "tools", "cmd", "project")
	}
	infratest.WriteText(t, filepath.Join(destDir, "lint-powershell.ps1"), infratest.ReadText(t, runnerSrc))

	// PowerShell prepends user module directories at startup, even with PSModulePath set.
	infratest.WriteText(t, filepath.Join(project, "isolate-modules.ps1"),
		"$env:PSModulePath = $env:PSSCRIPTANALYZER_TEST_MODULES + "+
			"[IO.Path]::PathSeparator + (Join-Path -Path $PSHOME -ChildPath 'Modules')\n"+
			"$runner = $args[0]\n"+
			"$arguments = $args[1..($args.Count - 1)]\n"+
			"& $runner @arguments\n"+
			"exit $LASTEXITCODE\n")

	entry, _ := hook["entry"].(string)
	hook["entry"] = strings.Replace(entry, "-File ", "-File isolate-modules.ps1 ", 1)
	renderedCfg := map[string]any{
		"default_stages": cfg["default_stages"],
		"repos": []map[string]any{
			{"repo": "local", "hooks": []map[string]any{hook}},
		},
	}
	yamlBytes, err := yaml.Marshal(renderedCfg)
	if err != nil {
		t.Fatalf("marshal pre-commit config: %v", err)
	}
	infratest.WriteFile(t, filepath.Join(project, ".pre-commit-config.yaml"), yamlBytes, 0o644)
	infratest.Git(t, project, "init", "-q")

	modules := filepath.Join(tmpDir, "modules")
	if err := os.MkdirAll(modules, 0o755); err != nil {
		t.Fatalf("mkdir modules: %v", err)
	}
	env := infratest.MergeEnv(infratest.BaseEnv(t), map[string]string{
		"PSSCRIPTANALYZER_TEST_MODULES": modules,
		"PRE_COMMIT_HOME":               filepath.Join(tmpDir, "pre-commit cache"),
	})
	// Local CI's jobs carry the machine's download cache, where the real analyzer may wait.
	delete(env, "KEROACK_DOWNLOAD_CACHE")
	return project, env
}

func psLintRunHook(t *testing.T, project string, env map[string]string, umaskZero bool) infratest.CmdResult {
	t.Helper()
	py := psLintPython(t)
	opts := infratest.CmdOptions{
		Dir:     project,
		FullEnv: env,
		Timeout: 30 * time.Second,
	}
	if umaskZero && runtime.GOOS != "windows" {
		return infratest.TryCmd(t, opts, "sh", "-c", `umask 0 && exec "$@"`, "sh", py, "-m", "pre_commit", "run", "psscriptanalyzer", "--all-files")
	}
	return infratest.TryCmd(t, opts, py, "-m", "pre_commit", "run", "psscriptanalyzer", "--all-files")
}

func TestHeavyPsLintHookSelectsFilesAndRejectsFindings(t *testing.T) {
	for _, profile := range []string{"root", "python", "dart", "flutter"} {
		t.Run(profile, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := psLintPrepareHook(t, tmpDir, profile)
			psLintWriteModule(t, filepath.Join(tmpDir, "modules"), "PSScriptAnalyzer", "1.25.0",
				`function Invoke-ScriptAnalyzer {
  [CmdletBinding()]
  param([string] $Path, [string[]] $Severity)
  if ($Severity.Count -ne 2 -or 'Warning' -cnotin $Severity -or 'Error' -cnotin $Severity) {
    throw 'Expected Warning and Error severities'
  }
  $resolved = (Resolve-Path -Path $Path).ProviderPath
  foreach ($line in Get-Content -LiteralPath $resolved -Encoding utf8) {
    if ($line -cin @('Warning', 'Error')) {
      [PSCustomObject] @{ ScriptPath = $resolved; Line = 1; Severity = $line;
        RuleName = 'FixtureRule'; Message = "fixture $line" }
    }
  }
}
`)
			psLintWriteModule(t, filepath.Join(tmpDir, "modules"), "PSScriptAnalyzer", "99.0.0",
				"function Invoke-ScriptAnalyzer { throw 'Loaded the wrong analyzer version' }\n")

			files := map[string]string{
				"script [with spaces].ps1": "'clean'\n",
				"-option.psm1":             "'clean'\n",
				"settings.psd1":            "'clean'\n",
				"UPPER.PS1":                "'clean'\n",
				"unrelated.txt":            "Error\n",
			}
			names := make([]string, 0, len(files))
			for name, content := range files {
				infratest.WriteText(t, filepath.Join(project, name), content)
				names = append(names, name)
			}
			slices.Sort(names)
			infratest.Git(t, project, append([]string{"add", "--"}, names...)...)

			if profile == "root" {
				res := psLintRunHook(t, project, env, false)
				if res.ExitCode != 0 {
					t.Fatalf("clean run failed (exit %d):\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
				}
			}

			for _, name := range names {
				if name != "unrelated.txt" {
					infratest.WriteText(t, filepath.Join(project, name), "Warning\nError\n")
				}
			}
			before := make(map[string][]byte, len(names))
			for _, name := range names {
				data, err := os.ReadFile(filepath.Join(project, name))
				if err != nil {
					t.Fatalf("read %s: %v", name, err)
				}
				before[name] = data
			}

			res := psLintRunHook(t, project, env, false)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1 on findings, got %d:\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			for _, name := range names {
				hasFinding := strings.Contains(res.Stdout, name+":1:")
				wantFinding := name != "unrelated.txt"
				if hasFinding != wantFinding {
					t.Fatalf("file %q finding present=%v, want %v:\n%s", name, hasFinding, wantFinding, res.Stdout)
				}
			}
			if !strings.Contains(res.Stdout, "Warning FixtureRule: fixture Warning") {
				t.Fatalf("missing warning diagnostic:\n%s", res.Stdout)
			}
			if !strings.Contains(res.Stdout, "Error FixtureRule: fixture Error") {
				t.Fatalf("missing error diagnostic:\n%s", res.Stdout)
			}
			for _, name := range names {
				after, err := os.ReadFile(filepath.Join(project, name))
				if err != nil {
					t.Fatalf("re-read %s: %v", name, err)
				}
				if !bytes.Equal(after, before[name]) {
					t.Fatalf("hook modified %s", name)
				}
			}
		})
	}
}

func TestHeavyPsLintHookReportsSetupAndSyntaxFailures(t *testing.T) {
	cases := []struct {
		name       string
		content    string
		diagnostic string
	}{
		{"unavailable", "'clean'\n", "Unavailable: PSScriptAnalyzer 1.25.0 from PSGallery for CurrentUser"},
		{"syntax-error", "function {\n", "PowerShell syntax error in sample.ps1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			project, env := psLintPrepareHook(t, tmpDir, "root")
			psLintWriteModule(t, filepath.Join(tmpDir, "modules"), "PSScriptAnalyzer", "99.0.0",
				"function Invoke-ScriptAnalyzer { throw 'Loaded the wrong analyzer version' }\n")
			psLintWriteModule(t, filepath.Join(tmpDir, "modules"), "PowerShellGet", "99.0.0",
				`function Install-Module {
  [CmdletBinding(SupportsShouldProcess)]
  param([string] $Name, [string] $RequiredVersion, [string] $Repository,
    [string] $Scope, [switch] $Force)
  throw "Unavailable: $Name $RequiredVersion from $Repository for $Scope"
}
`)
			source := filepath.Join(project, "sample.ps1")
			infratest.WriteText(t, source, tc.content)
			infratest.Git(t, project, "add", "--", "sample.ps1")

			res := psLintRunHook(t, project, env, false)
			if res.ExitCode != 1 {
				t.Fatalf("expected exit 1, got %d:\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
			}
			if !strings.Contains(res.Stdout, tc.diagnostic) {
				t.Fatalf("stdout missing %q:\n%s", tc.diagnostic, res.Stdout)
			}
			if strings.Contains(res.Stdout, "Loaded the wrong analyzer version") {
				t.Fatalf("wrong analyzer version loaded:\n%s", res.Stdout)
			}
			if got := infratest.ReadText(t, source); got != tc.content {
				t.Fatalf("sample.ps1 was modified: got %q, want %q", got, tc.content)
			}
		})
	}
}

func TestHeavyPsLintHookTakesAnalyzerFromSharedDownloadCache(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := psLintPrepareHook(t, tmpDir, "root")
	cache := filepath.Join(tmpDir, "downloads")
	psLintWriteModule(t, filepath.Join(cache, "powershell-modules"), "PSScriptAnalyzer", "1.25.0", psLintAnalyzerStub)
	psLintWriteModule(t, filepath.Join(tmpDir, "modules"), "PowerShellGet", "99.0.0", psLintSaveModuleStub)
	calls := filepath.Join(tmpDir, "calls.txt")
	env["KEROACK_DOWNLOAD_CACHE"] = cache
	env["SAVE_MODULE_CALLS"] = calls

	infratest.WriteText(t, filepath.Join(project, "clean.ps1"), "'clean'\n")
	infratest.Git(t, project, "add", "--", "clean.ps1")
	res := psLintRunHook(t, project, env, false)
	if res.ExitCode != 0 {
		t.Fatalf("expected exit 0, got %d:\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
	}
	if _, err := os.Stat(calls); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Save-Module should not have been called when cached (err=%v)", err)
	}
}

func TestHeavyPsLintHookSavesMissingAnalyzerIntoCacheOnce(t *testing.T) {
	tmpDir := t.TempDir()
	project, env := psLintPrepareHook(t, tmpDir, "root")
	cache := filepath.Join(tmpDir, "downloads")
	psLintWriteModule(t, filepath.Join(tmpDir, "modules"), "PowerShellGet", "99.0.0", psLintSaveModuleStub)
	calls := filepath.Join(tmpDir, "calls.txt")
	env["KEROACK_DOWNLOAD_CACHE"] = cache
	env["SAVE_MODULE_CALLS"] = calls

	infratest.WriteText(t, filepath.Join(project, "clean.ps1"), "'clean'\n")
	infratest.Git(t, project, "add", "--", "clean.ps1")
	for range 2 {
		// act's containers run with an open umask; code others could rewrite must not load.
		res := psLintRunHook(t, project, env, true)
		if res.ExitCode != 0 {
			t.Fatalf("expected exit 0, got %d:\n%s\n%s", res.ExitCode, res.Stdout, res.Stderr)
		}
	}
	gotCalls := strings.Split(strings.TrimSuffix(strings.ReplaceAll(infratest.ReadText(t, calls), "\r\n", "\n"), "\n"), "\n")
	wantCalls := []string{"PSScriptAnalyzer 1.25.0 PSGallery"}
	if !reflect.DeepEqual(gotCalls, wantCalls) {
		t.Fatalf("Save-Module calls = %#v, want %#v", gotCalls, wantCalls)
	}
	modRoot := filepath.Join(cache, "powershell-modules")
	psd1 := filepath.Join(modRoot, "PSScriptAnalyzer", "1.25.0", "PSScriptAnalyzer.psd1")
	if info, err := os.Stat(psd1); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("expected saved manifest %s: err=%v info=%v", psd1, err, info)
	}
	if runtime.GOOS != "windows" {
		var writable []string
		err := filepath.WalkDir(modRoot, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			info, err := os.Stat(path)
			if err != nil {
				return err
			}
			if info.Mode().Perm()&0o022 != 0 {
				writable = append(writable, fmt.Sprintf("%s (%o)", path, info.Mode().Perm()))
			}
			return nil
		})
		if err != nil {
			t.Fatalf("walk %s: %v", modRoot, err)
		}
		if len(writable) != 0 {
			t.Fatalf("found group/other-writable cached module paths: %v", writable)
		}
	}
	entries, err := os.ReadDir(modRoot)
	if err != nil {
		t.Fatalf("readdir %s: %v", modRoot, err)
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if !reflect.DeepEqual(names, []string{"PSScriptAnalyzer"}) {
		t.Fatalf("powershell-modules entries = %v, want [PSScriptAnalyzer]", names)
	}
}
