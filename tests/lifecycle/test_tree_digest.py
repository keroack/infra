import os
import stat
import sys
from collections.abc import Iterator
from pathlib import Path

import pytest

from conftest import extended_length_path, run, tree_digest

pytestmark = pytest.mark.heavy


def test_tree_digest_frames_records_and_propagates_scandir_errors(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    split = tmp_path / "split"
    joined = tmp_path / "joined"
    for directory in (split, joined):
        directory.mkdir()
    (split / "a").write_bytes(b"left")
    (split / "b").write_bytes(b"right")
    file_mode = stat.S_IMODE((split / "b").lstat().st_mode)
    (joined / "a").write_bytes(b"leftb\0" + f"{file_mode:o}\0file\0right".encode())

    assert tree_digest(split) != tree_digest(joined)

    (split / "blocked").mkdir()
    real_scandir = os.scandir

    def deny_blocked(path: str | os.PathLike[str]) -> Iterator[os.DirEntry[str]]:
        if os.path.basename(os.fspath(path)) == "blocked":
            raise PermissionError("injected scandir denial")
        return real_scandir(path)

    with monkeypatch.context() as scoped:
        scoped.setattr(os, "scandir", deny_blocked)
        with pytest.raises(PermissionError, match="injected scandir denial"):
            tree_digest(split)
    assert os.scandir is real_scandir


def test_tree_digest_records_links_or_junctions_without_traversal(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    tree = tmp_path / "tree"
    tree.mkdir()
    windows = os.name == "nt"
    byte_names = sys.platform.startswith("linux")
    link = tree / (os.fsdecode(b"link-\xfd") if byte_names else "external")
    target_a = tmp_path / (os.fsdecode(b"outside-\xfe") if byte_names else "outside-a")
    target_b = tmp_path / (os.fsdecode(b"outside-\xff") if byte_names else "outside-b")
    for target in (target_a, target_b):
        target.mkdir()
        (target / "value.bin").write_bytes(b"same")

    def point_to(target: Path) -> None:
        if windows:
            command = ["cmd.exe", "/d", "/c", "mklink", "/J", os.fspath(link), os.fspath(target)]
            run(command, cwd=tmp_path)
            assert os.path.isjunction(link)
            return
        relative = os.path.relpath(os.fsencode(target), os.fsencode(tree))
        os.symlink(relative, os.fsencode(link), target_is_directory=True)

    point_to(target_a)
    linked = tree_digest(tree)
    outside_value = target_a / "value.bin"
    outside_value.write_bytes(b"changed outside the tree")
    assert tree_digest(tree) == linked
    if not windows:
        outside_value.unlink()
        target_a.rmdir()
        assert tree_digest(tree) == linked

    link.rmdir() if windows else link.unlink()
    point_to(target_b)
    assert tree_digest(tree) != linked

    if windows:
        long_file = tree.joinpath(*(["x" * 40] * 6), "value.bin")
        assert len(os.path.abspath(long_file)) > 260
        long_file = extended_length_path(long_file)
        long_file.parent.mkdir(parents=True)
        long_file.write_bytes(b"before")
        before = tree_digest(tree)
        long_file.write_bytes(b"after")
        assert tree_digest(tree) != before

    raced = tree / "raced"
    raced.mkdir()
    real_scandir = os.scandir

    def replace_before_scan(path: str | os.PathLike[str]) -> Iterator[os.DirEntry[str]]:
        if os.path.basename(os.fspath(path)) == raced.name:
            raced.rmdir()
            if windows:
                run(
                    ["cmd.exe", "/d", "/c", "mklink", "/J", os.fspath(raced), os.fspath(target_b)],
                    cwd=tmp_path,
                )
            else:
                os.symlink(target_b, raced, target_is_directory=True)
        return real_scandir(path)

    with monkeypatch.context() as scoped:
        scoped.setattr(os, "scandir", replace_before_scan)
        with pytest.raises(RuntimeError, match="filesystem entry changed while hashing"):
            tree_digest(tree)
    assert os.scandir is real_scandir
