import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest
import yaml

from conftest import REPOSITORY_ROOT, git, rendered_pre_commit, require_executable

RUNNER = REPOSITORY_ROOT / "tools" / "cmd" / "project" / "lint-powershell.ps1"


def write_module(root: Path, name: str, version: str, body: str) -> None:
    directory = root / name / version
    directory.mkdir(parents=True)
    (directory / f"{name}.psm1").write_text(body, encoding="utf-8")
    (directory / f"{name}.psd1").write_text(
        f"@{{ ModuleVersion = '{version}'; RootModule = '{name}.psm1' }}\n", encoding="utf-8"
    )


def prepare_hook(tmp_path: Path, profile: str) -> tuple[Path, dict[str, str]]:
    require_executable("pwsh", "PowerShell is required for the lint hook")
    source = (
        REPOSITORY_ROOT / ".pre-commit-config.yaml"
        if profile == "root"
        else rendered_pre_commit(profile)
    )
    configuration = yaml.safe_load(source.read_text(encoding="utf-8"))
    hook = next(
        hook
        for repository in configuration["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "psscriptanalyzer"
    )
    project = tmp_path / "project with spaces"
    project.mkdir()
    prefix = Path() if profile == "root" else Path("third_party/keroack/infra")
    dest = project / prefix / "tools" / "cmd" / "project"
    dest.mkdir(parents=True)
    shutil.copy2(RUNNER, dest / RUNNER.name)
    # PowerShell prepends user module directories at startup, even with PSModulePath set.
    (project / "isolate-modules.ps1").write_text(
        "$env:PSModulePath = $env:PSSCRIPTANALYZER_TEST_MODULES + "
        "[IO.Path]::PathSeparator + (Join-Path -Path $PSHOME -ChildPath 'Modules')\n"
        "$runner = $args[0]\n"
        "$arguments = $args[1..($args.Count - 1)]\n"
        "& $runner @arguments\n"
        "exit $LASTEXITCODE\n",
        encoding="utf-8",
    )
    hook["entry"] = hook["entry"].replace("-File ", "-File isolate-modules.ps1 ", 1)
    (project / ".pre-commit-config.yaml").write_text(
        yaml.safe_dump(
            {
                "default_stages": configuration["default_stages"],
                "repos": [{"repo": "local", "hooks": [hook]}],
            }
        ),
        encoding="utf-8",
    )
    git(project, "init", "-q")
    modules = tmp_path / "modules"
    modules.mkdir()
    environment = os.environ | {
        "PSSCRIPTANALYZER_TEST_MODULES": os.fspath(modules),
        "PRE_COMMIT_HOME": os.fspath(tmp_path / "pre-commit cache"),
    }
    # Local CI's jobs carry the machine's download cache, where the real analyzer may wait.
    environment.pop("KEROACK_DOWNLOAD_CACHE", None)
    return project, environment


def run_hook(
    project: Path, environment: dict[str, str], umask: int | None = None
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        (sys.executable, "-m", "pre_commit", "run", "psscriptanalyzer", "--all-files"),
        cwd=project,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=30,
        umask=-1 if umask is None else umask,
    )


@pytest.mark.heavy
@pytest.mark.parametrize("profile", ["root", "python", "dart", "flutter"])
def test_powershell_hook_selects_files_and_rejects_findings(tmp_path: Path, profile: str) -> None:
    project, environment = prepare_hook(tmp_path, profile)
    write_module(
        tmp_path / "modules",
        "PSScriptAnalyzer",
        "1.25.0",
        """function Invoke-ScriptAnalyzer {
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
""",
    )
    write_module(
        tmp_path / "modules",
        "PSScriptAnalyzer",
        "99.0.0",
        "function Invoke-ScriptAnalyzer { throw 'Loaded the wrong analyzer version' }\n",
    )
    files = {
        "script [with spaces].ps1": "'clean'\n",
        "-option.psm1": "'clean'\n",
        "settings.psd1": "'clean'\n",
        "UPPER.PS1": "'clean'\n",
        "unrelated.txt": "Error\n",
    }
    for name, content in files.items():
        (project / name).write_text(content, encoding="utf-8")
    git(project, "add", "--", *files)
    if profile == "root":
        result = run_hook(project, environment)
        assert result.returncode == 0, result.stdout + result.stderr

    for name in files:
        if name != "unrelated.txt":
            (project / name).write_text("Warning\nError\n", encoding="utf-8")
    before = {name: (project / name).read_bytes() for name in files}
    result = run_hook(project, environment)
    assert result.returncode == 1, result.stdout + result.stderr
    for name in files:
        assert (f"{name}:1:" in result.stdout) is (name != "unrelated.txt"), result.stdout
    assert "Warning FixtureRule: fixture Warning" in result.stdout
    assert "Error FixtureRule: fixture Error" in result.stdout
    assert {name: (project / name).read_bytes() for name in files} == before


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("content", "diagnostic"),
    [
        ("'clean'\n", "Unavailable: PSScriptAnalyzer 1.25.0 from PSGallery for CurrentUser"),
        ("function {\n", "PowerShell syntax error in sample.ps1"),
    ],
)
def test_powershell_hook_reports_setup_and_syntax_failures(
    tmp_path: Path, content: str, diagnostic: str
) -> None:
    project, environment = prepare_hook(tmp_path, "root")
    write_module(
        tmp_path / "modules",
        "PSScriptAnalyzer",
        "99.0.0",
        "function Invoke-ScriptAnalyzer { throw 'Loaded the wrong analyzer version' }\n",
    )
    write_module(
        tmp_path / "modules",
        "PowerShellGet",
        "99.0.0",
        """function Install-Module {
  [CmdletBinding(SupportsShouldProcess)]
  param([string] $Name, [string] $RequiredVersion, [string] $Repository,
    [string] $Scope, [switch] $Force)
  throw "Unavailable: $Name $RequiredVersion from $Repository for $Scope"
}
""",
    )
    source = project / "sample.ps1"
    source.write_text(content, encoding="utf-8")
    git(project, "add", "--", source.name)
    result = run_hook(project, environment)
    assert result.returncode == 1, result.stdout + result.stderr
    assert diagnostic in result.stdout
    assert "Loaded the wrong analyzer version" not in result.stdout
    assert source.read_text(encoding="utf-8") == content


ANALYZER = "function Invoke-ScriptAnalyzer { param([string] $Path, [string[]] $Severity) }\n"
SAVE_MODULE = """function Install-Module {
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
"""


@pytest.mark.heavy
def test_powershell_hook_takes_the_analyzer_from_the_shared_download_cache(tmp_path: Path) -> None:
    """Local CI starts each run in a fresh container: the analyzer comes from the shared download
    cache instead of PSGallery."""
    project, environment = prepare_hook(tmp_path, "root")
    cache = tmp_path / "downloads"
    write_module(cache / "powershell-modules", "PSScriptAnalyzer", "1.25.0", ANALYZER)
    write_module(tmp_path / "modules", "PowerShellGet", "99.0.0", SAVE_MODULE)
    environment |= {
        "KEROACK_DOWNLOAD_CACHE": os.fspath(cache),
        "SAVE_MODULE_CALLS": os.fspath(tmp_path / "calls.txt"),
    }
    (project / "clean.ps1").write_text("'clean'\n", encoding="utf-8")
    git(project, "add", "--", "clean.ps1")
    result = run_hook(project, environment)
    assert result.returncode == 0, result.stdout + result.stderr
    assert not (tmp_path / "calls.txt").exists()


@pytest.mark.heavy
def test_powershell_hook_saves_a_missing_analyzer_into_the_cache_once(tmp_path: Path) -> None:
    project, environment = prepare_hook(tmp_path, "root")
    cache = tmp_path / "downloads"
    write_module(tmp_path / "modules", "PowerShellGet", "99.0.0", SAVE_MODULE)
    calls = tmp_path / "calls.txt"
    environment |= {
        "KEROACK_DOWNLOAD_CACHE": os.fspath(cache),
        "SAVE_MODULE_CALLS": os.fspath(calls),
    }
    (project / "clean.ps1").write_text("'clean'\n", encoding="utf-8")
    git(project, "add", "--", "clean.ps1")
    for _ in range(2):
        # act's containers run with an open umask; code others could rewrite must not load.
        result = run_hook(project, environment, umask=0)
        assert result.returncode == 0, result.stdout + result.stderr
    assert calls.read_text(encoding="utf-8").splitlines() == ["PSScriptAnalyzer 1.25.0 PSGallery"]
    saved = cache / "powershell-modules" / "PSScriptAnalyzer" / "1.25.0"
    assert (saved / "PSScriptAnalyzer.psd1").is_file()
    if os.name == "posix":
        writable = [
            path
            for path in [cache / "powershell-modules", *(cache / "powershell-modules").rglob("*")]
            if path.stat().st_mode & 0o022
        ]
        assert writable == []
    assert sorted(path.name for path in (cache / "powershell-modules").iterdir()) == [
        "PSScriptAnalyzer"
    ]
