import shutil
import subprocess
import sys
from collections.abc import Iterable
from pathlib import Path
from platform import machine

import pytest

from conftest import HOST_ENGINE, REPOSITORY_ROOT, bash, make_executable, posix, started_files

pytestmark = pytest.mark.heavy

ENGINE = REPOSITORY_ROOT / HOST_ENGINE
# What every project develops with, registry.toml's [project] develop.
EVERY_PROJECT = ("bash", "direnv", "gh", "git", "jq", "node", "pwsh", "python", "ripgrep", "uv")


def selection(capabilities: Iterable[str]) -> list[str]:
    """The arguments setup passes for capabilities: each once, in the plan's sorted order."""
    return [argument for name in sorted(set(capabilities)) for argument in ("--capability", name)]


def setup_project(
    tmp_path: Path, starter: str, platforms: str | None, tools: str | None = None
) -> tuple[Path, dict[str, str], Path]:
    root = tmp_path / "project with spaces"
    infra = root / "third_party/keroack/infra"
    dest = infra / "tools/cmd/project"
    dest.mkdir(parents=True)
    shutil.copy2(REPOSITORY_ROOT / "tools/cmd/project/setup.sh", dest / "setup.sh")
    # The setup's preflight names the pinned installer and registry; the engine plans from the
    # real registry.
    (infra / "scaffold/templates").mkdir(parents=True)
    (infra / "scaffold/templates/registry.toml").write_text("fixture\n", encoding="utf-8")
    (infra / "install.sh").write_text("fixture\n", encoding="utf-8")
    (infra / "provision").mkdir()
    (root / ".keroack").mkdir()
    text = '[project]\nschema = 1\nname = "setup-test"\n'
    if tools is not None:
        text += f'[project.tools]\nlight = "{tools}"\n'
    (root / ".keroack/project.toml").write_text(text, encoding="utf-8")
    for relative, content in started_files(starter, platforms, "setup_test").items():
        (root / relative).parent.mkdir(parents=True, exist_ok=True)
        (root / relative).write_text(content, encoding="utf-8")
    capture = tmp_path / "provision arguments"
    # Plans come from the real engine; every other call is captured.
    make_executable(
        infra / "provision/packages.sh",
        "#!/bin/bash\n"
        f'if [[ "$1" == project ]]; then exec "{posix(ENGINE)}" "$@"; fi\n'
        'printf "%s\\0" "$@" > "$CAPTURE_PATH"\nexit "${INSTALL_STATUS:-0}"\n',
    )
    return root, {"CAPTURE_PATH": str(capture)}, capture


def run_setup(
    root: Path, arguments: list[str], environment: dict[str, str]
) -> subprocess.CompletedProcess[str]:
    runner = root / "third_party/keroack/infra/tools/cmd/project/setup.sh"
    return bash(runner, posix(root), *arguments, cwd=root.parent, env=environment, check=False)


def test_default_python_setup_adds_the_declared_tools(tmp_path: Path) -> None:
    root, environment, capture = setup_project(tmp_path, "python-workspace", None, "rsync go")
    result = run_setup(root, ["install"], environment)
    assert result.returncode == 0, result.stderr
    expected = ["install", *selection((*EVERY_PROJECT, "go", "rsync"))]
    assert capture.read_text(encoding="utf-8").removesuffix("\0").split("\0") == expected


# The engine plans for the host it runs on; these selections are a Linux host's.
@pytest.mark.skipif(not sys.platform.startswith("linux"), reason="Linux host selections")
@pytest.mark.parametrize(
    ("starter", "platforms", "capabilities", "elsewhere"),
    [
        ("dart-tui", "linux macos windows", [], ["macos", "windows"]),
        ("flutter-app", "web", ["chrome"], []),
        (
            "flutter-app",
            "android linux web windows",
            ["android", "chrome", "flutter-native"],
            ["windows"],
        ),
    ],
)
def test_default_setup_composes_only_selected_host_capabilities(
    tmp_path: Path, starter: str, platforms: str, capabilities: list[str], elsewhere: list[str]
) -> None:
    root, environment, capture = setup_project(tmp_path, starter, platforms)
    result = run_setup(root, ["install"], environment)
    assert result.returncode == 0, result.stderr
    sdk = "dart" if starter == "dart-tui" else "flutter"
    expected = ["install", *selection((*EVERY_PROJECT, sdk, *capabilities))]
    assert capture.read_text(encoding="utf-8").removesuffix("\0").split("\0") == expected
    for platform in elsewhere:
        assert f"Platform {platform} requires another native host." in result.stderr


@pytest.mark.parametrize(
    "selection", [["--capability", "chrome"], ["--capability=flutter-native"], ["flutter"], ["all"]]
)
def test_explicit_setup_selection_bypasses_project_defaults(
    tmp_path: Path, selection: list[str]
) -> None:
    root, environment, capture = setup_project(tmp_path, "flutter-app", "web")
    arguments = ["install", *selection, "--elevation", "never"]
    result = run_setup(root, arguments, environment)
    assert result.returncode == 0, result.stderr
    assert capture.read_text(encoding="utf-8").removesuffix("\0").split("\0") == arguments


@pytest.mark.parametrize("defect", ["missing", "two-toolchains"])
def test_an_unplannable_project_refuses_before_provisioning(tmp_path: Path, defect: str) -> None:
    root, environment, capture = setup_project(tmp_path, "flutter-app", "web")
    marker = root / ".keroack/project.toml"
    if defect == "missing":
        marker.unlink()
    else:
        (root / "go.mod").write_text("module setup_test\n", encoding="utf-8")
    before = marker.read_bytes() if marker.exists() else None
    result = run_setup(root, ["install"], environment)
    assert result.returncode != 0
    if defect == "missing":
        assert ".keroack/project.toml must be a regular, non-symlinked file" in result.stderr
    else:
        assert "unable to plan the project" in result.stderr
    assert not capture.exists()
    assert (marker.read_bytes() if marker.exists() else None) == before


# Stubs rendered before the consumer contract passed a kind and a profile first.
def test_setup_refuses_the_retired_kind_and_profile_form(tmp_path: Path) -> None:
    root, environment, capture = setup_project(tmp_path, "flutter-app", "web")
    result = run_setup(root, ["flutter-app", "dev-dart", "verify"], environment)
    assert result.returncode != 0
    assert "unknown task: flutter-app" in result.stderr
    assert not capture.exists()


@pytest.mark.parametrize("status", [0, 7, 194])
@pytest.mark.parametrize(
    "arguments",
    [
        ["--elevation=never"],
        ["--root", "jq=/sdk with spaces", "--elevation", "allow"],
        ["jq", "--root=jq=/sdk with spaces", "--repair-extraction-metadata"],
        pytest.param(
            ["flutter", "--root", "flutter=/sdk", "--fresh-frozen-flutter", "--elevation=never"],
            marks=pytest.mark.skipif(
                not sys.platform.startswith("linux")
                or machine().lower() not in {"x86_64", "amd64"},
                reason="Linux x64 frozen install",
            ),
        ),
        ["jq", "--root", "jq=/sdk with spaces/'quote\"trailing\\"],
    ],
)
def test_install_preserves_options_argv_and_status(
    tmp_path: Path, status: int, arguments: list[str]
) -> None:
    root, environment, capture = setup_project(tmp_path, "python-workspace", None)
    arguments = [argument.replace("/sdk", posix(tmp_path / "sdk")) for argument in arguments]
    environment["INSTALL_STATUS"] = str(status)
    result = run_setup(root, ["install", *arguments], environment)
    assert result.returncode == status, result.stderr
    defaults = selection(EVERY_PROJECT) if arguments[0].startswith("--") else []
    assert capture.read_text().removesuffix("\0").split("\0") == ["install", *defaults, *arguments]


def test_help_lists_install_without_the_retired_protocol(tmp_path: Path) -> None:
    root, environment, capture = setup_project(tmp_path, "python-workspace", None)
    result = run_setup(root, ["help"], environment)
    assert result.returncode == 0, result.stderr
    assert any(line.strip().startswith("install ") for line in result.stdout.splitlines())
    assert "<task>" in result.stdout
    assert "profile" not in result.stdout
    assert "KIND" not in result.stdout
    assert not capture.exists()


@pytest.mark.parametrize(
    "relative", ["install.sh", "provision/packages.sh", "scaffold/templates/registry.toml"]
)
@pytest.mark.parametrize("defect", ["missing", "symlink"])
def test_install_requires_trusted_task_files_before_planning(
    tmp_path: Path, relative: str, defect: str
) -> None:
    root, environment, capture = setup_project(tmp_path, "python-workspace", None)
    path = root / "third_party/keroack/infra" / relative
    path.unlink()
    if defect == "symlink":
        target = tmp_path / "untrusted file"
        target.write_text("exit 77\n")
        path.symlink_to(target)
    result = run_setup(root, ["install"], environment)
    assert result.returncode != 0
    assert f"{relative} must be a regular, non-symlinked file" in result.stderr
    assert not capture.exists()
