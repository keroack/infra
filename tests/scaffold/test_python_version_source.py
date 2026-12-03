import shutil
import subprocess
import sys
from pathlib import Path

import pytest

from conftest import REPOSITORY_ROOT, commit_all, git, run, write_text

pytestmark = pytest.mark.heavy

VERSION_SOURCE = REPOSITORY_ROOT / "scaffold/templates/toolchain/python-package/version.py"
REPORT = "import runpy, sys; print(runpy.run_path(sys.argv[1])['__version__'])"


@pytest.fixture
def source(tmp_path: Path) -> Path:
    root = tmp_path / "source tree"
    root.mkdir()
    shutil.copy(VERSION_SOURCE, root / "version.py")
    write_text(root / "version.txt", "v1.2.3\n")
    return root


def version(
    root: Path, *, project_git_oid: str = "", check: bool = True
) -> subprocess.CompletedProcess[str]:
    # Git stops at the fixture's parent, so no surrounding checkout names a commit.
    env = {"GIT_CEILING_DIRECTORIES": str(root.parent), "PROJECT_GIT_OID": project_git_oid}
    return run(
        [sys.executable, "-I", "-c", REPORT, root / "version.py"], cwd=root, env=env, check=check
    )


def test_a_checkout_reports_its_release_and_commit_dirty_while_it_has_changes(source: Path) -> None:
    git(source, "init", "-q", "-b", "main")
    commit_all(source, "fixture")
    commit = git(source, "rev-parse", "--short", "HEAD").stdout.strip()
    assert version(source, project_git_oid="feed123").stdout == f"1.2.3+{commit}\n"
    write_text(source / "notes.txt", "uncommitted\n")
    assert version(source).stdout == f"1.2.3+{commit}.dirty\n"


def test_a_checkout_before_its_first_commit_names_no_commit(source: Path) -> None:
    git(source, "init", "-q", "-b", "main")
    assert version(source, project_git_oid="feed123").stdout == "1.2.3+unknown\n"


def test_outside_a_checkout_project_git_oid_names_the_commit(source: Path) -> None:
    assert version(source, project_git_oid="feed123").stdout == "1.2.3+feed123\n"
    refused = version(source, check=False)
    assert refused.returncode != 0
    assert "a Git checkout or PROJECT_GIT_OID must name the commit" in (refused.stderr)


def test_a_source_distribution_keeps_the_version_it_was_built_with(source: Path) -> None:
    write_text(
        source / "PKG-INFO", "Metadata-Version: 2.4\nName: sample\nVersion: 1.2.3+abc1234.dirty\n"
    )
    assert version(source).stdout == "1.2.3+abc1234.dirty\n"


@pytest.mark.parametrize(
    ("raw", "pep440"),
    [
        ("v1.2.3-alpha.0\n", "1.2.3a0"),
        ("v1.2.3-alpha.1\n", "1.2.3a1"),
        ("v1.2.3-alpha.10\n", "1.2.3a10"),
        ("v1.2.3-beta.2\n", "1.2.3b2"),
        ("v1.2.3-rc.1\n", "1.2.3rc1"),
    ],
)
def test_prereleases_translate_one_to_one_to_pep440(source: Path, raw: str, pep440: str) -> None:
    write_text(source / "version.txt", raw)
    assert version(source, project_git_oid="feed123").stdout == f"{pep440}+feed123\n"


@pytest.mark.parametrize(
    "text",
    [
        "1.2.3\n",
        "v01.2.3\n",
        "v1.2\n",
        "v1.2.3\nv1.2.4\n",
        "v1.2.3-dev.1\n",
        "v1.2.3-alpha.01\n",
        "v1.2.3-alpha\n",
        "v1.2.3+meta\n",
    ],
)
def test_version_txt_holds_one_release(source: Path, text: str) -> None:
    write_text(source / "version.txt", text)
    refused = version(source, project_git_oid="feed123", check=False)
    assert refused.returncode != 0
    assert "version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line" in refused.stderr
