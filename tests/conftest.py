import atexit
import hashlib
import json
import os
import re
import shlex
import shutil
import stat
import subprocess
import sys
import tempfile
import time
import tomllib
from collections.abc import Callable, Iterable, Iterator, Mapping, Sequence
from contextlib import contextmanager
from pathlib import Path
from typing import Any

import pytest
import yaml

REPOSITORY_ROOT = Path(__file__).resolve().parents[1]


GENERATED_STARTERS = (
    "python-workspace",
    "python-library",
    "python-service",
    "dart-tui",
    "flutter-app",
    "go-module",
    "rust-workspace",
    "cmake-project",
)
_TESTS_DIR = Path(__file__).resolve().parent
if str(_TESTS_DIR) not in sys.path:
    sys.path.insert(0, str(_TESTS_DIR))


# Keroack's test modes, from tools/pytest, which the pytest configuration's pythonpath names.
pytest_plugins = ["keroack_pytest_modes"]


# A developer shell exports toolchain and environment locations that otherwise reach
# the scripts under test and outrank fixtures redirecting HOME. They are dropped
# before the caller's own env, so an explicitly supplied value still wins.
AMBIENT_TOOLCHAIN_VARIABLES = (
    "UV_PROJECT_ENVIRONMENT",
    "GOROOT",
    "GOOS",
    "GOARCH",
    "GOFLAGS",
    "GOTOOLCHAIN",
    "GOENV",
    "GOWORK",
    "CARGO_HOME",
    "RUSTUP_HOME",
    "RUSTUP_TOOLCHAIN",
    "RUSTUP_DIST_SERVER",
    "RUSTUP_DIST_ROOT",
    "RUSTUP_UPDATE_ROOT",
    "RUSTUP_PERMIT_COPY_RENAME",
    "RUSTUP_AUTO_INSTALL",
)

# The run a test runs in: act exports a lane's variables to its every step, the lane's tests
# included, where they would choose a fixture's lanes, trigger, base, grant or recording.
RUN_SCOPED_PREFIXES = (
    "KEROACK_EXECUTION",
    "KEROACK_LANE",
    "KEROACK_TRIGGER",
    "KEROACK_BASE",
    "KEROACK_BILLABLE_",
    "KEROACK_REPORT",
    "KEROACK_CONFINE_",
    "KEROACK_IMPACT_",
    "KEROACK_JOB_IMAGE_",
    "KEROACK_TEST_MODES",
    "GITHUB_",
)


def outside_the_run(environment: Mapping[str, str]) -> dict[str, str]:
    """An environment without the run-scoped variables of the run a test runs in."""
    return {
        name: value
        for name, value in environment.items()
        if name != "ACT" and not name.startswith(RUN_SCOPED_PREFIXES)
    }


@pytest.fixture(autouse=True)
def raw_compilers(monkeypatch: pytest.MonkeyPatch) -> None:
    """Fixtures compile raw: a lane's compiler wrapper, sccache, starts a server that outlives
    the test compiling through it, and the check running the test then has no known time."""
    for name in tuple(os.environ):
        if name in {"RUSTC_WRAPPER", "RUSTC_WORKSPACE_WRAPPER"} or name.startswith("SCCACHE_"):
            monkeypatch.delenv(name)


def resolve_bash() -> str | None:
    if os.name != "nt":
        return shutil.which("bash")

    git_executable = shutil.which("git")
    if git_executable is None:
        return None
    git_exec_path = subprocess.run(
        [git_executable, "--exec-path"],
        check=False,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    if git_exec_path.returncode or not git_exec_path.stdout.strip():
        return None

    bash_executable = (
        Path(git_exec_path.stdout.strip()) / ".." / ".." / ".." / "bin" / "bash.exe"
    ).resolve()
    return os.fspath(bash_executable) if bash_executable.is_file() else None


BASH = resolve_bash()


_POSIX_CODE_NAMES = frozenset({"geteuid", "getuid", "uname", "uname_result", "AF_UNIX"})


@pytest.hookimpl(tryfirst=True)
def pytest_collection_modifyitems(config: pytest.Config, items: list[pytest.Item]) -> None:
    del config
    quarantine = REPOSITORY_ROOT / ".keroack/quarantine.toml"
    if quarantine.is_file():
        records = tomllib.loads(quarantine.read_text(encoding="utf-8"))["tests"]
        ids = {record["id"] for record in records}
        for item in items:
            if item.nodeid in ids:
                item.add_marker(pytest.mark.quarantine)
    if os.name == "nt":
        skip_posix = pytest.mark.skip(reason="POSIX host API oracle")
        for item in items:
            function = getattr(item, "function", None)
            code = getattr(function, "__code__", None)
            if code is not None and _POSIX_CODE_NAMES.intersection(code.co_names):
                item.add_marker(skip_posix)


def posix(path: Path) -> str:
    """Return a path spelling understood by Bash on every supported runner."""
    return path.resolve().as_posix()


def bash_pwd(directory: Path) -> str:
    """Return a directory as Bash's `pwd -P` spells it, POSIX-style under Git Bash."""
    if BASH is None:
        pytest.skip("Bash is not installed")
    return subprocess.run(
        [BASH, "-c", 'cd -- "$1" && pwd -P', "bash", str(directory)],
        capture_output=True,
        text=True,
        check=True,
    ).stdout.strip()


def path_from_bash(value: str, *, cwd: Path) -> Path:
    if os.name == "nt":
        assert BASH is not None
        value = run([BASH, "-c", 'cygpath -wa -- "$1"', "bash", value], cwd=cwd).stdout.rstrip(
            "\r\n"
        )
    return Path(value)


def bash_fixture_command(name: str, cwd: Path) -> str:
    assert BASH is not None
    return shlex.quote(run([BASH, "-c", 'type -P "$1"', "bash", name], cwd=cwd).stdout.strip())


def jq_windows_stdout(directory: Path, environment: dict[str, str]) -> dict[str, str]:
    """Exercise Windows jq text output with the real jq on POSIX."""
    if os.name == "nt":
        return environment
    tools = directory / "jq text output"
    tools.mkdir()
    jq = shutil.which("jq")
    assert jq is not None
    make_executable(
        tools / "jq",
        f"""#!/usr/bin/env python
import subprocess
import sys
from pathlib import Path

args = sys.argv[1:]
result = subprocess.run([{jq!r}, *args], stdout=subprocess.PIPE)
output = result.stdout
binary = any(
    arg == "--binary" or (arg.startswith("-") and not arg.startswith("--") and "b" in arg[1:])
    for arg in args
)
if not binary and b"\\n" in output:
    Path(__file__).with_name("translated").touch()
    output = output.replace(b"\\n", b"\\r\\n")
sys.stdout.buffer.write(output)
raise SystemExit(result.returncode)
""",
    )
    return {
        **environment,
        "PATH": f"{tools}{os.pathsep}{environment.get('PATH', os.environ['PATH'])}",
    }


def cache_decoder_options(artifact: Path | None = None) -> list[str]:
    """Pass the local fixture as a physical absolute path in the invoking Bash."""
    if artifact is None:
        configured = os.environ.get("KEROACK_TEST_CACHE_DECODER")
        if not configured:
            return []
        artifact = Path(configured)
    return ["--cache-decoder", f"{bash_pwd(artifact.parent).rstrip('/')}/{artifact.name}"]


@pytest.fixture
def cache_decoder_artifact() -> Path:
    path = os.environ.get("KEROACK_TEST_CACHE_DECODER")
    return (
        Path(path)
        if path
        else REPOSITORY_ROOT / ".github/actions/images/bin/layer-cache-decoder-linux-amd64"
    )


@pytest.fixture
def thin_image_tools(tmp_path: Path) -> Path:
    """A checkout with caller scripts and lock, and no Action-bundled executable."""
    infra = tmp_path / "infra"
    for directory in ("tools/cmd/images", "tools/internal/images", "tools/internal/lib"):
        shutil.copytree(REPOSITORY_ROOT / directory, infra / directory)
    return infra


def _git_configuration() -> str:
    """The global Git configuration of the commands tests run, the harness's own: under act a
    job's root runs them over files the user owns, this checkout and Flutter's SDK, a Git
    checkout its tool reads, which Git refuses untrusted. The engine drops a command's own
    configuration (git rev-parse --local-env-vars) and keeps the global."""
    directory = Path(tempfile.mkdtemp(prefix="keroack-git-config-"))
    atexit.register(shutil.rmtree, directory, True)
    trusted = [REPOSITORY_ROOT]
    if flutter := shutil.which("flutter"):
        trusted.append(Path(flutter).resolve().parents[1])
    configuration = directory / "config"
    configuration.write_text(
        "[safe]\n" + "".join(f'\tdirectory = "{path.as_posix()}"\n' for path in trusted),
        encoding="utf-8",
    )
    return os.fspath(configuration)


GIT_CONFIGURATION = _git_configuration()


def run(
    args: Iterable[str | os.PathLike[str]],
    *,
    cwd: Path,
    env: Mapping[str, str] | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    merged_env = outside_the_run(os.environ)
    for name in AMBIENT_TOOLCHAIN_VARIABLES:
        merged_env.pop(name, None)
    merged_env.update(
        {
            "GIT_AUTHOR_EMAIL": "integration@example.invalid",
            "GIT_AUTHOR_NAME": "Integration Test",
            "GIT_COMMITTER_EMAIL": "integration@example.invalid",
            "GIT_COMMITTER_NAME": "Integration Test",
            # Ambient user/system git configuration (gpgsign, hooksPath,
            # autocrlf, ...) must never leak into fixtures or scripts under
            # test: the global configuration is the harness's own.
            "GIT_CONFIG_GLOBAL": GIT_CONFIGURATION,
            "GIT_CONFIG_SYSTEM": os.devnull,
            "GIT_CONFIG_COUNT": "3",
            "GIT_CONFIG_KEY_0": "core.symlinks",
            "GIT_CONFIG_VALUE_0": "true",
            "GIT_CONFIG_KEY_1": "core.longpaths",
            "GIT_CONFIG_VALUE_1": "true",
            # A commit or fetch would start detached maintenance, which repacks objects while a
            # test reads them and outlives the test.
            "GIT_CONFIG_KEY_2": "maintenance.auto",
            "GIT_CONFIG_VALUE_2": "false",
            "GIT_TERMINAL_PROMPT": "0",
        }
    )
    if env:
        merged_env.update(env)

    command = [os.fspath(arg) for arg in args]
    result = subprocess.run(
        command,
        cwd=cwd,
        env=merged_env,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    if check and result.returncode:
        pytest.fail(
            f"command failed ({result.returncode}): {' '.join(command)}\n"
            f"stdout:\n{result.stdout}\nstderr:\n{result.stderr}"
        )
    return result


def bash(
    script: Path,
    *args: str | os.PathLike[str],
    cwd: Path,
    env: Mapping[str, str] | None = None,
    check: bool = True,
) -> subprocess.CompletedProcess[str]:
    if BASH is None:
        pytest.skip("Bash is not installed")
    return run([BASH, posix(script), *args], cwd=cwd, env=env, check=check)


_BASH_INTERRUPTION = r"""
trap() {
    # The first EXIT trap marks the actual cleanup shell, including a resolver subshell.
    if [[ ${2-} == EXIT && -z ${KEROACK_TEST_SIGNAL_OWNER:-} ]]; then
        export KEROACK_TEST_SIGNAL_OWNER="$BASHPID"
    fi
    if [[ ${2-} == TERM && ${1-} == 'exit 143' &&
          $BASHPID == "${KEROACK_TEST_SIGNAL_OWNER:-}" ]]; then
        builtin trap ': > "$KEROACK_TEST_SIGNAL_DIR/caught"; '"$1" TERM
        return
    fi
    builtin trap "$@"
}

interrupt_at_handoff() {
    [[ ${KEROACK_TEST_SIGNAL_OWNER:-} =~ ^[1-9][0-9]*$ ]] || return 1
    local deadline=$((SECONDS + 20))
    : > "$KEROACK_TEST_SIGNAL_DIR/ready"
    until [[ -e "$KEROACK_TEST_SIGNAL_DIR/term" ]]; do
        [[ ! -e "$KEROACK_TEST_SIGNAL_DIR/abort" ]] && ((SECONDS < deadline)) || return 1
        sleep 0.05
    done
    [[ ! -e "$KEROACK_TEST_SIGNAL_DIR/abort" ]] || return 1
    kill -s TERM "$KEROACK_TEST_SIGNAL_OWNER"
}
"""


@contextmanager
def interrupt_bash(
    script: Path, *args: str, cwd: Path, env: Mapping[str, str], returncode: int = 143
) -> Iterator[None]:
    """Observe a blocked fixture, then have its Bash worker send TERM to the cleanup shell."""
    assert BASH is not None
    gate = cwd / "interrupt"
    gate.mkdir()
    bootstrap = gate / "startup.sh"
    bootstrap.write_text(_BASH_INTERRUPTION, encoding="utf-8", newline="\n")
    child_env = dict(env)
    if system_root := os.environ.get("SystemRoot"):
        child_env["SystemRoot"] = system_root
    child_env.update(
        BASH_ENV=posix(bootstrap), KEROACK_TEST_SIGNAL_DIR=posix(gate), KEROACK_TEST_SIGNAL_OWNER=""
    )
    with subprocess.Popen(
        [BASH, posix(script), *args],
        cwd=cwd,
        env=child_env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    ) as process:
        try:
            deadline = time.monotonic() + 20
            while not (gate / "ready").is_file():
                if process.poll() is not None:
                    _, stderr = process.communicate(timeout=10)
                    pytest.fail(f"Caller exited before the interruption handoff: {stderr}")
                assert time.monotonic() < deadline, "Timed out waiting for the interruption handoff"
                time.sleep(0.05)
            assert process.poll() is None, "Caller left the interruption handoff before release"
            yield
            (gate / "term").touch()
            stdout, stderr = process.communicate(timeout=10)
            assert (gate / "caught").is_file(), f"TERM did not reach the cleanup shell: {stderr}"
            assert process.returncode == returncode, stderr
            assert not stdout
        finally:
            (gate / "abort").touch()
            if process.poll() is None:
                try:
                    process.communicate(timeout=10)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.communicate(timeout=10)


def _recorded_infra_pin(root: Path) -> str:
    result = run(
        ["git", "-C", str(root), "rev-parse", ":third_party/keroack/infra"], cwd=root, check=False
    )
    return result.stdout.strip() if result.returncode == 0 else ""


def run_action(
    root: Path, environment: dict[str, str], action: str, script: str, *, act: bool
) -> subprocess.CompletedProcess[str]:
    """One of the pinned Infra's composite action scripts, as the runner (or act) calls it."""
    path = root / "third_party/keroack/infra/.github/actions" / action
    return bash(
        path / script,
        cwd=root.parent,
        env={
            "ACTION_REF": _recorded_infra_pin(root),
            **environment,
            "GITHUB_ACTION_PATH": str(path),
            "GITHUB_WORKSPACE": str(root),
            "ACT": "true" if act else "",
        },
        check=False,
    )


def github_file(path: Path) -> dict[str, str]:
    """A GITHUB_ENV or GITHUB_OUTPUT file's variables, in either of GitHub's forms: NAME=value,
    or NAME<<DELIMITER, the value's lines, then DELIMITER."""
    found: dict[str, str] = {}
    lines = iter(path.read_text(encoding="utf-8").splitlines())
    for line in lines:
        name, delimited, delimiter = line.partition("<<")
        if delimited:
            value = []
            for each in lines:
                if each == delimiter:
                    break
                value.append(each)
            found[name] = "\n".join(value)
        else:
            key, _, text = line.partition("=")
            found[key] = text
    return found


def expression(
    value: str,
    entry: dict[str, Any],
    outputs: dict[str, dict[str, str]],
    root: Path,
    action_ref: str = "",
) -> str:
    """A lane action step's expression over the entry, the root it is given and earlier steps'
    outputs, evaluated as the runner does."""
    inner = value.removeprefix("${{ ").removesuffix(" }}")
    if inner == "inputs.entry":
        return json.dumps(entry)
    if inner == "inputs.root":
        return str(root)
    if inner == "github.action_ref":
        return action_ref
    if inner == "fromJSON(inputs.entry).tests[0]":
        return next(iter(entry.get("tests", [])), "")
    if inner.startswith("fromJSON(inputs.entry)."):
        return str(entry.get(inner.removeprefix("fromJSON(inputs.entry)."), ""))
    if inner == "!fromJSON(inputs.entry).blocking":
        return str(not entry["blocking"]).lower()
    if match := re.fullmatch(r"steps\.([\w-]+)\.outputs\.([\w-]+)", inner):
        return outputs.get(match[1], {}).get(match[2], "")
    return ""


def expanded(text: str, entry: dict[str, Any], root: Path, workspace: Path) -> str:
    """A text's every expression, evaluated, the workspace's too."""
    text = text.replace("${{ github.workspace }}", str(workspace))
    return re.sub(r"\$\{\{ [^}]* \}\}", lambda match: expression(match[0], entry, {}, root), text)


def planned_lanes(
    root: Path,
    environment: dict[str, str],
    *,
    act: bool,
    trigger: str = "candidate",
    base: str = "",
) -> tuple[list[dict[str, Any]], subprocess.CompletedProcess[str]]:
    """The entries the pinned plan action gives the lane and host-lane jobs for a run's trigger
    and base."""
    output = root.parent / "plan.output"
    output.write_text("", encoding="utf-8")
    planned = run_action(
        root,
        {
            **environment,
            "KEROACK_TRIGGER": trigger,
            "KEROACK_BASE": base,
            "GITHUB_OUTPUT": str(output),
        },
        "plan",
        "plan.sh",
        act=act,
    )
    if planned.returncode != 0:
        return [], planned
    outputs = github_file(output)
    return [*json.loads(outputs["lanes"]), *json.loads(outputs["host-lanes"])], planned


def run_lane_action(
    root: Path,
    environment: dict[str, str],
    lane: str,
    *,
    act: bool,
    trigger: str = "candidate",
    base: str = "",
    workspace: Path | None = None,
) -> subprocess.CompletedProcess[str]:
    """The pinned lane action's native steps for the lane its trigger and base plan, in order,
    as the runner runs them, but for provisioning: each takes what the earlier ones wrote to
    GITHUB_ENV and the select step's outputs, and runs where its condition holds. Given another
    workspace, the action is given root; else root is the workspace, its default."""
    action = root / "third_party/keroack/infra/.github/actions/lane"
    lanes, planned = planned_lanes(root, environment, act=act, trigger=trigger, base=base)
    entry = next((each for each in lanes if each["id"] == lane), None)
    github_env = root.parent / "github.env"
    github_env.write_text("", encoding="utf-8")
    github_output = root.parent / "github.output"
    github_output.write_text("", encoding="utf-8")
    context = {
        **environment,
        "GITHUB_ACTION_PATH": str(action),
        "GITHUB_WORKSPACE": str(workspace or root),
        "GITHUB_ENV": str(github_env),
        "GITHUB_OUTPUT": str(github_output),
        "RUNNER_TEMP": str(root.parent),
        "ACT": "true" if act else "",
    }
    assert entry is not None, planned.stdout + planned.stderr
    definition = yaml.safe_load((action / "action.yaml").read_text(encoding="utf-8"))
    if workspace is None:
        given = Path(
            definition["inputs"]
            .get("root", {})
            .get("default", "")
            .replace("${{ github.workspace }}", str(root))
        )
    else:
        given = root
    steps = definition["runs"]["steps"]
    names = [step["name"] for step in steps]
    provision = names.index("Provision the lane's tools")
    first = names.index("Set the lane's environment")
    action_ref = _recorded_infra_pin(root)
    step_outputs: dict[str, dict[str, str]] = {}
    stdout, stderr = "", ""
    for index, step in enumerate([*steps[:provision], *steps[first:]]):
        condition = step.get("if", "")
        name, _, value = (
            condition.partition(" == ") if " == " in condition else condition.partition(" != ")
        )
        if condition and (
            (expression(name, entry, step_outputs, given, action_ref) == value.strip("'"))
            != (" == " in condition)
        ):
            continue
        directory = Path(
            expanded(
                step.get("working-directory", str(root.parent)), entry, given, workspace or root
            )
        )
        step_output = root.parent / f"github-{index}.output"
        step_output.write_text("", encoding="utf-8")
        result = run(
            ["bash", "-eo", "pipefail", "-c", step["run"]],
            cwd=directory,
            env={
                **context,
                **github_file(github_env),
                "GITHUB_OUTPUT": str(step_output),
                **{
                    key: expression(value, entry, step_outputs, given, action_ref)
                    for key, value in step.get("env", {}).items()
                },
            },
            check=False,
        )
        if "id" in step:
            step_outputs[step["id"]] = github_file(step_output)
        stdout, stderr = stdout + result.stdout, stderr + result.stderr
        allowed = (
            expression(step.get("continue-on-error", ""), entry, step_outputs, given, action_ref)
            == "true"
        )
        if result.returncode and not allowed:
            return subprocess.CompletedProcess(result.args, result.returncode, stdout, stderr)
    return subprocess.CompletedProcess([], 0, stdout, stderr)


def git(cwd: Path, *args: str, check: bool = True) -> subprocess.CompletedProcess[str]:
    return run(
        ["git", "-c", "init.defaultBranch=main", "-c", "protocol.file.allow=always", *args],
        cwd=cwd,
        check=check,
    )


def initialize_repository(path: Path, files: Mapping[str, str] | None = None) -> str:
    path.mkdir(parents=True)
    git(path, "init", "-q", "-b", "main")
    for relative, content in (files or {"README.md": "fixture\n"}).items():
        destination = path / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(content, encoding="utf-8", newline="\n")
    git(path, "add", "--all")
    git(path, "commit", "-q", "-m", "fixture")
    return git(path, "rev-parse", "HEAD").stdout.strip()


def commit_all(path: Path, message: str) -> str:
    git(path, "add", "--all")
    git(path, "commit", "-q", "-m", message)
    return git(path, "rev-parse", "HEAD").stdout.strip()


def fail_tar_after_extraction(directory: Path) -> None:
    tar = shutil.which("tar")
    assert tar is not None
    make_executable(
        directory / "tar",
        f'#!/bin/bash\n{shlex.quote(posix(Path(tar)))} "$@" || exit $?\n'
        'if [[ "$1" == -xf ]]; then\n'
        '  chmod a-w -- "$4/blobs" "$4/blobs/sha256" || exit $?\n'
        "  exit 2\n"
        "fi\n",
    )


def make_executable(path: Path, content: str) -> None:
    path.write_text(content, encoding="utf-8", newline="\n")
    path.chmod(path.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)


def make_native_command(path: Path, content: str) -> None:
    make_executable(path, content)
    if os.name != "nt":
        return
    if BASH is None:
        raise RuntimeError("native command fixtures require Git for Windows Bash")
    from distlib.scripts import ScriptMaker  # type: ignore[import-untyped]

    driver = (
        "#!/usr/bin/env python -I\n"
        "import subprocess\nimport sys\n"
        f"raise SystemExit(subprocess.run([{BASH!r}, {str(path)!r}, *sys.argv[1:]], "
        "check=False).returncode)\n"
    )
    with tempfile.TemporaryDirectory(prefix="native-command-", dir=path.parent) as directory:
        (Path(directory) / path.name).write_text(driver, encoding="utf-8", newline="\n")
        maker = ScriptMaker(directory, str(path.parent))
        maker.force = True
        outputs = maker.make(path.name)
    assert outputs == [str(path.absolute()) + ".exe"]
    assert Path(outputs[0]).is_file()


def parse_github_output(path: Path) -> dict[str, str]:
    output: dict[str, str] = {}
    for line in path.read_text(encoding="utf-8").splitlines():
        key, separator, value = line.partition("=")
        if separator:
            output[key] = value
    return output


def extended_length_path(path: Path) -> Path:
    if os.name != "nt":
        return path
    absolute = os.path.abspath(path)
    if absolute.startswith("\\\\?\\"):
        return Path(absolute)
    if absolute.startswith("\\\\"):
        return Path(f"\\\\?\\UNC\\{absolute[2:]}")
    return Path(f"\\\\?\\{absolute}")


_WINDOWS_NAME_SURROGATE = 0x20000000


def tree_digest(path: Path) -> str:
    digest = hashlib.sha256()

    def record(kind: bytes, relative: bytes, mode: int, payload: bytes = b"") -> None:
        fields = (kind, relative, mode.to_bytes(4, "big"), payload)
        digest.update(b"".join(len(field).to_bytes(8, "big") + field for field in fields))

    def require_same(
        entry_path: str | os.PathLike[str],
        expected: os.stat_result,
        current: os.stat_result | None = None,
        *,
        identity_only: bool = False,
        by_handle: bool = False,
    ) -> None:
        current = current or os.lstat(entry_path)
        # Windows derives the execute bits from the file extension, which an open
        # handle cannot see, so a path/handle mode difference is not a change.
        mode_mask = ~0o111 if by_handle and os.name == "nt" else ~0
        identity = (
            os.path.samestat(expected, current)
            and expected.st_mode & mode_mask == current.st_mode & mode_mask
            and getattr(expected, "st_reparse_tag", 0) == getattr(current, "st_reparse_tag", 0)
        )
        state = (expected.st_mtime_ns, expected.st_ctime_ns) == (
            current.st_mtime_ns,
            current.st_ctime_ns,
        ) and (not stat.S_ISREG(expected.st_mode) or expected.st_size == current.st_size)
        if not identity or (not identity_only and not state):
            raise RuntimeError(f"filesystem entry changed while hashing: {os.fsdecode(entry_path)}")

    def visit(
        entry_path: str | os.PathLike[str], relative: bytes, metadata: os.stat_result
    ) -> None:
        mode = stat.S_IMODE(metadata.st_mode)
        is_link = stat.S_ISLNK(metadata.st_mode)
        is_junction = (
            os.name == "nt" and getattr(metadata, "st_reparse_tag", 0) & _WINDOWS_NAME_SURROGATE
        )
        if is_link or is_junction:
            target = os.fsencode(os.readlink(entry_path))
            require_same(entry_path, metadata)
            record(b"junction" if is_junction else b"symlink", relative, mode, target)
            return
        if stat.S_ISREG(metadata.st_mode):
            with open(entry_path, "rb") as stream:
                opened = os.fstat(stream.fileno())
                require_same(entry_path, metadata, opened, identity_only=True, by_handle=True)
                require_same(entry_path, metadata)
                payload = stream.read()
                require_same(entry_path, opened, os.fstat(stream.fileno()))
            require_same(entry_path, metadata)
            record(b"file", relative, mode, payload)
            return
        if not stat.S_ISDIR(metadata.st_mode):
            raise ValueError(f"unsupported filesystem entry type: {os.fsdecode(entry_path)}")

        record(b"directory", relative, mode)
        with os.scandir(entry_path) as iterator:
            require_same(entry_path, metadata)
            children = sorted(iterator, key=lambda entry: os.fsencode(entry.name))
        require_same(entry_path, metadata)
        for child in children:
            require_same(entry_path, metadata)
            name = os.fsencode(child.name)
            child_relative = relative + b"/" + name if relative else name
            visit(child.path, child_relative, os.lstat(child.path))
            require_same(entry_path, metadata)

    record(b"format", b"", 0, b"keroack-tree-digest-v2")
    root = extended_length_path(path)
    try:
        metadata = root.lstat()
    except FileNotFoundError:
        record(b"missing", b"", 0)
        return digest.hexdigest()
    visit(root, b"", metadata)
    return digest.hexdigest()


def read_text(path: Path) -> str:
    return path.read_text(encoding="utf-8")


def write_text(path: Path, content: str) -> None:
    path.write_text(content, encoding="utf-8", newline="\n")


def read_json(path: Path) -> Any:
    return json.loads(read_text(path))


def write_json(path: Path, document: Any) -> None:
    write_text(path, f"{json.dumps(document, indent=2)}\n")


def read_yaml(path: Path) -> Any:
    return yaml.safe_load(read_text(path))


def read_toml(path: Path) -> dict[str, Any]:
    return tomllib.loads(read_text(path))


def assert_failure(
    result: subprocess.CompletedProcess[str],
    *expected_snippets: str,
    expected_code: int | None = None,
) -> None:
    if expected_code is not None:
        assert result.returncode == expected_code
    else:
        assert result.returncode != 0
    for snippet in expected_snippets:
        assert snippet in result.stderr or snippet in result.stdout


def require_executable(name: str, reason: str) -> None:
    if shutil.which(name) is not None:
        return
    if os.environ.get("GITHUB_ACTIONS") == "true" or os.environ.get("ACT") == "true":
        pytest.fail(f"required CI executable is unavailable: {name}")
    pytest.skip(reason)


def _host_engine() -> str:
    """A command that runs the engine this checkout builds: what provision/packages.sh runs,
    without the trampoline's work on every call. The trampoline builds the engine once, into
    the user's cache; the wrapper names this checkout with --infra, as the trampoline does,
    unless the caller names another."""
    engine = subprocess.run(
        ["bash", REPOSITORY_ROOT / "provision/packages.sh", "engine-path"],
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=True,
    ).stdout.strip()
    directory = Path(tempfile.mkdtemp(prefix="keroack-host-engine-"))
    atexit.register(shutil.rmtree, directory, True)
    wrapper = directory / "keroack-provision"
    infra, binary = shlex.quote(REPOSITORY_ROOT.as_posix()), shlex.quote(engine)
    wrapper.write_text(
        "#!/bin/sh\n"
        f'case ${{1-}} in --infra) exec {binary} "$@" ;; esac\n'
        f'exec {binary} --infra {infra} "$@"\n',
        encoding="utf-8",
        newline="\n",
    )
    wrapper.chmod(0o755)
    # Tests that give the trampoline a home of their own find the engine already built.
    os.environ.setdefault("KEROACK_ENGINE_CACHE", os.fspath(Path(engine).parent.parent))
    return os.fspath(wrapper)


# A copy of this conftest beside a project's own tests (the pytest-modes fixtures) has no engine.
HOST_ENGINE = _host_engine() if (REPOSITORY_ROOT / "provision" / "cmd").is_dir() else ""


def lane_confinement(
    toolchain: str,
    mode: str,
    root: Path,
    environment: Mapping[str, str],
    writable: Sequence[Path] = (),
) -> list[str]:
    """The engine's confine as the registry's row for mode says a lane runs its tests: the
    toolchain's scratch expanded from root, and the caller's own paths left writable too."""
    registry = read_toml(REPOSITORY_ROOT / "scaffold/templates/registry.toml")
    rule = next(rule for rule in registry["modes"] if rule["name"] == mode)
    definition = registry["toolchains"][toolchain]
    confine = [str(REPOSITORY_ROOT / HOST_ENGINE), "confine"]
    if rule.get("offline"):
        confine += ["--network", "off"]
    if rule.get("read-only"):
        confine.append("--read-only")
        for path in writable:
            confine += ["--writable", str(path)]
        for word in definition.get("scratch", []):
            expanded = subprocess.run(
                ["bash", "-euo", "pipefail", "-c", f'printf "%s" "{word}"'],
                cwd=root,
                env=dict(environment),
                capture_output=True,
                text=True,
                check=True,
            ).stdout
            confine += ["--writable", expanded] if expanded else []
        for variable in definition.get("temporary", []):
            confine += ["--temporary", variable]
    return [*confine, "--"]


# The files that mark a project's own part as each toolchain's, as Infra detects it.
TOOLCHAIN_FILES = {
    "python": {"pytest.ini": "[pytest]\n"},
    "dart": {"pubspec.yaml": "name: rendered\n"},
    "flutter": {"pubspec.yaml": "name: rendered\ndependencies:\n  flutter:\n    sdk: flutter\n"},
    "go": {"go.mod": "module rendered\n"},
    "rust": {"Cargo.toml": "[workspace]\n"},
    "cmake": {"CMakePresets.json": "{}\n"},
}
_RENDERED_PRE_COMMIT: dict[str, Path] = {}


def started_files(
    starter: str, platforms: str | None = None, package: str = "rendered"
) -> dict[str, str]:
    """The files that make a project's own part what starter starts, as Infra detects it: its
    toolchain's marker and its options', and the platforms an application builds for, its
    pubspec's platforms field or a file in each of its Flutter trees."""
    listed = (platforms or "").split()
    python = {"pytest.ini": "[pytest]\n"}
    package_option = {"pyproject.toml": '[tool.hatch.version]\npath = "version.py"\n'}
    images = {"docker-bake.json": '{"target": {"image": {}}}\n'}
    field = "platforms:\n" + "".join(f"  {platform}:\n" for platform in listed) if listed else ""
    flutter = f"name: {package}\ndependencies:\n  flutter:\n    sdk: flutter\n"
    return {
        "python-workspace": python,
        "python-library": python | package_option,
        "python-service": python | package_option | images,
        "dart-tui": {"pubspec.yaml": f"name: {package}\n{field}"},
        "flutter-app": {"pubspec.yaml": flutter, **{f"{name}/.gitkeep": "" for name in listed}},
        "go-module": {"go.mod": f"module {package}\n"},
        "rust-workspace": {"Cargo.toml": "[workspace]\n"},
        "cmake-project": {"CMakePresets.json": "{}\n"},
    }[starter]


def rendered_pre_commit(toolchain: str) -> Path:
    """The pre-commit configuration the engine renders for a project of the toolchain."""
    if toolchain not in _RENDERED_PRE_COMMIT:
        root = Path(tempfile.mkdtemp(prefix=f"rendered-{toolchain}-"))
        (root / ".keroack").mkdir()
        (root / ".keroack/project.toml").write_text(
            '[project]\nschema = 1\nname = "rendered"\n', encoding="utf-8"
        )
        for name, text in TOOLCHAIN_FILES[toolchain].items():
            (root / name).write_text(text, encoding="utf-8")
        rendered = subprocess.run(
            [REPOSITORY_ROOT / HOST_ENGINE, "project", "pre-commit", "--root", root],
            capture_output=True,
            text=True,
            encoding="utf-8",
            check=True,
        ).stdout
        if not re.match(
            r"# Infra renders this file from its pre-commit layers \(base, [^)]+\);\n", rendered
        ):
            raise RuntimeError(
                f"the {toolchain} fixture at {root} detects no toolchain;"
                " is TMPDIR inside a Git checkout?"
            )
        (root / ".pre-commit-config.yaml").write_text(rendered, encoding="utf-8")
        _RENDERED_PRE_COMMIT[toolchain] = root / ".pre-commit-config.yaml"
    return _RENDERED_PRE_COMMIT[toolchain]


_ISOLATED_SOURCE_PATHS = (
    # What the rendered pre-commit hooks reach in the pinned Infra.
    ".yamllint.yaml",
    ".github/zizmor.yml",
    "tools/cmd/project/run-sdk.sh",
    "install.sh",
    "provision/catalog.json",
    "provision/packages.sh",
    "provision/cmd",
    "provision/internal",
    "go.mod",
    "go.sum",
    "scaffold/agents",
    "scaffold/pre-commit",
    "tools/internal/lib/lib.sh",
    "tools/internal/lib/temporary.sh",
    "tools/cmd/project/lint-powershell.ps1",
    "tools/cmd/project/setup.sh",
    "scaffold/templates",
    ".agents/rules",
    ".agents/skills",
    ".claude/rules",
    ".qwen/rules",
    "tools/pytest/keroack_pytest_modes.py",
)


def make_isolated_source(
    parent: Path,
    name: str = "isolated infra",
    *,
    paths: Sequence[str] | None = _ISOLATED_SOURCE_PATHS,
) -> Path:
    """Commit a standalone copy of the worktree for a committed-blob renderer.

    `paths=None` snapshots every non-ignored worktree file, which is what a
    consumer project pins as its infra submodule.
    """
    source = parent / name
    arguments = ["ls-files", "-z", "--cached", "--others", "--exclude-standard"]
    if paths is not None:
        arguments += ["--", *paths]
    selected = git(REPOSITORY_ROOT, *arguments).stdout.split("\0")
    for relative in filter(None, selected):
        original = REPOSITORY_ROOT / relative
        copied = source / relative
        copied.parent.mkdir(parents=True, exist_ok=True)
        if original.is_symlink():
            copied.symlink_to(os.readlink(original))
        elif original.is_file():
            shutil.copy2(original, copied)
    git(source, "init", "-q", "-b", "main")
    git(source, "add", "--all")
    scripts = [
        relative
        for relative in selected
        if relative.endswith(".sh") and (source / relative).is_file()
    ]
    git(source, "update-index", "--chmod=+x", "--", *scripts)
    git(source, "commit", "-q", "-m", "isolated scaffold source")
    return source


def isolated_create(
    source: Path,
    destination: Path | str,
    starter: str,
    *,
    env: dict[str, str] | None = None,
    check: bool = True,
    platforms: str | None = "all",
    name: str | None = None,
):
    return run(
        [
            HOST_ENGINE,
            "--infra",
            source,
            "project",
            "create",
            "--root",
            destination.as_posix() if isinstance(destination, Path) else destination,
            "--starter",
            starter,
            *(
                ["--platforms", platforms]
                if starter in ("dart-tui", "flutter-app") and platforms is not None
                else []
            ),
            *(["--name", name] if name is not None else []),
        ],
        cwd=source,
        env=env,
        check=check,
    )


_FLEET_BUILD_TIMEOUT_SECONDS = 900.0


class GeneratedFleet:
    """Scaffolded sample projects shared by every worker of one pytest run.

    The fleet renders from an isolated source that commits the current worktree
    content, so uncommitted template edits are validated instead of silently
    losing the race against the renderer's committed-blob contract. Each starter is
    built once under the run-scoped shared temporary root: the per-artifact lock
    directory elects the builder, the finished tree is published by one atomic
    rename, and the ready marker publishes it to waiters. The projects are
    read-only shared state; a test that needs to mutate one clones it first. A
    timeout cannot prove that a builder stopped, so locks and partial trees
    remain intact for run-root cleanup.
    """

    def __init__(self, root: Path) -> None:
        self._root = root
        self._projects: dict[str, Path] = {}
        self._source: Path | None = None

    @property
    def source(self) -> Path:
        if self._source is None:
            self._source = self._obtain(
                "isolated-source",
                self._root / "isolated-source" / "isolated infra",
                lambda: make_isolated_source(self._root / "isolated-source", paths=None),
            )
        return self._source

    def project(self, starter: str) -> Path:
        if starter not in self._projects:
            self._projects[starter] = self._obtain(
                starter,
                self._root / "projects" / starter / "parent with spaces" / f"sample-{starter}",
                lambda: self._build(starter),
            )
        return self._projects[starter]

    def _obtain(self, name: str, artifact: Path, build: Callable[[], Path]) -> Path:
        ready = self._root / "ready" / f"{name}.ok"
        failure = self._root / "failed" / f"{name}.err"
        deadline = time.monotonic() + _FLEET_BUILD_TIMEOUT_SECONDS
        while not ready.is_file():
            if failure.is_file():
                pytest.fail(
                    f"generated fleet '{name}' build failed in another worker:\n"
                    f"{read_text(failure)}"
                )
            lock = self._root / "locks" / name
            built = False
            try:
                lock.mkdir(parents=True, exist_ok=False)
                built = True
            except FileExistsError:
                pass
            if built:
                try:
                    published = build()
                except BaseException as error:
                    failure.parent.mkdir(parents=True, exist_ok=True)
                    write_text(failure, f"{type(error).__name__}: {error}\n")
                    raise
                else:
                    ready.parent.mkdir(parents=True, exist_ok=True)
                    temporary = ready.with_name(f"{ready.name}.{os.getpid()}.tmp")
                    write_text(temporary, f"{tree_digest(published)}\n")
                    temporary.replace(ready)
                break
            if time.monotonic() > deadline:
                pytest.fail(
                    f"timed out waiting for the generated fleet '{name}' build; "
                    f"preserved builder state at {self._root}"
                )
            time.sleep(0.5)
        expected = read_text(ready).strip() if ready.is_file() and not ready.is_symlink() else ""
        if not re.fullmatch(r"[0-9a-f]{64}", expected):
            pytest.fail(f"generated fleet '{name}' has an invalid ready marker")
        if not artifact.is_dir() or artifact.is_symlink() or tree_digest(artifact) != expected:
            pytest.fail(f"generated fleet '{name}' does not match its ready marker")
        return artifact

    def _build(self, starter: str) -> Path:
        source = self.source
        staging = self._root / "staging" / starter
        staging.mkdir(parents=True)
        fake_sdk_bin = staging / "failing SDK commands"
        fake_sdk_bin.mkdir()
        for command in ("dart", "flutter"):
            make_executable(
                fake_sdk_bin / command,
                f"#!/bin/sh\necho '{command} must not run while scaffolding' >&2\nexit 97\n",
            )
        destination = staging / "parent with spaces" / f"sample-{starter}"
        isolated_create(
            source,
            destination,
            starter,
            env={"PATH": f"{fake_sdk_bin}{os.pathsep}{os.environ['PATH']}"},
        )
        commit_all(destination, f"scaffold {starter}")
        published_root = self._root / "projects"
        published_root.mkdir(parents=True, exist_ok=True)
        staging.rename(published_root / starter)
        return published_root / starter / "parent with spaces" / f"sample-{starter}"


@pytest.fixture(scope="session")
def fleet(
    request: pytest.FixtureRequest, tmp_path_factory: pytest.TempPathFactory
) -> GeneratedFleet:
    if BASH is None:
        # Skipping inside _build would leave a failure marker that hard-fails
        # every other worker's fleet tests, so skip every worker uniformly.
        pytest.skip("Bash is not installed")
    worker_input = getattr(request.config, "workerinput", None)
    base = tmp_path_factory.getbasetemp()
    # xdist workers sit one level below the run-scoped root, which every
    # worker therefore shares; a single-process run owns its basetemp already.
    shared_root = base.parent if worker_input is not None else base
    return GeneratedFleet(shared_root / "generated-fleet")
