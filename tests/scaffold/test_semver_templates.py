import os
import shutil
from pathlib import Path

import pytest

from conftest import REPOSITORY_ROOT, run, write_text

pytestmark = pytest.mark.heavy

RUST_BUILD_RS = (
    REPOSITORY_ROOT / "scaffold/templates/starter/rust-workspace/crates/__PACKAGE_NAME__/build.rs"
)
GO_VERSION = REPOSITORY_ROOT / "scaffold/templates/starter/go-module/version.go"
GO_VERSION_TEST = REPOSITORY_ROOT / "scaffold/templates/starter/go-module/version_test.go"
CMAKE_LISTS = REPOSITORY_ROOT / "scaffold/templates/starter/cmake-project/CMakeLists.txt"

INVALID_VERSIONS = (
    "1.2.3\n",
    "v01.2.3\n",
    "v1.2.3-dev.1\n",
    "v1.2.3-rc.01\n",
    "v1.2.3-alpha\n",
    "v1.2.3+meta\n",
    "v1.2.3\nv1.2.4\n",
)


@pytest.mark.skipif(shutil.which("rustc") is None, reason="rustc is not installed")
def test_rust_starter_build_rs_enforces_semver_2_0_0(tmp_path: Path) -> None:
    root = tmp_path / "rust-project"
    manifest_dir = root / "crates" / "demo"
    manifest_dir.mkdir(parents=True)
    binary = tmp_path / "build_rs_bin"
    run(
        ["rustc", "--edition=2024", str(RUST_BUILD_RS), "-o", str(binary)],
        cwd=tmp_path,
        env=os.environ,
    )

    env = {
        "CARGO_MANIFEST_DIR": str(manifest_dir),
        "GIT_CEILING_DIRECTORIES": str(tmp_path),
        "PROJECT_GIT_OID": "feed123",
    }
    for raw, expected in (
        ("v1.2.3\n", "1.2.3+feed123"),
        ("v1.2.3-rc.1\n", "1.2.3-rc.1+feed123"),
        ("v0.0.0-alpha.0\n", "0.0.0-alpha.0+feed123"),
    ):
        write_text(root / "version.txt", raw)
        completed = run([str(binary)], cwd=root, env=env)
        assert f"cargo::rustc-env=PROJECT_VERSION={expected}\n" in completed.stdout

    for bad in INVALID_VERSIONS:
        write_text(root / "version.txt", bad)
        refused = run([str(binary)], cwd=root, env=env, check=False)
        assert refused.returncode != 0, bad
        assert "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]" in refused.stderr


@pytest.mark.skipif(shutil.which("go") is None, reason="go is not installed")
def test_go_starter_version_enforces_semver_2_0_0(tmp_path: Path) -> None:
    root = tmp_path / "go-project"
    root.mkdir()
    write_text(root / "go.mod", "module demo\n\ngo 1.24\n")
    write_text(
        root / "version.go",
        GO_VERSION.read_text(encoding="utf-8").replace("__PACKAGE_NAME__", "demo"),
    )
    write_text(
        root / "version_test.go",
        GO_VERSION_TEST.read_text(encoding="utf-8").replace("__PACKAGE_NAME__", "demo"),
    )

    for raw in ("v1.2.3\n", "v1.2.3-rc.1\n", "v0.1.0-beta.2\n"):
        write_text(root / "version.txt", raw)
        run(["go", "test", "-count=1", "."], cwd=root)

    for bad in ("1.2.3\n", "v01.2.3\n", "v1.2.3-dev.1\n", "v1.2.3-rc.01\n"):
        write_text(root / "version.txt", bad)
        refused = run(["go", "test", "-count=1", "."], cwd=root, check=False)
        assert refused.returncode != 0, bad
        assert "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]" in refused.stdout + refused.stderr


@pytest.mark.skipif(shutil.which("cmake") is None, reason="cmake is not installed")
def test_cmake_starter_splits_numeric_project_version_from_full_semver(tmp_path: Path) -> None:
    lines = CMAKE_LISTS.read_text(encoding="utf-8").splitlines()
    start = next(i for i, line in enumerate(lines) if line.startswith("file(READ version.txt"))
    end = next(i for i, line in enumerate(lines) if line.startswith("project("))
    snippet = "\n".join(lines[start:end]) + '\nmessage(STATUS "CORE=${CMAKE_MATCH_1}")\n'
    snippet += 'message(STATUS "SEMVER=${PROJECT_SEMVER}")\n'

    root = tmp_path / "cmake-project"
    root.mkdir()
    script = root / "check.cmake"
    write_text(script, snippet)

    for raw, core, semver in (
        ("v1.2.3\n", "1.2.3", "1.2.3"),
        ("v1.2.3-rc.1\n", "1.2.3", "1.2.3-rc.1"),
        ("v0.0.0-alpha.0\n", "0.0.0", "0.0.0-alpha.0"),
    ):
        write_text(root / "version.txt", raw)
        completed = run(["cmake", "-P", str(script)], cwd=root)
        assert f"-- CORE={core}\n" in completed.stdout
        assert f"-- SEMVER={semver}\n" in completed.stdout

    for bad in INVALID_VERSIONS:
        write_text(root / "version.txt", bad)
        refused = run(["cmake", "-P", str(script)], cwd=root, check=False)
        assert refused.returncode != 0, bad
        assert "vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N]" in refused.stderr
