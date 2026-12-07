import atexit
import datetime
import functools
import itertools
import json
import os
import py_compile
import shlex
import shutil
import subprocess
import sys
import tempfile
import threading
import tomllib
from collections.abc import Iterable, Iterator, Mapping
from contextlib import contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any

import pytest
import yaml

import keroack_pytest_modes

REPOSITORY_ROOT = Path(__file__).resolve().parents[3]
_PYTEST_ROOT = REPOSITORY_ROOT / "tools" / "pytest"
_TEMPLATES = REPOSITORY_ROOT / "scaffold" / "templates"
_PLUGIN = _PYTEST_ROOT / "keroack_pytest_modes.py"
_AMBIENT_TOOLCHAIN_VARIABLES = (
    "UV_PROJECT_ENVIRONMENT",
    "GOROOT",
    "GOOS",
    "GOARCH",
    "GOFLAGS",
    "GOTOOLCHAIN",
    "GOENV",
    "GOWORK",
    "CARGO_HOME",
    "RUSTUP_HOME",
    "RUSTUP_TOOLCHAIN",
    "RUSTUP_DIST_SERVER",
    "RUSTUP_DIST_ROOT",
    "RUSTUP_UPDATE_ROOT",
    "RUSTUP_PERMIT_COPY_RENAME",
    "RUSTUP_AUTO_INSTALL",
)
_RUN_SCOPED_PREFIXES = (
    "KEROACK_EXECUTION",
    "KEROACK_LANE",
    "KEROACK_TRIGGER",
    "KEROACK_BASE",
    "KEROACK_BILLABLE_",
    "KEROACK_REPORT",
    "KEROACK_CONFINE_",
    "KEROACK_IMPACT_",
    "KEROACK_JOB_IMAGE_",
    "KEROACK_TEST_MODES",
    "GITHUB_",
)


@functools.cache
def _git_configuration() -> str:
    directory = Path(tempfile.mkdtemp(prefix="keroack-git-config-"))
    atexit.register(shutil.rmtree, directory, True)
    trusted = [REPOSITORY_ROOT]
    if flutter := shutil.which("flutter"):
        trusted.append(Path(flutter).resolve().parents[1])
    configuration = directory / "config"
    configuration.write_text(
        "[safe]\n" + "".join(f'\tdirectory = "{path.as_posix()}"\n' for path in trusted),
        encoding="utf-8",
    )
    return os.fspath(configuration)


@functools.cache
def host_engine() -> Path:
    engine = subprocess.run(
        ["bash", REPOSITORY_ROOT / "provision/packages.sh", "engine-path"],
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=True,
    ).stdout.strip()
    directory = Path(tempfile.mkdtemp(prefix="keroack-host-engine-"))
    atexit.register(shutil.rmtree, directory, True)
    wrapper = directory / "keroack-provision"
    infra, binary = shlex.quote(REPOSITORY_ROOT.as_posix()), shlex.quote(engine)
    wrapper.write_text(
        "#!/bin/sh\n"
        f'case ${{1-}} in --infra) exec {binary} "$@" ;; esac\n'
        f'exec {binary} --infra {infra} "$@"\n',
        encoding="utf-8",
        newline="\n",
    )
    wrapper.chmod(0o755)
    os.environ.setdefault("KEROACK_ENGINE_CACHE", os.fspath(Path(engine).parent.parent))
    return wrapper


def run(
    args: Iterable[str | os.PathLike[str]],
    *,
    cwd: Path,
    env: Mapping[str, str] | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    merged_env = {
        name: value
        for name, value in os.environ.items()
        if name != "ACT" and not name.startswith(_RUN_SCOPED_PREFIXES)
    }
    for name in _AMBIENT_TOOLCHAIN_VARIABLES:
        merged_env.pop(name, None)
    merged_env.update(
        {
            "GIT_AUTHOR_EMAIL": "integration@example.invalid",
            "GIT_AUTHOR_NAME": "Integration Test",
            "GIT_COMMITTER_EMAIL": "integration@example.invalid",
            "GIT_COMMITTER_NAME": "Integration Test",
            "GIT_CONFIG_GLOBAL": _git_configuration(),
            "GIT_CONFIG_SYSTEM": os.devnull,
            "GIT_CONFIG_COUNT": "3",
            "GIT_CONFIG_KEY_0": "core.symlinks",
            "GIT_CONFIG_VALUE_0": "true",
            "GIT_CONFIG_KEY_1": "core.longpaths",
            "GIT_CONFIG_VALUE_1": "true",
            "GIT_CONFIG_KEY_2": "maintenance.auto",
            "GIT_CONFIG_VALUE_2": "false",
            "GIT_TERMINAL_PROMPT": "0",
        }
    )
    if env:
        merged_env.update(env)

    command = [os.fspath(arg) for arg in args]
    result = subprocess.run(
        command,
        cwd=cwd,
        env=merged_env,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    if check and result.returncode:
        pytest.fail(
            f"command failed ({result.returncode}): {' '.join(command)}\n"
            f"stdout:\n{result.stdout}\nstderr:\n{result.stderr}"
        )
    return result


_OWNERS = ("infra", "python-workspace", "python-library", "python-service")
_PYTHON_OWNERS = ("python-workspace", "python-library", "python-service")
_PYTHON_PROJECT = REPOSITORY_ROOT / "provision/internal/project/testdata/python-library"
_ALL_TESTS = {
    "test_light",
    "test_contract",
    "test_heavy",
    "test_heavy_contract",
    "test_e2e",
    "test_heavy_e2e",
    "test_host",
    "test_heavy_host",
    "test_contract_host",
    "test_billable",
    "test_both",
    "test_quarantined",
    "test_quarantined_billable",
}
_BILLED = {"test_billable", "test_both", "test_quarantined_billable"}
_LIGHT = "not contract and not heavy and not host and not e2e and not billable and not quarantine"
_SENTINELS = """\
from pathlib import Path

import pytest

EVENTS = Path(__file__).resolve().parents[1] / "events"


def record(name, phase):
    (EVENTS / f"{name}-{phase}").touch()


@pytest.fixture(autouse=True)
def lifecycle(request):
    record(request.node.name, "setup")
    yield
    record(request.node.name, "teardown")


def test_light():
    record("test_light", "call")


@pytest.mark.heavy
class TestHeavy:
    def test_heavy(self):
        record("test_heavy", "call")


@pytest.mark.billable
def test_billable():
    record("test_billable", "call")


@pytest.mark.heavy
@pytest.mark.billable
def test_both():
    record("test_both", "call")


@pytest.mark.contract
def test_contract():
    record("test_contract", "call")


@pytest.mark.contract
@pytest.mark.heavy
def test_heavy_contract():
    record("test_heavy_contract", "call")


@pytest.mark.e2e
def test_e2e():
    record("test_e2e", "call")


@pytest.mark.heavy
@pytest.mark.e2e
def test_heavy_e2e():
    record("test_heavy_e2e", "call")


@pytest.mark.host
def test_host():
    record("test_host", "call")


@pytest.mark.heavy
@pytest.mark.host
def test_heavy_host():
    record("test_heavy_host", "call")


@pytest.mark.contract
@pytest.mark.host
def test_contract_host():
    record("test_contract_host", "call")


@pytest.mark.heavy
@pytest.mark.quarantine
def test_quarantined():
    record("test_quarantined", "call")


@pytest.mark.billable
@pytest.mark.quarantine
def test_quarantined_billable():
    record("test_quarantined_billable", "call")
"""
_DESELECTION_REPORT = """\


def pytest_deselected(items):
    import os
    from pathlib import Path

    worker = os.environ.get("PYTEST_XDIST_WORKER", "serial")
    report = Path(__file__).resolve().parents[1] / f"deselected-{worker}.txt"
    with report.open("a", encoding="utf-8") as stream:
        for item in items:
            stream.write(f"{item.name}\\n")
"""


def mode_project(tmp_path: Path, owner: str) -> Path:
    project = tmp_path / f"{owner} with spaces"
    tests = project / "tests"
    tests.mkdir(parents=True)
    (project / "events").mkdir()
    if owner == "infra":
        configuration = _PYTEST_ROOT / "pyproject.toml"
        conftest = _PYTEST_ROOT / "tests" / "conftest.py"
    else:
        configuration = _TEMPLATES / "starter" / owner / "pyproject.toml"
        conftest = _TEMPLATES / "toolchain" / "python" / "tests" / "conftest.py"
    shutil.copyfile(configuration, project / "pyproject.toml")
    # The conftest's directory leads sys.path while it loads, as the copy beside an sdist's
    # tests relies on: the plugin loads there where the configured pythonpath does not exist.
    shutil.copyfile(_PLUGIN, tests / _PLUGIN.name)
    (tests / "conftest.py").write_text(
        conftest.read_text(encoding="utf-8") + _DESELECTION_REPORT, encoding="utf-8"
    )
    (tests / "test_sentinels.py").write_text(_SENTINELS, encoding="utf-8")
    return project


def shared_python_workflow_pytest_arguments() -> tuple[str, ...]:
    """The tests a Python project's own light lane runs, as the engine plans them, every
    test file selected."""
    planned = subprocess.run(
        [host_engine(), "project", "plan", "--root", _PYTHON_PROJECT],
        check=True,
        capture_output=True,
        text=True,
    )
    light = next(
        lane for lane in json.loads(planned.stdout)["lanes"] if lane["id"] == "quality-python"
    )
    (command,) = (
        shlex.split(line.replace("{selected}", ""))
        for line in light["tests"]
        if line.startswith("uv run ")
    )
    # What follows `||` lets a project with no tests yet pass.
    words = tuple(itertools.takewhile(lambda word: word != "||", command))
    return words[words.index("pytest") + 1 :]


def lane_pytest_arguments(toolchain: str, mode: str, *, granted: bool) -> tuple[str, ...]:
    """The pytest arguments of a Python toolchain's lane of mode, as the lane's bash expands
    them with or without the user's grant, every test file selected."""
    registry = tomllib.loads((_TEMPLATES / "registry.toml").read_text(encoding="utf-8"))
    owner = registry["toolchains"][toolchain].get("component-of", toolchain)
    (command,) = registry["toolchains"][owner]["modes"][mode]["tests"]
    # What follows `||` lets a project with no such tests pass; a retry selects nothing.
    selection = command.removesuffix(" || [ $? -eq 5 ]").replace("{selected}", "")
    selection = selection.replace("{reruns}", "")
    printed = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", 'function uv() { printf "%s\\0" "$@"; }; ' + selection],
        env={"PATH": os.environ["PATH"], **({"KEROACK_BILLABLE_TESTS": "1"} if granted else {})},
        capture_output=True,
        text=True,
        check=True,
    )
    words = printed.stdout.split("\0")[:-1]
    return tuple(words[words.index("pytest") + 1 :])


def run_pytest(
    project: Path,
    *arguments: str,
    workers: int = 0,
    billable: bool = False,
    read_only: str = "",
    extra: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    environment = os.environ.copy()
    for name in (
        "PYTEST_ADDOPTS",
        "PYTEST_PLUGINS",
        "PYTEST_XDIST_WORKER",
        "PYTHONPATH",
        "KEROACK_BILLABLE_TESTS",
        "KEROACK_BILLABLE_BUDGET_USD",
        "KEROACK_BILLABLE_LEDGER",
        "KEROACK_READ_ONLY",
        "KEROACK_IMPACT_RECORD",
        "KEROACK_IMPACT_ROOT",
        "KEROACK_IMPACT_MODE",
        "KEROACK_TEST_MODES",
        "KEROACK_TEST_SCOPE",
        "PYTHONDONTWRITEBYTECODE",
    ):
        environment.pop(name, None)
    environment["PYTEST_DISABLE_PLUGIN_AUTOLOAD"] = "1"
    if billable:
        environment["KEROACK_BILLABLE_TESTS"] = "1"
    if read_only:
        environment["KEROACK_READ_ONLY"] = read_only
    environment.update(extra or {})
    return subprocess.run(
        [
            sys.executable,
            "-m",
            "pytest",
            "-p",
            "xdist.plugin",
            "-n",
            str(workers),
            "--dist=loadgroup",
            "--max-worker-restart=0",
            "-q",
            *arguments,
        ],
        cwd=project,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=30,
    )


def assert_run_events(project: Path, admitted: set[str], *, workers: int = 0) -> None:
    assert {path.name for path in (project / "events").iterdir()} == {
        f"{name}-{phase}" for name in admitted for phase in ("setup", "call", "teardown")
    }
    reports = sorted(project.glob("deselected-*.txt"))
    assert len(reports) == (workers or 1)
    for report in reports:
        deselected = report.read_text(encoding="utf-8").splitlines()
        assert set(deselected) == _ALL_TESTS - admitted
        assert len(deselected) == len(set(deselected))


@pytest.mark.heavy
@pytest.mark.parametrize("owner", _PYTHON_OWNERS)
def test_the_python_light_lanes_test_command_runs_only_light(tmp_path: Path, owner: str) -> None:
    project = mode_project(tmp_path, owner)
    result = run_pytest(project, *shared_python_workflow_pytest_arguments())
    assert result.returncode == 0, result.stdout + result.stderr
    assert f"1 passed, {len(_ALL_TESTS) - 1} deselected" in result.stdout
    assert_run_events(project, {"test_light"})


@pytest.mark.heavy
@pytest.mark.parametrize("owner", _OWNERS)
@pytest.mark.parametrize(
    ("arguments", "billable", "admitted"),
    [
        ((), False, {"test_light"}),
        (
            ("-m", "heavy and not billable"),
            False,
            {
                "test_heavy",
                "test_heavy_contract",
                "test_heavy_e2e",
                "test_heavy_host",
                "test_quarantined",
            },
        ),
        (("-m", "not billable"), False, _ALL_TESTS - _BILLED),
        (("-m", "billable"), True, _BILLED),
    ],
)
def test_markers_select_and_billable_runs_only_with_the_opt_in(
    tmp_path: Path, owner: str, arguments: tuple[str, ...], billable: bool, admitted: set[str]
) -> None:
    project = mode_project(tmp_path, owner)
    result = run_pytest(project, *arguments, billable=billable)
    assert result.returncode == 0, result.stdout + result.stderr
    assert f"{len(admitted)} passed, {len(_ALL_TESTS - admitted)} deselected" in result.stdout
    assert_run_events(project, admitted)


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["found", "light", "declared", "empty", "load error"])
def test_a_mode_proof_keeps_pytest_collection_refusals_visible(tmp_path: Path, case: str) -> None:
    registry = tomllib.loads((_TEMPLATES / "registry.toml").read_text(encoding="utf-8"))
    command = registry["toolchains"]["python"].get("mode-check", "")
    assert command, "Python has no native mode-check"
    project = mode_project(tmp_path, "python-workspace")
    configuration = project / "pyproject.toml"
    configuration.write_text(
        configuration.read_text(encoding="utf-8").replace(
            "__PYTHON_DISTRIBUTION_NAME__", "mode-proof-fixture"
        ),
        encoding="utf-8",
    )
    source = project / "tests/test_sentinels.py"
    source.write_text(
        "from pathlib import Path\nimport pytest\n"
        + ("@pytest.mark.heavy\n" if case in ("found", "declared") else "")
        + '@pytest.mark.parametrize("value", [1, 2, 3])\n'
        + 'def test_member(value): Path("events/body-ran").touch()\n'
        + (
            '@pytest.mark.parametrize("value", [1, 2, 3])\n'
            'def test_light_member(value): Path("events/body-ran").touch()\n'
            if case == "declared"
            else ""
        ),
        encoding="utf-8",
    )
    if case == "empty":
        source.unlink()
    if case == "load error":
        source.write_text("not valid Python ???\n", encoding="utf-8")
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", command],
        cwd=project,
        env={
            "PATH": os.environ["PATH"],
            "UV_PROJECT_ENVIRONMENT": sys.prefix,
            "UV_PYTHON_DOWNLOADS": "never",
            "PYTHONDONTWRITEBYTECODE": "1",
            "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
            "PYTEST_PLUGINS": "xdist.plugin",
            "KEROACK_TEST_SCOPE": "sample",
            "KEROACK_TEST_MODES": "light heavy" if case == "declared" else "light",
        },
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    assert result.stdout == "", result.stdout
    assert result.returncode == (1 if case in ("found", "load error") else 0), result.stderr
    assert not any((project / "events").iterdir()), "a collection proof ran a test body"
    if case in ("light", "declared"):
        assert "tests/test_sentinels.py: 3" in result.stderr, result.stderr
        assert "::" not in result.stderr, result.stderr
        assert "tests collected" not in result.stderr, result.stderr
    if case == "found":
        assert (
            "sample holds a heavy test and does not declare that mode: add it to its modes\n"
            "tests/test_sentinels.py::test_member"
        ) in result.stderr, result.stderr
        for value in (1, 2, 3):
            assert f"tests/test_sentinels.py::test_member[{value}]" in result.stderr
    if case == "load error":
        assert "SyntaxError" in result.stderr, result.stderr
        assert "test_sentinels.py" in result.stderr, result.stderr


@pytest.mark.heavy
def test_a_mode_mark_inherited_from_a_base_class_must_be_declared(tmp_path: Path) -> None:
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").write_text(
        "import pytest\n"
        "@pytest.mark.heavy\n"
        "class Base:\n"
        "    def test_member(self): pass\n"
        "class TestInherited(Base): pass\n",
        encoding="utf-8",
    )
    result = run_pytest(project, extra={"KEROACK_TEST_MODES": "light"})
    output = result.stdout + result.stderr
    assert result.returncode not in (0, 5), output
    assert (
        "root holds a heavy test and does not declare that mode: add it to its modes\n"
        "tests/test_sentinels.py::TestInherited::test_member"
    ) in output, output


@pytest.mark.heavy
@pytest.mark.parametrize("toolchain", ["python", "python-tests"])
@pytest.mark.parametrize(
    ("mode", "granted", "admitted"),
    [
        ("contract", False, {"test_contract"}),
        ("heavy", False, {"test_heavy", "test_heavy_contract"}),
        ("host", False, {"test_host", "test_heavy_host", "test_contract_host"}),
        ("e2e", False, {"test_e2e", "test_heavy_e2e"}),
        ("billable", True, {"test_billable", "test_both"}),
        ("quarantine", False, {"test_quarantined"}),
        ("quarantine", True, {"test_quarantined", "test_quarantined_billable"}),
    ],
)
def test_each_lane_runs_the_tests_whose_last_mark_is_its_mode(
    tmp_path: Path, toolchain: str, mode: str, granted: bool, admitted: set[str]
) -> None:
    """A test marked for several modes runs in the lane of the modes table's last, and a
    quarantined billable one only with the grant, so the lanes and the bare light run share
    every test out once."""
    project = mode_project(tmp_path, "python-workspace")
    arguments = lane_pytest_arguments(toolchain, mode, granted=granted)
    result = run_pytest(project, *arguments, billable=granted)
    assert result.returncode == 0, result.stdout + result.stderr
    assert_run_events(project, admitted)


_EVERY_MODE = "light contract heavy host e2e billable quarantine"
_MARKS_LIGHT_HOST = """

import pytest


@pytest.hookimpl(tryfirst=True)
def pytest_collection_modifyitems(items):
    for item in items:
        if item.name == "test_light":
            item.add_marker(pytest.mark.host)
"""


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
@pytest.mark.parametrize("scope", [None, "suite"])
def test_a_run_fails_where_a_test_carries_a_mode_its_part_does_not_declare(
    tmp_path: Path, workers: int, scope: str | None
) -> None:
    """A lane told its part's modes (KEROACK_TEST_MODES, light among them) fails before any test
    runs where a collected test, deselected ones included, carries a mode the part does not
    declare, which no lane of the part would run; with every mode declared it runs as before."""
    project = mode_project(tmp_path, "python-workspace")
    every = run_pytest(project, workers=workers, extra={"KEROACK_TEST_MODES": _EVERY_MODE})
    assert every.returncode == 0, every.stdout + every.stderr
    shutil.rmtree(project / "events")
    (project / "events").mkdir()
    declarations = {"KEROACK_TEST_MODES": _EVERY_MODE.replace(" e2e", "")}
    if scope is not None:
        declarations["KEROACK_TEST_SCOPE"] = scope
    lacking = run_pytest(project, workers=workers, extra=declarations)
    output = lacking.stdout + lacking.stderr
    assert lacking.returncode not in (0, 5), output
    assert (
        f"{scope or 'root'} holds a e2e test and does not declare that mode: add it to its modes\n"
        "tests/test_sentinels.py::test_e2e\n"
        "tests/test_sentinels.py::test_heavy_e2e"
    ) in output, output
    assert not any((project / "events").iterdir())


@pytest.mark.heavy
def test_a_mode_a_hook_marks_before_deselection_must_be_declared(tmp_path: Path) -> None:
    """A conftest hook that marks a test before pytest's own deselection (tryfirst) gives it the
    mode: a part that does not declare it fails its run, the light lane's included."""
    project = mode_project(tmp_path, "python-workspace")
    conftest = project / "tests" / "conftest.py"
    conftest.write_text(conftest.read_text(encoding="utf-8") + _MARKS_LIGHT_HOST, encoding="utf-8")
    declared = _EVERY_MODE.replace(" host", "")
    result = run_pytest(project, "-m", _LIGHT, extra={"KEROACK_TEST_MODES": declared})
    output = result.stdout + result.stderr
    assert result.returncode not in (0, 5), output
    assert (
        "root holds a host test and does not declare that mode: add it to its modes\n"
        "tests/test_sentinels.py::test_contract_host\n"
        "tests/test_sentinels.py::test_heavy_host\n"
        "tests/test_sentinels.py::test_host\n"
        "tests/test_sentinels.py::test_light"
    ) in output, output


@pytest.mark.heavy
@pytest.mark.parametrize("toolchain", ["python", "python-tests"])
@pytest.mark.parametrize("granted", [False, True])
def test_declarations_follow_effective_lane_membership(
    tmp_path: Path, toolchain: str, granted: bool
) -> None:
    project = mode_project(tmp_path, "python-workspace")
    cases = {
        "heavy_e2e": ("heavy", "e2e"),
        "contract_heavy": ("contract", "heavy"),
        "quarantine_billable": ("quarantine", "billable"),
        "billable": ("billable",),
        "cassette": ("billable", "cassette"),
        **{
            f"cassette_{mode}": ("billable", "cassette", mode)
            for mode in ("heavy", "host", "e2e", "quarantine")
        },
    }
    for name, marks in cases.items():
        (project / "tests" / f"test_{name}.py").write_text(
            "import pytest\npytestmark = ["
            + ", ".join(f"pytest.mark.{mark}" for mark in marks)
            + "]\ndef test_member(): pass\n",
            encoding="utf-8",
        )
    (project / "tests/test_sentinels.py").unlink()
    overlap = run_pytest(
        project,
        "--collect-only",
        "tests/test_heavy_e2e.py",
        billable=granted,
        extra={"KEROACK_TEST_MODES": "light e2e"},
    )
    assert overlap.returncode in (0, 5), overlap.stdout + overlap.stderr
    ordered = run_pytest(
        project,
        "--collect-only",
        billable=granted,
        extra={"KEROACK_TEST_MODES": "light contract host billable quarantine"},
    )
    output = ordered.stdout + ordered.stderr
    assert ordered.returncode not in (0, 5), output
    assert output.index("root holds a heavy test") < output.index("root holds a e2e test"), output
    for mode in keroack_pytest_modes.MODES:
        arguments = lane_pytest_arguments(toolchain, mode, granted=granted)
        selected = run_pytest(project, *arguments, "--collect-only", billable=granted)
        assert selected.returncode in (0, 5), selected.stdout + selected.stderr
        members = {line for line in selected.stdout.splitlines() if line.startswith("tests/")}
        # Declaring every other mode must refuse exactly this lane's effective members,
        # even when the ordinary light selection deselects them all.
        declared = "light " + " ".join(name for name in keroack_pytest_modes.MODES if name != mode)
        result = run_pytest(
            project, "--collect-only", billable=granted, extra={"KEROACK_TEST_MODES": declared}
        )
        output = result.stdout + result.stderr
        diagnostic = f"root holds a {mode} test and does not declare that mode: add it to its modes"
        assert (result.returncode not in (0, 5)) == bool(members), output
        assert (diagnostic in output) == bool(members), output
        if members:
            assert diagnostic + "\n" + "\n".join(sorted(members)) in output, output


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("marks", "declared", "refused"),
    [
        ("", "light billable", True),
        ("", "light contract billable", False),
        *(
            (f"@pytest.mark.{mode}\n", f"light {mode} billable", False)
            for mode in ("heavy", "host", "e2e", "quarantine")
        ),
    ],
)
def test_a_cassette_test_the_contract_lane_replays_needs_contract_declared(
    tmp_path: Path, marks: str, declared: str, refused: bool
) -> None:
    """A billable test marked cassette, which the contract lane replays unless another mode's
    mark keeps it out of that lane, is a contract test too: a part that does not declare
    contract fails its run, as it would for a contract mark."""
    project = cassette_project(
        tmp_path, _PROVIDER.replace("@pytest.mark.cassette\n", "@pytest.mark.cassette\n" + marks)
    )
    result = run_pytest(project, "-m", _LIGHT, extra={"KEROACK_TEST_MODES": declared})
    output = result.stdout + result.stderr
    assert (
        "root holds a contract test and does not declare that mode: add it to its modes" in output
    ) == refused, output
    assert (result.returncode not in (0, 5)) == refused, output


@pytest.mark.heavy
@pytest.mark.parametrize("owner", ["infra", "python-workspace"])
@pytest.mark.parametrize(
    "arguments",
    [
        ("-m", "billable"),
        ("-m", "", "-k", "billable"),
        ("-m", "", "tests/test_sentinels.py::test_billable"),
    ],
)
def test_a_billable_test_fails_before_its_setup_without_the_opt_in(
    tmp_path: Path, owner: str, arguments: tuple[str, ...]
) -> None:
    project = mode_project(tmp_path, owner)
    result = run_pytest(project, *arguments)
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a billable test runs only with KEROACK_BILLABLE_TESTS=1" in result.stdout
    assert not [path for path in (project / "events").iterdir() if "billable" in path.name]


_SPEND = """\
from pathlib import Path

import pytest

EVENTS = Path(__file__).resolve().parents[1] / "events"


@pytest.fixture(autouse=True)
def lifecycle(request):
    (EVENTS / f"{request.node.name}-setup").touch()


@pytest.mark.billable(usd=0.4)
def test_first():
    pass


@pytest.mark.billable(usd=0.4)
def test_second():
    pass


@pytest.mark.billable(usd=0.4)
def test_third():
    pass


@pytest.mark.billable
def test_unbounded():
    pass
"""


def spend_project(tmp_path: Path) -> Path:
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_spend.py").write_text(_SPEND, encoding="utf-8")
    return project


def set_up(project: Path) -> list[str]:
    return sorted(path.name.removesuffix("-setup") for path in (project / "events").iterdir())


@pytest.mark.heavy
def test_a_budget_without_the_grant_runs_no_billable_test(tmp_path: Path) -> None:
    """Billable tests run only with the user's grant: a caller's budget alone fails each before
    its setup and reserves nothing."""
    project = spend_project(tmp_path)
    ledger = tmp_path / "ledger.json"
    result = run_pytest(
        project,
        "-m",
        "billable",
        "tests/test_spend.py::test_first",
        extra={"KEROACK_BILLABLE_BUDGET_USD": "1", "KEROACK_BILLABLE_LEDGER": str(ledger)},
    )
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a billable test runs only with KEROACK_BILLABLE_TESTS=1" in result.stdout
    assert not ledger.exists()
    assert set_up(project) == []


@pytest.mark.heavy
def test_a_granted_run_spends_within_its_budget_and_fails_the_rest_before_their_setup(
    tmp_path: Path,
) -> None:
    """In a run the user grants, a caller's budget holds billable tests: each reserves the most it
    names before its setup, and one whose reservation would pass the budget fails there instead."""
    project = spend_project(tmp_path)
    result = run_pytest(
        project,
        "-m",
        "billable",
        "-k",
        "not unbounded",
        "tests/test_spend.py",
        billable=True,
        extra={"KEROACK_BILLABLE_BUDGET_USD": "1"},
    )
    assert result.returncode == 1, result.stdout + result.stderr
    assert set_up(project) == ["test_first", "test_second"]
    assert (
        "the billable budget is spent: $0.80 of $1.00 reserved, and test_third would take $0.40"
        in result.stdout
    )
    assert "this run reserved $0.80; its ledger holds $0.80 of a $1.00 budget" in result.stdout


@pytest.mark.heavy
def test_a_budgeted_run_fails_a_billable_test_that_names_no_most(tmp_path: Path) -> None:
    project = spend_project(tmp_path)
    result = run_pytest(
        project,
        "-m",
        "billable",
        "tests/test_spend.py::test_unbounded",
        billable=True,
        extra={"KEROACK_BILLABLE_BUDGET_USD": "1"},
    )
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a budgeted run's billable test names the most one run of it may spend" in result.stdout
    assert set_up(project) == []


@pytest.mark.heavy
def test_a_ledger_the_caller_names_keeps_one_budget_across_runs(tmp_path: Path) -> None:
    """A night's runs reserve from the one ledger its scheduler names, so its budget holds
    across them."""
    project = spend_project(tmp_path)
    night = {
        "KEROACK_BILLABLE_BUDGET_USD": "0.6",
        "KEROACK_BILLABLE_LEDGER": str(tmp_path / "night"),
    }
    first = run_pytest(
        project, "-m", "billable", "tests/test_spend.py::test_first", billable=True, extra=night
    )
    assert first.returncode == 0, first.stdout + first.stderr
    second = run_pytest(
        project, "-m", "billable", "tests/test_spend.py::test_second", billable=True, extra=night
    )
    assert second.returncode == 1, second.stdout + second.stderr
    assert "$0.40 of $0.60 reserved, and test_second would take $0.40" in second.stdout
    assert set_up(project) == ["test_first"]


@pytest.mark.heavy
def test_a_run_without_the_opt_in_leaves_the_ledger_it_is_given_alone(tmp_path: Path) -> None:
    """Every act job reaches the engine's ledger directory, so a run without the user's grant or
    a budget writes nothing there: its billable tests fail before their setup."""
    project = spend_project(tmp_path)
    ledgers = tmp_path / "ledgers"
    ledgers.mkdir()
    given = {"KEROACK_BILLABLE_LEDGER": str(ledgers / "run.json")}
    result = run_pytest(project, "-m", "billable", "tests/test_spend.py", extra=given)
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a billable test runs only with KEROACK_BILLABLE_TESTS=1" in result.stdout
    assert list(ledgers.iterdir()) == []
    assert set_up(project) == []


@pytest.mark.heavy
def test_xdist_workers_reserve_from_their_runs_one_ledger(tmp_path: Path) -> None:
    project = spend_project(tmp_path)
    result = run_pytest(
        project,
        "-m",
        "billable",
        "-k",
        "not unbounded",
        "tests/test_spend.py",
        workers=2,
        billable=True,
        extra={"KEROACK_BILLABLE_BUDGET_USD": "0.5"},
    )
    assert result.returncode == 1, result.stdout + result.stderr
    assert len(set_up(project)) == 1
    assert "this run reserved $0.40; its ledger holds $0.40 of a $0.50 budget" in result.stdout


_REPORTED = """\
import os

import pytest

pytestmark = pytest.mark.heavy


def test_passes():
    pass


def test_fails():
    assert False


@pytest.mark.skip(reason="not here")
def test_skipped():
    pass


@pytest.fixture
def broken():
    raise RuntimeError("setup")


def test_errs_in_setup(broken):
    pass


@pytest.mark.parametrize("case", ["a b", "c"])
def test_cases(case):
    pass


@pytest.mark.xdist_group(name="together")
@pytest.mark.parametrize("case", ["d@e"])
def test_grouped(case):
    assert False


def test_raises():
    raise RuntimeError("not an assertion")


def test_fails_explicitly():
    pytest.fail("explicitly")


def test_runs_without_the_report():
    assert "KEROACK_REPORT" not in os.environ
"""


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
def test_a_run_reports_each_tests_outcome_where_its_lane_asks(tmp_path: Path, workers: int) -> None:
    """KEROACK_REPORT names the file the run reports its tests in, which a test's own pytest run
    does not inherit, each by the id that runs it alone: xdist's loadgroup appends a grouped
    test's group to its id, which then selects nothing."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    (project / "tests/test_reported.py").write_text(_REPORTED, encoding="utf-8")
    report = tmp_path / "lane report.json"
    result = run_pytest(
        project, "-m", "heavy", workers=workers, extra={"KEROACK_REPORT": str(report)}
    )
    assert result.returncode == 1, result.stdout + result.stderr
    module = "tests/test_reported.py::"
    assert json.loads(report.read_text(encoding="utf-8")) == {
        "tests": [
            {"id": f"{module}test_cases[a b]", "outcome": "passed"},
            {"id": f"{module}test_cases[c]", "outcome": "passed"},
            {
                "id": f"{module}test_errs_in_setup",
                "outcome": "failed",
                "phase": "setup",
                "kind": "error",
            },
            {
                "id": f"{module}test_fails",
                "outcome": "failed",
                "phase": "call",
                "kind": "assertion",
            },
            {
                "id": f"{module}test_fails_explicitly",
                "outcome": "failed",
                "phase": "call",
                "kind": "assertion",
            },
            {
                "id": f"{module}test_grouped[d@e]",
                "outcome": "failed",
                "phase": "call",
                "kind": "assertion",
            },
            {"id": f"{module}test_passes", "outcome": "passed"},
            {"id": f"{module}test_raises", "outcome": "failed", "phase": "call", "kind": "error"},
            {"id": f"{module}test_runs_without_the_report", "outcome": "passed"},
            {"id": f"{module}test_skipped", "outcome": "skipped"},
        ],
        "flaky": [],
        "complete": True,
        "build": "passed",
    }


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
@pytest.mark.parametrize(
    ("modules", "cause"),
    [
        (
            {
                "test_imports.py": "import absent_module\n",
                "test_names.py": "undefined_name\n",
                "test_attributes.py": "import os\n\nos.absent_attribute\n",
            },
            "unresolved",
        ),
        (
            {"test_imports.py": "import absent_module\n", "test_raises.py": "raise OSError(1)\n"},
            "other",
        ),
        ({"test_syntax.py": "def broken(:\n"}, "other"),
    ],
    ids=["unresolved", "mixed", "syntax"],
)
def test_a_failed_collection_says_whether_its_every_error_left_a_name_unresolved(
    tmp_path: Path, workers: int, modules: dict[str, str], cause: str
) -> None:
    """A run whose collection fails reports its build failed, and why: unresolved where every
    module that failed to import raised an ImportError, ModuleNotFoundError, NameError or
    AttributeError, a test of a change on the code before it, else other."""
    project = mode_project(tmp_path, "python-workspace")
    for name, text in modules.items():
        (project / "tests" / name).write_text(text, encoding="utf-8")
    report = tmp_path / "report.json"
    result = run_pytest(project, workers=workers, extra={"KEROACK_REPORT": str(report)})
    assert result.returncode != 0, result.stdout + result.stderr
    reported = json.loads(report.read_text(encoding="utf-8"))
    assert (reported["build"], reported.get("build_cause")) == ("failed", cause)


_FLAKY = """\
import os
from pathlib import Path

import pytest

pytestmark = pytest.mark.heavy


def test_fails_then_passes():
    marker = Path(os.environ["FLAKY_MARKER"])
    Path("tests/data.txt").read_text()
    if not marker.exists():
        marker.touch()
        raise AssertionError("the first attempt fails")


def test_always_fails():
    assert False


def test_passes():
    pass
"""


@pytest.mark.parametrize("owner", _PYTHON_OWNERS)
def test_each_python_starter_renders_and_locks_the_plugin_its_retry_runs(owner: str) -> None:
    """A Python project's lanes retry a failed test by pytest-rerunfailures, which each Python
    starter's rendered development dependencies and their lock hold."""
    registry = tomllib.loads((_TEMPLATES / "registry.toml").read_text(encoding="utf-8"))
    assert registry["toolchains"]["python"]["tests"]["reruns"].startswith("--reruns ")
    configuration = tomllib.loads(
        (_TEMPLATES / "starter" / owner / "pyproject.toml").read_text(encoding="utf-8")
    )
    assert "pytest-rerunfailures>=16.7" in configuration["dependency-groups"]["dev"]
    lock = tomllib.loads((_TEMPLATES / "toolchain/python/uv.lock").read_text(encoding="utf-8"))
    assert "pytest-rerunfailures" in {package["name"] for package in lock["package"]}


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
def test_a_run_names_each_test_its_runner_passed_on_a_retry_flaky(
    tmp_path: Path, workers: int
) -> None:
    """A test that fails, then passes on pytest-rerunfailures' retry, passes and is flaky in
    the run's report, which its lane's coordinator reads; one that fails every attempt fails."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    (project / "tests/test_flaky.py").write_text(_FLAKY, encoding="utf-8")
    (project / "tests/data.txt").write_text("data\n", encoding="utf-8")
    # The checkout's .cache/lanes, as the plan names it, which a fresh checkout lacks.
    report = tmp_path / ".cache/lanes/quality-heavy.json"
    extra = {"KEROACK_REPORT": str(report), "FLAKY_MARKER": str(tmp_path / "attempted")}
    retry = ("-p", "pytest_rerunfailures", "--reruns", "1", "-m", "heavy")
    result = run_pytest(project, *retry, workers=workers, extra=extra)
    assert result.returncode == 1, result.stdout + result.stderr
    assert report.exists(), result.stdout + result.stderr
    module = "tests/test_flaky.py::"
    assert json.loads(report.read_text(encoding="utf-8")) == {
        "tests": [
            {
                "id": f"{module}test_always_fails",
                "outcome": "failed",
                "phase": "call",
                "kind": "assertion",
            },
            {"id": f"{module}test_fails_then_passes", "outcome": "passed"},
            {"id": f"{module}test_passes", "outcome": "passed"},
        ],
        "flaky": [f"{module}test_fails_then_passes"],
        "complete": True,
        "build": "passed",
    }


_PROVIDER = """\
import json
import os
import urllib.parse
import urllib.request
from pathlib import Path

import pytest


def key():
    \"\"\"The provider's key, from the environment or .secret, as a client reads it.\"\"\"
    secret = Path(__file__).resolve().parents[1] / ".secret"
    if "PROVIDER_KEY" in os.environ or not secret.exists():
        return os.environ.get("PROVIDER_KEY", "")
    return secret.read_text(encoding="utf-8").partition("=")[2].strip()


@pytest.mark.billable(usd=0.1)
@pytest.mark.cassette
def test_asks_the_provider():
    path = "/v1/" + urllib.parse.quote(key(), safe="") + "/answer"
    request = urllib.request.Request(
        os.environ["PROVIDER_URL"] + path + "?key=" + key() + "&q=hello",
        headers={"Authorization": "Bearer " + key(), "Content-Type": "application/json"},
        data=json.dumps({"key": key(), "question": "hello"}).encode(),
    )
    with urllib.request.urlopen(request) as response:
        body = response.read()
        assert int(response.headers["Content-Length"]) == len(body)
        assert response.headers["X-Echo"] == key()
    assert json.loads(body) == {"answer": "world", "echo": key()}
"""
# A key a URL percent-encodes and JSON escapes.
_KEY = 'sk-test/0123+4567"89abcdef'
_RECORDED = "tests/cassettes/test_provider/test_asks_the_provider.yaml"


def cassette_project(tmp_path: Path, source: str = _PROVIDER) -> Path:
    """A project whose billable test asks a provider through a cassette; its .secret.example
    names the provider's key."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    (project / "tests/test_provider.py").write_text(source, encoding="utf-8")
    (project / ".secret.example").write_text("PROVIDER_KEY=\n", encoding="utf-8")
    return project


@contextmanager
def provider(reason: bool = False) -> Iterator[tuple[str, list[str]]]:
    """A paid provider's stand-in on loopback: it answers each question, echoing the key it was
    sent in its body and a header (and, given reason, its status line) and setting a session
    cookie, and keeps the path of each request it answers."""
    hits: list[str] = []

    class Handler(BaseHTTPRequestHandler):
        def do_POST(self) -> None:
            sent = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            hits.append(self.path)
            payload = json.dumps({"answer": "world", "echo": sent["key"]}).encode()
            self.send_response(200, sent["key"] if reason else None)
            self.send_header("Content-Type", "application/json")
            self.send_header("X-Echo", sent["key"])
            self.send_header("Set-Cookie", "session=0123456789abcdef")
            self.send_header("Content-Length", str(len(payload)))
            self.end_headers()
            self.wfile.write(payload)

        def log_message(self, *arguments: object) -> None:
            pass

    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield f"http://127.0.0.1:{server.server_address[1]}", hits
    finally:
        server.shutdown()
        server.server_close()


def record(project: Path, url: str) -> subprocess.CompletedProcess[str]:
    """A granted billable run within a budget, with the provider's key in its environment."""
    return run_pytest(
        project,
        *lane_pytest_arguments("python", "billable", granted=True),
        billable=True,
        extra={"KEROACK_BILLABLE_BUDGET_USD": "1", "PROVIDER_URL": url, "PROVIDER_KEY": _KEY},
    )


@pytest.mark.heavy
@pytest.mark.parametrize("source", ["environment", "file"])
def test_a_billable_run_records_a_cassette_tests_responses_sanitized(
    tmp_path: Path, source: str
) -> None:
    """Headers and query parameters that carry credentials read <redacted>, and the value of
    each variable .secret.example names, from the environment or .secret, reads <NAME>."""
    project = cassette_project(tmp_path)
    # A value too short to find without mangling the rest stays.
    (project / ".secret.example").write_text("PROVIDER_KEY=\nPROVIDER_REGION=\n", encoding="utf-8")
    environment = {"KEROACK_BILLABLE_BUDGET_USD": "1", "PROVIDER_REGION": "world"}
    if source == "environment":
        environment["PROVIDER_KEY"] = _KEY
    else:
        (project / ".secret").write_text(f"PROVIDER_KEY={_KEY}\n", encoding="utf-8")
    with provider() as (url, hits):
        result = run_pytest(
            project,
            *lane_pytest_arguments("python", "billable", granted=True),
            billable=True,
            extra={**environment, "PROVIDER_URL": url},
        )
    assert result.returncode == 0, result.stdout + result.stderr
    assert len(hits) == 1
    text = (project / _RECORDED).read_text(encoding="utf-8")
    assert _KEY not in text
    cassette = yaml.safe_load(text)
    (interaction,) = cassette["interactions"]
    sent, answered = interaction["request"], interaction["response"]
    assert sent["headers"]["Authorization"] == ["<redacted>"]
    assert sent["uri"].endswith("/v1/<PROVIDER_KEY>/answer?key=<redacted>&q=hello")
    assert json.loads(sent["body"]) == {"key": "<PROVIDER_KEY>", "question": "hello"}
    assert answered["headers"]["Set-Cookie"] == ["<redacted>"]
    assert answered["headers"]["X-Echo"] == ["<PROVIDER_KEY>"]
    assert json.loads(answered["body"]["string"]) == {"answer": "world", "echo": "<PROVIDER_KEY>"}
    assert cassette["keroack"]["recorded"] == datetime.datetime.now(datetime.UTC).date().isoformat()


@pytest.mark.heavy
def test_the_contract_lane_replays_a_cassette_without_the_provider_or_its_key(
    tmp_path: Path,
) -> None:
    """Replayed read-only and offline, nothing is spent: the test reads its key's placeholder."""
    project = cassette_project(tmp_path)
    with provider() as (url, hits):
        recorded = record(project, url)
        assert recorded.returncode == 0, recorded.stdout + recorded.stderr
    replayed = run_pytest(
        project,
        *lane_pytest_arguments("python", "contract", granted=False),
        read_only="1",
        extra={"PROVIDER_URL": url},
    )
    assert replayed.returncode == 0, replayed.stdout + replayed.stderr
    assert "1 passed" in replayed.stdout
    assert len(hits) == 1


@pytest.mark.heavy
def test_a_cassette_test_without_its_cassette_skips_in_the_contract_lane(tmp_path: Path) -> None:
    project = cassette_project(tmp_path)
    result = run_pytest(
        project,
        "-rs",
        *lane_pytest_arguments("python", "contract", granted=False),
        extra={"PROVIDER_URL": "http://127.0.0.1:9"},
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert "no cassette yet: a billable run records it" in result.stdout


@pytest.mark.heavy
@pytest.mark.parametrize("cassette", ["fresh", "a week old", "from another test source"])
def test_a_billable_run_rerecords_a_stale_cassette_alone(tmp_path: Path, cassette: str) -> None:
    """A fresh cassette replays, reserving nothing; one a week old, or recorded from another
    version of its test's source, records again."""
    project = cassette_project(tmp_path)
    recorded = project / _RECORDED
    with provider() as (url, hits):
        assert record(project, url).returncode == 0
        if cassette == "a week old":
            data = yaml.safe_load(recorded.read_text(encoding="utf-8"))
            week = datetime.datetime.now(datetime.UTC).date() - datetime.timedelta(days=7)
            data["keroack"]["recorded"] = week.isoformat()
            recorded.write_text(yaml.safe_dump(data), encoding="utf-8")
        elif cassette == "from another test source":
            test = project / "tests/test_provider.py"
            test.write_text(
                test.read_text(encoding="utf-8")
                .replace("== {", "== dict(**{", 1)
                .replace('"echo": key()}', '"echo": key()})', 1),
                encoding="utf-8",
            )
        again = record(project, url)
    assert again.returncode == 0, again.stdout + again.stderr
    spent = "0.00" if cassette == "fresh" else "0.10"
    assert f"this run reserved ${spent}" in again.stdout
    assert len(hits) == (1 if cassette == "fresh" else 2)
    assert len(yaml.safe_load(recorded.read_text(encoding="utf-8"))["interactions"]) == 1


@pytest.mark.heavy
def test_a_cassette_replays_failure_inside_a_responses_with_block_fails_its_test(
    tmp_path: Path,
) -> None:
    """A with block around a replayed urllib response lets its test's failure through."""
    project = cassette_project(tmp_path)
    with provider() as (url, _):
        assert record(project, url).returncode == 0
    test = project / "tests/test_provider.py"
    test.write_text(
        test.read_text(encoding="utf-8").replace(
            "        body = response.read()\n",
            "        body = response.read()\n        assert not body\n",
        ),
        encoding="utf-8",
    )
    replayed = run_pytest(
        project,
        *lane_pytest_arguments("python", "contract", granted=False),
        extra={"PROVIDER_URL": url},
    )
    assert replayed.returncode == 1, replayed.stdout + replayed.stderr
    assert "1 failed" in replayed.stdout


@pytest.mark.heavy
def test_a_cassette_that_would_hold_a_secrets_value_is_refused(tmp_path: Path) -> None:
    """What the sanitizing leaves, here a status line, keeps the cassette from being written."""
    project = cassette_project(tmp_path)
    with provider(reason=True) as (url, _):
        result = record(project, url)
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a cassette would hold the value of PROVIDER_KEY" in result.stdout
    assert not (project / _RECORDED).exists()


@pytest.mark.heavy
def test_a_cassette_test_without_vcrpy_names_the_dependency(tmp_path: Path) -> None:
    project = cassette_project(tmp_path)
    (project / "tests/vcr.py").write_text('raise ImportError("no vcrpy")\n', encoding="utf-8")
    with provider() as (url, hits):
        result = record(project, url)
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a cassette test needs vcrpy in its project's dev group" in result.stdout
    assert hits == []


@pytest.mark.heavy
def test_a_cassette_test_is_billable(tmp_path: Path) -> None:
    project = cassette_project(tmp_path, _PROVIDER.replace("@pytest.mark.billable(usd=0.1)\n", ""))
    result = run_pytest(
        project,
        *lane_pytest_arguments("python", "contract", granted=False),
        extra={"PROVIDER_URL": "http://127.0.0.1:9"},
    )
    assert result.returncode == 1, result.stdout + result.stderr
    assert "a cassette test records live responses in a billable run: mark it billable" in (
        result.stdout
    )


@pytest.mark.heavy
@pytest.mark.parametrize("owner", ["infra", "python-workspace"])
def test_a_billable_node_id_stays_deselected_by_the_configured_selection(
    tmp_path: Path, owner: str
) -> None:
    project = mode_project(tmp_path, owner)
    result = run_pytest(project, "tests/test_sentinels.py::test_billable")
    assert result.returncode == 5, result.stdout + result.stderr
    assert not list((project / "events").iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize("toolchain", ["python", "python-tests"])
def test_named_files_run_marked_tests_and_keep_billable_guards(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, toolchain: str
) -> None:
    root = tmp_path / "native mode selection"
    project = root / "component" if toolchain == "python-tests" else root
    (root / ".keroack").mkdir(parents=True)
    marker = '[project]\nschema = 1\nname = "mode-fixture"\n'
    if toolchain == "python-tests":
        marker += '[components.selected]\npath = "component"\n'
    marker += 'modes = ["contract", "heavy", "billable"]\n'
    (root / ".keroack/project.toml").write_text(marker, encoding="utf-8")
    locked = REPOSITORY_ROOT / "provision/internal/project/testdata/native-python-tests"
    for directory in {root, project}:
        directory.mkdir(parents=True, exist_ok=True)
        for filename in ("pyproject.toml", "uv.lock"):
            shutil.copyfile(locked / filename, directory / filename)
    tests = project / "tests"
    tests.mkdir()
    shutil.copyfile(_PLUGIN, tests / _PLUGIN.name)
    (tests / "conftest.py").write_text(
        'pytest_plugins = ["keroack_pytest_modes"]\n', encoding="utf-8"
    )
    (tests / "test_selected.py").write_text(
        "import pytest\n\n@pytest.mark.contract\ndef test_contract():\n    assert 6 * 7 == 42\n\n"
        "@pytest.mark.heavy\ndef test_heavy():\n    assert 40 + 2 == 42\n",
        encoding="utf-8",
    )
    (tests / "test_unselected.py").write_text(
        "raise AssertionError('an unselected test was imported')\n", encoding="utf-8"
    )
    (tests / "test_billable.py").write_text(
        "from pathlib import Path\nimport pytest\n\n"
        "@pytest.fixture(autouse=True)\ndef spending_setup():\n"
        "    Path('spent').touch()\n\n@pytest.mark.billable\ndef test_billable():\n"
        "    Path('spent').touch()\n",
        encoding="utf-8",
    )
    for name in ("KEROACK_BILLABLE_TESTS", "KEROACK_BILLABLE_BUDGET_USD"):
        monkeypatch.delenv(name, raising=False)
    environment: dict[str, str] = {}
    # project test resolves its own host cache. Carry the offline lane's warm mount and
    # policy into that resolution, which also activates the managed interpreter.
    if os.environ.get("KEROACK_OFFLINE") == "1":
        environment["KEROACK_CACHE_OFFLINE"] = "true"
        if cache := os.environ.get("UV_CACHE_DIR"):
            environment["KEROACK_CACHE_UV_PATH"] = cache
    command: list[str | Path] = [host_engine(), "project", "test", "--root", root, "--"]
    selected = (tests / "test_selected.py").relative_to(root)
    result = run([*command, selected], cwd=root, env=environment, check=False)
    assert result.returncode == 0, result.stdout + result.stderr
    assert "2 passed" in result.stdout

    billable = (tests / "test_billable.py").relative_to(root)
    refused = run([*command, billable], cwd=root, env=environment, check=False)
    assert refused.returncode == 1, refused.stdout + refused.stderr
    assert "a billable test runs only with KEROACK_BILLABLE_TESTS=1" in refused.stdout
    assert not (project / "spent").exists()


@pytest.mark.heavy
@pytest.mark.parametrize("owner", ["infra", "python-workspace"])
def test_xdist_workers_select_the_same_tests(tmp_path: Path, owner: str) -> None:
    project = mode_project(tmp_path, owner)
    result = run_pytest(project, "-m", "not billable", workers=2)
    assert result.returncode == 0, result.stdout + result.stderr
    assert f"{len(_ALL_TESTS - _BILLED)} passed" in result.stdout
    assert_run_events(project, _ALL_TESTS - _BILLED, workers=2)


@pytest.mark.parametrize(
    "config_path",
    [
        _PYTEST_ROOT / "pyproject.toml",
        _TEMPLATES / "starter" / "python-workspace" / "pyproject.toml",
        _TEMPLATES / "starter" / "python-service" / "pyproject.toml",
        _TEMPLATES / "starter" / "python-library" / "pyproject.toml",
    ],
    ids=lambda path: path.relative_to(REPOSITORY_ROOT).as_posix(),
)
def test_pytest_retention_policy_is_configured(config_path: Path) -> None:
    data = tomllib.loads(config_path.read_text(encoding="utf-8"))
    ini = data["tool"]["pytest"]["ini_options"]
    assert ini["tmp_path_retention_policy"] == "failed"
    assert ini["tmp_path_retention_count"] == 2


@pytest.mark.heavy
def test_scratch_lives_in_the_private_temporary_root(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    """Every run shares one scratch, whose numbered sessions pytest's own retention removes: a
    checkout's own, such as a gate's, would outlive its run."""
    monkeypatch.setattr(keroack_pytest_modes.tempfile, "tempdir", str(tmp_path))
    scratch = keroack_pytest_modes.scratch_root()
    assert scratch == tmp_path.resolve() / "infra" / "scratch"
    if os.name != "nt":
        (tmp_path / "infra").chmod(0o777)
        with pytest.raises(pytest.UsageError, match="not a private directory"):
            keroack_pytest_modes.scratch_root()


def test_a_repository_loads_the_modes_in_two_lines() -> None:
    """The pytest configuration's pythonpath names the plugin's directory, which holds the
    plugin as its sole top-level module so no sibling module becomes importable, and
    tests/conftest.py names the plugin; its addopts makes a bare run light."""
    assert [path.name for path in sorted(_PLUGIN.parent.glob("*.py"))] == [_PLUGIN.name]
    assert not (_PLUGIN.parent / "tests" / "__init__.py").exists()
    for conftest_path in (
        _TEMPLATES / "toolchain" / "python" / "tests" / "conftest.py",
        _PYTEST_ROOT / "tests" / "conftest.py",
    ):
        conftest = conftest_path.read_text(encoding="utf-8")
        code = [line for line in conftest.splitlines() if line and not line.startswith("#")]
        assert code == ['pytest_plugins = ["keroack_pytest_modes"]']
    for owner in _PYTHON_OWNERS:
        ini = read_ini(_TEMPLATES / "starter" / owner / "pyproject.toml")
        assert ini["pythonpath"] == ["third_party/keroack/infra/tools/pytest"]
        assert "markers" not in ini
        assert shlex.split(ini["addopts"])[-2:] == ["-m", _LIGHT]
    ini = read_ini(_PYTEST_ROOT / "pyproject.toml")
    assert ini["pythonpath"] == ["."]
    assert shlex.split(ini["addopts"])[-2:] == ["-m", _LIGHT]


@pytest.mark.heavy
@pytest.mark.parametrize("cpu_field", [0, 1, 2, 3])
def test_a_light_test_passes_after_spending_much_cpu_time(tmp_path: Path, cpu_field: int) -> None:
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests" / "test_spending.py").write_text(
        f"""import os


def test_spending(monkeypatch):
    times = list(os.times())
    times[{cpu_field}] += 3771
    monkeypatch.setattr(os, "times", lambda: os.times_result(times))
""",
        encoding="utf-8",
    )
    result = run_pytest(project, "tests/test_spending.py")
    assert result.returncode == 0, result.stdout + result.stderr
    assert "1 passed" in result.stdout
    assert "CPU" not in result.stdout + result.stderr


@pytest.mark.heavy
def test_pytest_offers_no_cpu_limit_ini_option(tmp_path: Path) -> None:
    project = mode_project(tmp_path, "python-workspace")
    result = run_pytest(project, "--help")
    assert result.returncode == 0, result.stdout + result.stderr
    assert "CPU seconds a light test" not in result.stdout


_TOUCHING = """\
import os
import socket
import subprocess
import sys
import tempfile


def test_pure():
    assert sum(range(4)) == 6


def test_imports_a_module_lazily():
    import lazily_imported

    assert lazily_imported.VALUE == 1


def test_writes():
    with open(os.path.join(tempfile.gettempdir(), "kept"), "w") as kept:
        kept.write("kept")


def test_takes_a_temporary_path(tmp_path):
    pass


def test_runs_a_subprocess():
    subprocess.run([sys.executable, "-c", "pass"], check=True)


def test_opens_a_socket():
    with socket.socket() as connection:
        try:
            connection.connect(("127.0.0.1", 9))
        except OSError:
            pass
"""


@pytest.mark.heavy
def test_a_read_only_lanes_test_neither_writes_nor_runs_nor_connects(tmp_path: Path) -> None:
    """A light or contract lane's test that touches the world fails, naming how, even when it
    swallows the error; elsewhere the same tests pass."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests" / "test_touching.py").write_text(_TOUCHING, encoding="utf-8")
    # An import is no write of the test's, though Python would cache the module's bytecode.
    (project / "tests" / "lazily_imported.py").write_text("VALUE = 1\n", encoding="utf-8")
    result = run_pytest(project, "-rfE", "tests/test_touching.py", read_only="1")
    assert result.returncode == 1, result.stdout + result.stderr
    assert "3 failed, 2 passed, 1 error" in result.stdout, result.stdout
    failed = {
        line.split()[1].rpartition("::")[2]
        for line in result.stdout.splitlines()
        if line.startswith(("FAILED", "ERROR"))
    }
    assert failed == {
        "test_writes",
        "test_takes_a_temporary_path",
        "test_runs_a_subprocess",
        "test_opens_a_socket",
    }
    for touched in ("writes", "runs a subprocess", "opens a socket"):
        assert f"a read-only lane's test {touched}" in result.stdout, touched
    result = run_pytest(project, "tests/test_touching.py")
    assert result.returncode == 0, result.stdout + result.stderr
    assert "6 passed" in result.stdout


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
def test_a_report_names_the_tests_a_read_only_lane_would_refuse(
    tmp_path: Path, workers: int
) -> None:
    """Report mode runs the tests as they are and names, at the end, each one that touches the
    world and how: what a suite's move to read-only lanes would mark heavy."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests" / "test_touching.py").write_text(_TOUCHING, encoding="utf-8")
    (project / "tests" / "lazily_imported.py").write_text("VALUE = 1\n", encoding="utf-8")
    result = run_pytest(project, "tests/test_touching.py", workers=workers, read_only="report")
    assert result.returncode == 0, result.stdout + result.stderr
    assert "6 passed" in result.stdout
    assert "tests a read-only lane refuses" in result.stdout, result.stdout
    section = result.stdout.split("tests a read-only lane refuses", 1)[1].splitlines()[1:]
    named = sorted(line for line in section if line.startswith("tests/"))
    assert [line.split(": ", 1)[0] for line in named] == [
        f"tests/test_touching.py::{test}"
        for test in (
            "test_opens_a_socket",
            "test_runs_a_subprocess",
            "test_takes_a_temporary_path",
            "test_writes",
        )
    ]
    assert named[0].endswith(": opens a socket")
    assert named[1].endswith(": runs a subprocess")
    assert ": writes " in named[2]
    assert ": writes " in named[3]


def read_ini(path: Path) -> dict[str, Any]:
    ini: dict[str, Any] = tomllib.loads(path.read_text(encoding="utf-8"))["tool"]["pytest"][
        "ini_options"
    ]
    return ini


def test_infra_runs_its_own_suite_on_every_worker_its_share_allows() -> None:
    """Infra's lane ran 1,391 tests on one worker (33 minutes). xdist's own -n auto takes the
    caller's PYTEST_XDIST_AUTO_NUM_WORKERS share, and loadgroup keeps xdist_group tests
    together, as hosted CI already runs them; an explicit -n on the command line still wins."""
    config = tomllib.loads((_PYTEST_ROOT / "pyproject.toml").read_text(encoding="utf-8"))
    options = shlex.split(config["tool"]["pytest"]["ini_options"]["addopts"])
    assert options[options.index("-n") + 1] == "auto"
    assert "--dist=loadgroup" in options


def test_a_read_is_attributed_to_the_innermost_repository_frame() -> None:
    """A read belongs to the repository code that asked for it, whatever library or importlib
    frame opened the file: the plugin and the environment are no reader, even inside the root."""
    recorder = keroack_pytest_modes.Recorder(
        "/repo",
        "light",
        Path("/record"),
        environment="/repo/.venv",
        plugin="/repo/tests/keroack_pytest_modes.py",
    )
    frames = [
        "/repo/tests/keroack_pytest_modes.py",
        "/repo/.venv/lib/python3.14/site-packages/library.py",
        "<frozen importlib._bootstrap>",
        "/usr/lib/python3.14/pathlib/__init__.py",
        "/repo/src/helper.py",
        "/repo/tests/test_a.py",
    ]
    assert recorder.reader(frames) == "src/helper.py"
    assert recorder.reader(frames[:4]) is None


def test_a_bytecode_read_counts_as_its_source() -> None:
    """The import system reads a module's cached bytecode instead of its source, which is the
    file a change touches."""
    recorder = keroack_pytest_modes.Recorder(str(REPOSITORY_ROOT), "light", Path("/record"))
    cached = REPOSITORY_ROOT / "src" / "__pycache__" / f"module.{sys.implementation.cache_tag}.pyc"
    recorder.audit("open", (str(cached), "r", os.O_RDONLY | os.O_CLOEXEC))
    assert recorder.edges == {"tools/pytest/tests/test_pytest_modes.py": {"src/module.py"}}


def test_a_listing_reads_its_directory_and_a_write_reads_nothing() -> None:
    """A listing depends on which files a directory holds, the root's included; a write, a file
    outside the root, or a listing by descriptor or of the working directory, is none."""
    recorder = keroack_pytest_modes.Recorder(str(REPOSITORY_ROOT), "light", Path("/record"))
    recorder.audit("os.scandir", (str(REPOSITORY_ROOT / "docs"),))
    recorder.audit("os.listdir", (str(REPOSITORY_ROOT),))
    recorder.audit("os.scandir", (3,))
    recorder.audit("os.listdir", (None,))
    recorder.audit("open", (str(REPOSITORY_ROOT / "written.json"), "w", os.O_WRONLY))
    recorder.audit("open", (str(REPOSITORY_ROOT.parent / "outside.json"), "r", os.O_RDONLY))
    assert recorder.edges == {"tools/pytest/tests/test_pytest_modes.py": {"docs/", "./"}}


def test_imports_resolve_against_the_loaded_modules() -> None:
    """A module depends on each loaded module its imports name and each package on their way,
    relative ones resolved from its own package, and on the plugins its pytest_plugins names."""
    source = b"""\
import pkg.sub.deep
import absent
from . import sibling
from ..other import name
from pkg import module
from .... import beyond

pytest_plugins = ["plugins.fixtures"]


def lazily():
    import lazy
"""
    loaded = {
        "pkg",
        "pkg.sub",
        "pkg.sub.deep",
        "pkg.sub.sibling",
        "pkg.other",
        "pkg.module",
        "plugins",
        "plugins.fixtures",
        "lazy",
    }
    assert keroack_pytest_modes.imported(source, "pkg.sub", {*loaded, "unrelated"}) == loaded


_IMPACT_PROJECT = {
    "data.json": '{"greeting": "hello"}\n',
    "catalog.sql": "select 1;\n",
    "catalog/a.txt": "",
    "pkg/__init__.py": "",
    "pkg/reader.py": """\
import json
from pathlib import Path

import yaml

DATA = json.loads((Path(__file__).parents[1] / "data.json").read_text())
""",
    "pkg/cached.py": """\
import functools
from pathlib import Path


@functools.cache
def catalog():
    return (Path(__file__).parents[1] / "catalog.sql").read_text()
""",
    "pkg/listing.py": """\
from pathlib import Path


def names():
    return sorted(path.name for path in (Path(__file__).parents[1] / "catalog").iterdir())
""",
    "pkg/dyn.py": """\
import importlib


def plug(name):
    return importlib.import_module(f"pkg.plugins.{name}")
""",
    "pkg/plugins/__init__.py": "",
    "pkg/plugins/alpha.py": 'NAME = "alpha"\n',
    "tests/greeting.txt": "hello\n",
    "tests/test_a.py": """\
import pytest
from pkg import compiled, reader
from pkg.cached import catalog


def test_reads_data_at_import():
    assert reader.DATA == {"greeting": "hello"}
    assert compiled.SOURCELESS


def test_reads_the_cached_catalog(greeting):
    assert catalog() == "select 1;\\n"
    assert greeting == "hello"


@pytest.mark.contract
def test_contract():
    pass
""",
    "tests/sub/conftest.py": """\
import pytest


@pytest.fixture
def unused():
    pass
""",
    "tests/sub/test_b.py": """\
import pkg.cached
from pkg import dyn, listing


def test_reads_the_cached_catalog_too():
    assert pkg.cached.catalog() == "select 1;\\n"


def test_lists_the_catalog():
    assert listing.names() == ["a.txt"]


def test_loads_a_plugin():
    assert dyn.plug("alpha").NAME == "alpha"
""",
    "tests/test_heavy_only.py": """\
import pytest


@pytest.mark.heavy
def test_heavy():
    pass
""",
}
_GREETING = """
import pytest


@pytest.fixture
def greeting():
    from pathlib import Path

    return (Path(__file__).parent / "greeting.txt").read_text().strip()
"""


def impact_project(tmp_path: Path) -> Path:
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    configuration = project / "pyproject.toml"
    configuration.write_text(
        configuration.read_text(encoding="utf-8").replace("pythonpath = [", 'pythonpath = [".", '),
        encoding="utf-8",
    )
    with (project / "tests/conftest.py").open("a", encoding="utf-8") as conftest:
        conftest.write(_GREETING)
    for name, text in _IMPACT_PROJECT.items():
        (project / name).parent.mkdir(parents=True, exist_ok=True)
        (project / name).write_text(text, encoding="utf-8")
    # A module imported from its bytecode alone has no source to read imports from.
    source = project / "pkg/compiled.py"
    source.write_text("SOURCELESS = True\n", encoding="utf-8")
    py_compile.compile(str(source), cfile=str(source.with_suffix(".pyc")), doraise=True)
    source.unlink()
    return project


def recording(project: Path, record: Path, mode: str) -> dict[str, str]:
    record.mkdir()
    return {
        "KEROACK_IMPACT_RECORD": str(record),
        "KEROACK_IMPACT_ROOT": str(project),
        "KEROACK_IMPACT_MODE": mode,
    }


def partials(record: Path) -> list[dict[str, Any]]:
    return [json.loads(path.read_text(encoding="utf-8")) for path in sorted(record.iterdir())]


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
def test_a_recording_run_writes_each_test_file_s_imports_reads_and_counts(
    tmp_path: Path, workers: int
) -> None:
    """Each pytest process of a recording run writes which repository files each file it loaded
    imports, reads or lists, each test file's conftests, and each test file's count of the
    run's tests: reads at import, by a cached loader and through a dynamic import belong to the
    code that reads, whichever test ran it first."""
    project = impact_project(tmp_path)
    # A run before compiles the modules: the recording run's imports read bytecode.
    assert run_pytest(project).returncode == 0
    record = tmp_path / "record"
    result = run_pytest(project, workers=workers, extra=recording(project, record, "light"))
    assert result.returncode == 0, result.stdout + result.stderr
    written = partials(record)
    assert all(path.name.startswith("light-") for path in record.iterdir())
    assert {partial["recorder"] for partial in written} == {4}
    assert {partial["mode"] for partial in written} == {"light"}
    counted = [partial["units"] for partial in written if partial["units"]]
    assert counted == [
        {"tests/test_a.py": 2, "tests/sub/test_b.py": 3, "tests/test_heavy_only.py": 0}
    ] * max(workers, 1)
    edges: dict[str, set[str]] = {}
    for partial in written:
        for source, targets in partial["edges"].items():
            edges.setdefault(source, set()).update(targets)
    assert edges == {
        "tests/test_a.py": {
            "pkg/__init__.py",
            "pkg/cached.py",
            "pkg/compiled.pyc",
            "pkg/reader.py",
            "tests/conftest.py",
        },
        "tests/sub/test_b.py": {
            "pkg/__init__.py",
            "pkg/cached.py",
            "pkg/dyn.py",
            "pkg/listing.py",
            "tests/conftest.py",
            "tests/sub/conftest.py",
        },
        "tests/test_heavy_only.py": {"tests/conftest.py"},
        "tests/conftest.py": {"tests/greeting.txt", "tests/keroack_pytest_modes.py"},
        "pkg/reader.py": {"data.json"},
        "pkg/cached.py": {"catalog.sql"},
        "pkg/listing.py": {"catalog/"},
        "pkg/dyn.py": {"pkg/plugins/__init__.py", "pkg/plugins/alpha.py"},
    }


@pytest.mark.heavy
def test_a_test_its_runner_retries_records_once(tmp_path: Path) -> None:
    """A test that fails, then passes on its runner's retry, counts once in its file's tests and
    names each file it reads once."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    (project / "tests/test_flaky.py").write_text(_FLAKY, encoding="utf-8")
    (project / "tests/data.txt").write_text("data\n", encoding="utf-8")
    record = tmp_path / "record"
    extra = {**recording(project, record, "heavy"), "FLAKY_MARKER": str(tmp_path / "attempted")}
    result = run_pytest(
        project, "-p", "pytest_rerunfailures", "--reruns", "1", "-m", "heavy", extra=extra
    )
    assert result.returncode == 1, result.stdout + result.stderr
    [written] = partials(record)
    assert written["units"] == {"tests/test_flaky.py": 3}
    reads = written["edges"]["tests/test_flaky.py"]
    assert sorted(reads) == sorted(set(reads))
    assert "tests/data.txt" in reads


@pytest.mark.heavy
def test_a_recording_run_changes_no_outcome(tmp_path: Path) -> None:
    """Recording passes and fails the same tests as a run without it, a read-only lane's
    refusals included."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    (project / "tests/test_touching.py").write_text(_TOUCHING, encoding="utf-8")
    (project / "tests/lazily_imported.py").write_text("VALUE = 1\n", encoding="utf-8")
    light = _REPORTED.replace("pytestmark = pytest.mark.heavy\n", "")
    (project / "tests/test_reported.py").write_text(light, encoding="utf-8")
    outcomes = []
    for name, recorded in (
        ("plain", {}),
        ("recorded", recording(project, tmp_path / "record", "light")),
    ):
        report = tmp_path / f"{name}.json"
        result = run_pytest(
            project, read_only="1", extra={"KEROACK_REPORT": str(report), **recorded}
        )
        assert result.returncode == 1, result.stdout + result.stderr
        outcomes.append(json.loads(report.read_text(encoding="utf-8")))
    assert outcomes[0] == outcomes[1]
    assert {outcome["outcome"] for outcome in outcomes[0]["tests"]} == {
        "passed",
        "failed",
        "skipped",
    }
    assert [partial["units"] for partial in partials(tmp_path / "record")] == [
        {"tests/test_reported.py": 10, "tests/test_touching.py": 6}
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("workers", [0, 2])
def test_a_lane_s_collection_lists_the_files_holding_its_mode_s_tests(
    tmp_path: Path, workers: int
) -> None:
    """A lane's collection is pytest's own under the lane's marker expression: it lists each test
    file holding a test the expression selects, however the test gets its mark, and no file
    holding none."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    with (project / "tests/conftest.py").open("a", encoding="utf-8") as conftest:
        conftest.write(
            "\n\nimport pytest\n\n\n@pytest.hookimpl(tryfirst=True)\n"
            "def pytest_collection_modifyitems(items):\n"
            "    for item in items:\n"
            "        if item.path.name == 'test_hooked.py':\n"
            "            item.add_marker(pytest.mark.heavy)\n"
        )
    tests = {
        "test_hooked.py": "def test_hooked():\n    pass\n",
        "test_module.py": "import pytest\n\npytestmark = [pytest.mark.heavy]\n\n"
        "def test_module():\n    pass\n",
        "test_light.py": "def test_light():\n    pass\n",
    }
    for name, text in tests.items():
        (project / "tests" / name).write_text(text, encoding="utf-8")
    record = tmp_path / "collection"
    record.mkdir()
    collecting = {
        "PYTEST_ADDOPTS": "--collect-only",
        "KEROACK_IMPACT_COLLECTION_RECORD": str(record),
        "KEROACK_IMPACT_ROOT": str(project),
        "KEROACK_IMPACT_CONTEXT": "tree",
        "KEROACK_IMPACT_COMPONENT": "",
        "KEROACK_IMPACT_MODE": "heavy",
    }
    result = run_pytest(project, "-m", "heavy", workers=workers, extra=collecting)
    assert result.returncode in (0, 5), result.stdout + result.stderr
    assert [partial["units"] for partial in partials(record)] == [
        ["tests/test_hooked.py", "tests/test_module.py"]
    ]


@pytest.mark.heavy
@pytest.mark.parametrize(("allocated", "workers"), [("", "4"), ("2", "2")])
def test_xdist_runs_the_caller_s_allocation_or_four_workers(
    tmp_path: Path, allocated: str, workers: str
) -> None:
    """A run's xdist workers are the caller's allocation, as a coordinator sharing the host gives
    it, or four where none is given, whatever the host's processors: one here, which xdist's own
    count would take."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_sentinels.py").unlink()
    (project / "tests/test_workers.py").write_text(
        "import os\n\n\ndef test_workers():\n"
        f"    assert os.environ['PYTEST_XDIST_WORKER_COUNT'] == '{workers}'\n",
        encoding="utf-8",
    )
    processors = os.sched_getaffinity(0)
    os.sched_setaffinity(0, {min(processors)})
    try:
        result = run_pytest(
            project, "-n", "auto", extra={"PYTEST_XDIST_AUTO_NUM_WORKERS": allocated}
        )
    finally:
        os.sched_setaffinity(0, processors)
    assert result.returncode == 0, result.stdout + result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize("lost", ["collecting", "after-its-tests"])
def test_a_run_that_loses_a_worker_does_not_pass(tmp_path: Path, lost: str) -> None:
    """The kernel killed an xdist worker and the run passed. A run that loses a worker,
    in its collection or after its tests, did not run to its end: it exits 3, pytest's internal
    error, and its report says it is not complete."""
    project = mode_project(tmp_path, "python-workspace")
    (project / "tests/test_lost.py").write_text(
        "import os\nimport signal\n\n"
        "if os.environ['LOSE_WORKER'] == 'collecting' and "
        "os.environ.get('PYTEST_XDIST_WORKER') == 'gw1':\n"
        "    os.kill(os.getpid(), signal.SIGKILL)\n\n\n"
        "def test_kept():\n    pass\n",
        encoding="utf-8",
    )
    conftest = project / "tests/conftest.py"
    conftest.write_text(
        conftest.read_text(encoding="utf-8") + "\n\ndef pytest_sessionfinish(session):\n"
        "    import os\n    import signal\n\n"
        "    if os.environ['LOSE_WORKER'] == 'after-its-tests' and "
        "os.environ.get('PYTEST_XDIST_WORKER') == 'gw1':\n"
        "        os.kill(os.getpid(), signal.SIGKILL)\n",
        encoding="utf-8",
    )
    report = tmp_path / "report.json"
    result = run_pytest(
        project, workers=2, extra={"KEROACK_REPORT": str(report), "LOSE_WORKER": lost}
    )
    assert result.returncode == pytest.ExitCode.INTERNAL_ERROR, result.stdout + result.stderr
    assert json.loads(report.read_text(encoding="utf-8"))["complete"] is False


def _git_project_for_plan(root: Path, modes: tuple[str, ...]) -> None:
    (root / ".keroack").mkdir(exist_ok=True)
    modes_line = ", ".join(f'"{mode}"' for mode in modes)
    (root / ".keroack/project.toml").write_text(
        f'[project]\nschema = 1\nid = "demo"\nname = "demo"\nmodes = [{modes_line}]\n',
        encoding="utf-8",
    )
    (root / "uv.lock").write_text("", encoding="utf-8")
    run(["git", "init", "-q"], cwd=root)
    run(["git", "config", "user.email", "test@example.com"], cwd=root)
    run(["git", "config", "user.name", "Test"], cwd=root)
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "fixture"], cwd=root)


def _pytest_args_from_plan(lane: dict[str, Any]) -> tuple[str, ...]:
    (command,) = (line for line in lane["tests"] if line.startswith("uv run "))
    selection = command.removesuffix(" || [ $? -eq 5 ]").replace("{selected}", "")
    selection = selection.replace("--reruns 1", "").replace("{reruns}", "")
    words = tuple(shlex.split(selection))
    return words[words.index("pytest") + 1 :]


@pytest.mark.heavy
def test_estate_python_lanes_omit_mode_check_and_exclude_deferred_at_pytest(tmp_path: Path) -> None:
    """Under estate, Python lanes omit mode_check and pass -m excluding e2e, billable and
    quarantine even when pyproject addopts has no -m and KEROACK_BILLABLE_TESTS=1."""
    project = mode_project(tmp_path / "sentinels", "python-library")
    (project / "tests/test_sentinels.py").write_text(
        _SENTINELS
        + "\n@pytest.mark.contract\n@pytest.mark.e2e\ndef test_contract_e2e():\n"
        + '    record("test_contract_e2e", "call")\n'
        + "\n@pytest.mark.contract\n@pytest.mark.billable\ndef test_contract_billable():\n"
        + '    record("test_contract_billable", "call")\n',
        encoding="utf-8",
    )
    pyproject = project / "pyproject.toml"
    stripped = "\n".join(
        'addopts = "--strict-markers"' if line.startswith("addopts =") else line
        for line in pyproject.read_text(encoding="utf-8").splitlines()
    )
    pyproject.write_text(stripped + "\n", encoding="utf-8")
    _git_project_for_plan(project, ("contract", "heavy", "host", "e2e", "billable", "quarantine"))

    estate_plan = json.loads(
        run(
            [
                host_engine(),
                "project",
                "plan",
                "--root",
                project,
                "--execution",
                "estate",
                "--host",
                "linux",
            ],
            cwd=project,
        ).stdout
    )
    estate_lanes = {lane["id"]: lane for lane in estate_plan["lanes"]}
    assert {"test-python-e2e", "test-python-billable", "test-python-quarantine"}.issubset(
        estate_plan["deferred"]
    )
    for lane_id in ("quality-python", "test-python-contract", "test-python-heavy"):
        assert estate_lanes[lane_id].get("mode_check", "") == ""

    assert estate_lanes["quality-python"]["tests"][0].startswith(
        "uv run --offline --no-sync pytest -p no:cacheprovider "
        "-m 'not contract and not heavy and not host and not e2e "
        "and not billable and not quarantine' "
    )
    light_args = _pytest_args_from_plan(estate_lanes["quality-python"])
    light = run_pytest(project, *light_args, billable=True)
    assert light.returncode == 0, light.stdout + light.stderr
    assert {p.name for p in (project / "events").iterdir()} == {
        "test_light-setup",
        "test_light-call",
        "test_light-teardown",
    }

    for path in (project / "events").iterdir():
        path.unlink()
    declared_light = run_pytest(
        project,
        *light_args,
        billable=True,
        extra={"KEROACK_TEST_MODES": estate_lanes["quality-python"]["env"]["KEROACK_TEST_MODES"]},
    )
    assert declared_light.returncode == 0, declared_light.stdout + declared_light.stderr
    assert {p.name for p in (project / "events").iterdir()} == {
        "test_light-setup",
        "test_light-call",
        "test_light-teardown",
    }

    for path in (project / "events").iterdir():
        path.unlink()
    contract_args = _pytest_args_from_plan(estate_lanes["test-python-contract"])
    contract = run_pytest(project, *contract_args, billable=True)
    assert contract.returncode == 0, contract.stdout + contract.stderr
    assert {p.name for p in (project / "events").iterdir()} == {
        "test_contract-setup",
        "test_contract-call",
        "test_contract-teardown",
    }

    for path in (project / "events").iterdir():
        path.unlink()
    heavy_args = _pytest_args_from_plan(estate_lanes["test-python-heavy"])
    heavy = run_pytest(project, *heavy_args, billable=True)
    assert heavy.returncode == 0, heavy.stdout + heavy.stderr
    assert {p.name for p in (project / "events").iterdir()} == {
        "test_heavy-setup",
        "test_heavy-call",
        "test_heavy-teardown",
        "test_heavy_contract-setup",
        "test_heavy_contract-call",
        "test_heavy_contract-teardown",
    }

    # Cassette tests carry @pytest.mark.billable and record live under KEROACK_BILLABLE_TESTS=1:
    # estate's contract lane excludes billable so cassette tests never run or record there.
    cassette = cassette_project(tmp_path / "cassette")
    _git_project_for_plan(cassette, ("contract", "billable"))
    cassette_plan = json.loads(
        run(
            [
                host_engine(),
                "project",
                "plan",
                "--root",
                cassette,
                "--execution",
                "estate",
                "--host",
                "linux",
            ],
            cwd=cassette,
        ).stdout
    )
    cassette_contract = next(
        lane for lane in cassette_plan["lanes"] if lane["id"] == "test-python-contract"
    )
    with provider() as (url, hits):
        replay = run_pytest(
            cassette,
            *_pytest_args_from_plan(cassette_contract),
            billable=True,
            extra={"KEROACK_BILLABLE_BUDGET_USD": "1", "PROVIDER_URL": url, "PROVIDER_KEY": _KEY},
        )
    assert replay.returncode == pytest.ExitCode.NO_TESTS_COLLECTED, replay.stdout + replay.stderr
    assert hits == []

    # Under estate with KEROACK_TEST_MODES carried from the plan, an undeclared e2e test is still
    # refused at collection before any test body executes.
    undeclared = mode_project(tmp_path / "undeclared", "python-library")
    sentinel = undeclared / "undeclared-e2e-ran"
    (undeclared / "tests/test_sentinels.py").write_text(
        "from pathlib import Path\nimport pytest\n\n"
        f"@pytest.mark.e2e\ndef test_e2e():\n    Path({str(sentinel)!r}).touch()\n",
        encoding="utf-8",
    )
    _git_project_for_plan(undeclared, ("contract",))
    undeclared_plan = json.loads(
        run(
            [
                host_engine(),
                "project",
                "plan",
                "--root",
                undeclared,
                "--execution",
                "estate",
                "--host",
                "linux",
            ],
            cwd=undeclared,
        ).stdout
    )
    undeclared_light = next(
        lane for lane in undeclared_plan["lanes"] if lane["id"] == "quality-python"
    )
    assert undeclared_light.get("mode_check", "") == ""
    for execution in ("hosted", "act"):
        other = json.loads(
            run(
                [
                    host_engine(),
                    "project",
                    "plan",
                    "--root",
                    undeclared,
                    "--execution",
                    execution,
                    "--host",
                    "linux",
                ],
                cwd=undeclared,
            ).stdout
        )
        other_light = next(lane for lane in other["lanes"] if lane["id"] == "quality-python")
        assert other_light.get("mode_check")
    refused = run_pytest(
        undeclared,
        *_pytest_args_from_plan(undeclared_light),
        extra={"KEROACK_TEST_MODES": undeclared_light["env"]["KEROACK_TEST_MODES"]},
    )
    assert refused.returncode != 0, refused.stdout + refused.stderr
    assert "e2e" in refused.stdout + refused.stderr
    assert not sentinel.exists()
