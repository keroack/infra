import os
import shlex
import shutil
import subprocess
from collections.abc import Iterator
from pathlib import Path

import pytest

from conftest import (
    initialize_repository,
    make_executable,
    make_native_command,
    require_executable,
    run,
)


@pytest.mark.heavy
def test_a_fixtures_git_starts_no_background_maintenance(tmp_path: Path) -> None:
    """Maintenance a commit starts would repack objects while a test reads them, detached from
    the test and outliving it."""
    repository = tmp_path / "repository"
    initialize_repository(repository)
    trace = tmp_path / "trace"
    run(
        ["git", "commit", "--allow-empty", "-qm", "empty"],
        cwd=repository,
        env={"GIT_TRACE": str(trace)},
    )
    assert "maintenance" not in trace.read_text(encoding="utf-8")


@pytest.fixture(scope="module")
def wrapping_caller(tmp_path_factory: pytest.TempPathFactory) -> Iterator[Path]:
    """A caller whose environment names a compiler wrapper before a test's own fixtures run, as
    a lane's provisioned sccache does: the log of what the wrapper wrapped."""
    log = tmp_path_factory.mktemp("caller") / "wrapped"
    wrapper = log.with_name("wrapper")
    make_executable(wrapper, f'#!/bin/sh\necho "$*" >> {shlex.quote(str(log))}\nexec "$@"\n')
    with pytest.MonkeyPatch.context() as caller:
        caller.setenv("RUSTC_WRAPPER", str(wrapper))
        yield log


@pytest.mark.heavy
@pytest.mark.skipif(shutil.which("cargo") is None, reason="Cargo is not installed")
def test_a_fixtures_compiler_runs_without_the_callers_wrapper(
    wrapping_caller: Path, tmp_path: Path
) -> None:
    """sccache, as a wrapper, starts a server that outlives the test and the check running it."""
    (tmp_path / "Cargo.toml").write_text(
        '[package]\nname = "fixture"\nversion = "0.1.0"\nedition = "2024"\n', encoding="utf-8"
    )
    (tmp_path / "src").mkdir()
    (tmp_path / "src/lib.rs").write_text("", encoding="utf-8")
    subprocess.run(["cargo", "generate-lockfile", "--offline"], cwd=tmp_path, check=True)
    assert not wrapping_caller.exists(), wrapping_caller.read_text(encoding="utf-8")


@pytest.mark.parametrize("environment_name", ["ACT", "GITHUB_ACTIONS"])
def test_missing_jq_fails_required_ci_contracts(
    monkeypatch: pytest.MonkeyPatch, environment_name: str
) -> None:
    monkeypatch.delenv("ACT", raising=False)
    monkeypatch.delenv("GITHUB_ACTIONS", raising=False)
    monkeypatch.setenv(environment_name, "true")
    monkeypatch.setattr(shutil, "which", lambda _: None)

    with pytest.raises(pytest.fail.Exception, match="required CI executable is unavailable: jq"):
        require_executable("jq", "local jq is optional")


@pytest.mark.heavy
def test_native_fixture_preserves_arguments_and_script_overrides(tmp_path: Path) -> None:
    directory = tmp_path / "-fixture commands with spaces"
    directory.mkdir()
    command = directory / "uv"
    log = tmp_path / "arguments with spaces.log"
    script = (
        f"#!/bin/bash\nprintf '%s\\0' \"$@\" > {shlex.quote(log.as_posix())}\nprintf original\n"
    )
    make_native_command(command, script)
    entrypoint = Path(str(command) + ".exe") if os.name == "nt" else command
    arguments = ["--option", 'space and "quote"', "é & | ^ < >", "trailing\\"]
    for state in ("original", "replacement"):
        if state == "replacement":
            command.write_text(
                script.replace("printf original", "printf replacement"),
                encoding="utf-8",
                newline="\n",
            )
        result = subprocess.run(
            [str(entrypoint), *arguments],
            cwd=tmp_path,
            capture_output=True,
            check=False,
            timeout=30,
        )
        assert result.returncode == 0, result.stderr
        assert result.stdout == state.encode()
        assert log.read_bytes() == b"\0".join(argument.encode() for argument in arguments) + b"\0"
