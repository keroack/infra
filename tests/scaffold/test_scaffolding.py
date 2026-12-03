import json
import os
import re
import shutil
import socket
import tarfile
import tempfile
import threading
import time
import tomllib
import zipfile
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path

import pytest
import yaml
from identify.identify import tags_from_filename

from conftest import (
    GENERATED_STARTERS,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    GeneratedFleet,
    bash,
    commit_all,
    git,
    isolated_create,
    make_isolated_source,
    outside_the_run,
    planned_lanes,
    posix,
    read_json,
    read_text,
    rendered_pre_commit,
    run,
    run_lane_action,
    write_text,
)

# Each test scaffolds whole projects: the heavy lane runs them after landing.
pytestmark = pytest.mark.heavy

CANONICAL_INFRA_URL = "https://github.com/keroack/infra.git"
INFRA_SUBMODULE = "third_party/keroack/infra"
STARTERS = GENERATED_STARTERS
PYTHON_STARTERS = ("python-workspace", "python-library", "python-service")
APP_STARTERS = ("dart-tui", "flutter-app")
# Each starter's validation fragments: its toolchain's, then its options'.
FRAGMENTS = {
    "python-workspace": ("python",),
    "python-library": ("python", "python-package"),
    "python-service": ("python", "python-package"),
    "dart-tui": ("dart",),
    "flutter-app": ("flutter",),
    "go-module": ("go",),
    "rust-workspace": ("rust",),
    "cmake-project": ("cmake",),
}
# The platforms a project created for all of them builds for, as its fragment speaks them.
SPOKEN_PLATFORMS = {
    "dart-tui": "Linux, macOS and Windows",
    "flutter-app": "Android, iOS, Linux, macOS, Web and Windows",
}
CANONICAL_OUTPUTS = (
    ".claude/settings.json",
    ".codex/config.toml",
    ".grok/config.toml",
    ".worktreeinclude",
)
DART_MCP_SERVER = {"command": "dart", "args": ["mcp-server"]}
MCP_FILES = (".mcp.json", ".agents/mcp.json", ".agents/mcp_config.json")
UNIVERSAL_RULE_NAMES = ("bash", "powershell", "python", "python-uv")
DART_RULE_NAMES = ("dart", "dart-pub")
FLUTTER_RULE_NAMES = ("flutter", "flutter-hot-reload", "flutter-pub")
RULE_NAMES = UNIVERSAL_RULE_NAMES + DART_RULE_NAMES + FLUTTER_RULE_NAMES
UNIVERSAL_SKILL_NAMES = (
    "draft-goal",
    "grill-me",
    "grilling",
    "playwright-cli",
    "sync-upstream-skills",
)
PYTHON_SERVICE_SKILL_NAMES = ("fastapi-router-py", "pydantic-models-py")
DART_SKILL_NAMES = (
    "dart-add-unit-test",
    "dart-build-cli-app",
    "dart-collect-coverage",
    "dart-fix-runtime-errors",
    "dart-generate-test-mocks",
    "dart-migrate-to-checks-package",
    "dart-resolve-package-conflicts",
    "dart-run-static-analysis",
    "dart-setup-ffi-assets",
    "dart-use-doc-examples",
    "dart-use-ffigen",
    "dart-use-path-package",
    "dart-use-pattern-matching",
    "dart-use-primary-constructors",
    "dart-write-documentation",
    "flutter-visual-inspection",
    "screenshot",
)
FLUTTER_SKILL_NAMES = (
    "a11y-debugging",
    "android-cli",
    "chrome-devtools",
    "chrome-extensions",
    "debug-optimize-lcp",
    "flutter-add-integration-test",
    "flutter-add-widget-preview",
    "flutter-add-widget-test",
    "flutter-apply-architecture-best-practices",
    "flutter-build-responsive-layout",
    "flutter-fix-layout-issues",
    "flutter-implement-json-serialization",
    "flutter-setup-declarative-routing",
    "flutter-setup-localization",
    "flutter-use-http-package",
    "memory-leak-debugging",
    "modern-web-guidance",
    "troubleshooting",
)
SKILL_NAMES = (
    UNIVERSAL_SKILL_NAMES + PYTHON_SERVICE_SKILL_NAMES + DART_SKILL_NAMES + FLUTTER_SKILL_NAMES
)
STARTER_SKILL_NAMES = {
    starter: UNIVERSAL_SKILL_NAMES
    + (PYTHON_SERVICE_SKILL_NAMES if starter == "python-service" else ())
    + (DART_SKILL_NAMES if starter in APP_STARTERS else ())
    + (FLUTTER_SKILL_NAMES if starter == "flutter-app" else ())
    for starter in STARTERS
}


def starter_rule_names(starter: str) -> tuple[str, ...]:
    names: tuple[str, ...] = UNIVERSAL_RULE_NAMES
    if starter in APP_STARTERS:
        names += DART_RULE_NAMES
    if starter == "flutter-app":
        names += FLUTTER_RULE_NAMES
    return names


def skill_links(names: tuple[str, ...]) -> dict[str, str]:
    return {
        f".{provider}/skills/{name}": f"../../{INFRA_SUBMODULE}/.agents/skills/{name}"
        for provider in ("claude", "agents")
        for name in names
    }


def rule_links(names: tuple[str, ...]) -> dict[str, str]:
    return {
        f".{provider}/rules/{name}.md": f"../../{INFRA_SUBMODULE}/.{provider}/rules/{name}.md"
        for provider in ("agents", "claude", "qwen")
        for name in names
    }


def managed_links(starter: str) -> dict[str, str]:
    return (
        {".claude/CLAUDE.md": "../AGENTS.md"}
        | rule_links(starter_rule_names(starter))
        | skill_links(STARTER_SKILL_NAMES[starter])
    )


def descoped_links(starter: str) -> dict[str, str]:
    claimed_skills = set(STARTER_SKILL_NAMES[starter])
    claimed_rules = set(starter_rule_names(starter))
    return skill_links(
        tuple(name for name in SKILL_NAMES if name not in claimed_skills)
    ) | rule_links(tuple(name for name in RULE_NAMES if name not in claimed_rules))


def clone(parent: Path, source: Path, destination: str | Path) -> None:
    git(parent, "clone", "-q", "--no-local", posix(source), posix(parent / destination))


def title_for(project_name: str) -> str:
    return " ".join(segment[0].upper() + segment[1:] for segment in project_name.split("-"))


def package_for(project_name: str) -> str:
    return project_name.replace("-", "_")


def indexed_symlinks(project: Path) -> dict[str, str]:
    links: dict[str, str] = {}
    for record in git(project, "ls-files", "--stage").stdout.splitlines():
        metadata, path = record.split("\t", 1)
        mode, blob, stage = metadata.split()
        if mode == "120000":
            assert stage == "0", path
            links[path] = blob
    return links


@pytest.mark.parametrize("starter", STARTERS)
def test_each_starter_has_owned_portable_configuration(fleet: GeneratedFleet, starter: str) -> None:
    project = fleet.project(starter)
    project_name = f"sample-{starter}"
    marker = read_text(project / ".keroack" / "project.toml")
    pyproject = read_text(project / "pyproject.toml")
    agents = read_text(project / "AGENTS.md")
    # Infra's instructions for every project, then its toolchain's and options' under one
    # Validation heading, the platforms it builds for spoken, then the project's own, which the
    # scaffold renders once from its starter.
    parts = [
        read_text(REPOSITORY_ROOT / "scaffold/agents/base.md"),
        "## Validation",
        *(
            read_text(REPOSITORY_ROOT / "scaffold/agents" / f"{fragment}.md").replace(
                "{platforms}", SPOKEN_PLATFORMS.get(starter, "")
            )
            for fragment in FRAGMENTS[starter]
        ),
        read_text(project / ".keroack/agents.md"),
    ]
    header, rendered = agents.split("\n\n", 1)
    assert header.startswith("<!-- ")
    assert ".keroack/agents.md" in header
    assert rendered == "\n\n".join(part.rstrip("\n") for part in parts) + "\n"
    # The marker names the project and its starter's modes; Infra detects toolchains from files.
    assert tomllib.loads(marker)["project"] == {
        "schema": 1,
        "id": project_name,
        "name": project_name,
        **({"modes": ["heavy"]} if starter == "dart-tui" else {}),
    }
    assert 'requires-python = ">=3.14"' in pyproject
    template_root = REPOSITORY_ROOT / "scaffold" / "templates"
    dart_canonical = {".codex/config.toml", ".grok/config.toml"}
    for relative in CANONICAL_OUTPUTS:
        layer = (
            template_root / "toolchain" / "dart"
            if starter in APP_STARTERS and relative in dart_canonical
            else template_root / "base"
        )
        assert (project / relative).read_bytes() == (layer / relative).read_bytes(), relative
    assert ".agents/guidance/" not in agents
    assert "delegation server" not in agents
    assert not (project / ".agents" / "guidance").exists()
    # Roles and agent definitions come from the coordinator, not Infra; Codex runs Infra's hook
    # through the shared launcher for its rules, and Antigravity runs an orchestrator lane's guard.
    retired = [".agents/roles"]
    retired += [f".{provider}/agents" for provider in ("agents", "claude", "codex", "grok", "qwen")]
    for relative in retired:
        assert not (project / relative).exists(), relative
    for relative in (".agents/hooks/run.sh", ".codex/hooks.json", ".agents/hooks.json"):
        carried = project / relative
        assert carried.is_file(), relative
        assert carried.read_bytes() == (template_root / "base" / relative).read_bytes(), relative
    assert not (project / ".codex/rules").exists()
    assert os.access(project / ".agents/hooks/run.sh", os.X_OK)
    assert not (project / ".agents/skills/risk-based-testing").exists()
    assert (project / "uv.lock").is_file()
    locked_packages = {
        package["name"] for package in tomllib.loads(read_text(project / "uv.lock"))["package"]
    }
    if starter in PYTHON_STARTERS:
        assert {"mypy", "pytest", "pytest-xdist", "ruff"} <= locked_packages
        assert (project / "tests" / "conftest.py").is_file()
        assert not (project / "analysis_options.yaml").exists()
        # These two keys are all that keeps a bare pytest in the consumer out of the
        # vendored infra suite, whose modules import `conftest` as a top-level name.
        ini_options = tomllib.loads(pyproject)["tool"]["pytest"]["ini_options"]
        assert ini_options["norecursedirs"] == ["third_party"]
        assert ini_options["testpaths"] == ["tests"]
    elif starter == "go-module":
        assert "pre-commit" in locked_packages
        assert read_text(project / "go.mod").startswith(f"module {package_for(project_name)}\n")
        assert not (project / "analysis_options.yaml").exists()
        assert not (project / "tests" / "conftest.py").exists()
    elif starter == "rust-workspace":
        assert "pre-commit" in locked_packages
        crate = project / "crates" / package_for(project_name)
        assert tomllib.loads(read_text(crate / "Cargo.toml"))["package"]["name"] == crate.name
        assert not (project / "analysis_options.yaml").exists()
        assert not (project / "tests" / "conftest.py").exists()
    elif starter == "cmake-project":
        assert "pre-commit" in locked_packages
        cmake = read_text(project / "CMakeLists.txt")
        # version.txt holds the release, which CMake reads before project().
        target = package_for(project_name)
        assert f"project({target} VERSION ${{CMAKE_MATCH_1}} LANGUAGES CXX)\n" in cmake
        presets = json.loads(read_text(project / "CMakePresets.json"))
        assert [preset["name"] for preset in presets["workflowPresets"]] == ["default"]
        assert not (project / "analysis_options.yaml").exists()
        assert not (project / "tests" / "conftest.py").exists()
    else:
        assert "pre-commit" in locked_packages
        analysis_options = yaml.safe_load(read_text(project / "analysis_options.yaml"))
        expected_lints = (
            "package:lints/recommended.yaml"
            if starter == "dart-tui"
            else "package:flutter_lints/flutter.yaml"
        )
        excluded = ["third_party/**"]
        if starter == "flutter-app":
            excluded.extend(
                f"{directory}/**"
                for directory in ("build", "android", "ios", "web", "windows", "macos", "linux")
            )
        assert analysis_options == {
            "include": expected_lints,
            "formatter": {"page_width": 100},
            "analyzer": {
                "errors": {"no_default_cases": "error"},
                "exclude": excluded,
                "language": {
                    "strict-casts": True,
                    "strict-inference": True,
                    "strict-raw-types": True,
                },
            },
            "linter": {"rules": ["no_default_cases"]},
        }
        assert not (project / "tests" / "conftest.py").exists()
    assert (project / ".pre-commit-config.yaml").is_file()
    profile = {
        "dart-tui": "dart",
        "flutter-app": "flutter",
        "go-module": "go",
        "rust-workspace": "rust",
        "cmake-project": "cmake",
    }.get(starter, "python")
    if starter in APP_STARTERS:
        assert (project / "dart_test.yaml").read_bytes() == (
            template_root / "toolchain/dart/dart_test.yaml"
        ).read_bytes()
        assert not (project / ".keroack/test-lanes").exists()
        assert (project / "test/support/billable.dart").read_bytes() == (
            template_root / "toolchain" / profile / "test/support/billable.dart"
        ).read_bytes()
    else:
        assert not (project / "test/support/billable.dart").exists()
    assert read_text(project / ".pre-commit-config.yaml") == read_text(rendered_pre_commit(profile))
    assert read_text(project / ".prettierrc.json") == read_text(
        template_root / "base/.prettierrc.json"
    )
    # The hooks read Infra's own yamllint and zizmor configuration and hold the shared ignores.
    for name in (".prettierignore", ".yamllint.yaml", ".github/zizmor.yml"):
        assert not (project / name).exists(), name
    readme = read_text(project / "README.md")
    title = title_for(project_name) if starter in APP_STARTERS else project_name
    assert f"\n# {title}\n" in readme
    assert not re.search(r"__[A-Z_]+__", readme)
    # Every starter's project provisions a uv venv, so each renders the shared .envrc
    # byte-for-byte: it carries no token and must not drift from the template.
    envrc = project / ".envrc"
    assert envrc.is_file()
    assert read_text(envrc) == read_text(
        REPOSITORY_ROOT / "scaffold" / "templates" / "base" / ".envrc"
    )
    assert read_text(project / "version.txt") == "v0.1.0\n"
    if starter in APP_STARTERS:
        assert (project / "pubspec.lock").is_file()
        assert not (project / ".dart_tool").exists()
        assert not (project / "build").exists()


def test_dart_project_renders_profile_specific_names_and_locks(fleet: GeneratedFleet) -> None:
    dart = fleet.project("dart-tui")
    dart_pubspec = yaml.safe_load(read_text(dart / "pubspec.yaml"))
    assert dart_pubspec["name"] == "sample_dart_tui"
    assert dart_pubspec["description"] == "Sample Dart Tui terminal application."
    assert (dart / "bin" / "sample_dart_tui.dart").is_file()
    assert "Sample Dart Tui" in read_text(dart / "README.md")
    smoke_protocol = read_text(dart / "docs" / "terminal-smoke.md")
    assert "# Terminal lifecycle smoke protocol" in smoke_protocol
    assert "Record every row as `not run`" in smoke_protocol
    assert "[ConsoleInputModeProbe]::Read()" in smoke_protocol
    assert "stty -g" in smoke_protocol


def test_flutter_project_renders_profile_specific_names_and_locks(fleet: GeneratedFleet) -> None:
    flutter = fleet.project("flutter-app")
    flutter_pubspec = yaml.safe_load(read_text(flutter / "pubspec.yaml"))
    assert flutter_pubspec["name"] == "sample_flutter_app"
    assert flutter_pubspec["description"] == "Sample Flutter App application"
    android = read_text(flutter / "android" / "app" / "build.gradle.kts")
    assert 'namespace = "xyz.keroack.sample_flutter_app"' in android
    assert 'applicationId = "xyz.keroack.sample_flutter_app"' in android
    kotlin = flutter / "android/app/src/main/kotlin/xyz/keroack/sample_flutter_app/MainActivity.kt"
    assert kotlin.is_file()
    ios_project = read_text(flutter / "ios" / "Runner.xcodeproj" / "project.pbxproj")
    assert "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.sampleFlutterApp;" in ios_project
    assert "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.sampleFlutterApp.RunnerTests;" in ios_project
    macos_info = read_text(flutter / "macos" / "Runner" / "Configs" / "AppInfo.xcconfig")
    assert "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.sampleFlutterApp" in macos_info
    for platform in ("linux", "windows"):
        cmake = read_text(flutter / platform / "CMakeLists.txt")
        assert 'set(BINARY_NAME "sample_flutter_app")' in cmake
    for generated in (
        "linux/flutter/generated_plugin_registrant.cc",
        "linux/flutter/generated_plugin_registrant.h",
        "linux/flutter/generated_plugins.cmake",
        "macos/Flutter/GeneratedPluginRegistrant.swift",
        "windows/flutter/generated_plugin_registrant.cc",
        "windows/flutter/generated_plugin_registrant.h",
        "windows/flutter/generated_plugins.cmake",
    ):
        assert not (flutter / generated).exists()
        git(flutter, "check-ignore", "--quiet", "--", generated)
    web_manifest = read_json(flutter / "web" / "manifest.json")
    assert web_manifest["name"] == "Sample Flutter App"
    assert web_manifest["short_name"] == "Sample Flutter App"
    assert web_manifest["description"] == "Sample Flutter App application"
    web_index = read_text(flutter / "web" / "index.html")
    assert 'name="description" content="Sample Flutter App application"' in web_index


@pytest.mark.parametrize(
    ("project_name", "expected_package"),
    [
        ("class", "project_class"),
        ("7-console", "project_7_console"),
        ("dart-tui", "project_dart_tui"),
    ],
)
def test_app_identity_derives_reserved_dependency_and_digit_names(
    fleet: GeneratedFleet, tmp_path: Path, project_name: str, expected_package: str
) -> None:
    project = tmp_path / project_name
    isolated_create(fleet.source, project, "dart-tui", name=project_name)
    pubspec = yaml.safe_load(read_text(project / "pubspec.yaml"))
    assert pubspec["name"] == expected_package
    assert title_for(project_name) in read_text(project / "README.md")
    assert (project / "bin" / f"{expected_package}.dart").is_file()


def run_light_lanes(project: Path, environment: dict[str, str]) -> None:
    """The plan's light quality and component lanes through the lane action's native steps, as
    act's lane jobs run them; target lanes build releases, which these tests leave to the
    toolchains' own."""
    lanes, planned = planned_lanes(project, environment, act=True)
    light = [
        lane["id"] for lane in lanes if lane.get("platform") is None and lane["mode"] == "light"
    ]
    assert light, planned.stdout + planned.stderr
    for lane in light:
        result = run_lane_action(project, environment, lane, act=True)
        assert result.returncode == 0, result.stdout + result.stderr


def answers(server: Path) -> bool:
    with socket.socket(socket.AF_UNIX) as client:
        return client.connect_ex(str(server)) == 0


@pytest.fixture
def sccache_server(monkeypatch: pytest.MonkeyPatch) -> Iterator[Path]:
    """A lane that names sccache, as the CMake lane does, starts its server at the test's own
    socket, which no other test's or job's server answers, and the server stops with the test:
    it would outlive the compiles that start it."""
    # A socket's path is short, which a test's temporary directory may not be.
    with tempfile.TemporaryDirectory(prefix="sccache-") as directory:
        server = Path(directory) / "server"
        monkeypatch.setenv("SCCACHE_SERVER_UDS", str(server))
        yield server
        if server.exists():
            run(["sccache", "--stop-server"], cwd=server.parent)
            # The server closes its socket as its shutdown phase, at most 10 seconds, begins.
            deadline = time.monotonic() + 10
            while answers(server) and time.monotonic() < deadline:
                time.sleep(0.1)
            assert not answers(server), "the test's sccache server outlived it"


@pytest.mark.skipif(shutil.which("sccache") is None, reason="sccache is not installed")
def test_a_tests_sccache_server_stops_with_it(sccache_server: Path) -> None:
    run(["sccache", "--start-server"], cwd=sccache_server.parent)
    assert answers(sccache_server)


@pytest.mark.skipif(
    any(shutil.which(tool) is None for tool in ("go", "golangci-lint")),
    reason="Go and golangci-lint, the Go lane's tools, are not installed",
)
def test_go_module_passes_its_checks_and_runs_from_its_first_commit(
    fleet: GeneratedFleet, tmp_path: Path
) -> None:
    project = tmp_path / "go module"
    source = fleet.project("go-module")
    clone(tmp_path, source, project)
    git(
        project,
        "-c",
        f"submodule.keroack/infra.url={posix(source / 'third_party/keroack/infra')}",
        "submodule",
        "update",
        "--init",
        "--",
        "third_party/keroack/infra",
    )
    # The plan's quality lane (every hook, gofmt among them) and its Go lane, on this host.
    run_light_lanes(project, {})
    package = package_for("sample-go-module")
    greeting = run(["go", "run", f"./cmd/{package}"], cwd=project).stdout
    assert greeting == "Hello from Sample Go Module.\n"
    # A `go build` binary reports version.txt's release and the commit its build info records.
    binary = tmp_path / "go binary"
    run(["go", "build", "-o", str(binary), f"./cmd/{package}"], cwd=project)
    commit = git(project, "rev-parse", "HEAD").stdout.strip()[:12]
    dirty = ".dirty" if git(project, "status", "--porcelain").stdout.strip() else ""
    assert run([str(binary), "--version"], cwd=project).stdout == f"0.1.0+{commit}{dirty}\n"


@pytest.mark.skipif(
    any(shutil.which(tool) is None for tool in ("go", "golangci-lint")),
    reason="Go and golangci-lint, the Go lane's tools, are not installed",
)
def test_a_go_lane_waits_for_another_golangci_lint_rather_than_failing(
    fleet: GeneratedFleet, tmp_path: Path
) -> None:
    """golangci-lint refuses to run while another holds its lock in the temporary folder, which a
    lane's commands share with every lane and test on the machine: a batch's heavy lane failed a
    go-module test so (2026-10-23). The Go lane waits its turn instead."""
    fcntl = pytest.importorskip("fcntl")
    project = lane_clone(fleet, tmp_path, "go-module")
    packages = project / "third_party/keroack/infra/provision/packages.sh"
    plan = bash(
        packages, "project", "plan", "--root", posix(project), "--execution", "host", cwd=project
    )
    [lint] = [
        command
        for lane in json.loads(plan.stdout)["lanes"]
        if lane["id"] == "quality-go"
        for command in lane["commands"]
        if command.startswith("golangci-lint ")
    ]
    temporary = tmp_path / "temporary"
    temporary.mkdir()
    with (temporary / "golangci-lint.lock").open("w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        threading.Timer(10, fcntl.flock, (lock, fcntl.LOCK_UN)).start()
        result = run(["bash", "-c", lint], cwd=project, env={"TMPDIR": str(temporary)}, check=False)
    assert result.returncode == 0, result.stdout + result.stderr


@pytest.mark.skipif(shutil.which("cargo") is None, reason="Cargo is not installed")
def test_rust_workspace_passes_its_checks_and_runs_from_its_first_commit(
    fleet: GeneratedFleet, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    project = tmp_path / "rust workspace"
    source = fleet.project("rust-workspace")
    clone(tmp_path, source, project)
    git(
        project,
        "-c",
        f"submodule.keroack/infra.url={posix(source / 'third_party/keroack/infra')}",
        "submodule",
        "update",
        "--init",
        "--",
        "third_party/keroack/infra",
    )
    # The plan's quality lane (every hook, rustfmt among them) and its Rust lane, on this host's
    # provisioned toolchain: a supplied environment keeps the locations the harness drops.
    # The caller's own project environment, as act's job names Infra's, stays out of it.
    caller = tmp_path / "caller environment"
    monkeypatch.setenv("UV_PROJECT_ENVIRONMENT", str(caller))
    environment = outside_the_run(os.environ)
    del environment["UV_PROJECT_ENVIRONMENT"]
    run_light_lanes(project, environment)
    assert not caller.exists(), "the project's sync went into the caller's project environment"
    greeting = run(["cargo", "run", "-q", "--locked"], cwd=project, env=environment).stdout
    assert greeting == "Hello from Sample Rust Workspace.\n"
    # build.rs gives the binary version.txt's release and the commit, dirty over the code.
    commit = git(project, "rev-parse", "--short", "HEAD").stdout.strip()
    code = ("crates", "Cargo.toml", "Cargo.lock", "version.txt")
    dirty = ".dirty" if git(project, "status", "--porcelain", "--", *code).stdout.strip() else ""
    version = run(
        ["cargo", "run", "-q", "--locked", "--", "--version"], cwd=project, env=environment
    )
    assert version.stdout == f"0.1.0+{commit}{dirty}\n"


@pytest.mark.skipif(
    any(shutil.which(tool) is None for tool in ("cmake", "ninja", "sccache")),
    reason="CMake, Ninja and sccache, the CMake lane's launcher, are not installed",
)
@pytest.mark.usefixtures("sccache_server")
def test_cmake_project_passes_its_checks_and_runs_from_its_first_commit(
    fleet: GeneratedFleet, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    # act exports its uv project environment to every job, the one running these tests among
    # them: the consumer's tools sync into the consumer, never into it.
    outer = tmp_path / "outer uv environment"
    monkeypatch.setenv("UV_PROJECT_ENVIRONMENT", str(outer))
    project = tmp_path / "cmake project"
    source = fleet.project("cmake-project")
    clone(tmp_path, source, project)
    git(
        project,
        "-c",
        f"submodule.keroack/infra.url={posix(source / 'third_party/keroack/infra')}",
        "submodule",
        "update",
        "--init",
        "--",
        "third_party/keroack/infra",
    )
    # The plan's quality lane (every hook, clang-format among them) and its CMake lane, the
    # workflow preset through sccache, on this host's provisioned toolchain: a supplied
    # environment keeps the locations the harness drops, but the uv project environment.
    environment = outside_the_run(os.environ)
    del environment["UV_PROJECT_ENVIRONMENT"]
    run_light_lanes(project, environment)
    assert not outer.exists()
    package = package_for("sample-cmake-project")
    greeting = run([str(project / "build" / package)], cwd=project).stdout
    assert greeting == f"Hello from {package}.\n"
    # CMake gives the executable version.txt's release and the commit at its configure.
    commit = git(project, "rev-parse", "--short", "HEAD").stdout.strip()
    dirty = ".dirty" if git(project, "status", "--porcelain").stdout.strip() else ""
    version = run([str(project / "build" / package), "--version"], cwd=project).stdout
    assert version == f"0.1.0+{commit}{dirty}\n"


def test_scaffolded_library_runs_pytest_in_capped_parallel_mode(
    fleet: GeneratedFleet, tmp_path: Path
) -> None:
    project = tmp_path / "parallel library"
    source = fleet.project("python-library")
    clone(tmp_path, source, project)
    # The shared test-mode plugin resolves through the pinned submodule; CI checks
    # submodules out recursively, and offline this clone fetches the pinned
    # commit from the fleet project's own initialized submodule.
    git(
        project,
        "-c",
        f"submodule.keroack/infra.url={posix(source / 'third_party/keroack/infra')}",
        "submodule",
        "update",
        "--init",
        "--",
        "third_party/keroack/infra",
    )
    # xdist's auto worker count is the caller's allocation, whatever the host's processors.
    cap = "3"
    test_file = project / "tests" / "test_parallel.py"
    write_text(
        test_file,
        f"""import os


def test_runs_on_a_bounded_xdist_worker() -> None:
    assert os.environ["PYTEST_XDIST_WORKER"].startswith("gw")
    assert os.environ["PYTEST_XDIST_WORKER_COUNT"] == "{cap}"
""",
    )

    result = run(
        ["uv", "run", "--locked", "pytest", "-q"],
        cwd=project,
        env={"PYTEST_XDIST_AUTO_NUM_WORKERS": cap},
    )
    assert "1 passed" in result.stdout


@pytest.mark.parametrize("starter", STARTERS)
def test_each_starter_starts_with_a_repository_map_true_to_its_tree(
    fleet: GeneratedFleet, starter: str
) -> None:
    project = fleet.project(starter)
    result = run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "map", "--root", project],
        cwd=project,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    headings = re.findall(r"(?m)^## (.+)$", read_text(project / "AGENTS.md"))
    assert headings[headings.index("Validation") + 1] == "Repository map", headings


@dataclass(frozen=True)
class Dispatch:
    """A dispatch that misses a variant, and how a starter's project rejects it: each command
    before the last passes, and the last, a command or the lane a name names, fails naming
    every diagnostic."""

    path: str
    text: str
    tools: tuple[str, ...]
    commands: tuple[tuple[str, ...] | str, ...]
    diagnostics: tuple[str, ...]


PYTHON_DISPATCH = Dispatch(
    "tests/shade.py",
    """from enum import Enum


class Shade(Enum):
    LIGHT = 1
    DARK = 2


def describe(shade: Shade) -> str:
    match shade:
        case Shade.LIGHT:
            return "light"
    return "unknown"
""",
    ("uv",),
    (("uv", "run", "--locked", "mypy"),),
    ("[exhaustive-match]",),
)
DART_DISPATCH_TEXT = """enum Shade { light, dark }

String describe(Shade shade) {
  switch (shade) {
    case Shade.light:
      return 'light';
    default:
      return 'dark';
  }
}
"""
DISPATCHES = {
    **dict.fromkeys(PYTHON_STARTERS, PYTHON_DISPATCH),
    "dart-tui": Dispatch(
        "lib/src/shade.dart",
        DART_DISPATCH_TEXT,
        ("dart",),
        (("dart", "pub", "get", "--enforce-lockfile", "--offline"), ("dart", "analyze")),
        ("no_default_cases",),
    ),
    "flutter-app": Dispatch(
        "lib/src/shade.dart",
        DART_DISPATCH_TEXT,
        ("flutter",),
        (
            ("flutter", "pub", "get", "--enforce-lockfile", "--offline"),
            ("flutter", "gen-l10n"),
            ("flutter", "analyze", "--no-pub"),
        ),
        ("no_default_cases",),
    ),
    "go-module": Dispatch(
        "internal/greeting/shade.go",
        """package greeting

// Shade says how a greeting reads.
type Shade int

const (
	Light Shade = iota
	Dark
)

// Describe names the shade.
func Describe(shade Shade) string {
	switch shade {
	case Light:
		return "light"
	default:
		return "dark"
	}
}
""",
        ("go", "golangci-lint"),
        ("quality-go",),
        ("missing cases in expression switch: Dark",),
    ),
    "rust-workspace": Dispatch(
        "crates/sample_rust_workspace/src/shade.rs",
        """pub enum Shade {
    Light,
    Dim,
    Dark,
}

pub fn describe(shade: Shade) -> &'static str {
    match shade {
        Shade::Light => "light",
        _ => "dark",
    }
}

pub fn lit(shade: Shade) -> bool {
    match shade {
        Shade::Light | Shade::Dim => true,
        _ => false,
    }
}
""",
        ("cargo",),
        ("quality-rust",),
        ("wildcard_enum_match_arm", "match_wildcard_for_single_variants"),
    ),
    "cmake-project": Dispatch(
        "src/shade.cpp",
        """enum class Shade { light, dark };

int describe(Shade shade) {
  switch (shade) {
    case Shade::light:
      return 1;
    default:
      return 2;
  }
}
""",
        ("cmake", "ninja", "sccache"),
        ("quality-cmake",),
        ("handled in switch",),
    ),
}
# A sample that no build names joins the one each starter's build reads.
SAMPLE_INCLUDES = {
    "rust-workspace": ("crates/sample_rust_workspace/src/lib.rs", "\npub mod shade;\n"),
    "cmake-project": ("CMakeLists.txt", "\ntarget_sources(greeting PRIVATE src/shade.cpp)\n"),
}


@pytest.mark.parametrize("starter", STARTERS)
@pytest.mark.usefixtures("sccache_server")
def test_each_starter_rejects_a_dispatch_that_misses_a_variant(
    fleet: GeneratedFleet, tmp_path: Path, starter: str
) -> None:
    dispatch = DISPATCHES[starter]
    missing = [tool for tool in dispatch.tools if shutil.which(tool) is None]
    if missing:
        pytest.skip(f"{', '.join(missing)} not installed")
    project = tmp_path / "dispatch project"
    source = fleet.project(starter)
    clone(tmp_path, source, project)
    git(
        project,
        "-c",
        f"submodule.keroack/infra.url={posix(source / 'third_party/keroack/infra')}",
        "submodule",
        "update",
        "--init",
        "--",
        "third_party/keroack/infra",
    )
    write_text(project / dispatch.path, dispatch.text)
    if starter in SAMPLE_INCLUDES:
        relative, line = SAMPLE_INCLUDES[starter]
        write_text(project / relative, read_text(project / relative) + line)
    # The host's provisioned toolchains: a supplied environment keeps the locations the harness
    # drops, but not a lane's own uv environment, which the project's sync would rewrite beneath
    # the tests running from it.
    environment = outside_the_run(os.environ)
    environment.pop("UV_PROJECT_ENVIRONMENT", None)
    *setup, check = dispatch.commands
    for command in setup:
        run(command, cwd=project, env=environment)
    result = (
        run_lane_action(project, environment, check, act=True)
        if isinstance(check, str)
        else run(check, cwd=project, env=environment, check=False)
    )
    assert result.returncode != 0, result.stdout + result.stderr
    for diagnostic in dispatch.diagnostics:
        assert diagnostic in result.stdout + result.stderr


@pytest.mark.parametrize("starter", STARTERS)
def test_mcp_adapters_register_dart_only_for_applications(
    fleet: GeneratedFleet, starter: str
) -> None:
    project = fleet.project(starter)
    servers = {"dart-mcp-server": DART_MCP_SERVER} if starter in APP_STARTERS else {}
    for relative in MCP_FILES:
        if starter in APP_STARTERS:
            assert read_json(project / relative) == {"mcpServers": servers}, (starter, relative)
        else:
            assert not (project / relative).exists(), (starter, relative)
    grok = tomllib.loads(read_text(project / ".grok" / "config.toml"))
    codex = tomllib.loads(read_text(project / ".codex" / "config.toml"))
    qwen = read_json(project / ".qwen" / "settings.json")
    assert grok.get("mcp_servers", {}) == servers
    assert codex.get("mcp_servers", {}) == servers
    assert "features" not in codex
    assert qwen.get("mcpServers", {}) == servers


@pytest.mark.parametrize("starter", STARTERS)
def test_managed_symlinks_are_recorded_with_expected_targets(
    fleet: GeneratedFleet, starter: str
) -> None:
    project = fleet.project(starter)
    assert set(indexed_symlinks(project)) == set(managed_links(starter)), starter
    for link, target in managed_links(starter).items():
        path = project / link
        assert path.is_symlink(), (starter, link)
        assert path.readlink().as_posix() == target, (starter, link)
    for link in descoped_links(starter):
        path = project / link
        assert not path.exists(), (starter, link)
        assert not path.is_symlink(), (starter, link)
        assert not git(project, "ls-files", "--stage", "--", link).stdout, (starter, link)

    if starter != "python-workspace":
        return
    assert (project / ".claude" / "CLAUDE.md").resolve().exists()
    indexed = indexed_symlinks(project)
    for link, target in managed_links("python-workspace").items():
        path = project / link
        recorded = git(project, "cat-file", "blob", indexed[link]).stdout
        assert recorded == target, link
        if INFRA_SUBMODULE in target:
            infra_relative = target.split(f"{INFRA_SUBMODULE}/", 1)[1]
            assert (REPOSITORY_ROOT / infra_relative).exists(), link
            pinned_source = project / INFRA_SUBMODULE / infra_relative
            # The fleet renders from an isolated snapshot of the worktree, so
            # every managed target is already pinned in the project's submodule.
            assert pinned_source.exists() or pinned_source.is_symlink(), link
            assert path.resolve().exists(), link

    # Grok reads [compat.*] from the user's configuration alone.
    grok_config = project / ".grok" / "config.toml"
    assert tomllib.loads(read_text(grok_config)) == {}
    assert not (project / ".grok/hooks").exists()
    assert ".agents/PLANS.md" not in read_text(grok_config)
    assert ".agents/TASKS.md" not in read_text(grok_config)


def test_template_whitespace_excludes_cover_managed_links() -> None:
    # Whitespace fixers must never touch newline-less Git symlink blobs.
    for profile in ("python", "dart", "flutter"):
        config = yaml.safe_load(read_text(rendered_pre_commit(profile)))
        hooks = {hook["id"]: hook for repo in config["repos"] for hook in repo["hooks"]}
        for hook_id in ("end-of-file-fixer", "mixed-line-ending", "trailing-whitespace"):
            exclude = re.compile(hooks[hook_id]["exclude"])
            for link in managed_links("flutter-app"):
                assert exclude.search(link), (profile, hook_id, link)


def test_template_whitespace_fixer_leaves_patches_alone() -> None:
    # A patch's context lines carry the trailing spaces of the lines they patch: stripping them
    # breaks the patch, as it would have ff-browser's release patches.
    for profile in ("python", "dart", "flutter"):
        config = yaml.safe_load(read_text(rendered_pre_commit(profile)))
        hooks = {hook["id"]: hook for repo in config["repos"] for hook in repo["hooks"]}
        skipped = set(hooks["trailing-whitespace"].get("exclude_types", []))
        for name in ("patches/0001-fix.patch", "upstream.diff"):
            assert tags_from_filename(name) & skipped, (profile, name)


def test_a_fresh_clone_takes_its_infra_from_git_alone(
    fleet: GeneratedFleet, tmp_path: Path
) -> None:
    """A scaffolded project carries no submodules wrapper: git's own command checks its Infra
    out at the gitlink."""
    project = tmp_path / "missing-infra-bootstrap"
    clone(tmp_path, fleet.project("python-workspace"), project)
    assert not (project / "third_party" / "submodules.sh").exists()
    git(project, "config", "submodule.keroack/infra.url", fleet.source.resolve().as_uri())
    git(project, "submodule", "update", "--init", "--recursive")
    expected = git(project, "ls-files", "--stage", INFRA_SUBMODULE).stdout.split()[1]
    assert git(project / INFRA_SUBMODULE, "rev-parse", "HEAD").stdout.strip() == expected


def lane_clone(fleet: GeneratedFleet, tmp_path: Path, starter: str) -> Path:
    """A clone of the fleet's project, its Infra submodule fetched from the fleet's own."""
    project = tmp_path / starter.replace("-", " ")
    source = fleet.project(starter)
    clone(tmp_path, source, project)
    git(
        project,
        "-c",
        f"submodule.keroack/infra.url={posix(source / 'third_party/keroack/infra')}",
        "submodule",
        "update",
        "--init",
        "--",
        "third_party/keroack/infra",
    )
    return project


def run_lane(project: Path, lane: str) -> None:
    result = run_lane_action(project, {}, lane, act=True)
    assert result.returncode == 0, result.stdout + result.stderr


def lane_version(project: Path) -> str:
    commit = git(project, "rev-parse", "--short", "HEAD").stdout.strip()
    dirty = ".dirty" if git(project, "status", "--porcelain").stdout.strip() else ""
    return f"0.1.0+{commit}{dirty}"


@pytest.mark.skipif(shutil.which("dart") is None, reason="Dart is not installed")
def test_dart_tui_target_builds_an_executable_that_reports_the_lanes_version(
    fleet: GeneratedFleet, tmp_path: Path
) -> None:
    project = lane_clone(fleet, tmp_path, "dart-tui")
    expected = lane_version(project)
    # The lane compiles with its KEROACK_VERSION and checks what --version prints.
    run_lane(project, "verify-linux")
    package = package_for("sample-dart-tui")
    version = run([str(project / "build" / package), "--version"], cwd=project).stdout
    assert version == f"{expected}\n"


@pytest.mark.skipif(shutil.which("flutter") is None, reason="Flutter is not installed")
def test_flutter_web_target_builds_the_lanes_version_into_the_app(
    fleet: GeneratedFleet, tmp_path: Path
) -> None:
    project = lane_clone(fleet, tmp_path, "flutter-app")
    expected = lane_version(project)
    run_lane(project, "build-web")
    # The About page shows the define the lane builds with.
    assert expected in read_text(project / "build/web/main.dart.js")


@pytest.mark.parametrize("starter", ["python-library", "python-service"])
def test_python_package_artifacts_build_and_import(tmp_path: Path, starter: str) -> None:
    source = make_isolated_source(tmp_path)
    project = tmp_path / "parent with spaces" / f"sample-{starter}"
    isolated_create(source, project, starter)
    package = f"sample_{starter.replace('-', '_')}"
    assert (project / INFRA_SUBMODULE / "scaffold" / "templates").is_dir()
    # The version names the commit the package is built from.
    commit_all(project, "scaffold")
    data = "consumer package data\n"
    write_text(project / "src" / package / "data.txt", data)
    for relative in (
        ".env",
        ".secret/credentials.json",
        ".venv/environment-marker",
        ".claude/settings.local.json",
        "local-settings.json",
        "src/unrelated_package/__init__.py",
    ):
        (project / relative).parent.mkdir(parents=True, exist_ok=True)
        write_text(project / relative, "synthetic excluded fixture\n")
    output = project / "wheel output"
    run(["uv", "build", "--directory", project, "--sdist", "--out-dir", output], cwd=project)
    sdist = next(output.glob("*.tar.gz"))
    with tarfile.open(sdist) as archive:
        members = {
            Path(member.name).relative_to(sdist.name.removesuffix(".tar.gz")).as_posix()
            for member in archive.getmembers()
        }
        assert members == {
            ".gitignore",
            "LICENSE",
            "PKG-INFO",
            "README.md",
            "pyproject.toml",
            f"src/{package}/__init__.py",
            f"src/{package}/data.txt",
            "tests/conftest.py",
            "tests/keroack_pytest_modes.py",
            "version.py",
            "version.txt",
        }
        extracted = tmp_path / "extracted sdist"
        archive.extractall(extracted, filter="data")
    extracted /= sdist.name.removesuffix(".tar.gz")
    write_text(
        extracted / "tests/test_modes.py",
        "from pathlib import Path\n"
        "import pytest\n"
        "import keroack_pytest_modes as modes\n\n"
        "def test_light():\n"
        '    assert Path(modes.__file__).samefile("tests/keroack_pytest_modes.py")\n\n'
        "@pytest.mark.heavy\n"
        "def test_heavy():\n"
        '    pytest.fail("heavy sentinel must be deselected")\n',
    )
    test_environment = tmp_path / "locked test environment"
    run(
        ["uv", "sync", "--locked", "--project", REPOSITORY_ROOT],
        cwd=tmp_path,
        env={"UV_PROJECT_ENVIRONMENT": str(test_environment)},
    )
    python = test_environment / ("Scripts/python.exe" if os.name == "nt" else "bin/python")
    selected = run(
        [
            python,
            "-I",
            "-m",
            "pytest",
            "-p",
            "xdist.plugin",
            "-n",
            "0",
            "-v",
            "--confcutdir",
            extracted,
        ],
        cwd=extracted,
        env={
            "PYTHONPATH": "",
            "PYTEST_ADDOPTS": "",
            "PYTEST_PLUGINS": "",
            "PYTEST_DISABLE_PLUGIN_AUTOLOAD": "1",
        },
        check=False,
    )
    assert selected.returncode == 0, selected.stdout + selected.stderr
    assert "test_modes.py::test_light PASSED" in selected.stdout
    assert "1 passed, 1 deselected" in selected.stdout
    run(["uv", "build", "--directory", project, "--wheel", "--out-dir", output], cwd=project)
    wheel = next(output.glob("*.whl"))
    rebuilt_output = tmp_path / "rebuilt wheel"
    run(["uv", "build", sdist, "--wheel", "--out-dir", rebuilt_output], cwd=tmp_path)
    rebuilt = next(rebuilt_output.glob("*.whl"))
    with zipfile.ZipFile(wheel) as direct, zipfile.ZipFile(rebuilt) as rebuilt_archive:
        direct_members = {name: direct.read(name) for name in direct.namelist()}
        rebuilt_members = {name: rebuilt_archive.read(name) for name in rebuilt_archive.namelist()}
        assert direct_members == rebuilt_members
        # version.txt's release and the commit, dirty with the fixture's untracked files; the
        # rebuild from the sdist keeps it from PKG-INFO.
        commit = git(project, "rev-parse", "--short", "HEAD").stdout.strip()
        dirty = ".dirty" if git(project, "status", "--porcelain").stdout.strip() else ""
        assert dirty
        assert wheel.name.startswith(f"{package}-0.1.0+{commit}{dirty}-")
        metadata = f"{package}-0.1.0+{commit}{dirty}.dist-info"
        assert set(direct_members) == {
            f"{package}/__init__.py",
            f"{package}/data.txt",
            f"{metadata}/METADATA",
            f"{metadata}/WHEEL",
            f"{metadata}/RECORD",
            f"{metadata}/licenses/LICENSE",
        }
        assert direct_members[f"{package}/data.txt"].decode() == data
    imported = run(
        [
            "uv",
            "run",
            "--isolated",
            "--no-project",
            "--python",
            "3.14",
            "--with",
            rebuilt,
            "python",
            "-c",
            f"import {package}; print({package}.__name__)",
        ],
        cwd=project,
    )
    assert imported.stdout.strip() == package


@pytest.mark.parametrize("starter", STARTERS)
def test_rendered_workflows_pass_yaml_lint(tmp_path: Path, starter: str) -> None:
    source = make_isolated_source(tmp_path)
    project = tmp_path / "parent with spaces" / f"sample-{starter}"
    isolated_create(source, project, starter)
    workflows = sorted((project / ".github/workflows").glob("*.yaml"))
    oid = git(source, "rev-parse", "HEAD").stdout.strip()
    for workflow in workflows:
        for job in yaml.safe_load(read_text(workflow))["jobs"].values():
            if "uses" in job:
                assert re.fullmatch(
                    r"keroack/infra/\.github/workflows/[\w-]+\.yaml@" + oid, job["uses"]
                )
    run(
        [
            "uv",
            "run",
            "--locked",
            "--project",
            REPOSITORY_ROOT,
            "pre-commit",
            "run",
            "yamllint",
            "--files",
            *(path.relative_to(project) for path in workflows),
        ],
        cwd=project,
    )


@pytest.mark.parametrize("case", ["subdir", "root", "ancestor"])
def test_destination_inside_infra_fails_untouched(case: str, tmp_path: Path) -> None:
    source = make_isolated_source(tmp_path)
    target = {
        "subdir": source / "scratch-scaffold-guard",
        "root": source,
        "ancestor": source.parent,
    }[case]
    if case == "subdir":
        assert not target.exists()

    result = isolated_create(source, target, "python-workspace", check=False)

    if case == "subdir":
        polluted = target.exists()
        if polluted:
            shutil.rmtree(target, ignore_errors=True)
        assert not polluted
    assert result.returncode != 0
    assert "must not overlap the infra source tree" in result.stderr


def test_service_images_are_declared_by_example_and_deploy_nothing(fleet: GeneratedFleet) -> None:
    """A service builds its images and holds no deployment: its product platform declares that,
    and keroack/cluster applies it (owner, 8 Nov)."""
    project = fleet.project("python-service")
    descriptor = read_json(project / ".keroack/images.example.json")
    # The bake file the descriptor names, whose target building the root Dockerfile makes the
    # project a service.
    recipe = read_json(project / descriptor["bake_file"])
    assert not (project / ".keroack/images.json").exists()
    # The starter's recipe, the project's own from creation.
    dockerfile = REPOSITORY_ROOT / "scaffold/templates/toolchain/python-images/Dockerfile"
    assert read_text(project / "Dockerfile") == read_text(dockerfile)
    assert set(recipe["target"]["service"]["args"]) == {"ENTRYPOINT"}
    assert set(descriptor["images"]) == set(recipe["target"]) == {"service"}
    assert set(descriptor) == {"schema", "bake_file", "images"}
    assert set(descriptor["images"]["service"]) == {"repository", "build_paths"}
    assert not (project / "deploy").exists()
