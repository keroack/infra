import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import time
import tomllib
from collections.abc import Mapping
from pathlib import Path

import pytest
import yaml

from conftest import HOST_ENGINE, REPOSITORY_ROOT, lane_confinement

TEMPLATE = REPOSITORY_ROOT / "scaffold/templates/toolchain/dart"
REGISTRY = tomllib.loads(
    (REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text(encoding="utf-8")
)
PHASES = ("setUpAll", "setUp", "test", "tearDown", "tearDownAll")
# How many browsers the web lane runs at once, as its command in the registry says.
(BROWSER_CONCURRENCY,) = [
    part
    for part in shlex.split(
        REGISTRY["toolchains"]["flutter"]["targets"]["web"]["checks"]["modes"]["light"][0]
    )
    if part.startswith("--concurrency=")
]
# Each probe's tags: a test runs in the lane of its last tag in the modes table's order.
PROBES = {
    "light": [],
    "contract": ["contract"],
    "heavy": ["heavy"],
    "host": ["host"],
    "heavy_host": ["heavy", "host"],
    "contract_host": ["contract", "host"],
    "e2e": ["e2e"],
    "billable": ["billable"],
    "both": ["heavy", "billable"],
    "quarantined": ["heavy", "quarantine"],
    "quarantined_billable": ["billable", "quarantine"],
}
BILLED = {name for name, tags in PROBES.items() if "billable" in tags}
# What each mode's lane runs, with and without the user's grant; all is every skipped test.
MODES = {
    "light": ({"light"}, {"light"}),
    "contract": ({"contract"}, {"contract"}),
    "heavy": ({"heavy"}, {"heavy"}),
    "host": ({"host", "heavy_host", "contract_host"}, {"host", "heavy_host", "contract_host"}),
    "e2e": ({"e2e"}, {"e2e"}),
    "billable": ({"billable", "both"}, {"billable", "both"}),
    "quarantine": ({"quarantined"}, {"quarantined", "quarantined_billable"}),
    "all": (set(PROBES), set(PROBES)),
}


# A mode's run only guards against a hang: Chrome's runs took over two minutes on a busy host.
RUN_LIMIT = 600
# What a stopped confine gets to end its run's processes before it is killed.
STOP_GRACE = 30


def run_in_lane(
    arguments: list[str], root: Path, environment: Mapping[str, str], limit: float = RUN_LIMIT
) -> subprocess.CompletedProcess[str]:
    """Run a mode's command, failing the test past limit. It runs under confine, which ends what
    the command leaves when asked to stop: killed instead, it left the browsers a Chrome run
    started behind."""
    confined = [str(REPOSITORY_ROOT / HOST_ENGINE), "confine", "--", *arguments]
    with subprocess.Popen(
        confined,
        cwd=root,
        env=dict(environment),
        text=True,
        encoding="utf-8",
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
    ) as process:
        try:
            stdout, stderr = process.communicate(timeout=limit)
        except subprocess.TimeoutExpired:
            process.terminate()
            try:
                stdout, stderr = process.communicate(timeout=STOP_GRACE)
            except subprocess.TimeoutExpired:
                # What a killed confine leaves holds the pipes open: read no more.
                process.kill()
                stdout, stderr = "", f"confine did not stop within {STOP_GRACE} s"
            pytest.fail(f"{shlex.join(arguments)} ran past {limit} s:\n{stdout}{stderr}")
    return subprocess.CompletedProcess(confined, process.returncode, stdout, stderr)


def running(pid: int) -> bool:
    """Whether the process lives, not as a zombie its parent has yet to reap."""
    try:
        state = Path(f"/proc/{pid}/stat").read_text(encoding="utf-8").rsplit(")", 1)[1].split()[0]
    except FileNotFoundError, IndexError:
        return False
    return state != "Z"


@pytest.mark.heavy
def test_a_lane_run_stopped_at_its_limit_leaves_nothing_running(tmp_path: Path) -> None:
    """A Chrome run past its limit was killed with its confine, and the browser it had started
    lived on: five headless Chromes ran for up to two days. Stopped, confine ends what the run
    leaves."""
    started = tmp_path / "started"
    command = f"sleep 600 >/dev/null 2>&1 & echo $! > {shlex.quote(str(started))}; wait"
    with pytest.raises(pytest.fail.Exception, match="ran past"):
        run_in_lane(["sh", "-c", command], tmp_path, os.environ, limit=2)
    leftover = int(started.read_text(encoding="utf-8"))
    deadline = time.monotonic() + 10
    while running(leftover) and time.monotonic() < deadline:
        time.sleep(0.1)
    alive = running(leftover)
    if alive:
        os.kill(leftover, 9)
    assert not alive, "the run's child outlived its stopped run"


def test_a_chrome_case_runs_at_the_lane_s_browser_concurrency(
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """The Chrome cases ran at Flutter's own concurrency, several browsers at once, where the
    lane they stand for runs one (the registry's web command), so on a busy host they ran
    heavier and slower than the lane. Found by Infra task t6adbe0b7ddc0d4."""
    commands: list[list[str]] = []

    def run(arguments: list[str], *_: object) -> subprocess.CompletedProcess[str]:
        commands.append(arguments)
        output = "".join(f"MODE_ATTEMPT:light:{p}\nMODE_PROBE:light:{p}\n" for p in PHASES)
        return subprocess.CompletedProcess(arguments, 0, output, "")

    module = sys.modules[__name__]
    monkeypatch.setattr(module, "run_in_lane", run)
    monkeypatch.setattr(module, "lane_confinement", lambda *_: [])
    monkeypatch.setattr(shutil, "which", lambda _: "/synthetic/chrome")
    test_native_modes_exclude_unselected_tests_and_billable_without_the_opt_in(
        (Path("synthetic mode package"), "flutter-chrome"), "light", None
    )
    (command,) = REGISTRY["toolchains"]["flutter"]["targets"]["web"]["checks"]["modes"]["light"]
    (concurrency,) = [part for part in shlex.split(command) if part.startswith("--concurrency=")]
    assert concurrency in commands[0]


def selector(runtime: str, mode: str, *, granted: bool, base: bool = False) -> list[str]:
    """The package:test selection of the registry's lane of mode, as the lane's bash
    expands it with or without the user's grant."""
    if mode == "light":
        return []
    if mode == "all":
        return ["--run-skipped"]
    tool = "dart" if runtime == "dart" else "flutter"
    row = REGISTRY["toolchains"][tool]["modes"][mode]
    (command,) = row["tests"]
    command = command.replace("{select}", row.get("select", ""))
    if base:
        snapshot = REPOSITORY_ROOT / "provision/internal/project/testdata/mode-selectors/base.json"
        (command,) = json.loads(snapshot.read_text(encoding="utf-8"))[tool][mode]
    printed = subprocess.run(
        [
            "bash",
            "-euo",
            "pipefail",
            "-c",
            f'function {tool}() {{ printf "%s\\0" "$@"; }}; '
            + command.removesuffix(" || [ $? -eq 79 ]").replace(" {report}", ""),
        ],
        env={"PATH": os.environ["PATH"], "KEROACK_BILLABLE_TESTS": "1" if granted else ""},
        capture_output=True,
        text=True,
        check=True,
    )
    words = printed.stdout.split("\0")[:-1]
    selection = []
    for index, word in enumerate(words):
        if word == "--run-skipped":
            selection.append(word)
        elif word in ("--tags", "--exclude-tags"):
            selection.extend(words[index : index + 2])
    return selection


@pytest.fixture(scope="module", params=["dart", "flutter-vm", "flutter-chrome"])
def mode_package(
    request: pytest.FixtureRequest, tmp_path_factory: pytest.TempPathFactory
) -> tuple[Path, str]:
    runtime = str(request.param)
    if runtime == "flutter-chrome" and sys.platform != "linux":
        pytest.skip("Flutter Chrome qualification is supported only on Linux")
    command = shutil.which("dart" if runtime == "dart" else "flutter")
    if command is None:
        pytest.skip(f"{runtime} requires its native SDK")
    chrome = shutil.which("chrome") if runtime == "flutter-chrome" else None
    if runtime == "flutter-chrome" and chrome is None:
        pytest.skip("Flutter Chrome tests require Chrome")
    root = tmp_path_factory.mktemp(f"{runtime} mode package ")
    shutil.copy2(TEMPLATE / "dart_test.yaml", root / "dart_test.yaml")
    (root / "empty-global.yaml").write_text("{}\n", encoding="utf-8")
    dependency = "test: 1.32.0"
    if runtime != "dart":
        lock = yaml.safe_load(
            (TEMPLATE.parents[1] / "starter/flutter-app/pubspec.lock").read_text(encoding="utf-8")
        )
        dependency = (
            "flutter_test:\n    sdk: flutter\n"
            f"  test_api: {lock['packages']['test_api']['version']}"
        )
    (root / "pubspec.yaml").write_text(
        "name: mode_probe\nenvironment:\n  sdk: '>=3.13.0 <4.0.0'\n"
        f"dev_dependencies:\n  {dependency}\n",
        encoding="utf-8",
    )
    test_root = root / "test"
    test_root.mkdir()
    support = test_root / "support"
    support.mkdir()
    toolchain = "dart" if runtime == "dart" else "flutter"
    shutil.copy2(
        TEMPLATE.parent / toolchain / "test/support/billable.dart", support / "billable.dart"
    )
    package = "test/test.dart" if runtime == "dart" else "flutter_test/flutter_test.dart"
    for name, tags in PROBES.items():
        annotation_import = (
            "import 'package:test_api/scaffolding.dart' show Tags;\n" if runtime != "dart" else ""
        )
        source = f"@Tags({tags})\nlibrary;\n\nimport 'package:{package}';\n{annotation_import}"
        if "billable" in tags:
            source += "import 'support/billable.dart';\n"
        source += "\nvoid main() {\n"
        for phase in PHASES:
            operation = f"    print('MODE_ATTEMPT:{name}:{phase}');\n"
            if "billable" in tags:
                operation += (
                    "    try {\n"
                    "      requireBillableTestsEnabled();\n"
                    "    } catch (error) {\n"
                    "      expect(error, isA<StateError>());\n"
                    "      expect(error.toString(), contains('Billable tests require '));\n"
                    f"      print('MODE_BLOCKED:{name}:{phase}');\n"
                    "      return;\n"
                    "    }\n"
                )
            operation += f"    print('MODE_PROBE:{name}:{phase}');\n"
            if phase == "test":
                source += "  test('guard the operation', () {\n" + operation + "  });\n"
            else:
                source += (
                    f"  group('{phase}', () {{\n"
                    f"    {phase}(() {{\n" + operation + "    });\n"
                    "    test('exercise the lifecycle callback', () {});\n"
                    "  });\n"
                )
        (test_root / f"{name}_test.dart").write_text(source + "}\n", encoding="utf-8")
    environment = {
        **os.environ,
        "DART_TEST_CONFIG": str(root / "empty-global.yaml"),
        "CI": "true",
        **({"CHROME_EXECUTABLE": chrome} if chrome is not None else {}),
    }
    result = subprocess.run(
        [command, "pub", "get", "--offline"],
        cwd=root,
        env=environment,
        text=True,
        encoding="utf-8",
        capture_output=True,
        check=False,
        timeout=120,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    return root, runtime


@pytest.mark.heavy
@pytest.mark.xdist_group("app-test-modes")
@pytest.mark.parametrize(
    ("mode", "billable_opt_in"),
    [
        pytest.param("light", None, id="light"),
        pytest.param("contract", None, id="contract"),
        pytest.param("heavy", None, id="heavy"),
        pytest.param("host", None, id="host"),
        pytest.param("e2e", None, id="e2e"),
        pytest.param("billable", "1", id="billable-opt-in"),
        pytest.param("billable", None, id="billable-without-opt-in"),
        pytest.param("billable", "true", id="billable-malformed-opt-in"),
        pytest.param("quarantine", None, id="quarantine-without-opt-in"),
        pytest.param("quarantine", "1", id="quarantine-opt-in"),
        pytest.param("all", None, id="run-skipped-without-opt-in"),
        pytest.param("all", "1", id="run-skipped-with-opt-in"),
    ],
)
def test_native_modes_exclude_unselected_tests_and_billable_without_the_opt_in(
    mode_package: tuple[Path, str], mode: str, billable_opt_in: str | None
) -> None:
    assert_native_mode_selection(mode_package, mode, billable_opt_in)


def assert_native_mode_selection(
    mode_package: tuple[Path, str],
    mode: str,
    billable_opt_in: str | None,
    *,
    exclude_heavy: bool = False,
) -> None:
    root, runtime = mode_package
    environment = {**os.environ, "DART_TEST_CONFIG": str(root / "empty-global.yaml"), "CI": "true"}
    environment.pop("KEROACK_BILLABLE_TESTS", None)
    arguments = ["dart" if runtime == "dart" else "flutter", "test", "--reporter", "expanded"]
    if runtime == "dart":
        if billable_opt_in is not None:
            environment["KEROACK_BILLABLE_TESTS"] = billable_opt_in
    else:
        # Flutter's tests read the opt-in as a define, on the VM and in Chrome alike; the
        # process environment never reaches them.
        arguments.append("--no-pub")
        environment["KEROACK_BILLABLE_TESTS"] = "1"
        if billable_opt_in is not None:
            arguments.append(f"--dart-define=KEROACK_BILLABLE_TESTS={billable_opt_in}")
    if runtime == "flutter-chrome":
        arguments.extend(["--platform", "chrome", BROWSER_CONCURRENCY])
        chrome = shutil.which("chrome")
        assert chrome is not None
        environment["CHROME_EXECUTABLE"] = chrome
    enabled = billable_opt_in == "1"
    prefix = arguments
    for base in (False,) if mode in ("light", "all") else (True, False):
        arguments = [*prefix, *selector(runtime, mode, granted=enabled, base=base)]
        selected = MODES[mode][enabled]
        if exclude_heavy:
            selected = selected.difference(name for name, tags in PROBES.items() if "heavy" in tags)
        # A mode's tests run confined as its row says; every skipped test belongs to no mode.
        if mode != "all":
            toolchain = "dart" if runtime == "dart" else "flutter"
            arguments[:0] = lane_confinement(toolchain, mode, root, environment)
        result = run_in_lane(arguments, root, environment)
        output = result.stdout + result.stderr
        assert result.returncode == (0 if selected else 79), f"{shlex.join(arguments)}\n{output}"
        expression = rf"({'|'.join(PROBES)}):(setUpAll|setUp|test|tearDownAll|tearDown)"
        attempts = re.findall("MODE_ATTEMPT:" + expression, output)
        assert set(attempts) == {(name, phase) for name in selected for phase in PHASES}, output
        blocked = set() if enabled else selected.intersection(BILLED)
        rejections = re.findall("MODE_BLOCKED:" + expression, output)
        assert set(rejections) == {(name, phase) for name in blocked for phase in PHASES}, output
        permitted = selected if enabled else selected.difference(BILLED)
        events = re.findall("MODE_PROBE:" + expression, output)
        assert set(events) == {(name, phase) for name in permitted for phase in PHASES}, output


@pytest.mark.heavy
@pytest.mark.xdist_group("app-test-modes")
def test_native_selectors_keep_configuration_exclusions(mode_package: tuple[Path, str]) -> None:
    configuration = mode_package[0] / "dart_test.yaml"
    original = configuration.read_text(encoding="utf-8")
    configuration.write_text('exclude_tags: "heavy"\n' + original, encoding="utf-8")
    try:
        for mode, grant in (("heavy", None), ("quarantine", None), ("quarantine", "1")):
            assert_native_mode_selection(mode_package, mode, grant, exclude_heavy=True)
    finally:
        configuration.write_text(original, encoding="utf-8")


@pytest.mark.heavy
@pytest.mark.xdist_group("app-test-modes")
@pytest.mark.parametrize("mode_package", ["dart", "flutter-vm"], indirect=True)
def test_native_mode_proof_matches_joined_selection(mode_package: tuple[Path, str]) -> None:
    root, runtime = mode_package
    tool = "dart" if runtime == "dart" else "flutter"
    row = REGISTRY["toolchains"][tool]
    command = row.get("mode-check", "")
    assert command, f"{tool} has no native mode-check"
    assert row.get("mode-join") == " || "
    configuration = root / "dart_test.yaml"
    original = configuration.read_text(encoding="utf-8")
    global_config = root / "empty-global.yaml"
    original_global = global_config.read_text(encoding="utf-8")
    config = yaml.safe_load(original)
    config["tags"]["auto"] = {"add_tags": ["heavy"], "skip": "configuration skip"}
    configuration.write_text(yaml.safe_dump(config), encoding="utf-8")
    source = root / "test/proof_matrix_test.dart"
    package = "test/test.dart" if tool == "dart" else "flutter_test/flutter_test.dart"
    modes = list(row["modes"])
    source.write_text(
        f"import 'package:{package}';\nvoid main() {{\n"
        + "".join(
            f"test('{a}_{b}', () {{ print('PROOF_PROBE:{a}_{b}'); }}, tags: ['{a}', '{b}']);\n"
            for a in modes
            for b in modes
        )
        + "test('own_skip', () { print('PROOF_PROBE:own_skip'); }, "
        "tags: 'heavy', skip: 'own skip');\n"
        + "test('auto', () { print('PROOF_PROBE:auto'); }, tags: 'auto');\n}\n",
        encoding="utf-8",
    )
    integration = root / "integration_test/proof_test.dart"
    if tool == "flutter":
        integration.parent.mkdir(exist_ok=True)
        integration.write_text(
            f"import 'package:{package}';\nvoid main() {{ "
            "test('integration', () { print('PROOF_INTEGRATION'); }, tags: 'heavy'); }\n",
            encoding="utf-8",
        )
    environment = {**os.environ, "DART_TEST_CONFIG": str(global_config), "CI": "true"}
    for name in (
        "KEROACK_BILLABLE_TESTS",
        "KEROACK_BILLABLE_BUDGET_USD",
        "KEROACK_BILLABLE_LEDGER",
        "KEROACK_REPORT",
        "KEROACK_IMPACT_RECORD",
        "KEROACK_IMPACT_COLLECTION_RECORD",
    ):
        environment.pop(name, None)
    selection = row["mode-join"].join(
        f"({row['modes'][mode]['select']})" for mode in ("heavy", "e2e")
    )

    def execute(selection: str) -> subprocess.CompletedProcess[str]:
        arguments = [
            *lane_confinement(tool, "light", root, environment),
            "bash",
            "-euo",
            "pipefail",
            "-c",
            command.replace("{select}", selection),
        ]
        return run_in_lane(arguments, root, environment)

    renamed: list[tuple[Path, Path]] = []
    broken = root / "test/broken_test.dart"
    try:
        combined = execute(selection)
        assert combined.returncode == 0, combined.stderr
        assert combined.stdout == selection + "\n", combined.stderr
        union = set(re.findall(r"PROOF_PROBE:([a-z0-9_]+)", combined.stderr))
        singles: set[str] = set()
        for mode in ("heavy", "e2e"):
            result = execute(row["modes"][mode]["select"])
            assert result.returncode == 0, result.stderr
            singles.update(re.findall(r"PROOF_PROBE:([a-z0-9_]+)", result.stderr))
        assert union == singles, combined.stderr
        assert {"own_skip", "auto"} <= union, combined.stderr
        configuration.write_text(
            'exclude_tags: "heavy"\n' + yaml.safe_dump(config), encoding="utf-8"
        )
        excluded = execute(selection)
        observed = set(re.findall(r"PROOF_PROBE:([a-z0-9_]+)", excluded.stderr))
        assert excluded.returncode == 0, excluded.stderr
        assert "e2e_e2e" in observed, excluded.stderr
        assert "auto" not in observed, excluded.stderr
        assert not any("heavy" in name for name in observed), excluded.stderr
        configuration.write_text(yaml.safe_dump(config), encoding="utf-8")
        for path in (root / "test").glob("*_test.dart"):
            if path.name != "light_test.dart":
                saved = path.with_suffix(".saved")
                path.rename(saved)
                renamed.append((path, saved))
        none = execute(selection)
        assert none.returncode == 0, none.stderr
        assert none.stdout == "", none.stderr
        assert "PROOF_INTEGRATION" not in none.stderr  # no proof runs integration_test/
        broken.write_text("not valid Dart ???\n", encoding="utf-8")
        load_error = execute(selection)
        assert load_error.returncode == 0, load_error.stderr
        assert load_error.stdout == selection + "\n", load_error.stderr
        assert "broken_test.dart" in load_error.stderr
        broken.unlink()
        global_config.write_text('exclude_tags: "heavy"\n', encoding="utf-8")
        no_answer = execute(selection)
        assert no_answer.returncode not in (0, 1, 79), no_answer.stderr
        assert no_answer.stdout == "", no_answer.stderr
        assert "isn't supported here" in no_answer.stderr
    finally:
        broken.unlink(missing_ok=True)
        source.unlink(missing_ok=True)
        integration.unlink(missing_ok=True)
        for path, saved in renamed:
            if saved.exists():
                saved.rename(path)
        source.unlink(missing_ok=True)
        configuration.write_text(original, encoding="utf-8")
        global_config.write_text(original_global, encoding="utf-8")


@pytest.mark.heavy
def test_native_mode_quarantine_keeps_only_the_unresolved_chrome_cases() -> None:
    node = (
        "tests/scaffold/test_app_test_modes.py::"
        "test_native_modes_exclude_unselected_tests_and_billable_without_the_opt_in"
    )

    def collect(selection: str) -> set[str]:
        result = subprocess.run(
            [
                sys.executable,
                "-m",
                "pytest",
                "--collect-only",
                "-q",
                "-n",
                "0",
                "-m",
                selection,
                node,
            ],
            cwd=REPOSITORY_ROOT,
            text=True,
            capture_output=True,
            check=False,
            timeout=60,
        )
        assert result.returncode in (0, 5), result.stdout + result.stderr
        return {line for line in result.stdout.splitlines() if line.startswith(node + "[")}

    quarantined = collect("quarantine")
    expected = {
        node + "[flutter-chrome-heavy]": ("t6adcb6452ce62c", "2026-11-07"),
        node + "[flutter-chrome-quarantine-opt-in]": ("t6adcb6452ce62c", "2026-11-07"),
        node + "[flutter-chrome-billable-malformed-opt-in]": ("t6add6235fd0958", "2026-11-08"),
        node + "[flutter-chrome-e2e]": ("t6ade18c38e1caa", "2026-11-08"),
    }
    assert quarantined == expected.keys()
    heavy = collect("heavy and not quarantine")
    assert not heavy.intersection(quarantined)
    assert len(heavy) == 32
    assert heavy.union(quarantined) == collect("heavy")
    assert len(collect("heavy")) == 36
    records = tomllib.loads(
        (REPOSITORY_ROOT / ".keroack/quarantine.toml").read_text(encoding="utf-8")
    )["tests"]
    for record in records:
        if record["id"] in expected:
            assert (record["owner"], str(record["until"])) == expected[record["id"]]


@pytest.mark.heavy
@pytest.mark.xdist_group("app-test-modes")
@pytest.mark.parametrize("mode_package", ["dart", "flutter-vm", "flutter-chrome"], indirect=True)
def test_estate_runner_excludes_deferred_tags_and_omits_mode_check(
    mode_package: tuple[Path, str],
) -> None:
    root, runtime = mode_package
    tool = "dart" if runtime == "dart" else "flutter"
    proof_lane = "verify-linux" if tool == "dart" else "quality-flutter"
    marker = root / ".keroack/project.toml"
    e2e_test = root / "test/undeclared_e2e_test.dart"
    colliding_test = root / "test/flutter test undeclared_e2e_test.dart"
    dart_config = root / "dart_test.yaml"
    original_config = dart_config.read_text(encoding="utf-8")
    created_web = runtime == "flutter-chrome" and not (root / "web/index.html").exists()
    if created_web:
        (root / "web").mkdir(exist_ok=True)
        (root / "web/index.html").write_text("", encoding="utf-8")
    package = "test/test.dart" if tool == "dart" else "flutter_test/flutter_test.dart"
    (root / ".keroack").mkdir(exist_ok=True)
    body = (
        f"import 'package:{package}';\n"
        "const _e2eTag = 'e2e';\n"
        "void main() {\n"
        "  setUpAll(() { print('E2E_SETUP_RAN'); });\n"
        "  test('const tagged', () { print('E2E_BODY_RAN'); }, tags: _e2eTag);\n"
        "  test('dual', () { print('E2E_BODY_RAN'); }, tags: ['heavy', 'e2e']);\n"
        "  test('billable', () { print('BILLABLE_BODY_RAN'); }, tags: 'billable');\n"
        "  test('quarantine', () { print('QUARANTINE_BODY_RAN'); }, tags: 'quarantine');\n"
        "}\n"
    )
    e2e_test.write_text(body, encoding="utf-8")
    if runtime != "dart":
        colliding_test.write_text(body, encoding="utf-8")
    # Override default skips so only runner --exclude-tags stops undeclared tests.
    parsed_config = yaml.safe_load(original_config)
    for deferred_tag in ("e2e", "billable", "quarantine"):
        parsed_config["tags"].setdefault(deferred_tag, {})["skip"] = False
    dart_config.write_text(yaml.safe_dump(parsed_config), encoding="utf-8")
    try:
        for modes_line in ("", 'modes = ["contract", "heavy", "host", "billable", "quarantine"]\n'):
            marker.write_text(
                f'[project]\nschema = 1\nid = "demo"\nname = "demo"\n{modes_line}', encoding="utf-8"
            )
            planned = subprocess.run(
                [
                    str(REPOSITORY_ROOT / HOST_ENGINE),
                    "--infra",
                    str(REPOSITORY_ROOT),
                    "project",
                    "plan",
                    "--root",
                    str(root),
                    "--execution",
                    "estate",
                    "--host",
                    "linux",
                ],
                capture_output=True,
                text=True,
                check=True,
            )
            lanes = json.loads(planned.stdout)["lanes"]
            if runtime == "flutter-chrome":
                targets = [
                    lane for lane in lanes if lane["id"].startswith("test-flutter-light-web-shard-")
                ]
                assert targets, lanes
            else:
                targets = [next(lane for lane in lanes if lane["id"] == proof_lane)]
            saw_light_probe = False
            last_combined = ""
            for entry in targets:
                assert entry.get("mode_check", "") == ""
                test_command = entry["tests"][0]
                if runtime == "flutter-chrome":
                    deal, invocation = test_command.split(
                        '(( ${#kept[@]} )) || exit 0; share=("${kept[@]}"); fi; ', 1
                    )
                    assert "--exclude-tags" not in deal, deal
                    assert invocation.startswith(
                        "CHROME_EXECUTABLE=chrome flutter test "
                        '--exclude-tags "e2e || billable || quarantine" '
                    ), invocation
                else:
                    assert test_command.startswith(
                        f'{tool} test --exclude-tags "e2e || billable || quarantine" '
                    ), test_command
                (root / ".cache/lanes").mkdir(parents=True, exist_ok=True)
                environment = {
                    **os.environ,
                    "DART_TEST_CONFIG": str(root / "empty-global.yaml"),
                    "CI": "true",
                    "KEROACK_BILLABLE_TESTS": "1",
                    **entry.get("env", {}),
                }
                raw_report = root / f"{environment['KEROACK_REPORT']}.raw"
                raw_report.unlink(missing_ok=True)
                result = run_in_lane(
                    [
                        *lane_confinement(
                            tool, "light", root, environment, [root / ".cache/lanes"]
                        ),
                        "bash",
                        "-euo",
                        "pipefail",
                        "-c",
                        test_command.replace("{selected}", ""),
                    ],
                    root,
                    environment,
                )
                raw_text = raw_report.read_text(encoding="utf-8") if raw_report.is_file() else ""
                combined = result.stdout + result.stderr + raw_text
                last_combined = combined
                assert result.returncode == 0, combined
                if "MODE_ATTEMPT:light:test" in combined:
                    saw_light_probe = True
                assert "E2E_SETUP_RAN" not in combined
                assert "E2E_BODY_RAN" not in combined
                assert "BILLABLE_BODY_RAN" not in combined
                assert "QUARANTINE_BODY_RAN" not in combined
            assert saw_light_probe, last_combined

        # Hosted and act keep their declaration proof unchanged.
        marker.write_text('[project]\nschema = 1\nid = "demo"\nname = "demo"\n', encoding="utf-8")
        hosted_checks: list[str] = []
        for execution in ("hosted", "act"):
            other = subprocess.run(
                [
                    str(REPOSITORY_ROOT / HOST_ENGINE),
                    "--infra",
                    str(REPOSITORY_ROOT),
                    "project",
                    "plan",
                    "--root",
                    str(root),
                    "--execution",
                    execution,
                    "--host",
                    "linux",
                ],
                capture_output=True,
                text=True,
                check=True,
            )
            entry = next(
                lane for lane in json.loads(other.stdout)["lanes"] if lane["id"] == proof_lane
            )
            assert entry.get("mode_check")
            hosted_checks.append(entry["mode_check"])
            environment = {
                **os.environ,
                "DART_TEST_CONFIG": str(root / "empty-global.yaml"),
                "CI": "true",
                **entry.get("env", {}),
            }
            proof = run_in_lane(
                [
                    *lane_confinement(tool, "light", root, environment),
                    "bash",
                    "-euo",
                    "pipefail",
                    "-c",
                    entry["mode_check"],
                ],
                root,
                environment,
            )
            assert proof.returncode != 0, proof.stdout + proof.stderr
            assert "e2e" in proof.stderr, proof.stderr
        assert hosted_checks[0] == hosted_checks[1]
    finally:
        e2e_test.unlink(missing_ok=True)
        colliding_test.unlink(missing_ok=True)
        if created_web:
            shutil.rmtree(root / "web", ignore_errors=True)
        dart_config.write_text(original_config, encoding="utf-8")
        shutil.rmtree(root / ".keroack", ignore_errors=True)


@pytest.mark.heavy
def test_node_lane_deferred_under_estate_and_mode_checked_under_hosted_and_act(
    tmp_path: Path,
) -> None:
    if shutil.which("node") is None:
        pytest.skip("node runtime unavailable")
    (tmp_path / ".keroack").mkdir()
    (tmp_path / ".keroack/project.toml").write_text(
        '[project]\nschema = 1\nid = "demo"\nname = "demo"\n\n[components.ui]\npath = "ui"\n',
        encoding="utf-8",
    )
    (tmp_path / "go.mod").write_text("module example.com/demo\n\ngo 1.27\n", encoding="utf-8")
    (tmp_path / "demo_test.go").write_text(
        'package demo\nimport "testing"\nfunc TestOk(t *testing.T) {}\n', encoding="utf-8"
    )
    (tmp_path / "ui").mkdir()
    (tmp_path / "ui/package.json").write_text('{"name":"ui"}\n', encoding="utf-8")
    (tmp_path / "ui/package-lock.json").write_text(
        '{"name":"ui","lockfileVersion":3}\n', encoding="utf-8"
    )
    (tmp_path / "ui/a.test.mjs").write_text(
        'import test from "node:test";\n'
        "const runCase = test;\n"
        'test("unit: ok", () => {});\n'
        'runCase("e2e: touches browser", () => {});\n',
        encoding="utf-8",
    )

    estate = json.loads(
        subprocess.run(
            [
                str(REPOSITORY_ROOT / HOST_ENGINE),
                "--infra",
                str(REPOSITORY_ROOT),
                "project",
                "plan",
                "--root",
                str(tmp_path),
                "--execution",
                "estate",
                "--host",
                "linux",
            ],
            capture_output=True,
            text=True,
            check=True,
        ).stdout
    )
    assert "quality-ui" not in {lane["id"] for lane in estate["lanes"]}
    assert "quality-ui" in estate["deferred"]

    for execution in ("hosted", "act"):
        other = json.loads(
            subprocess.run(
                [
                    str(REPOSITORY_ROOT / HOST_ENGINE),
                    "--infra",
                    str(REPOSITORY_ROOT),
                    "project",
                    "plan",
                    "--root",
                    str(tmp_path),
                    "--execution",
                    execution,
                    "--host",
                    "linux",
                ],
                capture_output=True,
                text=True,
                check=True,
            ).stdout
        )
        entry = next(lane for lane in other["lanes"] if lane["id"] == "quality-ui")
        assert entry.get("mode_check")
        proof = subprocess.run(
            ["bash", "-euo", "pipefail", "-c", entry["mode_check"]],
            cwd=tmp_path / "ui",
            capture_output=True,
            text=True,
            check=False,
        )
        assert proof.returncode != 0, proof.stdout + proof.stderr
        assert "ui holds a e2e test and does not declare that mode" in proof.stderr, proof.stderr
        assert "e2e: touches browser" in proof.stderr, proof.stderr
