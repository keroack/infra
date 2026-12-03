"""Local CI through plain act: the engine renders a checkout's act configuration in its Git
directory, which git act names act's configuration home, so act reads it as its command line and
never the machine's, under the repository's lock. A plan's act commands render it first, so any
clone runs them."""

import hashlib
import json
import os
import re
import shlex
import shutil
import signal
import subprocess
import time
from pathlib import Path

import pytest
import yaml

from conftest import (
    BASH,
    REPOSITORY_ROOT,
    git,
    initialize_repository,
    make_executable,
    outside_the_run,
    posix,
    started_files,
)

ENGINE = REPOSITORY_ROOT / "provision" / "packages.sh"
requires_bash = pytest.mark.skipif(BASH is None, reason="Bash is not installed")
requires_posix = pytest.mark.skipif(os.name == "nt", reason="git act holds a util-linux flock")


def isolate(environment: dict[str, str], home: Path) -> None:
    """Gives the engine a home of its own: no machine configuration, and its XDG folders
    there."""
    for name in [*environment]:
        if name.startswith(("XDG_", "KEROACK_CACHE_", "KEROACK_BILLABLE_")) or name in (
            "KEROACK_DOWNLOAD_CACHE",
            "KEROACK_CONFIG",
            "KEROACK_TRIGGER",
            "KEROACK_BASE",
            "KEROACK_EXECUTORS",
            "KEROACK_ACT_CGROUP_PARENT",
        ):
            del environment[name]
    for name, folder in (
        ("XDG_CONFIG_HOME", "config"),
        ("XDG_STATE_HOME", "state"),
        ("XDG_DATA_HOME", "data"),
    ):
        environment[name] = str(home / folder)
    # The prerequisites image would build with the host's real Docker; its tests opt in.
    environment["KEROACK_ACT_PREREQUISITES_IMAGE"] = "0"


# act reads $XDG_CONFIG_HOME/act/actrc (~/.config without it), ~/.actrc and ./.actrc in that
# order as its command line, one flag a line and its value after the first space, expanding
# ${NAME} from its environment, then its arguments; the fake records them as act would see them.
FAKE_ACT = """#!/usr/bin/env python3
import json, os, re, sys
if sys.argv[1:] == ["--version"]:
    print("act version 0.2.89")
    raise SystemExit(0)
home = os.environ["HOME"]
configuration = os.environ.get("XDG_CONFIG_HOME") or os.path.join(home, ".config")
words = []
for path in (os.path.join(configuration, "act", "actrc"), os.path.join(home, ".actrc"), ".actrc"):
    if not os.path.exists(path):
        continue
    for line in open(path, encoding="utf-8").read().splitlines():
        line = re.sub(r"\\$\\{(\\w+)\\}", lambda name: os.environ.get(name[1], ""), line).strip()
        if line and not line.startswith("#"):
            flag, _, value = line.partition(" ")
            words += [flag, value] if value else [flag]
with open("LOG_FILE", "w", encoding="utf-8") as log:
    log.write("\\n".join(words + sys.argv[1:]) + "\\n")
with open("LOG_FILE.env", "w", encoding="utf-8") as env_log:
    json.dump(dict(os.environ), env_log)
"""


def act_fixture(tmp_path: Path) -> tuple[Path, dict[str, str], Path]:
    """A checkout, an environment with a fake act that records what it reads, and the record."""
    checkout = tmp_path / "checkout with spaces"
    initialize_repository(checkout, {"tracked.txt": "one\n"})
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    log_file = tmp_path / "act arguments"
    make_executable(bin_dir / "act", FAKE_ACT.replace("LOG_FILE", posix(log_file)))
    environment = os.environ.copy()
    environment["PATH"] = f"{bin_dir}{os.pathsep}{environment['PATH']}"
    environment["HOME"] = str(tmp_path / "empty home")
    Path(environment["HOME"]).mkdir()
    isolate(environment, Path(environment["HOME"]))
    environment["KEROACK_CACHE_ROOT"] = posix(tmp_path / "cache")
    return checkout, environment, log_file


def configuration(checkout: Path) -> Path:
    """Where git act's configuration for a checkout with its own Git directory lies."""
    return checkout / ".git" / "keroack" / "act" / "actrc"


def cache_environment(environment: dict[str, str]) -> dict[str, object]:
    """The host's cache environment, as the engine names it."""
    result = subprocess.run(
        ["bash", str(ENGINE), "cache", "env", "--for", "host", "--format", "json"],
        env=environment,
        capture_output=True,
        text=True,
        check=True,
        timeout=120,
    )
    return json.loads(result.stdout)


def configure(
    checkout: Path, environment: dict[str, str], *arguments: str
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["bash", str(ENGINE), "act", "config", "--root", ".", *arguments, "--write"],
        cwd=checkout,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=120,
    )


def git_act(
    checkout: Path, environment: dict[str, str], *arguments: str
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        ["git", "act", *arguments],
        cwd=checkout,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=60,
    )


def configured_run(checkout: Path, environment: dict[str, str], *arguments: str) -> list[str]:
    """What act sees when git act runs it in a configured checkout."""
    rendered = configure(checkout, environment, *arguments)
    assert rendered.returncode == 0, rendered.stderr
    result = git_act(checkout, environment, "-l")
    assert result.returncode == 0, result.stderr
    return seen(checkout, environment)


def seen(checkout: Path, environment: dict[str, str]) -> list[str]:
    log_file = Path(environment["PATH"].split(os.pathsep)[0]).parent / "act arguments"
    return log_file.read_text(encoding="utf-8").splitlines()


def flags(arguments: list[str], flag: str) -> list[str]:
    return [arguments[index + 1] for index, word in enumerate(arguments) if word == flag]


def mounts(arguments: list[str]) -> list[str]:
    options = shlex.split(flags(arguments, "--container-options")[0])
    return [options[i + 1] for i, option in enumerate(options) if option == "-v"]


def job_variables(arguments: list[str]) -> dict[str, str]:
    return dict(value.split("=", 1) for value in flags(arguments, "--env"))


def runtime_keys() -> tuple[str, str]:
    """The runner image's and the catalog's keys: what a container's toolchains and hook
    environments are kept per."""
    catalog = (REPOSITORY_ROOT / "provision/catalog.json").read_bytes()
    artifact = next(
        a for a in json.loads(catalog)["artifacts"] if a["id"] == "runner-image-linux-x64"
    )
    image = artifact["url"].removeprefix("oci://")
    runner = hashlib.sha256(f"linux/amd64:{image}".encode()).hexdigest()[:16]
    return runner, hashlib.sha256(catalog).hexdigest()[:16]


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_git_act_runs_act_in_its_checkout_by_the_configuration_rendered_there(
    tmp_path: Path,
) -> None:
    """The checkout's own configuration binds it into jobs, and no checkout's .env, .secrets,
    .vars or .input nor a token reaches a job; it stays out of the repository's status."""
    checkout, environment, _ = act_fixture(tmp_path)
    rendered = configure(checkout, environment)
    assert rendered.returncode == 0, rendered.stderr
    assert Path(rendered.stdout.strip()) == configuration(checkout)

    arguments = configured_run(checkout, environment)

    assert "--bind" in arguments
    assert "--bind=false" not in arguments
    assert flags(arguments, "--secret") == ["GITHUB_TOKEN="]
    policy = Path(flags(arguments, "--env-file")[0])
    for flag in ("--env-file", "--secret-file", "--var-file", "--input-file"):
        assert Path(flags(arguments, flag)[0]) == policy
    assert policy.read_bytes() == b""
    assert git(checkout, "status", "--porcelain", "--ignored").stdout == ""
    assert git(checkout, "config", "--get", "alias.act").stdout.strip().startswith("!")


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_git_act_never_reads_the_machines_configuration(tmp_path: Path) -> None:
    """A bare act reads the machine's configuration, which another Infra may have written;
    git act runs act on its checkout's alone."""
    checkout, environment, _ = act_fixture(tmp_path)
    machine = Path(environment["XDG_CONFIG_HOME"]) / "act" / "actrc"
    machine.parent.mkdir(parents=True)
    machine.write_text("--env STALE=machine\n", encoding="utf-8")

    arguments = configured_run(checkout, environment)

    assert "--bind" in arguments
    assert "STALE" not in job_variables(arguments)


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_git_act_runs_a_self_hosted_modes_lanes_on_this_machine(tmp_path: Path) -> None:
    """A mode placed self-hosted names its runner, which act runs on this machine, outside a
    job container, as its -self-hosted platform, in a workspace of its own that the stub links
    to the checkout its configuration names."""
    checkout, environment, _ = act_fixture(tmp_path)

    arguments = configured_run(checkout, environment)

    assert "keroack-host=-self-hosted" in flags(arguments, "--platform")
    assert job_variables(arguments).get("KEROACK_CHECKOUT") == str(checkout.resolve())


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_git_act_passes_each_run_what_its_caller_varies(tmp_path: Path) -> None:
    """A run's trigger, base, billable grant, budget and ledger, and the cgroup parent a caller
    that measures its CPU names, reach act from the caller's environment; unset, each is empty.
    The run's ledger lies in the one directory the engine names, which its jobs reach at its own
    path."""
    checkout, environment, _ = act_fixture(tmp_path)
    assert configure(checkout, environment).returncode == 0
    named = cache_environment(environment).get("billable_ledgers")
    assert named, "the engine names no directory for a run's billable ledger"
    ledgers = Path(str(named))
    assert ledgers.is_dir()
    caller = {
        "KEROACK_TRIGGER": "batch",
        "KEROACK_BASE": "origin/main",
        "KEROACK_EXECUTORS": "2",
        "KEROACK_BILLABLE_TESTS": "1",
        "KEROACK_BILLABLE_BUDGET_USD": "0.25",
        "KEROACK_BILLABLE_LEDGER": str(ledgers / "run-1.json"),
        "KEROACK_ACT_CGROUP_PARENT": "coordinator-run-1.slice",
    }
    for given in (caller, {}):
        result = git_act(checkout, {**environment, **given}, "-l")
        assert result.returncode == 0, result.stderr
        arguments = seen(checkout, environment)
        variables = job_variables(arguments)
        for name in (
            "KEROACK_TRIGGER",
            "KEROACK_BASE",
            "KEROACK_EXECUTORS",
            "KEROACK_BILLABLE_TESTS",
            "KEROACK_BILLABLE_BUDGET_USD",
            "KEROACK_BILLABLE_LEDGER",
        ):
            assert variables[name] == given.get(name, ""), name
        assert f"{ledgers}:{ledgers}" in mounts(arguments)
        options = flags(arguments, "--container-options")[0]
        assert f"'--cgroup-parent={given.get('KEROACK_ACT_CGROUP_PARENT', '')}'" in options
        assert "'--shm-size=2g'" in options


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_git_act_names_each_run_apart(tmp_path: Path) -> None:
    """act names a job's container after its workflow and job name, which every consumer's stub
    shares, and Docker may still be removing a prior run's: each git act names its run anew."""
    stub = yaml.safe_load(
        (REPOSITORY_ROOT / "scaffold/templates/base/.github/workflows/quality.yaml").read_text(
            encoding="utf-8"
        )
    )
    for job in stub["jobs"].values():
        assert job["name"].endswith("${{ vars.KEROACK_RUN }}"), job["name"]
    checkout, environment, _ = act_fixture(tmp_path)
    assert configure(checkout, environment).returncode == 0
    names = []
    for _ in range(2):
        assert git_act(checkout, environment, "-l").returncode == 0
        names += [
            v for v in flags(seen(checkout, environment), "--var") if v.startswith("KEROACK_RUN=")
        ]
    assert len(names) == 2, names
    assert len(set(names)) == 2, names
    assert all(re.fullmatch(r"KEROACK_RUN= \d+", name) for name in names), names


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_git_act_holds_its_repositorys_lock(tmp_path: Path) -> None:
    """One run at a time per Git repository, in any of its linked worktrees: another finds the
    lock held and leaves at once with status 75; another repository runs meanwhile; the lock
    goes with act, however act ends."""
    checkout, environment, _ = act_fixture(tmp_path)
    linked = tmp_path / "linked checkout"
    git(checkout, "worktree", "add", "-q", "--detach", str(linked))
    for directory in (checkout, linked):
        assert configure(directory, environment).returncode == 0
    ready, release, signalled = (tmp_path / name for name in ("ready", "release", "signalled"))
    make_executable(
        tmp_path / "bin/act",
        f"""#!/bin/bash
trap 'touch "{posix(signalled)}"; exit 143' TERM
echo $$ > "{posix(ready)}.new" && mv "{posix(ready)}.new" "{posix(ready)}"
while [[ ! -e "{posix(release)}" ]]; do sleep 0.05; done
exit 37
""",
    )
    process = subprocess.Popen(
        ["git", "act", "-l"], cwd=checkout, env=environment, stdout=subprocess.PIPE, text=True
    )
    try:
        deadline = time.monotonic() + 15
        while not ready.exists():
            assert process.poll() is None, "git act exited before act ran"
            assert time.monotonic() < deadline, "act did not start"
            time.sleep(0.01)
        for contender in (checkout, linked):
            assert git_act(contender, environment, "-l").returncode == 75
        other_root = tmp_path / "other"
        other_root.mkdir()
        other, other_environment, _ = act_fixture(other_root)
        assert configure(other, other_environment).returncode == 0
        assert git_act(other, other_environment, "-l").returncode == 0
        os.kill(int(ready.read_text(encoding="utf-8")), signal.SIGTERM)
        assert process.wait(timeout=30) == 143
        assert signalled.exists()
        release.write_text("", encoding="utf-8")
        assert git_act(linked, environment, "-l").returncode == 37
    finally:
        if process.poll() is None:
            process.kill()
            process.wait(timeout=10)


@pytest.mark.heavy
@requires_bash
@pytest.mark.parametrize("change", ["policy", "configuration", "state-link"])
def test_act_config_rewrites_its_act_state_and_refuses_links(tmp_path: Path, change: str) -> None:
    checkout, environment, _ = act_fixture(tmp_path)
    configured_run(checkout, environment)
    state = next((tmp_path / "cache" / "act" / "servers").glob("*/"))
    rendered = configuration(checkout).read_text(encoding="utf-8")
    if change == "policy":
        (state / "empty-policy").write_text("AMBIENT_NAME=opaque-fixture\n", encoding="utf-8")
    elif change == "configuration":
        configuration(checkout).write_text("--review-injected-flag\n", encoding="utf-8")
    else:
        state.rename(tmp_path / "moved state")
        state.symlink_to(tmp_path / "moved state", target_is_directory=True)

    rerun = configure(checkout, environment)

    if change == "state-link":
        assert rerun.returncode != 0
        assert "act state path is symlinked" in rerun.stderr
        return
    # The engine owns these files: it writes them whole on every run.
    assert rerun.returncode == 0, rerun.stderr
    assert (state / "empty-policy").read_bytes() == b""
    assert configuration(checkout).read_text(encoding="utf-8") == rendered


@pytest.mark.heavy
@requires_bash
def test_act_config_refuses_act_configuration_beside_its_own(tmp_path: Path) -> None:
    # act reads ~/.actrc and ./.actrc too, and their options would reach jobs past any flag.
    checkout, environment, _ = act_fixture(tmp_path)
    for ambient in (Path(environment["HOME"]) / ".actrc", checkout / ".actrc"):
        ambient.write_text("# a comment is fine\n", encoding="utf-8")
        assert configure(checkout, environment).returncode == 0
        ambient.write_text("--container-options -v /:/host\n", encoding="utf-8")
        refused = configure(checkout, environment)
        assert refused.returncode != 0
        assert "must be empty or comments only" in refused.stderr
        ambient.unlink()


@pytest.mark.heavy
@requires_bash
@pytest.mark.parametrize(
    ("failed_command", "reported"),
    [
        ("--show-toplevel", "not inside a Git worktree"),
        ("--git-common-dir", "injected git failure: --git-common-dir"),
    ],
)
def test_act_config_does_not_mask_git_errors(
    tmp_path: Path, failed_command: str, reported: str
) -> None:
    checkout, environment, _ = act_fixture(tmp_path)
    real_git = shutil.which("git")
    assert real_git is not None
    make_executable(
        tmp_path / "bin/git",
        f"""#!/bin/bash
if [[ "$*" == *'{failed_command}'* ]]; then
  printf 'injected git failure: %s\\n' '{failed_command}' >&2
  exit 93
fi
exec '{real_git}' "$@"
""",
    )
    result = configure(checkout, environment)
    assert result.returncode != 0
    assert reported in result.stderr
    assert not configuration(checkout).exists()


@pytest.mark.heavy
@requires_bash
@requires_posix
@pytest.mark.parametrize("cache_name", ["cache-root", "cache with spaces", "cache's directory"])
def test_act_config_mounts_every_family_at_its_own_path(tmp_path: Path, cache_name: str) -> None:
    checkout, environment, _ = act_fixture(tmp_path)
    cache_root = tmp_path / cache_name
    environment["KEROACK_CACHE_ROOT"] = posix(cache_root)
    downloads = tmp_path / f"downloads {cache_name}"
    environment["KEROACK_DOWNLOAD_CACHE"] = posix(downloads)

    arguments = configured_run(checkout, environment)

    runner, catalog = runtime_keys()
    root = posix(cache_root)
    cargo = posix(Path(environment["XDG_STATE_HOME"]) / "keroack/infra/user-data/cargo")
    families = {
        downloads.as_posix(),
        f"{root}/uv",
        f"{root}/pub",
        f"{root}/pre-commit/runtimes/{runner}/{catalog}",
        f"{root}/ruff",
        f"{root}/generated",
        cargo,
        f"{root}/sccache",
        f"{root}/go-mod",
        f"{root}/go-build",
        f"{root}/gradle",
        f"{root}/npm",
        f"{root}/toolchains/{runner}/{catalog}",
    }
    given = mounts(arguments)
    # Each family at the host's own path, so recorded paths stay valid on both sides.
    assert {mount.split(":")[0] for mount in given if mount.count(":") == 1} >= families
    for mount in given:
        source, _, target = mount.partition(":")
        if source in families:
            assert target == source
    assert f"{root}/act/apt-lists/{runner}:/var/lib/apt/lists" in given
    assert f"{root}/act/apt-sandbox.conf:/etc/apt/apt.conf.d/99keroack-cache:ro" in given
    assert "/tmp/keroack-docker-config" in given
    variables = job_variables(arguments)
    assert variables["UV_CACHE_DIR"] == f"{root}/uv"
    assert variables["PRE_COMMIT_HOME"] == f"{root}/pre-commit/runtimes/{runner}/{catalog}"
    assert variables["XDG_DATA_HOME"] == f"{root}/toolchains/{runner}/{catalog}/data-versioned"
    assert variables["XDG_STATE_HOME"] == f"{root}/toolchains/{runner}/{catalog}/state"
    assert variables["GOCACHE"] == f"{root}/go-build"
    assert variables["CARGO_HOME"] == cargo
    assert "KEROACK_CARGO_HOME" not in variables
    assert variables["KEROACK_DOWNLOAD_CACHE"] == downloads.as_posix()
    assert variables["SCCACHE_SERVER_UDS"] == "/tmp/keroack-sccache.sock"
    assert variables["UV_PROJECT_ENVIRONMENT"] == "/tmp/keroack-uv-project"
    assert variables["UV_LINK_MODE"] == "copy"
    assert variables["PYTHONPYCACHEPREFIX"] == f"{root}/generated/python-bytecode"
    # mypy keys its cache by module name alone, so each checkout keeps its own.
    assert "MYPY_CACHE_DIR" not in variables
    assert (cache_root / "act/apt-sandbox.conf").read_text(encoding="utf-8") == (
        'APT::Sandbox::User "root";\n'
        f'Dir::Cache::Archives "{downloads.as_posix()}/apt-archives/";\n'
        'Binary::apt::APT::Keep-Downloaded-Packages "true";\n'
    )
    assert (downloads / "apt-archives/partial").is_dir()
    for family in families:
        assert Path(family).is_dir(), family


@pytest.mark.heavy
@requires_bash
@requires_posix
@pytest.mark.parametrize("how", ["flag", "configuration", "online"])
def test_act_config_offline_jobs_have_no_network_and_tools_offline(
    tmp_path: Path, how: str
) -> None:
    """Offline, by --offline or the machine's cache.offline, act runs actions from its cache
    and jobs get no network and each tool's offline switch; online, jobs keep the network."""
    checkout, environment, _ = act_fixture(tmp_path)
    if how == "configuration":
        environment["KEROACK_CACHE_OFFLINE"] = "true"

    arguments = configured_run(checkout, environment, *(["--offline"] if how == "flag" else []))

    variables = job_variables(arguments)
    if how == "online":
        assert "--network" not in arguments
        assert "--action-offline-mode" not in arguments
        assert "UV_OFFLINE" not in variables
        assert "KEROACK_OFFLINE" not in variables
        return
    assert flags(arguments, "--network") == ["none"]
    assert "--action-offline-mode" in arguments
    assert variables["UV_OFFLINE"] == "1"
    assert variables["CARGO_NET_OFFLINE"] == "true"
    assert variables["GOPROXY"] == "off"
    assert variables["KEROACK_OFFLINE"] == "1"


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_mounts_the_object_stores_a_checkout_borrows(tmp_path: Path) -> None:
    """A clone that borrows its objects (git alternates, as a CI clone of a main checkout
    does) reads them from another repository: its jobs see each borrowed store, and the
    stores those borrow, read-only at their own paths."""
    checkout, environment, _ = act_fixture(tmp_path)
    upstream = tmp_path / "main checkout"
    initialize_repository(upstream, {"tracked.txt": "one\n"})
    further = tmp_path / "further store"
    initialize_repository(further, {"tracked.txt": "one\n"})
    (upstream / ".git/objects/info/alternates").write_text(
        f"{posix(further / '.git/objects')}\n", encoding="utf-8"
    )
    (checkout / ".git/objects/info/alternates").write_text(
        f"{posix(upstream / '.git/objects')}\n", encoding="utf-8"
    )

    given = mounts(configured_run(checkout, environment))

    for store in (upstream / ".git/objects", further / ".git/objects"):
        assert f"{posix(store)}:{posix(store)}:ro" in given


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_gives_a_linked_worktree_its_repository_git_directory(tmp_path: Path) -> None:
    """A linked worktree, as a slot is, keeps its Git metadata in its repository's: its jobs use
    that directory at its own path, and see the stores its own submodules borrow read-only."""
    checkout, environment, _ = act_fixture(tmp_path)
    linked = tmp_path / "linked checkout"
    git(checkout, "worktree", "add", "-q", "--detach", posix(linked))
    own = Path(git(linked, "rev-parse", "--path-format=absolute", "--git-dir").stdout.strip())
    store = tmp_path / "submodule store"
    initialize_repository(store, {"tracked.txt": "one\n"})
    borrowing = own / "modules/lib/objects/info"
    borrowing.mkdir(parents=True)
    (borrowing / "alternates").write_text(f"{posix(store / '.git/objects')}\n", encoding="utf-8")

    arguments = configured_run(linked, environment)
    given = mounts(arguments)

    common = posix((checkout / ".git").resolve())
    borrowed = posix((store / ".git/objects").resolve())
    assert f"{common}:{common}" in given
    assert common in job_variables(arguments).get("KEROACK_HOST_DIRECTORIES", "").split(":")
    assert f"{borrowed}:{borrowed}:ro" in given
    assert git(linked, "status", "--porcelain").stdout == ""


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_keeps_one_cache_server_per_repository_across_edits(tmp_path: Path) -> None:
    checkout, environment, _ = act_fixture(tmp_path)

    def server(directory: Path, variables: dict[str, str]) -> str:
        return flags(configured_run(directory, variables), "--cache-server-path")[0]

    first = server(checkout, environment)
    (checkout / "tracked.txt").write_text("edited\n", encoding="utf-8")
    (checkout / "untracked.txt").write_text("new\n", encoding="utf-8")
    assert server(checkout, environment) == first
    git(checkout, "commit", "-qam", "edit")
    assert server(checkout, environment) == first
    state = Path(first).parent
    assert (state / "repository").read_text(encoding="utf-8").strip() == posix(
        (checkout / ".git").resolve()
    )
    # A linked worktree is the same repository; another repository has its own server.
    linked = tmp_path / "linked checkout"
    git(checkout, "worktree", "add", "-q", "--detach", posix(linked))
    assert server(linked, environment) == first
    other_root = tmp_path / "other repository"
    other_root.mkdir()
    other, other_environment, _ = act_fixture(other_root)
    other_environment["KEROACK_CACHE_ROOT"] = environment["KEROACK_CACHE_ROOT"]
    assert server(other, other_environment) != first


@pytest.mark.heavy
@requires_bash
def test_act_config_refuses_cache_storage_inside_the_checkout(tmp_path: Path) -> None:
    checkout, environment, _ = act_fixture(tmp_path)
    for inside in (checkout / "cache", checkout / ".git" / "cache"):
        result = configure(checkout, {**environment, "KEROACK_CACHE_ROOT": posix(inside)})
        assert result.returncode != 0
        assert "overlaps the checkout or its Git metadata" in result.stderr
        assert not configuration(checkout).exists()


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_shares_families_across_repositories_and_keys_runtimes(tmp_path: Path) -> None:
    first, environment, _ = act_fixture(tmp_path)
    second_root = tmp_path / "second"
    second_root.mkdir()
    second, second_environment, _ = act_fixture(second_root)
    for name in (
        "HOME",
        "XDG_CONFIG_HOME",
        "XDG_STATE_HOME",
        "XDG_DATA_HOME",
        "KEROACK_CACHE_ROOT",
    ):
        second_environment[name] = environment[name]
    shared = [
        "UV_CACHE_DIR",
        "PUB_CACHE",
        "CARGO_HOME",
        "PRE_COMMIT_HOME",
        "XDG_DATA_HOME",
        "GOCACHE",
    ]
    first_variables = job_variables(configured_run(first, environment))
    second_variables = job_variables(configured_run(second, second_environment))
    assert {name: first_variables[name] for name in shared} == {
        name: second_variables[name] for name in shared
    }


def prerequisites_fixture(
    tmp_path: Path, build_status: int = 0
) -> tuple[Path, dict[str, str], Path]:
    """A checkout whose docker knows an image once build made it, keeping each build's context.

    inspect prints the prerequisites label of the image build tagged; no other image is listed.
    """
    checkout, environment, _ = act_fixture(tmp_path)
    environment.pop("KEROACK_ACT_PREREQUISITES_IMAGE")
    calls = tmp_path / "docker calls"
    built = tmp_path / "built"
    make_executable(
        tmp_path / "bin/docker",
        f"""#!/bin/bash
printf '%s\\n' "$*" >> '{posix(calls)}'
case "$1 $2" in
  "image inspect") cat -- '{posix(built)}' 2> /dev/null ;;
  build*)
    context="${{@: -1}}"
    cp -- "$context/install.sh" '{posix(tmp_path / "install.sh")}'
    cp -- "$context/Dockerfile" '{posix(tmp_path / "Dockerfile")}'
    if [[ {build_status} == 0 ]]; then
      for word; do
        [[ $word != io.keroack.act.prerequisites=* ]] || echo "${{word#*=}}" > '{posix(built)}'
      done
    fi
    exit {build_status}
    ;;
esac
""",
    )
    return checkout, environment, calls


def platform(arguments: list[str]) -> str:
    return flags(arguments, "--platform")[0].split("=", 1)[1]


def catalog_image(identity: str) -> str:
    catalog = json.loads((REPOSITORY_ROOT / "provision/catalog.json").read_text(encoding="utf-8"))
    artifact = next(a for a in catalog["artifacts"] if a["id"] == identity)
    return artifact["url"].removeprefix("oci://")


def base_image() -> str:
    return catalog_image("runner-image-linux-x64")


@pytest.mark.heavy
@requires_bash
@requires_posix
@pytest.mark.parametrize(
    ("project", "tool"),
    [
        ("", ""),
        ("macos", ""),
        ("macos", "cloud-init"),
        ("infra", "strace"),
        ("cluster", "cloud-init"),
    ],
)
def test_act_config_preinstalls_apt_prerequisites_once_per_package_set(
    tmp_path: Path, project: str, tool: str
) -> None:
    checkout, environment, calls = prerequisites_fixture(tmp_path)
    environment["DOCKER_DEFAULT_PLATFORM"] = "linux/arm64"
    if project == "macos":
        prepare_application_consumer(checkout, platforms="macos")
        test = checkout / "test/example_test.dart"
        test.parent.mkdir()
        test.write_text("void main() {}\n", encoding="utf-8")
        if tool:
            component = checkout / "engine/go.mod"
            component.parent.mkdir()
            component.write_text("module example.com/engine\n", encoding="utf-8")
            marker = checkout / ".keroack/project.toml"
            marker.write_text(
                marker.read_text(encoding="utf-8")
                + '\n[components.engine]\npath = "engine"\nmodes = ["heavy"]\n'
                + f'[components.engine.tools]\nheavy-linux = "{tool}"\n',
                encoding="utf-8",
            )
        git(checkout, "add", "-A")
        git(checkout, "commit", "-qm", "track a macOS-only test")
        plan = [
            "bash",
            str(checkout / "third_party/keroack/infra/provision/packages.sh"),
            "project",
            "plan",
            "--root",
            ".",
        ]
        native = subprocess.run(
            [*plan, "--execution", "host", "--host", "macos"],
            cwd=checkout,
            env=environment,
            capture_output=True,
            text=True,
            timeout=120,
        )
        assert native.returncode == 0, native.stderr
        assert any(
            lane["id"] == "verify-macos" and lane["tests"]
            for lane in json.loads(native.stdout)["lanes"]
        )
        ci = subprocess.run(
            [*plan, "--execution", "act", "--host", "linux"],
            cwd=checkout,
            env=environment,
            capture_output=True,
            text=True,
            timeout=120,
        )
        assert ci.returncode == 1
        assert "holds tests and no lane runs them" in ci.stderr
    elif tool:
        prepare_application_consumer(
            checkout, "python-library" if project == "infra" else "go-module"
        )
        marker = checkout / ".keroack/project.toml"
        host_tool = "cloud-init" if tool == "strace" else "strace"
        marker.write_text(
            f'[project]\nschema = 1\nname = "{project}"\nmodes = ["heavy", "host"]\n'
            f'[project.tools]\nheavy-linux = "{tool}"\nhost = "{host_tool}"\n',
            encoding="utf-8",
        )
        git(checkout, "add", ".keroack/project.toml")
        git(checkout, "commit", "-qm", "declare the Linux witness")
        toolchain = "python" if project == "infra" else "go"
        assert [
            lane["id"]
            for lane in planned(checkout, environment)["lanes"]
            if tool in lane["capabilities"]
        ] == [f"test-{toolchain}-heavy"]

    (tmp_path / "built").write_text("stale\n", encoding="utf-8")
    doctor = ["bash", str(ENGINE), "act", "doctor", "--root", "."]
    offline = configure(checkout, environment, "--offline")
    miss = subprocess.run(
        doctor, cwd=checkout, env=environment, capture_output=True, text=True, timeout=120
    )
    assert offline.returncode == 0, (offline.stderr, miss.stderr)
    assert git_act(checkout, environment, "-l").returncode == 0
    assert platform(seen(checkout, environment)) == base_image()
    assert not (tmp_path / "install.sh").exists()

    first = configure(checkout, environment)

    assert first.returncode == 0, first.stderr
    tag = re.search(r"as (keroack\.invalid/act-prerequisites:[0-9a-f]{32})\n", first.stderr)
    assert tag, first.stderr
    assert miss.returncode == 1
    assert f"offline: missing the prerequisites image {tag[1]}\n" in miss.stdout
    assert git_act(checkout, environment, "-l").returncode == 0
    assert platform(seen(checkout, environment)) == tag[1]
    build = next(
        call for call in calls.read_text(encoding="utf-8").splitlines() if call.startswith("build")
    )
    assert "--target system" in build
    assert "--label io.keroack.cache.family=act" in build
    assert "--build-context lists=" in build
    assert "/apt-archives -t" in build
    script = (tmp_path / "install.sh").read_text(encoding="utf-8")
    noble = next(line for line in script.splitlines() if line.startswith("  noble)"))
    for package in ("libgtk-3-0t64", "libnss3", "clang", "ninja-build", "rsync", "libicu74"):
        assert f" {package} " in f" {noble} "
    for line in script.splitlines():
        if "set -- " in line:
            assert set(line.split()) & {"strace", "cloud-init"} == ({tool} if tool else set())
    common = (REPOSITORY_ROOT / "tools/cmd/images/job/install.sh").read_text(encoding="utf-8")
    assert (script.replace(f" {tool} ", " ") if tool else script) == common
    assert "--platform linux/amd64" in build
    assert "docker-ce" not in script
    dockerfile = (tmp_path / "Dockerfile").read_text(encoding="utf-8")
    assert dockerfile.startswith(
        f"# syntax={catalog_image('dockerfile-frontend-image-linux-x64')}\n"
        f"FROM {base_image()} AS system\n"
    )
    assert "--mount=type=bind,from=archives,target=/var/cache/apt/archives,rw" in dockerfile

    selected = {
        **environment,
        "KEROACK_TRIGGER": "candidate",
        "KEROACK_BASE": "HEAD",
        "KEROACK_LANE": "quality",
    }
    assert platform(configured_run(checkout, selected, "--offline")) == tag[1]
    ready = subprocess.run(doctor, cwd=checkout, env=selected, capture_output=True, text=True)

    assert f"offline: ok the prerequisites image {tag[1]}\n" in ready.stdout
    builds = calls.read_text(encoding="utf-8").splitlines()
    assert sum(call.startswith("build") for call in builds) == 1
    if project == "macos" and not tool:
        marker = checkout / ".keroack/project.toml"
        marker.write_text(
            marker.read_text(encoding="utf-8") + '\n[project.tools]\nheavy-linux = "strace"\n',
            encoding="utf-8",
        )
        refused = configure(checkout, environment)
        refused_doctor = subprocess.run(
            doctor, cwd=checkout, env=environment, capture_output=True, text=True, timeout=120
        )
        for result in (refused, refused_doctor):
            assert result.returncode == 1
            assert 'tools key "heavy-linux"' in result.stderr
        assert calls.read_text(encoding="utf-8").splitlines() == builds


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_runs_on_the_runner_image_when_prerequisites_fail_or_are_declined(
    tmp_path: Path,
) -> None:
    checkout, environment, calls = prerequisites_fixture(tmp_path, 7)
    failed = configure(checkout, environment)
    assert failed.returncode == 0, failed.stderr
    assert "the prerequisites image could not be built" in failed.stderr
    assert git_act(checkout, environment, "-l").returncode == 0
    assert platform(seen(checkout, environment)) == base_image()
    calls.unlink()
    declined = {**environment, "KEROACK_ACT_PREREQUISITES_IMAGE": "0"}
    assert platform(configured_run(checkout, declined)) == base_image()
    assert not calls.exists()


# What the quality stub's jobs run from the pinned submodule: the plan and lane actions and
# what they run, beside the engines that plan it.
ENGINE_SOURCES = ("provision/cmd", "provision/internal", "go.mod", "go.sum")

PROJECT_SOURCES = (
    ".github/actions/pin.sh",
    ".github/actions/plan/action.yaml",
    ".github/actions/plan/plan.sh",
    ".github/actions/lane/action.yaml",
    ".github/actions/provision-tools/action.yaml",
    ".github/actions/provision-tools/install.sh",
    "tools/cmd/project/run-sdk.sh",
    "scaffold/templates/registry.toml",
    "provision/packages.sh",
    "provision/catalog.json",
    "install.sh",
    "tools/internal/lib/lib.sh",
    "tools/internal/lib/temporary.sh",
)


def prepare_application_consumer(
    checkout: Path, starter: str = "dart-tui", platforms: str = "linux"
) -> str:
    """Commits a consumer of what starter starts, building for platforms, whose stub is the base
    template's quality.yaml rendered at its canonical Infra submodule pin."""
    upstream = checkout.parent / f"{checkout.name}-infra-upstream"
    sources = {
        relative: (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")
        for relative in PROJECT_SOURCES
    }
    initialize_repository(upstream, sources)
    for exe in (
        ".github/actions/pin.sh",
        ".github/actions/provision-tools/install.sh",
        "provision/packages.sh",
        "install.sh",
    ):
        (upstream / exe).chmod(0o755)
    for source in ENGINE_SOURCES:
        if (REPOSITORY_ROOT / source).is_dir():
            shutil.copytree(REPOSITORY_ROOT / source, upstream / source, dirs_exist_ok=True)
        else:
            shutil.copy2(REPOSITORY_ROOT / source, upstream / source)
    git(upstream, "add", *ENGINE_SOURCES)
    git(upstream, "commit", "-qm", "add the engine's sources")
    pin = git(upstream, "rev-parse", "HEAD").stdout.strip()
    git(
        checkout,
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
        checkout,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    workflow = checkout / ".github/workflows/quality.yaml"
    workflow.parent.mkdir(parents=True)
    rendered = (
        (REPOSITORY_ROOT / "scaffold/templates/base/.github/workflows/quality.yaml")
        .read_text(encoding="utf-8")
        .replace("__INFRA_COMMIT__", pin)
    )
    workflow.write_text(rendered, encoding="utf-8")
    marker = checkout / ".keroack/project.toml"
    marker.parent.mkdir()
    marker.write_text('[project]\nschema = 1\nname = "example-app"\n', encoding="utf-8")
    files = started_files(starter, platforms, "example_app")
    for relative, content in files.items():
        (checkout / relative).parent.mkdir(parents=True, exist_ok=True)
        (checkout / relative).write_text(content, encoding="utf-8")
    git(checkout, "add", ".github", ".keroack", ".gitmodules", *files)
    git(checkout, "commit", "-qm", "pin application workflow")
    return pin


def planned(checkout: Path, environment: dict[str, str]) -> dict:
    plan = subprocess.run(
        # The consumer's own pinned engine plans it, as its lanes' entries say.
        [
            "bash",
            str(checkout / "third_party/keroack/infra/provision/packages.sh"),
            *("project", "plan", "--root", str(checkout), "--execution", "host"),
        ],
        env=environment,
        capture_output=True,
        text=True,
        check=True,
        timeout=120,
    )
    return json.loads(plan.stdout)


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_a_plans_act_commands_run_the_committed_stub_in_any_clone(tmp_path: Path) -> None:
    """A coordinator runs a plan's local CI or one lane in a checkout nothing configured, as a
    fresh clone is: each renders its configuration, then runs the committed stub as it is
    through git act."""
    checkout, environment, _ = act_fixture(tmp_path)
    prepare_application_consumer(checkout)
    stub = checkout / ".github/workflows/quality.yaml"
    before = stub.read_bytes()
    plan = planned(checkout, environment)
    lane = next(entry for entry in plan["lanes"] if entry["job"] == "lane")
    for command, job in ((plan["commands"]["ci"], None), (lane["run"], "lane")):
        configuration(checkout).unlink(missing_ok=True)
        git(checkout, "config", "--unset-all", "alias.act", check=False)
        result = subprocess.run(
            ["bash", "-c", command],
            cwd=checkout,
            env={**environment, "KEROACK_TRIGGER": "landing"},
            capture_output=True,
            text=True,
            check=False,
            timeout=120,
        )
        assert result.returncode == 0, result.stderr
        arguments = seen(checkout, environment)
        assert "workflow_dispatch" in arguments
        assert "--json" in arguments
        assert flags(arguments, "-W") == [".github/workflows/quality.yaml"]
        assert job_variables(arguments)["KEROACK_TRIGGER"] == "landing"
        if job:
            assert flags(arguments, "--job") == ["lane"]
            assert flags(arguments, "--matrix") == [f"id:{lane['id']}"]
            # The plan keeps the lane whatever the run's trigger selects; the command's own
            # --env comes after the configuration's, as act takes the last.
            assert flags(arguments, "--env")[-1] == f"KEROACK_LANE={lane['id']}"
        else:
            assert "--job" not in arguments
    assert stub.read_bytes() == before


def test_act_honors_each_lanes_limit_at_its_step() -> None:
    """act ignores a job's timeout-minutes: the steps act runs carry their own, the lane's from
    its plan entry."""
    for path, steps in (
        (
            "scaffold/templates/base/.github/workflows/quality.yaml",
            {
                "plan": "Plan the lanes",
                "lane": "Run the lane",
                "quality": "Require every planned lane",
            },
        ),
        (
            ".github/workflows/ci.yaml",
            {
                "plan": "Plan the lanes",
                "lane": "Run the lane",
                "quality": "Require every planned lane",
            },
        ),
    ):
        workflow = yaml.safe_load((REPOSITORY_ROOT / path).read_text(encoding="utf-8"))
        for job, name in steps.items():
            step = next(step for step in workflow["jobs"][job]["steps"] if step["name"] == name)
            assert step.get("timeout-minutes") == workflow["jobs"][job]["timeout-minutes"], (
                path,
                job,
            )


@pytest.mark.heavy
@pytest.mark.parametrize(
    "workflow",
    ["scaffold/templates/base/.github/workflows/quality.yaml", ".github/workflows/ci.yaml"],
)
def test_act_runs_one_lane_job_after_the_plan_it_needs(tmp_path: Path, workflow: str) -> None:
    """A plan's commands.jobs run local CI one workflow job at a time, `--job lane` or
    `--job host-lane`: act runs that job's needs first, the plan whose matrix it reads, and no
    other lane job, as a dry run of a workflow shaped as the stub's and Infra's own shows."""
    jobs = yaml.safe_load((REPOSITORY_ROOT / workflow).read_text(encoding="utf-8"))["jobs"]
    assert jobs["lane"]["needs"] == jobs["host-lane"]["needs"] == "plan"
    shaped_jobs: dict[str, dict[str, object]] = {}
    for name, needs in (("plan", None), ("lane", "plan"), ("host-lane", "plan")):
        shaped_jobs[name] = {"runs-on": "ubuntu-24.04", "steps": [{"run": f"echo {name}"}]}
        if needs:
            shaped_jobs[name]["needs"] = needs
    shaped = {"on": "workflow_dispatch", "jobs": shaped_jobs}
    checkout = tmp_path / "checkout"
    initialize_repository(checkout, {".github/workflows/q.yaml": yaml.safe_dump(shaped)})
    home = tmp_path / "home"
    home.mkdir()
    environment = outside_the_run(os.environ)
    isolate(environment, home)
    for name in [*environment]:
        if name.startswith(("DOCKER_", "GH_", "RUNNER_")) or name in ("CI", "BASH_ENV", "ENV"):
            del environment[name]
    environment["HOME"] = str(home)
    environment["XDG_CACHE_HOME"] = str(home / "cache")
    if os.name == "nt":
        environment["USERPROFILE"] = str(home)
        environment["APPDATA"] = str(home / "appdata")
        environment["LOCALAPPDATA"] = str(home / "localappdata")
    # Disable act's background version notice request so dry-run stays offline on online hosts too.
    environment["ACT_DISABLE_VERSION_CHECK"] = "1"
    empty_policy = tmp_path / "empty-policy"
    empty_policy.write_bytes(b"")
    act = shutil.which("act")
    assert act, "act is not provisioned"
    for job, other in (("lane", "host-lane"), ("host-lane", "lane")):
        result = subprocess.run(
            [
                act,
                "-n",
                "workflow_dispatch",
                "-W",
                ".github/workflows/q.yaml",
                "--job",
                job,
                "-P",
                "ubuntu-24.04=-self-hosted",
                # In a --network none lane, act's default outbound-IP probe yields <nil> and fails
                # starting its cache server; disable it and keep daemon, actions, and files inert.
                "--no-cache-server",
                "--action-offline-mode",
                "--container-daemon-socket",
                "-",
                "--action-cache-path",
                str(home / "actions"),
                "--env-file",
                str(empty_policy),
                "--secret-file",
                str(empty_policy),
                "--var-file",
                str(empty_policy),
                "--input-file",
                str(empty_policy),
                "--secret",
                "GITHUB_TOKEN=",
            ],
            cwd=checkout,
            env=environment,
            capture_output=True,
            text=True,
            check=False,
            timeout=60,
        )
        ran = re.findall(r"\[q\.yaml/([a-z-]+)\] .*Job succeeded", result.stdout + result.stderr)
        assert (result.returncode, ran) == (0, ["plan", job]), result.stdout + result.stderr
        assert other not in ran


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_gives_jobs_a_private_directory_their_docker_daemon_sees(tmp_path: Path) -> None:
    """A checkout's jobs share a private directory with the Docker daemon that starts their
    sibling containers, at one short path in this machine's /tmp, which they name by
    KEROACK_DOCKER_TMP."""
    checkout, environment, _ = act_fixture(tmp_path)

    arguments = configured_run(checkout, environment)

    shared = Path(job_variables(arguments)["KEROACK_DOCKER_TMP"])
    assert shared.parent == Path(f"/tmp/kdt-{os.getuid()}")
    assert len(str(shared)) <= 32
    assert f"{shared}:{shared}" in mounts(arguments)
    for directory in (shared.parent, shared):
        assert directory.is_dir()
        assert not directory.is_symlink()
        assert directory.stat().st_mode & 0o777 == 0o700


@pytest.mark.heavy
@requires_bash
@requires_posix
def test_act_config_maps_canonical_submodule_refreshes_pin_rejects_defects_and_withholds_secrets(
    tmp_path: Path,
) -> None:
    """act config maps keroack/infra@<gitlink>=<checkout>, replaces the mapping on pin move,
    refuses invalid/standalone/missing consumer checkouts before state writes, and never forwards
    ambient tokens or GIT_CONFIG_* to act or host runs."""
    checkout, environment, log_file = act_fixture(tmp_path)
    pin1 = prepare_application_consumer(checkout)
    infra = checkout / "third_party/keroack/infra"
    ambient_env = {
        **environment,
        "GITHUB_DELIVERY_READ_TOKEN": "ambient-fake-secret-token",
        "GIT_CONFIG_COUNT": "1",
        "GIT_CONFIG_KEY_0": "http.extraHeader",
        "GIT_CONFIG_VALUE_0": "Authorization: basic c2VjcmV0",
    }
    arguments = configured_run(checkout, ambient_env)
    assert flags(arguments, "--local-repository") == [
        f"keroack/infra@{pin1}={posix(infra.resolve())}"
    ]
    rendered_rc = configuration(checkout).read_text(encoding="utf-8")
    act_env = json.loads(Path(f"{log_file}.env").read_text(encoding="utf-8"))
    # Simulate a self-hosted job child inheriting act's environment via git act's env -i filter.
    host_script = (
        "import json, os, subprocess; "
        "print(json.dumps({'env': dict(os.environ), "
        "'cfg': subprocess.check_output(['git', 'config', '--list'], text=True)}))"
    )
    host_child = subprocess.run(
        ["python3", "-c", host_script],
        cwd=checkout,
        env=act_env,
        capture_output=True,
        text=True,
        check=True,
    )
    host_seen = json.loads(host_child.stdout)
    for leaked in (
        "GITHUB_DELIVERY_READ_TOKEN",
        "ambient-fake-secret-token",
        "GIT_CONFIG_COUNT",
        "GIT_CONFIG_KEY_0",
        "GIT_CONFIG_VALUE_0",
        "c2VjcmV0",
    ):
        assert leaked not in rendered_rc
        assert leaked not in "\n".join(arguments)
        assert leaked not in json.dumps(act_env)
        assert leaked not in json.dumps(host_seen["env"])
        assert leaked not in host_seen["cfg"]

    upstream = checkout.parent / f"{checkout.name}-infra-upstream"
    git(upstream, "commit", "--allow-empty", "-qm", "moved pin")
    pin2 = git(upstream, "rev-parse", "HEAD").stdout.strip()
    git(infra, "fetch", "-q", posix(upstream), pin2)
    git(infra, "checkout", "-q", "--detach", pin2)
    git(checkout, "add", "third_party/keroack/infra")
    git(checkout, "commit", "-qm", "move pin")
    arguments2 = configured_run(checkout, ambient_env)
    assert flags(arguments2, "--local-repository") == [
        f"keroack/infra@{pin2}={posix(infra.resolve())}"
    ]
    assert pin1 not in configuration(checkout).read_text(encoding="utf-8")

    # Standalone .git directory and dirty checkout are refused before writing actrc.
    store = checkout / ".git/modules/keroack/infra"
    standalone = tmp_path / "standalone-git"
    shutil.copytree(store, standalone)
    (infra / ".git").unlink()
    shutil.copytree(standalone, infra / ".git")
    git(infra, "config", "--unset", "core.worktree")
    configuration(checkout).unlink()
    bad_standalone = configure(checkout, environment)
    assert bad_standalone.returncode != 0
    assert "registered keroack/infra submodule Git directory" in bad_standalone.stderr
    assert not configuration(checkout).exists()

    # Restore pointer, then check wrong-HEAD, dirty and missing checkout refusals.
    shutil.rmtree(infra / ".git")
    (infra / ".git").write_text("gitdir: ../../../.git/modules/keroack/infra\n", encoding="utf-8")
    git(infra, "config", "core.worktree", str(infra))
    git(infra, "checkout", "-q", "--detach", pin1)
    bad_head = configure(checkout, environment)
    assert bad_head.returncode != 0
    assert "not checked out at its recorded gitlink" in bad_head.stderr
    assert not configuration(checkout).exists()

    git(infra, "checkout", "-q", "--detach", pin2)
    (infra / "untracked.txt").write_text("dirty\n", encoding="utf-8")
    bad_dirty = configure(checkout, environment)
    assert bad_dirty.returncode != 0
    assert "holds changes its commit does not" in bad_dirty.stderr
    assert not configuration(checkout).exists()

    shutil.rmtree(infra)
    bad_missing = configure(checkout, environment)
    assert bad_missing.returncode != 0
    assert not configuration(checkout).exists()
