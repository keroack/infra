import json
import os
import shutil
import subprocess
import tomllib
import zipfile
from collections.abc import Iterable, Mapping
from pathlib import Path
from typing import Any, cast

import pytest
import yaml

from catalog_json import load_catalog, package, probe_expected
from conftest import (
    BASH,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    bash,
    git,
    make_executable,
    posix,
    run,
    started_files,
)

SCAFFOLD = REPOSITORY_ROOT / "scaffold/templates"
BASE_SETUP = SCAFFOLD / "base/setup.sh"
SHARED_SETUP = REPOSITORY_ROOT / "tools/cmd/project/setup.sh"
SETUP_SOURCES = {"python": BASE_SETUP, "dart": BASE_SETUP, "flutter": BASE_SETUP}
PROFILE_STARTERS = {"python": "python-workspace", "dart": "dart-tui", "flutter": "flutter-app"}
# The fixtures select Linux for the terminal and Web for the Flutter application, whose
# development on Linux adds Chrome; each starter's development selection is the registry's.
FIXTURE_PLATFORMS = {"dart-tui": "linux", "flutter-app": "web"}
EVERY_PROJECT = ("bash", "direnv", "gh", "git", "jq", "node", "pwsh", "python", "ripgrep", "uv")
DEVELOPMENT = {
    "python-workspace": EVERY_PROJECT,
    "python-library": EVERY_PROJECT,
    "python-service": EVERY_PROJECT,
    "dart-tui": (*EVERY_PROJECT, "dart"),
    "flutter-app": (*EVERY_PROJECT, "flutter", "chrome"),
}


def selection(capabilities: Iterable[str]) -> list[str]:
    """The arguments setup passes for capabilities: each once, in the plan's sorted order."""
    return [argument for name in sorted(set(capabilities)) for argument in ("--capability", name)]


ENGINE = REPOSITORY_ROOT / HOST_ENGINE
ROOT_WORKFLOW_RELATIVE = ".github/workflows/ci.yaml"
FLUTTER_VERSION = probe_expected(package(load_catalog(), "flutter"))["flutter-version"]
FLUTTER_DART_VERSION = probe_expected(package(load_catalog(), "flutter"))["dart-version"]
DART_VERSION = probe_expected(package(load_catalog(), "dart"))["version"]

COMMON_PROFILE_FILES = (
    "pyproject.toml",
    "uv.lock",
    "pubspec.yaml",
    "pubspec.lock",
    "analysis_options.yaml",
)
PROFILE_FILES: dict[str, tuple[str, ...]] = {
    "python": ("pyproject.toml", "uv.lock", ".pre-commit-config.yaml"),
    "dart": (*COMMON_PROFILE_FILES, ".pre-commit-config.yaml"),
    "flutter": (
        *COMMON_PROFILE_FILES,
        "l10n.yaml",
        "lib/l10n/app_en.arb",
        ".metadata",
        ".pre-commit-config.yaml",
    ),
}
PROFILE_TOOLS = {"python": ("bash", "git"), "dart": ("bash", "git"), "flutter": ("bash", "git")}

type Workflow = dict[str, Any]


def copy_rendered_setup(
    source: Path,
    destination: Path,
    profile: str,
    *,
    starter: str | None = None,
    tools: str | None = None,
    extra: Mapping[str, str] | None = None,
) -> None:
    """The stub is the same in every consumer: the files beside it say what each part is, a
    starter's project's with extra ones, and the pinned engine plans from them."""
    shutil.copy2(source, destination)
    marker = destination.parent / ".keroack/project.toml"
    marker.parent.mkdir(exist_ok=True)
    text = '[project]\nschema = 1\nname = "fixture"\n'
    if tools is not None:
        text += f'[project.tools]\nlight = "{tools}"\n'
    marker.write_text(text, encoding="utf-8")
    starter = starter or PROFILE_STARTERS[profile]
    files = started_files(starter, FIXTURE_PLATFORMS.get(starter), "fixture") | dict(extra or {})
    for relative, content in files.items():
        (destination.parent / relative).parent.mkdir(parents=True, exist_ok=True)
        (destination.parent / relative).write_text(content, encoding="utf-8")


# The plan is the real engine's, from the real registry and the fixture's files.
ENGINE_ROUTE = (
    'if [[ "${0##*/}" == packages.sh && "${1:-}" == project ]]; then\n'
    f'  exec "{posix(ENGINE)}" "$@"\n'
    "fi\n"
)


def write_setup_fake(path: Path) -> None:
    make_executable(
        path,
        """#!/bin/bash
set -euo pipefail
"""
        + ENGINE_ROUTE
        + """command="${0##*/}"
case "$command" in
  dirname)
    case "$1" in
      */*) printf '%s\\n' "${1%/*}" ;;
      *) printf '.\\n' ;;
    esac
    exit 0 ;;
  bash) exec /bin/bash "$@" ;;
  git)
    if [[ " $* " == *" submodule "* ]]; then
      { printf 'git'; printf '\\t%s' "$@"; printf '\\n'; } >> "$SETUP_LOG"
    fi
    # The fixture is no checkout, as Git says to the engine listing its files.
    if [[ " $* " == *" ls-files "* ]]; then
      echo 'fatal: not a git repository (or any of the parent directories): .git' >&2
      exit 128
    fi
    exit 0 ;;
  uname) printf 'Linux\\n'; exit 0 ;;
esac
{
  printf '%s' "${command%.sh}"
  printf '\\t%s' "$@"
  if [[ "$command" == uv && -n "${UV_PROJECT_ENVIRONMENT:-}" ]]; then
    printf '\\tUV_PROJECT_ENVIRONMENT=%s' "$UV_PROJECT_ENVIRONMENT"
  fi
  if [[ "$command" == uv && "${1:-}" == sync ]]; then
    printf '\\tUV_PYTHON=%s' "${UV_PYTHON:-}"
  fi
  printf '\\n'
} >> "$SETUP_LOG"
if [[ "$command" == packages.sh ]]; then
  if [[ "${SETUP_FAIL_STAGE:-}" == provision ]]; then exit 73; fi
  if [[ "${1:-}" == env ]]; then
    printf 'export UV_PYTHON=%q\\nexport PATH=%q"${PATH:+:$PATH}"\\n' \\
      "$FAKE_MANAGED_BIN/python" "$FAKE_MANAGED_BIN"
  elif [[ "${1:-}" == cache ]]; then
    if [[ "$SETUP_OFFLINE" == 1 ]]; then
      printf '%s\\0' KEROACK_OFFLINE 1
    fi
    printf '%s\\0' DONE ''
  fi
elif [[ "$command" == uv && "${SETUP_FAIL_STAGE:-}" == uv-lock && "${1:-}" == sync ]]; then
  exit 71
elif [[ "$command" == dart ]]; then
  if [[ "${1:-}" == "--version" ]]; then
    printf 'Dart SDK version: %s (stable) on "fake"\\n' "$FAKE_DART_VERSION" >&2
  elif [[ "${SETUP_FAIL_STAGE:-}" == pub-lock && "${1:-}" == pub ]]; then
    exit 72
  fi
elif [[ "$command" == flutter && "${1:-}" == "--version" ]]; then
  printf '{"frameworkVersion":"%s","dartSdkVersion":"%s"}\\n' \
    "$FAKE_FLUTTER_VERSION" "$FAKE_MACHINE_DART_VERSION"
elif [[ "$command" == flutter && "${SETUP_FAIL_STAGE:-}" == pub-lock && "${1:-}" == pub ]]; then
  exit 72
fi
""",
    )


def make_setup_project(
    tmp_path: Path,
    profile: str,
    starter: str | None = None,
    tools: str | None = None,
    extra: Mapping[str, str] | None = None,
) -> Path:
    project = tmp_path / f"{profile} project with spaces"
    project.mkdir()
    shared_setup = project / "third_party/keroack/infra/tools/cmd/project/setup.sh"
    shared_setup.parent.mkdir(parents=True)
    shutil.copy2(SHARED_SETUP, shared_setup)
    add_registry_fixture(project)
    shared_setup.with_name("install-git-hooks.py").write_text("fixture\n", encoding="utf-8")
    launcher = project / "third_party/keroack/infra/provision/packages.sh"
    launcher.parent.mkdir()
    write_setup_fake(launcher)
    (project / "third_party/keroack/infra/install.sh").write_text("fixture\n", encoding="utf-8")
    for relative in PROFILE_FILES[profile]:
        path = project / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(f"{relative}\n", encoding="utf-8", newline="\n")
    # The files that say what the project is replace the profile's.
    copy_rendered_setup(
        BASE_SETUP, project / "setup.sh", profile, starter=starter, tools=tools, extra=extra
    )
    return project


def add_registry_fixture(project: Path) -> None:
    """The pinned checkout carries the registry the setup's preflight names; the engine plans
    from the real one."""
    registry = project / "third_party/keroack/infra/scaffold/templates/registry.toml"
    registry.parent.mkdir(parents=True, exist_ok=True)
    registry.write_text("fixture\n", encoding="utf-8")


def make_setup_fakes(fake_bin: Path) -> None:
    fake_bin.mkdir()
    for command in ("dirname", "bash", "git", "uname", "uv", "dart", "flutter", "python"):
        write_setup_fake(fake_bin / command)
    for command in ("mktemp", "cat", "rm", "grep", "mkdir", "sleep", "link", "jq"):
        executable = shutil.which(command)
        if executable is None:
            pytest.skip(f"{command} is unavailable")
        shutil.copy2(executable, fake_bin / command)


def run_setup_case(
    tmp_path: Path,
    profile: str,
    *,
    missing_tool: str | None = None,
    missing_file: str | None = None,
    starter: str | None = None,
    tools: str | None = None,
    extra: Mapping[str, str] | None = None,
    offline: bool = False,
    **overrides: str,
) -> tuple[subprocess.CompletedProcess[str], Path]:
    if BASH is None:
        pytest.skip("Bash is not installed")
    project = make_setup_project(tmp_path, profile, starter, tools, extra)
    if missing_file is not None:
        (project / missing_file).unlink()
    fake_bin = tmp_path / "fake tools"
    make_setup_fakes(fake_bin)
    log = tmp_path / "setup.log"
    if missing_tool is not None:
        (fake_bin / missing_tool).unlink()
    dart_version = DART_VERSION if profile == "dart" else FLUTTER_DART_VERSION
    result = run(
        [BASH, posix(project / "setup.sh"), "development"],
        cwd=project,
        env={
            "FAKE_DART_VERSION": dart_version,
            "FAKE_FLUTTER_VERSION": FLUTTER_VERSION,
            "FAKE_MACHINE_DART_VERSION": dart_version,
            "SETUP_LOG": posix(log),
            "SETUP_OFFLINE": "1" if offline else "",
            "KEROACK_OFFLINE": "",
            "FAKE_MANAGED_BIN": posix(fake_bin),
            "HOME": posix(tmp_path / "home"),
            "UV_PYTHON": "/stale/interpreter",
            "UV_PROJECT_ENVIRONMENT": "",
            **overrides,
            "PATH": os.fspath(fake_bin),
        },
        check=False,
    )
    return result, log


def test_each_sdk_supplies_its_own_templates() -> None:
    catalog = load_catalog()
    for capability in ("dart", "flutter"):
        supplier = next(item for item in catalog["capabilities"] if item["id"] == capability)[
            "supplier"
        ]
        assert supplier == capability


@pytest.mark.parametrize("starter", ["dart-tui", "flutter-app"])
def test_application_template_locks_match_direct_dependencies(starter: str) -> None:
    template = SCAFFOLD / "starter" / starter
    manifest = yaml.safe_load((template / "pubspec.yaml").read_text(encoding="utf-8"))
    packages = yaml.safe_load((template / "pubspec.lock").read_text(encoding="utf-8"))["packages"]
    declared = {}
    for section, role in (("dependencies", "direct main"), ("dev_dependencies", "direct dev")):
        for name, requirement in manifest[section].items():
            declared[name] = role
            assert name in packages, f"{starter}: {name} is missing from the lock"
            locked = packages[name]
            assert locked["dependency"] == role, f"{starter}: {name} has the wrong role"
            if isinstance(requirement, dict):
                assert locked["source"] == "sdk"
                assert locked["description"] == requirement["sdk"]
            else:
                assert locked["source"] == "hosted"
                assert locked["description"]["name"] == name
                assert locked["version"] == requirement
    assert {
        name: locked["dependency"]
        for name, locked in packages.items()
        if locked["dependency"].startswith("direct ")
    } == declared


@pytest.mark.heavy
def test_setup_rejects_missing_prerequisite_before_submodule_mutation(tmp_path: Path) -> None:
    # A missing file that says what the project is makes another project, not a missing one.
    cases = (
        *((profile, "tool", tool) for profile, tools in PROFILE_TOOLS.items() for tool in tools),
        *(
            (profile, "file", path)
            for profile, paths in PROFILE_FILES.items()
            for path in paths
            if path not in started_files(PROFILE_STARTERS[profile])
        ),
    )
    for index, (profile, kind, prerequisite) in enumerate(cases):
        case = tmp_path / str(index)
        case.mkdir()
        result, log = run_setup_case(
            case,
            profile,
            missing_tool=prerequisite if kind == "tool" else None,
            missing_file=prerequisite if kind == "file" else None,
        )

        assert result.returncode != 0, (profile, kind, prerequisite)
        assert prerequisite in result.stderr
        assert not log.exists() or "\tsubmodule\t" not in log.read_text(encoding="utf-8")


@pytest.mark.heavy
@pytest.mark.parametrize("profile", ["python", "dart", "flutter"])
def test_setup_provision_failure_prevents_dependency_mutation(tmp_path: Path, profile: str) -> None:
    result, log = run_setup_case(tmp_path, profile, SETUP_FAIL_STAGE="provision")

    assert result.returncode == 73
    events = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]
    assert any(event[:2] == ["packages", "install"] for event in events)
    assert not any(event[0] in {"uv", "dart", "flutter"} for event in events)


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("profile", "starter"),
    [
        ("dart", "dart-tui"),
        ("flutter", "flutter-app"),
        ("python", "python-workspace"),
        ("python", "python-library"),
        ("python", "python-service"),
    ],
)
def test_setup_provisions_then_runs_locked_development_steps(
    tmp_path: Path, profile: str, starter: str
) -> None:
    for offline in (False,) if profile == "python" else (False, True):
        case = tmp_path / ("offline" if offline else "online")
        case.mkdir()
        result, log = run_setup_case(case, profile, starter=starter, offline=offline)

        assert result.returncode == 0, result.stderr
        events = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]
        # Git's own command checks every submodule out at its gitlink, at every depth.
        native = ("git", ["submodule", "update", "--init", "--recursive"])
        assert (events[0][0], events[0][-4:]) == native
        assert events[1] == [
            "packages",
            "install",
            *selection(DEVELOPMENT[starter]),
            "--elevation",
            "ask",
        ]
        assert events[2] == ["packages", "env", "--format", "sh"]
        assert events[3] == ["packages", "cache", "env", "--format", "nul"]
        # uv syncs with the provisioner's exact interpreter, never the caller's stale one.
        assert events[4] == [
            "uv",
            "sync",
            "--locked",
            f"UV_PYTHON={posix(case / 'fake tools/python')}",
        ]
        root = next(event[3] for event in events if event[:2] == ["uv", "run"])
        expected: list[list[str]] = []
        if profile != "python":
            pub = [profile, "pub", "get", "--enforce-lockfile"]
            if offline:
                pub.append("--offline")
            expected.append(pub)
        if profile == "flutter":
            expected.append(["flutter", "gen-l10n"])
        infra = f"{root}/third_party/keroack/infra"
        expected.append(
            [
                "uv",
                "run",
                "--directory",
                root,
                "--locked",
                "python",
                f"{infra}/tools/cmd/project/install-git-hooks.py",
                root,
                infra,
            ]
        )
        # A project that develops with act gets act's configuration, rendered by the engine: the
        # machine's, which a bare act reads, and the checkout's, which git act reads.
        if "act" in DEVELOPMENT[starter]:
            expected.append(["packages", "act", "config", "--write"])
            expected.append(["packages", "act", "config", "--root", root, "--write"])
        # config apply, which writes direnv's configuration, runs last.
        expected.append(["packages", "config", "apply"])
        assert events[5:] == expected


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("profile", "starter"), [("python", "python-workspace"), ("dart", "dart-tui")]
)
def test_setup_adds_the_project_tools_to_its_profile(
    tmp_path: Path, profile: str, starter: str
) -> None:
    result, log = run_setup_case(tmp_path, profile, starter=starter, tools="rsync go")

    assert result.returncode == 0, result.stderr
    events = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]
    assert events[1] == [
        "packages",
        "install",
        *selection((*DEVELOPMENT[starter], "go", "rsync")),
        "--elevation",
        "ask",
    ]


@pytest.mark.heavy
def test_a_root_of_two_toolchains_fails_before_development_mutation(tmp_path: Path) -> None:
    result, log = run_setup_case(tmp_path, "python", extra={"go.mod": "module fixture\n"})

    assert result.returncode != 0
    assert "which no component names" in result.stderr
    assert not log.exists() or not log.read_text(encoding="utf-8").splitlines()


@pytest.mark.heavy
@pytest.mark.parametrize("profile", ["dart", "flutter"])
@pytest.mark.parametrize("failure", ["uv-lock", "pub-lock"])
def test_lock_failures_prevent_hooks_and_generation(
    tmp_path: Path, profile: str, failure: str
) -> None:
    for offline in (False, True):
        case = tmp_path / ("offline" if offline else "online")
        case.mkdir()
        result, log = run_setup_case(case, profile, offline=offline, SETUP_FAIL_STAGE=failure)

        assert result.returncode == (71 if failure == "uv-lock" else 72)
        events = [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]
        if failure == "pub-lock":
            pub = [profile, "pub", "get", "--enforce-lockfile"]
            if offline:
                pub.append("--offline")
            assert events[-1] == pub
        else:
            assert events[-1][:3] == ["uv", "sync", "--locked"]
        assert not any(event[:2] in (["uv", "run"], ["flutter", "gen-l10n"]) for event in events)


def write_routing_helper(path: Path, label: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    make_executable(
        path,
        """#!/bin/bash
set -euo pipefail
"""
        + ENGINE_ROUTE
        + f"""printf '{label}' >> "$SETUP_ROUTING_LOG"
printf '\\t%s' "$@" >> "$SETUP_ROUTING_LOG"
printf '\\n' >> "$SETUP_ROUTING_LOG"
if [[ "${{SETUP_FAIL_LABEL:-}}" == '{label}' ]]; then
  exit "${{SETUP_FAIL_STATUS:-1}}"
fi
""",
    )


def write_routing_infra(project: Path, profile: str) -> None:
    """Lay out every file setup.sh's preflight and the runner route through.

    The shared setup runner is real; the provisioner and installer helpers record their
    arguments so delegation stays observable.
    """
    shared_setup = project / "third_party/keroack/infra/tools/cmd/project/setup.sh"
    shared_setup.parent.mkdir(parents=True)
    shutil.copy2(SHARED_SETUP, shared_setup)
    add_registry_fixture(project)
    write_routing_helper(project / "third_party/keroack/infra/provision/packages.sh", "packages")
    write_routing_helper(project / "third_party/keroack/infra/install.sh", "installer")


def commit_pinned_project(project: Path) -> None:
    """Commit the project and its Infra worktree so the gitlink is readable.

    setup.sh reads the recorded gitlink from HEAD and requires a clean Infra
    worktree at that commit, so both repositories are committed before the
    preflight runs; the staged nested repository becomes the gitlink.
    """
    infra = project / "third_party/keroack/infra"
    git(infra, "init", "-q", "-b", "main")
    git(infra, "add", "--all")
    git(infra, "commit", "-q", "-m", "fixture infra")
    git(project, "init", "-q", "-b", "main")
    git(project, "add", "--all")
    git(project, "commit", "-q", "-m", "fixture consumer")


def commit_infra_change(project: Path) -> None:
    """Commit a change to the fixture Infra and pin it, so the stub finds the checkout clean
    at its gitlink and the shared setup meets the change."""
    infra = project / "third_party/keroack/infra"
    git(infra, "add", "--all")
    git(infra, "commit", "-q", "-m", "fixture change")
    git(project, "add", "third_party/keroack/infra")
    git(project, "commit", "-q", "-m", "fixture pin")


def make_routing_project(tmp_path: Path, profile: str, name: str) -> Path:
    project = tmp_path / f"{profile} {name} with spaces"
    project.mkdir()
    copy_rendered_setup(BASE_SETUP, project / "setup.sh", profile)
    write_routing_infra(project, profile)
    commit_pinned_project(project)
    return project


@pytest.mark.heavy
@pytest.mark.parametrize("profile", SETUP_SOURCES)
@pytest.mark.parametrize(
    ("action", "relative"),
    [
        ("development", "install.sh"),
        ("development", "provision/packages.sh"),
        ("development", "tools/cmd/project/setup.sh"),
    ],
)
def test_setup_requires_each_action_infra_file_before_delegation(
    tmp_path: Path, profile: str, action: str, relative: str
) -> None:
    project = make_routing_project(tmp_path, profile, f"{action} {relative.replace('/', ' ')}")
    (project / "third_party/keroack/infra" / relative).unlink()
    commit_infra_change(project)
    log = tmp_path / f"{profile} missing {relative}.log"

    result = bash(
        project / "setup.sh",
        action,
        cwd=tmp_path,
        env={"SETUP_ROUTING_LOG": posix(log)},
        check=False,
    )

    assert result.returncode != 0
    assert f"{relative} must be a regular, non-symlinked file" in result.stderr
    assert not log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize("profile", ["dart", "flutter", "python"])
@pytest.mark.parametrize("relative", ["scaffold/templates/registry.toml"])
def test_setup_requires_app_platform_files_before_delegation(
    tmp_path: Path, profile: str, relative: str
) -> None:
    project = make_routing_project(tmp_path, profile, f"platform {relative.replace('/', ' ')}")
    (project / "third_party/keroack/infra" / relative).unlink()
    commit_infra_change(project)
    log = tmp_path / f"{profile} missing {relative}.log"

    result = bash(
        project / "setup.sh",
        "development",
        cwd=tmp_path,
        env={"SETUP_ROUTING_LOG": posix(log)},
        check=False,
    )

    assert result.returncode != 0
    assert f"{relative} must be a regular, non-symlinked file" in result.stderr
    assert not log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize("profile", SETUP_SOURCES)
@pytest.mark.parametrize("link", ["third-party", "runner", "runner-parent"])
def test_setup_rejects_a_symlinked_delegation_path_before_execution(
    tmp_path: Path, profile: str, link: str
) -> None:
    project = tmp_path / f"{profile} setup project with spaces"
    project.mkdir()
    setup = project / "setup.sh"
    copy_rendered_setup(SETUP_SOURCES[profile], setup, profile)
    log = tmp_path / f"{profile} unsafe wrapper.log"
    unsafe = tmp_path / f"{profile} unsafe wrapper.sh"
    write_routing_helper(unsafe, "unsafe-wrapper")
    runner = project / "third_party/keroack/infra/tools/cmd/project/setup.sh"
    if link == "third-party":
        outside = tmp_path / f"{profile} unsafe third party"
        outside.mkdir()
        target = outside
        link_path = project / "third_party"
        target_is_directory = True
        diagnostic = "third_party must be a regular, non-symlinked directory"
    elif link == "runner":
        runner.parent.mkdir(parents=True)
        target = unsafe
        link_path = runner
        target_is_directory = False
        diagnostic = (
            "third_party/keroack/infra/tools/cmd/project/setup.sh "
            "must be a regular, non-symlinked file"
        )
    else:
        outside = tmp_path / f"{profile} unsafe tools"
        outside.mkdir()
        shutil.copy2(unsafe, outside / "setup.sh")
        runner.parent.parent.mkdir(parents=True)
        target = outside
        link_path = runner.parent
        target_is_directory = True
        diagnostic = (
            "third_party/keroack/infra/tools/cmd/project must be a regular, non-symlinked directory"
        )
    try:
        os.symlink(target, link_path, target_is_directory=target_is_directory)
    except OSError as error:
        pytest.skip(f"symlinks are unavailable: {error}")

    result = bash(
        setup, "install", "all", cwd=tmp_path, env={"SETUP_ROUTING_LOG": posix(log)}, check=False
    )

    assert result.returncode != 0
    assert diagnostic in result.stderr
    assert not log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("action", "parent", "leaf", "sentinel"),
    [(("install", "all"), "provision", "packages.sh", "outside-packages")],
)
def test_setup_rejects_a_symlinked_infra_executable_parent(
    tmp_path: Path, action: tuple[str, ...], parent: str, leaf: str, sentinel: str
) -> None:
    project = tmp_path / f"symlinked {parent.replace('/', '-')} project"
    project.mkdir()
    setup = project / "setup.sh"
    copy_rendered_setup(BASE_SETUP, setup, "python")
    infra = project / "third_party/keroack/infra"
    setup_dir = infra / "tools/cmd/project"
    setup_dir.mkdir(parents=True)
    shutil.copy2(SHARED_SETUP, setup_dir / "setup.sh")
    write_routing_helper(infra / "install.sh", "installer")
    outside = tmp_path / f"outside {parent.replace('/', '-')}"
    outside.mkdir()
    write_routing_helper(outside / leaf, sentinel)
    try:
        os.symlink(outside, infra / parent, target_is_directory=True)
    except OSError as error:
        pytest.skip(f"symlinks are unavailable: {error}")
    # The stub trusts only a clean checkout at its gitlink: the symlink is committed there.
    commit_pinned_project(project)
    log = tmp_path / f"symlinked {parent.replace('/', '-')}.log"

    result = bash(setup, *action, cwd=tmp_path, env={"SETUP_ROUTING_LOG": posix(log)}, check=False)

    assert result.returncode != 0
    assert f"third_party/keroack/infra/{parent}" in result.stderr
    assert not log.exists() or sentinel not in log.read_text(encoding="utf-8")


@pytest.mark.heavy
@pytest.mark.parametrize("arguments", [(), ("help", "ignored"), ("-h",), ("--help", "")])
def test_setup_help_is_available_without_initialized_infra(
    tmp_path: Path, arguments: tuple[str, ...]
) -> None:
    project = tmp_path / "offline help project"
    project.mkdir()
    setup = project / "setup.sh"
    copy_rendered_setup(BASE_SETUP, setup, "python")

    result = bash(setup, *arguments, cwd=tmp_path, check=False)

    assert result.returncode == 0
    assert "Project setup tasks" in result.stdout
    # Git's own command initializes Infra; no wrapper of the project's does.
    assert "git submodule update --init --recursive" in result.stdout
    assert not result.stderr


@pytest.mark.heavy
def test_setup_rejects_a_missing_shared_runner_before_verification(tmp_path: Path) -> None:
    project = tmp_path / "missing runner project"
    project.mkdir()
    setup = project / "setup.sh"
    copy_rendered_setup(BASE_SETUP, setup, "python")
    (project / "third_party/keroack/infra/tools/cmd/project").mkdir(parents=True)
    log = tmp_path / "missing runner.log"

    result = bash(setup, "verify", cwd=tmp_path, env={"SETUP_ROUTING_LOG": posix(log)}, check=False)

    assert result.returncode != 0
    assert "third_party/keroack/infra/tools/cmd/project/setup.sh" in result.stderr
    assert not log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("state", "diagnostic"),
    [
        ("wrong-gitlink", "is not checked out at its recorded gitlink"),
        ("dirty", "worktree is not clean"),
    ],
)
def test_setup_plain_git_preflight_rejects_a_mutable_infra_checkout(
    tmp_path: Path, state: str, diagnostic: str
) -> None:
    project = make_routing_project(tmp_path, "python", f"{state} infra")
    infra = project / "third_party/keroack/infra"
    if state == "wrong-gitlink":
        git(infra, "commit", "-q", "--allow-empty", "-m", "unrecorded checkout commit")
    else:
        (infra / "provision/packages.sh").write_text("consumer edit\n", encoding="utf-8")
    log = tmp_path / f"{state} infra.log"

    result = bash(
        project / "setup.sh",
        "refresh",
        cwd=tmp_path,
        env={"SETUP_ROUTING_LOG": posix(log)},
        check=False,
    )

    assert result.returncode != 0
    assert diagnostic in result.stderr
    if state == "wrong-gitlink":
        assert "run: git submodule update --init --recursive" in result.stderr
    assert not log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize("action", ["development"])
def test_setup_rejects_runner_owned_action_extras_before_synchronization(
    tmp_path: Path, action: str
) -> None:
    project = make_routing_project(tmp_path, "python", f"{action} extra")
    log = tmp_path / f"{action} extra.log"

    result = bash(
        project / "setup.sh",
        action,
        "unexpected",
        cwd=tmp_path,
        env={"SETUP_ROUTING_LOG": posix(log)},
        check=False,
    )

    assert result.returncode != 0
    assert not log.exists() or not log.read_text(encoding="utf-8").splitlines()


def workflow_steps(job: Workflow) -> list[Workflow]:
    steps = job.get("steps", [])
    assert isinstance(steps, list)
    assert all(isinstance(step, dict) for step in steps)
    return steps


def load_workflow(path: Path) -> tuple[Workflow, dict[str, Workflow]]:
    document = yaml.safe_load(path.read_text(encoding="utf-8"))
    assert isinstance(document, dict)
    jobs = document["jobs"]
    assert isinstance(jobs, dict)
    assert all(isinstance(name, str) and isinstance(job, dict) for name, job in jobs.items())
    return document, jobs


def named_steps(job: Workflow) -> dict[str, Workflow]:
    steps = workflow_steps(job)
    names = [step.get("name") for step in steps]
    assert all(isinstance(name, str) for name in names)
    assert len(names) == len(set(names))
    return dict(zip(cast(list[str], names), steps, strict=True))


def gha(expression: str) -> str:
    return f"${{{{ {expression} }}}}"


def test_the_flutter_widget_template_expects_the_web_runtime_flag() -> None:
    # The Chrome lane's arguments (--platform chrome --no-pub --dart-define=...) are asserted by
    # running the lane in test_sdk_git_context; the template must read the define it gets.
    widget = (SCAFFOLD / "starter/flutter-app/test/app_test.dart").read_text(encoding="utf-8")
    pump = widget.split("Future<void> _pumpApp(", 1)[1].split("Future<void> _setSurfaceSize", 1)[0]
    assert "expect(kIsWeb, _expectWebTestRuntime);" in pump


def test_application_workflow_contracts_are_structural() -> None:
    # One stub for every project: the plan, not the stub, knows its parts, and the gitlink renders
    # both the remote action pins and the acquisition comparison pin (__INFRA_COMMIT__).
    stub = SCAFFOLD / "base/.github/workflows/quality.yaml"
    source = stub.read_text(encoding="utf-8")
    assert source.count("@__INFRA_COMMIT__") == 3
    assert not list(SCAFFOLD.glob("starter/*/.github/workflows/quality.yaml"))
    document, jobs = load_workflow(stub)
    dispatch = cast(dict[Any, Any], document)[True]["workflow_dispatch"]
    assert isinstance(dispatch, dict)
    assert dispatch["inputs"]["lane"]["required"] is False
    assert dispatch["inputs"]["lane"]["type"] == "string"
    assert list(jobs) == ["plan", "lane", "host-lane", "quality"]
    assert all(job["name"].endswith(gha("vars.KEROACK_RUN")) for job in jobs.values())
    actions = "keroack/infra/.github/actions/"
    for name, action in (("plan", "plan"), ("lane", "lane"), ("host-lane", "lane")):
        checkout, *steps = workflow_steps(jobs[name])
        assert checkout["uses"].startswith("actions/checkout@"), name
        # A run from a base reads the change since it, which a shallow checkout lacks.
        assert checkout["with"] == {
            "persist-credentials": False,
            "clean": False,
            "submodules": False,
            "fetch-depth": 0,
        }, name
        assert steps[-1]["uses"] == f"{actions}{action}@__INFRA_COMMIT__", name
    assert len(workflow_steps(jobs["plan"])) == 3
    assert "with" not in named_steps(jobs["plan"])["Plan the lanes"]
    assert named_steps(jobs["plan"])["Plan the lanes"].get("env") == {
        "KEROACK_LANE": gha("inputs.lane || env.KEROACK_LANE")
    }
    # Under act, a self-hosted lane's job runs in its checkout, not act's empty workspace; a lane
    # in a container keeps its workspace.
    link = named_steps(jobs["host-lane"])["Use the checkout as the workspace"]
    assert link.get("if") == "vars.ACT == 'true'"
    assert link.get("shell") == "bash"
    assert named_steps(jobs["quality"])["Require every planned lane"].get("shell") == "bash"
    assert '"$KEROACK_CHECKOUT" "$GITHUB_WORKSPACE"' in link["run"]
    assert [step["name"] for step in workflow_steps(jobs["host-lane"])[1:]] == [
        link["name"],
        "Run the lane",
    ]
    assert [step["name"] for step in workflow_steps(jobs["lane"])[1:]] == [
        "Check out the pinned Infra at its gitlink",
        "Run the lane",
    ]
    # act resolves a job's runs-on once for all its matrix children: each job's lanes share one.
    for name, output in (("lane", "lanes"), ("host-lane", "host-lanes")):
        assert jobs[name]["needs"] == "plan"
        assert jobs[name]["strategy"]["matrix"]["include"] == gha(
            f"fromJSON(needs.plan.outputs.{output})"
        )
        assert jobs[name]["name"] == gha("matrix.name") + gha("vars.KEROACK_RUN")
        assert named_steps(jobs[name])["Run the lane"]["with"] == {"entry": gha("toJSON(matrix)")}
    assert jobs["quality"]["needs"] == ["plan", "lane", "host-lane"]
    assert jobs["quality"]["if"] == "always()"
    # Infra runs the plan and lane jobs on its own checkout and provisions its hosted Python
    # heavy lane's native tool there.
    root_doc, root = load_workflow(REPOSITORY_ROOT / ROOT_WORKFLOW_RELATIVE)
    assert cast(dict[Any, Any], root_doc)[True]["workflow_dispatch"] == dispatch
    for name, interface in (("plan", "outputs"), ("lane", "strategy"), ("host-lane", "strategy")):
        assert root[name][interface] == jobs[name][interface], name
        assert workflow_steps(root[name])[0]["with"]["fetch-depth"] == 0, name
        tail = [dict(step) for step in workflow_steps(jobs[name])[1:]]
        if name != "host-lane":
            *expected, pin, lane = tail
            assert pin["name"] == "Check out the pinned Infra at its gitlink", name
        else:
            *expected, lane = tail
            expected[0].pop("shell", None)
        lane["uses"] = (
            lane["uses"].replace(actions, "./.github/actions/").removesuffix("@__INFRA_COMMIT__")
        )
        if name == "lane":
            lane["with"] = {
                **lane["with"],
                "elevation": gha(
                    "!vars.ACT && matrix.id == 'test-python-heavy' && 'allow' || 'never'"
                ),
            }
        assert workflow_steps(root[name])[1:] == [*expected, lane], name
    root_matrix = root["flutter-template-build"]["strategy"]["matrix"]["include"]
    assert {row["target"] for row in root_matrix} == {
        "Android",
        "iOS",
        "Linux",
        "macOS",
        "Web",
        "Windows",
    }
    assert all(row["platform"] == row["target"].lower() for row in root_matrix)


@pytest.mark.heavy
@pytest.mark.parametrize("mapping", [None, "deployments", "render_paths"])
def test_image_action_reads_a_descriptor_that_maps_no_deployment(
    tmp_path: Path, mapping: str | None
) -> None:
    """A descriptor names images and their build inputs alone; one that maps a deployment, which
    a product platform declares now, is refused (owner, 8 Nov)."""
    if BASH is None:
        pytest.skip("Bash is not installed")
    project = tmp_path / "consumer"
    descriptor_path = project / ".keroack/images.json"
    descriptor_path.parent.mkdir(parents=True)
    image: dict[str, object] = {
        "repository": "registry.example.invalid/team/application",
        "build_paths": ["Dockerfile"],
    }
    descriptor: dict[str, object] = {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {"application": image},
    }
    if mapping == "deployments":
        image["deployments"] = [
            {
                "file": "deploy/base/deployment.yaml",
                "apiVersion": "apps/v1",
                "kind": "Deployment",
                "name": "application",
                "container": "application",
            }
        ]
    elif mapping == "render_paths":
        descriptor["render_paths"] = ["deploy/overlays/development"]
    descriptor_path.write_text(json.dumps(descriptor), encoding="utf-8")
    git(project, "init", "-q", "-b", "main")
    git(project, "add", ".keroack/images.json")
    git(project, "commit", "-qm", "descriptor")
    infra = tmp_path / "infra"
    for relative in (
        ".github/actions/images/prepare.sh",
        "tools/cmd/images/descriptor.jq",
        "tools/internal/images/scoped.sh",
    ):
        (infra / relative).parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(REPOSITORY_ROOT / relative, infra / relative)
    output = tmp_path / "github-output"

    result = run(
        [BASH, "--noprofile", "--norc", str(infra / ".github/actions/images/prepare.sh")],
        cwd=project,
        # A run under local CI must not take the local CI branch.
        env={
            "ACT": "",
            "KEROACK_LOCAL_IMAGE_REPOSITORY": "",
            "GITHUB_OUTPUT": str(output),
            "GITHUB_ACTION_PATH": str(infra / ".github/actions/images"),
            "GITHUB_EVENT_NAME": "pull_request",
            "GITHUB_HEAD_REF": "feature",
        },
        check=False,
    )

    if mapping is not None:
        assert result.returncode != 0
        assert "unsupported field" in result.stderr
        return
    assert result.returncode == 0, result.stderr
    assert result.stderr == ""
    outputs = dict(line.split("=", 1) for line in output.read_text(encoding="utf-8").splitlines())
    assert outputs["present"] == "true"
    assert "deployed" not in outputs
    assert outputs["client"] == "remote"
    assert outputs["git_ref"] == "refs/heads/feature"


def test_packaged_python_templates_reinstall_their_own_distribution() -> None:
    for kind in ("python-library", "python-service"):
        configuration = tomllib.loads(
            (SCAFFOLD / f"starter/{kind}/pyproject.toml").read_text(encoding="utf-8")
        )
        assert configuration["tool"]["uv"] == {
            "reinstall-package": ["__PYTHON_DISTRIBUTION_NAME__"]
        }


@pytest.mark.heavy
def test_locked_uv_refreshes_packaged_source_without_reinstalling_dependencies(
    tmp_path: Path,
) -> None:
    template = tomllib.loads(
        (SCAFFOLD / "starter/python-library/pyproject.toml").read_text(encoding="utf-8")
    )
    reinstall = template["tool"]["uv"]["reinstall-package"][0].replace(
        "__PYTHON_DISTRIBUTION_NAME__", "own-package"
    )
    project = tmp_path / "packaged project"
    package = project / "src/own_package"
    package.mkdir(parents=True)
    source = package / "__init__.py"
    data = package / "data.txt"
    source.write_text('VALUE = "one"\n', encoding="utf-8", newline="\n")
    data.write_text("one\n", encoding="utf-8", newline="\n")

    dependency = tmp_path / "third_party-1.0-py3-none-any.whl"
    with zipfile.ZipFile(dependency, "w") as wheel:
        wheel.writestr("third_party/__init__.py", 'VALUE = "third-party"\n')
        wheel.writestr(
            "third_party-1.0.dist-info/METADATA",
            "Metadata-Version: 2.1\nName: third-party\nVersion: 1.0\n",
        )
        wheel.writestr(
            "third_party-1.0.dist-info/WHEEL",
            "Wheel-Version: 1.0\nRoot-Is-Purelib: true\nTag: py3-none-any\n",
        )
        wheel.writestr("third_party-1.0.dist-info/RECORD", "")

    (project / "pyproject.toml").write_text(
        f'''[project]
name = "own-package"
version = "0.1.0"
requires-python = ">=3.14"
dependencies = ["third-party==1.0"]

[build-system]
requires = []
build-backend = "backend"
backend-path = ["."]

[tool.uv]
reinstall-package = ["{reinstall}"]

[tool.uv.sources]
third-party = {{ path = "{dependency.as_posix()}" }}
''',
        encoding="utf-8",
        newline="\n",
    )
    (project / "backend.py").write_text(
        """from pathlib import Path
from zipfile import ZipFile


def build_wheel(wheel_directory, config_settings=None, metadata_directory=None):
    del config_settings, metadata_directory
    destination = Path(wheel_directory) / "own_package-0.1.0-py3-none-any.whl"
    root = Path(__file__).parent
    records = (
        "own_package/__init__.py,,\\n"
        "own_package/data.txt,,\\n"
        "own_package-0.1.0.dist-info/METADATA,,\\n"
        "own_package-0.1.0.dist-info/WHEEL,,\\n"
        "own_package-0.1.0.dist-info/RECORD,,\\n"
    )
    with ZipFile(destination, "w") as wheel:
        wheel.write(root / "src/own_package/__init__.py", "own_package/__init__.py")
        wheel.write(root / "src/own_package/data.txt", "own_package/data.txt")
        wheel.writestr(
            "own_package-0.1.0.dist-info/METADATA",
            "Metadata-Version: 2.1\\nName: own-package\\nVersion: 0.1.0\\n",
        )
        wheel.writestr(
            "own_package-0.1.0.dist-info/WHEEL",
            "Wheel-Version: 1.0\\nRoot-Is-Purelib: true\\nTag: py3-none-any\\n",
        )
        wheel.writestr("own_package-0.1.0.dist-info/RECORD", records)
    return destination.name
""",
        encoding="utf-8",
        newline="\n",
    )
    environment_root = tmp_path / "project environment"
    environment = {
        "UV_CACHE_DIR": str(tmp_path / "uv cache"),
        "UV_PROJECT_ENVIRONMENT": str(environment_root),
    }
    run(["uv", "lock", "--offline"], cwd=project, env=environment)
    run(["uv", "sync", "--locked", "--offline", "--no-editable"], cwd=project, env=environment)

    source_stat = source.stat()
    data_stat = data.stat()
    source.write_text('VALUE = "two"\n', encoding="utf-8", newline="\n")
    data.write_text("two\n", encoding="utf-8", newline="\n")
    os.utime(source, ns=(source_stat.st_atime_ns, source_stat.st_mtime_ns))
    os.utime(data, ns=(data_stat.st_atime_ns, data_stat.st_mtime_ns))

    second = run(
        ["uv", "sync", "--locked", "--offline", "--no-editable"], cwd=project, env=environment
    )
    activity = f"{second.stdout}\n{second.stderr}"
    assert "own-package" in activity
    assert "third-party" not in activity
    python = environment_root / ("Scripts/python.exe" if os.name == "nt" else "bin/python")
    inspected = run(
        [
            python,
            "-c",
            (
                "import importlib.resources, json, own_package, third_party; "
                "print(json.dumps([own_package.VALUE, "
                "importlib.resources.files(own_package).joinpath('data.txt').read_text(), "
                "third_party.VALUE]))"
            ),
        ],
        cwd=project,
    )
    assert json.loads(inspected.stdout) == ["two", "two\n", "third-party"]
