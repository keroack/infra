"""create-github-repository.sh: a preview that writes nothing, then on --apply a private
repository and its disabled `main` ruleset, bound to the GitHub Actions App."""

import json
import os
import subprocess
from collections.abc import Mapping, Sequence
from pathlib import Path
from typing import Any

import pytest

from conftest import REPOSITORY_ROOT, assert_failure, bash, make_executable, write_text

pytestmark = pytest.mark.heavy

SCRIPT = REPOSITORY_ROOT / "tools/cmd/project/create-github-repository.sh"

# Replies in call order; a call past the queue fails, so a test names every call it allows.
FAKE_GH = """#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
arguments = sys.argv[1:]
stdin = sys.stdin.read() if "-" in arguments else ""
with Path(os.environ["FAKE_GH_LOG"]).open("a", encoding="utf-8") as stream:
    stream.write(json.dumps({"argv": arguments, "stdin": stdin}) + "\\n")
queue = Path(os.environ["FAKE_GH_QUEUE"])
replies = json.loads(queue.read_text(encoding="utf-8"))
if not replies:
    raise SystemExit("unexpected gh call")
reply = replies.pop(0)
queue.write_text(json.dumps(replies), encoding="utf-8")
if reply.get("stdout") is not None:
    print(reply["stdout"])
raise SystemExit(reply.get("status", 0))
"""


def create(
    tmp_path: Path, replies: Sequence[Mapping[str, object]], *args: str, service: bool = False
) -> tuple[subprocess.CompletedProcess[str], list[dict[str, Any]]]:
    project, tools = tmp_path / "project", tmp_path / "bin"
    for directory in (project / ".keroack", project / ".github/workflows", tools):
        directory.mkdir(parents=True)
    write_text(project / ".keroack/project.toml", "[project]\nschema = 1\n")
    if service:
        write_text(project / ".github/workflows/build-image.yaml", "name: Images\n")
    make_executable(tools / "gh", FAKE_GH)
    queue, log = tmp_path / "queue.json", tmp_path / "log.jsonl"
    queue.write_text(json.dumps(replies), encoding="utf-8")
    log.touch()
    environment = {
        "PATH": f"{tools}{os.pathsep}{os.environ['PATH']}",
        "FAKE_GH_QUEUE": os.fspath(queue),
        "FAKE_GH_LOG": os.fspath(log),
    }
    result = bash(SCRIPT, *args, cwd=project, env=environment, check=False)
    calls = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
    return result, calls


PREFLIGHT: list[Mapping[str, object]] = [{"status": 0}, {"status": 1}]  # signed in; free name


def test_preview_reads_and_writes_nothing(tmp_path: Path) -> None:
    result, calls = create(tmp_path, PREFLIGHT, "keroack/sample")
    assert result.returncode == 0, result.stderr
    assert [call["argv"][:2] for call in calls] == [["auth", "status"], ["repo", "view"]]
    assert "Nothing was written" in result.stdout
    assert '"enforcement": "disabled"' in result.stdout


def test_apply_creates_the_private_repository_and_a_disabled_ruleset(tmp_path: Path) -> None:
    replies = [*PREFLIGHT, {"status": 0}, {"stdout": "42"}, {"stdout": "{}"}]
    result, calls = create(tmp_path, replies, "keroack/sample", "--apply", service=True)
    assert result.returncode == 0, result.stderr
    assert calls[2]["argv"] == [
        "repo",
        "create",
        "keroack/sample",
        "--private",
        "--source",
        ".",
        "--remote",
        "origin",
    ]
    assert calls[3]["argv"][:4] == ["api", "--method", "POST", "repos/keroack/sample/rulesets"]
    ruleset = json.loads(str(calls[3]["stdin"]))
    assert ruleset["enforcement"] == "disabled"
    assert ruleset["conditions"]["ref_name"]["include"] == ["refs/heads/main"]
    rules = {rule["type"]: rule.get("parameters") for rule in ruleset["rules"]}
    assert set(rules) == {"deletion", "non_fast_forward", "pull_request", "required_status_checks"}
    assert rules["pull_request"]["required_approving_review_count"] == 1
    # A service builds its images and deploys none, so it requires the quality aggregate alone.
    assert rules["required_status_checks"]["required_status_checks"] == [
        {"context": "Project checks", "integration_id": 15368}
    ]
    assert calls[4]["argv"] == ["api", "repos/keroack/sample/rulesets/42"]


def test_an_existing_repository_or_a_refused_ruleset_fails(tmp_path: Path) -> None:
    result, calls = create(tmp_path / "taken", [{"status": 0}, {"status": 0}], "keroack/sample")
    assert_failure(result, "keroack/sample already exists")
    assert len(calls) == 2
    replies = [*PREFLIGHT, {"status": 0}, {"status": 1}]
    result, calls = create(tmp_path / "free", replies, "keroack/sample", "--apply")
    assert_failure(result, "GitHub refused its ruleset")
    assert len(calls) == 4


def test_it_needs_a_project_root_and_one_repository(tmp_path: Path) -> None:
    for args in ((), ("sample",), ("keroack/sample", "--force")):
        assert_failure(bash(SCRIPT, *args, cwd=tmp_path, check=False), "Usage:")
    assert_failure(
        bash(SCRIPT, "keroack/sample", cwd=tmp_path, check=False), "a scaffolded project's root"
    )
