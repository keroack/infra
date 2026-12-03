import json
import os
import shutil
import subprocess
from pathlib import Path

import pytest

from conftest import REPOSITORY_ROOT, make_executable, require_executable

# These tests start PowerShell for the Windows setup boundary: the heavy lane runs them after
# landing. The generated wrapper is exercised through mocks; native Windows stays deferred.
pytestmark = pytest.mark.heavy

POWERSHELL = shutil.which("pwsh")
SETUP_PS1 = REPOSITORY_ROOT / "scaffold" / "templates" / "base" / "setup.ps1"
requires_powershell = pytest.mark.skipif(POWERSHELL is None, reason="PowerShell is not installed")

_PATH_GIT_FAILURES = {
    "exit": "#!/bin/sh\nexit 92\n",
    "invalid-exec-path": "#!/bin/sh\nprintf '/broken\\000path\\n'\n",
}


def _run_powershell(
    *arguments: str, cwd: Path, env: dict[str, str] | None = None, input_text: str | None = None
) -> subprocess.CompletedProcess[str]:
    assert POWERSHELL is not None
    environment = os.environ.copy()
    if env:
        environment.update(env)
    return subprocess.run(
        (POWERSHELL, "-NoLogo", "-NoProfile", "-NonInteractive", *arguments),
        cwd=cwd,
        env=environment,
        input=input_text,
        capture_output=True,
        check=False,
        text=True,
        encoding="utf-8",
        errors="replace",
    )


@pytest.fixture(scope="session")
def native_application(tmp_path_factory: pytest.TempPathFactory) -> Path:
    require_executable("go", "Go is required for portable setup application fixtures")
    root = tmp_path_factory.mktemp("setup-native-application")
    source = root / "main.go"
    executable = root / ("fixture.exe" if os.name == "nt" else "fixture")
    source.write_text(
        """package main
import (
  "bufio"
  "bytes"
  "fmt"
  "io"
  "os"
  "path/filepath"
  "strconv"
  "strings"
)

func write(path string, content []byte) {
  if err := os.WriteFile(path, content, 0o644); err != nil {
    panic(err)
  }
}

func captureFields(path string, fields []string) {
  var capture bytes.Buffer
  for _, field := range fields {
    capture.WriteString(field)
    capture.WriteByte(0)
  }
  write(path, capture.Bytes())
}

func main() {
  executable, err := os.Executable()
  if err != nil {
    panic(err)
  }
  name := strings.TrimSuffix(strings.ToLower(filepath.Base(executable)), ".exe")
  switch name {
  case "git":
    if len(os.Args) != 2 || os.Args[1] != "--exec-path" {
      os.Exit(92)
    }
    fmt.Println(os.Getenv("FAKE_GIT_EXEC_PATH"))
  case "bash":
    expected := filepath.Clean(os.Getenv("GIT_BASH_EXPECTED"))
    if !strings.EqualFold(filepath.Clean(executable), expected) {
      write(os.Getenv("PATH_BASH_CAPTURE"), []byte("PATH bash was selected\\n"))
      os.Exit(91)
    }
    write(os.Getenv("GIT_BASH_CAPTURE"), []byte(executable+"\\n"))
    directory, err := os.Getwd()
    if err != nil {
      panic(err)
    }
    captureFields(os.Getenv("HELPER_CAPTURE"), append([]string{directory}, os.Args[2:]...))
    if path := os.Getenv("FULL_ARGS_CAPTURE"); path != "" {
      captureFields(path, os.Args[1:])
    }
    if path := os.Getenv("ENV_CAPTURE"); path != "" {
      captureFields(path, []string{os.Getenv("BASH_ENV"), os.Getenv("ENV")})
    }
    if os.Getenv("GIT_BASH_VERBOSE") == "1" {
      fmt.Println("fixture bash stdout")
      fmt.Fprintln(os.Stderr, "fixture bash stderr")
    }
    if os.Getenv("GIT_BASH_READ_STDIN") == "1" {
      line, err := bufio.NewReader(os.Stdin).ReadString('\\n')
      if err != nil {
        panic(err)
      }
      write(os.Getenv("STDIN_CAPTURE"), []byte(strings.TrimRight(line, "\\n")))
    }
    status := 0
    if value := os.Getenv("GIT_BASH_STATUS"); value != "" {
      parsed, err := strconv.Atoi(value)
      if err != nil {
        panic(err)
      }
      status = parsed
    }
    os.Exit(status)
  case "winget":
    captureFields(os.Getenv("WINGET_CAPTURE"), os.Args[1:])
    if target := os.Getenv("FAKE_WINGET_TARGET"); target != "" {
      source, err := os.Open(os.Getenv("FAKE_WINGET_SOURCE"))
      if err != nil {
        panic(err)
      }
      defer source.Close()
      destination, err := os.Create(target)
      if err != nil {
        panic(err)
      }
      if _, err := io.Copy(destination, source); err != nil {
        panic(err)
      }
      if err := destination.Close(); err != nil {
        panic(err)
      }
      if err := os.Chmod(target, 0o755); err != nil {
        panic(err)
      }
    }
    status := 0
    if value := os.Getenv("FAKE_WINGET_STATUS"); value != "" {
      parsed, err := strconv.Atoi(value)
      if err != nil {
        panic(err)
      }
      status = parsed
    }
    os.Exit(status)
  default:
    os.Exit(93)
  }
}
""",
        encoding="utf-8",
        newline="\n",
    )
    environment = os.environ.copy()
    for name in ("GOOS", "GOARCH", "GOFLAGS", "GOTOOLCHAIN", "GOENV", "GOWORK"):
        environment.pop(name, None)
    result = subprocess.run(
        ("go", "build", "-o", os.fspath(executable), os.fspath(source)),
        cwd=root,
        env=environment,
        capture_output=True,
        check=False,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    assert result.returncode == 0, result.stderr
    return executable


# The exact user-scope full-Git installation the bootstrap performs when no candidate exists.
WINGET_INSTALL_ARGUMENTS = [
    "install",
    "--id",
    "Git.Git",
    "--exact",
    "--source",
    "winget",
    "--scope",
    "user",
    "--silent",
    "--disable-interactivity",
    "--accept-package-agreements",
    "--accept-source-agreements",
]


def _write_bootstrap_project(project: Path) -> Path:
    wrapper = project / "setup.ps1"
    wrapper.parent.mkdir(parents=True)
    shutil.copy2(SETUP_PS1, wrapper)
    (project / "setup.sh").write_text("fixture adjacent setup\n", encoding="utf-8", newline="\n")
    return wrapper


# Runs the generated wrapper the way Windows does, with only the host gate and the registry
# source faked: discovery, serialization, launch, and status handling stay the template's own.
def _invoke_bootstrap(
    project: Path,
    arguments: list[str],
    cwd: Path,
    native_application: Path,
    *,
    registry_install: Path | None = None,
    path_git: bool = True,
    path_git_failure: str = "",
    winget: bool = False,
    winget_status: str = "",
    bash_status: int = 0,
    verbose: bool = False,
    read_stdin: bool = False,
    stdin_text: str | None = None,
    env: dict[str, str] | None = None,
) -> tuple[subprocess.CompletedProcess[str], dict[str, Path]]:
    captures = {
        "env": project.parent / "environment capture",
        "full_args": project.parent / "full argument capture",
        "git_bash": project.parent / "git bash capture",
        "helper": project.parent / "helper capture",
        "path_bash": project.parent / "path bash capture",
        "stdin": project.parent / "stdin capture",
        "winget": project.parent / "winget capture",
    }
    install = project.parent / "Git for Windows"
    exec_path = install / "mingw64" / "libexec" / "git-core"
    bash_executable = install / "bin" / "bash.exe"
    fake_bin = project.parent / "fake bin"
    exec_path.mkdir(parents=True)
    bash_executable.parent.mkdir(parents=True)
    fake_bin.mkdir(parents=True)
    expected_bash = bash_executable
    if path_git:
        git_executable = fake_bin / ("git.exe" if os.name == "nt" else "git")
        if path_git_failure:
            make_executable(git_executable, _PATH_GIT_FAILURES[path_git_failure])
        else:
            shutil.copy2(native_application, git_executable)
    shutil.copy2(native_application, fake_bin / ("bash.exe" if os.name == "nt" else "bash"))
    shutil.copy2(native_application, bash_executable)
    overrides = "function Assert-Windows { }\n"
    if registry_install is not None:
        expected_bash = registry_install / "bin" / "bash.exe"
        # The registry-key mock keys on the installed file, so its directory exists up front.
        expected_bash.parent.mkdir(parents=True)
        if not winget:
            # The registry installation already exists: only its key lookup is faked.
            shutil.copy2(native_application, expected_bash)
        # A registry key appears exactly when its installation does.
        overrides += (
            "function Get-RegistryInstallPath {\n"
            "  $candidate = Join-Path -Path $env:FAKE_GIT_INSTALL -ChildPath 'bin/bash.exe'\n"
            "  if (Test-Path -LiteralPath $candidate -PathType Leaf) {\n"
            "    return @($env:FAKE_GIT_INSTALL)\n"
            "  }\n"
            "  return @()\n"
            "}\n"
        )
    if winget:
        shutil.copy2(native_application, fake_bin / ("winget.exe" if os.name == "nt" else "winget"))
    environment = {
        "ENV_CAPTURE": os.fspath(captures["env"]),
        "FAKE_GIT_EXEC_PATH": os.fspath(exec_path),
        "FULL_ARGS_CAPTURE": os.fspath(captures["full_args"]),
        "GIT_BASH_CAPTURE": os.fspath(captures["git_bash"]),
        "GIT_BASH_EXPECTED": os.fspath(expected_bash),
        "GIT_BASH_READ_STDIN": "1" if read_stdin else "",
        "GIT_BASH_STATUS": str(bash_status),
        "GIT_BASH_VERBOSE": "1" if verbose else "",
        "HELPER_CAPTURE": os.fspath(captures["helper"]),
        "PATH": os.fspath(fake_bin),
        "PATH_BASH_CAPTURE": os.fspath(captures["path_bash"]),
        "SETUP_ARGUMENTS": json.dumps(arguments),
        "SETUP_WRAPPER": os.fspath(project / "setup.ps1"),
        "STDIN_CAPTURE": os.fspath(captures["stdin"]),
        "WINGET_CAPTURE": os.fspath(captures["winget"]),
    }
    if registry_install is not None:
        environment["FAKE_GIT_INSTALL"] = os.fspath(registry_install)
    if winget:
        environment["FAKE_WINGET_SOURCE"] = os.fspath(native_application)
        environment["FAKE_WINGET_STATUS"] = winget_status
        if registry_install is not None:
            environment["FAKE_WINGET_TARGET"] = os.fspath(registry_install / "bin" / "bash.exe")
    if env:
        environment.update(env)
    # -File hands the harness script the process's own standard input, as Windows would.
    harness = project.parent / "bootstrap harness.ps1"
    harness.write_text(
        "Set-StrictMode -Version 3.0\n"
        ". $env:SETUP_WRAPPER\n"
        f"{overrides}"
        "$arguments = @((ConvertFrom-Json -InputObject $env:SETUP_ARGUMENTS))\n"
        "try {\n"
        "  Invoke-Bootstrap -Arguments ([string[]] $arguments)\n"
        "} catch {\n"
        "  Write-Error -Message ('error: ' + $_.Exception.Message) -ErrorAction Continue\n"
        "  exit 1\n"
        "}\n"
        "exit $script:ExitStatus\n",
        encoding="utf-8",
        newline="\n",
    )
    result = _run_powershell(
        "-File", os.fspath(harness), cwd=cwd, env=environment, input_text=stdin_text
    )
    return result, captures


@requires_powershell
@pytest.mark.parametrize("arguments", [(), ("-h",), ("--help",), ("help",)])
def test_bootstrap_help_is_offline_without_git_or_winget(
    arguments: tuple[str, ...], tmp_path: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    wrapper = _write_bootstrap_project(project)
    empty_bin = tmp_path / "empty bin"
    empty_bin.mkdir()

    result = _run_powershell(
        "-File", os.fspath(wrapper), *arguments, cwd=tmp_path, env={"PATH": os.fspath(empty_bin)}
    )

    assert result.returncode == 0
    assert result.stderr == ""
    assert "Git for Windows" in result.stdout
    assert "bash setup.sh help" in result.stdout


@pytest.mark.skipif(os.name == "nt", reason="the Windows gate is observable only off Windows")
@requires_powershell
def test_bootstrap_requires_windows_for_work(tmp_path: Path) -> None:
    project = tmp_path / "consumer with spaces"
    wrapper = _write_bootstrap_project(project)

    result = _run_powershell("-File", os.fspath(wrapper), "development", cwd=tmp_path)

    assert result.returncode == 1
    assert "Windows is required" in result.stderr


def _symlink_in_place(target: Path) -> None:
    is_directory = target.is_dir()
    replacement = target.with_name(f"{target.name}.target")
    target.replace(replacement)
    try:
        target.symlink_to(replacement.name, target_is_directory=is_directory)
    except OSError as error:
        pytest.skip(f"symlinks are unavailable: {error}")


@requires_powershell
@pytest.mark.parametrize(
    ("arguments", "bash_status", "expected_status"),
    [
        pytest.param(["development"], 0, 0, id="success"),
        pytest.param(
            ["install", "--root", "python=/root with spaces", "all"], 194, 3010, id="reboot-maps"
        ),
        pytest.param(
            ["install", "python", "", "--unknown=value", "value with spaces"],
            7,
            7,
            id="other-status-preserved",
        ),
        pytest.param(
            ["install", "--capability", "", "--root", 'python=-option-like "quoted"\\tail'],
            7,
            7,
            id="serializer-boundary",
        ),
    ],
)
def test_bootstrap_hands_off_to_the_adjacent_setup_in_git_bash(
    arguments: list[str],
    bash_status: int,
    expected_status: int,
    tmp_path: Path,
    native_application: Path,
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)

    result, captures = _invoke_bootstrap(
        project,
        arguments,
        tmp_path,
        native_application,
        bash_status=bash_status,
        verbose=True,
        winget=True,
    )

    expected = expected_status if os.name == "nt" else expected_status & 0xFF
    assert result.returncode == expected, result.stderr
    assert "fixture bash stdout" in result.stdout
    assert "fixture bash stderr" in result.stderr
    records = captures["full_args"].read_bytes().split(b"\0")[:-1]
    assert records[:3] == [b"--noprofile", b"--norc", b"--"]
    assert b"\\" not in records[3]
    assert Path(records[3].decode()).resolve() == (project / "setup.sh").resolve()
    assert records[4:] == [value.encode("utf-8") for value in arguments]
    helper = captures["helper"].read_bytes().split(b"\0")[:-1]
    assert Path(helper[0].decode()).resolve() == project.resolve()
    assert (
        Path(captures["git_bash"].read_text(encoding="utf-8").strip()).resolve()
        == (project.parent / "Git for Windows" / "bin" / "bash.exe").resolve()
    )
    assert not captures["path_bash"].exists()
    # Usable Git is never reinstalled, though WinGet is available.
    assert not captures["winget"].exists()


@pytest.mark.skipif(os.name == "nt", reason="POSIX shell fakes stand in for WinGet")
@requires_powershell
def test_bootstrap_installs_git_with_winget_then_rediscovers_it(
    tmp_path: Path, native_application: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)
    registry_install = tmp_path / "Git registry install"

    result, captures = _invoke_bootstrap(
        project,
        ["development"],
        tmp_path,
        native_application,
        registry_install=registry_install,
        path_git=False,
        winget=True,
    )

    assert result.returncode == 0, result.stderr
    assert captures["winget"].read_bytes().split(b"\0")[:-1] == [
        value.encode() for value in WINGET_INSTALL_ARGUMENTS
    ]
    assert (
        Path(captures["git_bash"].read_text(encoding="utf-8").strip()).resolve()
        == (registry_install / "bin" / "bash.exe").resolve()
    )
    assert not captures["path_bash"].exists()
    assert captures["full_args"].is_file()


@pytest.mark.skipif(os.name == "nt", reason="POSIX shell fakes stand in for WinGet")
@requires_powershell
def test_bootstrap_preserves_a_failed_winget_status_and_stops(
    tmp_path: Path, native_application: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)

    result, captures = _invoke_bootstrap(
        project,
        ["development"],
        tmp_path,
        native_application,
        path_git=False,
        winget=True,
        winget_status="7",
    )

    assert result.returncode == 7
    assert "Git for Windows" in result.stderr
    assert captures["winget"].is_file()
    assert not captures["git_bash"].exists()
    assert not captures["full_args"].exists()


@pytest.mark.skipif(os.name == "nt", reason="POSIX shell fakes stand in for WinGet")
@requires_powershell
def test_bootstrap_without_git_or_winget_names_the_manual_prerequisite(
    tmp_path: Path, native_application: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)

    result, captures = _invoke_bootstrap(
        project, ["development"], tmp_path, native_application, path_git=False
    )

    assert result.returncode == 1
    assert "WinGet" in result.stderr
    assert "gitforwindows.org" in result.stderr
    assert not captures["winget"].exists()


@pytest.mark.skipif(os.name == "nt", reason="POSIX shell fakes stand in for WinGet")
@requires_powershell
@pytest.mark.parametrize("failure", _PATH_GIT_FAILURES)
def test_bootstrap_prefers_a_registry_install_over_a_broken_path_git(
    failure: str, tmp_path: Path, native_application: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)
    registry_install = tmp_path / "Git registry install"

    result, captures = _invoke_bootstrap(
        project,
        ["development"],
        tmp_path,
        native_application,
        registry_install=registry_install,
        path_git_failure=failure,
    )

    assert result.returncode == 0, result.stderr
    assert (
        Path(captures["git_bash"].read_text(encoding="utf-8").strip()).resolve()
        == (registry_install / "bin" / "bash.exe").resolve()
    )
    assert captures["full_args"].is_file()


@requires_powershell
def test_bootstrap_clears_bash_env_and_env_for_the_child(
    tmp_path: Path, native_application: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)

    result, captures = _invoke_bootstrap(
        project,
        ["development"],
        tmp_path,
        native_application,
        env={
            "BASH_ENV": os.fspath(tmp_path / "decoy bash env"),
            "ENV": os.fspath(tmp_path / "decoy env"),
        },
    )

    assert result.returncode == 0, result.stderr
    assert captures["env"].read_bytes() == b"\x00\x00"


@requires_powershell
def test_bootstrap_child_inherits_standard_input(tmp_path: Path, native_application: Path) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)

    result, captures = _invoke_bootstrap(
        project,
        ["development"],
        tmp_path,
        native_application,
        read_stdin=True,
        stdin_text="interactive sentinel\n",
    )

    assert result.returncode == 0, result.stderr
    assert captures["stdin"].read_text(encoding="utf-8") == "interactive sentinel"


@requires_powershell
@pytest.mark.parametrize("state", ["missing", "directory", "symlink"])
def test_bootstrap_refuses_a_nonphysical_adjacent_script(
    state: str, tmp_path: Path, native_application: Path
) -> None:
    project = tmp_path / "consumer with spaces"
    _write_bootstrap_project(project)
    script = project / "setup.sh"
    if state == "missing":
        script.unlink()
    elif state == "directory":
        script.unlink()
        script.mkdir()
    else:
        _symlink_in_place(script)

    result, captures = _invoke_bootstrap(project, ["development"], tmp_path, native_application)

    assert result.returncode == 1
    if state == "symlink":
        assert "must not traverse a symlink or reparse point" in result.stderr
    else:
        assert "the adjacent setup.sh is missing or not a regular file" in result.stderr
    assert not captures["git_bash"].exists()
    assert not captures["full_args"].exists()


@requires_powershell
def test_native_argument_serializer_matches_the_windows_contract(tmp_path: Path) -> None:
    b = "\\"
    cases = [
        ("", '""'),
        ("plain", '"plain"'),
        ("a b  c", '"a b  c"'),
        ('say "hi"', '"say \\"hi\\""'),
        (f"back{b}slash", f'"back{b}slash"'),
        (f"trailing{b}", f'"trailing{b}{b}"'),
        (f"trailing{b}{b}", f'"trailing{b}{b}{b}{b}"'),
        (f'pre{b}"post', f'"pre{b}{b}{b}"post"'),
        (f'two{b}{b}"q', f'"two{b}{b}{b}{b}{b}"q"'),
        (f'x{b}"', f'"x{b}{b}{b}""'),
        ("--noprofile", '"--noprofile"'),
        ("--", '"--"'),
        ("-option-like", '"-option-like"'),
        ("h\u00e9llo snow\u2603", '"h\u00e9llo snow\u2603"'),
    ]
    capture = tmp_path / "serializer capture"
    harness = tmp_path / "serializer harness.ps1"
    harness.write_text(
        "Set-StrictMode -Version 3.0\n"
        ". $env:SETUP_WRAPPER\n"
        "$serialized = @((ConvertFrom-Json -InputObject $env:SERIALIZER_INPUTS) |\n"
        "  ForEach-Object { ConvertTo-NativeArgument -Argument $_ })\n"
        '[IO.File]::WriteAllText($env:SERIALIZER_CAPTURE, ($serialized -join "`n"),\n'
        "  [Text.UTF8Encoding]::new($false))\n",
        encoding="utf-8",
        newline="\n",
    )

    result = _run_powershell(
        "-File",
        os.fspath(harness),
        cwd=tmp_path,
        env={
            "SETUP_WRAPPER": os.fspath(SETUP_PS1),
            "SERIALIZER_INPUTS": json.dumps([case[0] for case in cases]),
            "SERIALIZER_CAPTURE": os.fspath(capture),
        },
    )

    assert result.returncode == 0, result.stderr
    assert capture.read_text(encoding="utf-8").split("\n") == [case[1] for case in cases]


@requires_powershell
def test_native_argument_serializer_rejects_nul(tmp_path: Path) -> None:
    harness = tmp_path / "nul harness.ps1"
    harness.write_text(
        "Set-StrictMode -Version 3.0\n"
        ". $env:SETUP_WRAPPER\n"
        "try {\n"
        '  $null = ConvertTo-NativeArgument -Argument "a`0b"\n'
        "} catch {\n"
        "  [Console]::Error.WriteLine($_.Exception.Message)\n"
        "  exit 1\n"
        "}\n"
        "exit 0\n",
        encoding="utf-8",
        newline="\n",
    )

    result = _run_powershell(
        "-File", os.fspath(harness), cwd=tmp_path, env={"SETUP_WRAPPER": os.fspath(SETUP_PS1)}
    )

    assert result.returncode == 1
    assert "NUL" in result.stderr


def test_bootstrap_template_holds_no_project_or_package_logic() -> None:
    content = SETUP_PS1.read_text(encoding="utf-8")
    for forbidden in (
        "third_party",
        "tools/cmd/project",
        "project.toml",
        "packages.ps1",
        "packages.sh",
        "install.ps1",
    ):
        assert forbidden not in content
