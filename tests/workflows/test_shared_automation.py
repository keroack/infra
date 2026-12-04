import base64
import hashlib
import io
import json
import os
import re
import shlex
import shutil
import stat
import sys
import tarfile
from collections.abc import Callable
from dataclasses import dataclass
from pathlib import Path
from typing import Any

import pytest
import yaml

from conftest import (
    BASH,
    REPOSITORY_ROOT,
    bash,
    bash_fixture_command,
    commit_all,
    git,
    github_file,
    initialize_repository,
    interrupt_bash,
    jq_windows_stdout,
    make_executable,
    parse_github_output,
    path_from_bash,
    posix,
    rendered_pre_commit,
    run,
)


@pytest.fixture(autouse=True)
def no_ambient_cache_bindings(monkeypatch: pytest.MonkeyPatch) -> None:
    for name in (
        "KEROACK_LAYER_CACHE_PROJECT",
        "KEROACK_LAYER_CACHE_AUTHFILE",
        "KEROACK_LAYER_CACHE_CA",
    ):
        monkeypatch.delenv(name, raising=False)


# The engine a shared action's steps call: it logs each call, installs and plans nothing, and
# runs a confined command, unless the runner cannot raise loopback in a network of its own.
FAKE_ENGINE = """#!/bin/bash
printf '%s\\n' "$*" >> "$ENGINE_LOG"
case "$1 ${2:-}" in
  "install "* | "project collect" | "project select" | "project check-run") exit 0 ;;
  "confine "*)
    if [[ -n "${CONFINE_REFUSES:-}" ]]; then
      echo 'error: loopback stays down: operation not permitted' >&2
      exit 1
    fi
    while [[ "$1" != -- ]]; do shift; done
    shift
    exec "$@"
    ;;
esac
exit 1
"""

# Any request for privilege, sudo's or sysctl's, is logged and refused.
PRIVILEGE_SHIM = """#!/bin/bash
printf '%s\\n' "${0##*/} $*" >> "$PRIVILEGE_LOG"
exit 97
"""


@dataclass
class SimulatedRunner:
    """A Linux runner outside act: a copy of Infra's actions in a Git repository of its own, with
    the catalog and a fake engine, a committed consumer, and sudo and sysctl shims first on PATH."""

    infra: Path
    consumer: Path
    temp: Path
    environment: dict[str, str]

    def engine_calls(self) -> list[str]:
        log = Path(self.environment["ENGINE_LOG"])
        return log.read_text(encoding="utf-8").splitlines() if log.exists() else []

    def installs(self) -> list[str]:
        return [call for call in self.engine_calls() if call.startswith("install ")]

    def privilege_requests(self) -> list[str]:
        log = Path(self.environment["PRIVILEGE_LOG"])
        return log.read_text(encoding="utf-8").splitlines() if log.exists() else []

    def lane_entry(self) -> str:
        return json.dumps(
            {
                "id": "quality",
                "pin": git(self.infra, "rev-parse", "HEAD").stdout.strip(),
                "path": ".",
                "trigger": "candidate",
                "base": "",
                "capabilities": ["git", "jq"],
                "blocking": True,
                "mode": "light",
                "env": {"KEROACK_REPORT": ".cache/lanes/quality.json"},
                "sync": ["true"],
                "commands": ["true", "echo command >> ran"],
                "tests": ["echo test >> ran"],
                "confine": {"offline": True},
                "report": ".",
            }
        )


@pytest.fixture
def runner(tmp_path: Path) -> SimulatedRunner:
    upstream = tmp_path / "infra-upstream"
    shutil.copytree(REPOSITORY_ROOT / ".github/actions", upstream / ".github/actions")
    (upstream / "provision").mkdir()
    shutil.copyfile(REPOSITORY_ROOT / "provision/catalog.json", upstream / "provision/catalog.json")
    make_executable(upstream / "provision/packages.sh", FAKE_ENGINE)
    git(upstream, "init", "-q", "-b", "main")
    commit_all(upstream, "fixture")
    consumer = tmp_path / "consumer"
    initialize_repository(consumer, {"version.txt": "v0.1.0\n"})
    git(
        consumer,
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
        consumer,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    git(consumer, "add", ".gitmodules")
    git(consumer, "commit", "-qm", "canonical consumer")
    infra = consumer / "third_party/keroack/infra"
    shims = tmp_path / "shims"
    shims.mkdir()
    for name in ("sudo", "sysctl"):
        make_executable(shims / name, PRIVILEGE_SHIM)
    temp = tmp_path / "runner temp"
    temp.mkdir()
    environment = {
        "PATH": f"{shims}{os.pathsep}{os.environ['PATH']}",
        "ENGINE_LOG": str(tmp_path / "engine.log"),
        "PRIVILEGE_LOG": str(tmp_path / "privilege.log"),
        "GITHUB_WORKSPACE": str(consumer),
        "GITHUB_ENV": str(temp / "github.env"),
        "RUNNER_TEMP": str(temp),
        "RUNNER_OS": "Linux",
        "ACT": "",
    }
    return SimulatedRunner(infra, consumer, temp, environment)


def evaluated(expression: str, context: dict[str, Any]) -> Any:
    """An expression of a form Infra's actions use, as the runner evaluates it; any other form
    fails the test rather than evaluate as something it is not."""
    if expression == "fromJSON(inputs.entry).tests[0]":
        return next(iter(json.loads(context["inputs"]["entry"]).get("tests", [])), "")
    if expression.startswith("!"):
        return not evaluated(expression[1:], context)
    if match := re.fullmatch(r"join\((.+), '([^']*)'\)", expression):
        return match[2].join(evaluated(match[1], context))
    if match := re.fullmatch(r"fromJSON\(([\w.-]+)\)((?:\.[\w-]+)*)", expression):
        value, path = json.loads(evaluated(match[1], context)), match[2]
    elif re.fullmatch(r"[\w-]+(?:\.[\w-]+)+", expression):
        value, path = context, "." + expression
    else:
        raise AssertionError(f"unsupported expression: {expression}")
    for key in path.split(".")[1:]:
        value = value.get(key, "") if isinstance(value, dict) else ""
    return value


def text(value: Any) -> str:
    return str(value).lower() if isinstance(value, bool) else str(value)


def expanded(value: str, context: dict[str, Any]) -> str:
    return re.sub(r"\$\{\{ (.+?) \}\}", lambda match: text(evaluated(match[1], context)), value)


def holds(condition: str, context: dict[str, Any]) -> bool:
    """A step condition of the form Infra's actions use: comparisons and always() joined by &&;
    a simulated run stops at its first failed step, so always() holds."""
    for term in filter(lambda term: term not in ("", "always()"), condition.split(" && ")):
        if term == "fromJSON(inputs.entry).tests[0]":
            if not evaluated(term, context):
                return False
            continue
        match = re.fullmatch(r"([\w.-]+) (==|!=) '([^']*)'", term)
        assert match, f"unsupported condition: {condition}"
        if (text(evaluated(match[1], context)) == match[3]) != (match[2] == "=="):
            return False
    return True


@dataclass
class StepsRun:
    returncode: int
    stderr: str
    failed: str


def run_steps(
    runner: SimulatedRunner,
    action: str,
    inputs: dict[str, str],
    *,
    selected: Callable[[dict[str, Any]], bool] = lambda step: True,
    outputs: dict[str, dict[str, str]] | None = None,
    environment: dict[str, str] | None = None,
) -> StepsRun:
    """Runs, in order, every step of one action that has a run, is selected and whose condition
    holds: each takes the inputs given or their defaults, the outputs earlier steps wrote and
    the variables they added to GITHUB_ENV, and the first that fails ends the action."""
    path = runner.infra / ".github/actions" / action
    definition = yaml.safe_load((path / "action.yaml").read_text(encoding="utf-8"))
    context: dict[str, Any] = {
        "runner": {"os": "Linux"},
        "github": {
            "workspace": str(runner.consumer),
            "action_ref": git(runner.infra, "rev-parse", "HEAD").stdout.strip(),
        },
        "steps": {step: {"outputs": values} for step, values in (outputs or {}).items()},
    }
    defaults = {
        name: expanded(str(declared.get("default", "")), context)
        for name, declared in definition.get("inputs", {}).items()
    }
    context["inputs"] = defaults | inputs
    github_env = Path(runner.environment["GITHUB_ENV"])
    github_env.touch()
    stderr = ""
    for index, step in enumerate(definition["runs"]["steps"]):
        variables = {**runner.environment, **(environment or {}), **github_file(github_env)}
        context["env"] = variables
        if "run" not in step or not selected(step) or not holds(step.get("if", ""), context):
            continue
        output = runner.temp / f"output-{index}"
        output.write_text("", encoding="utf-8")
        directory = expanded(step.get("working-directory", "${{ github.workspace }}"), context)
        result = run(
            ["bash", "-eo", "pipefail", "-c", step["run"]],
            cwd=Path(directory),
            env={
                **variables,
                "GITHUB_ACTION_PATH": str(path),
                "GITHUB_OUTPUT": str(output),
                **{name: expanded(value, context) for name, value in step.get("env", {}).items()},
            },
            check=False,
        )
        stderr += result.stderr
        if "id" in step:
            context["steps"][step["id"]] = {"outputs": github_file(output)}
        allowed = expanded(text(step.get("continue-on-error", False)), context) == "true"
        if result.returncode and not allowed:
            return StepsRun(result.returncode, stderr, step["name"])
    return StepsRun(0, stderr, "")


@pytest.mark.heavy
@pytest.mark.parametrize("action", ["lane", "images"])
def test_lane_and_images_forward_the_callers_elevation_and_default_to_never(
    runner: SimulatedRunner, action: str
) -> None:
    given = {"lane": {"entry": runner.lane_entry()}, "images": {}}[action]
    provisioning: dict[str, Any] = {
        "selected": lambda step: "/provision-tools/" in step["run"],
        "outputs": {
            "pin": {"infra": str(runner.infra)},
            "prepare": {"present": "true", "client": "docker"},
        },
    }
    for elevation in ({}, {"elevation": "never"}, {"elevation": "allow"}):
        provisioned = run_steps(runner, action, given | elevation, **provisioning)
        assert provisioned.returncode == 0, provisioned.stderr
    assert [install.split()[-2:] for install in runner.installs()] == [
        ["--elevation", "never"],
        ["--elevation", "never"],
        ["--elevation", "allow"],
    ]
    Path(runner.environment["ENGINE_LOG"]).unlink()
    refused = run_steps(runner, action, given | {"elevation": "ask"}, **provisioning)
    assert (refused.returncode, refused.failed) == (
        2,
        {"lane": "Provision the lane's tools", "images": "Provision the image tools"}[action],
    )
    assert runner.engine_calls() == []


@pytest.mark.heavy
def test_a_prepared_runner_without_sudo_completes_a_lane(runner: SimulatedRunner) -> None:
    """A runner whose operator lets an unprivileged user namespace keep its capabilities runs a
    lane through without asking for privilege, provisioning with the default never."""
    result = run_steps(runner, "lane", {"entry": runner.lane_entry()})
    assert runner.privilege_requests() == []
    assert result.returncode == 0, result.stderr
    assert (runner.consumer / "ran").read_text(encoding="utf-8").split() == ["command", "test"]
    (install,) = runner.installs()
    assert install.endswith(" --elevation never")


@pytest.mark.heavy
@pytest.mark.parametrize("elevation", [None, "allow"], ids=["omitted", "allow"])
def test_a_lane_that_cannot_confine_its_tests_fails_and_asks_for_no_privilege(
    runner: SimulatedRunner, elevation: str | None
) -> None:
    """A runner that cannot confine a lane's tests fails the lane: nothing retries with
    privilege, whatever elevation provisioning had."""
    given = {"entry": runner.lane_entry()} | ({"elevation": elevation} if elevation else {})
    result = run_steps(runner, "lane", given, environment={"CONFINE_REFUSES": "1"})
    assert runner.privilege_requests() == []
    assert result.returncode == 1
    assert "loopback stays down" in result.stderr
    assert "test" not in (runner.consumer / "ran").read_text(encoding="utf-8").split()
    (install,) = runner.installs()
    assert install.endswith(f" --elevation {elevation or 'never'}")


@pytest.mark.heavy
@pytest.mark.parametrize("elevation", ["never", "allow"])
def test_provision_tools_changes_no_host_policy(runner: SimulatedRunner, elevation: str) -> None:
    result = run_steps(
        runner, "provision-tools", {"capabilities": "git jq", "elevation": elevation}
    )
    assert runner.privilege_requests() == []
    assert result.returncode == 0, result.stderr
    (install,) = runner.installs()
    assert install.endswith(f" --elevation {elevation}")


def test_no_workflow_or_shared_action_changes_a_hosts_policy() -> None:
    """A runner comes prepared by its operator: no step of Infra's workflow, of a shared action or
    of a stub Infra renders changes a host's policy."""
    changes = []
    for path in (
        ".github/workflows/ci.yaml",
        ".github/actions/lane/action.yaml",
        ".github/actions/images/action.yaml",
        ".github/actions/provision-tools/action.yaml",
        "scaffold/templates/base/.github/workflows/quality.yaml",
        "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
    ):
        document = yaml.safe_load((REPOSITORY_ROOT / path).read_text(encoding="utf-8"))
        steps = (
            document["runs"]["steps"]
            if "runs" in document
            else [step for job in document["jobs"].values() for step in job.get("steps", [])]
        )
        changes += [
            (path, step["name"])
            for step in steps
            if re.search("sysctl|apparmor", step.get("run", ""))
        ]
    assert changes == []


IMAGE_ACTION_CLIS = [
    (
        "images",
        "build.sh",
        "cmd/images/build.sh",
        {
            "CLIENT": "docker",
            "COMMIT_OID": "a" * 40,
            "GIT_REF": "refs/heads/main",
            "LOCAL_REPOSITORY": "",
        },
        [
            "build",
            "--repository-root",
            "/consumer with spaces",
            "--descriptor",
            ".keroack/images.json",
            "--commit-oid",
            "a" * 40,
            "--git-ref",
            "refs/heads/main",
            "--policy",
            "local",
            "--publish",
            "false",
            "--container-client",
            "docker",
        ],
    )
]


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("action", "script", "tool", "environment", "expected", "payload", "cli_status", "accepted"),
    [
        (*case, payload, cli_status, accepted)
        for case in IMAGE_ACTION_CLIS
        for payload, cli_status, accepted in [
            ("not-json", 0, False),
            ('{"schema":1,"images":{},"result":"proposed"}', 23, False),
            *{
                "images": [
                    ('{"schema":1,"images":{}}', 0, True),
                    ('{"schema":2,"images":{}}', 0, False),
                    ('{"schema":1,"images":[]}', 0, False),
                ]
            }[case[0]],
        ]
    ],
)
def test_image_action_runs_its_own_cli_and_publishes_receipt(
    tmp_path: Path,
    action: str,
    script: str,
    tool: str,
    environment: dict[str, str],
    expected: list[str],
    payload: str,
    cli_status: int,
    accepted: bool,
) -> None:
    root = tmp_path / "action checkout with spaces"
    action_path = root / ".github/actions" / action
    action_path.mkdir(parents=True)
    entry = action_path / script
    entry.write_bytes((REPOSITORY_ROOT / ".github/actions" / action / script).read_bytes())
    tool_path = root / "tools" / tool
    tool_path.parent.mkdir(parents=True)
    make_executable(
        tool_path,
        """#!/bin/bash
set -euo pipefail
printf '%s\\n' "$@" > "$ARGUMENT_LOG"
while [[ "$1" != --output ]]; do shift; done
printf '%s\\n' "$CLI_RECEIPT" > "$2"
exit "$CLI_STATUS"
""",
    )
    output = tmp_path / "output"
    log = tmp_path / "arguments"
    result = bash(
        entry,
        cwd=tmp_path,
        env={
            **environment,
            "ACT": "",
            "GITHUB_WORKSPACE": "/consumer with spaces",
            "GITHUB_ACTION_PATH": posix(action_path),
            "RUNNER_TEMP": posix(tmp_path),
            "GITHUB_OUTPUT": posix(output),
            "ARGUMENT_LOG": str(log),
            "CLI_RECEIPT": payload,
            "CLI_STATUS": str(cli_status),
        },
        check=False,
    )
    arguments = log.read_text().splitlines()
    assert arguments[:-2] == expected
    assert arguments[-2] == "--output"
    receipt = path_from_bash(arguments[-1], cwd=tmp_path)
    assert receipt.is_absolute()
    if not accepted:
        if cli_status:
            assert result.returncode == cli_status
        else:
            assert result.returncode != 0
        assert not output.exists() or output.read_text() == ""
        assert not receipt.exists()
        return
    assert result.returncode == 0, result.stderr
    assert parse_github_output(output) == {"receipt": arguments[-1]}
    assert receipt.read_text() == payload + "\n"


PRIOR_OUTPUT = "prior=é=kept".encode()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("act", "fault"),
    [
        ("true", ""),
        ("", ""),
        ("true", "append"),
        ("true", "append-eof"),
        ("true", "rename"),
        ("true", "rename-signal"),
    ],
)
def test_image_action_copies_its_receipt_where_local_ci_asks(
    tmp_path: Path, act: str, fault: str
) -> None:
    action_path = tmp_path / "infra/.github/actions/images"
    action_path.mkdir(parents=True)
    entry = action_path / "build.sh"
    entry.write_bytes((REPOSITORY_ROOT / ".github/actions/images/build.sh").read_bytes())
    tool = tmp_path / "infra/tools/cmd/images/build.sh"
    tool.parent.mkdir(parents=True)
    make_executable(
        tool,
        '#!/bin/bash\nwhile [[ "$1" != --output ]]; do shift; done\n'
        'printf "%s" "$2" > "$RECEIPT_PATH"\n'
        'printf \'%s\\n\' \'{"schema":1,"images":{}}\' > "$2"\n',
    )
    workspace = tmp_path / "consumer"
    workspace.mkdir()
    copy = workspace / ".qualification/act/images.json"
    output = tmp_path / "output"
    fixture_tools = tmp_path / "fixture tools"
    fixture_tools.mkdir()
    marker = tmp_path / "fault-fired"
    receipt_path = tmp_path / "receipt-path"
    quoted_marker = shlex.quote(marker.as_posix())
    if fault in ("append-eof", "rename", "rename-signal"):
        output.write_bytes(PRIOR_OUTPUT)
    if fault:
        copy.parent.mkdir(parents=True)
        copy.write_bytes(b"prior act receipt")
        if fault in ("append", "append-eof"):
            make_executable(
                fixture_tools / "cat", f"#!/bin/bash\nhead -c 8 | tee -- {quoted_marker}\nexit 74\n"
            )
        else:
            move = bash_fixture_command("mv", tmp_path)
            make_executable(
                fixture_tools / "mv",
                f"""#!/bin/bash
set -euo pipefail
touch -- {quoted_marker}
if [[ {fault!r} == rename ]]; then exit 75; fi
{move} "$@"
interrupt_at_handoff
""",
            )
    environment = {
        "ACT": act,
        "KEROACK_IMAGE_RECEIPT": ".qualification/act/images.json",
        "GITHUB_WORKSPACE": posix(workspace),
        "GITHUB_ACTION_PATH": posix(action_path),
        "RUNNER_TEMP": posix(tmp_path),
        "GITHUB_OUTPUT": posix(output),
        "RECEIPT_PATH": posix(receipt_path),
        "PATH": f"{fixture_tools}{os.pathsep}{os.environ['PATH']}",
        "CLIENT": "docker",
        "COMMIT_OID": "a" * 40,
        "GIT_REF": "refs/heads/main",
    }
    if fault == "rename-signal":
        with interrupt_bash(entry, cwd=workspace, env=environment, returncode=0):
            assert not list(copy.parent.glob(".keroack-receipt.*"))
            assert json.loads(copy.read_bytes()) == {"schema": 1, "images": {}}
            assert parse_github_output(output) == {
                "prior": "é=kept",
                "receipt": receipt_path.read_text(),
            }
    else:
        result = bash(entry, cwd=workspace, env=environment, check=False)
        if fault:
            assert result.returncode != 0
        else:
            assert result.returncode == 0, result.stderr
    if fault:
        assert marker.is_file()
    if fault in ("append", "append-eof", "rename"):
        assert copy.read_bytes() == b"prior act receipt"
        if fault == "append":
            assert not output.exists()
        else:
            assert output.read_bytes() == PRIOR_OUTPUT
        if fault in ("append", "append-eof"):
            assert marker.read_bytes() == (b"receipt=" if fault == "append" else b"\nreceipt")
        assert not list(tmp_path.glob("keroack-images.*.json"))
        assert list(copy.parent.iterdir()) == [copy]
        return
    outputs = parse_github_output(output)
    if fault == "rename-signal":
        assert outputs.get("prior") == "é=kept"
    receipt = path_from_bash(outputs["receipt"], cwd=tmp_path)
    assert receipt.parent == tmp_path.resolve()
    expected = {"receipt": receipt_path.read_text()}
    if fault == "rename-signal":
        expected["prior"] = "é=kept"
    assert outputs == expected
    assert json.loads(receipt.read_text()) == {"schema": 1, "images": {}}
    assert copy.is_file() is (act == "true")
    if act:
        assert copy.read_bytes() == receipt.read_bytes()
        # Local CI reads the copy as another user than act's root, which wrote it.
        assert BASH is not None
        modes = run(
            [BASH, "-c", 'stat -c "%a" -- "$@"', "bash", posix(receipt), posix(copy)], cwd=tmp_path
        )
        assert modes.stdout.splitlines() == ["600", "644"]


def action_workspace(tmp_path: Path) -> tuple[Path, str]:
    workspace = tmp_path / "consumer"
    descriptor = {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {
            "api": {
                "repository": "fixture.example.invalid/product/api",
                "build_paths": ["Dockerfile"],
            }
        },
    }
    return workspace, initialize_repository(
        workspace, {".keroack/images.json": json.dumps(descriptor)}
    )


def image_adapter_fixture(tmp_path: Path) -> tuple[Path, Path]:
    infra = tmp_path / "infra"
    for file in (
        ".github/actions/images/build.sh",
        "tools/internal/images/layer-cache.sh",
        "tools/internal/images/scoped.sh",
        "tools/internal/lib/lib.sh",
        "tools/internal/lib/temporary.sh",
    ):
        destination = infra / file
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(REPOSITORY_ROOT / file, destination)
    tool = infra / "tools/cmd/images/build.sh"
    tool.parent.mkdir(parents=True)
    return infra / ".github/actions/images/build.sh", tool


@pytest.mark.heavy
@pytest.mark.parametrize("act", [False, True], ids=["remote", "act"])
def test_shared_action_selects_remote_export_for_a_declared_dual_image(
    tmp_path: Path, act: bool
) -> None:
    workspace = tmp_path / "consumer"
    initialize_repository(workspace)
    (workspace / ".keroack").mkdir()
    (workspace / ".keroack/images.json").write_text(
        json.dumps(
            {
                "schema": 1,
                "bake_file": "docker-bake.json",
                "images": {
                    "api": {
                        "repository": "fixture.example.invalid/product/api",
                        "build_paths": ["Dockerfile"],
                        "platforms": ["linux/amd64", "linux/arm64"],
                    }
                },
            }
        )
    )
    commit_all(workspace, "declare a dual image")
    output = tmp_path / "output"
    action_path = REPOSITORY_ROOT / ".github/actions/images"
    result = bash(
        action_path / "prepare.sh",
        cwd=workspace,
        env={
            "ACT": str(act).lower(),
            "GITHUB_ACTION_PATH": posix(action_path),
            "GITHUB_OUTPUT": posix(output),
            "GITHUB_REF": "refs/heads/main",
        },
        check=False,
    )

    outputs = parse_github_output(output)
    if act:
        assert result.returncode != 0
        assert "requires the remote OCI exporter" in result.stderr
        assert "present" not in outputs
    else:
        assert result.returncode == 0, result.stderr
        assert outputs["client"] == "remote"
        assert outputs["present"] == "true"


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("client", "prior"),
    [
        pytest.param("remote", None, id="new-remote"),
        pytest.param("docker", None, id="new-docker"),
        pytest.param("remote", b"", id="empty"),
        pytest.param("remote", PRIOR_OUTPUT + b"\n", id="lf"),
        pytest.param("remote", PRIOR_OUTPUT, id="eof"),
    ],
)
def test_on_the_estate_runners_the_action_exports_into_its_own_directory(
    tmp_path: Path, client: str, prior: bytes | None
) -> None:
    """On the estate's runners the action exports into a directory of its own under the runner's
    temporary directory, from the BuildKit daemon the runner names, with the runner image's
    Buildx; the archive and the receipt stay there for the job to upload."""
    entry, tool = image_adapter_fixture(tmp_path)
    make_executable(
        tool,
        '#!/bin/bash\nprintf "%s\\n" "$@" > "$ARGUMENT_LOG"\n'
        'printf "%s\\n" "$DOCKER_AUTH_CONFIG" > "$AUTH_LOG"\n'
        'while [[ "$1" != --output ]]; do shift; done\n'
        """archive="${2%/*}/api.oci.tar"
if [[ "$CLIENT" == remote ]]; then printf 'archive bytes' > "$archive"; fi
sha="$(printf 'archive bytes' | sha256sum)"
printf '{"schema":1,"images":{"api":{}},"export":{"archives":{"api":{"sha256":"%s"}}}}\n' \
  "${sha%% *}" > "$2"
""",
    )
    temp = tmp_path / "runner temp"
    temp.mkdir()
    output = tmp_path / "output"
    if prior is not None:
        output.write_bytes(prior)
    workspace, commit = action_workspace(tmp_path)
    auth_config = '{"auths":{"fixture.example.invalid":{}}}'
    result = bash(
        entry,
        cwd=tmp_path,
        env=jq_windows_stdout(
            tmp_path,
            {
                "ACT": "",
                "CLIENT": client,
                "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
                "RUNNER_TEMP": posix(temp),
                "GITHUB_WORKSPACE": posix(workspace),
                "GITHUB_ACTION_PATH": posix(entry.parent),
                "GITHUB_OUTPUT": posix(output),
                "ARGUMENT_LOG": posix(tmp_path / "arguments"),
                "AUTH_LOG": posix(tmp_path / "ordinary-auth"),
                "DOCKER_AUTH_CONFIG": auth_config,
                "COMMIT_OID": commit,
                "GIT_REF": "refs/heads/main",
                "LOCAL_REPOSITORY": "",
            },
        ),
        check=False,
    )
    assert os.name == "nt" or (tmp_path / "jq text output/translated").is_file()
    assert result.returncode == 0, result.stderr
    assert (tmp_path / "ordinary-auth").read_text().strip() == auth_config
    arguments = (tmp_path / "arguments").read_text().splitlines()
    given = dict(zip(arguments[1::2], arguments[2::2], strict=True))
    outputs = parse_github_output(output)
    assert output.read_bytes().startswith(prior or b"receipt=")
    directory = temp / "keroack-images"
    if client == "docker":
        assert "archive" not in outputs
        assert "--export-directory" not in given
        return
    expected = {
        "--container-client": "remote",
        "--buildkit-host": "tcp://127.0.0.1:1234",
        "--export-directory": posix(directory),
        "--buildx-binary": "/usr/local/lib/docker/cli-plugins/docker-buildx",
        "--policy": "local",
        "--publish": "false",
        "--output": posix(directory / "images-receipt.json"),
    }
    assert {flag: given.get(flag) for flag in expected} == expected
    assert outputs == {
        **({"prior": "é=kept"} if prior else {}),
        "receipt": posix(directory / "images-receipt.json"),
        "archive": posix(directory / "api.oci.tar"),
        "archives": json.dumps({"api": posix(directory / "api.oci.tar")}, separators=(",", ":")),
    }
    assert path_from_bash(outputs["receipt"], cwd=tmp_path).is_file()
    assert path_from_bash(outputs["archive"], cwd=tmp_path).read_bytes() == b"archive bytes"


def write_dual_oci_tar(path: Path, tag: str) -> tuple[str, dict[str, str], str]:
    children = {
        "linux/amd64": "sha256:" + hashlib.sha256(f"{tag}-amd64".encode()).hexdigest(),
        "linux/arm64": "sha256:" + hashlib.sha256(f"{tag}-arm64".encode()).hexdigest(),
    }
    index_blob = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": children[platform],
                    "size": 128,
                    "platform": {"os": "linux", "architecture": platform.split("/")[1]},
                }
                for platform in ("linux/amd64", "linux/arm64")
            ],
        },
        separators=(",", ":"),
    ).encode("utf-8")
    root_digest = "sha256:" + hashlib.sha256(index_blob).hexdigest()
    top_index = json.dumps(
        {
            "schemaVersion": 2,
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.index.v1+json",
                    "digest": root_digest,
                    "size": len(index_blob),
                }
            ],
        },
        separators=(",", ":"),
    ).encode("utf-8")
    with tarfile.open(path, "w") as tar:
        for name, data in (
            ("oci-layout", b'{"imageLayoutVersion":"1.0.0"}'),
            ("index.json", top_index),
            (f"blobs/sha256/{root_digest.removeprefix('sha256:')}", index_blob),
        ):
            info = tarfile.TarInfo(name=name)
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
    return root_digest, children, hashlib.sha256(path.read_bytes()).hexdigest()


def multi_image_workspace(tmp_path: Path) -> tuple[Path, str]:
    workspace = tmp_path / "multi-consumer"
    descriptor = {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {
            "core": {
                "repository": "fixture.example.invalid/product/core",
                "build_paths": ["services/core/Dockerfile"],
                "platforms": ["linux/amd64", "linux/arm64"],
            },
            "automation": {
                "repository": "fixture.example.invalid/product/automation",
                "build_paths": ["services/automation/Dockerfile"],
                "platforms": ["linux/amd64", "linux/arm64"],
            },
            "browser": {
                "repository": "fixture.example.invalid/product/browser",
                "build_paths": ["services/browser/Dockerfile"],
            },
        },
    }
    return workspace, initialize_repository(
        workspace, {".keroack/images.json": json.dumps(descriptor)}
    )


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("targets", "expected_targets", "corrupt_target"),
    [
        ("", ["automation", "browser", "core"], ""),
        ("core", ["core"], ""),
        ("core browser", ["browser", "core"], ""),
        ("", ["automation", "browser", "core"], "automation"),
    ],
    ids=["all-mixed", "single-subset", "multi-subset", "rollback-on-corrupt-dual"],
)
def test_remote_action_exports_multiple_images_and_target_subsets(
    tmp_path: Path, targets: str, expected_targets: list[str], corrupt_target: str
) -> None:
    entry, tool = image_adapter_fixture(tmp_path)
    shutil.copyfile(
        REPOSITORY_ROOT / "tools/cmd/images/dual-receipt.jq",
        entry.parents[3] / "tools/cmd/images/dual-receipt.jq",
    )
    shutil.copyfile(
        REPOSITORY_ROOT / "tools/cmd/images/descriptor.jq",
        entry.parents[3] / "tools/cmd/images/descriptor.jq",
    )
    workspace, commit = multi_image_workspace(tmp_path)
    temp = tmp_path / "runner temp"
    temp.mkdir()
    output = tmp_path / "output"
    arg_log = tmp_path / "args.json"
    premade = tmp_path / "premade"
    premade.mkdir()
    dual_meta: dict[str, dict[str, Any]] = {}
    for name in ("automation", "core"):
        root_digest, children, archive_sha = write_dual_oci_tar(premade / f"{name}.oci.tar", name)
        dual_meta[name] = {"digest": root_digest, "children": children, "sha256": archive_sha}
    browser_bytes = b"browser single archive"
    (premade / "browser.oci.tar").write_bytes(browser_bytes)
    browser_sha = hashlib.sha256(browser_bytes).hexdigest()
    make_executable(
        tool,
        f"""#!/bin/bash
set -euo pipefail
exec python - "$@" << 'PY'
import json, os, shutil, sys
from pathlib import Path

args = sys.argv[1:]
Path(os.environ["ARGUMENT_LOG"]).write_text(json.dumps(args), encoding="utf-8")
selected = []
for i, arg in enumerate(args):
    if arg == "--target":
        selected.append(args[i + 1])
if not selected:
    selected = ["automation", "browser", "core"]
receipt_path = Path(args[args.index("--output") + 1])
export_dir = Path(args[args.index("--export-directory") + 1])
premade = Path({str(premade)!r})
dual_meta = {json.dumps(dual_meta)}
browser_sha = {browser_sha!r}
corrupt = os.environ.get("CORRUPT_TARGET", "")
(export_dir / "keep-unrelated.oci.tar").write_bytes(b"unrelated")
images = {{}}
archives = {{}}
for name in selected:
    shutil.copyfile(premade / f"{{name}}.oci.tar", export_dir / f"{{name}}.oci.tar")
    if name in dual_meta:
        meta = dict(dual_meta[name])
        if name == corrupt:
            meta["sha256"] = "0" * 64
        images[name] = {{
            "repository": f"fixture.example.invalid/product/{{name}}",
            "container_client": "remote",
            "source": "built",
            "published": False,
            "digest": None,
            "reference": None,
            "platforms": ["linux/amd64", "linux/arm64"],
        }}
        archives[name] = meta
    else:
        images[name] = {{
            "repository": f"fixture.example.invalid/product/{{name}}",
            "container_client": "remote",
            "source": "built",
            "published": False,
            "digest": None,
            "reference": None,
            "platform": "linux/amd64",
        }}
        archives[name] = {{"digest": "sha256:" + "b" * 64, "sha256": browser_sha}}
receipt_path.write_text(json.dumps({{
    "schema": 1,
    "source_commit": {commit!r},
    "git_ref": "refs/heads/main",
    "images": images,
    "export": {{"buildkit": "v0.25.0", "archives": archives}},
}}), encoding="utf-8")
PY
""",
    )
    result = bash(
        entry,
        cwd=tmp_path,
        env={
            "ACT": "",
            "CLIENT": "remote",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "RUNNER_TEMP": posix(temp),
            "GITHUB_WORKSPACE": posix(workspace),
            "GITHUB_ACTION_PATH": posix(entry.parent),
            "GITHUB_OUTPUT": posix(output),
            "ARGUMENT_LOG": posix(arg_log),
            "COMMIT_OID": commit,
            "GIT_REF": "refs/heads/main",
            "LOCAL_REPOSITORY": "",
            "TARGETS": targets,
            "CORRUPT_TARGET": corrupt_target,
        },
        check=False,
    )
    directory = temp / "keroack-images"
    if corrupt_target:
        assert result.returncode != 0
        assert not output.exists() or output.read_text() == ""
        assert sorted(p.name for p in directory.iterdir()) == ["keep-unrelated.oci.tar"]
        return
    assert result.returncode == 0, result.stderr
    cli_args = json.loads(arg_log.read_text(encoding="utf-8"))
    forwarded = [cli_args[i + 1] for i, a in enumerate(cli_args) if a == "--target"]
    assert forwarded == (expected_targets if targets else [])
    outputs = parse_github_output(output)
    expected_map = {name: posix(directory / f"{name}.oci.tar") for name in expected_targets}
    assert outputs["receipt"] == posix(directory / "images-receipt.json")
    assert json.loads(outputs["archives"]) == expected_map
    assert outputs["archive"] == (
        expected_map[expected_targets[0]] if len(expected_targets) == 1 else ""
    )


@pytest.mark.heavy
def test_remote_prepare_sync_initializes_only_selected_whole_submodules(tmp_path: Path) -> None:
    public_dep = tmp_path / "public-dep"
    initialize_repository(public_dep, {"lib.rs": "pub fn ok() {}\n"})
    dep_commit = git(public_dep, "rev-parse", "HEAD").stdout.strip()
    infra_pin = "a" * 40
    consumer = tmp_path / "consumer"
    initialize_repository(
        consumer,
        {
            "core/Dockerfile": "FROM scratch\n",
            "browser/Dockerfile": "FROM scratch\n",
            ".keroack/images.json": json.dumps(
                {
                    "schema": 1,
                    "bake_file": "docker-bake.json",
                    "images": {
                        "core": {
                            "repository": "fixture.example.invalid/p/core",
                            "build_paths": ["core/Dockerfile"],
                        },
                        "browser": {
                            "repository": "fixture.example.invalid/p/browser",
                            "build_paths": ["browser/Dockerfile", "third_party/public/dep"],
                        },
                    },
                }
            ),
        },
    )
    git(
        consumer,
        "-c",
        "protocol.file.allow=always",
        "submodule",
        "add",
        "-q",
        posix(public_dep),
        "third_party/public/dep",
    )
    git(
        consumer,
        "update-index",
        "--add",
        "--cacheinfo",
        f"160000,{infra_pin},third_party/keroack/infra",
    )
    git(
        consumer,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.path",
        "third_party/keroack/infra",
    )
    git(
        consumer,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        posix(tmp_path / "nonexistent-private-infra.git"),
    )
    git(consumer, "add", ".gitmodules")
    git(consumer, "commit", "-qm", "add public and private submodules")
    git(consumer, "submodule", "deinit", "-f", "--", "third_party/public/dep")
    action_path = REPOSITORY_ROOT / ".github/actions/images"
    base_env = {
        "ACT": "",
        "ACTION_REF": infra_pin,
        "GITHUB_ACTION_PATH": posix(action_path),
        "GIT_ALLOW_PROTOCOL": "file",
    }

    # Wrong ACTION_REF fails pin check before touching any submodule.
    bad_pin = bash(
        action_path / "prepare.sh",
        "--sync",
        cwd=consumer,
        env={**base_env, "ACTION_REF": "b" * 40, "TARGETS": "browser"},
        check=False,
    )
    assert bad_pin.returncode != 0
    assert "pin the action to the gitlink" in bad_pin.stderr
    assert not (consumer / "third_party/public/dep/lib.rs").exists()

    # Selecting only core (no submodules in build_paths) skips all submodule clones.
    core_only = bash(
        action_path / "prepare.sh",
        "--sync",
        cwd=consumer,
        env={**base_env, "TARGETS": "core"},
        check=False,
    )
    assert core_only.returncode == 0, core_only.stderr
    assert not (consumer / "third_party/public/dep/lib.rs").exists()
    assert not (consumer / "third_party/keroack/infra/.git").exists()

    # Selecting all targets (or browser) clones ONLY third_party/public/dep, never private infra.
    sync_all = bash(
        action_path / "prepare.sh",
        "--sync",
        cwd=consumer,
        env={**base_env, "TARGETS": ""},
        check=False,
    )
    assert sync_all.returncode == 0, sync_all.stderr
    assert (consumer / "third_party/public/dep/lib.rs").is_file()
    assert (
        git(consumer / "third_party/public/dep", "rev-parse", "HEAD").stdout.strip() == dep_commit
    )
    assert not (consumer / "third_party/keroack/infra/.git").exists()


def layer_cache_action_fixture(
    tmp_path: Path, *, symlink_auth: bool = False
) -> tuple[Path, Path, Path, Path, str, str]:
    entry, tool = image_adapter_fixture(tmp_path)
    temp = tmp_path / "runner temp"
    temp.mkdir()
    ca = tmp_path / "harbor-ca.crt"
    ca.write_text("-----BEGIN CERTIFICATE-----\n", encoding="utf-8")
    canary_raw = "cache-robot:fake-canary-secret"
    canary_b64 = base64.b64encode(canary_raw.encode()).decode()
    real_auth = tmp_path / "projected-secret.json"
    real_auth.write_text(
        json.dumps({"auths": {"registry.example.invalid:18443": {"auth": canary_b64}}}),
        encoding="utf-8",
    )
    if symlink_auth:
        auth = tmp_path / "config.json"
        auth.symlink_to(real_auth)
    else:
        auth = real_auth
    return entry, tool, temp, auth, posix(ca), canary_b64


@pytest.mark.heavy
@pytest.mark.parametrize("fault", ["validation", "auth-cleanup", "partial-append", "signal"])
def test_image_action_rolls_back_after_cli_success(tmp_path: Path, fault: str) -> None:
    entry, tool, temp, auth, ca_path, _ = layer_cache_action_fixture(tmp_path)
    make_executable(
        tool,
        """#!/bin/bash
while [[ "$1" != --output ]]; do shift; done
archive="${2%/*}/api.oci.tar"
printf 'archive bytes' > "$archive"
printf 'unrelated' > "${2%/*}/other.oci.tar"
sha="$(sha256sum < "$archive")"
if [[ "$FAULT" == validation ]]; then sha=invalid; fi
printf '{"schema":1,"images":{"api":{}},"export":{"archives":{"api":{"sha256":"%s"}}}}\n' \
  "${sha%% *}" > "$2"
""",
    )
    fixture_tools = tmp_path / "fault tools"
    fixture_tools.mkdir()
    marker = tmp_path / "failed"
    remove = bash_fixture_command("rm", tmp_path)
    cat = bash_fixture_command("cat", tmp_path)
    make_executable(
        fixture_tools / "rm",
        f"""#!/bin/bash
if [[ "$FAULT" == auth-cleanup && "${{*: -1}}" == */.keroack-layer-cache.* &&
      ! -e "$FAULT_MARKER" ]]; then
  touch -- "$FAULT_MARKER"
  exit 73
fi
exec {remove} "$@"
""",
    )
    make_executable(
        fixture_tools / "cat",
        f"""#!/bin/bash
if [[ "$FAULT" == partial-append || "$FAULT" == signal ]]; then
  head -c 8 | tee -- "$FAULT_MARKER"
  if [[ "$FAULT" == signal ]]; then kill -TERM "$PPID"; fi
  exit 74
fi
exec {cat} "$@"
""",
    )
    workspace, commit = action_workspace(tmp_path)
    output = tmp_path / "command-file"
    output.write_bytes(PRIOR_OUTPUT)
    result = bash(
        entry,
        cwd=workspace,
        env={
            "PATH": f"{fixture_tools}{os.pathsep}{os.environ['PATH']}",
            "FAULT": fault,
            "FAULT_MARKER": marker.as_posix(),
            "ACT": "",
            "CLIENT": "remote",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "RUNNER_TEMP": posix(temp),
            "GITHUB_WORKSPACE": posix(workspace),
            "GITHUB_ACTION_PATH": posix(entry.parent),
            "GITHUB_OUTPUT": posix(output),
            "GITHUB_REPOSITORY": "keroack/service",
            "GITHUB_EVENT_NAME": "push",
            "COMMIT_OID": commit,
            "GIT_REF": "refs/heads/main",
            "KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/estate-build-cache",
            "KEROACK_LAYER_CACHE_AUTHFILE": auth.as_posix(),
            "KEROACK_LAYER_CACHE_CA": ca_path,
        },
        check=False,
    )
    assert result.returncode != 0, result.stderr
    if fault == "signal":
        assert result.returncode == 143, result.stderr
    if fault != "validation":
        assert marker.exists()
    assert output.read_bytes() == PRIOR_OUTPUT
    if fault in ("partial-append", "signal"):
        assert marker.read_bytes() == b"\nreceipt"
    assert not list(temp.glob(".keroack-layer-cache.*"))
    export = temp / "keroack-images"
    assert sorted(path.name for path in export.iterdir()) == ["other.oci.tar"]
    assert (export / "other.oci.tar").read_bytes() == b"unrelated"


@pytest.mark.heavy
@pytest.mark.parametrize("symlink_auth", [False, True])
@pytest.mark.parametrize("restrictive_umask", [False, True])
@pytest.mark.parametrize("event_name", ["push", "workflow_dispatch", "workflow_run"])
def test_on_estate_runners_the_action_binds_layer_cache_privately_and_cleans_up(
    tmp_path: Path, symlink_auth: bool, restrictive_umask: bool, event_name: str
) -> None:
    entry, tool, temp, auth, ca_path, canary_b64 = layer_cache_action_fixture(
        tmp_path, symlink_auth=symlink_auth
    )
    if restrictive_umask:
        entry.write_text(
            entry.read_text().replace("set -euo pipefail", "set -euo pipefail\numask 0777"),
            newline="\n",
        )
    make_executable(
        tool,
        """#!/bin/bash
set -euo pipefail
CONFIG_MODES="$(stat -c '%a' -- "$DOCKER_CONFIG" "$DOCKER_CONFIG/config.json")"
export CONFIG_MODES
umask 077
exec python - "$@" << 'PY'
import hashlib, json, os, sys
from pathlib import Path

cfg_dir = Path(os.environ.get("DOCKER_CONFIG", ""))
assert cfg_dir.resolve().parent == Path(os.environ["RUNNER_TEMP"]).resolve()
assert cfg_dir.name.startswith(".keroack-layer-cache.")
cfg_path = cfg_dir / "config.json"
Path(os.environ["ARGUMENT_LOG"]).write_text(json.dumps({
    "args": sys.argv[1:],
    "docker_config": os.environ.get("DOCKER_CONFIG"),
    "config_modes": os.environ["CONFIG_MODES"].splitlines(),
    "config_file_is_symlink": cfg_path.is_symlink(),
    "config_bytes": cfg_path.read_text(encoding="utf-8"),
    "docker_auth_config": os.environ.get("DOCKER_AUTH_CONFIG"),
    "layer_cache_authfile": os.environ.get("KEROACK_LAYER_CACHE_AUTHFILE"),
    "layer_cache_ca": os.environ.get("KEROACK_LAYER_CACHE_CA"),
}))
receipt = Path(sys.argv[sys.argv.index("--output") + 1])
archive = b"ordinary remote test archive"
receipt.with_name("api.oci.tar").write_bytes(archive)
receipt.write_text(json.dumps({
    "schema": 1,
    "images": {"api": {}},
    "export": {"archives": {"api": {"sha256": hashlib.sha256(archive).hexdigest()}}},
}))
PY
""",
    )
    output = tmp_path / "output"
    output.write_bytes(b"prior=kept\n")
    arg_log = tmp_path / "observed.json"
    workspace, commit = action_workspace(tmp_path)
    result = bash(
        entry,
        cwd=tmp_path,
        env={
            "ACT": "",
            "CLIENT": "remote",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "RUNNER_TEMP": posix(temp),
            "GITHUB_WORKSPACE": posix(workspace),
            "GITHUB_ACTION_PATH": posix(entry.parent),
            "GITHUB_OUTPUT": posix(output),
            "GITHUB_REPOSITORY": "Keroack/Demo-Service",
            "GITHUB_EVENT_NAME": event_name,
            "ARGUMENT_LOG": posix(arg_log),
            "COMMIT_OID": commit,
            "GIT_REF": "refs/heads/main",
            "LOCAL_REPOSITORY": "",
            "DOCKER_AUTH_CONFIG": '{"auths":{"ambient":{}}}',
            "KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/estate-build-cache",
            "KEROACK_LAYER_CACHE_AUTHFILE": auth.as_posix(),
            "KEROACK_LAYER_CACHE_CA": ca_path,
        },
        check=False,
    )
    assert result.returncode == 0, result.stderr
    observed = json.loads(arg_log.read_text(encoding="utf-8"))
    args = observed["args"]
    assert "--layer-cache" in args
    assert args[args.index("--layer-cache") + 1] == (
        "registry.example.invalid:18443/estate-build-cache/keroack/demo-service"
    )
    export_dir = temp / "keroack-images"
    docker_config = path_from_bash(observed["docker_config"], cwd=tmp_path)
    assert docker_config.parent == temp
    assert docker_config != export_dir
    assert not docker_config.is_relative_to(export_dir)
    assert observed["config_modes"] == ["700", "600"]
    assert observed["config_file_is_symlink"] is False
    assert canary_b64 in observed["config_bytes"]
    assert observed["docker_auth_config"] is None
    assert observed["layer_cache_authfile"] is None
    assert path_from_bash(observed["layer_cache_ca"], cwd=tmp_path) == Path(ca_path)
    assert not list(temp.glob(".keroack-layer-cache.*"))
    assert (export_dir / "images-receipt.json").is_file()
    assert (export_dir / "api.oci.tar").read_bytes() == b"ordinary remote test archive"
    assert parse_github_output(output) == {
        "prior": "kept",
        "receipt": posix(export_dir / "images-receipt.json"),
        "archive": posix(export_dir / "api.oci.tar"),
        "archives": json.dumps({"api": posix(export_dir / "api.oci.tar")}, separators=(",", ":")),
    }
    for secret in ("cache-robot:fake-canary-secret", canary_b64):
        assert secret not in result.stdout + result.stderr
        assert secret not in output.read_text(encoding="utf-8")
        assert all(secret not in a for a in args)


@pytest.mark.heavy
@pytest.mark.parametrize("dual", [False, True], ids=["single", "dual"])
@pytest.mark.parametrize("reused", [False, True], ids=["built", "reused"])
def test_image_action_staged_transport_skips_archive_outputs_and_validates_receipt(
    tmp_path: Path, dual: bool, reused: bool
) -> None:
    entry, tool, temp, auth, ca_path, canary_b64 = layer_cache_action_fixture(tmp_path)
    workspace = tmp_path / "consumer"
    initialize_repository(workspace)
    (workspace / ".keroack").mkdir()
    target_decl: dict[str, Any] = {
        "repository": "registry.example.invalid:18443/product/api",
        "build_paths": ["Dockerfile"],
    }
    if dual:
        target_decl["platforms"] = ["linux/amd64", "linux/arm64"]
    (workspace / ".keroack/images.json").write_text(
        json.dumps({"schema": 1, "bake_file": "docker-bake.json", "images": {"api": target_decl}}),
        encoding="utf-8",
    )
    commit = commit_all(workspace, "declare api")
    recipe_sha = "a" * 64
    stage_project = "registry.example.invalid:18443/product-build-cache/stage"
    stage_ref = f"{stage_project}/keroack/demo-service/api:build-v2-{recipe_sha}"
    staged_entry: dict[str, Any] = {"ref": stage_ref, "digest": "sha256:" + "b" * 64}
    image_entry: dict[str, Any] = {
        "repository": "registry.example.invalid:18443/product/api",
        "recipe_sha256": recipe_sha,
        "source_tree": "1" * 40,
        "container_client": "remote",
        "source": "reused" if reused else "built",
        "published": False,
        "digest": None,
        "reference": None,
    }
    if dual:
        image_entry["platforms"] = ["linux/amd64", "linux/arm64"]
        staged_entry["children"] = {
            "linux/amd64": "sha256:" + "c" * 64,
            "linux/arm64": "sha256:" + "d" * 64,
        }
    else:
        image_entry["platform"] = "linux/amd64"
    fake_receipt = {
        "schema": 1,
        "source_commit": commit,
        "git_ref": "refs/heads/main",
        "images": {"api": image_entry},
        "export": {"buildkit": None if reused else "v0.34.2", "staged": {"api": staged_entry}},
    }
    receipt_template = tmp_path / "receipt-template.json"
    receipt_template.write_text(json.dumps(fake_receipt), encoding="utf-8")
    arg_log = tmp_path / "args.json"
    make_executable(
        tool,
        f"""#!/bin/bash
set -euo pipefail
exec python - "$@" << 'PY'
import json, sys
from pathlib import Path
Path({str(arg_log)!r}).write_text(json.dumps(sys.argv[1:]), encoding="utf-8")
out = Path(sys.argv[sys.argv.index("--output") + 1])
out.write_text(Path({str(receipt_template)!r}).read_text(encoding="utf-8"), encoding="utf-8")
PY
""",
    )
    output = tmp_path / "output"
    output.write_bytes(b"")
    result = bash(
        entry,
        cwd=tmp_path,
        env={
            "ACT": "",
            "CLIENT": "remote",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "RUNNER_TEMP": posix(temp),
            "GITHUB_WORKSPACE": posix(workspace),
            "GITHUB_ACTION_PATH": posix(entry.parent),
            "GITHUB_OUTPUT": posix(output),
            "GITHUB_REPOSITORY": "Keroack/Demo-Service",
            "GITHUB_EVENT_NAME": "workflow_run",
            "COMMIT_OID": commit,
            "GIT_REF": "refs/heads/main",
            "LOCAL_REPOSITORY": "",
            "KEROACK_IMAGE_STAGE_PROJECT": stage_project,
            "KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/product-build-cache",
            "KEROACK_LAYER_CACHE_AUTHFILE": auth.as_posix(),
            "KEROACK_LAYER_CACHE_CA": ca_path,
        },
        check=False,
    )
    assert result.returncode == 0, result.stderr
    args = json.loads(arg_log.read_text(encoding="utf-8"))
    assert "--export-directory" not in args
    assert args[args.index("--stage-prefix") + 1] == f"{stage_project}/keroack/demo-service"
    assert (
        args[args.index("--layer-cache") + 1]
        == "registry.example.invalid:18443/product-build-cache/keroack/demo-service"
    )
    assert parse_github_output(output) == {
        "receipt": posix(temp / "keroack-images/images-receipt.json"),
        "archive": "",
        "archives": "{}",
    }
    assert not list(temp.glob(".keroack-layer-cache.*"))
    assert canary_b64 not in result.stdout + result.stderr

    # Refuses tampered staged ref prefix and cleans up private auth and receipt.
    bad_temp = tmp_path / "bad-staged-temp"
    bad_temp.mkdir()
    bad_out = tmp_path / "bad-staged-out"
    bad_out.write_bytes(b"")
    tampered = json.loads(json.dumps(fake_receipt))
    tampered["export"]["staged"]["api"]["ref"] = (
        f"registry.example.invalid:18443/wrong/prefix/api:build-v2-{recipe_sha}"
    )
    receipt_template.write_text(json.dumps(tampered), encoding="utf-8")
    bad = bash(
        entry,
        cwd=tmp_path,
        env={
            "ACT": "",
            "CLIENT": "remote",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "RUNNER_TEMP": posix(bad_temp),
            "GITHUB_WORKSPACE": posix(workspace),
            "GITHUB_ACTION_PATH": posix(entry.parent),
            "GITHUB_OUTPUT": posix(bad_out),
            "GITHUB_REPOSITORY": "Keroack/Demo-Service",
            "GITHUB_EVENT_NAME": "workflow_run",
            "COMMIT_OID": commit,
            "GIT_REF": "refs/heads/main",
            "LOCAL_REPOSITORY": "",
            "KEROACK_IMAGE_STAGE_PROJECT": stage_project,
            "KEROACK_LAYER_CACHE_AUTHFILE": auth.as_posix(),
            "KEROACK_LAYER_CACHE_CA": ca_path,
        },
        check=False,
    )
    assert bad.returncode != 0
    assert "staged receipt is invalid" in bad.stderr
    assert not list(bad_temp.glob(".keroack-layer-cache.*"))
    assert not (bad_temp / "keroack-images/images-receipt.json").exists()
    assert bad_out.read_bytes() == b""


@pytest.mark.heavy
def test_image_action_cleans_private_auth_and_withholds_outputs_on_failure_and_interruption(
    tmp_path: Path,
) -> None:
    entry, tool, temp, auth, ca_path, canary_b64 = layer_cache_action_fixture(tmp_path)
    workspace, commit = action_workspace(tmp_path)
    base_env = {
        "PATH": os.environ["PATH"],
        "ACT": "",
        "CLIENT": "remote",
        "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
        "RUNNER_TEMP": posix(temp),
        "GITHUB_WORKSPACE": posix(workspace),
        "GITHUB_ACTION_PATH": posix(entry.parent),
        "GITHUB_REPOSITORY": "keroack/service",
        "GITHUB_EVENT_NAME": "push",
        "COMMIT_OID": commit,
        "GIT_REF": "refs/heads/main",
        "KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/estate-build-cache",
        "KEROACK_LAYER_CACHE_AUTHFILE": auth.as_posix(),
        "KEROACK_LAYER_CACHE_CA": ca_path,
    }

    # 1. CLI nonzero failure cleans auth_dir, keeps no receipt, writes no GITHUB_OUTPUT.
    t1 = tmp_path / "t1"
    t1.mkdir()
    make_executable(
        tool,
        '#!/bin/bash\nwhile [[ "$1" != --output ]]; do shift; done\nprintf "{}" > "$2"\nexit 42\n',
    )
    out_fail = tmp_path / "out-fail"
    res_fail = bash(
        entry,
        cwd=tmp_path,
        env={**base_env, "RUNNER_TEMP": posix(t1), "GITHUB_OUTPUT": posix(out_fail)},
        check=False,
    )
    assert res_fail.returncode == 42
    assert not list(t1.glob(".keroack-layer-cache.*"))
    assert not (t1 / "keroack-images/images-receipt.json").exists()
    assert not out_fail.exists() or out_fail.read_text() == ""
    assert canary_b64 not in res_fail.stderr

    # 2. Invalid receipt cleans auth_dir and receipt, writes no GITHUB_OUTPUT.
    t2 = tmp_path / "t2"
    t2.mkdir()
    bad_ran = tmp_path / "bad-ran"
    make_executable(
        tool,
        f'#!/bin/bash\ntouch "{bad_ran}"\n'
        'while [[ "$1" != --output ]]; do shift; done\nprintf "{}" > "$2"\n',
    )
    out_bad = tmp_path / "out-bad"
    res_bad = bash(
        entry,
        cwd=tmp_path,
        env={**base_env, "RUNNER_TEMP": posix(t2), "GITHUB_OUTPUT": posix(out_bad)},
        check=False,
    )
    assert bad_ran.exists()
    assert res_bad.returncode != 0
    assert not list(t2.glob(".keroack-layer-cache.*"))
    assert not (t2 / "keroack-images/images-receipt.json").exists()
    assert not out_bad.exists() or out_bad.read_text() == ""

    # 3. Cancel while the CLI holds a valid receipt and archive at the handoff.
    t3 = tmp_path / "t3"
    t3.mkdir()
    make_executable(
        tool,
        """#!/bin/bash
set -euo pipefail
while [[ "$1" != --output ]]; do shift; done
archive="${2%/*}/api.oci.tar"
printf 'ordinary remote test archive' > "$archive"
sha="$(sha256sum < "$archive")"
printf '{"schema":1,"images":{"api":{}},"export":{"archives":{"api":{"sha256":"%s"}}}}\\n' \
  "${sha%% *}" > "$2"
interrupt_at_handoff
""",
    )
    out_term = tmp_path / "out-term"
    outputs = t3 / "keroack-images"
    with interrupt_bash(
        entry,
        cwd=tmp_path,
        env={**base_env, "RUNNER_TEMP": posix(t3), "GITHUB_OUTPUT": posix(out_term)},
    ):
        assert BASH is not None
        (auth_dir,) = t3.glob(".keroack-layer-cache.*")
        config = auth_dir / "config.json"
        assert config.is_file()
        assert not config.is_symlink()
        modes = run(
            [BASH, "-c", 'stat -c "%a" -- "$@"', "bash", posix(auth_dir), posix(config)],
            cwd=tmp_path,
        )
        assert modes.stdout.splitlines() == ["700", "600"]
        assert (outputs / "images-receipt.json").is_file()
        assert (outputs / "api.oci.tar").is_file()
        assert not out_term.exists()
    assert not list(t3.glob(".keroack-layer-cache.*"))
    assert not list(outputs.iterdir())
    assert not out_term.exists() or out_term.read_text() == ""


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "overrides"),
    [
        ("project-only", {"KEROACK_LAYER_CACHE_AUTHFILE": ""}),
        ("authfile-only", {"KEROACK_LAYER_CACHE_PROJECT": ""}),
        ("ca-only", {"KEROACK_LAYER_CACHE_PROJECT": "", "KEROACK_LAYER_CACHE_AUTHFILE": ""}),
        ("docker-client", {"CLIENT": "docker"}),
        ("act-true", {"ACT": "true"}),
        ("non-main-ref", {"GIT_REF": "refs/heads/feature"}),
        ("pull-request-event", {"GITHUB_EVENT_NAME": "pull_request"}),
        ("bad-repo-empty", {"GITHUB_REPOSITORY": ""}),
        ("bad-repo-one-segment", {"GITHUB_REPOSITORY": "keroack"}),
        ("bad-repo-three-segments", {"GITHUB_REPOSITORY": "keroack/a/b"}),
        ("bad-owner", {"GITHUB_REPOSITORY": "../service"}),
        ("bad-repository", {"GITHUB_REPOSITORY": "keroack/.."}),
        ("absent-estate-ca", {"KEROACK_LAYER_CACHE_CA": ""}),
        ("missing-authfile", {"KEROACK_LAYER_CACHE_AUTHFILE": "/nonexistent/auth.json"}),
        ("missing-ca", {"KEROACK_LAYER_CACHE_CA": "/nonexistent/ca.crt"}),
    ],
)
def test_image_action_refuses_disallowed_or_incomplete_layer_cache_bindings(
    tmp_path: Path, case: str, overrides: dict[str, str]
) -> None:
    entry, tool, temp, auth, ca_path, _ = layer_cache_action_fixture(tmp_path)
    invoked = tmp_path / "cli-called"
    make_executable(tool, f'#!/bin/bash\ntouch "{invoked}"\n')
    output = tmp_path / "output"
    workspace, commit = action_workspace(tmp_path)
    env = {
        "ACT": "",
        "CLIENT": "remote",
        "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
        "RUNNER_TEMP": posix(temp),
        "GITHUB_WORKSPACE": posix(workspace),
        "GITHUB_ACTION_PATH": posix(entry.parent),
        "GITHUB_OUTPUT": posix(output),
        "GITHUB_REPOSITORY": "keroack/service",
        "GITHUB_EVENT_NAME": "push",
        "COMMIT_OID": commit,
        "GIT_REF": "refs/heads/main",
        "KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/estate-build-cache",
        "KEROACK_LAYER_CACHE_AUTHFILE": auth.as_posix(),
        "KEROACK_LAYER_CACHE_CA": ca_path,
        **overrides,
    }
    result = bash(entry, cwd=tmp_path, env=env, check=False)
    assert result.returncode != 0, case
    assert not invoked.exists()
    assert not list(temp.glob(".keroack-layer-cache.*"))
    assert not output.exists() or output.read_text() == ""


@pytest.mark.heavy
@pytest.mark.parametrize("elevation", ["never", "allow", "ask", "unexpected"])
def test_provision_action_forwards_explicit_elevation(tmp_path: Path, elevation: str) -> None:
    root = tmp_path / "action checkout with spaces"
    action = root / ".github/actions/provision-tools"
    action.mkdir(parents=True)
    script = action / "install.sh"
    script.write_text((REPOSITORY_ROOT / ".github/actions/provision-tools/install.sh").read_text())
    (root / "provision").mkdir()
    make_executable(root / "provision/packages.sh", '#!/bin/bash\nprintf "%s\\n" "$@"\n')
    result = bash(
        script,
        cwd=tmp_path,
        check=False,
        env={
            "GITHUB_ACTION_PATH": str(action),
            "CAPABILITIES": "git gitleaks",
            "ELEVATION": elevation,
        },
    )
    if elevation in {"never", "allow"}:
        assert result.returncode == 0
        assert result.stdout.splitlines() == [
            "install",
            "--package-execution",
            "ci",
            "--runner-command-files",
            "--capability",
            "git",
            "--capability",
            "gitleaks",
            "--elevation",
            elevation,
        ]
    else:
        assert result.returncode == 2
        assert "Elevation must be never or allow" in result.stderr
        assert result.stdout == ""


def test_image_stub_builds_on_the_repository_runners_at_the_gitlink_and_uploads_for_a_day() -> None:
    """The stub builds on the runner set its repository names, in the runner image, with Infra's
    images action at the commit the gitlink records, which refresh renders for the token; it
    keeps the archive and its receipt for a day, holds no secret, and local CI skips it."""
    source = (
        REPOSITORY_ROOT / "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml"
    ).read_text()
    workflow = yaml.safe_load(source)
    # PyYAML reads the bare key `on` as True.
    assert "push" not in workflow[True]
    assert workflow[True]["workflow_run"] == {
        "workflows": ["Quality"],
        "types": ["completed"],
        "branches": ["main"],
    }
    dispatch = workflow[True]["workflow_dispatch"]
    assert isinstance(dispatch, dict)
    dispatch = dispatch["inputs"]["verify_reproducibility"]
    assert dispatch["type"] == "boolean"
    assert dispatch["default"] is False
    assert workflow["permissions"] == {"contents": "read"}
    assert workflow["concurrency"]["cancel-in-progress"] is True
    # A service builds its images and deploys none: no digest proposal, no deployment check
    # (owner, 8 Nov).
    assert list(workflow["jobs"]) == ["build"]
    job = workflow["jobs"]["build"]
    assert (
        job.get("if", "").split()
        == (
            "vars.ACT != 'true' && vars.KEROACK_IMAGE_RUNNERS != '' "
            "&& (github.event_name != 'workflow_run' "
            "|| (github.event.workflow_run.conclusion == 'success' "
            "&& github.event.workflow_run.head_branch == 'main' "
            "&& github.event.workflow_run.head_repository.full_name == github.repository "
            "&& github.event.workflow_run.head_sha == github.sha))"
        ).split()
    )
    assert job["runs-on"] == "${{ vars.KEROACK_IMAGE_RUNNERS }}"
    assert re.fullmatch(
        r"ghcr\.io/actions/actions-runner:2\.338\.2@sha256:[0-9a-f]{64}", job["container"]["image"]
    )
    checkout, images, *uploads = job["steps"]
    assert checkout["uses"].startswith("actions/checkout@")
    assert checkout["with"] == {"persist-credentials": False, "fetch-depth": 0}
    assert images["id"] == "images"
    assert images["uses"] == "keroack/infra/.github/actions/images@__INFRA_COMMIT__"
    assert images["with"] == {
        "verify-reproducibility": "${{ inputs.verify_reproducibility == true }}"
    }
    action = yaml.safe_load((REPOSITORY_ROOT / ".github/actions/images/action.yaml").read_text())
    assert action["inputs"]["verify-reproducibility"]["default"] == "false"
    build = next(step for step in action["runs"]["steps"] if step.get("id") == "build")
    assert build["env"]["KEROACK_VERIFY_REPRODUCIBILITY"] == "${{ inputs.verify-reproducibility }}"
    assert [upload.get("if") for upload in uploads] == [
        "steps.images.outputs.archive != ''",
        "steps.images.outputs.receipt != ''",
    ]
    assert [upload["with"] for upload in uploads] == [
        {
            "path": f"${{{{ steps.images.outputs.{output} }}}}",
            "archive": False,
            "retention-days": 1,
            "if-no-files-found": "error",
        }
        for output in ("archive", "receipt")
    ]
    assert {upload["uses"] for upload in uploads} == {
        "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9"
    }
    assert "secrets." not in source


def test_estate_job_workflow_dispatches_the_checked_out_producer() -> None:
    path = REPOSITORY_ROOT / ".github/workflows/job-image.yaml"
    assert path.is_file(), "Infra needs its own manual job image workflow"
    source = path.read_text()
    workflow = yaml.safe_load(source)
    assert workflow[True] == {"workflow_dispatch": None}
    assert workflow["permissions"] == {"contents": "read"}
    assert list(workflow["jobs"]) == ["build"]
    job = workflow["jobs"]["build"]
    assert (
        job["if"].split()
        == (
            "github.repository == 'keroack/infra' && github.event_name == 'workflow_dispatch' && "
            "github.ref == 'refs/heads/main' && github.workflow_ref == "
            "'keroack/infra/.github/workflows/job-image.yaml@refs/heads/main' && "
            "vars.ACT != 'true' && "
            "(vars.KEROACK_JOB_IMAGE_RUNNERS != '' || vars.KEROACK_IMAGE_RUNNERS != '')"
        ).split()
    )
    assert job["runs-on"] == "${{ vars.KEROACK_JOB_IMAGE_RUNNERS || vars.KEROACK_IMAGE_RUNNERS }}"
    images_file = json.loads((REPOSITORY_ROOT / ".keroack/images.json").read_text())
    assert images_file["images"]["job"]["repository"] == "ghcr.io/keroack/job"
    catalog = json.loads((REPOSITORY_ROOT / "provision/catalog.json").read_text())
    runner = next(each for each in catalog["artifacts"] if each["id"] == "runner-image-linux-x64")
    assert job["container"]["image"] == runner["url"].removeprefix("oci://")
    checkout, images, *uploads = job["steps"]
    assert checkout["id"] == "checkout"
    assert checkout["uses"] == "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
    assert checkout["with"] == {
        "ref": "${{ github.sha }}",
        "persist-credentials": False,
        "fetch-depth": 0,
    }
    assert images["id"] == "images"
    assert images["run"] == "bash .github/actions/images/build.sh --estate-job"
    assert images["env"] == {
        "KEROACK_ESTATE_JOB_REPOSITORY": "${{ vars.KEROACK_ESTATE_JOB_REPOSITORY }}"
    }
    assert [upload["with"] for upload in uploads] == [
        {
            "path": f"${{{{ steps.images.outputs.{output} }}}}",
            "archive": False,
            "retention-days": 1,
            "if-no-files-found": "error",
        }
        for output in ("archive", "receipt")
    ]
    assert {upload["uses"] for upload in uploads} == {
        "actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9"
    }
    assert "secrets." not in source


# The Buildx each runner image tag ships: BUILDX_VERSION in actions/runner's images/Dockerfile at
# that tag.
RUNNER_IMAGE_BUILDX = {"2.338.2": "0.38.1"}


def test_the_stubs_runner_image_ships_the_buildx_infra_pins() -> None:
    """On the estate's runners the action runs the runner image's own Buildx, which the build
    refuses unless it is the version toolchain.json pins."""
    buildx = json.loads(
        (REPOSITORY_ROOT / "tools/internal/images/toolchain.json").read_text(encoding="utf-8")
    )["buildx"]
    workflow = yaml.safe_load(
        (
            REPOSITORY_ROOT
            / "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml"
        ).read_text(encoding="utf-8")
    )
    image = workflow["jobs"]["build"]["container"]["image"]
    tag = re.fullmatch(r"ghcr\.io/actions/actions-runner:([^@]+)@sha256:[0-9a-f]{64}", image)
    assert tag, image
    assert RUNNER_IMAGE_BUILDX.get(tag[1]) == buildx, (
        f"The stub's runner image {tag[1]} ships Buildx {RUNNER_IMAGE_BUILDX.get(tag[1])}, and "
        f"toolchain.json pins {buildx}: moving either pin means reading the runner image's Buildx "
        "and moving both, with this table."
    )


def test_local_cis_job_image_carries_the_buildx_infra_pins() -> None:
    """Under act a job's Docker runs the job image's Buildx, which the build refuses unless it
    is the version toolchain.json pins: the catalog's Buildx client is that version's."""
    buildx = json.loads(
        (REPOSITORY_ROOT / "tools/internal/images/toolchain.json").read_text(encoding="utf-8")
    )["buildx"]
    catalog = json.loads((REPOSITORY_ROOT / "provision/catalog.json").read_text(encoding="utf-8"))
    client: dict[str, Any] = next(
        (each for each in catalog["artifacts"] if each["id"] == "buildx-linux-x64"), {}
    )
    assert (client.get("version"), client.get("url")) == (
        buildx,
        f"https://github.com/docker/buildx/releases/download/v{buildx}/buildx-v{buildx}.linux-amd64",
    )


def test_estate_job_selects_architecture_matched_base_and_buildx() -> None:
    catalog = json.loads((REPOSITORY_ROOT / "provision/catalog.json").read_text())
    entries = {artifact["id"]: artifact for artifact in catalog["artifacts"]}
    recipe = (REPOSITORY_ROOT / "tools/cmd/images/job/Dockerfile").read_text()
    workflow = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/job-image.yaml").read_text())
    for architecture, key in (("amd64", "linux-x64"), ("arm64", "linux-arm64")):
        runner = entries[f"runner-image-{key}"]["url"].removeprefix("oci://")
        buildx = entries[f"buildx-{key}"]
        stage = f"FROM {runner} AS system-{architecture}\n"
        add = f"ADD --checksum=sha256:{buildx['sha256']} --chmod=755 {buildx['url']} "
        assert stage + add in recipe
        assert buildx["url"].endswith(f".linux-{architecture}")
    assert "FROM system-${TARGETARCH} AS system\n" in recipe
    assert workflow["jobs"]["build"]["container"]["image"] == entries["runner-image-linux-x64"][
        "url"
    ].removeprefix("oci://")


def test_infra_runs_its_own_plan_beside_the_repository_checks() -> None:
    jobs = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]
    # Infra's checkout is its own pin: its jobs reach the actions from the root, never through a
    # submodule or a pinned remote reference, and use the committed engine.
    for name, job in jobs.items():
        uses = [step.get("uses", "") for step in job["steps"]]
        assert not any("keroack/infra" in use for use in uses), name
        if name in {"changes", "quality"}:
            continue
        assert uses[0].startswith("actions/checkout@"), name
        assert "submodules" not in job["steps"][0]["with"], name
        if name not in {"plan", "lane", "host-lane"}:
            assert uses[1] == "./.github/actions/provision-tools", name
    assert [step.get("uses") for step in jobs["plan"]["steps"][1:]] == ["./.github/actions/plan"]
    # The self-hosted lanes link act's workspace to the checkout before running.
    for job, lanes, links in [("lane", "lanes", []), ("host-lane", "host-lanes", [None])]:
        steps = jobs[job]["steps"][1:]
        assert [step.get("uses") for step in steps] == [*links, "./.github/actions/lane"], job
        assert steps[-1]["with"]["entry"] == "${{ toJSON(matrix) }}"
        assert jobs[job]["strategy"]["matrix"] == {
            "include": f"${{{{ fromJSON(needs.plan.outputs.{lanes}) }}}}"
        }
    # The repository audit is a planned lane.
    assert "repository" not in jobs
    quality = jobs["quality"]
    assert quality["needs"] == ["plan", "lane", "host-lane"]
    assert quality["if"] == "always()"


@pytest.mark.heavy
@pytest.mark.parametrize("which", ["lane", "host-lane"])
@pytest.mark.parametrize(
    ("plan", "lanes", "planned", "success"),
    [
        ("success", "success", "[{}]", True),
        ("failure", "skipped", "", False),
        ("success", "failure", "[{}]", False),
        ("success", "cancelled", "[{}]", False),
        ("success", "skipped", "[{}]", False),
        ("success", "skipped", "[]", True),
        ("success", "success", "[]", True),
        ("success", "failure", "[]", False),
        ("success", "cancelled", "[]", False),
        ("failure", "success", "[]", False),
        ("cancelled", "success", "[{}]", False),
        ("skipped", "success", "[]", False),
    ],
)
def test_infra_quality_requires_every_planned_lane(
    tmp_path: Path, which: str, plan: str, lanes: str, planned: str, success: bool
) -> None:
    """A trigger may select no lane of a job, the container lanes' or the self-hosted ones',
    which skips that job; a lane job skipped otherwise fails the checks."""
    jobs = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"]
    assert jobs["lane"]["if"] == "needs.plan.outputs.lanes != '[]'"
    (step,) = jobs["quality"]["steps"]
    assert step["env"] == {
        "PLAN": "${{ needs.plan.result }}",
        "LANES": "${{ needs.lane.result }}",
        "PLANNED_EMPTY": "${{ needs.plan.outputs.lanes == '[]' }}",
        "HOSTS": "${{ needs.host-lane.result }}",
        "HOSTED_EMPTY": "${{ needs.plan.outputs.host-lanes == '[]' }}",
    }
    assert jobs["host-lane"]["if"] == "needs.plan.outputs.host-lanes != '[]'"
    script = tmp_path / "aggregate.sh"
    script.write_text("#!/bin/bash\nset -euo pipefail\n" + step["run"], encoding="utf-8")
    result_name, planned_name = {
        "lane": ("LANES", "PLANNED_EMPTY"),
        "host-lane": ("HOSTS", "HOSTED_EMPTY"),
    }[which]
    environment = {"PLAN": plan, "LANES": "success", "PLANNED_EMPTY": "false", "HOSTS": "success"}
    environment |= {"HOSTED_EMPTY": "false"}
    environment |= {result_name: lanes, planned_name: str(planned == "[]").lower()}
    result = bash(script, cwd=tmp_path, env=environment, check=False)
    assert (result.returncode == 0) is success


TEMPLATE_LANES = {
    "dart-template": ("dart-template", {"quality": "quality", "target": "verify-linux"}),
    "flutter-template-quality": (
        "flutter-template",
        {"quality": "quality", "light": "quality-flutter", "web": "test-flutter-light-web-shard-1"},
    ),
    "flutter-template-build": ("flutter-template", {"target": "build-linux"}),
}


def test_outside_the_run_strips_ambient_act_while_preserving_unrelated_vars() -> None:
    from conftest import outside_the_run

    cleaned = outside_the_run(
        {
            "ACT": "true",
            "KEROACK_EXECUTION": "estate",
            "ACTIVATION_PROBE": "1",
            "ACTION_REF": "v1",
            "PATH": "/usr/bin",
        }
    )
    assert cleaned == {"ACTIVATION_PROBE": "1", "ACTION_REF": "v1", "PATH": "/usr/bin"}


@pytest.mark.heavy
@pytest.mark.parametrize("name", TEMPLATE_LANES)
@pytest.mark.parametrize("shares", [1, 2])
@pytest.mark.parametrize(
    ("execution_env", "want_execution"),
    [
        ({}, "hosted"),
        ({"KEROACK_EXECUTION": "estate"}, "estate"),
        ({"ACT": "true", "KEROACK_EXECUTION": "estate"}, "act"),
    ],
)
@pytest.mark.parametrize("ambient_act", [False, True], ids=["clean", "in-act"])
def test_template_jobs_run_their_planned_lanes_through_the_lane_action(
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    name: str,
    shares: int,
    execution_env: dict[str, str],
    want_execution: str,
    ambient_act: bool,
) -> None:
    """Each template job plans the project it made beside its workspace for the run's execution
    and gives the lane action that project, Infra's elevation and each lane's entry: the quality
    lane and the native target, or the hooks, the own light lane and the one Web entry beside it,
    which fails should the plan deal more."""
    if ambient_act:
        monkeypatch.setenv("ACT", "true")
    else:
        monkeypatch.delenv("ACT", raising=False)
    template, outputs = TEMPLATE_LANES[name]
    steps = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"][
        name
    ]["steps"]
    assert [step["with"] for step in steps if step.get("uses") == "./.github/actions/lane"] == [
        {
            "root": "${{ runner.temp }}/" + template,
            "entry": "${{ steps.lanes.outputs." + output + " }}",
            "elevation": "allow",
        }
        for output in outputs
    ]
    (step,) = [step for step in steps if step.get("id") == "lanes"]
    lanes = {
        "dart-template": [
            "quality",
            "verify-linux",
            "verify-macos",
            "verify-windows",
            "test-heavy-linux",
        ],
        "flutter-template": [
            "quality-flutter",
            *(f"test-flutter-light-web-shard-{share}" for share in range(1, shares + 1)),
            "quality",
            "build-linux",
            "build-web",
            "build-windows",
            "quality-engine",
            "test-flutter-heavy",
            "test-flutter-heavy-web-shard-1",
        ],
    }[template]
    plan = {"lanes": [{"id": id, "mode": "heavy" if "heavy" in id else "light"} for id in lanes]}
    (tmp_path / "plan.json").write_text(json.dumps(plan), encoding="utf-8")
    (tmp_path / "provision").mkdir()
    make_executable(
        tmp_path / "provision/packages.sh",
        "#!/bin/bash\nset -euo pipefail\n"
        'if [[ "$*" == "project execution" ]]; then\n'
        '  if [[ "${ACT:-}" == true ]]; then echo act; '
        'else printf "%s\\n" "${KEROACK_EXECUTION:-hosted}"; fi\n'
        "  exit 0\n"
        "fi\n"
        f'[[ "$*" == "project plan --root {tmp_path}/{template} --execution {want_execution} '
        '--trigger candidate" ]]\n'
        f'touch "{tmp_path}/planned"\n'
        f'cat "{tmp_path}/plan.json"\n',
    )
    script = tmp_path / "plan.sh"
    script.write_text("#!/bin/bash\nset -eo pipefail\n" + step["run"], encoding="utf-8")
    (tmp_path / "output").write_text("")
    environment = {
        "RUNNER_TEMP": str(tmp_path),
        "RUNNER_OS": "Linux",
        "PLATFORM": "linux",
        "GITHUB_OUTPUT": str(tmp_path / "output"),
        **execution_env,
    }
    result = bash(script, cwd=tmp_path, env=environment, check=False)
    assert (tmp_path / "planned").exists(), result.stderr
    if shares > 1 and "web" in outputs:
        assert result.returncode != 0
        return
    assert result.returncode == 0, result.stderr
    planned = dict(line.split("=", 1) for line in (tmp_path / "output").read_text().splitlines())
    assert {output: json.loads(entry)["id"] for output, entry in planned.items()} == outputs


@pytest.mark.heavy
@pytest.mark.parametrize("name", TEMPLATE_LANES)
def test_template_jobs_commit_the_project_they_make(tmp_path: Path, name: str) -> None:
    """A lane stamps its commit, so a template job commits the project its scaffold made, which
    the engine stages uncommitted."""
    template, _ = TEMPLATE_LANES[name]
    steps = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())["jobs"][
        name
    ]["steps"]
    (step,) = [step for step in steps if step["name"].startswith("Scaffold ")]
    workspace = tmp_path / "workspace"
    workspace.mkdir()
    make_executable(
        workspace / "engine",
        """#!/bin/bash
set -euo pipefail
root="${@: -7:1}"
git init -q "$root"
printf 'v0.1.0\\n' > "$root/version.txt"
git -C "$root" add version.txt
""",
    )
    (workspace / "install.sh").write_text(f'printf "%s\\n" "{workspace}/engine"\n')
    script = tmp_path / "scaffold.sh"
    script.write_text("#!/bin/bash\nset -eo pipefail\n" + step["run"], encoding="utf-8")
    environment = {"RUNNER_TEMP": str(tmp_path), "RUNNER_OS": "Linux", "PLATFORM": "linux"}
    result = bash(script, cwd=workspace, env=environment, check=False)
    assert result.returncode == 0, result.stderr
    head = run(["git", "rev-parse", "HEAD:version.txt"], cwd=tmp_path / template, check=False)
    assert head.returncode == 0, head.stderr


def test_every_action_syncs_before_it_provisions() -> None:
    expected = {
        # A lane refuses an entry another pin planned before it syncs, and removes its earlier
        # report before any preparation that may fail.
        "lane": [
            "Check the lane's pin",
            "Remove an earlier report",
            "Synchronize pinned submodules",
        ],
        "images": ["Synchronize pinned submodules", "Check the pin and read the descriptor"],
    }
    # Both actions sync pinned submodules before provisioning; on remote runners the images
    # action checks its Infra pin and initializes only whole submodules selected by build_paths.
    conditions = {"lane": None, "images": None}
    for action, first in expected.items():
        source = (REPOSITORY_ROOT / f".github/actions/{action}/action.yaml").read_text()
        for removed in ("verify-clean", "verify-remotes", "prepare-sync"):
            assert removed not in source, action
        steps = yaml.safe_load(source)["runs"]["steps"]
        names = [step["name"] for step in steps]
        sync = names.index("Synchronize pinned submodules")
        assert names[: len(first)] == first, action
        sync_command = (
            'bash "$GITHUB_ACTION_PATH/prepare.sh" --sync'
            if action == "images"
            else "git submodule update --init --recursive"
        )
        assert sync_command in steps[sync]["run"], action
        assert steps[sync].get("if") == conditions[action], action
        assert names.index(first[-1]) < next(
            index for index, name in enumerate(names) if name.startswith("Provision")
        ), action
    names = [
        step["name"]
        for step in yaml.safe_load(
            (REPOSITORY_ROOT / ".github/actions/lane/action.yaml").read_text()
        )["runs"]["steps"]
    ]
    assert names[-2:] == ["Record the lane's impact", "Give back what root wrote"]


@pytest.mark.heavy
@pytest.mark.skipif(sys.platform != "linux", reason="requires GNU find and chown")
@pytest.mark.parametrize(
    "case",
    [
        "vanished",
        "refused",
        "unchanged",
        "walk-error",
        "written-meanwhile",
        "shared-walk-error",
        "shared-refused",
        "batched",
        "cut",
        "worktree",
        "shared-cut",
        "newline",
    ],
)
def test_lane_handback_checks_ownership_of_surviving_entries(tmp_path: Path, case: str) -> None:
    steps = yaml.safe_load(
        (REPOSITORY_ROOT / ".github/actions/lane/action.yaml").read_text(encoding="utf-8")
    )["runs"]["steps"]
    handback = next(step["run"] for step in steps if step["name"] == "Give back what root wrote")
    # Start after the privilege and owner probe. The owner's execute bit stands for UID 0
    # on regular files, and the chown shim clears it to model a successful handback.
    _, boundary, body = handback.partition("IFS=:")
    assert boundary
    script = tmp_path / "handback"
    script.write_text(
        "set -euo pipefail\nowner=1234:1234\nexport STEP=$$\n" + boundary + body, encoding="utf-8"
    )
    checkout, cache, shims = (tmp_path / name for name in ("checkout", "shared cache", "bin"))
    for directory in (checkout, cache, shims):
        directory.mkdir()
    hosts = [cache]
    success = checkout / "give back"
    private = {"vanished", "refused", "unchanged", "walk-error", "batched", "cut"}
    candidate = (checkout if case in private else cache) / "candidate"
    if case == "newline":
        candidate = checkout / "candidate\n::error::injected"
    if case == "worktree":
        # A slot: a linked worktree, whose own Git directory lies in its repository's, which the
        # configuration binds beside the caches and the step gives back best effort only.
        repository = tmp_path / "repository"
        initialize_repository(repository)
        git(repository, "worktree", "add", "--quiet", "--detach", str(checkout))
        hosts.append(repository / ".git")
        candidate = repository / ".git/worktrees/checkout/candidate"
    for entry in (success,) if case == "shared-walk-error" else (success, candidate):
        entry.touch(mode=0o700)
    extra = cache / "candidate % extra\r"
    if case == "shared-refused":
        extra.touch(mode=0o700)
    real_find, real_chown = shutil.which("find"), shutil.which("chown")
    assert real_find
    assert real_chown
    make_executable(
        shims / "find",
        """#!/bin/bash
if [[ $CASE == walk-error && $1 == . ]]; then
    printf 'find: cannot traverse checkout\n' >&2
    exit 1
fi
args=()
shared=0
changing=0
while (( $# )); do
    if [[ $1 == "$CACHE" ]]; then shared=1; fi
    if [[ $1 == -exec ]]; then changing=1; fi
    if [[ $1 == -uid && $2 == 0 ]]; then
        args+=(-type f -perm -u+x)
        shift 2
    else
        args+=("$1")
        shift
    fi
done
# The lane's timeout cuts the step during the shared walk.
if [[ $CASE == cut && $shared == 1 ]]; then kill -KILL "$STEP"; exit 1; fi
if [[ $CASE == shared-cut && $shared == 1 ]]; then
    "$REAL_FIND" . -type f -perm -u+x > "$AT_CUT"
    exec sleep 60
fi
if [[ $CASE == shared-walk-error && $shared == 1 ]]; then rmdir -- "$CACHE"; fi
"$REAL_FIND" "${args[@]}" || exit $?
if [[ $CASE == written-meanwhile && $shared == 1 && $changing == 1 ]]; then
    # The other lane writes after this walk has passed the shared directory.
    install -m 0700 /dev/null "$CACHE/meanwhile"
fi
""",
    )
    make_executable(
        shims / "chown",
        """#!/bin/bash
shift 3
printf '%s\n' "$#" >> "$CHOWN_LOG"
status=0
for entry; do
    if [[ $entry != */candidate* ]]; then
        chmod u-x -- "$entry"
    elif [[ $CASE == vanished ]]; then
        rm -f -- "$entry"
        "$REAL_CHOWN" -h -- 1234:1234 "$entry" || status=$?
    elif [[ $CASE == refused || $CASE == shared-refused || $CASE == worktree ]]; then
        printf 'chown: permission denied for %s\n' "$entry" >&2
        status=1
    elif [[ ! $CASE =~ ^(unchanged|cut|newline)$ ]]; then
        chmod u-x -- "$entry"
    fi
done
exit "$status"
""",
    )
    log = tmp_path / "chown.log"
    environment = {
        "CASE": case,
        "PATH": str(shims) + os.pathsep + os.environ["PATH"],
        "CHOWN_LOG": str(log),
        "CACHE": str(cache),
        "REAL_FIND": real_find,
        "REAL_CHOWN": real_chown,
        "KEROACK_HOST_DIRECTORIES": ":".join(map(str, hosts)),
        "AT_CUT": str(tmp_path / "root's in the checkout at the cut"),
    }
    if case == "shared-cut":
        # The enclosing lane's timeout, which also ends the shared walk's processes.
        assert BASH
        result = run(["timeout", "3", BASH, script], cwd=checkout, env=environment, check=False)
        assert result.returncode == 124, result.stderr
        assert Path(environment["AT_CUT"]).read_text(encoding="utf-8") == ""
        assert not (success.stat().st_mode & stat.S_IXUSR)
        assert candidate.stat().st_mode & stat.S_IXUSR
        return
    result = bash(script, cwd=checkout, env=environment, check=False)
    if case in {"refused", "unchanged", "walk-error", "cut", "newline"}:
        assert result.returncode == 1, result.stderr
        assert (
            {"walk-error": "cannot traverse checkout", "newline": "injected"}.get(case)
            or candidate.name
        ) in result.stderr
        assert candidate.stat().st_mode & stat.S_IXUSR
        if case == "cut":
            # Given back and checked before the shared walk the timeout would cut.
            assert not (success.stat().st_mode & stat.S_IXUSR)
        if case == "newline":
            assert [line for line in result.stderr.splitlines() if line.startswith("::")] == []
    else:
        assert result.returncode == 0, result.stderr
        assert not (success.stat().st_mode & stat.S_IXUSR)
        if case == "vanished":
            assert not candidate.exists()
        elif case == "written-meanwhile":
            assert (cache / "meanwhile").stat().st_mode & stat.S_IXUSR
        elif case == "batched":
            assert log.read_text().splitlines() == ["2"]
            assert not (candidate.stat().st_mode & stat.S_IXUSR)
        elif case == "shared-walk-error":
            assert not cache.exists()
            assert "::warning::" in result.stderr
            assert str(cache) in result.stderr
            assert "No such file or directory" in result.stderr
        elif case == "worktree":
            assert candidate.stat().st_mode & stat.S_IXUSR
            (warning,) = result.stderr.splitlines()
            assert warning.startswith("::warning::")
            assert str(candidate) in warning
        else:
            assert candidate.stat().st_mode & stat.S_IXUSR
            assert extra.stat().st_mode & stat.S_IXUSR
            (warning,) = result.stderr.splitlines()
            assert warning.startswith("::warning::")
            assert str(candidate) in warning
            assert "%0A" in warning
            assert str(extra).replace("%", "%25").replace("\r", "%0D") in warning


def test_local_act_guide_prescribes_no_ownership_change_by_hand() -> None:
    """The guide gives no command to change owners by hand: the directory a container path stood
    for in a past run cannot be established from the current settings. No fenced block, whatever
    its label, reaches sudo."""
    guide = (REPOSITORY_ROOT / "docs/local-act-validation.md").read_text(encoding="utf-8")
    blocks = re.findall(r"```[^\n]*\n(.*?)```", guide, re.S)
    assert [block for block in blocks if re.search(r"\bsudo\b", block)] == []


@pytest.mark.parametrize(
    "template",
    [
        REPOSITORY_ROOT / ".pre-commit-config.yaml",
        *(rendered_pre_commit(family) for family in ("dart", "flutter", "python")),
    ],
)
def test_pre_commit_configurations_carry_no_submodule_remote_pin_hook(template: Path) -> None:
    source = template.read_text(encoding="utf-8")
    assert "verify-remotes" not in source
    document = yaml.safe_load(source)
    hook_ids = [hook["id"] for repo in document["repos"] for hook in (repo.get("hooks") or [])]
    assert "submodule-remote-pins" not in hook_ids


@pytest.mark.parametrize("family", ["dart", "flutter"])
def test_native_mode_selectors_run_after_sdk_and_dependency_setup(family: str) -> None:
    workflow = yaml.safe_load((REPOSITORY_ROOT / ".github/workflows/ci.yaml").read_text())
    job = workflow["jobs"]["dart-template" if family == "dart" else "flutter-template-quality"]
    steps = job["steps"]
    names = [step["name"] for step in steps]
    provision_index = names.index("Provision the job's tools")
    quality_index = names.index("Run the template's quality lane")
    guard_index = names.index(f"Verify native {family.title()} test-mode selectors")
    assert provision_index < quality_index < guard_index
    assert {"bash", "git", "jq", "pwsh", "python", "uv"} < set(
        steps[provision_index]["with"]["capabilities"].split()
    )
    assert family in steps[provision_index]["with"]["capabilities"].split()
    assert steps[guard_index]["run"] == (
        f"uv run --locked pytest -m heavy -n 0 tests/scaffold/test_app_test_modes.py -k {family}"
    )
    if family == "dart":
        assert steps[guard_index]["if"] == "runner.os == 'Linux'"
        assert "ubuntu-24.04" in {
            target["runner"] for target in job["strategy"]["matrix"]["include"]
        }
    else:
        assert job["runs-on"] == "ubuntu-24.04"
        assert "chrome" in steps[provision_index]["with"]["capabilities"].split()


@pytest.mark.parametrize(
    "workflow",
    [
        ".github/workflows/ci.yaml",
        "scaffold/templates/base/.github/workflows/quality.yaml",
        "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
    ],
)
def test_every_checkout_step_is_named_checkout_for_the_timing_it_reports(workflow: str) -> None:
    """A coordinator reads a job's checkout time by its step id; act names a step with none by its
    position alone. A step id names one step of its job."""
    jobs = yaml.safe_load((REPOSITORY_ROOT / workflow).read_text())["jobs"]
    ids = {
        name: [step["id"] for step in job.get("steps", []) if "id" in step]
        for name, job in jobs.items()
    }
    assert {name: named for name, named in ids.items() if len(set(named)) < len(named)} == {}
    checkouts = {
        name: [
            step.get("id")
            for step in job.get("steps", [])
            if str(step.get("uses", "")).startswith("actions/checkout@")
        ]
        for name, job in jobs.items()
    }
    assert {name: ids for name, ids in checkouts.items() if ids and ids != ["checkout"]} == {}
    assert any(checkouts.values())
