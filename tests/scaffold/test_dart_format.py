import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

from conftest import (
    REPOSITORY_ROOT,
    git,
    initialize_repository,
    make_executable,
    rendered_pre_commit,
    run,
)

pytestmark = pytest.mark.heavy


def format_hook(toolchain: str) -> str:
    source = (rendered_pre_commit(toolchain)).read_text(encoding="utf-8")
    start = source.index("      - id: dart-format\n")
    end = source.index("      - id: ", start + 1)
    return source[start:end]


def format_repository(
    tmp_path: Path, toolchain: str, *, owned: bool
) -> tuple[Path, Path, dict[str, str], list[str]]:
    root = tmp_path / "formatter project with spaces"
    files = {
        ".pre-commit-config.yaml": "repos:\n  - repo: local\n    hooks:\n" + format_hook(toolchain),
        "README.md": "Fixture.\n",
        "third_party/root.dart": "UNFORMATTED upstream\n",
        "packages/nested/third_party/vendor.dart": "UNFORMATTED nested upstream\n",
    }
    owned_names = (
        ["lib/owned file.dart", "packages/app/lib/owned.dart", "third_partyish/owned.dart"]
        if owned
        else []
    )
    for name in owned_names:
        files[name] = "void main() {}\n"
    files["third_party/keroack/infra/tools/cmd/project/run-sdk.sh"] = (
        REPOSITORY_ROOT / "tools/cmd/project/run-sdk.sh"
    ).read_text(encoding="utf-8")
    initialize_repository(root, files)
    dependency = tmp_path / "dependency source"
    initialize_repository(dependency, {"upstream.dart": "UNFORMATTED submodule upstream\n"})
    git(root, "submodule", "add", str(dependency), "third_party/initialized module")
    if os.name != "nt":
        (root / "linked.dart").symlink_to("third_party/root.dart")
        git(root, "add", "linked.dart")
    (root / "untracked.dart").write_text("UNFORMATTED untracked\n", encoding="utf-8")
    binaries = tmp_path / "fake dart tools"
    binaries.mkdir()
    capture = tmp_path / "dart invocation.jsonl"
    make_executable(
        binaries / "dart",
        f"#!{sys.executable}\n"
        + """import json
import os
import subprocess
import sys
from pathlib import Path

arguments = sys.argv[1:]
with Path(os.environ["DART_CAPTURE"]).open("a", encoding="utf-8") as stream:
    stream.write(json.dumps(arguments) + "\\n")
if arguments[:3] != ["format", "--output=none", "--set-exit-if-changed"]:
    raise SystemExit(91)
filenames = arguments[3:]
paths = list(Path(".").rglob("*.dart")) if "." in filenames else [Path(name) for name in filenames]
unformatted = any("UNFORMATTED" in path.read_text(encoding="utf-8") for path in paths)
raise SystemExit(1 if unformatted else 0)
""",
    )
    environment = {
        "PATH": f"{binaries}{os.pathsep}{os.environ['PATH']}",
        "PRE_COMMIT_HOME": str(tmp_path / "precommit home"),
        "DART_CAPTURE": str(capture),
    }
    return root, capture, environment, owned_names


def run_format_hook(root: Path, environment: dict[str, str]) -> subprocess.CompletedProcess[str]:
    return run(
        [sys.executable, "-m", "pre_commit", "run", "dart-format", "--all-files"],
        cwd=root,
        env=environment,
        check=False,
    )


@pytest.mark.parametrize("toolchain", ["dart", "flutter"])
def test_actual_dart_hook_passes_only_owned_tracked_files_and_preserves_failure(
    tmp_path: Path, toolchain: str
) -> None:
    root, capture, environment, owned = format_repository(tmp_path, toolchain, owned=True)
    upstream = {
        path: path.read_bytes()
        for path in (
            root / "third_party/root.dart",
            root / "packages/nested/third_party/vendor.dart",
            root / "third_party/initialized module/upstream.dart",
        )
    }
    result = run_format_hook(root, environment)
    assert result.returncode == 0, result.stdout + result.stderr
    calls = [json.loads(line) for line in capture.read_text(encoding="utf-8").splitlines()]
    filenames = [name for call in calls for name in call[3:]]
    assert sorted(filenames) == sorted(owned)
    assert all(call[:3] == ["format", "--output=none", "--set-exit-if-changed"] for call in calls)
    assert all(path.read_bytes() == content for path, content in upstream.items())

    bad_file = root / owned[0]
    bad_file.write_text("UNFORMATTED owned\n", encoding="utf-8")
    result = run_format_hook(root, environment)
    assert result.returncode == 1
    assert "Failed" in result.stdout
    assert bad_file.read_text(encoding="utf-8") == "UNFORMATTED owned\n"
    assert all(path.read_bytes() == content for path, content in upstream.items())


@pytest.mark.parametrize("toolchain", ["dart", "flutter"])
def test_actual_dart_hook_skips_when_only_upstream_dart_is_tracked(
    tmp_path: Path, toolchain: str
) -> None:
    root, capture, environment, _ = format_repository(tmp_path, toolchain, owned=False)
    result = run_format_hook(root, environment)
    assert result.returncode == 0, result.stdout + result.stderr
    assert "(no files to check)" in result.stdout
    assert not capture.exists()
