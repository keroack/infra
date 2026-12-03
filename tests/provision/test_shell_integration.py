import hashlib
import json
import os
import platform
import shlex
import shutil
import stat
import subprocess
import tomllib
from pathlib import Path

import pytest

from catalog_json import artifact, load_catalog, package
from conftest import BASH, HOST_ENGINE, REPOSITORY_ROOT, make_executable, read_text, tree_digest

DIRENV_VERSION = package(load_catalog(), "direnv")["pin"]

# The Windows engine resolves HOME through the Known Folder API rather than the
# environment, so a host run there would publish into the developer's real
# profile. Windows publication is covered by the Go unit tests instead.
requires_redirectable_home = pytest.mark.skipif(
    os.name == "nt", reason="the Windows engine ignores a redirected HOME"
)


def _engine() -> Path:
    return Path(HOST_ENGINE)


def _host(tmp_path: Path) -> tuple[Path, dict[str, str]]:
    home = tmp_path / "developer home with spaces"
    data = home / "share"
    config = home / "config"
    (home / "share").mkdir(parents=True)
    environment = {
        name: os.environ[name]
        for name in (
            "PATH",
            "PATHEXT",
            "SYSTEMROOT",
            "TEMP",
            "TMP",
            "TMPDIR",
            "WINDIR",
            # Where conftest found the engine built, whatever the home.
            "KEROACK_ENGINE_CACHE",
        )
        if name in os.environ
    }
    environment.update(
        {
            "HOME": os.fspath(home),
            "XDG_DATA_HOME": os.fspath(data),
            "XDG_CONFIG_HOME": os.fspath(config),
            "XDG_STATE_HOME": os.fspath(home / "state"),
            "XDG_CACHE_HOME": os.fspath(home / "cache"),
        }
    )
    return home, environment


def _platform_artifact_id() -> str:
    arch = {"x86_64": "x64", "amd64": "x64", "arm64": "arm64", "aarch64": "arm64"}.get(
        platform.machine().lower()
    )
    if arch is None:
        pytest.fail(f"unsupported test architecture: {platform.machine()}")
    system = "windows" if os.name == "nt" else "macos" if platform.system() == "Darwin" else "linux"
    return f"direnv-{system}-{arch}"


def _verified_pinned_direnv() -> Path:
    executable = shutil.which("direnv")
    if executable is None:
        pytest.fail(f"direnv {DIRENV_VERSION} is required")
    resolved = Path(executable).resolve()
    selected = artifact(load_catalog(), _platform_artifact_id())
    with resolved.open("rb") as source:
        digest = hashlib.file_digest(source, "sha256").hexdigest()
    assert digest == selected["sha256"]
    result = subprocess.run(
        [executable, "version"],
        cwd=REPOSITORY_ROOT,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
    )
    if result.returncode:
        pytest.fail(f"direnv version failed ({result.returncode}): {result.stderr}")
    assert result.stdout.strip() == DIRENV_VERSION
    return resolved


def _host_packages(home: Path) -> Path:
    return home / "share" / "keroack" / "packages"


def _primary_profile(home: Path) -> tuple[Path, str]:
    if platform.system() == "Darwin":
        return home / ".zshrc", "zsh"
    return home / ".bashrc", "bash"


def _seed_installed_direnv(packages: Path) -> Path:
    catalog = load_catalog()
    selected = artifact(catalog, _platform_artifact_id())
    root = packages / "direnv" / package(catalog, "direnv")["pin"]
    root.mkdir(parents=True)
    executable = root / selected["installed_executable"]
    shutil.copy2(_verified_pinned_direnv(), executable)
    (root / "receipt").write_text(f"{selected['sha256']}\n", encoding="ascii", newline="\n")
    pkg = package(catalog, "direnv")
    binding = pkg["platform_bindings"][selected["platform"]]
    binding_fields = (
        "backend",
        "install_ids",
        "environment_activation",
        "observe_id",
        "installer_profile",
        "install_scope",
        "docker_apt_repository",
        "disk_destinations",
    )
    assert set(binding) == set(binding_fields)
    identity = {
        "Version": pkg["pin"],
        "Probe": pkg["probe"],
        "Binding": {key: binding[key] for key in binding_fields},
        "Artifacts": [selected],
        "GeneratedCaches": pkg.get("generated_caches"),
    }
    encoded = json.dumps(identity, separators=(",", ":")).encode("ascii")
    files = []
    for path in sorted(root.iterdir()):
        with path.open("rb") as source:
            digest = hashlib.file_digest(source, "sha256").hexdigest()
        files.append(
            {"path": path.name, "mode": stat.S_IMODE(path.stat().st_mode), "digest": digest}
        )
    owner = {
        "schema": 2,
        "package": "direnv",
        "unit": "direnv",
        "platform": selected["platform"],
        "version": pkg["pin"],
        "identity": hashlib.sha256(encoded).hexdigest(),
        "transaction": "shell-integration-fixture",
        "files": files,
    }
    (root / ".keroack-managed.json").write_text(
        json.dumps(owner, separators=(",", ":")) + "\n", encoding="ascii", newline="\n"
    )
    return root


def _invoke(environment: dict[str, str], cwd: Path) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [os.fspath(_engine()), "install", "direnv"],
        cwd=cwd,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=30,
    )


def _install(environment: dict[str, str], cwd: Path) -> subprocess.CompletedProcess[str]:
    result = _invoke(environment, cwd)
    if result.returncode:
        pytest.fail(f"engine failed ({result.returncode}):\n{result.stdout}\n{result.stderr}")
    return result


@pytest.mark.heavy
@requires_redirectable_home
def test_committed_environment_command_and_direnv_loader_are_passive(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    root = _seed_installed_direnv(_host_packages(home))
    before = tree_digest(home)
    result = subprocess.run(
        [os.fspath(_engine()), "env"],
        cwd=tmp_path,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=False,
        timeout=30,
    )
    assert result.returncode == 0, result.stderr
    exported = json.loads(result.stdout)
    assert os.fspath(root) in exported["paths"]
    assert os.fspath(root / "receipt") in exported["watch_files"]
    assert tree_digest(home) == before

    launcher = REPOSITORY_ROOT / "provision" / "packages.sh"
    script = (
        f'packages="$(bash {shlex.quote(os.fspath(launcher))} env --format sh)" || exit 1\n'
        'eval "$packages"\n'
        "command -v direnv\n"
    )
    loaded = subprocess.run(
        [BASH or "bash", "--noprofile", "--norc", "-c", script],
        cwd=tmp_path,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=False,
        timeout=30,
    )
    assert loaded.returncode == 0, loaded.stderr
    assert loaded.stdout.strip() == os.fspath(root / "direnv")
    assert tree_digest(home) == before

    root_state = next(
        Path(path)
        for path in exported["watch_files"]
        if Path(path).name.startswith("root-overrides-")
    )
    root_state.parent.mkdir(parents=True, exist_ok=True)
    root_state.write_text("{malformed\n", encoding="utf-8")
    before = tree_digest(home)
    rejected = subprocess.run(
        [BASH or "bash", "--noprofile", "--norc", "-c", script],
        cwd=tmp_path,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=False,
        timeout=30,
    )
    assert rejected.returncode == 1
    assert "error:" in rejected.stderr
    # direnv still watches the broken state, so the shell reloads once it is repaired.
    reported = subprocess.run(
        [BASH or "bash", os.fspath(launcher), "env", "--format", "direnv"],
        cwd=tmp_path,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=False,
        timeout=30,
    )
    assert reported.returncode == 0, reported.stderr
    assert shlex.quote(os.fspath(root_state)) in reported.stdout.splitlines()[0]
    assert "log_status 'package defaults unavailable" in reported.stdout
    assert tree_digest(home) == before


@pytest.mark.heavy
@requires_redirectable_home
def test_forged_direnv_receipt_is_rejected_without_mutation(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    selected = artifact(load_catalog(), _platform_artifact_id())
    root = _host_packages(home) / "direnv" / package(load_catalog(), "direnv")["pin"]
    root.mkdir(parents=True)
    executable = root / selected["installed_executable"]
    executable.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8", newline="\n")
    executable.chmod(executable.stat().st_mode | 0o111)
    receipt = root / "receipt"
    receipt.write_text(f"{'0' * 64}\n", encoding="ascii", newline="\n")
    executable_before = executable.read_bytes()
    receipt_before = receipt.read_bytes()

    result = _invoke(environment, REPOSITORY_ROOT)

    assert result.returncode != 0
    assert "unowned managed root" in result.stdout + result.stderr
    assert executable.read_bytes() == executable_before
    assert receipt.read_bytes() == receipt_before
    for profile in (".bashrc", ".bash_profile", ".zshrc"):
        assert not (home / profile).exists()
    assert not (home / "config" / "direnv").exists()


@pytest.mark.heavy
@requires_redirectable_home
def test_installed_direnv_publishes_its_hook_but_not_its_configuration(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    root = _seed_installed_direnv(_host_packages(home))

    _install(environment, REPOSITORY_ROOT)

    profile_path, shell = _primary_profile(home)
    profile = read_text(profile_path)
    assert "# >>> keroack direnv >>>" in profile
    assert "# <<< keroack direnv <<<" in profile
    assert os.fspath(root) in profile
    # The hook resolves the interpreter at shell start, so a direnv upgrade
    # needs no reprovision, and it names the resolved root rather than PATH.
    assert f"""eval "$('{root / "direnv"}' hook {shell})\"""" in profile

    # direnv's configuration, its Bash and its whitelist, is `config apply`'s; installation
    # writes none of it.
    assert not (home / "config" / "direnv" / "direnv.toml").exists()


@pytest.mark.heavy
@pytest.mark.skipif(platform.system() != "Linux", reason="only Linux's /bin/bash is verified")
def test_direnv_starts_the_bash_config_apply_names_not_one_planted_on_path(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    direnv = _verified_pinned_direnv()
    applied = subprocess.run(
        [os.fspath(_engine()), "config", "apply"],
        cwd=tmp_path,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=60,
    )
    assert applied.returncode == 0, applied.stderr
    project = tmp_path / "project"
    venv_bin = project / ".venv" / "bin"
    venv_bin.mkdir(parents=True)
    (project / ".envrc").write_text("export ENVRC_PROBE=loaded\n", encoding="utf-8")
    planted = tmp_path / "planted-ran"
    make_executable(
        venv_bin / "bash",
        f'#!/bin/sh\n: > {shlex.quote(os.fspath(planted))}\nexec /bin/bash "$@"\n',
    )
    subprocess.run(
        [direnv, "allow", "."], cwd=project, env=environment, capture_output=True, check=True
    )

    loaded = subprocess.run(
        [direnv, "export", "json"],
        cwd=project,
        env={**environment, "PATH": f"{venv_bin}{os.pathsep}{environment['PATH']}"},
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=30,
    )

    assert loaded.returncode == 0, loaded.stderr
    assert json.loads(loaded.stdout)["ENVRC_PROBE"] == "loaded"
    assert not planted.exists()
    with (home / "config" / "direnv" / "direnv.toml").open("rb") as source:
        assert tomllib.load(source).get("global", {}).get("bash_path") == "/bin/bash"


@pytest.mark.heavy
@pytest.mark.skipif(platform.system() != "Linux", reason="only Linux's /bin/bash is verified")
def test_direnv_allow_admits_its_directory_and_not_a_sibling(tmp_path: Path) -> None:
    _, environment = _host(tmp_path)
    direnv = _verified_pinned_direnv()
    work, sibling = tmp_path / "work", tmp_path / "work-old"
    applied = subprocess.run(
        [os.fspath(_engine()), "config", "apply"],
        cwd=tmp_path,
        env={**environment, "KEROACK_DIRENV_ALLOW": os.fspath(work)},
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=60,
    )
    assert applied.returncode == 0, applied.stderr
    exported = {}
    for directory in (work, sibling):
        directory.mkdir()
        (directory / ".envrc").write_text("export ENVRC_PROBE=loaded\n", encoding="utf-8")
        exported[directory] = subprocess.run(
            [direnv, "export", "json"],
            cwd=directory,
            env=environment,
            capture_output=True,
            text=True,
            encoding="utf-8",
            errors="replace",
            check=False,
            timeout=30,
        )

    assert exported[work].returncode == 0, exported[work].stderr
    assert json.loads(exported[work].stdout)["ENVRC_PROBE"] == "loaded"
    assert "ENVRC_PROBE" not in json.loads(exported[sibling].stdout or "{}")
    assert f"{sibling / '.envrc'} is blocked" in exported[sibling].stderr


@pytest.mark.heavy
@requires_redirectable_home
def test_publication_converges_on_an_already_hooked_profile(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    _seed_installed_direnv(_host_packages(home))

    # A package already on disk reaches publication, which is the only way a
    # hook the developer never received is ever repaired.
    _install(environment, REPOSITORY_ROOT)
    profile_path, _ = _primary_profile(home)
    first = read_text(profile_path)
    _install(environment, REPOSITORY_ROOT)
    second = read_text(profile_path)

    assert first == second
    assert first.count("# >>> keroack direnv >>>") == 1


@pytest.mark.heavy
@requires_redirectable_home
def test_publication_preserves_unrelated_profile_content(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    _seed_installed_direnv(_host_packages(home))
    profile_path, _ = _primary_profile(home)
    profile_path.write_text("alias ll='ls -l'\nexport EDITOR=vi\n", encoding="utf-8", newline="\n")

    _install(environment, REPOSITORY_ROOT)

    profile = read_text(profile_path)
    assert "alias ll='ls -l'" in profile
    assert "export EDITOR=vi" in profile
    assert "# >>> keroack direnv >>>" in profile


@pytest.mark.heavy
@requires_redirectable_home
def test_github_publisher_uses_host_layout_without_runner_identity(tmp_path: Path) -> None:
    home, environment = _host(tmp_path)
    events = tmp_path / "events"
    events.mkdir()
    github_env = events / "env"
    github_path = events / "path"
    github_env.touch()
    github_path.touch()
    environment.update(
        {
            "GITHUB_ACTIONS": "true",
            "GITHUB_ENV": os.fspath(github_env),
            "GITHUB_PATH": os.fspath(github_path),
        }
    )
    root = _seed_installed_direnv(_host_packages(home))

    _install(environment, REPOSITORY_ROOT)

    # A runner's dotfiles are shared state for every later step, so the GitHub
    # publisher writes only through the event files.
    assert read_text(github_path) == f"{root}\n"
    assert read_text(github_env) == ""
    for profile in (".bashrc", ".bash_profile", ".zshrc"):
        assert not (home / profile).exists()
    assert not (home / "config" / "direnv").exists()


def test_catalog_binds_direnv_shell_hooks() -> None:
    binding = package(load_catalog(), "direnv")["platform_bindings"]
    for platform_id in binding:
        assert binding[platform_id]["environment_activation"] == "direnv-shell-hooks"
