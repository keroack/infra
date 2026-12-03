import os
import queue
import shlex
import shutil
import subprocess
import threading
from pathlib import Path

import pytest

from catalog_json import load_catalog, package
from conftest import (
    BASH,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    commit_all,
    git,
    initialize_repository,
    make_executable,
    posix,
    read_text,
    run,
    tree_digest,
    write_text,
)

ENVRC = REPOSITORY_ROOT / ".envrc"
TEMPLATE_ENVRC = REPOSITORY_ROOT / "scaffold" / "templates" / "base" / ".envrc"
ADAPTER = REPOSITORY_ROOT / "scaffold" / "templates" / "base" / ".agents" / "hooks" / "run.sh"
LIBRARY = "tools/cmd/project/use-keroack.sh"
DIRENV_VERSION = package(load_catalog(), "direnv")["pin"]

requires_bash = pytest.mark.skipif(BASH is None, reason="Bash is not installed")

# direnv evaluates .envrc from the directory holding it with its stdlib in scope; these
# reproduce what the stub, the library and the engine's script call, PATH_add's order included.
STDLIB = """
watch_file() { :; }
log_status() { printf 'status=%s\\n' "$*"; }
PATH_add() { local i; for ((i = $#; i > 0; i--)); do PATH="${!i}:$PATH"; done; export PATH; }
source_env() { pushd "${1%/*}" > /dev/null && . "./${1##*/}"; popd > /dev/null; }
use() { "use_$1" "${@:2}"; }
"""


def _stub(path: Path, content: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    make_executable(path, content)


def _infra(root: Path, version: str = "v1.2.3\n") -> Path:
    """An Infra checkout in its own form: a repository whose commit holds its .envrc, the hook
    adapter, its marker, the library, version.txt and an engine fixture with no packages."""
    initialize_repository(
        root,
        {
            ".envrc": read_text(ENVRC),
            ".agents/hooks/run.sh": read_text(ADAPTER),
            ".keroack/project.toml": '[project]\nid = "keroack-infra"\n',
            LIBRARY: read_text(REPOSITORY_ROOT / LIBRARY),
            "version.txt": version,
        },
    )
    _package_fixture(root, "")
    commit_all(root, "engine fixture")
    return root


def _project(tmp_path: Path, venv: bool = False) -> Path:
    """Infra's own checkout; a test commits its engine fixture before loading, and the venv stays
    untracked."""
    project = _infra(tmp_path / "direnv project with spaces")
    if venv:
        write_text(project / ".git" / "info" / "exclude", ".venv/\n")
        _stub(project / ".venv" / "bin" / "python", "#!/bin/bash\nexit 0\n")
    return project


def _library(root: Path) -> None:
    """The direnv library, as an Infra checkout at root holds it."""
    target = root / LIBRARY
    if not target.exists():
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPOSITORY_ROOT / LIBRARY, target)


def _package_fixture(root: Path, packages: str) -> Path:
    """The engine of the Infra checkout at root: the packages' part of its script from the
    packages.direnv of the project root it is given, or else from its own commit's, then the
    project's own part from the real engine, which sees nothing installed."""
    _library(root)
    provision = root / "provision"
    provision.mkdir(parents=True, exist_ok=True)
    write_text(provision / "catalog.json", "{}\n")
    write_text(root / "install.sh", "fixture\n")
    payload = provision / "packages.direnv"
    write_text(payload, packages)
    engine = shlex.quote(posix(REPOSITORY_ROOT / HOST_ENGINE))
    write_text(
        provision / "packages.sh",
        "#!/bin/bash\n"
        '[[ $# == 6 && "$1 $2 $3 $4 $5" == "env --format direnv --cache --root" ]] || exit 90\n'
        '[[ -z "${PACKAGE_CALLS-}" ]] || printf "%s\\n" "$*" >> "$PACKAGE_CALLS"\n'
        '[[ "${PACKAGE_STATUS:-0}" == 0 ]] || exit "$PACKAGE_STATUS"\n'
        'payload="$6/packages.direnv"\n'
        '[[ -f "$payload" ]] || payload="${BASH_SOURCE[0]%/*}/packages.direnv"\n'
        'cat -- "$payload"\n'
        "exec env -u XDG_STATE_HOME -u XDG_DATA_HOME -u XDG_CACHE_HOME -u XDG_CONFIG_HOME "
        f'HOME="${{EMPTY_HOME:?}}" {engine} env --format direnv --root "$6"\n',
    )
    return payload


def _java(managed: Path) -> str:
    """The packages' part of the engine's script, for one installed package."""
    quoted = shlex.quote(posix(managed))
    return f"export JAVA_HOME={quoted}\nPATH_add {quoted}\n"


def _package_state(
    project: Path, *, before: str = "", after: str = "", status: str = "0", calls: str = ""
) -> dict[str, str]:
    driver = STDLIB + "unset JAVA_HOME PROJECT_VERSION\n" + before + "\n. ./.envrc\n" + after
    driver += """
printf 'java=%s\\n' "${JAVA_HOME-unset}"
printf 'version=%s\\n' "${PROJECT_VERSION-unset}"
printf 'virtual_env=%s\\n' "${VIRTUAL_ENV-unset}"
printf 'root=%s\\n' "$PWD"
printf 'path=%s\\n' "$PATH"
"""
    empty = project.parent / "empty home"
    empty.mkdir(exist_ok=True)
    result = run(
        [BASH or "bash", "--noprofile", "--norc", "-c", driver],
        cwd=project,
        env={
            "PACKAGE_STATUS": status,
            "VIRTUAL_ENV": "",
            "PACKAGE_CALLS": calls,
            "EMPTY_HOME": posix(empty),
        },
    )
    state = dict(line.split("=", 1) for line in result.stdout.splitlines() if "=" in line)
    return {**state, "stderr": result.stderr}


def test_root_and_template_are_stubs_of_the_one_library() -> None:
    root, template = read_text(ENVRC), read_text(TEMPLATE_ENVRC)
    # Each asks the hook adapter for the selected commit's view and loads its library.
    code = (
        "if keroack=\"$(BASH_ENV='' /bin/bash .agents/hooks/run.sh view)\""
        " && [[ -n $keroack ]]; then\n",
        '  source_env "$keroack/tools/cmd/project/use-keroack.sh" && use keroack\n',
    )

    for stub in (root, template):
        assert all(line in stub for line in code), stub
        assert "third_party" not in stub
        assert len([line for line in stub.splitlines() if not line.startswith("#")]) <= 8


@pytest.mark.parametrize(
    ("relative", "opening"),
    [
        (
            relative,
            "# Native gap: direnv needs a sourceable bridge to the engine's environment "
            "and watch records.\n" + trailing,
        )
        for relative, trailing in (
            (".envrc", ""),
            ("scaffold/templates/base/.envrc", ""),
            (LIBRARY, "# shellcheck shell=bash\n"),
        )
    ]
    + [
        (
            "tools/cmd/project/setup.sh",
            "#!/bin/bash\n"
            "# Native gap: the engine does not orchestrate project provisioning, "
            "dependency sync and hook installation.\n",
        )
    ],
    ids=["root-direnv", "consumer-direnv", "direnv-bridge", "shared-setup"],
)
def test_environment_and_setup_open_with_native_gap_reasons(relative: str, opening: str) -> None:
    assert read_text(REPOSITORY_ROOT / relative).startswith(opening)


def test_the_library_is_stdlib_calls_around_one_engine_script() -> None:
    library = read_text(REPOSITORY_ROOT / LIBRARY)
    assert len(library.splitlines()) <= 30
    assert library.count("env --format direnv --cache --root") == 1
    # It checks no location or link and watches nothing: a view is the commit's files.
    for removed in ("cygpath", "shims", "mapfile", "pip", "third_party", "watch_file", "-L"):
        assert removed not in library, removed


@pytest.mark.heavy
@requires_bash
def test_the_library_evaluates_the_engines_script_from_the_project_root(tmp_path: Path) -> None:
    project = _project(tmp_path, venv=True)
    managed = project / "packages with spaces"
    managed.mkdir()
    _package_fixture(project, _java(managed))
    commit_all(project, "packages")
    calls = tmp_path / "engine calls.txt"

    state = _package_state(project, calls=posix(calls))

    assert read_text(calls).splitlines() == [f"env --format direnv --cache --root {state['root']}"]
    assert state["java"] == posix(managed)
    assert state["version"] == "v1.2.3"
    assert state["virtual_env"] == f"{state['root']}/.venv"
    # The venv outranks the packages, which outrank the shell's own entries.
    assert state["path"].split(":")[:2] == [f"{state['root']}/.venv/bin", posix(managed)]
    # Project lines after the stub keep the last word.
    state = _package_state(project, after='export JAVA_HOME=consumer; PATH_add "$PWD/consumer"\n')
    assert state["java"] == "consumer"
    assert state["path"].startswith(f"{state['root']}/consumer:")


@pytest.mark.heavy
@requires_bash
def test_a_failed_engine_reports_what_to_run_and_exports_nothing(tmp_path: Path) -> None:
    project = _project(tmp_path, venv=True)
    managed = project / "managed"
    managed.mkdir()
    _package_fixture(project, _java(managed))
    commit_all(project, "packages")

    state = _package_state(project, status="7")

    assert "package defaults unavailable" in state["status"]
    assert (state["java"], state["version"], state["virtual_env"]) == ("unset", "unset", "")
    assert posix(managed) not in state["path"].split(":")


@pytest.mark.heavy
@requires_bash
def test_the_engine_runs_without_startup_or_extra_env_files(tmp_path: Path) -> None:
    project = _project(tmp_path)
    for name in (".env", ".envrc.local"):
        write_text(project / name, "touch extra-file-loaded\n")
    startup = project / "shell-startup.sh"
    write_text(startup, "touch startup-loaded\n")

    state = _package_state(project, before=f"export BASH_ENV={shlex.quote(posix(startup))}")

    assert state["version"] == "v1.2.3"
    assert not (project / "extra-file-loaded").exists()
    assert not (project / "startup-loaded").exists()


@pytest.mark.heavy
@requires_bash
@pytest.mark.parametrize(
    "change", ["library", "launcher", "provision", "edited-library", "edited-engine"]
)
def test_the_working_tree_of_infra_is_never_loaded(tmp_path: Path, change: str) -> None:
    project = _project(tmp_path)
    managed = project / "managed"
    managed.mkdir()
    _package_fixture(project, _java(managed))
    commit_all(project, "packages")
    library, launcher = project / LIBRARY, project / "provision" / "packages.sh"
    library_ran, engine_ran = tmp_path / "library ran", tmp_path / "engine ran"

    def planted(path: Path, sentinel: Path) -> str:
        """The file with a line after its first that creates the sentinel."""
        first, rest = read_text(path).split("\n", 1)
        return f"{first}\ntouch {shlex.quote(posix(sentinel))}\n{rest}"

    if change == "library":
        target = library.with_name("unsafe.sh")
        library.rename(target)
        write_text(target, f"touch {shlex.quote(posix(library_ran))}\n")
        library.symlink_to(target.name)
    elif change == "launcher":
        launcher.rename(launcher.with_name("real packages.sh"))
        launcher.symlink_to("real packages.sh")
    elif change == "provision":
        provision = project / "provision"
        provision.rename(project / "real provision")
        provision.symlink_to("real provision", target_is_directory=True)
    elif change == "edited-library":
        write_text(library, planted(library, library_ran))
    else:
        write_text(launcher, planted(launcher, engine_ran))

    state = _package_state(project)

    # HEAD's library and engine load, from its view; nothing of the working tree runs.
    assert (state["java"], state["version"]) == (posix(managed), "v1.2.3")
    assert not library_ran.exists()
    assert not engine_ran.exists()


def _consumer_project(tmp_path: Path) -> tuple[Path, Path]:
    source = tmp_path / "infra source"
    initialize_repository(source)
    managed = tmp_path / "installed jdk"
    managed.mkdir()
    _package_fixture(source, _java(managed))
    commit_all(source, "fixture package environment")
    project = tmp_path / "direnv project with spaces"
    initialize_repository(
        project,
        {
            ".envrc": read_text(TEMPLATE_ENVRC),
            ".agents/hooks/run.sh": read_text(ADAPTER),
            "version.txt": "v1.2.3\n",
        },
    )
    git(
        project,
        "submodule",
        "add",
        "--name",
        "keroack/infra",
        posix(source),
        "third_party/keroack/infra",
    )
    git(
        project,
        "config",
        "-f",
        ".gitmodules",
        "submodule.keroack/infra.url",
        "https://github.com/keroack/infra.git",
    )
    commit_all(project, "fixture pinned infra")
    return project, managed


@pytest.mark.heavy
@requires_bash
@pytest.mark.parametrize(
    "condition",
    [
        "clean",
        "moved-checkout",
        "staged-pin",
        "modified",
        "edited-library",
        "symlink",
        "missing",
        "absent",
        "linked-entry",
    ],
)
def test_consumer_loads_infra_packages_without_changing_the_checkout(
    tmp_path: Path, condition: str
) -> None:
    project, managed = _consumer_project(tmp_path)
    infra = project / "third_party" / "keroack" / "infra"
    helper, payload = infra / LIBRARY, infra / "provision" / "packages.direnv"
    unsafe = f"touch {shlex.quote(posix(tmp_path / 'unsafe-loader-ran'))}\n"
    other = tmp_path / "other jdk"
    other.mkdir()
    if condition in ("moved-checkout", "staged-pin"):
        write_text(payload, _java(other))
        commit_all(infra, "another payload")
    if condition == "staged-pin":
        git(project, "add", "third_party/keroack/infra")
    elif condition == "modified":
        write_text(payload, _java(other))
    elif condition == "edited-library":
        write_text(helper, unsafe + read_text(helper))
    elif condition == "symlink":
        target = helper.with_name("unsafe.sh")
        helper.rename(target)
        write_text(target, unsafe + read_text(target))
        helper.symlink_to(target.name)
    elif condition == "missing":
        helper.unlink()
    elif condition == "absent":
        shutil.rmtree(infra)
    elif condition == "linked-entry":
        # The recorded commit's entry is a committed link to a script outside the project.
        outside = tmp_path / "outside packages.sh"
        write_text(outside, "#!/bin/bash\n" + unsafe)
        entry = infra / "provision" / "packages.sh"
        entry.unlink()
        entry.symlink_to(outside)
        commit_all(infra, "a linked entry")
        git(project, "add", "third_party/keroack/infra")
    # The digest leaves the Git directory aside, which keeps the view loading makes.
    before = {path.name: tree_digest(path) for path in project.iterdir() if path.name != ".git"}

    state = _package_state(project)

    if condition == "linked-entry":
        # The adapter refuses the view it named, and nothing of it loads.
        assert (state["java"], state["version"]) == ("unset", "unset")
        assert "holds no provision/packages.sh" in state["stderr"]
    else:
        # The commit the index records loads, whatever the pin's checkout holds.
        assert state["java"] == posix(other if condition == "staged-pin" else managed)
        assert state["version"] == "v1.2.3"
    assert not (tmp_path / "unsafe-loader-ran").exists()
    after = {path.name: tree_digest(path) for path in project.iterdir() if path.name != ".git"}
    assert after == before


@pytest.mark.heavy
@requires_bash
@pytest.mark.parametrize("pin", ["fresh-clone", "deinitialized"])
def test_the_stub_reports_until_the_submodule_appears_then_loads(tmp_path: Path, pin: str) -> None:
    project, managed = _consumer_project(tmp_path)
    if pin == "deinitialized":
        # The pin's checkout is emptied; the store keeps the recorded commit, which loads.
        git(project, "submodule", "deinit", "-q", "--force", "third_party/keroack/infra")
        assert not (project / "third_party" / "keroack" / "infra" / LIBRARY).exists()
        state = _package_state(project)
        assert (state["java"], state["version"]) == (posix(managed), "v1.2.3")
        return
    clone = tmp_path / "fresh clone"
    git(tmp_path, "clone", "-q", posix(project), posix(clone))

    state = _package_state(clone)
    assert "run 'git submodule update --init --recursive'" in state["status"]
    assert (state["java"], state["version"]) == ("unset", "unset")
    assert not (clone / ".git" / "modules").exists()

    source = tmp_path / "infra source"
    git(
        clone,
        "-c",
        f"url.{posix(source)}.insteadOf=https://github.com/keroack/infra.git",
        "-c",
        "protocol.file.allow=always",
        "submodule",
        "update",
        "--init",
        "-q",
    )
    state = _package_state(clone)
    assert (state["java"], state["version"]) == (posix(managed), "v1.2.3")


def _verified_direnv() -> Path:
    executable = shutil.which("direnv")
    if executable is None:
        pytest.fail(f"direnv {DIRENV_VERSION} is required")
    result = subprocess.run(
        [executable, "version"],
        cwd=REPOSITORY_ROOT,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=10,
    )
    assert result.returncode == 0
    assert result.stdout.strip() == DIRENV_VERSION
    return Path(executable).resolve()


def _write_watched_version(path: Path, value: str) -> None:
    previous_time = path.stat().st_mtime_ns if path.exists() else 0
    write_text(path, value)
    _advance_watch(path, previous_time)


def _advance_watch(path: Path, previous_time: int = 0) -> None:
    current = path.stat()
    watched_time = max(previous_time, current.st_mtime_ns, current.st_ctime_ns) + 2_000_000_000
    os.utime(path, ns=(watched_time, watched_time))


def _send(shell: subprocess.Popen[str], command: str) -> None:
    if shell.poll() is not None:
        pytest.fail(f"persistent direnv shell exited with {shell.returncode}")
    assert shell.stdin is not None
    shell.stdin.write(command + "\n")
    shell.stdin.flush()


def _read_state(output_queue: queue.Queue[str | None], label: str) -> tuple[str, str, list[str]]:
    output: list[str] = []
    prefix = f"STATE|{label}|"
    while True:
        try:
            stripped = output_queue.get(timeout=10)
        except queue.Empty:
            pytest.fail(f"persistent direnv shell timed out before {label}: {output}")
        if stripped is None:
            pytest.fail(f"persistent direnv shell exited before {label}: {output}")
        output.append(stripped)
        if stripped.startswith(prefix):
            _, _, version, virtual_env = stripped.split("|", maxsplit=3)
            return version, virtual_env, output


def _request_state(
    shell: subprocess.Popen[str], output_queue: queue.Queue[str | None], label: str
) -> tuple[str, str, list[str]]:
    command = f'printf \'STATE|{label}|%s|%s\\n\' "${{PROJECT_VERSION-}}" "${{VIRTUAL_ENV-}}"'
    _send(shell, command)
    return _read_state(output_queue, label)


def _request_package_state(
    shell: subprocess.Popen[str], output_queue: queue.Queue[str | None], label: str
) -> tuple[str, str, list[str]]:
    _send(shell, f'printf \'STATE|{label}|%s|%s\\n\' "${{JAVA_HOME-unset}}" "$PATH"')
    return _read_state(output_queue, label)


@pytest.mark.heavy
@requires_bash
def test_real_direnv_reloads_versions_across_linked_worktrees(tmp_path: Path) -> None:
    direnv = _verified_direnv()
    main = tmp_path / "main checkout with spaces"
    sibling = tmp_path / "sibling checkout with spaces"
    submodule = sibling / "third_party" / "project submodule with spaces"
    # Its store lies below a directory named keroack-hook, as the stub's views do.
    primary_consumer, consumer_managed = _consumer_project(
        tmp_path / "keroack-hook" / "verified consumer"
    )
    consumer = tmp_path / "linked consumer with spaces"
    git(primary_consumer, "worktree", "add", "--detach", posix(consumer), "HEAD")
    initial_consumer = tree_digest(consumer)
    state = _package_state(consumer)
    # Until the linked worktree has its submodule, the stub only reports what to run.
    assert state["java"] == "unset"
    assert state["version"] == "unset"
    assert "run 'git submodule update --init --recursive'" in state["status"]
    assert tree_digest(consumer) == initial_consumer
    source = primary_consumer.parent / "infra source"
    # The stub, adapter, marker, library and engine are committed, so the linked worktree checks
    # them out; the payload that changes between prompts is the project root's.
    _infra(main)
    git(main, "worktree", "add", "--detach", posix(sibling), "HEAD")
    write_text(sibling / "version.txt", "v2.3.4\n")
    managed = main / "installed package"
    managed.mkdir()
    payload = main / "packages.direnv"
    watched = f"watch_file {shlex.quote(posix(payload))}\n"
    write_text(payload, watched + _java(managed))
    submodule_source = _infra(tmp_path / "submodule source with spaces", "v3.4.5\n")
    git(
        sibling,
        "submodule",
        "add",
        "-q",
        posix(submodule_source),
        "third_party/project submodule with spaces",
    )

    if os.name == "nt":
        _stub(sibling / ".venv" / "Scripts" / "python.exe", "#!/bin/bash\nexit 0\n")
    else:
        for name in ("python", "python3"):
            _stub(sibling / ".venv" / "bin" / name, "#!/bin/bash\nexit 0\n")
    sibling_venv = posix(sibling / ".venv")
    write_text(sibling / ".venv" / "pyvenv.cfg", "version_info = 3.14\n")

    home = tmp_path / "disposable home with spaces"
    environment = {
        name: os.environ[name]
        for name in ("PATH", "PATHEXT", "SYSTEMROOT", "TEMP", "TMP", "TMPDIR", "WINDIR")
        if name in os.environ
    }
    environment.update(
        {
            "DIRENV_BIN": posix(direnv),
            "DIRENV_LOG_FORMAT": "%s",
            "HOME": posix(home),
            "EMPTY_HOME": posix(home / "nothing installed"),
            "NO_COLOR": "1",
            "XDG_CACHE_HOME": posix(home / "cache"),
            "XDG_CONFIG_HOME": posix(home / "config"),
            "XDG_DATA_HOME": posix(home / "data"),
            "XDG_STATE_HOME": posix(home / "state"),
        }
    )
    (home / "nothing installed").mkdir(parents=True)
    shell = subprocess.Popen(
        [BASH or "bash", "--noprofile", "--norc"],
        cwd=tmp_path,
        env=environment,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
        text=True,
        encoding="utf-8",
        errors="replace",
    )
    output_queue: queue.Queue[str | None] = queue.Queue()

    def collect_output() -> None:
        assert shell.stdout is not None
        for line in shell.stdout:
            output_queue.put(line.rstrip("\n"))
        output_queue.put(None)

    reader = threading.Thread(target=collect_output, daemon=True)
    reader.start()
    observed_output: list[str] = []
    try:
        _send(shell, 'eval "$("$DIRENV_BIN" hook bash)"')

        _send(shell, f"cd -- {shlex.quote(posix(main))}")
        _send(shell, '"$DIRENV_BIN" allow .')
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "main")
        observed_output.extend(output)
        assert (version, virtual_env) == ("v1.2.3", "")

        java, package_path, output = _request_package_state(shell, output_queue, "packages")
        observed_output.extend(output)
        assert java == posix(managed)
        assert package_path.replace("\\", "/").split(os.pathsep)[0] == posix(managed)

        _write_watched_version(payload, watched)
        _send(shell, "_direnv_hook")
        java, package_path, output = _request_package_state(shell, output_queue, "removed-package")
        observed_output.extend(output)
        assert java == "unset"
        assert posix(managed) not in package_path.replace("\\", "/").split(os.pathsep)

        _write_watched_version(payload, watched + "log_status 'package defaults unavailable'\n")
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "rejected-state")
        observed_output.extend(output)
        assert java == "unset"

        _write_watched_version(payload, watched + _java(managed))
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "reinstalled-package")
        observed_output.extend(output)
        assert java == posix(managed)

        _write_watched_version(main / "version.txt", "v1.2.30\n")
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "reload")
        observed_output.extend(output)
        assert (version, virtual_env) == ("v1.2.30", "")

        _write_watched_version(main / "version.txt", "1.2.30\n")
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "invalid")
        observed_output.extend(output)
        assert (version, virtual_env) == ("", "")

        _write_watched_version(main / "version.txt", "v1.2.3\0\n")
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "nul")
        observed_output.extend(output)
        assert (version, virtual_env) == ("", "")

        (main / "version.txt").unlink()
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "missing")
        observed_output.extend(output)
        assert (version, virtual_env) == ("", "")

        _send(shell, f"cd -- {shlex.quote(posix(sibling))}")
        _send(shell, '"$DIRENV_BIN" allow .')
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "sibling")
        observed_output.extend(output)
        assert (version, virtual_env) == ("v2.3.4", sibling_venv)
        java, package_path, output = _request_package_state(shell, output_queue, "sibling-packages")
        observed_output.extend(output)
        assert java == "unset"
        assert posix(managed) not in package_path.replace("\\", "/").split(os.pathsep)

        _write_watched_version(sibling / "version.txt", "invalid\n")
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "invalid-venv")
        observed_output.extend(output)
        assert (version, virtual_env) == ("", sibling_venv)

        _send(shell, f"cd -- {shlex.quote(posix(submodule))}")
        _send(shell, '"$DIRENV_BIN" allow .')
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "submodule")
        observed_output.extend(output)
        assert (version, virtual_env) == ("v3.4.5", "")

        # A fresh linked worktree reports what to run, and loads at the next prompt once its
        # store appears.
        _send(shell, f"cd -- {shlex.quote(posix(consumer))}")
        _send(shell, '"$DIRENV_BIN" allow .')
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "fresh-worktree")
        observed_output.extend(output)
        assert java == "unset"
        assert any("run 'git submodule update --init --recursive'" in line for line in output)
        git(
            consumer,
            "-c",
            f"url.{posix(source)}.insteadOf=https://github.com/keroack/infra.git",
            "submodule",
            "update",
            "--init",
        )
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "verified-consumer")
        observed_output.extend(output)
        assert java == posix(consumer_managed)

        infra_path = "third_party/keroack/infra"
        infra = consumer / infra_path
        recorded = git(infra, "rev-parse", "HEAD").stdout.strip()
        store = Path(git(infra, "rev-parse", "--absolute-git-dir").stdout.strip())
        # The pin moves as setup.sh bump moves it: its checkout and the gitlink.
        moved_managed = tmp_path / "moved package"
        moved_managed.mkdir()
        write_text(source / "provision" / "packages.direnv", _java(moved_managed))
        moved = commit_all(source, "another payload")
        head_time = (store / "HEAD").stat().st_mtime_ns
        git(infra, "fetch", "-q", posix(source), moved)
        git(infra, "checkout", "-q", "--detach", moved)
        git(consumer, "add", infra_path)
        _advance_watch(store / "HEAD", head_time)
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "pin-move")
        observed_output.extend(output)
        assert java == posix(moved_managed)

        # Nothing of the pin's working tree is watched or loaded.
        library = infra / LIBRARY
        _write_watched_version(library, read_text(library) + "# edited\n")
        _write_watched_version(infra / "provision" / "packages.direnv", _java(tmp_path / "edited"))
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "edited-pin")
        observed_output.extend(output)
        assert not any("loading " in line for line in output), output
        assert java == posix(moved_managed)

        library.unlink()
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "removed-library")
        observed_output.extend(output)
        assert java == posix(moved_managed)

        # Both stores already hold both commits. Only the current worktree's index changes.
        git(primary_consumer / infra_path, "fetch", "-q", posix(source), moved)
        for checkout, store_head, old_package, selected, new_package in (
            (consumer, moved, moved_managed, recorded, consumer_managed),
            (primary_consumer, recorded, consumer_managed, moved, moved_managed),
        ):
            _send(shell, f"cd -- {shlex.quote(posix(checkout))}")
            _send(shell, '"$DIRENV_BIN" allow .')
            _send(shell, "_direnv_hook")
            java, _, output = _request_package_state(shell, output_queue, "before-staging")
            observed_output.extend(output)
            assert java == posix(old_package)

            index, store = map(
                Path,
                git(
                    checkout,
                    "rev-parse",
                    "--path-format=absolute",
                    "--git-path",
                    "index",
                    "--git-path",
                    "modules/keroack/infra",
                ).stdout.splitlines(),
            )
            head_files = [store / "HEAD", store / "logs" / "HEAD"]
            head_state = [(path.read_bytes(), path.stat().st_mtime_ns) for path in head_files]
            for pin in (selected, "1" * len(recorded), selected):
                index_time = index.stat().st_mtime_ns
                git(checkout, "update-index", "--cacheinfo", f"160000,{pin},{infra_path}")
                _advance_watch(index, index_time)
                _send(shell, "_direnv_hook")
                java, _, output = _request_package_state(shell, output_queue, "staged-gitlink")
                observed_output.extend(output)
                assert [
                    (path.read_bytes(), path.stat().st_mtime_ns) for path in head_files
                ] == head_state
                assert git(checkout, "rev-parse", f":{infra_path}").stdout.strip() == pin
                assert git(checkout / infra_path, "rev-parse", "HEAD").stdout.strip() == store_head
                assert java == (posix(new_package) if pin == selected else "unset")
                if pin != selected:
                    assert any(f"holds no commit {pin}" in line for line in output)

        # Infra's own checkout reloads at a commit, from its HEAD's log.
        _send(shell, f"cd -- {shlex.quote(posix(main))}")
        payload.unlink()
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "committed-payload")
        observed_output.extend(output)
        assert java == "unset"
        write_text(main / "provision" / "packages.direnv", _java(managed))
        log = main / ".git" / "logs" / "HEAD"
        log_time = log.stat().st_mtime_ns
        index = main / ".git" / "index"
        index_time = index.stat().st_mtime_ns
        git(main, "add", "provision/packages.direnv")
        _advance_watch(index, index_time)
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "own-index")
        observed_output.extend(output)
        assert not any("loading " in line for line in output), output
        assert java == "unset"
        git(main, "commit", "-qm", "another committed payload")
        _advance_watch(log, log_time)
        _send(shell, "_direnv_hook")
        java, _, output = _request_package_state(shell, output_queue, "own-commit")
        observed_output.extend(output)
        assert java == posix(managed)

        _send(shell, f"cd -- {shlex.quote(posix(tmp_path))}")
        _send(shell, "_direnv_hook")
        version, virtual_env, output = _request_state(shell, output_queue, "outside")
        observed_output.extend(output)
        assert (version, virtual_env) == ("", "")
    finally:
        if shell.poll() is None:
            try:
                _send(shell, "exit")
                return_code = shell.wait(timeout=10)
            except BrokenPipeError, subprocess.TimeoutExpired:
                shell.kill()
                return_code = shell.wait(timeout=10)
        else:
            return_code = shell.wait(timeout=0)
        if shell.stdin is not None:
            shell.stdin.close()
        if shell.stdout is not None:
            shell.stdout.close()
        reader.join(timeout=1)
    assert return_code == 0
    diagnostic = (
        "version.txt must contain exactly one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] version"
    )
    assert sum(diagnostic in line for line in observed_output) >= 3
