"""A Python toolchain's test commands run after its part's locked sync, from the environment that
sync prepared: none of them syncs it again, not even for a package the project always
reinstalls, so a confined lane never rewrites what its sync installed."""

import base64
import hashlib
import json
import os
import shutil
import subprocess
import sys
import tomllib
import zipfile
from pathlib import Path
from typing import Any

import pytest

from conftest import BASH, REPOSITORY_ROOT, lane_confinement

pytestmark = [
    pytest.mark.skipif(BASH is None or shutil.which("uv") is None, reason="needs Bash and uv"),
    pytest.mark.heavy,
]

_REGISTRY = tomllib.loads((REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text())
_NO_TESTS = " || [ $? -eq 5 ]"
_FILE = "tests/test_a.py"


def _python_test_commands() -> list[Any]:
    """Each Python toolchain's test commands, with the mode a lane confines them as: its lane's
    and its modes', every test file selected, and its rule's, which run unconfined, given a
    file."""
    commands = []
    for name, toolchain in _REGISTRY["toolchains"].items():
        rule = toolchain.get("tests", {})
        if not rule.get("run", "").startswith("uv run"):
            continue
        commands += [
            pytest.param(name, "", rule["run"].replace("{files}", _FILE), id=f"{name}-run")
        ]
        # The toolchain's quality table holds the light tests of its project's quality lane.
        tables = {
            "quality": ("light", toolchain.get("quality", {})),
            "lane": ("light", toolchain.get("lane", {})),
        }
        for mode, definition in toolchain.get("modes", {}).items():
            tables[f"modes.{mode}"] = (mode, definition)
        for table, (mode, definition) in tables.items():
            commands += [
                pytest.param(
                    name,
                    mode,
                    test.replace("{selected}", "").replace("{reruns}", rule.get("reruns", "")),
                    id=f"{name}-{table}",
                )
                for test in definition.get("tests", [])
            ]
    return commands


_COMMANDS = _python_test_commands()

# A fake pytest that records its arguments, beside a console script the project reinstalls on
# every sync, as a workspace member's entry point is.
_MODULE = """\
import json, os, sys


def edge():
    pass


def pytest():
    with open(os.environ["PREPARED_PYTEST_CALLS"], "a", encoding="utf-8") as calls:
        calls.write(json.dumps(sys.argv[1:]) + "\\n")
    sys.exit(int(os.environ["PREPARED_PYTEST_STATUS"]))
"""


def _wheel(directory: Path) -> Path:
    """A local wheel of the fake pytest and the edge script, written without a build backend."""
    files = {
        "prepared_tools.py": _MODULE,
        "prepared_tools-0.1.0.dist-info/METADATA": (
            "Metadata-Version: 2.1\nName: prepared-tools\nVersion: 0.1.0\n"
        ),
        "prepared_tools-0.1.0.dist-info/WHEEL": (
            "Wheel-Version: 1.0\nGenerator: test\nRoot-Is-Purelib: true\nTag: py3-none-any\n"
        ),
        "prepared_tools-0.1.0.dist-info/entry_points.txt": (
            "[console_scripts]\nedge = prepared_tools:edge\npytest = prepared_tools:pytest\n"
        ),
    }
    record = []
    for name, text in files.items():
        digest = base64.urlsafe_b64encode(hashlib.sha256(text.encode()).digest()).rstrip(b"=")
        record.append(f"{name},sha256={digest.decode()},{len(text.encode())}")
    record.append("prepared_tools-0.1.0.dist-info/RECORD,,")
    files["prepared_tools-0.1.0.dist-info/RECORD"] = "\n".join(record) + "\n"
    wheel = directory / "prepared_tools-0.1.0-py3-none-any.whl"
    with zipfile.ZipFile(wheel, "w") as archive:
        for name, text in files.items():
            archive.writestr(name, text)
    return wheel


def _snapshot(environment: Path) -> dict[str, tuple[int, int, int]]:
    """Every path of the environment, by its inode, modification time and size."""
    snapshot = {}
    for path in sorted(environment.rglob("*")):
        status = path.lstat()
        snapshot[path.relative_to(environment).as_posix()] = (
            status.st_ino,
            status.st_mtime_ns,
            status.st_size,
        )
    return snapshot


@pytest.mark.parametrize(("toolchain", "mode", "command"), _COMMANDS)
def test_a_test_command_runs_the_prepared_environment_without_reinstalling(
    tmp_path: Path, toolchain: str, mode: str, command: str
) -> None:
    project, environment = tmp_path / "project", tmp_path / "environment"
    project.mkdir()
    wheel = _wheel(tmp_path)
    (project / "pyproject.toml").write_text(
        '[project]\nname = "prepared"\nversion = "0.1.0"\nrequires-python = ">=3.12"\n'
        f'dependencies = ["prepared-tools @ {wheel.as_uri()}"]\n'
        '[tool.uv]\npackage = false\nreinstall-package = ["prepared-tools"]\n',
        encoding="utf-8",
    )
    variables = {
        name: value
        for name, value in os.environ.items()
        if not name.startswith(("UV_", "VIRTUAL_ENV", "KEROACK_", "PYTEST_"))
    }
    if cache := os.environ.get("UV_CACHE_DIR"):
        variables["UV_CACHE_DIR"] = cache
    calls = tmp_path / "calls" / "calls.jsonl"
    calls.parent.mkdir()
    variables |= {
        "UV_PROJECT_ENVIRONMENT": str(environment),
        "UV_PYTHON": sys.executable,
        "UV_PYTHON_DOWNLOADS": "never",
        # A confined lane's environment is read-only, where Python writes no bytecode either.
        "PYTHONDONTWRITEBYTECODE": "1",
        "PREPARED_PYTEST_CALLS": str(calls),
        "PREPARED_PYTEST_STATUS": "5" if command.endswith(_NO_TESTS) else "0",
    }
    for preparation in (["uv", "lock", "--offline"], ["uv", "sync", "--locked", "--offline"]):
        subprocess.run(preparation, cwd=project, env=variables, check=True, capture_output=True)
    prepared = _snapshot(environment)
    assert any(Path(path).stem == "edge" for path in prepared)

    confinement = (
        lane_confinement(toolchain, mode, project, variables, [calls.parent]) if mode else []
    )
    result = subprocess.run(
        [*confinement, "bash", "-euo", "pipefail", "-c", command],
        cwd=project,
        env=variables,
        capture_output=True,
        text=True,
        check=False,
    )

    assert result.returncode == 0, result.stderr
    assert "Uninstalled" not in result.stderr, result.stderr
    assert "Installed" not in result.stderr, result.stderr
    assert _snapshot(environment) == prepared
    (arguments,) = [json.loads(line) for line in calls.read_text(encoding="utf-8").splitlines()]
    assert "no:cacheprovider" in arguments
