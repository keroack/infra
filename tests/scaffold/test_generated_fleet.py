import os
import time
from pathlib import Path

import pytest

from conftest import (
    GENERATED_STARTERS,
    GeneratedFleet,
    git,
    make_isolated_source,
    read_toml,
    tree_digest,
    write_text,
)

pytestmark = pytest.mark.heavy


def test_generated_fleet_creates_every_kind_without_the_shell_renderer(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    source = make_isolated_source(tmp_path)
    sentinel = source / "scaffold/templates/base/captured.txt"
    write_text(sentinel, "uncommitted template captured by the fleet\n")
    monkeypatch.setattr("conftest.REPOSITORY_ROOT", source)
    root = tmp_path / "shared fleet"
    fleet = GeneratedFleet(root)
    snapshot = fleet.source
    assert read_ready(root, "isolated-source") == tree_digest(snapshot)
    assert git(snapshot, "show", "HEAD:scaffold/templates/base/captured.txt").stdout == (
        "uncommitted template captured by the fleet\n"
    )
    write_text(sentinel, "later source edits must not reach the fleet\n")
    for starter in GENERATED_STARTERS:
        try:
            project = fleet.project(starter)
        except pytest.fail.Exception as error:
            raise AssertionError(
                f"fleet must create {starter} without the shell renderer"
            ) from error
        assert project == root / "projects" / starter / "parent with spaces" / f"sample-{starter}"
        marker = read_toml(project / ".keroack/project.toml")["project"]
        assert marker == {
            "schema": 1,
            "id": f"sample-{starter}",
            "name": f"sample-{starter}",
            **({"modes": ["heavy"]} if starter == "dart-tui" else {}),
        }
        assert (project / "captured.txt").read_text(encoding="utf-8") == (
            "uncommitted template captured by the fleet\n"
        )
        assert read_ready(root, starter) == tree_digest(project)
        assert not (root / "staging" / starter).exists()
        assert git(project, "status", "--porcelain").stdout == ""
        assert GeneratedFleet(root).project(starter) == project


def test_generated_fleet_preserves_a_stalled_builder(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    root = tmp_path / "shared fleet"
    lock = root / "locks" / "python-workspace"
    lock.mkdir(parents=True)
    heartbeat = lock / "heartbeat"
    write_text(heartbeat, "999999\n")
    stale_time = time.time() - 60
    os.utime(heartbeat, (stale_time, stale_time))
    for path in ("staging/python-workspace/partial.txt", "projects/python-workspace/partial.txt"):
        (root / path).parent.mkdir(parents=True, exist_ok=True)
        write_text(root / path, "preserve partial build\n")
    before = tree_digest(root)
    monkeypatch.setattr("conftest._FLEET_BUILD_TIMEOUT_SECONDS", 0.0)

    def reject_build(self: GeneratedFleet, starter: str) -> Path:
        pytest.fail("a waiter reclaimed an existing builder lock")

    monkeypatch.setattr(GeneratedFleet, "_build", reject_build)

    with pytest.raises(pytest.fail.Exception, match="preserved builder state"):
        GeneratedFleet(root).project("python-workspace")

    assert tree_digest(root) == before


def test_generated_fleet_waiters_share_one_publication(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    from concurrent.futures import ThreadPoolExecutor
    from threading import Event

    root = tmp_path / "shared fleet"
    started, waiting, release = Event(), Event(), Event()
    builds: list[str] = []

    def build(self: GeneratedFleet, starter: str) -> Path:
        builds.append(starter)
        started.set()
        assert release.wait(5)
        project = root / "projects" / starter / "parent with spaces" / f"sample-{starter}"
        project.mkdir(parents=True)
        write_text(project / "fixture.txt", "published\n")
        return project

    def wait(seconds: float) -> None:
        waiting.set()
        assert release.wait(5)

    monkeypatch.setattr(GeneratedFleet, "_build", build)
    monkeypatch.setattr("conftest.time.sleep", wait)
    with ThreadPoolExecutor(max_workers=2) as pool:
        first = pool.submit(GeneratedFleet(root).project, "python-workspace")
        assert started.wait(5)
        second = pool.submit(GeneratedFleet(root).project, "python-workspace")
        assert waiting.wait(5)
        release.set()
        assert first.result(timeout=5) == second.result(timeout=5)
    project = first.result()
    assert builds == ["python-workspace"]
    assert read_ready(root, "python-workspace") == tree_digest(project)
    assert (root / "locks/python-workspace").is_dir()


def test_generated_fleet_rejects_an_unauthenticated_ready_marker(tmp_path: Path) -> None:
    root = tmp_path / "shared fleet"
    project = root / "projects/python-workspace/parent with spaces/sample-python-workspace"
    project.mkdir(parents=True)
    write_text(project / "fixture.txt", "built\n")
    ready = root / "ready/python-workspace.ok"
    ready.parent.mkdir(parents=True)
    write_text(ready, "")

    with pytest.raises(pytest.fail.Exception, match="invalid ready marker"):
        GeneratedFleet(root).project("python-workspace")


def read_ready(root: Path, starter: str) -> str:
    return (root / "ready" / f"{starter}.ok").read_text(encoding="utf-8").strip()
