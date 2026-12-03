import json
import os
import shlex
import subprocess
import sys
import tomllib
from pathlib import Path

import pytest

from conftest import (
    HOST_ENGINE,
    REPOSITORY_ROOT,
    make_executable,
    make_isolated_source,
    planned_lanes,
    run,
    run_lane_action,
)

# A lane's collection imports every test module, collect-only; a run collecting an unselected one
# fails.
FORBIDDING = (
    "if os.environ.get('FORBID_KNOWN_COLLECTION')"
    " and '--collect-only' not in sys.argv"
    " and '--collect-only' not in os.environ.get('PYTEST_ADDOPTS', ''):\n"
)


def record_head(root: Path, environment: dict[str, str]) -> list[subprocess.CompletedProcess[str]]:
    """A landed tip's recording: each lane of a candidate run without a base, the last of which
    to pass writes the map. Their quality hooks run on a fixture that keeps none."""
    bin_dir = root.parent / "bin"
    bin_dir.mkdir(exist_ok=True)
    make_executable(bin_dir / "pre-commit", "#!/bin/bash\n")
    environment["PATH"] = f"{bin_dir}{os.pathsep}{os.environ['PATH']}"
    lanes, _ = planned_lanes(root, environment, act=True)
    return [run_lane_action(root, environment, lane["id"], act=True) for lane in lanes]


def recorded(results: list[subprocess.CompletedProcess[str]]) -> str:
    """The recording's output, once every lane passed."""
    assert all(result.returncode == 0 for result in results), [
        result.stdout + result.stderr for result in results
    ]
    return "".join(result.stdout + result.stderr for result in results)


def selection(output: str) -> dict[str, object]:
    """The selection a lane printed."""
    (line,) = (line for line in output.splitlines() if line.startswith("selection "))
    selected: dict[str, object] = json.loads(line.removeprefix("selection "))
    return selected


def _locked_python_project(
    root: Path, pythonpath: list[str], *, python_files: str | None = None
) -> None:
    fixture = "provision/internal/project/testdata/native-python-tests"
    for name in ("pyproject.toml", "uv.lock"):
        committed = run(["git", "show", f"HEAD:{fixture}/{name}"], cwd=REPOSITORY_ROOT).stdout
        (root / name).write_text(committed, encoding="utf-8")
    options = {
        "testpaths": "tests",
        "pythonpath": shlex.join(pythonpath),
        "addopts": (
            "-m 'not contract and not heavy and not host and not e2e and not billable"
            " and not quarantine'"
        ),
    }
    if python_files is not None:
        options["python_files"] = python_files
    (root / "pytest.ini").write_text(
        "[pytest]\n" + "".join(f"{name} = {value}\n" for name, value in options.items()),
        encoding="utf-8",
    )


@pytest.mark.heavy
def test_impact_uses_default_collection_and_keeps_named_foreign_tests(tmp_path: Path) -> None:
    root = tmp_path / "parent"
    owner = root / "integration" / "frozen"
    current = root / "current"
    empty = root / "empty"
    infra = root / "third_party/keroack/infra"
    plugin = infra / "tools" / "pytest"
    for directory, pythonpath in (
        (root, [".", str(plugin)]),
        (owner, ["src", str(plugin)]),
        (current, [str(plugin)]),
        (empty, [str(plugin)]),
    ):
        (directory / ".keroack").mkdir(parents=True)
        (directory / "tests").mkdir()
        (directory / ".keroack/project.toml").write_text(
            '[project]\nschema = 1\nid = "collection-fixture"\nname = "collection-fixture"\n',
            encoding="utf-8",
        )
        _locked_python_project(directory, pythonpath, python_files="test_*.py spec_*.py")
        (directory / "tests/conftest.py").write_text(
            'pytest_plugins = ["keroack_pytest_modes"]\n', encoding="utf-8"
        )
    with (root / ".keroack/project.toml").open("a", encoding="utf-8") as marker:
        marker.write('modes = ["contract"]\n')
        marker.write('[components.current]\npath = "current"\nmodes = ["contract"]\n')
        marker.write('[components.empty]\npath = "empty"\n')
    (root / "tests/test_known.py").write_text(
        "import os\nimport sys\n\n"
        f"{FORBIDDING}"
        "    raise AssertionError('the selector collected the full default suite')\n\n"
        "def test_known():\n    assert True\n",
        encoding="utf-8",
    )
    (root / "README.md").write_text("collection fixture\n", encoding="utf-8")
    (root / ".gitignore").write_text(".cache/\n.venv/\n__pycache__/\n", encoding="utf-8")
    (root / "conftest.py").write_text(
        "import pytest\n\n@pytest.hookimpl(tryfirst=True)\n"
        "def pytest_collection_modifyitems(items):\n"
        "    for item in items:\n"
        "        if item.path.name == 'spec_contract.py':\n"
        "            item.add_marker(pytest.mark.contract)\n",
        encoding="utf-8",
    )
    (root / "tests/spec_contract.py").write_text(
        "import os\nimport sys\n\n"
        f"{FORBIDDING}"
        "    raise AssertionError('the selector collected an unaffected native command')\n\n"
        "def test_extra():\n    assert True\n",
        encoding="utf-8",
    )
    (empty / "tests/test_empty.py").write_text("", encoding="utf-8")
    (current / "tests/test_current.py").write_text(
        "import os\nimport pytest\n\nif os.environ.get('FORBID_KNOWN_COLLECTION'):\n"
        "    raise AssertionError('the selector collected an unaffected component')\n\n"
        "def test_current_light():\n    assert True\n\n@pytest.mark.contract\n"
        "def test_current_contract():\n    assert True\n",
        encoding="utf-8",
    )
    (owner / "src").mkdir()
    (owner / "src/owner_dependency.py").write_text("ANSWER = 41\n", encoding="utf-8")
    (owner / "tests/conftest.py").write_text("import owner_dependency\n", encoding="utf-8")
    foreign = "integration/frozen/tests/test_foreign.py"
    (root / foreign).write_text(
        "from owner_dependency import ANSWER\n\n"
        "def test_foreign():\n    assert ANSWER == 42, 'owned integration assertion'\n",
        encoding="utf-8",
    )
    environment = {
        "UV_OFFLINE": "1",
        "UV_PYTHON_DOWNLOADS": "never",
        "UV_PYTHON": sys.executable,
        "KEROACK_CACHE_IMPACT_PATH": str(tmp_path / "maps"),
        # The parts' pytest runs without xdist, as a sub-project's may.
        "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
        # A heavy, host or e2e lane's --reruns needs its plugin, which autoload no longer loads.
        "PYTEST_PLUGINS": "pytest_rerunfailures",
    }
    for directory in (root, owner, current, empty):
        run(["uv", "sync", "--locked", "--offline"], cwd=directory, env=environment)
    source = make_isolated_source(tmp_path, paths=None)
    registry = source / "scaffold/templates/registry.toml"
    configuration = registry.read_text(encoding="utf-8")
    commands = tomllib.loads(configuration)["toolchains"]["python"]["lane"]["tests"]
    section = "[toolchains.python.lane]\n"
    next_section = "[toolchains.python.modes.contract]\n"
    before, body = configuration.split(section, 1)
    light, after = body.split(next_section, 1)
    native = "tests = " + json.dumps(commands)
    assert light.count(native) == 1
    commands = [*commands, *commands]
    registry.write_text(
        before
        + section
        + light.replace(native, "tests = " + json.dumps(commands))
        + next_section
        + after,
        encoding="utf-8",
    )
    run(["git", "add", "scaffold/templates/registry.toml"], cwd=source)
    run(["git", "commit", "-qm", "fixture native collection commands"], cwd=source)
    run(["git", "init", "-q"], cwd=root)
    run(
        [
            "git",
            "-c",
            "protocol.file.allow=always",
            "submodule",
            "add",
            "--name",
            "keroack/infra",
            "--",
            str(source),
            "third_party/keroack/infra",
        ],
        cwd=root,
    )
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "collection fixture"], cwd=root)
    assert "\nimpact " in recorded(record_head(root, environment))
    (map_path,) = (tmp_path / "maps/collection-fixture").glob("*/map-2.json")
    impact = json.loads(map_path.read_text(encoding="utf-8"))
    assert set(impact["parts"][""]["units"]) == {"tests/test_known.py", "tests/spec_contract.py"}, (
        "the root map must inventory the root's native default collection"
    )
    assert impact["parts"][""]["units"]["tests/spec_contract.py"] == {"contract": 1}
    assert set(impact["parts"]) == {"", "current", "empty"}
    assert set(impact["parts"]["current"]["units"]) == {"current/tests/test_current.py"}
    assert impact["parts"]["current"]["units"]["current/tests/test_current.py"] == {
        "light": 1,
        "contract": 1,
    }
    # A file holding no test of any mode is no unit: the part is recorded, holding none.
    assert impact["parts"]["empty"]["units"] == {}
    imported = run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "impact", "--root", root, "--import", map_path],
        cwd=root,
        env={**environment, "FORBID_KNOWN_COLLECTION": "1"},
    )
    assert json.loads(imported.stdout)["units"] == 3

    (root / "tests/test_new.py").write_text(
        "def test_new():\n    assert 2 + 2 == 4\n", encoding="utf-8"
    )
    run(["git", "add", "tests/test_new.py"], cwd=root)
    run(["git", "commit", "-qm", "a new test"], cwd=root)
    selected = run_lane_action(
        root,
        {**environment, "FORBID_KNOWN_COLLECTION": "1"},
        "quality-python",
        act=True,
        base="HEAD~1",
    )
    assert selected.returncode == 0, selected.stdout + selected.stderr
    assert selection(selected.stderr)["why"] == "map"
    assert selection(selected.stderr)["files"] == ["tests/test_new.py"]
    assert "1 passed" in selected.stdout
    # A pin move whose Infra diff reaches no test is no global change: it selects by the map, so
    # the engine asks for the native collection as for any other change.
    run(["git", "commit", "--allow-empty", "-qm", "an empty fixture pin"], cwd=infra)
    run(["git", "add", "third_party/keroack/infra"], cwd=root)
    run(["git", "commit", "-qm", "move the pin by nothing"], cwd=root)
    moved = run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "affected", "--root", root, "--base", "HEAD~1"],
        cwd=root,
        env=environment,
    )
    moved_selection = json.loads(moved.stdout)["selection"]
    assert moved_selection["pin"] == {"reach": "plan"}
    assert moved_selection["why"] == "collection unavailable"
    assert "collection" in moved_selection
    for operand in ("pyproject.toml", "third_party/keroack/infra"):
        if operand == "pyproject.toml":
            with (root / operand).open("a", encoding="utf-8") as manifest:
                manifest.write("\n# changed manifest\n")
        else:
            # A move whose Infra diff reaches the engine runs every test.
            (infra / "provision/moved.txt").write_text("moved\n", encoding="utf-8")
            run(["git", "add", "provision/moved.txt"], cwd=infra)
            run(["git", "commit", "-qm", "new fixture pin"], cwd=infra)
        run(["git", "add", operand], cwd=root)
        run(["git", "commit", "-qm", f"change {operand}"], cwd=root)
        full = run(
            [
                REPOSITORY_ROOT / HOST_ENGINE,
                "project",
                "affected",
                "--root",
                root,
                "--base",
                "HEAD~1",
            ],
            cwd=root,
            env=environment,
        )
        full_selection = json.loads(full.stdout)["selection"]
        assert full_selection["why"] == f"global: {operand}"
        assert all(part["units"] is None for part in full_selection["parts"].values())
        assert "collection" not in full_selection
        if operand == "pyproject.toml":
            run(["git", "reset", "-q", "--hard", "HEAD~1"], cwd=root)
    classified = run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "classify", "--root", root, "--", foreign],
        cwd=root,
    )
    assert json.loads(classified.stdout) == [{"path": foreign, "class": "test"}]
    named = run(
        [
            REPOSITORY_ROOT / HOST_ENGINE,
            "project",
            "test",
            "--root",
            owner,
            "--",
            "tests/test_foreign.py",
        ],
        cwd=owner,
        env=environment,
        check=False,
    )
    assert named.returncode == 1, named.stdout + named.stderr
    assert "AssertionError: owned integration assertion" in named.stdout
    assert "ModuleNotFoundError" not in named.stdout + named.stderr
    (empty / "tests/test_empty.py").write_text(
        "import unavailable_owned_test_dependency\n", encoding="utf-8"
    )
    (empty / "tests/test_good.py").write_text(
        "def test_good():\n    assert True\n", encoding="utf-8"
    )
    failed_record = tmp_path / "failed-recording"
    failed_record.mkdir()
    failed = run(
        ["uv", "run", "--offline", "--no-sync", "pytest", "-p", "no:cacheprovider"],
        cwd=empty,
        env={
            **environment,
            "KEROACK_IMPACT_RECORD": str(failed_record),
            "KEROACK_IMPACT_ROOT": str(root),
            "KEROACK_IMPACT_MODE": "light",
        },
        check=False,
    )
    assert failed.returncode == 2, failed.stdout + failed.stderr
    assert "ModuleNotFoundError" in failed.stdout + failed.stderr
    (failed_partial,) = failed_record.glob("*.json")
    assert json.loads(failed_partial.read_text(encoding="utf-8"))["units"] == {
        "empty/tests/test_good.py": 1
    }
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "mixed failed collection"], cwd=root)
    mixed = record_head(root, environment)
    assert any(result.returncode for result in mixed)
    mixed_tree = run(["git", "rev-parse", "HEAD^{tree}"], cwd=root).stdout.strip()
    assert not (tmp_path / "maps/collection-fixture" / mixed_tree / "map-2.json").exists()
    (empty / "tests/test_empty.py").write_text("", encoding="utf-8")
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "complete native collection"], cwd=root)
    recorded(record_head(root, environment))
    recovered_tree = run(["git", "rev-parse", "HEAD^{tree}"], cwd=root).stdout.strip()
    recovered = json.loads(
        (tmp_path / "maps/collection-fixture" / recovered_tree / "map-2.json").read_text(
            encoding="utf-8"
        )
    )
    assert set(recovered["parts"]) == {"", "current", "empty"}
    assert recovered["parts"]["current"] == impact["parts"]["current"]
    (root / "tests/conftest.py").write_text(
        "raise RuntimeError('default conftest unavailable')\n", encoding="utf-8"
    )
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "unavailable native collector"], cwd=root)
    refused = record_head(root, environment)
    assert any(result.returncode for result in refused)
    tree = run(["git", "rev-parse", "HEAD^{tree}"], cwd=root).stdout.strip()
    assert not (tmp_path / "maps/collection-fixture" / tree / "map-2.json").exists()


@pytest.mark.heavy
def test_a_conftest_mode_change_runs_a_known_file_in_its_new_candidate_mode(tmp_path: Path) -> None:
    root = tmp_path / "project"
    infra = root / "third_party/keroack/infra"
    (root / ".keroack").mkdir(parents=True)
    (root / "tests").mkdir()
    (root / ".keroack/project.toml").write_text(
        '[project]\nschema = 1\nid = "mode-change"\nname = "mode-change"\nmodes = ["contract"]\n',
        encoding="utf-8",
    )
    _locked_python_project(root, [str(infra / "tools/pytest")])
    (root / "tests/conftest.py").write_text(
        'pytest_plugins = ["keroack_pytest_modes"]\n', encoding="utf-8"
    )
    hook = root / "conftest.py"
    hook.write_text(
        "import pytest\n\n@pytest.hookimpl(tryfirst=True)\n"
        "def pytest_collection_modifyitems(items):\n"
        "    for item in items:\n"
        "        if item.path.name == 'test_contract.py':\n"
        "            item.add_marker(pytest.mark.contract)\n",
        encoding="utf-8",
    )
    for name in ("test_known.py", "test_contract.py"):
        (root / "tests" / name).write_text("def test_ok():\n    assert True\n", encoding="utf-8")
    (root / ".gitignore").write_text(".cache/\n.venv/\n__pycache__/\n", encoding="utf-8")
    environment = {
        "UV_OFFLINE": "1",
        "UV_PYTHON_DOWNLOADS": "never",
        "UV_PYTHON": sys.executable,
        "KEROACK_CACHE_IMPACT_PATH": str(tmp_path / "maps"),
        "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
        # A heavy, host or e2e lane's --reruns needs its plugin, which autoload no longer loads.
        "PYTEST_PLUGINS": "pytest_rerunfailures",
        "PYTEST_ADDOPTS": "-p xdist.plugin -n 0",
    }
    run(["uv", "sync", "--locked", "--offline"], cwd=root, env=environment)
    source = make_isolated_source(tmp_path, paths=None)
    run(["git", "init", "-q"], cwd=root)
    run(
        [
            "git",
            "-c",
            "protocol.file.allow=always",
            "submodule",
            "add",
            "--name",
            "keroack/infra",
            "--",
            str(source),
            "third_party/keroack/infra",
        ],
        cwd=root,
    )
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "known light file"], cwd=root)
    recorded(record_head(root, environment))
    (map_path,) = (tmp_path / "maps/mode-change").glob("*/map-2.json")
    impact = json.loads(map_path.read_text(encoding="utf-8"))
    assert impact["parts"][""]["units"]["tests/test_known.py"] == {"light": 1}
    hook.write_text(
        hook.read_text(encoding="utf-8").replace(
            "item.path.name == 'test_contract.py'",
            "item.path.name in {'test_contract.py', 'test_known.py'}",
        ),
        encoding="utf-8",
    )
    run(["git", "commit", "-qam", "test_known.py becomes contract"], cwd=root)
    selected = run_lane_action(root, environment, "test-python-contract", act=True, base="HEAD~1")
    assert selected.returncode == 0, selected.stdout + selected.stderr
    assert selection(selected.stderr)["why"] == "map", selected.stderr
    assert selection(selected.stderr)["files"] == ["tests/test_contract.py", "tests/test_known.py"]
    assert "2 passed" in selected.stdout, selected.stdout + selected.stderr


@pytest.mark.heavy
def test_a_production_defect_fails_the_unchanged_heavy_test_its_candidate_reaches(
    tmp_path: Path,
) -> None:
    """A candidate that changes production code alone runs the unchanged heavy test that reads
    it, by the map its base recorded, and that test's own assertion fails the lane; the heavy
    test the change does not reach stays out of the run."""
    root = tmp_path / "project"
    infra = root / "third_party/keroack/infra"
    (root / ".keroack").mkdir(parents=True)
    (root / "tests").mkdir()
    (root / ".keroack/project.toml").write_text(
        '[project]\nschema = 1\nid = "heavy-reach"\nname = "heavy-reach"\nmodes = ["heavy"]\n',
        encoding="utf-8",
    )
    _locked_python_project(root, [".", str(infra / "tools/pytest")])
    (root / "tests/conftest.py").write_text(
        'pytest_plugins = ["keroack_pytest_modes"]\n', encoding="utf-8"
    )
    (root / "price.py").write_text("def total(items):\n    return sum(items)\n", encoding="utf-8")
    (root / "tests/test_price.py").write_text(
        "import pytest\n\nimport price\n\n\n@pytest.mark.heavy\ndef test_total():\n"
        "    assert price.total([1, 2]) == 3, 'the total of 1 and 2 is 3'\n",
        encoding="utf-8",
    )
    (root / "tests/test_other.py").write_text(
        "import pytest\n\n\n@pytest.mark.heavy\ndef test_other():\n    assert True\n",
        encoding="utf-8",
    )
    (root / ".gitignore").write_text(".cache/\n.venv/\n__pycache__/\n", encoding="utf-8")
    environment = {
        "UV_OFFLINE": "1",
        "UV_PYTHON_DOWNLOADS": "never",
        "UV_PYTHON": sys.executable,
        "KEROACK_CACHE_IMPACT_PATH": str(tmp_path / "maps"),
        "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
        "PYTEST_PLUGINS": "pytest_rerunfailures",
        "PYTEST_ADDOPTS": "-p xdist.plugin -n 0",
    }
    run(["uv", "sync", "--locked", "--offline"], cwd=root, env=environment)
    source = make_isolated_source(tmp_path, paths=None)
    run(["git", "init", "-q"], cwd=root)
    run(
        [
            "git",
            "-c",
            "protocol.file.allow=always",
            "submodule",
            "add",
            "--name",
            "keroack/infra",
            "--",
            str(source),
            "third_party/keroack/infra",
        ],
        cwd=root,
    )
    run(["git", "add", "-A"], cwd=root)
    run(["git", "commit", "-qm", "a total and its heavy test"], cwd=root)
    recorded(record_head(root, environment))
    (map_path,) = (tmp_path / "maps/heavy-reach").glob("*/map-2.json")
    impact = json.loads(map_path.read_text(encoding="utf-8"))
    assert "heavy" in impact["modes"]
    assert impact["parts"][""]["units"]["tests/test_price.py"].get("heavy") == 1
    (root / "price.py").write_text(
        "def total(items):\n    return sum(items) + 1\n", encoding="utf-8"
    )
    run(["git", "commit", "-qam", "a defect in production code alone"], cwd=root)
    assert run(["git", "diff", "--name-only", "HEAD~1"], cwd=root).stdout.split() == ["price.py"]
    failed = run_lane_action(root, environment, "test-python-heavy", act=True, base="HEAD~1")
    output = failed.stdout + failed.stderr
    assert failed.returncode != 0, output
    assert selection(failed.stderr)["why"] == "map", failed.stderr
    assert selection(failed.stderr)["files"] == ["tests/test_price.py"]
    assert "AssertionError: the total of 1 and 2 is 3" in output


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("workers", "outcome"),
    [
        (2, "complete"),
        (2, "assertion"),
        (2, "collection"),
        (2, "lost-worker"),
        (0, "collection"),
        (0, "retry"),
        (2, "controller-lost"),
    ],
)
def test_native_recording_reports_collection_completion_independently_of_test_exit(
    tmp_path: Path, workers: int, outcome: str, monkeypatch: pytest.MonkeyPatch
) -> None:
    for name in ("PYTEST_XDIST_WORKER", "PYTEST_XDIST_WORKER_COUNT", "PYTEST_XDIST_TESTRUNUID"):
        monkeypatch.delenv(name, raising=False)
    root = tmp_path / "project"
    (root / "tests").mkdir(parents=True)
    record = tmp_path / "record"
    record.mkdir()
    _locked_python_project(root, [str(REPOSITORY_ROOT / "tools/pytest")])
    (root / "conftest.py").write_text(
        'import os\nimport pytest\n\npytest_plugins = ["keroack_pytest_modes"]\n\n'
        "@pytest.hookimpl(tryfirst=True)\n"
        "def pytest_sessionfinish(session):\n"
        '    if os.environ["NATIVE_OUTCOME"] == "controller-lost" and not (\n'
        '        hasattr(session.config, "workerinput")\n'
        "    ):\n"
        "        os._exit(23)\n",
        encoding="utf-8",
    )
    (root / "tests/test_good.py").write_text(
        "import os\n\ndef test_good():\n"
        "    assert os.environ['NATIVE_OUTCOME'] != 'assertion', 'fully collected failure'\n",
        encoding="utf-8",
    )
    (root / "tests/test_other.py").write_text(
        "import os\n\n"
        "if os.environ['NATIVE_OUTCOME'] == 'collection' and (\n"
        "    os.environ.get('PYTEST_XDIST_WORKER', 'gw0') == 'gw0'\n"
        "):\n"
        "    raise ImportError('native collection failed')\n"
        "if os.environ['NATIVE_OUTCOME'] == 'lost-worker' and (\n"
        "    os.environ.get('PYTEST_XDIST_WORKER') == 'gw0'\n"
        "):\n"
        "    os._exit(17)\n\n"
        "def test_other():\n    assert True\n",
        encoding="utf-8",
    )
    environment = {
        "UV_OFFLINE": "1",
        "UV_PYTHON_DOWNLOADS": "never",
        "UV_PYTHON": sys.executable,
        "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
        "PYTEST_ADDOPTS": "-p xdist.plugin",
        "NATIVE_OUTCOME": outcome,
    }
    run(["uv", "sync", "--locked", "--offline"], cwd=root, env=environment)
    arguments = [
        "-p",
        "no:cacheprovider",
        "-n",
        str(workers),
        "--max-worker-restart=0",
        "--continue-on-collection-errors",
    ]
    native = ["pytest", *arguments]
    if outcome == "retry":
        native = [
            "python",
            "-c",
            "import os, pytest; os.environ['NATIVE_OUTCOME'] = 'collection'; "
            f"pytest.main({arguments!r}); os.environ['NATIVE_OUTCOME'] = 'complete'; "
            f"raise SystemExit(pytest.main({arguments!r}))",
        ]
    result = run(
        ["uv", "run", "--offline", "--no-sync", *native],
        cwd=root,
        env={
            **environment,
            "KEROACK_IMPACT_RECORD": str(record),
            "KEROACK_IMPACT_ROOT": str(root),
            "KEROACK_IMPACT_MODE": "light",
            "KEROACK_IMPACT_COMPONENT": "",
            "KEROACK_IMPACT_CONTEXT": "native-candidate-context",
            "KEROACK_IMPACT_COMMAND": "7",
        },
        check=False,
    )
    (tmp_path / "native-result.json").write_text(
        json.dumps(
            {"exit": result.returncode, "stdout": result.stdout, "stderr": result.stderr}, indent=2
        ),
        encoding="utf-8",
    )
    if outcome == "complete":
        assert result.returncode == 0, result.stdout + result.stderr
    elif outcome == "assertion":
        assert result.returncode == 1, result.stdout + result.stderr
        assert "AssertionError: fully collected failure" in result.stdout + result.stderr
    elif outcome == "controller-lost":
        assert result.returncode == 23, result.stdout + result.stderr
    elif outcome in ("collection", "retry"):
        assert "ImportError: native collection failed" in result.stdout + result.stderr
        if outcome == "retry":
            assert result.returncode == 0
            assert "2 passed" in result.stdout
    else:
        assert "crashed" in result.stdout + result.stderr
    partials = [json.loads(path.read_text()) for path in record.glob("*.json")]
    assert any(partial["units"].get("tests/test_good.py") == 1 for partial in partials)
    if outcome in ("complete", "assertion", "controller-lost"):
        assert all(partial.get("collection_complete") is True for partial in partials), partials
    else:
        assert any(partial.get("collection_complete") is False for partial in partials), partials
    provenance = {False, True} if workers else {False}
    if outcome == "controller-lost":
        provenance = {True}
    assert {partial.get("worker") for partial in partials} == provenance
    assert {partial.get("context") for partial in partials} == {"native-candidate-context"}
    assert {partial.get("command") for partial in partials} == {7}
