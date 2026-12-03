import json
import os
import shlex
import shutil
import sys
from dataclasses import dataclass
from pathlib import Path

import pytest
import yaml

from conftest import (
    BASH,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    git,
    initialize_repository,
    make_executable,
    posix,
    rendered_pre_commit,
    run,
    run_lane_action,
    started_files,
)

ADAPTER = REPOSITORY_ROOT / "tools/cmd/project/run-sdk.sh"
# Frozen original hook contracts remain independent of prepared or rebased HEAD.

GIT_CONTEXT = (
    "GIT_ALTERNATE_OBJECT_DIRECTORIES",
    "GIT_CONFIG",
    "GIT_CONFIG_PARAMETERS",
    "GIT_CONFIG_COUNT",
    "GIT_OBJECT_DIRECTORY",
    "GIT_DIR",
    "GIT_WORK_TREE",
    "GIT_IMPLICIT_WORK_TREE",
    "GIT_GRAFT_FILE",
    "GIT_INDEX_FILE",
    "GIT_NO_REPLACE_OBJECTS",
    "GIT_REPLACE_REF_BASE",
    "GIT_PREFIX",
    "GIT_INTERNAL_SUPER_PREFIX",
    "GIT_SHALLOW_FILE",
    "GIT_COMMON_DIR",
    "GIT_QUARANTINE_PATH",
)
pytestmark = pytest.mark.skipif(BASH is None, reason="Bash is not installed")


@dataclass
class SdkFixture:
    application: Path
    sdk: Path
    tools: Path
    capture: Path
    environment: dict[str, str]
    sdk_head: str


def sdk_fixture(tmp_path: Path) -> SdkFixture:
    application = tmp_path / "application with spaces"
    initialize_repository(application, {"README.md": "application staged input\n"})
    sdk = tmp_path / "selected SDK with spaces"
    sdk_head = initialize_repository(sdk, {"README.md": "different SDK input\n"})
    tools = tmp_path / "selected SDK tools"
    tools.mkdir()
    # The fake SDK captures its calls in its own cache, which a read-only lane leaves writable.
    (tools / "cache").mkdir()
    capture = tools / "cache" / "SDK calls.jsonl"
    real_git = shutil.which("git")
    assert real_git is not None
    for name in ["dart", "flutter"]:
        make_executable(
            tools / name,
            f"#!{sys.executable}\n"
            + "import json, os, subprocess, sys\nfrom pathlib import Path\n"
            + f"sdk = {str(sdk)!r}\n"
            + f"context = {GIT_CONTEXT!r}\n"
            + f"result = subprocess.run([{real_git!r}, '-C', sdk, 'rev-parse', 'HEAD'],\n"
            + "    capture_output=True, text=True, check=True)\n"
            + "proof = (sys.argv[1:2] == ['test'] and '--run-skipped' in sys.argv\n"
            + "    and 'KEROACK_REPORT' not in os.environ)\n"
            + "record = {'tool': Path(sys.argv[0]).name, 'argv': sys.argv[1:],\n"
            + "    'proof': proof,\n"
            + "    'cwd': str(Path.cwd()), 'identity': result.stdout.strip(),\n"
            + "    'context_present': [key for key in context if key in os.environ],\n"
            + "    'sentinel': os.environ['SDK_SENTINEL'],\n"
            + "    'transport_protocol': os.environ.get('GIT_ALLOW_PROTOCOL'),\n"
            + "    'prepared_transport_present': (Path.cwd() / 'prepared transport').exists(),\n"
            + "    'test_config': os.environ.get('DART_TEST_CONFIG'),\n"
            + "    'chrome': os.environ.get('CHROME_EXECUTABLE')}\n"
            + "with Path(os.environ['SDK_CAPTURE']).open('a', encoding='utf-8') as stream:\n"
            + "    stream.write(json.dumps(record) + '\\n')\n"
            + "if sys.argv[1:3] == ['compile', 'exe']:\n"
            + "    output = Path(sys.argv[sys.argv.index('-o') + 1])\n"
            + "    defines = [a for a in sys.argv if a.startswith('-DPROJECT_VERSION=')]\n"
            + "    version = defines[0].split('=', 1)[1] if defines else ''\n"
            + "    output.write_text('#!/bin/bash\\n[[ \"${1:-}\" != --version ]] || '\n"
            + "        f'printf \"%s\\\\n\" {version!r}\\nexit 0\\n')\n"
            + "    output.chmod(0o755)\n"
            + "print('fake SDK stdout')\nprint('fake SDK stderr', file=sys.stderr)\n"
            + "raise SystemExit(79 if proof else int(os.environ.get('SDK_EXIT', '0')))\n",
        )
    index = application / ".git/alternate application index"
    shutil.copy2(application / ".git/index", index)
    environment = {
        "PATH": str(tools) + os.pathsep + os.environ["PATH"],
        "GIT_DIR": posix(application / ".git"),
        "GIT_WORK_TREE": posix(application),
        "GIT_INDEX_FILE": posix(index),
        "GIT_COMMON_DIR": posix(application / ".git"),
        "GIT_OBJECT_DIRECTORY": posix(application / ".git/objects"),
        "SDK_SENTINEL": "unrelated synthetic value with spaces",
        "SDK_CAPTURE": str(capture),
    }
    return SdkFixture(application, sdk, tools, capture, environment, sdk_head)


@pytest.mark.heavy
@pytest.mark.parametrize("tool", ["dart", "flutter"])
def test_sdk_uses_own_git_and_preserves_parent_index_cwd_arguments_and_environment(
    tmp_path: Path, tool: str
) -> None:
    fixture = sdk_fixture(tmp_path)
    environment = fixture.environment.copy()
    index = fixture.application / ".git/alternate application index"
    before_index = index.read_bytes()
    parent_head = git(fixture.application, "rev-parse", "HEAD").stdout.strip()
    script = (
        f"before=$(git rev-parse HEAD); before_index=$GIT_INDEX_FILE; "
        f"bash {shlex.quote(posix(ADAPTER))} {tool} 'argument with spaces' "
        "'--literal=$not_expanded'; "
        '[[ "$before" == "$(git rev-parse HEAD)" && "$before_index" == "$GIT_INDEX_FILE" ]]'
    )
    result = run([BASH or "bash", "-c", script], cwd=fixture.application, env=environment)
    assert result.stdout == "fake SDK stdout\n"
    assert result.stderr == "fake SDK stderr\n"
    record = json.loads(fixture.capture.read_text())
    assert record["identity"] == fixture.sdk_head != parent_head
    assert record["context_present"] == []
    assert record["cwd"] == str(fixture.application)
    assert record["argv"] == ["argument with spaces", "--literal=$not_expanded"]
    assert record["sentinel"] == environment["SDK_SENTINEL"]
    assert index.read_bytes() == before_index
    assert fixture.environment == environment


@pytest.mark.heavy
@pytest.mark.parametrize("variable", GIT_CONTEXT)
def test_repository_local_control_is_removed_before_sdk_git(tmp_path: Path, variable: str) -> None:
    fixture = sdk_fixture(tmp_path)
    environment = {**fixture.environment, variable: "synthetic invalid routing value"}
    result = run(
        [BASH or "bash", ADAPTER, "flutter"], cwd=fixture.application, env=environment, check=False
    )
    assert result.returncode == 0, result.stdout + result.stderr
    record = json.loads(fixture.capture.read_text())
    assert record["identity"] == fixture.sdk_head
    assert record["context_present"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("tool", ["dart", "flutter"])
@pytest.mark.parametrize("exit_code", [1, 73])
def test_sdk_exit_and_both_streams_are_preserved(tmp_path: Path, tool: str, exit_code: int) -> None:
    fixture = sdk_fixture(tmp_path)
    result = run(
        [BASH or "bash", ADAPTER, tool],
        cwd=fixture.application,
        env={**fixture.environment, "SDK_EXIT": str(exit_code)},
        check=False,
    )
    assert result.returncode == exit_code
    assert result.stdout == "fake SDK stdout\n"
    assert result.stderr == "fake SDK stderr\n"


@pytest.mark.heavy
@pytest.mark.parametrize("arguments", [[], ["git"], ["/fake/flutter"], ["flutter --version"]])
def test_invalid_sdk_command_refuses_before_launch(tmp_path: Path, arguments: list[str]) -> None:
    fixture = sdk_fixture(tmp_path)
    result = run(
        [BASH or "bash", ADAPTER, *arguments],
        cwd=fixture.application,
        env=fixture.environment,
        check=False,
    )
    assert result.returncode == 2
    assert "expected dart or flutter" in result.stderr
    assert not fixture.capture.exists()


@pytest.mark.heavy
@pytest.mark.parametrize("tool", ["dart", "flutter"])
def test_missing_sdk_does_not_fall_back(tmp_path: Path, tool: str) -> None:
    fixture = sdk_fixture(tmp_path)
    (fixture.tools / tool).unlink()
    result = run(
        [BASH or "bash", ADAPTER, tool],
        cwd=fixture.application,
        env={**fixture.environment, "PATH": str(fixture.tools)},
        check=False,
    )
    assert result.returncode == 127
    assert not fixture.capture.exists()


# Rendered at collection: a light test writes nothing, which a run of this file alone holds it to.
@pytest.mark.parametrize(
    ("toolchain", "rendered"),
    [
        pytest.param(toolchain, rendered_pre_commit(toolchain), id=toolchain)
        for toolchain in ("dart", "flutter")
    ],
)
def test_rendered_sdk_hooks_run_through_the_pinned_sdk_runner(
    toolchain: str, rendered: Path
) -> None:
    configuration = yaml.safe_load(rendered.read_text())
    runner = "bash third_party/keroack/infra/tools/cmd/project/run-sdk.sh "
    sdk = [
        hook
        for repository in configuration["repos"]
        for hook in repository["hooks"]
        if hook["id"].startswith((toolchain, "dart"))
    ]
    assert sdk
    assert all(runner in hook["entry"] for hook in sdk)


# The plan, cache admission and confine use the real engine.
LANE_ACTIONS = (
    ".github/actions/pin.sh",
    ".github/actions/plan/action.yaml",
    ".github/actions/plan/plan.sh",
    ".github/actions/lane/action.yaml",
    ".github/actions/provision-tools/install.sh",
)


def _install_canonical_infra(
    tmp_path: Path, project: Path, files: dict[str, str], modes: dict[str, int] | None = None
) -> Path:
    upstream = tmp_path / "infra-upstream"
    initialize_repository(upstream, files)
    for rel, mode in (modes or {}).items():
        (upstream / rel).chmod(mode)
    git(upstream, "add", "-A")
    git(upstream, "commit", "-qm", "canonical infra", "--allow-empty")
    git(
        project,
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
        project,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    return project / "third_party/keroack/infra"


# The engine serves the fixture's pinned Infra, which a plan's entries name.
ENGINE_ROUTE = (
    f'[[ "${{1:-}}" != project && "${{1:-}}" != confine && "${{1:-}}" != cache ]] || '
    f'exec "{posix(REPOSITORY_ROOT / HOST_ENGINE)}" --infra "$(cd "${{0%/*}}/.." && pwd)" "$@"\n'
)


def write_marker(project: Path, starter: str, platforms: list[str]) -> None:
    """The project's marker and the files, staged, that make it what starter starts, building
    for platforms."""
    marker = project / ".keroack/project.toml"
    marker.parent.mkdir()
    marker.write_text('[project]\nschema = 1\nname = "sdk-consumer"\n', encoding="utf-8")
    files = started_files(starter, " ".join(platforms), "sdk_consumer")
    for relative, content in files.items():
        (project / relative).parent.mkdir(parents=True, exist_ok=True)
        (project / relative).write_text(content, encoding="utf-8")
    (project / "version.txt").write_text("v0.1.0\n", encoding="utf-8")
    git(project, "add", "--", *files)


@pytest.mark.heavy
@pytest.mark.parametrize("starter", ["dart-tui", "flutter-app"])
@pytest.mark.parametrize("adapter_state", ["regular", "prepared"])
def test_normal_setup_calls_sdk_children_with_application_context_untouched(
    tmp_path: Path, starter: str, adapter_state: str
) -> None:
    if shutil.which("jq") is None:
        pytest.skip("jq is not installed")
    fixture = sdk_fixture(tmp_path)
    project = fixture.application
    python = shlex.quote(posix(Path(sys.executable)))
    infra_files = {
        "tools/cmd/project/setup.sh": (REPOSITORY_ROOT / "tools/cmd/project/setup.sh").read_text(
            encoding="utf-8"
        ),
        "tools/cmd/project/install-git-hooks.py": "fixture\n",
        "provision/packages.sh": (
            "#!/bin/bash\n"
            + ENGINE_ROUTE
            + f'[[ "$1" != env ]] || echo "export UV_PYTHON={python}"\n'
            + '[[ "$1" != cache ]] || printf "DONE\\0\\0"\n'
        ),
        "install.sh": "fixture\n",
        "provision/catalog.json": (REPOSITORY_ROOT / "provision/catalog.json").read_text(
            encoding="utf-8"
        ),
        "scaffold/templates/registry.toml": (
            REPOSITORY_ROOT / "scaffold/templates/registry.toml"
        ).read_text(encoding="utf-8"),
    }
    infra = _install_canonical_infra(
        tmp_path, project, infra_files, {"provision/packages.sh": 0o755}
    )
    shutil.copy2(project / ".git/index", project / ".git/alternate application index")
    scripts = infra / "tools/cmd/project"
    # The sync runs without the application's Git context.
    make_executable(
        fixture.tools / "uv",
        '#!/bin/bash\nif [[ "$1" == sync ]]; then [[ -z ${GIT_DIR+set} ]]; fi\n',
    )
    write_marker(project, starter, ["linux"] if starter == "dart-tui" else ["web"])
    names = [
        "pyproject.toml",
        "uv.lock",
        ".pre-commit-config.yaml",
        "pubspec.lock",
        "analysis_options.yaml",
    ]
    if starter == "flutter-app":
        names += ["l10n.yaml", "lib/l10n/app_en.arb", ".metadata"]
    for name in names:
        p = project / name
        p.parent.mkdir(parents=True, exist_ok=True)
        p.write_text("fixture\n")
    fixture.environment["KEROACK_OFFLINE"] = ""
    if adapter_state == "prepared":
        fixture.environment["GIT_ALLOW_PROTOCOL"] = "https"
        make_executable(
            fixture.tools / "uv",
            """#!/bin/bash
set -euo pipefail
if [[ "$1" == sync ]]; then
[[ "$GIT_DIR" == 'synthetic prepared Git directory' && "$GIT_CONFIG_COUNT" == 1 ]]
[[ "$GIT_ALLOW_PROTOCOL" == file && -d "$PREPARED_DIR" ]]
else
[[ "$GIT_DIR" == "$PWD/.git" && "$GIT_CONFIG_COUNT" == 3 ]]
[[ "$GIT_ALLOW_PROTOCOL" == https && ! -e 'prepared transport' ]]
fi
""",
        )
        hook = project / "tools/prepare-python-dependencies.sh"
        hook.parent.mkdir()
        hook.write_text(
            'PREPARED_DIR="$PWD/prepared transport"\n'
            'mkdir -- "$PREPARED_DIR"\n'
            "trap 'rm -rf -- \"$PREPARED_DIR\"' EXIT\n"
            'export PREPARED_DIR GIT_DIR="synthetic prepared Git directory"\n'
            "export GIT_CONFIG_COUNT=1 GIT_ALLOW_PROTOCOL=file\n",
            encoding="utf-8",
        )
    result = run(
        [BASH or "bash", scripts / "setup.sh", posix(project), "development"],
        cwd=project,
        env=fixture.environment,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert not (project / "prepared transport").exists()
    assert "Development environment ready." in result.stdout
    calls = [json.loads(line) for line in fixture.capture.read_text().splitlines()]
    if adapter_state == "prepared":
        assert all(
            call["transport_protocol"] == "https" and not call["prepared_transport_present"]
            for call in calls
        )
    assert [x["argv"] for x in calls] == (
        [["pub", "get", "--enforce-lockfile"], ["gen-l10n"]]
        if starter == "flutter-app"
        else [["pub", "get", "--enforce-lockfile"]]
    )
    assert all(
        x["identity"] == fixture.sdk_head
        and x["context_present"] == []
        and x["cwd"] == str(project)
        for x in calls
    )


FLUTTER_PLATFORMS = ["android", "ios", "linux", "macos", "web", "windows"]


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("starter", "lane", "expected"),
    [
        ("dart-tui", "quality", [["pub", "get", "--enforce-lockfile"], ["analyze"]]),
        (
            "dart-tui",
            "verify-linux",
            [
                ["pub", "get", "--enforce-lockfile"],
                [
                    "compile",
                    "exe",
                    "-DPROJECT_VERSION={version}",
                    "bin/sdk_consumer.dart",
                    "-o",
                    "build/sdk_consumer",
                ],
                # Built again in place, the executable must be the same bytes.
                [
                    "compile",
                    "exe",
                    "-DPROJECT_VERSION={version}",
                    "bin/sdk_consumer.dart",
                    "-o",
                    "build/sdk_consumer.again",
                ],
                [
                    "test",
                    "--concurrency",
                    "4",
                    "--file-reporter",
                    "json:.cache/lanes/verify-linux.json.raw",
                ],
            ],
        ),
        (
            "flutter-app",
            "quality",
            [["pub", "get", "--enforce-lockfile"], ["gen-l10n"], ["analyze", "--no-pub"]],
        ),
        (
            "flutter-app",
            "quality-flutter",
            [
                ["pub", "get", "--enforce-lockfile"],
                ["gen-l10n"],
                [
                    "test",
                    "--no-pub",
                    "--concurrency",
                    "4",
                    "--file-reporter",
                    "json:.cache/lanes/quality-flutter.json.raw",
                ],
            ],
        ),
        (
            "flutter-app",
            "test-flutter-light-web-shard-1",
            [
                ["pub", "get", "--enforce-lockfile"],
                ["gen-l10n"],
                [
                    "test",
                    "--platform",
                    "chrome",
                    "--no-pub",
                    "--dart-define=KEROACK_EXPECT_WEB_TEST_RUNTIME=true",
                    "--concurrency=1",
                    "--fail-fast",
                    "--reporter",
                    "expanded",
                    "--file-reporter",
                    "json:.cache/lanes/test-flutter-light-web-shard-1.json.raw",
                    "test/app screens/widget_test.dart",
                ],
            ],
        ),
        *[
            (
                "flutter-app",
                f"build-{platform}",
                [
                    ["pub", "get", "--enforce-lockfile"],
                    ["gen-l10n"],
                    [
                        "build",
                        target,
                        "--release",
                        *extra,
                        "--no-pub",
                        "--build-name={release}",
                        "--build-number={build}",
                        "--dart-define=PROJECT_VERSION={version}",
                    ],
                ],
            )
            for platform, target, extra in [
                ("android", "apk", []),
                ("ios", "ios", ["--no-codesign"]),
                ("linux", "linux", []),
                ("macos", "macos", []),
                ("web", "web", []),
                ("windows", "windows", []),
            ]
        ],
    ],
)
@pytest.mark.parametrize("offline", [False, True])
def test_a_lane_dispatches_sdk_children_with_its_sdk_s_own_git(
    tmp_path: Path, starter: str, lane: str, expected: list[list[str]], offline: bool
) -> None:
    if shutil.which("jq") is None:
        pytest.skip("jq is not installed")
    fixture = sdk_fixture(tmp_path)
    project = fixture.application
    _install_canonical_infra(
        tmp_path,
        project,
        {
            **{
                relative: (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")
                for relative in LANE_ACTIONS
            },
            "provision/packages.sh": "#!/bin/bash\n" + ENGINE_ROUTE + "exit 90\n",
            **{
                relative: (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")
                for relative in ("provision/catalog.json", "scaffold/templates/registry.toml")
            },
        },
        {
            ".github/actions/pin.sh": 0o755,
            ".github/actions/provision-tools/install.sh": 0o755,
            "provision/packages.sh": 0o755,
        },
    )
    write_marker(project, starter, ["linux"] if starter == "dart-tui" else FLUTTER_PLATFORMS)
    (project / "test/app screens").mkdir(parents=True)
    (project / "test/app screens/widget_test.dart").write_text("void main() {}\n")
    git(project, "add", "-A")
    git(project, "commit", "-qm", "an SDK consumer")
    make_executable(fixture.tools / "uv", "#!/bin/bash\nexit 0\n")
    # A lane runs in a job of its own, never within a Git hook's context.
    environment = {
        **{key: value for key, value in fixture.environment.items() if not key.startswith("GIT_")},
        "KEROACK_OFFLINE": "",
        # A caller's CPU share never reaches SDK tests: they run the registry's count.
        "PYTEST_XDIST_AUTO_NUM_WORKERS": "2",
    }
    if offline:
        # Infra's offline cache env: pub resolves from its cache alone.
        environment["KEROACK_OFFLINE"] = "1"
        expected = [
            [*argv, "--offline"] if argv[:2] == ["pub", "get"] else argv for argv in expected
        ]
    # The lane's version: version.txt's release, the commit and the commit count.
    commit = git(project, "rev-parse", "--short", "HEAD").stdout.strip()
    dirty = ".dirty" if git(project, "status", "--porcelain").stdout.strip() else ""
    stamp = {
        "{release}": "0.1.0",
        "{version}": f"0.1.0+{commit}{dirty}",
        "{build}": git(project, "rev-list", "--count", "HEAD").stdout.strip(),
    }
    for placeholder, value in stamp.items():
        expected = [[word.replace(placeholder, value) for word in argv] for argv in expected]
    result = run_lane_action(project, environment, lane, act=False)
    assert result.returncode == 0, result.stdout + result.stderr
    calls = [json.loads(line) for line in fixture.capture.read_text().splitlines()]
    assert [call["argv"] for call in calls if not call["proof"]] == expected
    assert sum(call["proof"] for call in calls) == int(lane in ("verify-linux", "quality-flutter"))
    assert all(
        call["identity"] == fixture.sdk_head and call["cwd"] == str(project) for call in calls
    )
    # A lane's tests run the bare command, and its environment names no global test
    # configuration that could select others.
    tests = [call for call in calls if call["argv"][0] == "test"]
    assert all(call["test_config"] == "" for call in tests)
    if lane == "test-flutter-light-web-shard-1":
        assert tests[-1]["chrome"] == "chrome"
