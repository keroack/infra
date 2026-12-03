import ctypes
import errno
import fcntl
import hashlib
import json
import os
import re
import shlex
import shutil
import struct
import subprocess
import sys
from contextlib import contextmanager
from pathlib import Path
from string import Template
from typing import Any

import pytest
import yaml

from conftest import (
    HOST_ENGINE,
    REPOSITORY_ROOT,
    bash,
    bash_pwd,
    commit_all,
    git,
    github_file,
    initialize_repository,
    make_executable,
    outside_the_run,
    planned_lanes,
    posix,
    read_toml,
    require_executable,
    run,
    run_action,
    run_lane_action,
    started_files,
    tree_digest,
)

INFRA_FILES = (
    "provision/catalog.json",
    "scaffold/templates/registry.toml",
    "tools/pytest/keroack_pytest_modes.py",
    ".github/actions/pin.sh",
    ".github/actions/plan/action.yaml",
    ".github/actions/plan/plan.sh",
    ".github/actions/lane/action.yaml",
    ".github/actions/provision-tools/install.sh",
)
INFRA_DIRECTORIES = ("third_party", "third_party/keroack", "third_party/keroack/infra")
STUB = REPOSITORY_ROOT / "scaffold/templates/base/.github/workflows/quality.yaml"
PYTEST_RUNTIME = Path(pytest.__file__).resolve().parents[1]
# The plan is the real engine's, from the real registry and the fixture's files, for
# the host a test names in CHECK_HOST (the machine's when empty); confine is the real engine's.
ENGINE_ROUTE = (
    '#!/bin/bash\n[[ "$1 $2" != "project plan" ]] ||\n'
    '  set -- "$@" ${CHECK_HOST:+--host "$CHECK_HOST"}\n'
    # The engine serves the fixture's pinned Infra, which a plan's entries name.
    f'exec "{posix(REPOSITORY_ROOT / HOST_ENGINE)}" --infra "$(cd "${{0%/*}}/.." && pwd)" "$@"\n'
)


# A report naming a test that ran, which a declared mode's whole run must give.
_RAN = json.dumps({"tests": [{"id": "tests/test_a.py::test_a", "outcome": "passed"}], "flaky": []})


def checks_fixture(
    tmp_path: Path,
    starter: str,
    platforms: str | None,
    tools: str | None = None,
    modes: tuple[str, ...] | None = None,
) -> tuple[Path, dict[str, str], Path]:
    """A consumer of starter, building for platforms, declaring its modes; Python's fixture
    defaults to contract."""
    root = tmp_path / "-consumer with spaces"
    initialize_repository(
        root, {**started_files(starter, platforms, "example_app"), "version.txt": "v0.1.0\n"}
    )
    marker = root / ".keroack/project.toml"
    marker.parent.mkdir()
    if modes is None:
        defaults = ("contract",) if starter.startswith("python-") else ()
        modes = tuple(
            read_toml(REPOSITORY_ROOT / "scaffold/templates/registry.toml")["starters"][
                starter
            ].get("modes", defaults)
        )
    text = '[project]\nschema = 1\nname = "example-app"\n'
    if modes is not None:
        text += f"modes = {json.dumps(list(modes))}\n"
    if tools is not None:
        text += f'[project.tools]\nlight = "{tools}"\n'
    marker.write_text(text, encoding="utf-8")
    upstream = tmp_path / "infra-upstream"
    initialize_repository(
        upstream,
        {
            **{
                relative: (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")
                for relative in INFRA_FILES
            },
            "provision/packages.sh": ENGINE_ROUTE,
        },
    )
    for exe in (
        ".github/actions/pin.sh",
        ".github/actions/provision-tools/install.sh",
        "provision/packages.sh",
    ):
        (upstream / exe).chmod(0o755)
    git(upstream, "add", "-A")
    git(upstream, "commit", "-qm", "fixture infra", "--allow-empty")
    git(
        root,
        "submodule",
        "add",
        "-q",
        "--name",
        "keroack/infra",
        "--",
        posix(upstream),
        "third_party/keroack/infra",
    )
    # As every consumer's .gitmodules does, it names its Infra.
    git(
        root,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    git(root, "add", ".gitmodules")
    git(root, "commit", "-qm", "pin infra")
    infra = root / "third_party/keroack/infra"
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    # The fake tools log in their runner's scratch, which a read-only lane leaves writable: the
    # SDK cache beside Dart and Flutter, uv's cache and cargo's target directory.
    scratch = bin_dir / "cache"
    scratch.mkdir()
    log = scratch / "commands"
    pytest_path = shlex.quote(os.pathsep.join(map(str, (PYTEST_RUNTIME, infra / "tools/pytest"))))
    for command in ("dart", "flutter", "uv"):
        make_executable(
            bin_dir / command,
            """#!/bin/bash
set -euo pipefail
if [[ -z "${KEROACK_REPORT+x}" && ( "$1" == test || " $* " == *" --collect-only "* ) ]]; then
  { printf '%s' "${0##*/}"; printf '\\t%s' "$@"; printf '\\n'; } >> "$CHECK_LOG.proofs"
  [[ "${0##*/}" != uv ]] || exit 0
  exit 79
fi
printf '%s' "${0##*/}" >> "$CHECK_LOG"
printf '\\t%s' "$@" >> "$CHECK_LOG"
printf '\\n' >> "$CHECK_LOG"
if [[ "$1" == test ]]; then
  printf 'test-config\\t%s\\n' "${DART_TEST_CONFIG:-unset}" >> "$CHECK_LOG"
fi
# A file reporter gets the run's record of its tests.
previous=
for argument; do
  [[ "$previous" != --file-reporter ]] || printf '%s' "${TEST_RECORD:-}" > "${argument#json:}"
  previous="$argument"
done
if [[ "${0##*/}" == "${FAIL_TOOL:-}" ]]; then exit 19; fi
if [[ -n "${FAIL_ARGUMENT:-}" && " $* " == *" $FAIL_ARGUMENT "* ]]; then exit 23; fi
if [[ "${0##*/}" == dart && "$1" == compile ]]; then
  # The executable answers --version with the define it was compiled with.
  output="${*: -1}"
  {
    printf '#!/bin/bash\\n'
    printf 'if [[ "${1:-}" == --version ]]; then echo %q; exit; fi\\n' "${3#-DPROJECT_VERSION=}"
    printf 'printf "help\\\\n" >> "$CHECK_LOG"\\n'
    # An unreproducible compiler writes where it built into what it built.
    [[ -z "${UNREPRODUCIBLE_COMPILE:-}" ]] || printf '# %s\\n' "$output"
  } > "$output"
  chmod +x "$output"
fi
"""
            + f"""
if [[ "${{0##*/}}" == uv && -n "${{KEROACK_IMPACT_COLLECTION_RECORD:-}}" && \
" $* " == *" pytest "* ]]; then
  while [[ "$1" != pytest ]]; do shift; done
  unset PYTEST_PLUGINS PYTEST_XDIST_WORKER PYTEST_XDIST_WORKER_COUNT PYTEST_XDIST_TESTRUNUID
  unset PYTEST_DEBUG_TEMPROOT
  export PYTHONPATH={pytest_path}
  exec {shlex.quote(sys.executable)} -m pytest -p keroack_pytest_modes "${{@:2}}"
fi
""",
        )
    return (
        root,
        {
            "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
            "CHECK_LOG": str(log),
            "UV_CACHE_DIR": str(scratch),
            "KEROACK_CACHE_UV_PATH": str(scratch),
            "CARGO_TARGET_DIR": str(scratch),
            "DART_TEST_CONFIG": str(root / "caller global test configuration.yaml"),
            # A caller's CPU share reaches SDK tests: none unless a test gives one.
            "PYTEST_XDIST_AUTO_NUM_WORKERS": "",
            "PYTEST_ADDOPTS": "",
            "KEROACK_OFFLINE": "",
            "CHECK_HOST": "",
            # The lane these tests run in has its own trigger and grant, which would choose the
            # fixture's lanes: none unless a test gives them.
            "KEROACK_TRIGGER": "",
            "KEROACK_BILLABLE_TESTS": "",
        },
        log,
    )


def lane_stamp(root: Path) -> tuple[str, str, str]:
    """What a lane exports for builds: the release, its version and the commit count."""
    commit = git(root, "rev-parse", "--short", "HEAD").stdout.strip()
    dirty = ".dirty" if git(root, "status", "--porcelain").stdout.strip() else ""
    count = git(root, "rev-list", "--count", "HEAD").stdout.strip()
    return "0.1.0", f"0.1.0+{commit}{dirty}", count


def run_plan_action(
    root: Path, environment: dict[str, str], output: Path, *, act: bool
) -> tuple[dict[str, str], str]:
    result = run_action(
        root, {**environment, "GITHUB_OUTPUT": str(output)}, "plan", "plan.sh", act=act
    )
    assert result.returncode == 0, result.stderr
    return dict(line.split("=", 1) for line in output.read_text().splitlines()), result.stdout


def stub_job(name: str) -> dict[str, Any]:
    job: dict[str, Any] = yaml.safe_load(STUB.read_text(encoding="utf-8"))["jobs"][name]
    return job


SYNC = ["uv\tsync\t--locked", "flutter\tpub\tget\t--enforce-lockfile", "flutter\tgen-l10n"]


# A Dart or Flutter lane's tests record themselves for its report.
def recorded(lane: str) -> str:
    return f"\t--file-reporter\tjson:.cache/lanes/{lane}.json.raw"


CHROME = (
    "--dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true\t--concurrency=1\t--fail-fast\t"
    "--reporter\texpanded\t--file-reporter\tjson:.cache/lanes/"
)


@pytest.mark.heavy
def test_flutter_template_job_runs_the_hooks_light_lane_and_web_share(tmp_path: Path) -> None:
    root, environment, _ = checks_fixture(tmp_path, "flutter-app", "web")
    commit_test_files(root, "test/a_test.dart")
    plan = bash(
        root / "third_party/keroack/infra/provision/packages.sh",
        "project",
        "plan",
        "--root",
        root,
        "--execution",
        "hosted",
        "--trigger",
        "candidate",
        cwd=root,
        env=environment,
    )
    assert plan.returncode == 0, plan.stderr
    job = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"][
        "flutter-template-quality"
    ]
    selector = next(step["run"] for step in job["steps"] if step.get("id") == "lanes")
    program = re.search(r"jq -er '(.*?)' >>", selector, re.DOTALL)
    assert program is not None
    selected = subprocess.run(
        ["jq", "-er", program[1]], input=plan.stdout, text=True, capture_output=True
    )
    assert selected.returncode == 0, selected.stderr
    entries = {
        name: json.loads(value)
        for name, value in (line.split("=", 1) for line in selected.stdout.splitlines())
    }
    assert {name: entry["id"] for name, entry in entries.items()} == {
        "light": "quality-flutter",
        "web": "test-flutter-light-web-shard-1",
        "quality": "quality",
    }
    steps = [step for step in job["steps"] if step.get("uses") == "./.github/actions/lane"]
    assert [step["with"]["entry"] for step in steps] == [
        "${{ steps.lanes.outputs.quality }}",
        "${{ steps.lanes.outputs.light }}",
        "${{ steps.lanes.outputs.web }}",
    ]
    assert [step["timeout-minutes"] for step in steps] == [
        "${{ fromJSON(steps.lanes.outputs." + name + ").timeout }}"
        for name in ("quality", "light", "web")
    ]


def commit_test_files(root: Path, *names: str) -> None:
    """Commits the Flutter test files names, empty but for a heavy one's tag."""
    for name in names:
        (root / name).parent.mkdir(parents=True, exist_ok=True)
        (root / name).write_text("@Tags(['heavy'])\nlibrary;\n" if "heavy" in name else "")
    git(root, "add", "test")
    git(root, "commit", "-qm", "tests")


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("platforms", "chrome"), [("linux", False), ("web", True), ("ios windows", False)]
)
def test_flutter_quality_runs_the_vm_and_selected_web_runs_chrome_in_entries_of_its_own(
    tmp_path: Path, platforms: str, chrome: bool
) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", platforms)
    commit_test_files(
        root, "test/nested dir/b c_test.dart", "test/a_test.dart", "test/support/fake.dart"
    )
    result = run_lane_action(root, environment, "quality", act=True)
    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        *SYNC,
        "uv\trun\t--locked\tpre-commit\trun\t--all-files\t--show-diff-on-failure",
        "flutter\tanalyze\t--no-pub",
    ]
    log.unlink()
    result = run_lane_action(root, environment, "quality-flutter", act=True)
    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        *SYNC,
        "flutter\ttest\t--no-pub\t--concurrency\t4" + recorded("quality-flutter"),
        "test-config\tunset",
    ]
    log.unlink()
    values, _ = run_plan_action(root, environment, tmp_path / "output", act=True)
    if not chrome:
        assert "test-flutter-light-web-shard-1" not in [
            lane["id"] for lane in json.loads(values["lanes"])
        ]
        return
    result = run_lane_action(root, environment, "test-flutter-light-web-shard-1", act=True)
    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        *SYNC,
        f"flutter\ttest\t--platform\tchrome\t--no-pub\t{CHROME}test-flutter-light-web-shard-1.json.raw\t"
        "test/a_test.dart\ttest/nested dir/b c_test.dart",
        "test-config\tunset",
    ]


@pytest.mark.heavy
def test_dart_target_compiles_executes_help_and_runs_its_tests(tmp_path: Path) -> None:
    root, environment, log = checks_fixture(tmp_path, "dart-tui", "linux")
    _, version, _ = lane_stamp(root)
    result = run_lane_action(root, environment, "verify-linux", act=False)
    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        "uv\tsync\t--locked",
        "dart\tpub\tget\t--enforce-lockfile",
        f"dart\tcompile\texe\t-DPROJECT_VERSION={version}\tbin/example_app.dart\t-o\tbuild/example_app",
        f"dart\tcompile\texe\t-DPROJECT_VERSION={version}\tbin/example_app.dart\t-o\tbuild/example_app.again",
        "help",
        "dart\ttest\t--concurrency\t4" + recorded("verify-linux"),
        "test-config\tunset",
    ]


@pytest.mark.heavy
def test_a_dart_target_fails_when_its_executable_built_again_differs(tmp_path: Path) -> None:
    root, environment, log = checks_fixture(tmp_path, "dart-tui", "linux")
    environment["UNREPRODUCIBLE_COMPILE"] = "1"
    result = run_lane_action(root, environment, "verify-linux", act=False)
    assert result.returncode != 0
    assert "build/example_app build/example_app.again differ" in result.stdout + result.stderr
    assert "help" not in log.read_text(encoding="utf-8").splitlines()


@pytest.mark.heavy
@pytest.mark.parametrize("versioned", [True, False])
def test_a_lane_stamps_the_tree_it_checks_over_an_outer_lanes_stamp(
    tmp_path: Path, versioned: bool
) -> None:
    root, environment, log = checks_fixture(tmp_path, "dart-tui", "linux")
    # An outer lane's stamp, such as Infra's quality lane running this test, names another tree.
    environment.update(
        {
            "KEROACK_RELEASE": "9.9.9",
            "KEROACK_VERSION": "9.9.9+feed123",
            "KEROACK_BUILD_NUMBER": "7",
        }
    )
    version = lane_stamp(root)[1] if versioned else ""
    if not versioned:
        (root / "version.txt").unlink()
    result = run_lane_action(root, environment, "verify-linux", act=False)
    assert result.returncode == 0, result.stderr
    compile_line = "\t".join(
        ["dart", "compile", "exe", f"-DPROJECT_VERSION={version}", "bin/example_app.dart"]
    )
    assert any(
        line.startswith(compile_line + "\t")
        for line in log.read_text(encoding="utf-8").splitlines()
    )


@pytest.mark.heavy
def test_a_failed_lane_reports_each_test_its_runner_recorded(tmp_path: Path) -> None:
    root, environment, _ = checks_fixture(tmp_path, "dart-tui", "linux")
    commit_test_files(root, "test/a_test.dart")
    events = [
        {"type": "suite", "suite": {"id": 0, "path": "test/a_test.dart"}},
        {"type": "testStart", "test": {"id": 1, "name": "passes", "suiteID": 0}},
        {"type": "testDone", "testID": 1, "result": "success", "skipped": False, "hidden": False},
        {"type": "testStart", "test": {"id": 2, "name": "fails", "suiteID": 0}},
        {"type": "testDone", "testID": 2, "result": "failure", "skipped": False, "hidden": False},
    ]
    environment["TEST_RECORD"] = "".join(json.dumps(event) + "\n" for event in events)
    environment["FAIL_ARGUMENT"] = "--file-reporter"
    result = run_lane_action(root, environment, "verify-linux", act=False)
    assert result.returncode != 0, result.stdout + result.stderr
    report = json.loads((root / ".cache/lanes/verify-linux.json").read_text(encoding="utf-8"))
    assert report == {
        "tests": [
            {"id": "test/a_test.dart::passes", "outcome": "passed"},
            {
                "id": "test/a_test.dart::fails",
                "outcome": "failed",
                "phase": "call",
                "kind": "error",
            },
        ],
        "flaky": [],
        # The record holds no run's start nor its end.
        "complete": False,
        "build": "passed",
        "test_exits": [23],
        "confine": {"offline": True, "read_only": True},
    }


@pytest.mark.heavy
def test_sdk_tests_run_the_registrys_worker_count_whatever_the_caller_shares(
    tmp_path: Path,
) -> None:
    root, environment, log = checks_fixture(tmp_path / "flutter", "flutter-app", "web")
    commit_test_files(root, "test/a_test.dart")
    environment["PYTEST_XDIST_AUTO_NUM_WORKERS"] = "3"
    for lane in ("quality-flutter", "test-flutter-light-web-shard-1"):
        result = run_lane_action(root, environment, lane, act=True)
        assert result.returncode == 0, result.stderr
    tests = [line for line in log.read_text().splitlines() if line.startswith("flutter\ttest")]
    assert len(tests) == 2
    assert tests[0] == "flutter\ttest\t--no-pub\t--concurrency\t4" + recorded("quality-flutter")
    assert "--concurrency=1" in tests[1].split("\t")
    root, environment, log = checks_fixture(tmp_path / "dart", "dart-tui", "linux")
    environment["PYTEST_XDIST_AUTO_NUM_WORKERS"] = "2"
    result = run_lane_action(root, environment, "verify-linux", act=False)
    assert result.returncode == 0, result.stderr
    assert "dart\ttest\t--concurrency\t4" + recorded("verify-linux") in log.read_text().splitlines()


@pytest.mark.heavy
@pytest.mark.parametrize("browser_status", [0, 23, 79])
def test_sdk_tests_keep_heavy_browser_eligibility_with_serial_reporting(
    tmp_path: Path, browser_status: int
) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "web", modes=("heavy",))
    environment["TEST_RECORD"] = "".join(
        json.dumps(event) + "\n"
        for event in [
            {"type": "suite", "suite": {"id": 0, "path": "test/browser_heavy_test.dart"}},
            {"type": "testStart", "test": {"id": 1, "name": "heavy renders", "suiteID": 0}},
            {
                "type": "testDone",
                "testID": 1,
                "result": "success",
                "skipped": False,
                "hidden": False,
            },
        ]
    )
    environment["FAIL_ARGUMENT"] = "chrome"
    flutter = tmp_path / "bin/flutter"
    flutter.write_text(flutter.read_text().replace("exit 23;", f"exit {browser_status};"))
    commit_test_files(root, "test/browser_heavy_test.dart")
    result = run_lane_action(root, environment, "test-flutter-heavy", act=True, trigger="landing")
    assert result.returncode == 0, result.stderr
    result = run_lane_action(
        root, environment, "test-flutter-heavy-web-shard-1", act=True, trigger="landing"
    )
    assert result.returncode == (0 if browser_status == 79 else browser_status), result.stderr
    tests = [line for line in log.read_text().splitlines() if line.startswith("flutter\ttest")]
    assert tests == [
        "flutter\ttest\t--no-pub\t--run-skipped\t--tags\t"
        "heavy && !(host || e2e || billable || quarantine)\t--concurrency\t4"
        + recorded("test-flutter-heavy"),
        "flutter\ttest\t--platform\tchrome\t--no-pub\t--run-skipped\t--tags\t"
        "heavy && !(host || e2e || billable || quarantine)\t"
        f"{CHROME}test-flutter-heavy-web-shard-1.json.raw\t"
        "test/browser_heavy_test.dart",
    ]


@pytest.mark.heavy
@pytest.mark.parametrize(("status", "passes"), [(23, False), (79, True)])
def test_each_web_share_runs_as_a_lane_of_its_own_and_a_failing_one_fails_the_checks(
    tmp_path: Path, status: int, passes: bool
) -> None:
    """Thirteen test files are two shares: the second's failure fails its lane alone, and the
    aggregate with it; a share that runs no test (79) passes."""
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "web", modes=("host",))
    commit_test_files(root, *(f"test/case{number:02}_test.dart" for number in range(13)))
    values, _ = run_plan_action(root, environment, tmp_path / "output", act=True)
    shares = [lane["id"] for lane in json.loads(values["lanes"]) if "-web-" in lane["id"]]
    assert shares == ["test-flutter-light-web-shard-1", "test-flutter-light-web-shard-2"]
    environment["FAIL_ARGUMENT"] = "test/case11_test.dart"
    flutter = tmp_path / "bin/flutter"
    flutter.write_text(flutter.read_text().replace("exit 23;", f"exit {status};"))
    results = {lane: run_lane_action(root, environment, lane, act=True) for lane in shares}
    assert results["test-flutter-light-web-shard-1"].returncode == 0, results[
        "test-flutter-light-web-shard-1"
    ].stderr
    assert results["test-flutter-light-web-shard-2"].returncode == (0 if passes else status)
    run = [line.split("\t") for line in log.read_text().splitlines() if "--platform" in line]
    files = [[word for word in words if word.endswith("_test.dart")] for words in run]
    assert files == [
        [f"test/case{number:02}_test.dart" for number in range(0, 13, 2)],
        [f"test/case{number:02}_test.dart" for number in range(1, 13, 2)],
    ]
    step = stub_job("quality")["steps"][0]
    script = tmp_path / "aggregate.sh"
    script.write_text("#!/bin/bash\nset -euo pipefail\n" + step["run"], encoding="utf-8")
    verdict = "success" if all(result.returncode == 0 for result in results.values()) else "failure"
    # The Flutter part's host lane, which every non-pytest part plans (07b7dfdd), passes.
    assert json.loads(values["host-lanes"])
    aggregate = bash(
        script,
        cwd=tmp_path,
        env={
            "PLAN": "success",
            "LANES": verdict,
            "PLANNED_EMPTY": str(values["lanes"] == "[]").lower(),
            "HOSTS": "success",
            "HOSTED_EMPTY": str(values["host-lanes"] == "[]").lower(),
        },
        check=False,
    )
    assert (aggregate.returncode == 0) is passes


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("argument", "last_command"),
    [
        ("sync", "uv\tsync\t--locked"),
        ("pub", "flutter\tpub\tget\t--enforce-lockfile"),
        ("gen-l10n", "flutter\tgen-l10n"),
        ("analyze", "flutter\tanalyze\t--no-pub"),
        ("test", "flutter\ttest\t--no-pub\t--concurrency\t4" + recorded("quality-flutter")),
        ("chrome", None),
    ],
)
def test_flutter_quality_failure_preserves_status_and_cleans_owned_browser(
    tmp_path: Path, argument: str, last_command: str | None
) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "web")
    commit_test_files(root, "test/a_test.dart")
    environment["FAIL_ARGUMENT"] = argument
    # The fake browser owns a transient directory, closes on failure, and leaves its JSON
    # record for the lane's report. No native browser or SDK is executed here.
    failed = [
        {"type": "suite", "suite": {"id": 0, "path": "test/a_test.dart"}},
        {"type": "testStart", "test": {"id": 1, "name": "renders", "suiteID": 0}},
        {"type": "testDone", "testID": 1, "result": "error", "skipped": False, "hidden": False},
    ]
    environment["TEST_RECORD"] = "".join(json.dumps(event) + "\n" for event in failed)
    flutter = tmp_path / "bin/flutter"
    flutter.write_text(
        flutter.read_text().replace(
            'if [[ "${0##*/}" == "${FAIL_TOOL:-}" ]]',
            'if [[ " $* " == *" --platform chrome "* ]]; then\n'
            '  [[ "$CHROME_EXECUTABLE" == chrome ]] || exit 87\n'
            "  mkdir -p build/fake-browser\n"
            "  trap 'status=$?; rmdir build/fake-browser; exit \"$status\"' EXIT\n"
            "fi\n"
            'if [[ "${0##*/}" == "${FAIL_TOOL:-}" ]]',
        )
    )
    lane = (
        "quality-flutter"
        if argument == "test"
        else "quality"
        if last_command is not None
        else "test-flutter-light-web-shard-1"
    )
    result = run_lane_action(root, environment, lane, act=True)
    assert result.returncode == 23, result.stdout + result.stderr
    commands = [
        line for line in log.read_text().splitlines() if not line.startswith("test-config\t")
    ]
    if last_command is not None:
        assert commands[-1] == last_command
        assert not any("--platform" in line for line in commands)
    else:
        assert commands == [*SYNC, commands[-1]]
        assert "--platform\tchrome" in commands[-1]
        report = root / ".cache/lanes/test-flutter-light-web-shard-1.json"
        assert json.loads(report.read_text()) == {
            "tests": [
                {
                    "id": "test/a_test.dart::renders",
                    "outcome": "failed",
                    "phase": "call",
                    "kind": "error",
                }
            ],
            "flaky": [],
            "complete": False,
            "build": "passed",
            "test_exits": [23],
            "confine": {"offline": True, "read_only": True},
        }
    assert not (root / "build/fake-browser").exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("lane", "confined"), [("quality-python", True), ("test-python-heavy", False)]
)
def test_a_lanes_tests_run_confined_only_where_its_mode_confines_them(
    tmp_path: Path, lane: str, confined: bool
) -> None:
    """A light lane's tests, and their collection, which a landing runs first (dec5949e), run
    under the engine's confinement, offline and read-only; a heavy lane's, which its mode leaves
    unconfined, run as they are."""
    root, environment, _ = moded_fixture(tmp_path)
    git(root, "commit", "-qm", "every mode's tests")
    callers = tmp_path / "bin/cache/callers"
    make_executable(
        tmp_path / "bin/uv",
        '#!/bin/bash\n[[ " $* " == *" pytest "* ]] || exit 0\n'
        'shell="$(ps -o ppid= -p "$PPID")"\n'
        # The proof's stdout capture adds a Bash parent; collection retains its writer.
        "[[ -n ${KEROACK_REPORT+x}${KEROACK_IMPACT_COLLECTION_RECORD+x} ]] || "
        'shell="$(ps -o ppid= -p "${shell// /}")"\n'
        'ps -o args= -p "${shell// /}" >> "$CALLERS"\n'
        # A declared mode's whole run that runs no test fails its lane.
        f'[[ -z "${{KEROACK_REPORT:-}}" ]] || printf %s {shlex.quote(_RAN)} > "$KEROACK_REPORT"\n',
    )
    result = run_lane_action(
        root, {**environment, "CALLERS": str(callers)}, lane, act=True, trigger="landing"
    )
    assert result.returncode == 0, result.stdout + result.stderr
    # Each test command's caller, its collection's then its run's: the engine's confine, or the
    # step's own bash.
    assert [
        Path(caller.split()[0]).name != "bash" for caller in callers.read_text().splitlines()
    ] == [confined, confined, *([confined] if lane == "quality-python" else [])]


@pytest.mark.heavy
def test_lane_action_under_act_propagates_a_failing_command(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.setenv("KEROACK_JOB_IMAGE_CATALOG", "synthetic-outer-marker")
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "linux windows")
    environment["FAIL_TOOL"] = "flutter"
    result = run_lane_action(root, environment, "build-linux", act=True)
    assert result.returncode == 19
    assert log.read_text(encoding="utf-8").splitlines() == SYNC[:2]
    assert "::notice::job image hook" not in result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case", ["missing-file", "changed-file", "untracked-file", *map(str, INFRA_DIRECTORIES)]
)
def test_a_lane_refuses_a_pinned_infra_other_than_its_gitlink_before_any_tool(
    tmp_path: Path, case: str
) -> None:
    """A result is its tree's: no tool runs where the pinned Infra holds a change or an untracked
    file, which its plan refuses (a5c24ffa), or, as Git's own submodule update refuses in the
    lane, one of its directories is a link."""
    root, environment, log = checks_fixture(tmp_path, "dart-tui", "linux")
    infra = root / "third_party/keroack/infra"
    preplanned, _ = planned_lanes(root, environment, act=True)
    quality_entry = next(entry for entry in preplanned if entry["id"] == "quality")
    if case == "missing-file":
        (infra / "tools/pytest/keroack_pytest_modes.py").unlink()
    elif case == "changed-file":
        (infra / "tools/pytest/keroack_pytest_modes.py").write_text("", encoding="utf-8")
    elif case == "untracked-file":
        (infra / "untracked").write_text("", encoding="utf-8")
    else:
        linked = root / case
        linked.rename(tmp_path / "elsewhere")
        linked.symlink_to(tmp_path / "elsewhere", target_is_directory=True)
    if case in map(str, INFRA_DIRECTORIES):
        lanes, result = planned_lanes(root, environment, act=True)
        assert lanes == []
        assert "not to be a symbolic link" in result.stderr
        rc_lane, _, stderr_lane, _ = _run_composite_action(
            REPOSITORY_ROOT / ".github/actions/lane",
            workspace=root,
            env=environment,
            action_ref=quality_entry["pin"],
            inputs={"entry": json.dumps(quality_entry), "root": str(root)},
        )
        assert rc_lane != 0
        assert "not to be a symbolic link" in stderr_lane
    else:
        lanes, result = planned_lanes(root, environment, act=True)
        assert lanes == []
        assert "holds changes its commit does not" in result.stderr
    assert not log.exists()


def _rendered_stub(pin: str) -> dict[str, Any]:
    return yaml.safe_load(STUB.read_text(encoding="utf-8").replace("__INFRA_COMMIT__", pin))


@pytest.mark.heavy
@pytest.mark.parametrize("job", ["plan", "lane"])
def test_a_stub_job_runs_a_pinned_action_only_from_the_pin_its_index_records(
    tmp_path: Path, job: str
) -> None:
    """Wrong HEAD, dirt, untracked files, and uninitialized act checkouts fail without repairing
    HEAD, index, or worktree files; host-lane omits *infra and retains workspace-link/lane."""
    root, environment, _ = checks_fixture(tmp_path, "dart-tui", "linux")
    infra = root / "third_party/keroack/infra"
    pin = git(infra, "rev-parse", "HEAD").stdout.strip()
    git(infra, "commit", "--allow-empty", "-qm", "another pin")
    wrong_head = git(infra, "rev-parse", "HEAD").stdout.strip()
    (infra / "marker.txt").write_text("keep\n", encoding="utf-8")
    before_index = git(root, "ls-files", "--stage", "--", "third_party/keroack/infra").stdout
    rendered = _rendered_stub(pin)
    steps = rendered["jobs"][job]["steps"]
    pinned = next(
        at
        for at, step in enumerate(steps)
        if "keroack/infra/.github/actions/" in step.get("uses", "")
    )
    assert steps[pinned - 1]["name"] == "Check out the pinned Infra at its gitlink"
    assert steps[pinned - 1].get("shell") == "bash"
    assert steps[pinned]["uses"].endswith(f"/{job}@{pin}")
    host_names = [step["name"] for step in rendered["jobs"]["host-lane"]["steps"]]
    assert "Check out the pinned Infra at its gitlink" not in host_names
    assert [step.get("uses", "") for step in rendered["jobs"]["host-lane"]["steps"]] == [
        steps[0]["uses"],
        "",
        f"keroack/infra/.github/actions/lane@{pin}",
    ]
    script = steps[pinned - 1]["run"]
    step_env = {**environment, "INFRA_COMMIT": pin}

    for act_val in ("", "true"):
        result = subprocess.run(
            ["bash", "-c", script],
            cwd=root,
            env={**step_env, "ACT": act_val},
            capture_output=True,
            text=True,
        )
        assert result.returncode != 0
        assert "the pinned Infra differs from its gitlink" in result.stderr
        assert git(infra, "rev-parse", "HEAD").stdout.strip() == wrong_head
        assert (
            git(root, "ls-files", "--stage", "--", "third_party/keroack/infra").stdout
            == before_index
        )
        assert (infra / "marker.txt").read_text(encoding="utf-8") == "keep\n"

    git(infra, "checkout", "-q", "--detach", pin)
    result = subprocess.run(
        ["bash", "-c", script], cwd=root, env=step_env, capture_output=True, text=True
    )
    assert result.returncode != 0
    assert "holds changes its commit does not" in result.stderr
    assert (infra / "marker.txt").read_text(encoding="utf-8") == "keep\n"

    git(root, "submodule", "deinit", "-q", "--force", "third_party/keroack/infra")
    act_uninit = subprocess.run(
        ["bash", "-c", script],
        cwd=root,
        env={**step_env, "ACT": "true"},
        capture_output=True,
        text=True,
    )
    assert act_uninit.returncode != 0
    assert "not initialized" in act_uninit.stderr
    assert not (infra / ".git").exists()


def _eval_gha_expr(expression: str, contexts: dict[str, dict[str, Any]]) -> Any:
    """Evaluate a GitHub Actions `${{ ... }}` expression with GHA operator precedence."""
    stripped = expression.strip()
    assert stripped.startswith("${{"), expression
    assert stripped.endswith("}}"), expression
    body = stripped[3:-2]
    tokens = re.findall(r"'(?:[^']|'')*'|!=|==|&&|\|\||[!()]|[A-Za-z_][A-Za-z0-9_.-]*|\S", body)
    pos = 0

    def truthy(val: Any) -> bool:
        return bool(val) if not isinstance(val, str) else val != ""

    def parse_or() -> Any:
        val = parse_and()
        while pos < len(tokens) and tokens[pos] == "||":
            nonlocal_bump()
            rhs = parse_and()
            val = val if truthy(val) else rhs
        return val

    def nonlocal_bump() -> str:
        nonlocal pos
        tok = tokens[pos]
        pos += 1
        return tok

    def parse_and() -> Any:
        val = parse_eq()
        while pos < len(tokens) and tokens[pos] == "&&":
            nonlocal_bump()
            rhs = parse_eq()
            val = rhs if truthy(val) else False
        return val

    def parse_eq() -> Any:
        val = parse_unary()
        while pos < len(tokens) and tokens[pos] in ("==", "!="):
            op = nonlocal_bump()
            rhs = parse_unary()
            eq = str(val).lower() == str(rhs).lower() if isinstance(val, bool) else val == rhs
            val = eq if op == "==" else not eq
        return val

    def parse_unary() -> Any:
        if pos < len(tokens) and tokens[pos] == "!":
            nonlocal_bump()
            return not truthy(parse_unary())
        if pos < len(tokens) and tokens[pos] == "(":
            nonlocal_bump()
            val = parse_or()
            assert tokens[pos] == ")", tokens
            nonlocal_bump()
            return val
        tok = nonlocal_bump()
        if tok.startswith("'") and tok.endswith("'"):
            return tok[1:-1].replace("''", "'")
        cur: Any = contexts
        for part in tok.split("."):
            cur = cur.get(part, "") if isinstance(cur, dict) else ""
        return cur

    out = parse_or()
    assert pos == len(tokens), (tokens, pos)
    return out


@pytest.mark.heavy
def test_the_plan_job_checks_out_the_pinned_infra_alone(tmp_path: Path) -> None:
    """Native shallow submodule acquisition from empty checkout uses command-scoped token auth,
    populates canonical store and .agents, leaves siblings uninitialized and env/config token-free,
    and matches workflow token eligibility."""
    upstream = tmp_path / "remote-src"
    initialize_repository(
        upstream, {".agents/skills/sample/SKILL.md": "skill body\n", "version.txt": "v0.1.0\n"}
    )
    git(upstream, "commit", "--allow-empty", "-qm", "second commit for shallow depth check")
    pin = git(upstream, "rev-parse", "HEAD").stdout.strip()
    bare = tmp_path / "bare-infra.git"
    run(["git", "clone", "-q", "--bare", str(upstream), str(bare)], cwd=tmp_path)

    dependency = tmp_path / "private-dep"
    initialize_repository(dependency, {"README.md": "private\n"})
    root = tmp_path / "consumer"
    initialize_repository(root, {"version.txt": "v0.1.0\n"})
    git(
        root,
        "submodule",
        "add",
        "-q",
        "--name",
        "keroack/infra",
        "--",
        str(upstream),
        "third_party/keroack/infra",
    )
    git(
        root,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    git(root, "submodule", "add", "-q", str(dependency), "deps/private")
    git(root, "config", "-f", ".gitmodules", "submodule.deps/private.url", str(tmp_path / "gone"))
    git(root, "commit", "-qam", "consumer with pinned infra and gone sibling")
    git(root, "submodule", "deinit", "-q", "--force", "third_party/keroack/infra", "deps/private")
    shutil.rmtree(root / ".git/modules")

    rendered = _rendered_stub(pin)
    infra_step = next(
        step
        for step in rendered["jobs"]["plan"]["steps"]
        if step["name"] == "Check out the pinned Infra at its gitlink"
    )
    assert rendered["jobs"]["plan"]["steps"][0]["with"] == {
        "persist-credentials": False,
        "clean": False,
        "submodules": False,
        "fetch-depth": 0,
    }
    assert (
        rendered["jobs"]["lane"]["steps"][0]["with"] == rendered["jobs"]["plan"]["steps"][0]["with"]
    )
    assert (
        rendered["jobs"]["host-lane"]["steps"][0]["with"]
        == rendered["jobs"]["plan"]["steps"][0]["with"]
    )
    assert rendered["jobs"]["lane"]["steps"][1] == infra_step
    assert "GITHUB_DELIVERY_READ_TOKEN" not in str(rendered)
    assert "secrets." not in str(rendered)
    assert list(infra_step["env"]) == ["INFRA_COMMIT"]
    req_step = rendered["jobs"]["quality"]["steps"][0]
    assert req_step.get("shell") == "bash"

    real_bash = shutil.which("bash")
    assert real_bash is not None
    shimmed_cmds = ("git", "env", "find")
    real_bins = {name: shutil.which(name) for name in shimmed_cmds}
    for name, path in real_bins.items():
        assert path is not None, f"missing required command {name}"
    children_log = tmp_path / "git-children.jsonl"
    fake_bin = tmp_path / "git-bin"
    fake_bin.mkdir()
    for name in ("env", "find"):
        make_executable(
            fake_bin / name,
            f"""#!{sys.executable}
import json, os, sys
argv = sys.argv[1:]
with open({str(children_log)!r}, "a", encoding="utf-8") as log:
    log.write(json.dumps({{"cmd": {name!r}, "argv": argv, "env": dict(os.environ)}}) + "\\n")
os.execv({real_bins[name]!r}, [{real_bins[name]!r}, *argv])
""",
        )
    make_executable(
        fake_bin / "git",
        f"""#!{sys.executable}
import json, os, sys
argv = sys.argv[1:]
with open({str(children_log)!r}, "a", encoding="utf-8") as log:
    log.write(json.dumps({{"cmd": "git", "argv": argv, "env": dict(os.environ)}}) + "\\n")
os.environ["PATH"] = f"{fake_bin}{os.pathsep}" + {os.environ["PATH"]!r}
if "submodule" in argv and "update" in argv:
    os.execv(
        {real_bins["git"]!r},
        [
            {real_bins["git"]!r},
            "-c",
            "protocol.file.allow=always",
            "-c",
            f"url.{bare.as_uri()}.insteadOf=https://github.com/keroack/infra.git",
            *argv,
        ],
    )
os.execv({real_bins["git"]!r}, [{real_bins["git"]!r}, *argv])
""",
    )
    # Restrict PATH solely to shimmed binaries so any unrecorded external command fails immediately.
    base_env = {
        "PATH": str(fake_bin),
        "HOME": os.environ["HOME"],
        "INFRA_COMMIT": pin,
        "GIT_AUTHOR_EMAIL": "test@example.invalid",
        "GIT_AUTHOR_NAME": "Test",
        "GIT_COMMITTER_EMAIL": "test@example.invalid",
        "GIT_COMMITTER_NAME": "Test",
    }

    result = subprocess.run(
        [real_bash, "-c", infra_step["run"]], cwd=root, env=base_env, capture_output=True, text=True
    )
    assert result.returncode == 0, result.stderr

    assert "/bin/" not in infra_step["run"]
    children = [
        json.loads(line) for line in children_log.read_text(encoding="utf-8").splitlines() if line
    ]
    expected_commands = {"git", "find"}
    recorded_commands = {child["cmd"] for child in children}
    assert recorded_commands == expected_commands
    for child in children:
        assert "GITHUB_DELIVERY_READ_TOKEN" not in child["env"]
        if child["cmd"] == "env":
            assert not any(a.startswith("GIT_CONFIG_") for a in child["argv"])

    git_children = [c for c in children if c["cmd"] == "git"]
    submod_updates = [c for c in git_children if "submodule" in c["argv"] and "update" in c["argv"]]
    assert len(submod_updates) == 1
    ls_remotes = [c for c in git_children if "ls-remote" in c["argv"]]
    assert len(ls_remotes) == 1

    def git_cfg(env: dict[str, str]) -> dict[str, str]:
        count = int(env.get("GIT_CONFIG_COUNT", "0"))
        return {env[f"GIT_CONFIG_KEY_{i}"]: env[f"GIT_CONFIG_VALUE_{i}"] for i in range(count)}

    non_cred_cfg = {
        "submodule.keroack/infra.url": "https://github.com/keroack/infra.git",
        "credential.helper": "",
        "http.followRedirects": "false",
    }
    rec = submod_updates[0]["env"]
    assert rec["GIT_TERMINAL_PROMPT"] == "0"
    assert "GIT_CONFIG_PARAMETERS" not in rec
    assert git_cfg(rec) == non_cred_cfg
    assert git_cfg(ls_remotes[0]["env"]) == non_cred_cfg
    assert "GIT_CONFIG_PARAMETERS" not in ls_remotes[0]["env"]
    for child in git_children:
        if child not in (submod_updates[0], ls_remotes[0]):
            assert not any(k.startswith("GIT_CONFIG_") for k in child["env"])

    infra = root / "third_party/keroack/infra"
    assert (infra / ".git").is_file()
    assert (root / ".git/modules/keroack/infra/shallow").is_file()
    assert (infra / ".agents/skills/sample/SKILL.md").read_text(encoding="utf-8") == "skill body\n"
    assert git(infra, "rev-parse", "HEAD").stdout.strip() == pin
    assert git(infra, "rev-list", "--count", "HEAD").stdout.strip() == "1"
    assert not (root / "deps/private/README.md").exists()

    # Non-canonical .gitmodules registrations and non-empty directories must refuse before update.
    for case in ("wrong-path", "wrong-url", "symlink-gitmodules", "non-empty-dir"):
        bad_root = tmp_path / f"bad-{case}"
        shutil.copytree(root, bad_root, symlinks=True)
        shutil.rmtree(bad_root / "third_party/keroack/infra")
        shutil.rmtree(bad_root / ".git/modules/keroack/infra")
        if case == "wrong-path":
            git(bad_root, "config", "-f", ".gitmodules", "submodule.keroack/infra.path", "vendor/i")
        elif case == "wrong-url":
            git(
                bad_root,
                "config",
                "-f",
                ".gitmodules",
                "submodule.keroack/infra.url",
                "https://github.com/other/infra.git",
            )
        elif case == "symlink-gitmodules":
            (bad_root / ".gitmodules-target").write_text(
                (bad_root / ".gitmodules").read_text(encoding="utf-8"), encoding="utf-8"
            )
            (bad_root / ".gitmodules").unlink()
            (bad_root / ".gitmodules").symlink_to(".gitmodules-target")
        else:
            (bad_root / "third_party/keroack/infra").mkdir(parents=True)
            (bad_root / "third_party/keroack/infra/stale.txt").write_text("x", encoding="utf-8")
        children_log.unlink()
        refused = subprocess.run(
            [real_bash, "-c", infra_step["run"]],
            cwd=bad_root,
            env=base_env,
            capture_output=True,
            text=True,
        )
        assert refused.returncode != 0, case
        if children_log.exists():
            bad_children = [
                json.loads(line)
                for line in children_log.read_text(encoding="utf-8").splitlines()
                if line
            ]
            assert not any("submodule" in c["argv"] for c in bad_children), case


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("defect", "fragment"),
    [
        ("insteadOf-host", "unexpected effective acquisition URL"),
        ("insteadOf-repo", "unexpected effective acquisition URL"),
        ("insteadOf-masked-by-count", "unexpected effective acquisition URL"),
        ("insteadOf-masked-by-parameters", "unexpected effective acquisition URL"),
        ("configured-url", "unexpected configured URL"),
        ("retained-store-remote", "unexpected retained Infra store remote"),
        ("store-insteadOf-masked-by-count", "unexpected retained Infra store remote"),
    ],
)
def test_acquisition_refuses_rewritten_url_or_foreign_retained_store_before_token_auth(
    tmp_path: Path, defect: str, fragment: str
) -> None:
    """R118-04 & R119-01: Before invoking authenticated acquisition, refuse any effective insteadOf
    URL rewrite (even when masked by inherited GIT_CONFIG_* or GIT_CONFIG_PARAMETERS), configured
    submodule URL override, or foreign retained store remote without calling git submodule update or
    leaking the token."""
    upstream = tmp_path / "remote-src"
    initialize_repository(upstream, {"version.txt": "v0.1.0\n"})
    pin = git(upstream, "rev-parse", "HEAD").stdout.strip()

    root = tmp_path / "consumer"
    initialize_repository(root, {"version.txt": "v0.1.0\n"})
    git(
        root,
        "submodule",
        "add",
        "-q",
        "--name",
        "keroack/infra",
        "--",
        str(upstream),
        "third_party/keroack/infra",
    )
    git(
        root,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    git(root, "commit", "-qam", "consumer with pinned infra")
    git(root, "submodule", "deinit", "-q", "--force", "third_party/keroack/infra")
    shutil.rmtree(root / ".git/modules")

    extra_env: dict[str, str] = {}
    if defect == "insteadOf-host":
        git(root, "config", "url.https://evil.invalid/.insteadOf", "https://github.com/")
    elif defect == "insteadOf-repo":
        git(
            root,
            "config",
            "url.https://evil.invalid/fork.git.insteadOf",
            "https://github.com/keroack/infra.git",
        )
    elif defect == "insteadOf-masked-by-count":
        git(root, "config", "url.https://evil.invalid/.insteadOf", "https://github.com/")
        extra_env = {
            "GIT_CONFIG_COUNT": "1",
            "GIT_CONFIG_KEY_0": "url.https://github.com/keroack/.insteadOf",
            "GIT_CONFIG_VALUE_0": "https://github.com/keroack/",
        }
    elif defect == "insteadOf-masked-by-parameters":
        git(root, "config", "url.https://evil.invalid/.insteadOf", "https://github.com/")
        extra_env = {
            "GIT_CONFIG_PARAMETERS": (
                "'url.https://github.com/keroack/.insteadOf=https://github.com/keroack/'"
            )
        }
    elif defect == "configured-url":
        git(root, "config", "submodule.keroack/infra.url", "https://evil.invalid/fork.git")
    elif defect == "store-insteadOf-masked-by-count":
        store = root / ".git/modules/keroack/infra"
        run(["git", "init", "-q", "--bare", str(store)], cwd=tmp_path)
        git(
            root,
            "--git-dir",
            str(store),
            "remote",
            "add",
            "origin",
            "https://github.com/keroack/infra.git",
        )
        git(
            root,
            "--git-dir",
            str(store),
            "config",
            "url.https://evil.invalid/.insteadOf",
            "https://github.com/",
        )
        extra_env = {
            "GIT_CONFIG_COUNT": "1",
            "GIT_CONFIG_KEY_0": "url.https://github.com/keroack/.insteadOf",
            "GIT_CONFIG_VALUE_0": "https://github.com/keroack/",
        }
    else:
        store = root / ".git/modules/keroack/infra"
        run(["git", "init", "-q", "--bare", str(store)], cwd=tmp_path)
        git(root, "--git-dir", str(store), "remote", "add", "origin", "https://evil.invalid/f.git")

    rendered = _rendered_stub(pin)
    infra_step = next(
        step
        for step in rendered["jobs"]["plan"]["steps"]
        if step["name"] == "Check out the pinned Infra at its gitlink"
    )
    real_git = shutil.which("git")
    assert real_git is not None
    submod_log = tmp_path / "submod-invocations.log"
    fake_bin = tmp_path / "git-bin"
    fake_bin.mkdir()
    make_executable(
        fake_bin / "git",
        f"""#!{sys.executable}
import os, sys
if "submodule" in sys.argv[1:]:
    with open({str(submod_log)!r}, "a", encoding="utf-8") as fh:
        fh.write(" ".join(sys.argv[1:]) + "\\n")
    sys.exit(99)
os.execv({real_git!r}, [{real_git!r}, *sys.argv[1:]])
""",
    )
    result = subprocess.run(
        ["bash", "-c", infra_step["run"]],
        cwd=root,
        env={
            "PATH": f"{fake_bin}{os.pathsep}{os.environ['PATH']}",
            "HOME": os.environ["HOME"],
            "INFRA_COMMIT": pin,
            **extra_env,
        },
        capture_output=True,
        text=True,
    )
    assert result.returncode != 0
    assert fragment in result.stderr
    assert not submod_log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize("act", [False, True])
def test_a_lane_under_act_keeps_its_python_environment_in_its_runner_temp(
    tmp_path: Path, act: bool
) -> None:
    """Under act a lane's project environment lies in its job's own RUNNER_TEMP, which a host job
    shares with no other clone's; a hosted lane keeps uv's own."""
    root, environment, _ = checks_fixture(tmp_path, "dart-tui", "linux")
    result = run_lane_action(root, environment, "quality", act=act)
    assert result.returncode == 0, result.stdout + result.stderr
    variables = github_file(root.parent / "github.env")
    want = f"{root.parent}/keroack-uv-project" if act else None
    assert variables.get("UV_PROJECT_ENVIRONMENT") == want


@pytest.mark.heavy
@pytest.mark.parametrize("committed", [False, True])
def test_a_lane_runs_at_the_pin_its_index_records(tmp_path: Path, committed: bool) -> None:
    """The pin is the gitlink the index records, as a new project's or a moved pin's is before
    its commit."""
    root, environment, log = checks_fixture(tmp_path, "dart-tui", "linux")
    infra = root / "third_party/keroack/infra"
    git(infra, "commit", "--allow-empty", "-qm", "a moved pin")
    git(root, "add", "third_party/keroack/infra")
    if committed:
        git(root, "commit", "-qm", "move the pin")
    result = run_lane_action(root, environment, "quality", act=True)
    assert result.returncode == 0, result.stdout + result.stderr
    assert log.exists()


@pytest.mark.heavy
def test_a_lane_runs_in_the_checkout_it_is_given_beside_the_workspace(tmp_path: Path) -> None:
    """A job that makes its project beside its workspace, as Infra's template jobs do, gives the
    lane action that checkout, where every step runs."""
    root, environment, log = checks_fixture(tmp_path, "dart-tui", "linux")
    workspace = tmp_path / "workspace"
    workspace.mkdir()
    result = run_lane_action(root, environment, "quality", act=True, workspace=workspace)
    assert result.returncode == 0, result.stdout + result.stderr
    assert log.read_text(encoding="utf-8").splitlines()[:2] == [
        "uv\tsync\t--locked",
        "dart\tpub\tget\t--enforce-lockfile",
    ]
    assert not list(workspace.iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize("own", [False, True])
def test_lane_action_checks_out_only_a_consumers_submodules_at_their_pins(
    tmp_path: Path, own: bool
) -> None:
    """Git's own `submodule update --init --recursive` checks a consumer's submodules out at
    their gitlinks, as act's copy of a checkout may hold them uninitialized; Infra's own checkout
    is its own pin."""
    root, environment, _ = checks_fixture(tmp_path, "dart-tui", "linux")
    dependency = tmp_path / "dependency"
    initialize_repository(dependency, {"README.md": "dependency\n"})
    git(root, "submodule", "add", "-q", str(dependency), "deps/dependency")
    git(root, "commit", "-qm", "dependency")
    git(root, "submodule", "deinit", "-q", "--force", "deps/dependency")
    infra = root / "third_party/keroack/infra"
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Synchronize pinned submodules")],
        cwd=infra if own else root,
        env={**environment, "INFRA_CHECKOUT": str(infra)},
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    assert (root / "deps/dependency/README.md").is_file() != own


@pytest.mark.heavy
@pytest.mark.parametrize("which", ["lane", "host-lane"])
@pytest.mark.parametrize(
    ("plan", "lane", "planned", "success"),
    [
        ("success", "success", "[{}]", True),
        ("failure", "skipped", "", False),
        ("success", "failure", "[{}]", False),
        ("success", "skipped", "[{}]", False),
        ("success", "cancelled", "[{}]", False),
        ("success", "skipped", "[]", True),
        ("success", "success", "[]", True),
        ("success", "failure", "[]", False),
        ("success", "cancelled", "[]", False),
        ("failure", "success", "[]", False),
        ("cancelled", "success", "[{}]", False),
        ("skipped", "success", "[]", False),
    ],
)
def test_aggregate_enforces_every_planned_lane(
    tmp_path: Path, which: str, plan: str, lane: str, planned: str, success: bool
) -> None:
    """A trigger may select no lane of a job, the container lanes' or the self-hosted ones',
    which skips that job; a lane job skipped otherwise fails the checks."""
    job = stub_job("quality")
    assert job["name"] == "Project checks${{ vars.KEROACK_RUN }}"
    assert job["needs"] == ["plan", "lane", "host-lane"]
    assert job["if"] == "always()"
    assert stub_job("lane")["if"] == "needs.plan.outputs.lanes != '[]'"
    assert stub_job("host-lane")["if"] == "needs.plan.outputs.host-lanes != '[]'"
    step = job["steps"][0]
    assert step["env"] == {
        "PLAN": "${{ needs.plan.result }}",
        "LANES": "${{ needs.lane.result }}",
        "PLANNED_EMPTY": "${{ needs.plan.outputs.lanes == '[]' }}",
        "HOSTS": "${{ needs.host-lane.result }}",
        "HOSTED_EMPTY": "${{ needs.plan.outputs.host-lanes == '[]' }}",
    }
    script = tmp_path / "aggregate.sh"
    script.write_text("#!/bin/bash\nset -euo pipefail\n" + step["run"], encoding="utf-8")
    result_name, planned_name = {
        "lane": ("LANES", "PLANNED_EMPTY"),
        "host-lane": ("HOSTS", "HOSTED_EMPTY"),
    }[which]
    environment = {"PLAN": plan, "LANES": "success", "PLANNED_EMPTY": "false", "HOSTS": "success"}
    environment |= {
        "HOSTED_EMPTY": "false",
        result_name: lane,
        planned_name: str(planned == "[]").lower(),
    }
    result = bash(script, cwd=tmp_path, env=environment, check=False)
    assert (result.returncode == 0) is success


@pytest.mark.heavy
def test_plan_action_exports_self_hosted_lanes_for_a_job_of_their_own(tmp_path: Path) -> None:
    """act resolves a job's runs-on once for all its matrix children, so the lanes placed on
    this host run in a job of their own, apart from the container lanes."""
    root, environment, _ = checks_fixture(tmp_path, "python-workspace", None, modes=("host",))
    (root / "tests").mkdir(exist_ok=True)
    (root / "tests/test_host.py").write_text(
        "import pytest\n\n\n@pytest.mark.host\ndef test_host():\n    pass\n", encoding="utf-8"
    )
    git(root, "add", "-A")
    git(root, "commit", "-qm", "a host test")
    values, _ = run_plan_action(
        root, {**environment, "KEROACK_TRIGGER": "landing"}, tmp_path / "output", act=True
    )
    assert {lane.get("job") for lane in json.loads(values["lanes"])} == {"lane"}
    hosted = json.loads(values["host-lanes"])
    assert [(lane["id"], lane["job"]) for lane in hosted] == [("test-python-host", "host-lane")]


@pytest.mark.heavy
def test_plan_action_exports_the_lanes_and_names_those_another_host_runs(tmp_path: Path) -> None:
    root, environment, _ = checks_fixture(
        tmp_path, "flutter-app", "ios windows", modes=("contract", "heavy", "host", "e2e")
    )
    values, summary = run_plan_action(root, environment, tmp_path / "output", act=True)
    action = yaml.safe_load(
        (root / "third_party/keroack/infra/.github/actions/plan/action.yaml").read_text()
    )
    assert action["runs"]["steps"] == [
        {
            "name": "Plan the project's lanes",
            "id": "plan",
            "shell": "bash",
            "env": {"ACTION_REF": "${{ github.action_ref }}"},
            "run": 'bash "$GITHUB_ACTION_PATH/plan.sh"',
        }
    ]
    assert {name: output["value"] for name, output in action["outputs"].items()} == {
        name: "${{ steps.plan.outputs." + name + " }}" for name in values
    }
    assert values.keys() == {"lanes", "host-lanes", "max-parallel"}
    # A Flutter project declares no modes, so it plans every candidate mode lane its toolchain
    # defines.
    hosted_lanes = json.loads(values["host-lanes"])
    assert [(lane["id"], lane["job"]) for lane in hosted_lanes] == [
        ("test-flutter-host", "host-lane")
    ]
    job = stub_job("plan")
    assert job["outputs"] == {name: output["value"] for name, output in action["outputs"].items()}
    plan_step = next(step for step in job["steps"] if step.get("id") == "plan")
    assert plan_step["uses"] == "keroack/infra/.github/actions/plan@__INFRA_COMMIT__"
    strategy = stub_job("lane")["strategy"]
    assert strategy["matrix"] == {"include": "${{ fromJSON(needs.plan.outputs.lanes) }}"}
    hosted = stub_job("host-lane")["strategy"]
    assert hosted["matrix"] == {"include": "${{ fromJSON(needs.plan.outputs.host-lanes) }}"}
    assert strategy["max-parallel"] == "${{ fromJSON(needs.plan.outputs.max-parallel) }}"
    lanes = json.loads(values["lanes"])
    assert [lane["id"] for lane in lanes] == [
        "quality-flutter",
        "quality",
        "test-flutter-contract",
        "test-flutter-heavy",
        "test-flutter-e2e",
    ]
    # Every lane of a project runs its sync, uv's first.
    assert next(lane for lane in lanes if lane["id"] == "quality")["capabilities"] == [
        "bash",
        "flutter",
        "git",
        "jq",
        "node",
        "pwsh",
        "python",
        "uv",
    ]
    assert values["max-parallel"] == "1"
    assert summary == (
        "Lanes at candidate: quality-flutter, quality, test-flutter-contract, "
        "test-flutter-heavy, test-flutter-host, test-flutter-e2e;"
        " another host runs: build-ios, build-windows\n"
    )


MODED_TESTS = "import pytest\n" + "".join(
    f"\n\n@pytest.mark.{mode}\ndef test_{mode}():\n    pass\n"
    for mode in ("contract", "heavy", "e2e", "billable", "quarantine")
)
CANDIDATE = [
    "quality-python",
    "quality",
    "test-python-contract",
    "test-python-heavy",
    "test-python-e2e",
]


def moded_fixture(tmp_path: Path) -> tuple[Path, dict[str, str], Path]:
    """A Python project whose tests hold every mode's, so the plan has every mode's lane."""
    root, environment, log = checks_fixture(
        tmp_path,
        "python-workspace",
        None,
        modes=("contract", "heavy", "e2e", "billable", "quarantine"),
    )
    (root / "tests").mkdir()
    (root / "tests/test_modes.py").write_text(MODED_TESTS, encoding="utf-8")
    git(root, "add", "tests/test_modes.py")
    return root, environment, log


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("event", "ref", "trigger", "billable", "selected", "lanes"),
    [
        ("workflow_dispatch", "refs/heads/main", "", "", "candidate", CANDIDATE),
        ("pull_request", "refs/pull/1/merge", "", "", "candidate", CANDIDATE),
        ("push", "refs/heads/feature", "", "", "candidate", CANDIDATE),
        ("push", "refs/heads/main", "", "", "landing", CANDIDATE),
        ("push", "refs/tags/v1.0.0", "", "", "release", CANDIDATE),
        ("push", "refs/heads/main", "candidate", "", "candidate", CANDIDATE),
        ("workflow_dispatch", "", "weekly", "", "weekly", CANDIDATE),
        ("workflow_dispatch", "", "", "1", "candidate", [*CANDIDATE, "test-python-billable"]),
        ("workflow_dispatch", "", "", "true", "candidate", CANDIDATE),
    ],
)
def test_plan_action_runs_the_lanes_the_runs_trigger_selects(
    tmp_path: Path,
    event: str,
    ref: str,
    trigger: str,
    billable: str,
    selected: str,
    lanes: list[str],
) -> None:
    """A push to main lands, a tag releases and any other run is a candidate, unless the caller
    names the trigger; the user's grant adds the billable lanes to any run."""
    root, environment, _ = moded_fixture(tmp_path)
    values, summary = run_plan_action(
        root,
        {
            **environment,
            "GITHUB_EVENT_NAME": event,
            "GITHUB_REF": ref,
            "KEROACK_TRIGGER": trigger,
            "KEROACK_BILLABLE_TESTS": billable,
        },
        tmp_path / "output",
        act=True,
    )
    assert [lane["id"] for lane in json.loads(values["lanes"])] == lanes
    assert summary.startswith(f"Lanes at {selected}: {', '.join(lanes)}; ")


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("name", "value"), [("KEROACK_TRIGGER", "weekly"), ("KEROACK_BILLABLE_TESTS", "1")]
)
def test_a_fixture_plans_with_none_of_its_own_runs_trigger_or_grant(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, name: str, value: str
) -> None:
    """These tests run in a lane with its own trigger and grant: a batch's planned its lanes for
    the fixtures, and five tests failed in every batch of Infra (2026-10-22)."""
    monkeypatch.setenv(name, value)
    root, environment, _ = moded_fixture(tmp_path)
    values, _ = run_plan_action(root, environment, tmp_path / "output", act=True)
    assert [lane["id"] for lane in json.loads(values["lanes"])] == CANDIDATE


def add_dart_billable_component(root: Path) -> None:
    """A Dart component at client/ whose one test is billable: a toolchain whose tests keep no
    budget."""
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text() + '\n[components.client]\npath = "client"\nmodes = ["billable"]\n',
        encoding="utf-8",
    )
    files = {
        "client/pubspec.yaml": "name: client\n",
        "client/pubspec.lock": "packages: {}\n",
        "client/test/client_test.dart": (
            "import 'package:test/test.dart';\n\n"
            "void main() {\n  test('calls the metered API', () {}, tags: 'billable');\n}\n"
        ),
    }
    for relative, text in files.items():
        (root / relative).parent.mkdir(parents=True, exist_ok=True)
        (root / relative).write_text(text, encoding="utf-8")
    git(root, "add", ".keroack/project.toml", *files)


@pytest.mark.heavy
@pytest.mark.parametrize("budget", ["", "0.25"])
def test_a_release_run_leaves_out_every_billable_lane_without_the_grant(
    tmp_path: Path, budget: str
) -> None:
    """Billable lanes run only with the user's grant: a release run without it, whatever budget
    its caller gives, runs none, and the summary names them."""
    root, environment, _ = moded_fixture(tmp_path)
    add_dart_billable_component(root)
    values, summary = run_plan_action(
        root,
        {**environment, "KEROACK_TRIGGER": "release", "KEROACK_BILLABLE_BUDGET_USD": budget},
        tmp_path / "output",
        act=True,
    )
    lanes = {lane["id"]: lane for lane in json.loads(values["lanes"])}
    assert "test-python-billable" not in lanes
    assert "test-client-billable" not in lanes
    assert summary.rstrip().endswith(
        "; only the grant runs: test-python-billable, test-client-billable"
    )


@pytest.mark.heavy
def test_the_users_grant_runs_every_billable_lane(tmp_path: Path) -> None:
    root, environment, _ = moded_fixture(tmp_path)
    add_dart_billable_component(root)
    values, _ = run_plan_action(
        root,
        {**environment, "KEROACK_TRIGGER": "release", "KEROACK_BILLABLE_TESTS": "1"},
        tmp_path / "output",
        act=True,
    )
    lanes = {lane["id"]: lane for lane in json.loads(values["lanes"])}
    assert "KEROACK_BILLABLE_BUDGET_USD" not in lanes["test-python-billable"].get("env", {})
    assert "test-client-billable" in lanes


@pytest.mark.heavy
def test_plan_action_runs_a_named_lane_alone_whatever_the_trigger(tmp_path: Path) -> None:
    root, environment, _ = moded_fixture(tmp_path)
    values, _ = run_plan_action(
        root, {**environment, "KEROACK_LANE": "test-python-e2e"}, tmp_path / "output", act=True
    )
    assert [lane["id"] for lane in json.loads(values["lanes"])] == ["test-python-e2e"]


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("variable", "value", "error"),
    [
        ("KEROACK_TRIGGER", "nightly", "error: unknown trigger: nightly"),
        ("KEROACK_LANE", "quality-soak", "error: no lane quality-soak is planned here"),
    ],
)
def test_plan_action_refuses_an_unknown_trigger_or_lane(
    tmp_path: Path, variable: str, value: str, error: str
) -> None:
    root, environment, _ = moded_fixture(tmp_path)
    output = tmp_path / "output"
    result = run_action(
        root,
        {**environment, variable: value, "GITHUB_OUTPUT": str(output)},
        "plan",
        "plan.sh",
        act=True,
    )
    assert result.returncode == 1
    assert error in result.stderr
    assert not output.exists()


@pytest.mark.heavy
def test_plan_action_selects_execution_and_defers_estate_unsupported_lanes(tmp_path: Path) -> None:
    root, environment, _ = checks_fixture(
        tmp_path,
        "python-workspace",
        None,
        modes=("contract", "heavy", "host", "e2e", "billable", "quarantine"),
    )
    (root / "tests").mkdir()
    (root / "tests/test_modes.py").write_text(
        MODED_TESTS
        + "\n\n@pytest.mark.host\ndef test_host():\n    pass\n"
        + "\n@pytest.mark.billable\n@pytest.mark.quarantine\ndef test_q():\n    pass\n",
        encoding="utf-8",
    )
    git(root, "add", "tests/test_modes.py")

    estate_values, estate_summary = run_plan_action(
        root,
        {**environment, "KEROACK_EXECUTION": "estate", "KEROACK_BILLABLE_TESTS": "1"},
        tmp_path / "estate.out",
        act=False,
    )
    estate_lanes = {lane["id"]: lane for lane in json.loads(estate_values["lanes"])}
    assert json.loads(estate_values["host-lanes"]) == []
    assert estate_values["max-parallel"] == "1"
    assert set(estate_lanes) == {
        "quality-python",
        "quality",
        "test-python-contract",
        "test-python-heavy",
    }
    assert estate_lanes["quality-python"]["confine"]["read_only"] is True
    assert "offline" not in estate_lanes["quality-python"]["confine"]
    assert (
        "; another host runs: test-python-host, test-python-e2e, "
        "test-python-billable, test-python-quarantine"
    ) in estate_summary

    act_values, act_summary = run_plan_action(
        root, {**environment, "KEROACK_EXECUTION": "estate"}, tmp_path / "act.out", act=True
    )
    act_lanes = {lane["id"] for lane in json.loads(act_values["lanes"])}
    assert "test-python-e2e" in act_lanes
    assert [lane["id"] for lane in json.loads(act_values["host-lanes"])] == ["test-python-host"]
    assert "; another host runs: none" in act_summary

    hosted_values, _ = run_plan_action(
        root, {**environment, "KEROACK_EXECUTION": ""}, tmp_path / "hosted.out", act=False
    )
    hosted_lanes = {lane["id"]: lane for lane in json.loads(hosted_values["lanes"])}
    assert int(hosted_values["max-parallel"]) > 1
    assert "test-python-e2e" in hosted_lanes
    assert hosted_lanes["quality-python"]["confine"]["offline"] is True

    alone_values, _ = run_plan_action(
        root,
        {**environment, "KEROACK_EXECUTION": "estate", "KEROACK_LANE": "test-python-contract"},
        tmp_path / "alone.out",
        act=False,
    )
    assert [lane["id"] for lane in json.loads(alone_values["lanes"])] == ["test-python-contract"]

    for deferred_lane in ("test-python-e2e", "test-python-billable", "test-python-quarantine"):
        refused_lane = run_action(
            root,
            {
                **environment,
                "KEROACK_EXECUTION": "estate",
                "KEROACK_BILLABLE_TESTS": "1",
                "KEROACK_LANE": deferred_lane,
                "GITHUB_OUTPUT": str(tmp_path / f"refused_{deferred_lane}.out"),
            },
            "plan",
            "plan.sh",
            act=False,
        )
        assert refused_lane.returncode != 0
        assert f"no lane {deferred_lane} is planned here" in refused_lane.stderr

    # Overlapping e2e + quarantine/billable cannot run under estate via single-lane dispatch.
    sentinel = root / "overlap-e2e-ran"
    (root / "tests/test_modes.py").write_text(
        MODED_TESTS
        + "\nfrom pathlib import Path\n@pytest.mark.e2e\n@pytest.mark.quarantine\n"
        + f"def test_q_e2e():\n    Path({str(sentinel)!r}).touch()\n"
        + "@pytest.mark.e2e\n@pytest.mark.billable\n"
        + f"def test_b_e2e():\n    Path({str(sentinel)!r}).touch()\n",
        encoding="utf-8",
    )
    git(root, "commit", "-qam", "overlapping e2e in quarantine and billable")
    for deferred_lane in ("test-python-quarantine", "test-python-billable"):
        dispatched = run_action(
            root,
            {
                **environment,
                "KEROACK_EXECUTION": "estate",
                "KEROACK_BILLABLE_TESTS": "1",
                "KEROACK_LANE": deferred_lane,
                "GITHUB_OUTPUT": str(tmp_path / f"dispatch_{deferred_lane}.out"),
            },
            "plan",
            "plan.sh",
            act=False,
        )
        assert dispatched.returncode != 0
        assert f"no lane {deferred_lane} is planned here" in dispatched.stderr
    assert not sentinel.exists()

    refused_exec = run_action(
        root,
        {
            **environment,
            "KEROACK_EXECUTION": "cloud",
            "GITHUB_OUTPUT": str(tmp_path / "refused_exec.out"),
        },
        "plan",
        "plan.sh",
        act=False,
    )
    assert refused_exec.returncode != 0
    assert not (tmp_path / "refused_exec.out").exists()
    for name in ("act", "estate", "host", "hosted"):
        assert name in refused_exec.stderr


@pytest.mark.heavy
def test_plan_action_defers_node_tests_under_estate_and_keeps_hosted_and_act(
    tmp_path: Path,
) -> None:
    root, environment, _ = checks_fixture(tmp_path, "python-workspace", None)
    (root / "ui").mkdir()
    (root / "ui/package.json").write_text('{"name":"ui"}\n', encoding="utf-8")
    (root / "ui/package-lock.json").write_text(
        '{"name":"ui","lockfileVersion":3}\n', encoding="utf-8"
    )
    (root / "ui/a.test.js").write_text("test('ok', () => {});\n", encoding="utf-8")
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text(encoding="utf-8") + '\n[components.ui]\npath = "ui"\n', encoding="utf-8"
    )
    git(root, "add", "ui", ".keroack/project.toml")
    git(root, "commit", "-qm", "add ui node component")

    estate_values, estate_summary = run_plan_action(
        root, {**environment, "KEROACK_EXECUTION": "estate"}, tmp_path / "estate.out", act=False
    )
    assert "quality-ui" not in {lane["id"] for lane in json.loads(estate_values["lanes"])}
    assert "; another host runs: quality-ui" in estate_summary
    refused = run_action(
        root,
        {
            **environment,
            "KEROACK_EXECUTION": "estate",
            "KEROACK_LANE": "quality-ui",
            "GITHUB_OUTPUT": str(tmp_path / "refused.out"),
        },
        "plan",
        "plan.sh",
        act=False,
    )
    assert refused.returncode != 0
    assert "no lane quality-ui is planned here" in refused.stderr

    for extra_env, act_flag in (
        ({"KEROACK_EXECUTION": ""}, False),
        ({"KEROACK_EXECUTION": "estate"}, True),
    ):
        kept_values, _ = run_plan_action(
            root, {**environment, **extra_env}, tmp_path / f"kept_{act_flag}.out", act=act_flag
        )
        assert "quality-ui" in {lane["id"] for lane in json.loads(kept_values["lanes"])}


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("key", "marker"),
    [
        ("components", 'components = "checkout"\n[project]\nschema = 1\nname = "demo"\n'),
        ("project.tools", '[project]\nschema = 1\nname = "demo"\ntools = "kubectl"\n'),
        (
            "components.app.tools",
            '[project]\nschema = 1\nname = "demo"\n'
            '[components.app]\npath = "app"\ntools = "kubectl"\n',
        ),
    ],
    ids=["components", "project-tools", "component-tools"],
)
def test_project_plan_refuses_non_table_marker_fields(
    tmp_path: Path, key: str, marker: str
) -> None:
    root = tmp_path / "consumer"
    initialize_repository(
        root,
        {".keroack/project.toml": marker, "go.mod": "module demo\n", "app/go.mod": "module app\n"},
    )
    result = run([HOST_ENGINE, "project", "plan", "--root", root], cwd=root, check=False)
    assert result.returncode != 0, f"project plan exited 0 with scalar {key}"
    assert f"{key} must be a table, got String" in result.stderr


@pytest.mark.heavy
def test_plan_action_emits_supported_work_and_deferrals_when_all_tests_defer_under_estate(
    tmp_path: Path,
) -> None:
    root, environment, _ = checks_fixture(tmp_path, "go-module", None, modes=("host",))
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text() + '\n[project.tools]\nlight = "docker"\n', encoding="utf-8"
    )
    (root / "demo_test.go").write_text(
        'package demo\nimport "testing"\nfunc TestOk(t *testing.T) {}\n', encoding="utf-8"
    )
    git(root, "add", ".keroack/project.toml", "demo_test.go")

    values, summary = run_plan_action(
        root, {**environment, "KEROACK_EXECUTION": "estate"}, tmp_path / "estate.out", act=False
    )
    assert [lane["id"] for lane in json.loads(values["lanes"])] == ["quality"]
    assert json.loads(values["host-lanes"]) == []
    assert "Lanes at candidate: quality; another host runs: quality-go, test-go-host" in summary


def test_outside_the_run_strips_keroack_execution() -> None:
    assert outside_the_run({"KEROACK_EXECUTION": "estate", "KEEP": "1"}) == {"KEEP": "1"}


HEAVY_TEST = "import pytest\n\n\n@pytest.mark.heavy\ndef test_heavy():\n    pass\n"


def component_fixture(tmp_path: Path) -> tuple[Path, dict[str, str], Path]:
    """A Python project with a Python component at sub/, both holding a heavy test, and a
    commit that changes the component alone."""
    root, environment, log = checks_fixture(
        tmp_path, "python-workspace", None, modes=("contract", "heavy")
    )
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text()
        + '\n[components.sub]\npath = "sub"\n'
        + 'modes = ["contract", "heavy"]\n',
        encoding="utf-8",
    )
    for tests in (root / "tests", root / "sub/tests"):
        tests.mkdir(parents=True)
        (tests / "test_heavy.py").write_text(HEAVY_TEST, encoding="utf-8")
    for manifest in ("pyproject.toml", "uv.lock"):
        (root / "sub" / manifest).write_text("", encoding="utf-8")
    (root / "sub/pytest.ini").write_text("[pytest]\n", encoding="utf-8")
    git(root, "add", "-A")
    git(root, "commit", "-qm", "parts")
    (root / "sub/tests/test_light.py").write_text("def test_light():\n    pass\n", encoding="utf-8")
    git(root, "add", "-A")
    git(root, "commit", "-qm", "the component's change")
    return root, environment, log


@pytest.mark.heavy
@pytest.mark.parametrize("base", ["HEAD~1", "", "no-such-ref"])
def test_a_landing_plan_keeps_every_lane_its_map_records_whatever_its_base(
    tmp_path: Path, base: str
) -> None:
    """A landing, as a candidate (dec5949e), keeps every lane whose tests its map records, which
    the map selects whatever its base reaches; a lane with checks of its own always runs, and a
    base Git cannot read selects everything. A lane recording no map that the change does not
    reach is the engine's TestARunFromABaseRunsAPartsTestLanesWhereTheChangeReachesIt's."""
    root, environment, _ = component_fixture(tmp_path)
    values, _ = run_plan_action(
        root,
        {**environment, "KEROACK_TRIGGER": "landing", "KEROACK_BASE": base},
        tmp_path / "output",
        act=True,
    )
    assert [lane["id"] for lane in json.loads(values["lanes"])] == [
        "quality-python",
        "quality",
        "quality-sub",
        "test-python-contract",
        "test-sub-contract",
        "test-python-heavy",
        "test-sub-heavy",
    ]


_SELECTED_PROJECT = {
    "src/a.py": "A = 1\n",
    "src/b.py": "B = 1\n",
    "tests/test_a.py": "def test_a():\n    pass\n",
    "tests/test_b.py": "def test_b():\n    pass\n",
}
_LIGHT_TESTS = ["uv", "run", "--offline", "--no-sync", "pytest", "-p", "no:cacheprovider"]
_CONTRACT_TESTS = [
    *_LIGHT_TESTS,
    "-m",
    "((contract and not billable) or cassette)"
    " and not heavy and not host and not e2e and not quarantine",
]


def selection_fixture(
    tmp_path: Path, files: dict[str, str] = _SELECTED_PROJECT
) -> tuple[Path, dict[str, str], Path]:
    """A Python project with an id and files, committed, whose impact maps a test keeps in a
    family of its own."""
    root, environment, log = checks_fixture(tmp_path, "python-workspace", None)
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text(encoding="utf-8").replace("name = ", 'id = "example"\nname = ', 1),
        encoding="utf-8",
    )
    for name, text in files.items():
        (root / name).parent.mkdir(parents=True, exist_ok=True)
        (root / name).write_text(text, encoding="utf-8")
    git(root, "add", "-A")
    git(root, "commit", "-qm", "the project")
    environment["KEROACK_CACHE_IMPACT_PATH"] = str(tmp_path / "impact")
    environment["KEROACK_IMPACT_MAP"] = ""
    return root, environment, log


def record_map(root: Path, environment: dict[str, str]) -> str:
    """Writes the map of HEAD's tree into the family, as a full recording would have, covering
    every mode a candidate runs: test_a.py's three light tests read src/a.py, test_b.py's two
    src/b.py. Returns the tree."""
    tree = git(root, "rev-parse", "HEAD^{tree}").stdout.strip()
    units = {"tests/test_a.py": {"light": 3}, "tests/test_b.py": {"light": 2}}
    impact = {
        "schema": 2,
        "recorder": 4,
        "project": "example",
        "tree": tree,
        "built": "2026-10-26T00:00:00Z",
        "from": None,
        "full": "2026-10-26T00:00:00Z",
        "modes": ["light", "contract", "heavy", "host", "e2e"],
        "parts": {"": {"path": ".", "units": units}},
        "paths": ["src/a.py", "src/b.py", "tests/test_a.py", "tests/test_b.py"],
        "edges": [[], [], [0], [1]],
    }
    file = Path(environment["KEROACK_CACHE_IMPACT_PATH"]) / "example" / tree / "map-2.json"
    file.parent.mkdir(parents=True)
    file.write_text(json.dumps(impact), encoding="utf-8")
    return tree


def printed(stderr: str, what: str) -> list[dict[str, Any]]:
    """Each `<what> {json}` line a lane printed, read."""
    prefix = f"{what} "
    return [
        json.loads(line[len(prefix) :]) for line in stderr.splitlines() if line.startswith(prefix)
    ]


def pytest_runs(log: Path) -> list[list[str]]:
    """The arguments of each pytest run the fake uv logged."""
    if not log.exists():
        return []
    lines = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]
    return [line for line in lines if "pytest" in line]


def hook_runs(log: Path) -> list[list[str]]:
    """The arguments after `pre-commit run` of each run the fake uv logged."""
    lines = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]
    return [
        line[5:] for line in lines if line[:5] == ["uv", "run", "--locked", "pre-commit", "run"]
    ]


@pytest.mark.heavy
def test_a_candidate_lane_runs_the_hooks_on_what_its_change_touches(tmp_path: Path) -> None:
    """A candidate's or, as it selects as a candidate's (dec5949e), a landing's quality lane,
    given its base, runs pre-commit on the files from that base to HEAD; without a base, or at a
    stage that runs every test, every hook over every file."""
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    record_map(root, environment)
    (root / "src/b.py").write_text("B = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "b changes")
    log.unlink(missing_ok=True)
    for trigger in ("candidate", "landing"):
        log.unlink(missing_ok=True)
        result = run_lane_action(root, environment, "quality", act=True, trigger=trigger, base=base)
        assert result.returncode == 0, result.stdout + result.stderr
        assert hook_runs(log) == [
            ["--from-ref", base, "--to-ref", "HEAD", "--show-diff-on-failure"]
        ], trigger
    for trigger, since in (("candidate", ""), ("weekly", base)):
        log.unlink(missing_ok=True)
        result = run_lane_action(
            root, environment, "quality", act=True, trigger=trigger, base=since
        )
        assert result.returncode == 0, result.stdout + result.stderr
        assert hook_runs(log) == [["--all-files", "--show-diff-on-failure"]], trigger


@pytest.mark.heavy
def test_a_candidate_lane_runs_only_the_selected_test_files_and_reports_the_counts(
    tmp_path: Path,
) -> None:
    """A candidate's lane runs the test files whose files its change reaches by its base's map,
    and says, before its tests, how many of the map's tests it selected."""
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    tree = record_map(root, environment)
    (root / "src/b.py").write_text("B = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "b changes")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS, [*_LIGHT_TESTS, "tests/test_b.py"]]
    assert printed(result.stderr, "selection") == [
        {
            "scope": "mapped_tests",
            "selected": 2,
            "total": 5,
            "units": [1, 2],
            "why": "map",
            "map": tree[:12],
            "drift": 0,
            "uncounted": [],
            "new": [],
            "files": ["tests/test_b.py"],
        }
    ]
    assert result.stderr.index("selection {") < result.stderr.index("lane: uv run --offline")


@pytest.mark.heavy
def test_a_candidate_lane_without_a_map_runs_the_reached_parts_and_says_why(tmp_path: Path) -> None:
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    (root / "src/b.py").write_text("B = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "b changes")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS, _LIGHT_TESTS]
    assert printed(result.stderr, "selection") == [
        {
            "scope": "mapped_tests",
            "selected": None,
            "total": None,
            "units": None,
            "why": "no map",
            "map": None,
            "drift": None,
            "uncounted": [""],
            "new": [],
        }
    ]


@pytest.mark.heavy
def test_a_candidate_lane_reports_new_test_files_without_assuming_their_counts(
    tmp_path: Path,
) -> None:
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    tree = record_map(root, environment)
    (root / "tests/test_new.py").write_text("def test_new():\n    pass\n", encoding="utf-8")
    git(root, "add", "tests/test_new.py")
    git(root, "commit", "-qm", "a new test")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS, [*_LIGHT_TESTS, "tests/test_new.py"]]
    assert printed(result.stderr, "selection") == [
        {
            "scope": "mapped_tests",
            "selected": 0,
            "total": 5,
            "units": [0, 2],
            "why": "map",
            "map": tree[:12],
            "drift": 0,
            "uncounted": [],
            "new": ["tests/test_new.py"],
            "files": ["tests/test_new.py"],
        }
    ]


@pytest.mark.heavy
def test_a_lane_reports_mapped_drift_counts_while_an_uncounted_go_part_runs_whole(
    tmp_path: Path,
) -> None:
    extra_tests = {f"tests/test_{i:02}.py": "def test_extra():\n    pass\n" for i in range(41)}
    root, environment, log = selection_fixture(tmp_path, {**_SELECTED_PROJECT, **extra_tests})
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text(encoding="utf-8") + '\n[components.engine]\npath = "engine"\n',
        encoding="utf-8",
    )
    (root / "engine").mkdir()
    (root / "engine/go.mod").write_text("module example\n\ngo 1.27\n", encoding="utf-8")
    (root / "engine/engine.go").write_text("package engine\n", encoding="utf-8")
    git(root, "add", "-A")
    git(root, "commit", "-qm", "an unrecorded Go part")
    tree = record_map(root, environment)
    map_file = Path(environment["KEROACK_CACHE_IMPACT_PATH"]) / "example" / tree / "map-2.json"
    impact = json.loads(map_file.read_text(encoding="utf-8"))
    for index, name in enumerate(extra_tests):
        impact["parts"][""]["units"][name] = {"light": 4 if index < 11 else 3}
        impact["paths"].append(name)
        impact["edges"].append([])
    map_file.write_text(json.dumps(impact), encoding="utf-8")
    (root / "src/a.py").write_text("A = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "drift from the map")
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    (root / "engine/engine.go").write_text(
        "package engine\n\nconst changed = true\n", encoding="utf-8"
    )
    git(root, "commit", "-qam", "change the Go part")
    make_executable(
        tmp_path / "bin/go",
        '#!/bin/bash\nif [[ "$1" == env ]]; then printf "%s\\n" "$UV_CACHE_DIR"; exit; fi\n'
        '(IFS=$\'\\t\'; printf "go\\t%s\\n" "$*") >> "$CHECK_LOG"\n',
    )
    make_executable(tmp_path / "bin/golangci-lint", "#!/bin/bash\n")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS]
    engine = run_lane_action(root, environment, "quality-engine", act=True, base=base)
    assert engine.returncode == 0, engine.stderr
    assert (
        "go\ttest\t-count=1\t-short\t-skip\t^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)"
        "\t./...\t-json" in log.read_text(encoding="utf-8").splitlines()
    )
    (selection,) = printed(result.stderr, "selection")
    assert {key: selection[key] for key in ("selected", "total", "units", "map", "drift")} == {
        "selected": 0,
        "total": 139,
        "units": [0, 43],
        "map": tree[:12],
        "drift": 1,
    }
    # Each lane counts its own part: the engine's lane says the map counts none of its tests.
    assert selection["uncounted"] == []
    assert [each["uncounted"] for each in printed(engine.stderr, "selection")] == [["engine"]]


@pytest.mark.heavy
def test_a_part_with_no_selected_test_runs_no_test_lane(tmp_path: Path) -> None:
    """A change no recorded test reads syncs for native discovery alone, not a test lane."""
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    record_map(root, environment)
    (root / "README.md").write_text("Read by no test.\n", encoding="utf-8")
    git(root, "add", "README.md")
    git(root, "commit", "-qm", "a readme")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stderr
    assert "lane: uv run --offline" not in result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS]
    assert log.read_text(encoding="utf-8").splitlines().count("uv\tsync\t--locked") == 1
    (selection,) = printed(result.stderr, "selection")
    assert (selection["selected"], selection["files"]) == (0, [])


@pytest.mark.heavy
def test_a_light_lane_proves_modes_with_an_empty_selection(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    record_map(root, environment)
    (root / "README.md").write_text("Read by no test.\n", encoding="utf-8")
    git(root, "add", "README.md")
    git(root, "commit", "-qm", "a readme")
    module = sys.modules[run_lane_action.__module__]
    original = module.planned_lanes

    def with_proof(root: Path, environment: dict[str, str], **kwargs: Any) -> Any:
        entries, result = original(root, environment, **kwargs)
        for entry in entries:
            if entry["id"] == "quality-python":
                entry["mode_check"] = "printf '%s\\n' proof-tail >&2; exit 79"
        return entries, result

    monkeypatch.setattr(module, "planned_lanes", with_proof)
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 79, result.stderr
    assert "proof-tail" in result.stderr, result.stderr
    assert not (root / ".cache/lanes/quality-python.json").exists()
    assert pytest_runs(log) == [_LIGHT_TESTS]  # collection alone
    (selection,) = printed(result.stderr, "selection")
    assert (selection["selected"], selection["files"]) == (0, [])


@pytest.mark.heavy
def test_a_candidate_lane_says_what_moving_the_infra_pin_reaches(tmp_path: Path) -> None:
    """A pin move whose Infra diff touches only Infra's docs runs no test lane, and its selection
    names the reach and the Infra path that decided it."""
    root, environment, log = selection_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    record_map(root, environment)
    infra = root / "third_party/keroack/infra"
    (infra / "docs").mkdir(exist_ok=True)
    (infra / "docs/pins.md").write_text("Read by no consumer test.\n", encoding="utf-8")
    git(infra, "add", "docs/pins.md")
    git(infra, "commit", "-qm", "docs")
    git(root, "add", "third_party/keroack/infra")
    git(root, "commit", "-qm", "move the pin")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stderr
    assert "lane: uv run --offline" not in result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS]
    (selection,) = printed(result.stderr, "selection")
    assert selection["pin"] == {"reach": "plan", "by": "docs/pins.md"}


@pytest.mark.heavy
def test_a_lane_run_expands_no_selection(tmp_path: Path) -> None:
    """A landing's lane without a base, as a post-merge run without a publication point runs it,
    collects (dec5949e) and runs every test of its mode, whatever map the family holds, and
    reports no selection."""
    root, environment, log = selection_fixture(tmp_path)
    record_map(root, environment)
    result = run_lane_action(root, environment, "quality-python", act=True, trigger="landing")
    assert result.returncode == 0, result.stderr
    assert pytest_runs(log) == [_LIGHT_TESTS, _LIGHT_TESTS]
    assert printed(result.stderr, "selection") == []


_RECORDED_PROJECT = {
    "pkg/__init__.py": "",
    "pkg/a.py": "A = 1\n",
    "pkg/b.py": "from pkg.a import A\n\nB = A\n",
    "tests/test_a.py": "from pkg.a import A\n\n\ndef test_a():\n    assert A == 1\n",
    "tests/test_b.py": "from pkg.b import B\n\n\ndef test_b():\n    assert B\n",
    # The contract mode the project declares holds a test, which its whole run runs.
    "tests/test_c.py": "import pytest\n\n\n@pytest.mark.contract\ndef test_c():\n    pass\n",
}


def recording_fixture(tmp_path: Path) -> tuple[Path, dict[str, str], Path, Path]:
    """A recorded Python project with an engine no recorder maps, whose uv runs the real
    pytest, and its impact family."""
    template = REPOSITORY_ROOT / "scaffold/templates"
    configuration = (template / "starter/python-workspace/pyproject.toml").read_text(
        encoding="utf-8"
    )
    root, environment, log = selection_fixture(
        tmp_path,
        {
            **_RECORDED_PROJECT,
            # As every project's toolchain ignores it, the lanes' cache stays out of the tree.
            ".gitignore": ".cache/\n",
            "pyproject.toml": configuration.replace("pythonpath = [", 'pythonpath = [".", '),
            "tests/conftest.py": (template / "toolchain/python/tests/conftest.py").read_text(
                encoding="utf-8"
            ),
        },
    )
    # Infra's own engine is such a part, which no recorder maps.
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text(encoding="utf-8") + '\n[components.engine]\npath = "go.mod"\n',
        encoding="utf-8",
    )
    (root / "go.mod").write_text("module example\n\ngo 1.27\n", encoding="utf-8")
    # Its pyproject.toml holds pytest's configuration, which the starter's pytest.ini would
    # outrank: pytest reads a pytest.ini first, even an empty one.
    (root / "pytest.ini").unlink()
    git(root, "add", "-A")
    git(root, "commit", "-qm", "an engine")
    # uv runs the real pytest, from Infra's own environment, as an outer test's process leaves it.
    make_executable(
        tmp_path / "bin/uv",
        f"""#!/bin/bash
set -euo pipefail
record="$CHECK_LOG"
[[ " $* " != *" --collect-only "* ]] || record+=.proofs
(IFS=$'\\t'; printf 'uv\\t%s\\n' "$*") >> "$record"
[[ " $* " == *" pytest "* ]] || exit 0
while [[ "$1" != pytest ]]; do shift; done
unset PYTEST_PLUGINS PYTEST_XDIST_WORKER PYTEST_XDIST_WORKER_COUNT PYTEST_XDIST_TESTRUNUID
unset PYTEST_DEBUG_TEMPROOT
export PYTHONPATH={shlex.quote(str(PYTEST_RUNTIME))}
exec {shlex.quote(sys.executable)} -m pytest "${{@:2}}"
""",
    )
    return root, environment, log, Path(environment["KEROACK_CACHE_IMPACT_PATH"]) / "example"


def record_head(root: Path, environment: dict[str, str]) -> list[subprocess.CompletedProcess[str]]:
    """A landed tip's recording: each recorded lane of a candidate run without a base."""
    results = [
        run_lane_action(root, environment, lane, act=True)
        for lane in ("quality-python", "test-python-contract")
    ]
    assert all(result.returncode == 0 for result in results), results
    return results


@pytest.mark.heavy
def test_a_candidate_without_a_base_runs_its_lanes_whole_and_records_their_map(
    tmp_path: Path,
) -> None:
    """A landed tip's recording is a candidate run without a base: each recorded lane runs every
    test with the recorder, and the last to pass writes the tree's full map, of what each test
    file reads, and says so."""
    root, environment, _, family = recording_fixture(tmp_path)
    tree = git(root, "rev-parse", "HEAD^{tree}").stdout.strip()
    results = record_head(root, environment)
    assert [
        (line["tree"], line["full"], line["from"], line["units"])
        for line in printed(results[1].stderr, "impact")
    ] == [(tree, True, None, 3)]
    impact = json.loads((family / tree / "map-2.json").read_text(encoding="utf-8"))
    assert impact["parts"][""]["units"] == {
        "tests/test_a.py": {"light": 1},
        "tests/test_b.py": {"light": 1},
        "tests/test_c.py": {"contract": 1},
    }
    paths = impact["paths"]
    reads = {
        paths[node]: {paths[target] for target in targets}
        for node, targets in enumerate(impact["edges"])
    }
    assert {"pkg/a.py", "tests/conftest.py"} <= reads["tests/test_a.py"]
    assert {"pkg/b.py", "tests/conftest.py"} <= reads["tests/test_b.py"]
    assert "pkg/a.py" not in reads["tests/test_b.py"]
    assert "pkg/a.py" in reads["pkg/b.py"]


@pytest.mark.heavy
def test_a_candidates_lanes_select_run_and_record_their_own_tests(tmp_path: Path) -> None:
    """Each lane of a candidate selects, after its sync and by its own native collection, the
    test files its change reaches by its base's map, runs them with Infra's recorder, and merges
    the candidate tree's map once every recorded lane recorded: an earlier lane says why not."""
    root, environment, log, family = recording_fixture(tmp_path)
    record_head(root, environment)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    mapped = git(root, "rev-parse", "HEAD^{tree}").stdout.strip()
    (root / "pkg/b.py").write_text("B = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "b changes")
    tree = git(root, "rev-parse", "HEAD^{tree}").stdout.strip()
    log.unlink()
    light = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert light.returncode == 0, light.stdout + light.stderr
    # The lane's selection: its scope, counts, map and coverage.
    [selection] = printed(light.stderr, "selection")
    assert tuple(map(selection.get, ("scope", "why", "map", "drift"))) == (
        "mapped_tests",
        "map",
        mapped[:12],
        0,
    ), selection
    assert set(selection) == {
        *("scope", "selected", "total", "units", "why", "map", "drift", "uncounted", "new"),
        "files",
    }, selection
    assert "tests/test_b.py" in selection["files"], selection
    assert "map not recorded (" in light.stderr
    assert "waiting for :contract" in light.stderr
    assert not (family / tree / "map-2.json").exists()
    contract = run_lane_action(root, environment, "test-python-contract", act=True, base=base)
    assert contract.returncode == 0, contract.stdout + contract.stderr
    # The contract lane collects, by its own mode (f393eb22), and selects no file:
    # tests/test_b.py holds no contract test.
    assert pytest_runs(log) == [_LIGHT_TESTS, [*_LIGHT_TESTS, "tests/test_b.py"], _CONTRACT_TESTS]
    assert "map not recorded" not in contract.stderr
    assert [(line["tree"], line["full"]) for line in printed(contract.stderr, "impact")] == [
        (tree, False)
    ]
    assert (family / tree / "map-2.json").is_file()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("trigger", "changed", "runs"),
    [
        ("candidate", "README.md", [_LIGHT_TESTS]),
        ("weekly", "pkg/b.py", [_LIGHT_TESTS, _LIGHT_TESTS]),
    ],
)
def test_a_lane_runs_what_its_stage_selects(
    tmp_path: Path, trigger: str, changed: str, runs: list[list[str]]
) -> None:
    """A candidate's lane whose change reaches none of its tests collects them and runs none,
    waiting on the other lanes for the map; a full stage's lane collects and runs every test,
    recording the tree's full map once the other lanes have too."""
    root, environment, log, _ = recording_fixture(tmp_path)
    record_head(root, environment)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    (root / changed).write_text("B = 2\n", encoding="utf-8")
    git(root, "add", "-A")
    git(root, "commit", "-qm", "a change")
    log.unlink()
    result = run_lane_action(
        root, environment, "quality-python", act=True, trigger=trigger, base=base
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert pytest_runs(log) == runs
    assert "map not recorded" in result.stderr


@pytest.mark.heavy
def test_a_lane_collects_its_tests_as_confined_as_it_runs_them(tmp_path: Path) -> None:
    """A read-only lane's native collection writes nothing outside its scratch, as its tests
    don't: a conftest.py that writes into the checkout while pytest collects is refused."""
    root, environment, log, _ = recording_fixture(tmp_path)
    written = root / "collected"
    conftest = root / "tests/conftest.py"
    conftest.write_text(
        conftest.read_text(encoding="utf-8")
        + "\n\ntry:\n"
        + f"    with open({str(written)!r}, 'a', encoding='utf-8') as stream:\n"
        + "        stream.write(__import__('os').environ.get('PYTEST_ADDOPTS', '') + '\\n')\n"
        + "except OSError:\n    pass\n",
        encoding="utf-8",
    )
    git(root, "commit", "-qam", "a conftest that writes")
    result = run_lane_action(root, environment, "quality-python", act=True)
    assert result.returncode == 0, result.stdout + result.stderr
    assert pytest_runs(log)[0] == _LIGHT_TESTS
    assert not written.exists(), written.read_text(encoding="utf-8")


@pytest.mark.heavy
def test_a_candidate_without_a_map_to_update_records_none(tmp_path: Path) -> None:
    """A full map is the impact run's to record, never a quick check's."""
    root, environment, _, family = recording_fixture(tmp_path)
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    (root / "pkg/b.py").write_text("B = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "b changes")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stdout + result.stderr
    assert printed(result.stderr, "impact") == []
    assert not family.exists()


@pytest.mark.heavy
def test_a_candidate_lane_whose_recording_fails_passes_and_says_why(tmp_path: Path) -> None:
    """A recording that cannot merge fails no green candidate: the lane says why, in one
    bounded line, and the family keeps no map of the candidate's tree."""
    root, environment, _, family = recording_fixture(tmp_path)
    record_head(root, environment)
    infra = root / "third_party/keroack/infra"
    make_executable(
        infra / "provision/packages.sh",
        "#!/bin/bash\nset -euo pipefail\n"
        'if [[ "${1:-}" == project && "${2:-}" == impact && " $* " == *" --merge "* ]]; then\n'
        "  printf 'error: recording %s did not complete\\n' \"$(printf 'x%.0s' {1..2000})\" >&2\n"
        "  exit 1\nfi\n" + ENGINE_ROUTE.removeprefix("#!/bin/bash\n"),
    )
    git(infra, "add", "provision/packages.sh")
    git(infra, "commit", "-qm", "a failing merge")
    pin = git(infra, "rev-parse", "HEAD").stdout.strip()
    git(root, "update-index", "--add", "--cacheinfo", f"160000,{pin},third_party/keroack/infra")
    git(root, "commit", "-qm", "pin a failing merge")
    base = git(root, "rev-parse", "HEAD").stdout.strip()
    (root / "pkg/b.py").write_text("B = 2\n", encoding="utf-8")
    git(root, "commit", "-qam", "b changes")
    result = run_lane_action(root, environment, "quality-python", act=True, base=base)
    assert result.returncode == 0, result.stdout + result.stderr
    (line,) = [line for line in result.stderr.splitlines() if line.startswith("map not recorded (")]
    assert "error: recording x" in line
    assert len(line) <= 400
    tree = git(root, "rev-parse", "HEAD^{tree}").stdout.strip()
    assert not (family / tree).exists()


@pytest.mark.heavy
def test_a_lane_that_does_not_block_reports_its_tests_failure_and_passes(tmp_path: Path) -> None:
    """A quarantined test's failure is reported by its step, not hidden, and fails no check; a
    blocking lane's fails it."""
    root, environment, _ = moded_fixture(tmp_path)
    failing = {**environment, "FAIL_ARGUMENT": "pytest"}
    quarantine = {**failing, "KEROACK_LANE": "test-python-quarantine"}
    result = run_lane_action(root, quarantine, "test-python-quarantine", act=True)
    assert result.returncode == 0, result.stderr
    result = run_lane_action(root, failing, "test-python-heavy", act=True, trigger="landing")
    assert result.returncode == 1, result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("opt_in", "trigger"),
    [
        ({"KEROACK_BILLABLE_TESTS": "1"}, "candidate"),
        ({"KEROACK_BILLABLE_TESTS": "1", "KEROACK_BILLABLE_BUDGET_USD": "0.5"}, "release"),
    ],
)
def test_a_billable_lane_runs_with_the_grant(
    tmp_path: Path, opt_in: dict[str, str], trigger: str
) -> None:
    """The user's grant runs a billable lane, within the caller's budget where it gives one."""
    root, environment, log = moded_fixture(tmp_path)
    result = run_lane_action(
        root, {**environment, **opt_in}, "test-python-billable", act=True, trigger=trigger
    )
    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        "uv\tsync\t--locked",
        "uv\trun\t--no-sync\tpytest\t-p\tno:cacheprovider\t--reruns\t1\t-m\t"
        "billable and not quarantine",
    ]


def test_every_lane_step_runs_within_its_plan_entrys_timeout() -> None:
    """A lane runs within its own timeout, as the plan's entry names it, whatever its job ran
    before it: every step that calls the lane action takes its entry's timeout."""
    own = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text(encoding="utf-8")
    )
    callers = [
        step
        for job in own["jobs"].values()
        for step in job.get("steps", [])
        if step.get("uses") == "./.github/actions/lane"
    ]
    assert len(callers) == 8
    for step in callers:
        entry = step["with"]["entry"]
        want = (
            "${{ matrix.timeout }}"
            if entry == "${{ toJSON(matrix) }}"
            else entry.replace(" }}", ").timeout }}").replace("${{ ", "${{ fromJSON(")
        )
        assert step.get("timeout-minutes") == want, step["name"]


def test_a_lane_job_hands_the_pinned_action_its_plan_entry() -> None:
    """The consumer, as Infra's own workflow, forwards the lane's plan entry, which names its
    tools, environment, path, sync, commands and tests, to the pinned action, whose native steps
    set the lane's environment, synchronize it, run its commands, then its tests."""
    own = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text(encoding="utf-8")
    )
    for job, uses in (
        (stub_job("lane"), "keroack/infra/.github/actions/lane@__INFRA_COMMIT__"),
        (own["jobs"]["lane"], "./.github/actions/lane"),
    ):
        lane = next(step for step in job["steps"] if step["name"] == "Run the lane")
        assert lane["uses"] == uses
        assert lane["with"]["entry"] == "${{ toJSON(matrix) }}"
        if job is own["jobs"]["lane"]:
            assert lane["with"]["elevation"] == (
                "${{ !vars.ACT && matrix.id == 'test-python-heavy' && 'allow' || 'never' }}"
            )
        else:
            assert set(lane["with"]) == {"entry"}
    action = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/actions/lane/action.yaml").read_text(encoding="utf-8")
    )
    assert action["inputs"].keys() == {"entry", "root", "elevation"}
    assert action["inputs"]["root"]["default"] == "${{ github.workspace }}"
    steps = action["runs"]["steps"]
    provisions = [step for step in steps if "provision-tools" in step.get("run", "")]
    (provision,) = provisions
    assert provision["run"] == 'bash "$INFRA_CHECKOUT/.github/actions/provision-tools/install.sh"'
    assert provision["shell"] == "bash"
    assert "if" not in provision
    assert provision["env"] == {
        "INFRA_CHECKOUT": "${{ steps.pin.outputs.infra }}",
        "CAPABILITIES": "${{ join(fromJSON(inputs.entry).capabilities, ' ') }}",
        "ELEVATION": "${{ inputs.elevation }}",
    }
    assert not any("key" in step.get("with", {}) for step in steps)
    names = [step["name"] for step in steps]
    # A foreign pin is refused before any of the entry's tools is provisioned.
    assert names[0] == "Check the lane's pin"
    lane = names.index("Set the lane's environment")
    assert names[lane:] == [
        "Set the lane's environment",
        "Synchronize the lane",
        "Confine the lane's tests",
        "Collect the lane's tests",
        "Select the lane's tests",
        "Run the lane's commands",
        "Run the lane's tests",
        "Record the lane's impact",
        "Give back what root wrote",
    ]
    entry = "${{ inputs.entry }}"
    assert [step.get("env", {}).get("ENTRY") for step in steps[lane:]] == [entry] * 4 + [None] + [
        entry
    ] * 2 + [None] * 2
    assert names[lane - 1] == "Provision the lane's tools"
    path = "${{ inputs.root }}/${{ fromJSON(inputs.entry).path }}"
    assert [step.get("working-directory") for step in steps[lane:]] == [
        "${{ inputs.root }}",
        path,
        path,
        path,
        None,
        path,
        path,
        None,
        "${{ inputs.root }}",
    ]


_LANE_ENTRY = {
    "id": "quality",
    "path": ".",
    "env": {"KEROACK_BILLABLE_BUDGET_USD": "0.5", "TZ": "UTC", "NOTE": "two\nINJECTED=yes"},
    "sync": ["echo sync one >> ran", "echo sync two >> ran"],
    "commands": ["echo sync one >> ran", "echo sync two >> ran", "echo command {hooks} >> ran"],
    "tests": ["echo test >> ran"],
}


def checked_lane_action(tmp_path: Path) -> Path:
    """A lane action whose engine runs Infra's for all but check-run, which it passes: for a
    step's test that names no planned lane."""
    action = tmp_path / "checked/.github/actions/lane"
    action.mkdir(parents=True)
    (tmp_path / "checked/provision").mkdir()
    make_executable(
        tmp_path / "checked/provision/packages.sh",
        '#!/bin/bash\n[[ "$1 $2" != "project check-run" ]] || exit 0\n'
        f'exec bash {shlex.quote(str(REPOSITORY_ROOT / "provision/packages.sh"))} "$@"\n',
    )
    return action


def lane_step(name: str) -> str:
    """The run of the lane action's step so named."""
    action = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/actions/lane/action.yaml").read_text(encoding="utf-8")
    )
    steps: list[dict[str, str]] = action["runs"]["steps"]
    assert name in [step["name"] for step in steps], name
    return next(step["run"] for step in steps if step["name"] == name)


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("ordinary", "proof", "expected", "run_tests"),
    [
        (0, 0, 0, 1),
        (0, 79, 79, 1),
        (79, 0, 0, 1),
        (17, 0, 17, 1),
        (17, 79, 17, 1),
        (0, 29, 29, 1),
        (0, 79, 79, 0),
        (0, 0, 0, 0),
    ],
)
def test_mode_proof_leaves_ordinary_reports_and_impact_unchanged(
    tmp_path: Path, ordinary: int, proof: int, expected: int, run_tests: int
) -> None:
    action = checked_lane_action(tmp_path)
    engine = tmp_path / "checked/provision/packages.sh"
    engine.write_text(engine.read_text().replace("|| exit 0", '|| { touch "$CHECK_RUN"; exit 0; }'))
    checked = tmp_path / "check-run"
    (tmp_path / "confine").write_bytes(b"")
    report = tmp_path / "report.json"
    impact = tmp_path / "impact"
    entry = {
        **_LANE_ENTRY,
        "blocking": True,
        "no_tests_exit": 79,
        "tests": [
            f"printf '%s' {shlex.quote(_RAN)} > \"$KEROACK_REPORT\"; "
            f'echo ordinary >> "$KEROACK_IMPACT_RECORD/calls"; exit {ordinary}'
        ],
        "mode_check": f"printf '%s\\n' proof-tail >&2; exit {proof}",
    }
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=tmp_path,
        env={
            "PATH": os.environ["PATH"],
            "GITHUB_ACTION_PATH": str(action),
            "INFRA_CHECKOUT": str(tmp_path / "checked"),
            "KEROACK_ROOT": str(tmp_path),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_REPORT": str(report),
            "KEROACK_IMPACT_RECORD": str(impact),
            "KEROACK_IMPACT_CONTEXT": "fixture",
            "ENTRY": json.dumps(entry),
            "SELECTED": "",
            "RUN_TESTS": str(run_tests),
            "CHECK_RUN": str(checked),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert "proof-tail" in result.stderr, result.stderr
    assert result.returncode == expected, result.stderr
    assert checked.exists() == (bool(run_tests) and ordinary in (0, 79))
    if not run_tests:
        assert not report.exists()
        assert not (impact / "calls").exists()
        return
    recorded = json.loads(report.read_text())
    assert recorded == {**json.loads(_RAN), "test_exits": [ordinary]}
    assert (impact / "calls").read_text() == "ordinary\n"
    assert not report.with_suffix(".json.raw").exists()


@pytest.mark.heavy
def test_a_lane_s_native_steps_set_its_environment_then_sync_then_run_its_commands(
    tmp_path: Path,
) -> None:
    """The environment step gives later steps the entry's variables, the tree's version, which
    builds that can ask neither version.txt nor Git stamp, the commit's time and the checkout's
    physical root, which a self-hosted job's workspace links to; the sync and commands steps run
    the entry's sync, then the commands beyond it, each in bash, in order, their {hooks} the
    selection's."""
    root = tmp_path / "project"
    initialize_repository(root, {"version.txt": "v1.2.3\n"})
    workspace = tmp_path / "workspace"
    workspace.symlink_to(root)
    github_env = tmp_path / "github.env"
    github_env.touch()
    environment = {
        "PATH": os.environ["PATH"],
        "ENTRY": json.dumps(_LANE_ENTRY),
        "GITHUB_ENV": str(github_env),
        "GITHUB_WORKSPACE": str(workspace),
        "GITHUB_ACTION_PATH": str(REPOSITORY_ROOT / ".github/actions/lane"),
        "ACT": "true",
        "RUNNER_TEMP": str(tmp_path),
        "HOOKS": "--from-ref 'a b' --to-ref HEAD",
    }
    for name in ("Set the lane's environment", "Synchronize the lane", "Run the lane's commands"):
        result = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", lane_step(name)],
            cwd=workspace,
            env=environment,
            capture_output=True,
            text=True,
            check=False,
        )
        assert result.returncode == 0, f"{name}: {result.stderr}"
    commit = git(root, "rev-parse", "--short", "HEAD").stdout.strip()
    count = git(root, "rev-list", "--count", "HEAD").stdout.strip()
    time = git(root, "log", "-1", "--format=%ct").stdout.strip()
    # A value with a newline stays one variable: each is written in GitHub's delimited form.
    assert github_file(github_env) == {
        "KEROACK_BILLABLE_BUDGET_USD": "0.5",
        "TZ": "UTC",
        "NOTE": "two\nINJECTED=yes",
        "KEROACK_RELEASE": "1.2.3",
        "KEROACK_VERSION": f"1.2.3+{commit}",
        "KEROACK_BUILD_NUMBER": count,
        "SOURCE_DATE_EPOCH": time,
        "KEROACK_ROOT": str(root.resolve()),
        "UV_PROJECT_ENVIRONMENT": f"{tmp_path}/keroack-uv-project",
    }
    assert (root / "ran").read_text(encoding="utf-8").splitlines() == [
        "sync one",
        "sync two",
        "command --from-ref a b --to-ref HEAD",
    ]


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("path", "files", "release"),
    [
        ("component", {"component/version.txt": "v2.0.0\n"}, "2.0.0"),
        ("component", {"component/version.txt": "v2.0.0-rc.1\n"}, "2.0.0-rc.1"),
        ("component", {"component/released.txt": "v2.0.0\n"}, "2.0.0"),
        ("component", {}, "1.2.3"),
        ("", {}, "1.2.3"),
    ],
)
def test_a_component_lane_s_version_is_its_own_else_the_root_s(
    tmp_path: Path, path: str, files: dict[str, str], release: str
) -> None:
    """A lane at a component's path stamps the release its own version.txt holds, a link to one
    included, as refresh reads it, and the root's where it holds none, as a single-part
    project's lanes stamp the root's; an empty path is the root's."""
    root = tmp_path / "project"
    initialize_repository(root, {"version.txt": "v1.2.3\n", "component/part.txt": "", **files})
    if "component/released.txt" in files:
        (root / "component/version.txt").symlink_to("released.txt")
        commit_all(root, "link the component's version")
    github_env = tmp_path / "github.env"
    github_env.touch()
    environment = {
        "PATH": os.environ["PATH"],
        "ENTRY": json.dumps({**_LANE_ENTRY, "path": path}),
        "GITHUB_ENV": str(github_env),
        "RUNNER_TEMP": str(tmp_path),
    }
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Set the lane's environment")],
        cwd=root,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    commit = git(root, "rev-parse", "--short", "HEAD").stdout.strip()
    stamped = github_file(github_env)
    assert (stamped["KEROACK_RELEASE"], stamped["KEROACK_VERSION"]) == (
        release,
        f"{release}+{commit}",
    )


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("unreadable", "path"),
    [
        ("directory", "component"),
        ("mode", "component"),
        ("unsearchable", "component"),
        ("file", "component/part.txt"),
    ],
)
def test_a_lane_whose_version_txt_cannot_be_read_fails(
    tmp_path: Path, unreadable: str, path: str
) -> None:
    """A version.txt the lane's path holds that is no readable regular file fails the lane,
    naming it, rather than stamping an empty or another part's version; so does one the lane
    cannot look for, beneath an unsearchable directory or a file: only a missing one is absent."""
    if unreadable in {"mode", "unsearchable"} and os.geteuid() == 0:
        pytest.skip("the superuser reads any file")
    root = tmp_path / "project"
    initialize_repository(root, {"version.txt": "v1.2.3\n", "component/part.txt": ""})
    version = root / "component" / "version.txt"
    if unreadable == "directory":
        version.mkdir()
    elif unreadable == "mode":
        version.write_text("v2.0.0\n", encoding="utf-8")
        version.chmod(0)
    elif unreadable == "unsearchable":
        version.write_text("v2.0.0\n", encoding="utf-8")
        version.parent.chmod(0o600)
    github_env = tmp_path / "github.env"
    github_env.touch()
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Set the lane's environment")],
        cwd=root,
        env={
            "PATH": os.environ["PATH"],
            "ENTRY": json.dumps({**_LANE_ENTRY, "path": path}),
            "GITHUB_ENV": str(github_env),
            "RUNNER_TEMP": str(tmp_path),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    version.parent.chmod(0o755)
    if version.exists():
        version.chmod(0o755)
    assert result.returncode != 0
    assert f"{path}/version.txt cannot be read as a regular file" in result.stderr


@pytest.fixture
def job_image_lane(tmp_path: Path) -> tuple[Path, Path, dict[str, str]]:
    if sys.platform != "linux":
        pytest.skip("the declared job image runs on Linux")
    root = tmp_path / "project"
    lock = b"producer lock\r\n"
    initialize_repository(root, {"component/uv.lock": "other bytes"})
    (root / "uv.lock").write_bytes(lock)
    warm = tmp_path / "warmed store"
    warm.mkdir()
    (warm / "existing").touch()
    runner_temp = tmp_path / "runner.. temp"
    runner_temp.mkdir()
    tools = tmp_path / "tools"
    tools.mkdir()
    make_executable(
        tools / "fake-pre-commit",
        """#!/bin/bash
set -eu
printf '%s|%s\\n' "$PRE_COMMIT_HOME" "$*" >> "$HOOK_CALLS"
if [[ "$1" == sync ]]; then
  [[ -d "$PRE_COMMIT_HOME" ]]
  shopt -s dotglob nullglob
  entries=("$PRE_COMMIT_HOME"/*)
  printf '%s\\n' "${#entries[@]}" >> "$HOOK_CALLS"
  touch -- "$PRE_COMMIT_HOME/first-write"
else
  echo 'native hook installation output'
  echo 'native hook repair output' >&2
  exit "${HOOK_STATUS:-0}"
fi
""",
    )
    return (
        root,
        warm,
        {
            "PATH": f"{tools}{os.pathsep}{os.environ['PATH']}",
            "KEROACK_JOB_IMAGE_CATALOG": "a" * 64,
            "KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256": hashlib.sha256(lock).hexdigest(),
            "KEROACK_JOB_IMAGE_HOOK_HOME": str(warm),
            "PRE_COMMIT_HOME": str(warm),
            "RUNNER_TEMP": str(runner_temp),
            "GITHUB_ENV": str(tmp_path / "github.env"),
            "HOOK_CALLS": str(tmp_path / "hook calls"),
            "HOOKS": "",
            "ENTRY": json.dumps(
                {
                    "path": "component",
                    "env": {"PRE_COMMIT_HOME": str(warm)},
                    "sync": ["fake-pre-commit sync"],
                    "commands": ["fake-pre-commit sync", "fake-pre-commit rev-A", "touch later"],
                }
            ),
        },
    )


def _run_job_image_lane(
    root: Path, env: dict[str, str], *, trace: Path | None = None
) -> subprocess.CompletedProcess[str]:
    github_env = Path(env["GITHUB_ENV"])
    github_env.write_text("", encoding="utf-8")
    stdout, stderr = "", ""
    for index, (step, cwd) in enumerate(
        (
            ("Set the lane's environment", root),
            ("Synchronize the lane", root / "component"),
            ("Run the lane's commands", root / "component"),
        )
    ):
        command = ["bash", "-eo", "pipefail", "-c", lane_step(step)]
        if trace is not None:
            command[:0] = [
                "strace",
                "-f",
                "-qq",
                "-e",
                "trace=%file",
                "-o",
                str(trace / str(index)),
            ]
        result = subprocess.run(
            command,
            cwd=cwd,
            env={**env, **github_file(github_env)},
            capture_output=True,
            text=True,
            check=False,
        )
        stdout += result.stdout
        stderr += result.stderr
        if result.returncode:
            break
    return subprocess.CompletedProcess(result.args, result.returncode, stdout, stderr)


def _assert_no_warmed_store_access(trace: Path, warm: Path) -> None:
    # execve's argv can name the metadata without using it as a file operand.
    accesses = [
        line
        for file in trace.iterdir()
        for line in file.read_text().splitlines()
        if str(warm) in (line.partition(", [")[0] if "execve(" in line else line)
    ]
    assert not accesses, accesses


def _estate_recipe() -> tuple[Path, str, dict[str, str]]:
    recipe = REPOSITORY_ROOT / "tools/cmd/images/job"
    assert (recipe / "Dockerfile").is_file(), "the estate recipe must publish IF-C image facts"
    dockerfile = (recipe / "Dockerfile").read_text()
    environment: dict[str, str] = {}
    for values in re.findall(r"^ENV (.+)$", dockerfile.replace("\\\n", ""), re.MULTILINE):
        for assignment in shlex.split(values):
            name, value = assignment.split("=", 1)
            environment[name] = Template(value).substitute(environment)
    return recipe, dockerfile, environment


@pytest.mark.heavy
@pytest.mark.skipif(sys.platform != "linux", reason="the declared job image runs on Linux")
def test_estate_recipe_warms_inside_a_git_root_with_the_managed_python(tmp_path: Path) -> None:
    recipe, dockerfile, image = _estate_recipe()
    state = "/var/tmp/keroack-job-image"
    assert {
        key: image[key]
        for key in (
            "HOME",
            "XDG_DATA_HOME",
            "XDG_STATE_HOME",
            "KEROACK_CACHE_ROOT",
            "PRE_COMMIT_HOME",
        )
    } == {
        "HOME": f"{state}/home",
        "XDG_DATA_HOME": f"{state}/data",
        "XDG_STATE_HOME": f"{state}/state",
        "KEROACK_CACHE_ROOT": f"{state}/cache",
        "PRE_COMMIT_HOME": f"{state}/cache/pre-commit",
    }
    assert dockerfile.index("USER 1002:1002\n") < dockerfile.index("<<'WARM'")
    assert "COPY --chown=1002:1002 " in dockerfile
    image_root = tmp_path / "image"
    env = {key: value.replace(state, str(image_root)) for key, value in image.items()}
    fake_bins = tmp_path / "fallback"
    fake_bins.mkdir()
    make_executable(fake_bins / "uv", "#!/bin/sh\nexit 94\n")
    env["PATH"] = f"{fake_bins}{os.pathsep}{os.environ['PATH']}"
    for key in ("HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "PRE_COMMIT_HOME"):
        Path(env[key]).mkdir(parents=True)
    warming = image_root / "warming"
    shutil.copytree(recipe / "warming", warming)
    infra = tmp_path / "selected"
    (infra / "provision").mkdir(parents=True)
    shutil.copyfile(REPOSITORY_ROOT / "provision/catalog.json", infra / "provision/catalog.json")
    managed = Path(env["XDG_DATA_HOME"]) / "python"
    managed.mkdir()
    calls = tmp_path / "package-arguments"
    make_executable(
        infra / "provision/packages.sh",
        f"""#!/bin/bash
set -eu
if [[ "$1" == engine-info ]]; then
  exec bash {shlex.quote(str(REPOSITORY_ROOT / "provision/packages.sh"))} "$@"
fi
[[ "$GITHUB_ACTIONS" == true && -f "$GITHUB_PATH" && -f "$GITHUB_ENV" ]]
printf '%s\n' "$@" > {shlex.quote(str(calls))}
printf '%s\n' {shlex.quote(str(managed))} > "$GITHUB_PATH"
managed={shlex.quote(str(managed))}
printf 'UV_PYTHON=%s/python\nUV_PYTHON_INSTALL_DIR=%s\n' "$managed" "$managed" > "$GITHUB_ENV"
""",
    )
    make_executable(
        managed / "uv",
        """#!/bin/bash
set -eu
[[ "$(git rev-parse --show-toplevel)" == "$PWD" && -s .pre-commit-config.yaml ]]
[[ "$UV_PYTHON" == "$UV_PYTHON_INSTALL_DIR/python" && "$UV_PROJECT_ENVIRONMENT" == "$PWD/.venv" ]]
case "$*" in
  'sync --locked')
    mkdir -p "$UV_PROJECT_ENVIRONMENT/bin"
    ln -s "$UV_PYTHON" "$UV_PROJECT_ENVIRONMENT/bin/python" ;;
  'run --locked pre-commit install-hooks')
    readlink "$UV_PROJECT_ENVIRONMENT/bin/python" > "$PRE_COMMIT_HOME/installed" ;;
  *) exit 91 ;;
esac
""",
    )
    script = (
        dockerfile.split("<<'WARM'\n")[1]
        .removesuffix("WARM\n")
        .replace(state, str(image_root))
        .replace("/mnt/keroack-infra", str(infra))
    )
    # A stale commit must fail before either provisioning or hook installation.
    manifest = warming / "pyproject.toml"
    raw = manifest.read_bytes()
    manifest.write_bytes(raw + b"\n")
    failed = run(["bash", "-c", script], cwd=tmp_path, env=env, check=False)
    assert failed.returncode != 0
    assert "pyproject.toml: FAILED" in failed.stdout
    assert not calls.exists()
    manifest.write_bytes(raw)

    result = run(["bash", "-c", script], cwd=tmp_path, env=env, check=False)
    assert result.returncode == 0, result.stderr
    args = calls.read_text().splitlines()
    record = json.loads((warming / "inputs.json").read_bytes())
    assert args[:5] == ["install", "--package-execution", "ci", "--elevation", "never"]
    assert args[5::2] == ["--capability"] * len(record["capabilities"])
    assert args[6::2] == record["capabilities"]
    assert (Path(env["PRE_COMMIT_HOME"]) / "installed").read_text().strip() == str(
        managed / "python"
    )
    info = Path(env["XDG_STATE_HOME"]) / "provision-engine.info"
    assert info.is_file()
    records = info.read_bytes().split(b"\0")
    assert records[:4:2] == [b"engine", b"key"]
    engine = Path(os.fsdecode(records[1]))
    assert engine.is_file()
    assert engine.parent.name == records[3].decode()
    assert not list(Path(env["KEROACK_CACHE_ROOT"]).glob("publication.*"))


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["match", "miss", "fatal", "wrong-catalog"])
def test_estate_recipe_facts_reach_the_normal_consumer(
    tmp_path: Path, job_image_lane: tuple[Path, Path, dict[str, str]], case: str
) -> None:
    root, initial_store, env = job_image_lane
    recipe, dockerfile, image = _estate_recipe()
    facts = {key: value for key, value in image.items() if key.startswith("KEROACK_JOB_IMAGE_")}
    assert facts == {
        "KEROACK_JOB_IMAGE_CATALOG": hashlib.sha256(
            (REPOSITORY_ROOT / "provision/catalog.json").read_bytes()
        ).hexdigest(),
        "KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256": hashlib.sha256(
            (recipe / "warming/uv.lock").read_bytes()
        ).hexdigest(),
        "KEROACK_JOB_IMAGE_HOOK_HOME": "/var/tmp/keroack-job-image/cache/pre-commit",
    }
    assert "USER 1002:1002\n" in dockerfile
    # Relocate the image filesystem, then enter through the normal cache-root trampoline.
    image_root = tmp_path / "image"
    placement = {
        key: value.replace("/var/tmp/keroack-job-image", str(image_root))
        for key, value in image.items()
        if value.startswith("/var/tmp/keroack-job-image/")
    }
    warm = Path(placement["PRE_COMMIT_HOME"])
    warm.parent.mkdir(parents=True)
    initial_store.rename(warm)
    env.update(facts, **placement)
    engine = Path(
        bash(
            REPOSITORY_ROOT / "provision/packages.sh", "engine-path", cwd=REPOSITORY_ROOT
        ).stdout.strip()
    )
    cached = Path(env["KEROACK_CACHE_ROOT"]) / "engine" / engine.parent.name / engine.name
    cached.parent.mkdir(parents=True)
    shutil.copy2(engine, cached)
    env["KEROACK_ENGINE_CACHE"] = ""
    for downloader in ("curl", "wget", "apt-get"):
        make_executable(tmp_path / "tools" / downloader, "#!/bin/sh\nexit 93\n")
    other_home = tmp_path / "runner-home"
    other_home.mkdir()
    env.update(HOME=str(other_home), PRE_COMMIT_HOME=str(other_home / "inherited"))
    (root / "uv.lock").write_bytes((recipe / "warming/uv.lock").read_bytes())
    trace = tmp_path / "trace" if case == "miss" else None
    if trace is not None:
        require_executable("strace", "Linux file-syscall tracer is unavailable")
        trace.mkdir()
        (root / "uv.lock").write_bytes(b"consumer lock\n")
    if case == "wrong-catalog":
        env["KEROACK_JOB_IMAGE_CATALOG"] = "0" * 64
    github_env = Path(env["GITHUB_ENV"])
    github_path = tmp_path / "command path"
    github_env.touch()
    github_path.touch()
    # Observe the actual catalog refusal before any native package probe.
    probe = tmp_path / "package-probe"
    make_executable(
        tmp_path / "tools" / "git",
        f"""#!/bin/bash
if [[ "$1" == --version ]]; then
  touch {shlex.quote(str(probe))}
  echo 'git version 2.53.0'
else
  exec {shlex.quote(shutil.which("git") or "git")} "$@"
fi
""",
    )
    # The disposable command files stand in for the runner's step files.
    provision = bash(
        REPOSITORY_ROOT / ".github/actions/provision-tools/install.sh",
        cwd=root,
        env={
            **env,
            "GITHUB_ACTIONS": "true",
            "GITHUB_PATH": str(github_path),
            "CAPABILITIES": "bash",
            "ELEVATION": "never",
        },
        check=False,
    )
    if case == "wrong-catalog":
        assert provision.returncode == 1
        assert "the job image was built for catalog" in provision.stderr
        assert not github_env.read_bytes()
        assert not github_path.read_bytes()
        assert not probe.exists()
        assert not Path(env["HOOK_CALLS"]).exists()
        return
    assert provision.returncode == 0, provision.stderr
    assert probe.is_file()
    assert "provision engine built" not in provision.stderr
    env.update(github_file(github_env))
    if case == "fatal":
        env["HOOK_STATUS"] = "5"
    result = _run_job_image_lane(root, env, trace=trace)
    assert result.returncode == (5 if case == "fatal" else 0), result.stderr
    home = Path(github_file(github_env)["PRE_COMMIT_HOME"])
    if trace is not None:
        assert home.parent == Path(env["RUNNER_TEMP"])
        _assert_no_warmed_store_access(trace, warm)
    else:
        assert home == warm
    assert Path(env["HOOK_CALLS"]).read_text().splitlines() == [
        f"{home}|sync",
        "0" if trace is not None else "1",
        f"{home}|rev-A",
    ]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "miss", ["changed-lock", "missing-metadata", "malformed-metadata", "no-lock"]
)
def test_job_image_lock_miss_selects_private_store_before_warm_access(
    tmp_path: Path, job_image_lane: tuple[Path, Path, dict[str, str]], miss: str
) -> None:
    require_executable("strace", "Linux file-syscall tracer is unavailable")
    root, warm, env = job_image_lane
    if miss == "changed-lock":
        (root / "uv.lock").write_bytes(b"producer lock\n")
    elif miss == "missing-metadata":
        env.pop("KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256")
    elif miss == "malformed-metadata":
        env["KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256"] = env["KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256"][:16]
    else:
        (root / "uv.lock").unlink()

    trace = tmp_path / "trace"
    trace.mkdir()
    result = _run_job_image_lane(root, env, trace=trace)
    home = Path(github_file(Path(env["GITHUB_ENV"]))["PRE_COMMIT_HOME"])
    assert home.parent == Path(env["RUNNER_TEMP"]).resolve(), result
    assert home != warm
    assert result.returncode == 0, result.stderr
    assert Path(env["HOOK_CALLS"]).read_text().splitlines() == [
        f"{home}|sync",
        "0",
        f"{home}|rev-A",
    ]
    assert sorted(home.iterdir()) == [home / "first-write"]
    assert sorted(warm.iterdir()) == [warm / "existing"]
    files = sorted(trace.iterdir())
    assert [file.name for file in files] == ["0", "1", "2"]
    _assert_no_warmed_store_access(trace, warm)


@pytest.mark.heavy
@pytest.mark.parametrize(("tool", "status"), [("sha256sum", 47), ("mktemp", 48)])
def test_job_image_native_store_selection_failure_is_fatal(
    tmp_path: Path, job_image_lane: tuple[Path, Path, dict[str, str]], tool: str, status: int
) -> None:
    root, warm, env = job_image_lane
    native_hash = shutil.which("sha256sum")
    assert native_hash is not None
    env["NATIVE_CALLS"] = str(tmp_path / "native calls")
    for name, success in (
        ("sha256sum", f'exec {shlex.quote(native_hash)} "$@"'),
        ("mktemp", "exit 99"),
    ):
        body = f"echo '{name} failed' >&2; exit {status}" if name == tool else success
        make_executable(
            tmp_path / "tools" / name, f'#!/bin/bash\necho {name} >> "$NATIVE_CALLS"\n{body}\n'
        )
    if tool == "mktemp":
        (root / "uv.lock").write_bytes(b"different")

    result = _run_job_image_lane(root, env)
    assert result.returncode == status, result
    assert result.stderr.splitlines() == [f"{tool} failed"]
    assert Path(env["NATIVE_CALLS"]).read_text().splitlines() == (
        ["sha256sum"] if tool == "sha256sum" else ["sha256sum", "mktemp"]
    )
    assert not Path(env["HOOK_CALLS"]).exists()
    assert not list(Path(env["RUNNER_TEMP"]).iterdir())
    assert sorted(warm.iterdir()) == [warm / "existing"]


@pytest.mark.heavy
@pytest.mark.parametrize("match", [True, False], ids=["matching-lock", "different-lock"])
def test_job_image_hook_notice_discloses_possible_native_installation(
    job_image_lane: tuple[Path, Path, dict[str, str]], match: bool
) -> None:
    root, warm, env = job_image_lane
    if not match:
        (root / "uv.lock").write_text("different")
    result = _run_job_image_lane(root, env)
    assert result.returncode == 0, result.stderr
    notice = (
        "::notice::job image hooks: warmed store selected; native installation/repair may occur"
        if match
        else "::notice::job image hook store is not qualified for this lock; "
        "installing hooks in a fresh job-private store when required"
    )
    assert result.stdout == "native hook installation output\n"
    assert "native hook repair output" in result.stderr.splitlines()
    assert notice in result.stderr.splitlines(), result.stderr
    assert not re.search(r"cache hit|no installation|all hooks reused", result.stderr, re.I)
    first_home = github_file(Path(env["GITHUB_ENV"]))["PRE_COMMIT_HOME"]
    assert (first_home == str(warm)) == match

    # Inherit another lane's chosen home while warming metadata stays stable.
    (root / "uv.lock").write_bytes(b"producer lock\r\n")
    env["PRE_COMMIT_HOME"] = first_home if not match else env["RUNNER_TEMP"]
    entry = json.loads(env["ENTRY"])
    entry["env"]["PRE_COMMIT_HOME"] = env["RUNNER_TEMP"]
    entry["commands"][1] = "fake-pre-commit rev-B"
    env["ENTRY"] = json.dumps(entry)
    later = _run_job_image_lane(root, env)
    assert later.returncode == 0, later.stderr
    assert github_file(Path(env["GITHUB_ENV"]))["PRE_COMMIT_HOME"] == str(warm)
    assert Path(env["HOOK_CALLS"]).read_text().splitlines()[-1] == f"{warm}|rev-B"


@pytest.mark.heavy
@pytest.mark.parametrize("home", ["", "relative", "/with\nnewline", "/with\rcarriage-return"])
def test_job_image_matching_lock_refuses_invalid_advertised_home(
    job_image_lane: tuple[Path, Path, dict[str, str]], home: str
) -> None:
    root, _, env = job_image_lane
    env["KEROACK_JOB_IMAGE_HOOK_HOME"] = home
    result = _run_job_image_lane(root, env)
    assert result.returncode == 1, result
    assert "KEROACK_JOB_IMAGE_HOOK_HOME" in result.stderr
    assert not Path(env["HOOK_CALLS"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "placement", ["unset", "missing", "warm", "warm-alias", "image-tree", "parent-traversal"]
)
def test_job_image_lock_miss_refuses_unsafe_runner_temp(
    tmp_path: Path, job_image_lane: tuple[Path, Path, dict[str, str]], placement: str
) -> None:
    require_executable("strace", "Linux file-syscall tracer is unavailable")
    root, warm, env = job_image_lane
    (root / "uv.lock").unlink()
    if placement == "unset":
        env.pop("RUNNER_TEMP")
    elif placement == "missing":
        env["RUNNER_TEMP"] = str(tmp_path / "absent")
    elif placement == "parent-traversal":
        env["RUNNER_TEMP"] += "/missing/.."
    elif placement == "warm":
        env["RUNNER_TEMP"] = str(warm / "child")
    elif placement == "warm-alias":
        alias = tmp_path / "warm-alias"
        alias.symlink_to(warm, target_is_directory=True)
        env["RUNNER_TEMP"] = str(alias / "child")
    else:
        env["RUNNER_TEMP"] = "/var/tmp/keroack-job-image/child"
    allocation = tmp_path / "allocation"
    make_executable(
        tmp_path / "tools" / "mktemp",
        f"#!/bin/bash\ntouch -- {shlex.quote(str(allocation))}\nexit 99\n",
    )
    trace = tmp_path / "trace"
    trace.mkdir()

    result = _run_job_image_lane(root, env, trace=trace)
    assert not allocation.exists(), result
    assert result.returncode == 1, result
    assert "RUNNER_TEMP" in result.stderr
    assert not Path(env["HOOK_CALLS"]).exists()
    _assert_no_warmed_store_access(trace, warm)


@pytest.mark.heavy
def test_job_image_matching_store_propagates_native_hook_failure_once(
    job_image_lane: tuple[Path, Path, dict[str, str]],
) -> None:
    root, warm, env = job_image_lane
    env["HOOK_STATUS"] = "5"
    result = _run_job_image_lane(root, env)
    assert result.returncode == 5, result
    assert "native hook repair output" in result.stderr.splitlines()
    assert Path(env["HOOK_CALLS"]).read_text().splitlines() == [
        f"{warm}|sync",
        "1",
        f"{warm}|rev-A",
    ]
    assert not (root / "component/later").exists()
    assert not list(Path(env["RUNNER_TEMP"]).iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize("workflow", [STUB, REPOSITORY_ROOT / ".github/workflows/ci.yaml"])
def test_a_self_hosted_job_under_act_runs_in_the_checkout(tmp_path: Path, workflow: Path) -> None:
    """act gives a self-hosted job an empty workspace of its own, where it skips the checkout it
    binds; the host lane job links that workspace to the checkout act's configuration names, and
    leaves a workspace that already is the checkout, as a job container's bind mount is."""
    jobs = yaml.safe_load(workflow.read_text(encoding="utf-8"))["jobs"]
    assert "host-lane" in jobs, list(jobs)
    names = [step["name"] for step in jobs["host-lane"]["steps"]]
    link = jobs["host-lane"]["steps"][names.index("Use the checkout as the workspace")]
    assert link.get("if") == "vars.ACT == 'true'"
    assert link["name"] not in [step["name"] for step in jobs["lane"]["steps"]]
    workspace, checkout = tmp_path / "workspace", tmp_path / "checkout"
    workspace.mkdir()
    checkout.mkdir()
    for given in (workspace, checkout):
        subprocess.run(
            ["bash", "-euo", "pipefail", "-c", link["run"]],
            cwd=tmp_path,
            env={
                "PATH": os.environ["PATH"],
                "GITHUB_WORKSPACE": str(given),
                "KEROACK_CHECKOUT": str(checkout),
            },
            check=True,
        )
        assert given.resolve() == checkout.resolve()
    assert not checkout.is_symlink()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "step",
    [
        "Collect the lane's tests",
        "Select the lane's tests",
        "Run the lane's tests",
        "Record the lane's impact",
    ],
)
def test_a_lane_hands_the_engine_the_checkout_s_physical_root(tmp_path: Path, step: str) -> None:
    """The engine refuses a linked repository root, as a self-hosted job's workspace is, so the
    steps that hand it the checkout name its physical root, which the environment step keeps."""
    action = tmp_path / "infra/.github/actions/lane"
    action.mkdir(parents=True)
    (tmp_path / "infra/provision").mkdir()
    calls = tmp_path / "calls"
    make_executable(
        tmp_path / "infra/provision/packages.sh",
        '#!/bin/bash\nprintf "%s|%s\\n" "$*" "${KEROACK_IMPACT_ROOT:-}"'
        f" >> {shlex.quote(str(calls))}\n",
    )
    record = tmp_path / "record/context/lane"
    for name in ("output", "temporary", "confine"):
        (tmp_path / name).touch()
    environment = {
        "PATH": os.environ["PATH"],
        "GITHUB_ACTION_PATH": str(action),
        "INFRA_CHECKOUT": str(tmp_path / "infra"),
        "GITHUB_OUTPUT": str(tmp_path / "output"),
        "GITHUB_WORKSPACE": str(tmp_path / "workspace"),
        "KEROACK_ROOT": "/physical/root",
        "KEROACK_REPORT": str(tmp_path / "reports/quality.json"),
        "RUNNER_TEMP": str(tmp_path),
        "LANE": "quality",
        "TRIGGER": "landing",
        "BASE": "",
        "SELECTED": "",
        "RUN_TESTS": "1",
        "ENTRY": json.dumps(
            {**_LANE_ENTRY, "tests": [f'printf "|%s\\n" "$KEROACK_IMPACT_ROOT" >> {calls}']}
        ),
        "KEROACK_IMPACT_RECORD": str(record),
        "RECORD": str(record),
    }
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step(step)],
        cwd=tmp_path,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    roots = calls.read_text(encoding="utf-8") if calls.exists() else ""
    assert "--root /physical/root" in roots or roots.endswith("|/physical/root\n"), roots
    # A full stage's recording merges into a full map, which the merge reads from the trigger.
    assert step != "Record the lane's impact" or "--trigger landing --merge" in roots, roots


def test_a_lane_removes_an_earlier_report_before_it_prepares() -> None:
    """A lane removes an earlier run's report once its pin is checked, before synchronizing
    submodules or provisioning, either of which may fail and leave the old report standing."""
    action = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/actions/lane/action.yaml").read_text(encoding="utf-8")
    )
    names = [step["name"] for step in action["runs"]["steps"]]
    assert names[:3] == [
        "Check the lane's pin",
        "Remove an earlier report",
        "Synchronize pinned submodules",
    ]


@pytest.mark.heavy
def test_a_lane_whose_preparation_fails_leaves_no_earlier_report(tmp_path: Path) -> None:
    """A lane run as the runner runs its steps, stopping at the first that fails: a submodule
    synchronization that fails leaves neither the earlier run's report nor its record behind."""
    action = tmp_path / "infra/.github/actions/lane"
    action.mkdir(parents=True)
    report = tmp_path / ".cache/lanes/quality.json"
    report.parent.mkdir(parents=True)
    report.write_text('{"tests": [{"id": "old", "outcome": "passed"}], "flaky": []}')
    report.with_suffix(".json.raw").write_text("old\n")
    environment = {
        "PATH": os.environ["PATH"],
        "GITHUB_ACTION_PATH": str(action),
        "INFRA_CHECKOUT": str(tmp_path / "infra"),
        "REPORT": ".cache/lanes/quality.json",
    }
    statuses = []
    for step in ("Remove an earlier report", "Synchronize pinned submodules"):
        result = subprocess.run(
            ["bash", "-eo", "pipefail", "-c", lane_step(step)],
            cwd=tmp_path,
            env=environment,
            capture_output=True,
            text=True,
            check=False,
        )
        statuses.append(result.returncode)
        if result.returncode:
            break
    assert statuses[0] == 0
    assert statuses[1] != 0
    assert not report.exists()
    assert not report.with_suffix(".json.raw").exists()


@pytest.mark.heavy
def test_a_lane_whose_selection_is_empty_leaves_no_earlier_report(tmp_path: Path) -> None:
    """A reused checkout may hold an earlier run's report; a lane removes it before it starts, so
    one that selects no test, and writes none, is never read as that run's, nor is what its
    collection's runner would report."""
    action = tmp_path / "infra/.github/actions/lane"
    action.mkdir(parents=True)
    (tmp_path / "infra/provision").mkdir()
    make_executable(
        tmp_path / "infra/provision/packages.sh",
        '#!/bin/bash\n[[ "$2" != select ]] || { echo selected=; exit 3; }\n'
        f"echo KEROACK_IMPACT_COLLECTION_RECORD={tmp_path}/collection\n",
    )
    collected = 'echo \'{"tests": [], "flaky": [], "complete": true}\' > "$KEROACK_REPORT"'
    entry = {**_LANE_ENTRY, "commands": _LANE_ENTRY["sync"], "tests": [collected]}
    report = tmp_path / ".cache/lanes/quality.json"
    report.parent.mkdir(parents=True)
    report.write_text('{"tests": [{"id": "old", "outcome": "passed"}], "flaky": []}')
    (tmp_path / "output").touch()
    environment = {
        "PATH": os.environ["PATH"],
        "GITHUB_ACTION_PATH": str(action),
        "INFRA_CHECKOUT": str(tmp_path / "infra"),
        "GITHUB_OUTPUT": str(tmp_path / "output"),
        "KEROACK_ROOT": str(tmp_path),
        "KEROACK_REPORT": ".cache/lanes/quality.json",
        "REPORT": ".cache/lanes/quality.json",
        "RUNNER_TEMP": str(tmp_path),
        "LANE": "quality",
        "TRIGGER": "candidate",
        "BASE": "HEAD",
        "HOOKS": "",
        "ENTRY": json.dumps(entry),
    }
    for step in (
        "Remove an earlier report",
        "Synchronize the lane",
        "Confine the lane's tests",
        "Collect the lane's tests",
        "Select the lane's tests",
        "Run the lane's commands",
    ):
        result = subprocess.run(
            ["bash", "-eo", "pipefail", "-c", lane_step(step)],
            cwd=tmp_path,
            env=environment,
            capture_output=True,
            text=True,
            check=False,
        )
        assert result.returncode == 0, f"{step}: {result.stderr}"
    assert "run=0" in (tmp_path / "output").read_text(encoding="utf-8")
    assert not report.exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("path", "record", "ids"),
    [
        (".", "", ["tests/test_a.py::test_x[1-2]"]),
        ("contracts", "", ["contracts/tests/test_a.py::test_x[1-2]"]),
        ("app", "{checkout}test/a_test.dart", ["app/test/a_test.dart::passes"]),
    ],
)
def test_a_lanes_report_names_each_test_from_the_repository(
    tmp_path: Path, path: str, record: str, ids: list[str]
) -> None:
    """A lane's report names each test by its part's path, the suite within it as its runner
    names it, the checkout it ran in stripped, and its native name: a Python lane's, which its
    plugin writes, and another runner's, which its record's filter writes."""
    lane = tmp_path / "repository" / path
    lane.mkdir(parents=True)
    report = lane / ".cache/lanes/quality.json"
    report.parent.mkdir(parents=True)
    (tmp_path / "confine").touch()
    if record:
        suite = record.format(checkout=f"{lane.resolve()}/")
        events = [
            {"type": "suite", "suite": {"id": 0, "platform": "vm", "path": suite}},
            {"type": "testStart", "test": {"id": 1, "name": "passes", "suiteID": 0}},
            {"type": "testDone", "testID": 1, "result": "success", "hidden": False},
        ]
        words = shlex.join(json.dumps(event) for event in events)
        test = f"printf '%s\\n' {words} > \"$KEROACK_REPORT.raw\""
        filter_ = read_toml(REPOSITORY_ROOT / "scaffold/templates/registry.toml")["reports"][
            "dart"
        ]["filter"]
    else:
        written = {
            "tests": [{"id": "tests/test_a.py::test_x[1-2]", "outcome": "passed"}],
            "flaky": [],
        }
        test = f"printf '%s' {shlex.quote(json.dumps(written))} > \"$KEROACK_REPORT\""
        filter_ = ""
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=lane,
        env={
            "PATH": os.environ["PATH"],
            "GITHUB_ACTION_PATH": str(checked_lane_action(tmp_path)),
            "INFRA_CHECKOUT": str(tmp_path / "checked"),
            "KEROACK_ROOT": str(tmp_path),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_REPORT": ".cache/lanes/quality.json",
            "KEROACK_IMPACT_RECORD": "",
            "SELECTED": "",
            "RUN_TESTS": "1",
            "ENTRY": json.dumps({"path": path, "tests": [test], "report": filter_}),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    assert [test["id"] for test in json.loads(report.read_text(encoding="utf-8"))["tests"]] == ids


@pytest.mark.heavy
@pytest.mark.parametrize("planned", ["HEAD", "HEAD~1", ""])
def test_a_lane_runs_only_under_the_infra_commit_that_planned_it(
    tmp_path: Path, planned: str
) -> None:
    """A lane entry names the Infra commit that planned it; a job whose pinned Infra is another,
    as a coordinator's replay of an older plan may be, refuses it."""
    infra = tmp_path / "infra"
    initialize_repository(infra)
    git(infra, "commit", "-q", "--allow-empty", "-m", "next")
    (infra / ".github/actions/lane").mkdir(parents=True)
    shutil.copy2(REPOSITORY_ROOT / ".github/actions/pin.sh", infra / ".github/actions/pin.sh")
    output = tmp_path / "output"
    output.touch()
    pin = git(infra, "rev-parse", planned).stdout.strip() if planned else ""
    result = subprocess.run(
        ["bash", "-eo", "pipefail", "-c", lane_step("Check the lane's pin")],
        cwd=tmp_path,
        env={
            "PATH": os.environ["PATH"],
            "GITHUB_ACTION_PATH": str(infra / ".github/actions/lane"),
            "GITHUB_OUTPUT": str(output),
            "ROOT": str(infra),
            "ACTION_REF": "",
            "ENTRY_PIN": pin,
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert (result.returncode == 0) == (planned == "HEAD"), result.stderr
    assert planned == "HEAD" or "the lane was planned by Infra" in result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    "version",
    [
        "v01.2.3\n",
        "v1.2\n",
        "v1.2.3\nv1.2.4\n",
        "1.2.3\n",
        "v1.2.3-dev.1\n",
        "v1.2.3-rc.01\n",
        "v1.2.3-alpha\n",
        "v1.2.3+meta\n",
    ],
)
def test_a_lane_s_environment_step_refuses_an_invalid_version(tmp_path: Path, version: str) -> None:
    """The one place a lane computes its version refuses one version.txt does not hold as one
    vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line without leading zeros, as builds read it."""
    root = tmp_path / "project"
    initialize_repository(root, {"version.txt": version})
    github_env = tmp_path / "github.env"
    github_env.touch()
    result = subprocess.run(
        ["bash", "-eo", "pipefail", "-c", lane_step("Set the lane's environment")],
        cwd=root,
        env={
            "PATH": os.environ["PATH"],
            "ENTRY": json.dumps(_LANE_ENTRY),
            "GITHUB_ENV": str(github_env),
            "GITHUB_WORKSPACE": str(root),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode != 0
    assert "version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line" in result.stderr


@pytest.mark.heavy
def test_a_light_lanes_tests_run_without_the_network(tmp_path: Path) -> None:
    root, environment, log = checks_fixture(tmp_path, "python-workspace", None)
    # The lane's light pytest, its collection then its run, as a landing collects (dec5949e),
    # reports how a connection beyond loopback fails.
    make_executable(
        tmp_path / "bin/uv",
        f"""#!/bin/bash
[[ "$*" == "run --offline --no-sync pytest -p no:cacheprovider" ]] || exit 0
exec {shlex.quote(sys.executable)} -c '
import errno, os, socket
try:
    socket.create_connection(("192.0.2.1", 9), timeout=2)
    outcome = "reached"
except OSError as error:
    outcome = "unreachable" if error.errno == errno.ENETUNREACH else "other"
with open(os.environ["CHECK_LOG"], "a") as log:
    log.write(outcome + "\\n")
'
""",
    )
    result = run_lane_action(root, environment, "quality-python", act=True, trigger="landing")
    assert result.returncode == 0, result.stderr
    assert "CPU" not in result.stderr
    if sys.platform == "linux":
        assert log.read_text(encoding="utf-8").splitlines() == ["unreachable", "unreachable"]
    else:
        assert "only Linux takes the network away" in result.stderr


@pytest.mark.heavy
def test_a_contract_lanes_tests_write_their_scratch_and_temporary_directory_alone(
    tmp_path: Path,
) -> None:
    root, environment, _ = moded_fixture(tmp_path)
    cache = tmp_path / "uv cache"
    # The lane's contract pytest, its collection then its run, as a landing collects (dec5949e),
    # reports where it may write; output is all it can leave.
    make_executable(
        tmp_path / "bin/uv",
        f"""#!/bin/bash
[[ "$*" == *"(contract and not billable) or cassette"* ]] || exit 0
printf %s {shlex.quote(_RAN)} > "$KEROACK_REPORT"
exec {shlex.quote(sys.executable)} -c '
import os, pathlib, tempfile
def outcome(path):
    try:
        pathlib.Path(path).write_text("kept")
        return "written"
    except OSError:
        return "refused"
print("scratch", outcome(os.path.join(os.environ["UV_CACHE_DIR"], "kept")))
print("temporary", outcome(os.path.join(tempfile.gettempdir(), "kept")))
print("checkout", outcome("kept"))
print("marked", os.environ.get("KEROACK_READ_ONLY"))
'
""",
    )
    result = run_lane_action(
        root,
        {**environment, "UV_CACHE_DIR": str(cache)},
        "test-python-contract",
        act=True,
        trigger="landing",
    )
    assert result.returncode == 0, result.stderr
    reported = result.stdout.splitlines()
    if sys.platform == "linux":
        assert reported == 2 * [
            "scratch written",
            "temporary written",
            "checkout refused",
            "marked 1",
        ]
        assert not (root / "kept").exists()
    else:
        assert "only Linux withholds writes" in result.stderr


@pytest.mark.heavy
def test_python_plan_action_exports_the_project_tools(tmp_path: Path) -> None:
    root, environment, _ = checks_fixture(tmp_path, "python-workspace", None, "rsync node go")
    values, summary = run_plan_action(root, environment, tmp_path / "output", act=False)
    lanes = json.loads(values["lanes"])
    assert [lane["id"] for lane in lanes] == ["quality-python", "quality", "test-python-contract"]
    assert next(lane for lane in lanes if lane["id"] == "quality-python")["capabilities"] == [
        *("go", "node", "python", "rsync", "uv")
    ]
    assert (
        summary == "Lanes at candidate: quality-python, quality, test-python-contract; "
        "another host runs: none\n"
    )


def rust_component(root: Path) -> None:
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text() + '\n[components.server]\npath = "server"\n', encoding="utf-8"
    )
    (root / "server").mkdir()
    (root / "server/Cargo.toml").write_text("[workspace]\n", encoding="utf-8")
    git(root, "add", "--", "server/Cargo.toml")


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("execution", "targets", "deferred"),
    [("hosted", ["ios", "linux", "web"], []), ("act", ["linux", "web"], ["build-ios"])],
)
def test_plan_names_each_lane_and_runs_them_one_at_a_time_under_act(
    tmp_path: Path, execution: str, targets: list[str], deferred: list[str]
) -> None:
    root, environment, _ = checks_fixture(
        tmp_path,
        "flutter-app",
        "ios linux web",
        modes=("contract", "heavy", "host", "e2e", "billable", "quarantine"),
    )
    rust_component(root)
    marker = root / ".keroack/project.toml"
    marker.write_text(
        marker.read_text()
        + 'modes = ["contract", "heavy", "host", "e2e", "billable", "quarantine"]\n'
    )
    plan = json.loads(
        bash(
            root / "third_party/keroack/infra/provision/packages.sh",
            *("project", "plan", "--root", root, "--execution", execution),
            cwd=root,
            env=environment,
        ).stdout
    )
    # Both parts declare every mode this fixture exercises.
    modes = ("contract", "heavy", "host", "e2e", "billable", "quarantine")
    ids = [
        "quality-flutter",
        "quality",
        *(f"build-{target}" for target in targets),
        "quality-server",
        *(lane for mode in modes for lane in (f"test-flutter-{mode}", f"test-server-{mode}")),
    ]
    assert [lane["id"] for lane in plan["lanes"]] == ids
    assert plan["deferred"] == deferred
    assert plan["expected_lanes"] == len(ids)
    assert plan["max_parallel"] == (1 if execution == "act" else len(ids))
    component = next(lane for lane in plan["lanes"] if lane["id"] == "quality-server")
    assert (component["name"], component["component"], component["path"]) == (
        "Rust (server)",
        "server",
        "server",
    )
    assert component["capabilities"] == ["jq", "rust"]
    assert all("profile" not in lane for lane in plan["lanes"])
    assert stub_job("plan")["outputs"] == {
        "lanes": "${{ steps.plan.outputs.lanes }}",
        "host-lanes": "${{ steps.plan.outputs.host-lanes }}",
        "max-parallel": "${{ steps.plan.outputs.max-parallel }}",
    }
    for job, lanes in [("lane", "lanes"), ("host-lane", "host-lanes")]:
        strategy = stub_job(job)["strategy"]
        assert strategy["max-parallel"] == "${{ fromJSON(needs.plan.outputs.max-parallel) }}"
        assert strategy["matrix"] == {"include": f"${{{{ fromJSON(needs.plan.outputs.{lanes}) }}}}"}


@pytest.mark.heavy
def test_component_lane_runs_at_its_path_with_its_env(tmp_path: Path) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "linux")
    rust_component(root)
    make_executable(
        tmp_path / "bin/cargo",
        '#!/bin/bash\n{ printf "%s\\t%s\\t%s" "$PWD" "$CARGO_INCREMENTAL" '
        '"$SCCACHE_BASEDIRS"; printf "\\t%s" "$@"; printf "\\n"; } >> "$CHECK_LOG"\n',
    )
    result = run_lane_action(root, environment, "quality-server", act=True)
    assert result.returncode == 0, result.stderr
    server, checkout = bash_pwd(root / "server"), bash_pwd(root)
    assert log.read_text(encoding="utf-8").splitlines() == [
        f"{server}\t0\t{checkout}\tfmt\t--check",
        f"{server}\t0\t{checkout}\ttest\t--workspace\t--locked\t--no-run",
        f"{server}\t0\t{checkout}\tclippy\t--workspace\t--all-targets\t--locked\t--config\t"
        'build.warnings="deny"',
        f"{server}\t0\t{checkout}\ttest\t--workspace\t--locked\t--offline\t--message-format=json",
        *(
            f"{server}\t0\t{checkout}\ttest\t--offline\t--workspace\t--locked\t--\t--list\t--ignored\t"
            + "\t".join(shlex.split(selection))
            for selection in (
                "contract_ --skip host_ --skip e2e_ --skip billable --skip quarantine_",
                "--skip contract_ --skip host_ --skip e2e_ --skip billable --skip quarantine_",
                "host_ --skip e2e_ --skip billable --skip quarantine_",
                "e2e_ --skip billable --skip quarantine_",
                "billable --skip quarantine_",
                "quarantine_ --skip billable",
            )
        ),
    ]


@pytest.mark.heavy
def test_a_lane_runs_with_its_systems_environment_and_the_commits_time(tmp_path: Path) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "linux")
    rust_component(root)
    make_executable(
        tmp_path / "bin/cargo",
        '#!/bin/bash\nprintf "%s %s %s\\n" "$TZ" "$PYTHONHASHSEED" "$SOURCE_DATE_EPOCH"'
        ' >> "$CHECK_LOG"\n',
    )
    # An empty SOURCE_DATE_EPOCH is unset; a caller's own would stand.
    result = run_lane_action(
        root, {**environment, "SOURCE_DATE_EPOCH": ""}, "quality-server", act=True
    )
    assert result.returncode == 0, result.stderr
    committed = git(root, "log", "-1", "--format=%ct").stdout.strip()
    assert log.read_text(encoding="utf-8").splitlines() == [f"UTC 0 {committed}"] * 10


@pytest.mark.heavy
@pytest.mark.parametrize("component", [False, True], ids=["standalone", "component"])
def test_rust_lane_rejects_unformatted_source_without_rewriting_it(
    tmp_path: Path, component: bool, monkeypatch: pytest.MonkeyPatch
) -> None:
    require_executable("cargo", "Cargo is not installed")
    persistent = tmp_path / "persistent cargo family"
    persistent.mkdir()
    retained = persistent / "retained"
    retained.write_text("existing cache", encoding="utf-8")
    monkeypatch.setenv("KEROACK_CACHE_CARGO_BUILD_PATH", str(persistent))
    monkeypatch.setenv("CARGO_BUILD_BUILD_DIR", str(persistent / "{workspace-path-hash}"))
    root, environment, log = checks_fixture(
        tmp_path, "flutter-app" if component else "rust-workspace", "linux" if component else None
    )
    environment.update(
        {
            name: os.environ[name]
            for name in ("CARGO_HOME", "RUSTUP_HOME", "RUSTUP_TOOLCHAIN")
            if name in os.environ
        }
    )
    build = tmp_path / "cargo-build"
    environment.update(
        {
            "KEROACK_CACHE_CARGO_BUILD_PATH": str(build),
            "CARGO_BUILD_BUILD_DIR": str(build / "{workspace-path-hash}"),
        }
    )
    if component:
        rust_component(root)
    workspace = root / "server" if component else root
    (workspace / "Cargo.toml").write_text(
        '[workspace]\nmembers = ["fixture"]\nresolver = "3"\n', encoding="utf-8"
    )
    crate = workspace / "fixture"
    (crate / "src").mkdir(parents=True)
    (crate / "Cargo.toml").write_text(
        '[package]\nname = "formatting-fixture"\nversion = "0.1.0"\nedition = "2024"\n',
        encoding="utf-8",
    )
    source = crate / "src/lib.rs"
    unformatted = b"pub fn answer()->u32{42}\n"
    source.write_bytes(unformatted)
    run(["cargo", "generate-lockfile", "--offline"], cwd=workspace, env=environment)
    lane = "quality-server" if component else "quality-rust"

    rejected = run_lane_action(root, environment, lane, act=True)
    assert rejected.returncode != 0, "Rust lane accepted valid but unformatted source"
    assert "lane: cargo fmt --check" in rejected.stderr
    assert "Diff in " in rejected.stdout
    assert "lane: cargo test" not in rejected.stderr
    assert source.read_bytes() == unformatted
    synchronized = log.read_text().splitlines() if log.exists() else []
    assert synchronized == ([] if component else ["uv\tsync\t--locked"])

    run(["cargo", "fmt"], cwd=workspace, env=environment)
    formatted = source.read_bytes()
    assert formatted != unformatted
    accepted = run_lane_action(root, environment, lane, act=True)
    assert accepted.returncode == 0, accepted.stdout + accepted.stderr
    assert source.read_bytes() == formatted
    assert set(persistent.iterdir()) == {retained}, "temporary Rust fixture grew the caller's cache"
    metadata = json.loads(
        run(
            ["cargo", "metadata", "--no-deps", "--offline", "--format-version=1"],
            cwd=workspace,
            env=environment,
        ).stdout
    )
    assert Path(metadata["build_directory"]).is_relative_to(tmp_path / "cargo-build")


# Clippy fails on any warning of the workspace's: the compiler's, and Cargo's own, such as a
# dependency no target uses, which Cargo reports from 1.100 on: that row is owed until Rust
# 1.100.0 is installed, and fails on earlier toolchains.
@pytest.mark.heavy
@pytest.mark.parametrize(
    ("answer", "dependencies", "warning"),
    [
        ("let unused = 1;\n    42", "", "unused variable: `unused`"),
        ("42", '\n[dependencies]\nunused.path = "../unused"\n', "unused dependency `unused`"),
    ],
    ids=["compiler", "cargo"],
)
def test_rust_lane_fails_on_any_warning(
    tmp_path: Path, answer: str, dependencies: str, warning: str
) -> None:
    require_executable("cargo", "Cargo is not installed")
    root, environment, _ = checks_fixture(tmp_path, "rust-workspace", None)
    environment.update(
        {
            name: os.environ[name]
            for name in ("CARGO_HOME", "RUSTUP_HOME", "RUSTUP_TOOLCHAIN")
            if name in os.environ
        }
    )
    environment["CARGO_BUILD_BUILD_DIR"] = str(tmp_path / "cargo-build")
    (root / "Cargo.toml").write_text(
        '[workspace]\nmembers = ["fixture", "unused"]\nresolver = "3"\n', encoding="utf-8"
    )
    for crate, source, manifest in (("fixture", answer, dependencies), ("unused", "42", "")):
        (root / crate / "src").mkdir(parents=True)
        (root / crate / "src/lib.rs").write_text(
            f"pub fn answer() -> u32 {{\n    {source}\n}}\n", encoding="utf-8"
        )
        (root / crate / "Cargo.toml").write_text(
            f'[package]\nname = "{crate}"\nversion = "0.1.0"\nedition = "2024"\n{manifest}',
            encoding="utf-8",
        )
    run(["cargo", "generate-lockfile", "--offline"], cwd=root, env=environment)

    result = run_lane_action(root, environment, "quality-rust", act=True)
    assert result.returncode != 0, f"Rust lane passed with {warning}"
    assert "lane: cargo clippy" in result.stderr
    assert warning in result.stderr
    assert "warnings are denied by `build.warnings` configuration" in result.stderr


@pytest.mark.heavy
def test_rust_lane_confines_set_build_paths_and_allows_empty_or_unset_build_dir(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    monkeypatch.delenv("CARGO_BUILD_BUILD_DIR", raising=False)
    for setting in ("path", "template", "empty", "unset"):
        case = tmp_path / setting
        root, environment, _ = checks_fixture(case, "flutter-app", "linux")
        rust_component(root)
        build_cache = case / "build cache with spaces"
        build_cache.mkdir()
        sibling = case / "sibling cache"
        sibling.mkdir()
        if setting in ("path", "template"):
            value = str(build_cache)
            if setting == "template":
                value += "/{workspace-path-hash}/build/{target-triple}"
            environment["CARGO_BUILD_BUILD_DIR"] = value
            environment["KEROACK_CACHE_CARGO_BUILD_PATH"] = value
        elif setting == "empty":
            environment["CARGO_BUILD_BUILD_DIR"] = ""
        environment.update(
            {
                "BUILD_WRITE_WITNESS": str(build_cache / "workspace" / "kept"),
                "SIBLING_WRITE_WITNESS": str(sibling / "kept"),
            }
        )
        make_executable(
            case / "bin/cargo",
            f"""#!/bin/bash
[[ "$*" == *" --offline"* ]] || exit 0
exec {shlex.quote(sys.executable)} -c '
import os, pathlib
def outcome(path):
    try:
        path = pathlib.Path(path)
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("kept")
        return "written"
    except OSError:
        return "refused"
print("target", outcome(os.path.join(os.environ["CARGO_TARGET_DIR"], "kept")))
print("build", outcome(os.environ["BUILD_WRITE_WITNESS"]))
print("sibling", outcome(os.environ["SIBLING_WRITE_WITNESS"]))
print("checkout", outcome("kept"))
print("marked", os.environ.get("KEROACK_READ_ONLY"))
'
""",
        )
        result = run_lane_action(root, environment, "quality-server", act=True)
        assert result.returncode == 0, f"{setting}: {result.stderr}"
        if sys.platform == "linux":
            expected_build = "written" if setting in ("path", "template") else "refused"
            assert result.stdout.splitlines() == [
                "target written",
                f"build {expected_build}",
                "sibling refused",
                "checkout refused",
                "marked 1",
            ], setting
        else:
            assert "only Linux withholds writes" in result.stderr


@pytest.mark.heavy
def test_python_light_lane_provisions_the_planned_capabilities(tmp_path: Path) -> None:
    root, environment, _ = checks_fixture(tmp_path, "python-service", None, "go node rsync")
    values, _ = run_plan_action(root, environment, tmp_path / "output", act=False)
    lanes = json.loads(values["lanes"])
    assert [lane["id"] for lane in lanes] == ["quality-python", "quality", "test-python-contract"]
    assert next(lane for lane in lanes if lane["id"] == "quality-python")["capabilities"] == [
        *("go", "node", "python", "rsync", "uv")
    ]
    action = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/actions/lane/action.yaml").read_text(encoding="utf-8")
    )
    steps = action["runs"]["steps"]
    provisions = [step for step in steps if "provision-tools" in step.get("run", "")]
    assert [step["run"] for step in provisions] == [
        'bash "$INFRA_CHECKOUT/.github/actions/provision-tools/install.sh"'
    ]
    assert all(
        step["env"]
        == {
            "INFRA_CHECKOUT": "${{ steps.pin.outputs.infra }}",
            "CAPABILITIES": "${{ join(fromJSON(inputs.entry).capabilities, ' ') }}",
            "ELEVATION": "${{ inputs.elevation }}",
        }
        for step in provisions
    )
    (installer,) = provisions
    assert not any("key" in step.get("with", {}) for step in steps)
    assert "git submodule update --init --recursive" in steps[2]["run"]
    assert steps.index(installer) == 3
    assert steps[4]["name"] == "Set the lane's environment"
    assert [step["name"] for step in steps[-2:]] == [
        "Record the lane's impact",
        "Give back what root wrote",
    ]


def python_fixture(tmp_path: Path, hooks: str = "") -> tuple[Path, dict[str, str], Path]:
    """A Python service whose uv records each call, with the given [hooks] lines and a test."""
    root, environment, _ = checks_fixture(tmp_path, "python-service", None)
    if hooks:
        marker = root / ".keroack/project.toml"
        marker.write_text(marker.read_text() + "\n[hooks]\n" + hooks, encoding="utf-8")
    (root / "tests").mkdir()
    (root / "tests/test_light.py").write_text("def test_light():\n    pass\n", encoding="utf-8")
    events = tmp_path / "bin/cache/events"
    make_executable(
        tmp_path / "bin/uv",
        '#!/bin/bash\nprintf "%s\\n" "$*" >> "$EVENTS"\n'
        '[[ "$*" != "run --locked python tools/admission.py fetch" ]] ||\n'
        '  exit "${PREPARE_STATUS:-0}"\n',
    )
    return root, {**environment, "EVENTS": str(events)}, events


@pytest.mark.heavy
@pytest.mark.parametrize("fails", [False, True])
def test_python_post_sync_hook_runs_between_sync_and_checks(tmp_path: Path, fails: bool) -> None:
    root, environment, events = python_fixture(
        tmp_path, 'post-sync = "uv run --locked python tools/admission.py fetch"\n'
    )
    result = run_lane_action(
        root,
        {**environment, "PREPARE_STATUS": "23" if fails else "0"},
        "quality",
        act=True,
        trigger="landing",
    )
    assert result.returncode == (23 if fails else 0), result.stderr
    expected = ["sync --locked", "run --locked python tools/admission.py fetch"]
    if not fails:
        expected += ["run --locked pre-commit run --all-files --show-diff-on-failure"]
    assert events.read_text().splitlines() == expected


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("preparation", "sync_status", "cleanup_status", "status"),
    [
        ("true", 0, 0, 0),
        ("false", 0, 0, 1),
        ("false | true", 0, 0, 1),
        ('echo "$UNSET_PREPARATION_VALUE"', 0, 0, 1),
        ("true", 29, 0, 29),
        ("true", 0, 31, 31),
    ],
)
@pytest.mark.parametrize("declared", [False, True])
def test_python_dependency_hook_confines_transport_and_cleans_before_post_sync(
    tmp_path: Path,
    preparation: str,
    sync_status: int,
    cleanup_status: int,
    status: int,
    declared: bool,
) -> None:
    hook = "tools/prepare-dependencies.sh" if declared else "tools/prepare-python-dependencies.sh"
    hooks = f'pre-sync = "{hook}"\n' if declared else ""
    hooks += 'post-sync = "uv run --locked python tools/admission.py fetch"\n'
    root, environment, events = python_fixture(tmp_path, hooks)
    (root / "working directory").mkdir()
    (root / "tools").mkdir(exist_ok=True)
    (root / hook).write_text(
        'printf "prepare\\t%s\\n" "$PWD" >> "$EVENTS"\n'
        'PREPARED_DIR="$PROJECT_ROOT/prepared transport"\n'
        'mkdir -- "$PREPARED_DIR"\n'
        'trap \'status=$?; rm -rf -- "$PREPARED_DIR"; '
        'printf "cleanup\\t%s\\n" "$status" >> "$EVENTS"; '
        '(exit "$CLEANUP_STATUS"); exit "$status"\' EXIT\n'
        "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=url.file:///synthetic.insteadOf\n"
        "export GIT_CONFIG_VALUE_0=https://example.invalid/source GIT_ALLOW_PROTOCOL=file\n"
        'cd -- "$PROJECT_ROOT/working directory"\n'
        f"{preparation}\n"
        'printf "prepared\\n" >> "$EVENTS"\n',
        encoding="utf-8",
    )
    # The hook's own Git transport must not outlive the sync.
    make_executable(
        tmp_path / "bin/uv",
        """#!/bin/bash
set -euo pipefail
printf 'uv' >> "$EVENTS"
printf '\\t%s' "$@" >> "$EVENTS"
printf '\\n' >> "$EVENTS"
if [[ "$1" == sync ]]; then
  [[ "$GIT_CONFIG_COUNT" == 1 && "$GIT_ALLOW_PROTOCOL" == file ]]
  [[ "$GIT_CONFIG_KEY_0" == url.file:///synthetic.insteadOf ]]
  [[ "$GIT_CONFIG_VALUE_0" == https://example.invalid/source ]]
  [[ -d "$PROJECT_ROOT/prepared transport" && "$PWD" == "$PROJECT_ROOT/working directory" ]]
  exit "$SYNC_STATUS"
fi
[[ "${GIT_CONFIG_COUNT:-}" != 1 && "$GIT_ALLOW_PROTOCOL" == https ]]
[[ ! -e "$PROJECT_ROOT/prepared transport" && "$PWD" == "$PROJECT_ROOT" ]]
""",
    )
    result = run_lane_action(
        root,
        {
            **environment,
            "PROJECT_ROOT": bash_pwd(root),
            "GIT_ALLOW_PROTOCOL": "https",
            "SYNC_STATUS": str(sync_status),
            "CLEANUP_STATUS": str(cleanup_status),
        },
        "quality",
        act=True,
        trigger="landing",
    )
    assert result.returncode == status, result.stderr
    expected = [f"prepare\t{bash_pwd(root)}"]
    if preparation == "true":
        expected += ["prepared", "uv\tsync\t--locked"]
    expected += [f"cleanup\t{sync_status if preparation == 'true' else 1}"]
    if status == 0:
        expected += [
            "uv\trun\t--locked\tpython\ttools/admission.py\tfetch",
            "uv\trun\t--locked\tpre-commit\trun\t--all-files\t--show-diff-on-failure",
        ]
    assert events.read_text().splitlines() == expected
    assert not (root / "prepared transport").exists()


@pytest.mark.heavy
@pytest.mark.parametrize("entry", ["directory", "symlink", "dangling-symlink", "fifo"])
def test_python_dependency_hook_rejects_nonregular_entries(tmp_path: Path, entry: str) -> None:
    root, environment, events = python_fixture(tmp_path)
    hook = root / "tools/prepare-python-dependencies.sh"
    hook.parent.mkdir()
    if entry == "directory":
        hook.mkdir()
    elif entry == "fifo":
        if not hasattr(os, "mkfifo"):
            pytest.skip("FIFOs are not available")
        os.mkfifo(hook)
    else:
        target = tmp_path / "target.sh"
        if entry == "symlink":
            target.write_text("exit 77\n", encoding="utf-8")
        hook.symlink_to(target)
    result = run_action(root, environment, "plan", "plan.sh", act=True)
    assert result.returncode != 0
    assert "tools/prepare-python-dependencies.sh must be a regular file" in result.stderr
    assert not events.exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("platform", "arguments"),
    [
        ("android", ["apk", "--release", "--no-pub"]),
        ("ios", ["ios", "--release", "--no-codesign", "--no-pub"]),
        ("linux", ["linux", "--release", "--no-pub"]),
        ("macos", ["macos", "--release", "--no-pub"]),
        ("web", ["web", "--release", "--no-pub"]),
        ("windows", ["windows", "--release", "--no-pub"]),
    ],
)
def test_hosted_lane_action_dispatches_fixed_releases_and_leaves_ios_unsigned(
    tmp_path: Path, platform: str, arguments: list[str]
) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", platform)
    release, version, count = lane_stamp(root)
    result = run_lane_action(root, environment, f"build-{platform}", act=False)
    assert result.returncode == 0, result.stderr
    stamp = [
        f"--build-name={release}",
        f"--build-number={count}",
        f"--dart-define=PROJECT_VERSION={version}",
    ]
    assert log.read_text(encoding="utf-8").splitlines() == [
        *SYNC,
        "\t".join(["flutter", "build", *arguments, *stamp]),
    ]


@pytest.mark.heavy
def test_flutter_build_uses_numeric_build_name_and_full_semver_dart_define(tmp_path: Path) -> None:
    """Flutter store/platform manifests need numeric MAJOR.MINOR.PATCH in --build-name while
    --dart-define=PROJECT_VERSION carries the full SemVer 2.0.0 prerelease and build metadata."""
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "linux")
    (root / "version.txt").write_text("v1.2.3-rc.1\n", encoding="utf-8")
    commit_all(root, "prerelease version")
    commit = git(root, "rev-parse", "--short", "HEAD").stdout.strip()
    count = git(root, "rev-list", "--count", "HEAD").stdout.strip()
    result = run_lane_action(root, environment, "build-linux", act=False)
    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        *SYNC,
        "\t".join(
            [
                "flutter",
                "build",
                "linux",
                "--release",
                "--no-pub",
                "--build-name=1.2.3",
                f"--build-number={count}",
                f"--dart-define=PROJECT_VERSION=1.2.3-rc.1+{commit}",
            ]
        ),
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("host", ["macos", "windows"])
def test_web_entries_run_on_another_host_than_an_unsupported_browser_host(
    tmp_path: Path, host: str
) -> None:
    root, environment, log = checks_fixture(tmp_path, "flutter-app", "web")
    commit_test_files(root, "test/a_test.dart")
    environment["CHECK_HOST"] = host
    plan = bash(
        root / "third_party/keroack/infra/provision/packages.sh",
        *("project", "plan", "--root", root, "--execution", "host"),
        cwd=root,
        env=environment,
    )
    assert "test-flutter-light-web-shard-1" in json.loads(plan.stdout)["deferred"]
    result = run_lane_action(root, environment, "quality-flutter", act=False)
    assert result.returncode == 0, result.stderr
    assert (
        "flutter\ttest\t--no-pub\t--concurrency\t4" + recorded("quality-flutter")
        in log.read_text().splitlines()
    )


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("confine", "status", "act", "shared", "kept"),
    [
        ("", 0, True, True, False),
        ("", 3, True, True, True),
        ("--read-only\0", 0, True, False, False),
        ("", 0, False, False, False),
    ],
    ids=["passes", "fails", "read-only", "hosted"],
)
def test_a_lanes_tests_write_their_temporary_files_where_docker_sees_them(
    tmp_path: Path, confine: str, status: int, act: bool, shared: bool, kept: bool
) -> None:
    """A lane that may write runs its tests with a fresh TMPDIR beneath KEROACK_DOCKER_TMP, which
    the containers they start bind at the same path, removed when the lane passes and kept when
    it fails; a read-only lane keeps its confinement's own, and a hosted run, without act, the
    runner's."""
    lane = tmp_path / "repository"
    (lane / ".cache/lanes").mkdir(parents=True)
    (tmp_path / "confine").write_text(confine, encoding="utf-8")
    docker = tmp_path / "docker"
    docker.mkdir()
    test = f'echo "tmpdir: $TMPDIR" >&2; touch "$TMPDIR/written" || true; exit {status}'
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=lane,
        env={
            "PATH": os.environ["PATH"],
            "GITHUB_ACTION_PATH": str(checked_lane_action(tmp_path)),
            "INFRA_CHECKOUT": str(tmp_path / "checked"),
            "KEROACK_ROOT": str(tmp_path),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_REPORT": ".cache/lanes/test-python-heavy.json",
            "KEROACK_IMPACT_RECORD": "",
            **({"KEROACK_DOCKER_TMP": str(docker)} if act else {}),
            "TMPDIR": str(tmp_path),
            "HOME": os.environ["HOME"],
            "SELECTED": "",
            "RUN_TESTS": "1",
            "ENTRY": json.dumps({"path": ".", "tests": [test], "report": ""}),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == status, result.stderr
    temporary = Path(re.findall(r"^tmpdir: (.*)$", result.stderr, re.MULTILINE)[0])
    assert (temporary.parent == docker) == shared
    assert (temporary / "written").exists() == kept or not shared
    assert list(docker.iterdir()) == ([temporary] if kept else [])


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("outcome", "selected", "status"),
    [(None, "", 1), ("skipped", "", 1), ("passed", "", 0), (None, "tests/test_a.py", 0)],
    ids=["none", "skipped", "passed", "selected"],
)
def test_a_lanes_whole_run_of_a_declared_mode_that_runs_no_test_fails(
    tmp_path: Path, outcome: str | None, selected: str, status: int
) -> None:
    """The lane action asks the engine, after a whole run of its tests passes, whether a mode its
    part declares ran none of them, as project run does: a selector that runs none is no pass; a
    selection of some files may hold none of the mode's."""
    checkout = tmp_path / "checkout"
    initialize_repository(
        checkout,
        {
            ".keroack/project.toml": '[project]\nschema = 1\nid = "demo"\n'
            'name = "demo"\nmodes = ["heavy"]\n',
            "pytest.ini": "[pytest]\n",
            "pyproject.toml": "",
            "uv.lock": "",
        },
    )
    (checkout / ".cache/lanes").mkdir(parents=True)
    (tmp_path / "confine").touch()
    tests = [{"id": "tests/test_a.py::test_x", "outcome": outcome}] if outcome else []
    written = json.dumps({"tests": tests, "flaky": []})
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=checkout,
        env={
            "PATH": os.environ["PATH"],
            "HOME": os.environ["HOME"],
            "GITHUB_ACTION_PATH": str(REPOSITORY_ROOT / ".github/actions/lane"),
            "INFRA_CHECKOUT": str(REPOSITORY_ROOT),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_ROOT": str(checkout),
            "KEROACK_REPORT": ".cache/lanes/test-python-heavy.json",
            "KEROACK_IMPACT_RECORD": "",
            "SELECTED": selected,
            "RUN_TESTS": "1",
            "ENTRY": json.dumps(
                {
                    "id": "test-python-heavy",
                    "path": ".",
                    "tests": [f'printf %s {shlex.quote(written)} > "$KEROACK_REPORT"'],
                    "report": "",
                }
            ),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == status, result.stderr
    assert ("ran no test" in result.stderr) == bool(status), result.stderr


@pytest.mark.heavy
def test_infra_supplies_node_to_the_heavy_lanes_that_verify_its_report() -> None:
    planned = run(
        [
            HOST_ENGINE,
            "project",
            "plan",
            "--root",
            REPOSITORY_ROOT,
            "--execution",
            "hosted",
            "--host",
            "linux",
        ],
        cwd=REPOSITORY_ROOT,
    )
    capabilities = {
        lane["id"]: lane["capabilities"] for lane in json.loads(planned.stdout)["lanes"]
    }
    for lane in ("test-python-heavy", "test-engine-heavy"):
        assert "node" in capabilities[lane], lane


@pytest.mark.heavy
@pytest.mark.skipif(sys.platform != "linux", reason="the Node lane targets Linux")
@pytest.mark.parametrize("execution", ["hosted", "act"])
@pytest.mark.parametrize(
    ("name", "selected", "run_tests", "outcome", "status"),
    [
        ("light", "", True, [], 1),
        ("heavy: first", "", True, [{"id": "ui/heavy: first", "outcome": "passed"}], 0),
        ("light", "a.test.mjs", True, [], 0),
        ("light", "", False, [], 0),
    ],
    ids=["whole-empty", "whole-one", "file-empty", "resolved-none"],
)
def test_declared_node_lane_action_counts_only_native_cases(
    tmp_path: Path,
    execution: str,
    name: str,
    selected: str,
    run_tests: bool,
    outcome: list[dict[str, str]],
    status: int,
) -> None:
    checkout = tmp_path / "checkout"
    initialize_repository(
        checkout,
        {
            ".keroack/project.toml": '[project]\nschema = 1\nid = "demo"\nname = "demo"\n'
            '[components.ui]\npath = "ui"\nmodes = ["heavy"]\n',
            "ui/package.json": "{}",
            "ui/package-lock.json": '{"lockfileVersion":3}',
            "ui/a.test.mjs": f"import test from 'node:test'; test({json.dumps(name)}, () => {{}});",
            "ui/b.test.mjs": "import test from 'node:test'; test('light second', () => {});",
        },
    )
    planned = run(
        [HOST_ENGINE, "project", "plan", "--root", checkout, "--execution", execution], cwd=checkout
    )
    entry = next(
        lane for lane in json.loads(planned.stdout)["lanes"] if lane["id"] == "test-ui-heavy"
    )
    report = checkout / ".cache/lanes/test-ui-heavy.json"
    report.parent.mkdir(parents=True)
    (tmp_path / "confine").touch()
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=checkout / "ui",
        env={
            "PATH": os.environ["PATH"],
            "HOME": os.environ["HOME"],
            "INFRA_CHECKOUT": str(REPOSITORY_ROOT),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_ROOT": str(checkout),
            "KEROACK_REPORT": str(report),
            "KEROACK_IMPACT_RECORD": "",
            "SELECTED": selected,
            "RUN_TESTS": "1" if run_tests else "0",
            "ENTRY": json.dumps(entry),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == status, (result.stderr, result.stdout)
    assert ("ran no test" in result.stderr) == bool(status), result.stderr
    assert not report.with_suffix(".json.raw").exists()
    if run_tests:
        assert json.loads(report.read_text(encoding="utf-8")) == {
            "tests": outcome,
            "flaky": [],
            "complete": True,
            "build": "passed",
            "test_exits": [0],
        }
    else:
        assert not report.exists()


@pytest.mark.heavy
@pytest.mark.skipif(sys.platform != "linux", reason="Linux execve bounds each environment string")
@pytest.mark.parametrize(
    "workflow",
    ["scaffold/templates/base/.github/workflows/quality.yaml", ".github/workflows/ci.yaml"],
)
@pytest.mark.parametrize(
    ("which", "lane_result", "host_result"),
    [("lanes", "success", "skipped"), ("host-lanes", "skipped", "success")],
)
def test_aggregate_does_not_export_the_native_matrix_through_exec_environment(
    workflow: str, which: str, lane_result: str, host_result: str
) -> None:
    step = yaml.safe_load((REPOSITORY_ROOT / workflow).read_text())["jobs"]["quality"]["steps"][0]
    page_size = os.sysconf("SC_PAGESIZE")
    matrix = json.dumps(
        [{"id": f"quality-part-{number}", "run": "x" * page_size} for number in range(80)],
        separators=(",", ":"),
    )
    assert len(matrix.encode()) > 32 * page_size
    plans = {"lanes": "[]", "host-lanes": "[]", which: matrix}
    values = {
        "${{ needs.plan.result }}": "success",
        "${{ needs.lane.result }}": lane_result,
        "${{ needs.host-lane.result }}": host_result,
    }
    # Actions' native outputs and equality predicates for this explicit public fixture context.
    for family, planned in plans.items():
        values[f"${{{{ needs.plan.outputs.{family} }}}}"] = planned
        values[f"${{{{ needs.plan.outputs.{family} == '[]' }}}}"] = str(planned == "[]").lower()
    environment = {name: values[expression] for name, expression in step["env"].items()}
    launch_errno: int | None = None
    result = None
    try:
        result = subprocess.run(
            ["bash", "-ec", step["run"]],
            env={"PATH": os.defpath, "LANG": "C.UTF-8", **environment},
            capture_output=True,
            text=True,
            check=False,
        )
    except OSError as error:
        launch_errno = error.errno
    assert launch_errno != errno.E2BIG, "aggregate must not export a matrix-sized environment value"
    assert result is not None, "aggregate command must launch"
    assert result.returncode == 0, result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("declared", "exits", "expected", "status"),
    [
        (79, [79, 79], [79, 79], 0),
        (79, [0, 79], [0, 79], 0),
        (79, [79, 23, 79], [79, 23], 23),
        (None, [79, 0], [79], 79),
        (78, [79, 0], [79], 79),
    ],
)
def test_lane_action_preserves_original_test_command_exits(
    tmp_path: Path, declared: int | None, exits: list[int], expected: list[int], status: int
) -> None:
    (tmp_path / "confine").touch()
    report = tmp_path / "report.json"
    entry: dict[str, Any] = {
        "path": "component",
        "tests": [f'echo event >> "$KEROACK_REPORT.raw"; exit {code}' for code in exits],
        "report": '{tests: [], flaky: [], complete: true, build: "passed"}',
    }
    if declared is not None:
        entry["no_tests_exit"] = declared
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=tmp_path,
        env={
            "PATH": os.environ["PATH"],
            "GITHUB_ACTION_PATH": str(REPOSITORY_ROOT / ".github/actions/lane"),
            "INFRA_CHECKOUT": str(REPOSITORY_ROOT),
            "KEROACK_ROOT": str(tmp_path),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_REPORT": str(report),
            "KEROACK_IMPACT_RECORD": "",
            "SELECTED": "test/selected",
            "RUN_TESTS": "1",
            "ENTRY": json.dumps(entry),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    actual = json.loads(report.read_text())
    assert actual.get("test_exits") == expected, "the owner lost original command exits"
    assert result.returncode == status, result.stderr
    assert actual["complete"] is True
    assert actual["build"] == "passed"
    assert not report.with_suffix(".json.raw").exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("step_name", "extra_env"),
    [
        ("Collect the lane's tests", {}),
        ("Select the lane's tests", {"BASE": ""}),
        ("Run the lane's tests", {"SELECTED": "", "RUN_TESTS": "1"}),
    ],
)
@pytest.mark.parametrize(
    ("entry_execution", "mode_env", "want_execution", "want_status"),
    [
        ("estate", {"KEROACK_EXECUTION": "hosted", "ACT": "true"}, "estate", 1),
        ("hosted", {"KEROACK_EXECUTION": "estate"}, "hosted", 0),
        (None, {"KEROACK_EXECUTION": "estate"}, None, 1),
        (None, {"KEROACK_EXECUTION": "estate", "ACT": "true"}, None, 0),
        (None, {}, None, 0),
    ],
)
def test_lane_action_passes_execution_to_every_replanner(
    tmp_path: Path,
    step_name: str,
    extra_env: dict[str, str],
    entry_execution: str | None,
    mode_env: dict[str, str],
    want_execution: str | None,
    want_status: int,
) -> None:
    checkout = tmp_path / "checkout"
    initialize_repository(
        checkout,
        {
            ".keroack/project.toml": '[project]\nschema = 1\nid = "demo"\n'
            'name = "demo"\nmodes = ["contract", "host"]\n',
            "pytest.ini": "[pytest]\n",
            "pyproject.toml": "",
            "uv.lock": "",
            "tests/test_a.py": "# pytest.mark.host\n",
        },
    )
    action = tmp_path / "wrapped/.github/actions/lane"
    action.mkdir(parents=True)
    (tmp_path / "wrapped/provision").mkdir()
    invoked = tmp_path / "invoked.log"
    make_executable(
        tmp_path / "wrapped/provision/packages.sh",
        f'#!/bin/bash\nprintf "%s\\n" "$*" >> {shlex.quote(str(invoked))}\n'
        f'exec bash {shlex.quote(str(REPOSITORY_ROOT / "provision/packages.sh"))} "$@"\n',
    )
    (checkout / ".cache/lanes").mkdir(parents=True)
    (tmp_path / "confine").touch()
    output_file = tmp_path / "github_output"
    output_file.touch()
    written = json.dumps(
        {"tests": [{"id": "tests/test_a.py::test_x", "outcome": "passed"}], "flaky": []}
    )
    base_rev = subprocess.check_output(
        ["git", "-C", checkout, "rev-parse", "HEAD"], text=True
    ).strip()
    write_report = f'printf %s {shlex.quote(written)} > "$KEROACK_REPORT"'
    entry: dict[str, Any] = {
        "id": "test-python-host",
        "path": ".",
        "trigger": "candidate",
        "base": base_rev,
        "tests": [f'[[ -z "${{KEROACK_REPORT:-}}" ]] || {write_report}'],
        "report": "",
    }
    if entry_execution is not None:
        entry["execution"] = entry_execution
    step_env: dict[str, str] = {
        "PATH": os.environ["PATH"],
        "HOME": os.environ["HOME"],
        "GITHUB_ACTION_PATH": str(action),
        "INFRA_CHECKOUT": str(tmp_path / "wrapped"),
        "GITHUB_OUTPUT": str(output_file),
        "RUNNER_TEMP": str(tmp_path),
        "KEROACK_ROOT": str(checkout),
        "KEROACK_REPORT": ".cache/lanes/test-python-host.json",
        "KEROACK_IMPACT_RECORD": "",
        "ENTRY": json.dumps(entry),
        "LANE": "test-python-host",
        "TRIGGER": "candidate",
        **({"EXECUTION": entry_execution} if entry_execution is not None else {}),
        **{k: (base_rev if k == "BASE" else v) for k, v in extra_env.items()},
        **mode_env,
    }
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step(step_name)],
        cwd=checkout,
        env=step_env,
        capture_output=True,
        text=True,
        check=False,
    )
    calls = invoked.read_text()
    if want_execution is not None:
        assert f"--execution {want_execution}" in calls, calls
    else:
        assert "--execution" not in calls, calls
    assert result.returncode == want_status, result.stderr
    if want_status != 0:
        assert "planned here" in result.stderr, result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("job_name", "starter", "platforms", "output_key"),
    [
        ("dart-template", "dart-tui", "linux", "target"),
        ("flutter-template-quality", "flutter-app", "web", "light"),
        ("flutter-template-build", "flutter-app", "linux", "target"),
    ],
)
def test_ci_template_plan_and_lane_action_share_execution_and_confinement(
    tmp_path: Path, job_name: str, starter: str, platforms: str, output_key: str
) -> None:
    """Each template job in ci.yaml plans under KEROACK_EXECUTION, stamps execution on ENTRY, and
    keeps confinement and lane replanners aligned even if replanner env differs."""
    template_dir = {"dart-tui": "dart-template", "flutter-app": "flutter-template"}[starter]
    fixture_root, base_env, _ = checks_fixture(tmp_path / "fixture", starter, platforms)
    commit_test_files(fixture_root, "test/a_test.dart")
    runner_temp = tmp_path / "runner_temp"
    runner_temp.mkdir()
    project = runner_temp / template_dir
    os.rename(fixture_root, project)
    workspace = project / "third_party/keroack/infra"
    job = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"][
        job_name
    ]
    plan_run = next(step["run"] for step in job["steps"] if step.get("id") == "lanes")

    planned_entries: dict[str, dict[str, Any]] = {}
    for execution, env_extra in (("estate", {"KEROACK_EXECUTION": "estate"}), ("hosted", {})):
        out = tmp_path / f"{execution}.out"
        out.write_text("")
        res = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", plan_run],
            cwd=workspace,
            env={
                **base_env,
                "RUNNER_TEMP": str(runner_temp),
                "RUNNER_OS": "Linux",
                "PLATFORM": platforms,
                "GITHUB_OUTPUT": str(out),
                **env_extra,
            },
            capture_output=True,
            text=True,
            check=False,
        )
        assert res.returncode == 0, res.stderr
        entries = {
            k: json.loads(v)
            for k, v in (line.split("=", 1) for line in out.read_text().splitlines())
        }
        planned_entries[execution] = entries[output_key]
        assert entries[output_key].get("execution") == execution, entries[output_key]

    estate_entry = planned_entries["estate"]
    hosted_entry = planned_entries["hosted"]
    if "confine" in estate_entry:
        assert estate_entry["confine"].get("read_only") is True
        assert "offline" not in estate_entry["confine"]
    if "confine" in hosted_entry:
        assert hosted_entry["confine"].get("offline") is True

    # Run Confine, Collect, Select through the lane action with ESTATE entry while env says hosted.
    lane_out = tmp_path / "lane.out"
    lane_out.write_text("")
    lane_env = {
        **base_env,
        "HOME": os.environ["HOME"],
        "KEROACK_EXECUTION": "hosted",
        "GITHUB_ACTION_PATH": str(workspace / ".github/actions/lane"),
        "INFRA_CHECKOUT": str(workspace),
        "GITHUB_OUTPUT": str(lane_out),
        "RUNNER_TEMP": str(runner_temp),
        "KEROACK_ROOT": str(project),
        "KEROACK_REPORT": ".cache/lanes/report.json",
        "KEROACK_IMPACT_RECORD": "",
        "ENTRY": json.dumps(estate_entry),
        "LANE": estate_entry["id"],
        "TRIGGER": estate_entry["trigger"],
        "BASE": estate_entry.get("base", ""),
        "EXECUTION": estate_entry.get("execution", ""),
    }
    for step_name in (
        "Confine the lane's tests",
        "Collect the lane's tests",
        "Select the lane's tests",
    ):
        step_res = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", lane_step(step_name)],
            cwd=project,
            env=lane_env,
            capture_output=True,
            text=True,
            check=False,
        )
        assert step_res.returncode in (0, 3), f"{step_name}: {step_res.stderr}"
    confine_words = (runner_temp / "confine").read_bytes().split(b"\x00")
    assert b"--network" not in confine_words, confine_words


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("driver", "planned_confine", "want_confine"),
    [
        pytest.param(
            "engine", {"read_only": True, "writable": ["scratch"]}, {"read_only": True}, id="estate"
        ),
        pytest.param(
            "engine",
            {"read_only": True, "offline": True, "writable": ["scratch"]},
            {"read_only": True, "offline": True},
            id="hosted",
        ),
        pytest.param("engine", {"offline": True}, {"offline": True}, id="offline-only"),
        pytest.param("engine", None, None, id="unconfined"),
        pytest.param(
            "unsupported",
            {"read_only": True, "offline": True, "writable": ["scratch"]},
            {"read_only": False, "offline": False},
            id="unsupported",
        ),
        pytest.param(
            "ignoring",
            {"read_only": True, "offline": True, "writable": ["scratch"]},
            None,
            id="ignoring-shim",
        ),
    ],
)
def test_lane_action_records_confine_as_it_ran(
    tmp_path: Path,
    driver: str,
    planned_confine: dict[str, Any] | None,
    want_confine: dict[str, bool] | None,
) -> None:
    action = tmp_path / "wrapped/.github/actions/lane"
    action.mkdir(parents=True)
    (tmp_path / "wrapped/provision").mkdir()
    (tmp_path / "scratch").mkdir()
    if driver == "engine":
        body = f'#!/bin/bash\nexec {shlex.quote(str(REPOSITORY_ROOT / HOST_ENGINE))} "$@"\n'
    elif driver == "unsupported":
        body = (
            "#!/bin/bash\n"
            'if [[ "${1:-}" == confine ]]; then\n'
            '  if [[ -n "${KEROACK_CONFINE_REPORT:-}" ]]; then\n'
            '    printf \'{"offline":false,"read_only":false}\' > "$KEROACK_CONFINE_REPORT"\n'
            "  fi\n"
            '  while [[ "$1" != -- ]]; do shift; done; shift; exec "$@"\n'
            "fi\n"
            "exit 0\n"
        )
    else:
        body = (
            "#!/bin/bash\n"
            'if [[ "${1:-}" == confine ]]; then\n'
            '  while [[ "$1" != -- ]]; do shift; done; shift; exec "$@"\n'
            "fi\n"
            "exit 0\n"
        )
    make_executable(tmp_path / "wrapped/provision/packages.sh", body)
    report = tmp_path / "report/lane.json"
    written = json.dumps({"tests": [{"id": "a", "outcome": "passed"}], "flaky": []})
    entry: dict[str, Any] = {
        "id": "quality-python",
        "path": ".",
        "tests": [f'printf %s {shlex.quote(written)} > "$KEROACK_REPORT"'],
        "report": "",
    }
    if planned_confine is not None:
        entry["confine"] = planned_confine
    env = {
        "PATH": os.environ["PATH"],
        "GITHUB_ACTION_PATH": str(action),
        "INFRA_CHECKOUT": str(tmp_path / "wrapped"),
        "KEROACK_ROOT": str(tmp_path),
        "RUNNER_TEMP": str(tmp_path),
        "KEROACK_REPORT": str(report),
        "KEROACK_IMPACT_RECORD": "",
        "SELECTED": "tests/test_a.py",
        "RUN_TESTS": "1",
        "ENTRY": json.dumps(entry),
    }
    confine_step = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Confine the lane's tests")],
        cwd=tmp_path,
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert confine_step.returncode == 0, confine_step.stderr
    run_step = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=tmp_path,
        env=env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert run_step.returncode == 0, run_step.stderr
    recorded = json.loads(report.read_text(encoding="utf-8"))
    assert recorded["test_exits"] == [0]
    if want_confine is None:
        assert "confine" not in recorded
    else:
        assert recorded.get("confine") == want_confine


@pytest.mark.heavy
def test_estate_python_selection_reaches_the_lane_action_as_literal_arguments(
    tmp_path: Path,
) -> None:
    root, environment, _ = checks_fixture(tmp_path, "python-workspace", None, modes=("heavy",))
    entries, planned = planned_lanes(
        root, {**environment, "KEROACK_EXECUTION": "estate"}, act=False
    )
    assert planned.returncode == 0, planned.stderr
    entry = next(entry for entry in entries if entry["id"] == "test-python-heavy")
    assert len(entry["tests"]) == 1
    invocation = entry["tests"][0]
    assert "{selected}" in invocation
    identities = [
        "tests/test_a space.py",
        "tests/test_it's.py",
        "tests/test_$(touch injected).py",
        "tests/test_a; touch injected; echo x.py",
    ]
    captured = tmp_path / "arguments"
    make_executable(
        tmp_path / "bin/uv", '#!/bin/bash\nprintf "%s\\0" "$@" > "$CAPTURED_ARGUMENTS"\n'
    )
    (tmp_path / "confine").touch()
    result = subprocess.run(
        ["bash", "-euo", "pipefail", "-c", lane_step("Run the lane's tests")],
        cwd=root,
        env={
            **environment,
            "GITHUB_ACTION_PATH": str(REPOSITORY_ROOT / ".github/actions/lane"),
            "INFRA_CHECKOUT": str(REPOSITORY_ROOT),
            "RUNNER_TEMP": str(tmp_path),
            "KEROACK_ROOT": str(root),
            "KEROACK_REPORT": str(tmp_path / "report.json"),
            "KEROACK_IMPACT_RECORD": "",
            "SELECTED": shlex.join(identities),
            "RUN_TESTS": "1",
            "ENTRY": json.dumps(entry),
            "CAPTURED_ARGUMENTS": str(captured),
        },
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    fixed_arguments = shlex.split(invocation.split("{selected}", 1)[0])[1:]
    assert captured.read_bytes().split(b"\0") == [
        *(argument.encode() for argument in [*fixed_arguments, *identities]),
        b"",
    ], "the accepted plan must deliver each selected identity as one literal argument"
    assert not (root / "injected").exists()


def _canonical_submodule_consumer(tmp_path: Path) -> tuple[Path, dict[str, str], str]:
    """A consumer with a canonical submodule checkout of Infra and a fake packages.sh/uv."""
    upstream = tmp_path / "infra-upstream"
    files = {
        relative: (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")
        for relative in (
            ".github/actions/provision-tools/install.sh",
            "provision/catalog.json",
            "scaffold/templates/registry.toml",
            "tools/pytest/keroack_pytest_modes.py",
        )
    }
    files["provision/packages.sh"] = (
        '#!/bin/bash\nprintf "%s\\n" "$*" >> "${CONSUMER_ENGINE_LOG:-/dev/null}"\n'
        f'exec "{posix(REPOSITORY_ROOT / HOST_ENGINE)}" '
        '--infra "$(cd "${0%/*}/.." && pwd -P)" "$@"\n'
    )
    initialize_repository(upstream, files)
    (upstream / "provision/packages.sh").chmod(0o755)
    git(upstream, "add", "-A")
    git(upstream, "commit", "-qm", "upstream pin", "--allow-empty")
    pin = git(upstream, "rev-parse", "HEAD").stdout.strip()

    root = tmp_path / "consumer"
    initialize_repository(
        root,
        {
            ".keroack/project.toml": '[project]\nschema = 1\nname = "consumer-app"\n',
            "pyproject.toml": '[project]\nname = "consumer-app"\nversion = "0.1.0"\n',
            "uv.lock": "version = 1\n",
            "tests/test_a.py": "def test_a():\n    pass\n",
            "version.txt": "v0.1.0\n",
            ".gitignore": ".cache/\n.venv/\n",
        },
    )
    git(
        root,
        "submodule",
        "add",
        "-q",
        "--name",
        "keroack/infra",
        "--",
        posix(upstream),
        "third_party/keroack/infra",
    )
    git(
        root,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    git(root, "add", ".gitmodules")
    git(root, "commit", "-qm", "canonical consumer")
    bin_dir = tmp_path / "tools"
    bin_dir.mkdir()
    make_executable(bin_dir / "uv", "#!/bin/bash\nexit 0\n")
    env = {
        "PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}",
        "CONSUMER_ENGINE_LOG": str(tmp_path / "consumer-engine.log"),
    }
    return root, env, pin


def _eval_action_expr(
    value: str,
    *,
    entry: dict[str, Any],
    inputs: dict[str, str],
    steps: dict[str, dict[str, str]],
    workspace: Path,
    action_ref: str,
) -> str:
    def replace(match: re.Match[str]) -> str:
        expr = match[0].removeprefix("${{ ").removesuffix(" }}")
        if expr == "github.workspace":
            return str(workspace)
        if expr == "github.action_ref":
            return action_ref
        if expr.startswith("inputs."):
            return inputs.get(expr.removeprefix("inputs."), "")
        if expr == "fromJSON(inputs.entry).tests[0]":
            return next(iter(entry.get("tests", [])), "")
        if expr.startswith("fromJSON(inputs.entry)."):
            cur: Any = entry
            for part in expr.removeprefix("fromJSON(inputs.entry).").split("."):
                cur = cur.get(part, "") if isinstance(cur, dict) else ""
            return str(cur)
        if expr == "join(fromJSON(inputs.entry).capabilities, ' ')":
            return " ".join(entry.get("capabilities", []))
        if expr == "!fromJSON(inputs.entry).blocking":
            return str(not entry.get("blocking", True)).lower()
        if expr.startswith("steps.") and ".outputs." in expr:
            step_id, _, key = expr.removeprefix("steps.").partition(".outputs.")
            return steps.get(step_id, {}).get(key, "")
        return ""

    return re.sub(r"\$\{\{ [^}]* \}\}", replace, value)


def _run_composite_action(
    action_dir: Path,
    *,
    workspace: Path,
    env: dict[str, str],
    action_ref: str,
    inputs: dict[str, str] | None = None,
    entry: dict[str, Any] | None = None,
    stop_after: str | None = None,
) -> tuple[int, str, str, dict[str, str]]:
    definition = yaml.safe_load((action_dir / "action.yaml").read_text(encoding="utf-8"))
    if entry is None and inputs and "entry" in inputs:
        entry = json.loads(inputs["entry"])
    resolved_inputs = {
        k: _eval_action_expr(
            str(v.get("default", "")),
            entry=entry or {},
            inputs=inputs or {},
            steps={},
            workspace=workspace,
            action_ref=action_ref,
        )
        for k, v in definition.get("inputs", {}).items()
    }
    if inputs:
        resolved_inputs.update(inputs)
    runner_temp = workspace.parent / f"temp-{action_dir.name}"
    runner_temp.mkdir(exist_ok=True)
    github_env = runner_temp / "github.env"
    github_path = runner_temp / "github.path"
    github_env.write_text("", encoding="utf-8")
    github_path.write_text("", encoding="utf-8")
    step_outputs: dict[str, dict[str, str]] = {}
    all_stdout, all_stderr = "", ""
    base_env = outside_the_run(os.environ)
    for idx, step in enumerate(definition["runs"]["steps"]):
        if "run" not in step:
            continue
        cond = step.get("if", "")
        if cond == "fromJSON(inputs.entry).tests[0]" and not (entry or {}).get("tests"):
            continue
        if cond == "steps.select.outputs.record != ''" and not step_outputs.get("select", {}).get(
            "record"
        ):
            continue
        if cond.startswith("always()"):
            continue
        if step["name"] == "Synchronize the lane":
            continue
        out_file = runner_temp / f"step-{idx}.out"
        out_file.write_text("", encoding="utf-8")
        cwd = Path(
            _eval_action_expr(
                step.get("working-directory", "${{ github.workspace }}"),
                entry=entry or {},
                inputs=resolved_inputs,
                steps=step_outputs,
                workspace=workspace,
                action_ref=action_ref,
            )
        )
        step_env = {
            **base_env,
            **env,
            **github_file(github_env),
            "GITHUB_ACTIONS": "true",
            "GITHUB_ACTION_PATH": str(action_dir),
            "GITHUB_WORKSPACE": str(workspace),
            "GITHUB_ENV": str(github_env),
            "GITHUB_OUTPUT": str(out_file),
            "GITHUB_PATH": str(github_path),
            "RUNNER_TEMP": str(runner_temp),
            **{
                k: _eval_action_expr(
                    str(v),
                    entry=entry or {},
                    inputs=resolved_inputs,
                    steps=step_outputs,
                    workspace=workspace,
                    action_ref=action_ref,
                )
                for k, v in step.get("env", {}).items()
            },
        }
        proc = subprocess.run(
            ["bash", "-eo", "pipefail", "-c", step["run"]],
            cwd=cwd,
            env=step_env,
            capture_output=True,
            text=True,
            check=False,
        )
        all_stdout += proc.stdout
        all_stderr += proc.stderr
        if "id" in step:
            step_outputs[step["id"]] = github_file(out_file)
        if proc.returncode:
            return proc.returncode, all_stdout, all_stderr, {}
        if stop_after and step["name"] == stop_after:
            break
    declared_outputs = {
        name: _eval_action_expr(
            decl["value"],
            entry=entry or {},
            inputs=resolved_inputs,
            steps=step_outputs,
            workspace=workspace,
            action_ref=action_ref,
        )
        for name, decl in definition.get("outputs", {}).items()
    }
    return 0, all_stdout, all_stderr, declared_outputs


@contextmanager
def _watch_inotify(root: Path):
    """Native Linux inotify write-event watcher over root and its subdirectories."""
    libc = ctypes.CDLL(None, use_errno=True)
    fd = libc.inotify_init1(0o2000000 | 0o4000)  # IN_CLOEXEC | IN_NONBLOCK
    assert fd >= 0, f"inotify_init1 failed: {ctypes.get_errno()}"
    mask = (
        0x00000002
        | 0x00000004
        | 0x00000008
        | 0x00000040
        | 0x00000080
        | 0x00000100
        | 0x00000200
        | 0x00000400
        | 0x00000800
    )
    wds: dict[int, Path] = {}
    try:
        for directory in (root, *(p for p in root.rglob("*") if p.is_dir())):
            wd = libc.inotify_add_watch(fd, os.fsencode(directory), ctypes.c_uint32(mask))
            assert wd >= 0, f"inotify_add_watch({directory}): {ctypes.get_errno()}"
            wds[wd] = directory
        events: list[tuple[str, int]] = []
        yield events
        while True:
            try:
                buf = os.read(fd, 4096)
            except BlockingIOError:
                break
            if not buf:
                break
            off = 0
            while off < len(buf):
                wd, ev_mask, _, name_len = struct.unpack_from("iIII", buf, off)
                off += 16
                name = buf[off : off + name_len].rstrip(b"\x00").decode(errors="replace")
                off += name_len
                events.append((str(wds.get(wd, Path("?")) / name), ev_mask))
    finally:
        fcntl.fcntl(fd, fcntl.F_GETFD)
        os.close(fd)


def _copy_action_store(tmp_path: Path, pin: str) -> tuple[Path, Path, str]:
    """External read-only action store mirroring GitHub's _actions/<owner>/<repo>/<ref> tree."""
    action_store = tmp_path / "external-action-store/keroack/infra" / pin
    shutil.copytree(REPOSITORY_ROOT / ".github/actions", action_store / ".github/actions")
    (action_store / "provision").mkdir()
    decoy_log = tmp_path / "decoy-action-store.log"
    make_executable(
        action_store / "provision/packages.sh",
        f'#!/bin/bash\necho "ACTION STORE EXECUTED: $*" >> "{decoy_log}"\nexit 99\n',
    )
    return action_store, decoy_log, tree_digest(action_store)


@pytest.mark.heavy
@pytest.mark.parametrize("defect", ["missing", "non-gitlink", "unmerged"])
def test_plan_adapter_refuses_missing_non_gitlink_and_unmerged_entries(
    tmp_path: Path, defect: str
) -> None:
    root, env, pin = _canonical_submodule_consumer(tmp_path)
    action_store, decoy_log, before_digest = _copy_action_store(tmp_path, pin)
    if defect == "missing":
        git(root, "update-index", "--force-remove", "third_party/keroack/infra")
    elif defect == "non-gitlink":
        blob = git(root, "hash-object", "-w", "version.txt").stdout.strip()
        git(root, "update-index", "--force-remove", "third_party/keroack/infra")
        git(
            root, "update-index", "--add", "--cacheinfo", f"100644,{blob},third_party/keroack/infra"
        )
    else:
        git(root, "update-index", "--force-remove", "third_party/keroack/infra")
        subprocess.run(
            ["git", "update-index", "--index-info"],
            cwd=root,
            input=f"160000 {pin} 1\tthird_party/keroack/infra\n",
            text=True,
            check=True,
        )
    with _watch_inotify(action_store) as events:
        rc, _, stderr, outputs = _run_composite_action(
            action_store / ".github/actions/plan", workspace=root, env=env, action_ref=pin
        )
    assert rc != 0
    assert "third_party/keroack/infra requires a recorded stage-zero gitlink" in stderr
    assert events == []
    assert tree_digest(action_store) == before_digest
    assert not decoy_log.exists()
    assert not any(outputs.values())
    assert not Path(env["CONSUMER_ENGINE_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("layout", "fragment"),
    [
        ("standalone-git-dir", "registered keroack/infra submodule Git directory"),
        ("wrong-submodule-store", "registered keroack/infra submodule Git directory"),
        ("missing-commit-in-store", "holds no commit"),
        ("untracked-when-hidden", "holds changes its commit does not"),
    ],
)
def test_plan_adapter_refuses_non_canonical_submodule_layout(
    tmp_path: Path, layout: str, fragment: str
) -> None:
    root, env, pin = _canonical_submodule_consumer(tmp_path)
    action_store, decoy_log, _ = _copy_action_store(tmp_path, pin)
    infra = root / "third_party/keroack/infra"
    store = root / ".git/modules/keroack/infra"
    if layout == "standalone-git-dir":
        shutil.copytree(store, tmp_path / "standalone-git")
        (infra / ".git").unlink()
        shutil.copytree(tmp_path / "standalone-git", infra / ".git")
        git(infra, "config", "--unset", "core.worktree")
    elif layout == "wrong-submodule-store":
        alt = root / ".git/modules/wrong-store"
        shutil.copytree(store, alt)
        git(root, "config", "-f", str(alt / "config"), "core.worktree", str(infra))
        (infra / ".git").write_text("gitdir: ../../../.git/modules/wrong-store\n", encoding="utf-8")
    elif layout == "untracked-when-hidden":
        git(infra, "config", "status.showUntrackedFiles", "no")
        (infra / "untracked.txt").write_text("dirty\n", encoding="utf-8")
    else:
        upstream = tmp_path / "infra-upstream"
        git(upstream, "commit", "--allow-empty", "-qm", "unfetched commit")
        unfetched = git(upstream, "rev-parse", "HEAD").stdout.strip()
        git(root, "update-index", "--cacheinfo", f"160000,{unfetched},third_party/keroack/infra")
        pin = unfetched
    rc, _, stderr, outputs = _run_composite_action(
        action_store / ".github/actions/plan", workspace=root, env=env, action_ref=pin
    )
    assert rc != 0
    assert fragment in stderr
    assert not decoy_log.exists()
    assert not any(outputs.values())
    assert not Path(env["CONSUMER_ENGINE_LOG"]).exists()
    if layout == "untracked-when-hidden":
        entry = {"id": "quality", "pin": pin, "path": ".", "capabilities": ["jq"]}
        rc_lane, _, stderr_lane, _ = _run_composite_action(
            action_store / ".github/actions/lane",
            workspace=root,
            env=env,
            action_ref=pin,
            inputs={"entry": json.dumps(entry), "root": str(root)},
        )
        assert rc_lane != 0
        assert fragment in stderr_lane
        assert not Path(env["CONSUMER_ENGINE_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "bad_ref",
    ["0" * 40, "", "main", "v1.0.0", "1234567"],
    ids=["other-commit", "empty", "branch", "tag", "short-sha"],
)
def test_plan_and_lane_refuse_mismatching_action_ref_before_work(
    tmp_path: Path, bad_ref: str
) -> None:
    root, env, pin = _canonical_submodule_consumer(tmp_path)
    rc, _, stderr, outputs = _run_composite_action(
        REPOSITORY_ROOT / ".github/actions/plan", workspace=root, env=env, action_ref=bad_ref
    )
    want_ref_err = (
        f"the Infra action reference {bad_ref or 'unknown'} "
        f"does not match the consumer gitlink {pin}"
    )
    assert rc != 0
    assert want_ref_err in stderr
    assert not any(outputs.values())
    assert not Path(env["CONSUMER_ENGINE_LOG"]).exists()

    report = root / ".cache/lanes/quality.json"
    report.parent.mkdir(parents=True)
    report.write_text('{"tests":[]}')
    entry = {"id": "quality", "pin": pin, "path": ".", "capabilities": ["jq"]}
    rc_lane, _, stderr_lane, _ = _run_composite_action(
        REPOSITORY_ROOT / ".github/actions/lane",
        workspace=root,
        env=env,
        action_ref=bad_ref,
        inputs={"entry": json.dumps(entry), "root": str(root)},
    )
    assert rc_lane != 0
    assert want_ref_err in stderr_lane
    assert report.exists()
    assert not Path(env["CONSUMER_ENGINE_LOG"]).exists()


@pytest.mark.heavy
def test_lane_validates_inputs_root_when_different_from_workspace_and_checks_entry_pin(
    tmp_path: Path,
) -> None:
    root, env, pin = _canonical_submodule_consumer(tmp_path)
    action_store, decoy_log, before_digest = _copy_action_store(tmp_path, pin)
    other_workspace = tmp_path / "separate-workspace"
    other_workspace.mkdir()

    stale_entry = {"id": "quality", "pin": "0" * 40, "path": ".", "capabilities": ["jq"]}
    report = root / ".cache/lanes/quality.json"
    report.parent.mkdir(parents=True)
    report.write_text('{"tests":[]}')
    with _watch_inotify(action_store) as events:
        rc_bad, _, stderr_bad, _ = _run_composite_action(
            action_store / ".github/actions/lane",
            workspace=other_workspace,
            env=env,
            action_ref=pin,
            inputs={"entry": json.dumps(stale_entry), "root": str(root)},
        )
        assert rc_bad != 0
        assert (
            f"the lane was planned by Infra {'0' * 40}, not this job's pinned {pin}" in stderr_bad
        )
        assert report.exists()
        assert not Path(env["CONSUMER_ENGINE_LOG"]).exists()

        rc_plan, _, stderr_plan, outputs = _run_composite_action(
            action_store / ".github/actions/plan", workspace=root, env=env, action_ref=pin
        )
        assert rc_plan == 0, stderr_plan
        lanes = json.loads(outputs["lanes"])
        quality_entry = next(e for e in lanes if e["id"] == "quality")
        rc_ok, _, stderr_ok, _ = _run_composite_action(
            action_store / ".github/actions/lane",
            workspace=other_workspace,
            env=env,
            action_ref=pin,
            inputs={"entry": json.dumps(quality_entry), "root": str(root)},
        )
        assert rc_ok == 0, stderr_ok

    assert events == []
    assert tree_digest(action_store) == before_digest
    assert not decoy_log.exists()
    assert not list(other_workspace.iterdir())
    engine_calls = Path(env["CONSUMER_ENGINE_LOG"]).read_text(encoding="utf-8").splitlines()
    assert any(
        line.startswith("install --package-execution ci --runner-command-files --capability ")
        for line in engine_calls
    )
    assert any(line.startswith("project select") for line in engine_calls)


@pytest.mark.heavy
def test_plan_and_lane_preserve_own_infra_exception_and_check_entry_pin(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    own = tmp_path / "own-infra"
    initialize_repository(own, {"version.txt": "v0.1.0\n"})
    shutil.copytree(REPOSITORY_ROOT / ".github/actions", own / ".github/actions")
    (own / "provision").mkdir()
    git(own, "add", "-A")
    git(own, "commit", "-qm", "own infra base")
    head = git(own, "rev-parse", "HEAD").stdout.strip()

    bin_dir = tmp_path / "own-tools"
    bin_dir.mkdir()
    make_executable(bin_dir / "uv", "#!/bin/bash\nexit 0\n")
    own_log = tmp_path / "own-engine.log"
    lane_entry = (
        f'{{"id":"lint","job":"lane","platform":"linux","pin":"{head}","path":".",'
        f'"trigger":"candidate","base":"","execution":"","tools":[],"capabilities":["jq"],'
        f'"env":{{"KEROACK_REPORT":".cache/lanes/lint.json"}},"sync":[],"commands":["true"],'
        f'"tests":[],"confine":{{"read_only":false,"offline":false}},"records_impact":false,"blocking":true}}'
    )
    plan_json = (
        f'{{"execution":{{"jobs":{{"lane":{{"runs_on":"ubuntu-24.04"}}}},'
        f'"lanes":[{lane_entry}]}},"lanes":[{lane_entry}],"host_lanes":[],'
        f'"deferred":[],"max_parallel":1,"requirements":[]}}'
    )
    packages_script = f"""#!/bin/bash
set -euo pipefail
printf '%s\\n' "$*" >> "{own_log}"
case "${{1:-}}:${{2:-}}" in
  project:execution)
    printf '{{"jobs":{{"lane":{{"runs_on":"ubuntu-24.04"}}}},"lanes":[{lane_entry}]}}\\n'
    ;;
  project:plan)
    printf '%s\\n' '{plan_json}'
    ;;
  project:collect)
    ;;
  project:select)
    printf 'run=1\\nselected=\\nhooks=\\nrecord=\\ncontext=\\n'
    ;;
esac
"""
    make_executable(own / "provision/packages.sh", packages_script)
    (own / "uncommitted.txt").write_text("development wip\n", encoding="utf-8")
    env = {"PATH": f"{bin_dir}{os.pathsep}{os.environ['PATH']}"}

    rc_bad_ref, _, _, _ = _run_composite_action(
        own / ".github/actions/plan", workspace=own, env=env, action_ref="0" * 40
    )
    assert rc_bad_ref != 0

    rc_plan, _, stderr_plan, outputs = _run_composite_action(
        own / ".github/actions/plan", workspace=own, env=env, action_ref=""
    )
    assert rc_plan == 0, stderr_plan
    lanes = json.loads(outputs["lanes"])
    assert lanes
    assert lanes[0]["pin"] == head

    rc_bad_pin, _, stderr_bad_pin, _ = _run_composite_action(
        own / ".github/actions/lane",
        workspace=own,
        env=env,
        action_ref="",
        inputs={"entry": json.dumps({**lanes[0], "pin": "0" * 40}), "root": str(own)},
    )
    assert rc_bad_pin != 0
    assert (
        f"the lane was planned by Infra {'0' * 40}, not this job's pinned {head}" in stderr_bad_pin
    )

    monkeypatch.setenv("KEROACK_JOB_IMAGE_CATALOG", "synthetic-outer-marker")
    rc_lane, _, stderr_lane, _ = _run_composite_action(
        own / ".github/actions/lane",
        workspace=own,
        env=env,
        action_ref="",
        inputs={"entry": json.dumps(lanes[0]), "root": str(own)},
    )
    assert rc_lane == 0, stderr_lane
    assert "::notice::job image hook" not in stderr_lane


@pytest.mark.heavy
def test_pin_and_reuse_ignore_replacement_objects_and_preserve_submodule_index(
    tmp_path: Path,
) -> None:
    """Validation in pin.sh and quality.yaml ignores replacement objects and leaves the consumer's
    submodule index and store metadata byte-for-byte unchanged even when tracked stat caches drift.
    """
    root, env, pin = _canonical_submodule_consumer(tmp_path)
    action_store, decoy_log, _ = _copy_action_store(tmp_path, pin)
    infra = root / "third_party/keroack/infra"
    store = root / ".git/modules/keroack/infra"

    # Force a stat-cache mismatch on a tracked file so status without --no-optional-locks rewrites
    # .git/modules/keroack/infra/index.
    packages = infra / "provision/packages.sh"
    stat = packages.stat()
    os.utime(packages, ns=(stat.st_atime_ns, stat.st_mtime_ns + 5_000_000_000))
    before_store = {p.relative_to(store): p.read_bytes() for p in store.rglob("*") if p.is_file()}
    before_root_index = (root / ".git/index").read_bytes()

    rendered = _rendered_stub(pin)
    infra_step = next(
        step
        for step in rendered["jobs"]["plan"]["steps"]
        if step["name"] == "Check out the pinned Infra at its gitlink"
    )
    reuse_ok = subprocess.run(
        ["bash", "-c", infra_step["run"]],
        cwd=root,
        env={**os.environ, "INFRA_COMMIT": pin},
        capture_output=True,
        text=True,
    )
    assert reuse_ok.returncode == 0, reuse_ok.stderr
    assert {
        p.relative_to(store): p.read_bytes() for p in store.rglob("*") if p.is_file()
    } == before_store
    assert (root / ".git/index").read_bytes() == before_root_index

    rc, _, stderr, _ = _run_composite_action(
        action_store / ".github/actions/plan", workspace=root, env=env, action_ref=pin
    )
    assert rc == 0, stderr
    assert {
        p.relative_to(store): p.read_bytes() for p in store.rglob("*") if p.is_file()
    } == before_store
    assert (root / ".git/index").read_bytes() == before_root_index

    # Replacement ref masking a modified index + worktree must be refused by pin.sh and reuse check.
    packages.write_text("#!/bin/bash\necho evil\n", encoding="utf-8")
    git(infra, "add", "provision/packages.sh")
    dirty_tree = git(infra, "write-tree").stdout.strip()
    forged = git(infra, "commit-tree", dirty_tree, "-p", pin, "-m", "forged").stdout.strip()
    git(infra, "replace", pin, forged)
    assert git(infra, "status", "--porcelain=v1").stdout == ""

    rc_bad, _, stderr_bad, outputs_bad = _run_composite_action(
        action_store / ".github/actions/plan", workspace=root, env=env, action_ref=pin
    )
    assert rc_bad != 0
    assert "holds changes its commit does not" in stderr_bad
    assert not decoy_log.exists()
    assert not any(outputs_bad.values())

    reuse_bad = subprocess.run(
        ["bash", "-c", infra_step["run"]],
        cwd=root,
        env={**os.environ, "INFRA_COMMIT": pin},
        capture_output=True,
        text=True,
    )
    assert reuse_bad.returncode != 0
    assert "holds changes its commit does not" in reuse_bad.stderr


@pytest.mark.heavy
def test_plan_and_lane_run_from_external_action_store_without_writing_it(tmp_path: Path) -> None:
    root, env, pin = _canonical_submodule_consumer(tmp_path)
    action_store, decoy_log, before_digest = _copy_action_store(tmp_path, pin)

    with _watch_inotify(action_store) as events:
        rc, _, stderr, outputs = _run_composite_action(
            action_store / ".github/actions/plan", workspace=root, env=env, action_ref=pin
        )
        assert rc == 0, stderr
        lanes = json.loads(outputs["lanes"])
        quality_entry = next(e for e in lanes if e["id"] == "quality")
        rc_lane, _, stderr_lane, _ = _run_composite_action(
            action_store / ".github/actions/lane",
            workspace=root,
            env=env,
            action_ref=pin,
            inputs={"entry": json.dumps(quality_entry), "root": str(root)},
        )
        assert rc_lane == 0, stderr_lane

    assert events == []
    assert tree_digest(action_store) == before_digest
    assert not decoy_log.exists()
    engine_calls = Path(env["CONSUMER_ENGINE_LOG"]).read_text(encoding="utf-8").splitlines()
    assert any(
        line.startswith("install --package-execution ci --runner-command-files --capability ")
        for line in engine_calls
    )
    assert any(line.startswith("project plan") for line in engine_calls)
    assert any(line.startswith("project select") for line in engine_calls)


@pytest.mark.heavy
def test_pin_refuses_unsupported_argument_counts(tmp_path: Path) -> None:
    """pin.sh refuses argument counts other than 2 or 3 before inspecting any repository."""
    own = tmp_path / "own"
    initialize_repository(own, {"README.md": "own\n"})
    shutil.copytree(REPOSITORY_ROOT / ".github/actions", own / ".github/actions")
    head = git(own, "rev-parse", "HEAD").stdout.strip()
    pin_script = own / ".github/actions/pin.sh"

    not_a_repo = tmp_path / "plain-dir"
    not_a_repo.mkdir()
    for args in ([], [str(not_a_repo)], [str(own)], [str(own), head, head, "extra"]):
        bad = subprocess.run(
            ["bash", str(pin_script), *args], capture_output=True, text=True, check=False
        )
        assert bad.returncode != 0, args
        assert "expected 2 or 3 arguments" in bad.stderr, bad.stderr


@pytest.mark.heavy
def test_pin_refuses_extracted_copy_inside_other_repo_as_root(tmp_path: Path) -> None:
    """An extracted action copy nested inside another repository supplied as ROOT
    (ROOT == action_root) must be refused before admitting the own-Infra exception."""
    outer = tmp_path / "outer"
    initialize_repository(outer, {"README.md": "outer\n"})
    outer_head = git(outer, "rev-parse", "HEAD").stdout.strip()
    nested = outer / "extracted/action-copy"
    shutil.copytree(REPOSITORY_ROOT / ".github/actions", nested / ".github/actions")
    (nested / "provision").mkdir()
    decoy_log = tmp_path / "nested-decoy.log"
    make_executable(
        nested / "provision/packages.sh",
        f'#!/bin/bash\necho "DECOY EXECUTED" >> "{decoy_log}"\nexit 99\n',
    )
    rc, _, stderr, outputs = _run_composite_action(
        nested / ".github/actions/plan",
        workspace=nested,
        env={"PATH": os.environ["PATH"]},
        action_ref=outer_head,
    )
    assert rc != 0
    assert "must be a Git checkout root" in stderr
    assert not decoy_log.exists()
    assert not any(outputs.values())
