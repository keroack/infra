import os
import shlex
import shutil
import subprocess
from pathlib import Path

import pytest
from test_install_trampoline import (
    SH,
    _artifact_for_sh,
    _bootstrap_environment,
    _builds,
    _engine_info_records,
    _platform_for_sh,
    _seed_go,
    _write_go_archive,
    _write_infra_checkout,
    requires_sh,
    sh_posix,
)

from conftest import BASH, REPOSITORY_ROOT

PACKAGES_SH = REPOSITORY_ROOT / "provision" / "packages.sh"


def _bash_launcher(tmp_path: Path) -> tuple[Path, Path, dict[str, str]]:
    """packages.sh in a checkout whose engine the fake Go builds: the launcher, the file its
    engine captures its arguments in, and the environment that finds that Go."""
    sha256 = _write_go_archive(tmp_path / "go.tar.gz")
    root = tmp_path / "launcher with spaces"
    _write_infra_checkout(root, sha256)
    launcher = root / "provision" / "packages.sh"
    shutil.copy2(PACKAGES_SH, launcher)
    environment = _bootstrap_environment(tmp_path)
    _seed_go(environment, tmp_path / "go.tar.gz", sha256)
    capture = launcher.parent / "captured arguments"
    environment["CAPTURE_PATH"] = os.fspath(capture)
    return launcher, capture, environment


def _infra(launcher: Path) -> bytes:
    """The leading arguments the trampoline gives the engine: the checkout it serves."""
    return b"--infra\0" + os.fsencode(sh_posix(launcher.parent.parent)) + b"\0"


def _run_bash_launcher(
    launcher: Path, *arguments: str, env: dict[str, str], text: bool = False
) -> subprocess.CompletedProcess[str] | subprocess.CompletedProcess[bytes]:
    assert SH is not None
    assignments: list[str] = []
    for name in ("CAPTURE_PATH", "ENGINE_STATUS"):
        value = env.get(name)
        if not value:
            continue
        if name == "CAPTURE_PATH":
            value = Path(value).name
        assignments.append(f"{name}={shlex.quote(value)}")
    command = " ".join(
        (
            *assignments,
            f"./{shlex.quote(launcher.name)}",
            *(shlex.quote(argument) for argument in arguments),
        )
    )
    runner = BASH or SH
    if runner is None:
        pytest.skip("Bash is not installed")
    result = subprocess.run(
        (runner, "-c", command),
        cwd=launcher.parent,
        env=env,
        capture_output=True,
        check=False,
        text=text,
    )
    if os.name == "nt" and result.returncode != 0 and "WSL (" in str(result.stderr):
        pytest.skip("POSIX bash is not functional on this Windows host")
    return result


@pytest.mark.heavy
def test_bash_public_launcher_help_delegates_to_catalog_engine(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)
    result = _run_bash_launcher(launcher, "--help", env=environment, text=True)
    assert result.returncode == 0, result.stderr
    assert capture.read_bytes() == _infra(launcher) + b"--help\0"


@pytest.mark.heavy
@requires_sh
def test_bash_public_launcher_requires_an_action_instead_of_implying_all(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)

    result = _run_bash_launcher(launcher, env=environment, text=True)

    assert result.returncode == 1
    assert "requires an explicit package, capability, or all selection" in result.stderr
    assert not capture.exists()
    assert _builds(environment) == 0


@pytest.mark.heavy
@requires_sh
def test_bash_public_launcher_forwards_exact_arguments_and_exit_status(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)
    launcher_capture = tmp_path / "captured launcher"
    environment.update(
        {
            "ENGINE_STATUS": "194",
            "KEROACK_PROVISION_LAUNCHER": "powershell",
            "LAUNCHER_CAPTURE": os.fspath(launcher_capture),
        }
    )

    result = _run_bash_launcher(
        launcher,
        "install",
        "--root",
        "python=/root with spaces",
        "python",
        "3.14.7",
        env=environment,
    )

    assert result.returncode == 194
    assert (
        capture.read_bytes()
        == _infra(launcher) + b"install\0--root\0python=/root with spaces\0python\x003.14.7\0"
    )
    expected_kind = "git-bash" if _artifact_for_sh().endswith(".exe") else "sh"
    assert launcher_capture.read_text(encoding="ascii").strip() == expected_kind


@pytest.mark.heavy
@requires_sh
def test_bash_public_launcher_forwards_catalog_outdated(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)

    result = _run_bash_launcher(launcher, "catalog", "outdated", env=environment)

    assert result.returncode == 0
    assert capture.read_bytes() == _infra(launcher) + b"catalog\0outdated\0"


@pytest.mark.heavy
@requires_sh
def test_bash_public_launcher_rejects_internal_actions_before_engine(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)

    result = _run_bash_launcher(launcher, "runner-contract", env=environment, text=True)

    assert result.returncode == 1
    assert (
        "public package action must be install, verify, plan, env, config, cache, lock, confine, "
        "hook, project, act, or catalog" in result.stderr
    )
    assert not capture.exists()
    assert _builds(environment) == 0


@pytest.mark.heavy
@requires_sh
def test_bash_env_forwards_format_and_failure_without_repair(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)
    environment["ENGINE_STATUS"] = "7"

    result = _run_bash_launcher(launcher, "env", "--format", "nul", env=environment)

    assert result.returncode == 7
    assert capture.read_bytes() == _infra(launcher) + b"env\0--format\0nul\0"


@pytest.mark.heavy
@pytest.mark.parametrize(
    "arguments",
    [
        ("config", "set", "--scope", "user", "cache.uv.path", "/disk with spaces/uv"),
        ("cache", "env", "--for", "container", "--format", "json"),
        ("env", "--format", "nul", "--cache"),
    ],
)
def test_bash_launcher_forwards_configuration_and_cache_operations(
    tmp_path: Path, arguments: tuple[str, ...]
) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)

    result = _run_bash_launcher(launcher, *arguments, env=environment, text=True)

    assert result.returncode == 0, result.stderr
    assert capture.read_bytes() == _infra(launcher) + b"".join(
        argument.encode() + b"\0" for argument in arguments
    )


@pytest.mark.heavy
@requires_sh
def test_bash_public_launcher_serves_engine_info_without_running_the_engine(tmp_path: Path) -> None:
    launcher, capture, environment = _bash_launcher(tmp_path)

    result = _run_bash_launcher(launcher, "engine-info", env=environment)

    assert result.returncode == 0, str(result.stderr)
    records = _engine_info_records(result.stdout)
    assert [tag for tag, _ in records[:4]] == ["engine", "key", "platform", "go"]
    assert all(tag == "input" for tag, _ in records[4:])
    head = dict(records[:4])
    engine = Path(head["engine"])
    assert engine.is_file()
    assert engine.parent.name == head["key"]
    assert head["platform"] == _platform_for_sh()
    assert [value for _, value in records[4:]] == [
        "go.mod",
        "go.sum",
        "provision/cmd/keroack-provision/main.go",
        "provision/internal/part/part.go",
    ]
    assert not capture.exists()
    assert _builds(environment) == 1
