import os
import shutil
import subprocess
from pathlib import Path

import pytest

from conftest import (
    BASH,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    bash_pwd,
    make_executable,
    posix,
    started_files,
)

# What every project develops with, registry.toml's [project] develop, as setup passes it.
DEVELOPMENT = [
    argument
    for capability in (
        "bash",
        "direnv",
        "gh",
        "git",
        "jq",
        "node",
        "pwsh",
        "python",
        "ripgrep",
        "uv",
    )
    for argument in ("--capability", capability)
]

pytestmark = [pytest.mark.skipif(BASH is None, reason="Bash is not installed"), pytest.mark.heavy]


def fixture_root(root: Path, starter: str = "python-workspace") -> dict[str, str]:
    root.mkdir(parents=True, exist_ok=True)
    for relative in ("setup.sh", "tools/cmd/project/setup.sh"):
        destination = root / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPOSITORY_ROOT / relative, destination)
    for name in ("pyproject.toml", "uv.lock", ".pre-commit-config.yaml"):
        (root / name).write_text("fixture\n", encoding="utf-8")
    for name, text in started_files(starter).items():
        (root / name).write_text(text, encoding="utf-8")
    (root / ".keroack").mkdir()
    (root / ".keroack/project.toml").write_text(
        '[project]\nschema = 1\nname = "infra"\n', encoding="utf-8"
    )
    (root / "tools/cmd/project/install-git-hooks.py").write_text("fixture\n", encoding="utf-8")
    managed = root / "managed tools"
    managed.mkdir()
    make_executable(
        managed / "uv",
        "#!/bin/bash\nset -euo pipefail\n"
        'printf "uv" >> "$SETUP_LOG"\n'
        'printf "\\t%s" "$@" >> "$SETUP_LOG"\n'
        'if [[ -n "${UV_PROJECT_ENVIRONMENT:-}" ]]; then\n'
        '  printf "\\tUV_PROJECT_ENVIRONMENT=%s" "$UV_PROJECT_ENVIRONMENT" >> "$SETUP_LOG"\n'
        "fi\n"
        'if [[ "$1" == sync ]]; then printf "\\tUV_PYTHON=%s" "$UV_PYTHON" >> "$SETUP_LOG"; fi\n'
        'printf "\\n" >> "$SETUP_LOG"\n'
        'if [[ "$1" == sync ]]; then [[ "$UV_PYTHON_DOWNLOADS" == never ]]; fi\n'
        'if [[ "$1" == sync && -n "${EXPECT_SYNC_CWD:-}" ]]; then\n'
        '  [[ "$PWD" == "$EXPECT_SYNC_CWD" ]]; fi\n',
    )
    (managed / "python").write_text("managed interpreter fixture\n", encoding="utf-8")
    launcher = root / "provision/packages.sh"
    launcher.parent.mkdir()
    # Plans come from the real engine and real registry; every other call is logged.
    make_executable(
        launcher,
        "#!/bin/bash\nset -euo pipefail\n"
        'if [[ "$1" == project && ("$2" == plan || "$2" == install-args) ]]; then\n'
        "  infra_args=()\n"
        '  [[ ! -f "${0%/*}/../scaffold/templates/registry.toml" ]] || '
        'infra_args=(--infra "$(cd -- "${0%/*}/.." && pwd -P)")\n'
        f'  exec "{posix(REPOSITORY_ROOT / HOST_ENGINE)}" "${{infra_args[@]}}" "$@"\n'
        "fi\n"
        'printf "packages" >> "$SETUP_LOG"\n'
        'printf "\\t%s" "$@" >> "$SETUP_LOG"\n'
        'printf "\\n" >> "$SETUP_LOG"\n'
        'if [[ "$1 $2" == "project refresh" ]]; then\n'
        '  printf "engine refresh output\\n"; printf "engine refresh diagnostic\\n" >&2\n'
        '  exit "${REFRESH_STATUS:-0}"\n'
        "fi\n"
        'if [[ "$1" == install ]]; then\n'
        '  if [[ "${2:-}" == --capability && "${3:-}" == jq && $# == 5 ]]; then\n'
        '    [[ "${JQ_INSTALL_STATUS:-0}" == 0 ]] || exit "$JQ_INSTALL_STATUS"\n'
        '    "$FIXTURE_CP" "$FIXTURE_JQ" "$MANAGED_BIN/jq"\n'
        "  fi\n"
        '  exit "${INSTALL_STATUS:-0}"\n'
        "fi\n"
        'if [[ "$1" == cache ]]; then\n'
        '  printf "%s\\0" UV_CACHE_DIR "$MANAGED_BIN/uv cache" DONE ""; exit 0\n'
        "fi\n"
        'if [[ "$1 $2" == "config apply" ]]; then exit "${APPLY_STATUS:-0}"; fi\n'
        'if [[ "$1" != env ]]; then exit 0; fi\n'
        'if [[ "${ACTIVATION_PROBE:-0}" == 1 ]]; then\n'
        "  printf '%s\\n' "
        '\'printf "%s\\t%s\\n" "${BASH_SOURCE[0]}" '
        '"$(stat -c %a -- "${BASH_SOURCE[0]}")" >> "$ACTIVATION_LOG"\'\n'
        '  printf "%s\\n" "${ACTIVATION_COMMAND:-true}"\n'
        "fi\n"
        '[[ "${ENV_STATUS:-0}" == 0 ]] || exit "$ENV_STATUS"\n'
        'if [[ "${EMPTY_ENV:-0}" == 1 ]]; then exit 0; fi\n'
        "printf 'export PATH=%q\\nexport UV_PYTHON=%q\\n' "
        '"$MANAGED_BIN${PATH:+:$PATH}" "$MANAGED_BIN/python"\n',
    )
    environment = os.environ.copy()
    environment.pop("UV_PROJECT_ENVIRONMENT", None)
    environment.pop("XDG_CACHE_HOME", None)
    (root / "local app data").mkdir()
    environment.update(
        {
            "HOME": posix(root / "fake home"),
            "LOCALAPPDATA": str(root / "local app data"),
            "SETUP_LOG": posix(root / "setup.log"),
            "MANAGED_BIN": posix(managed),
            "UV_PYTHON": "/stale/managed/python",
        }
    )
    return environment


def development(
    root: Path, environment: dict[str, str], *arguments: str, cwd: Path | None = None
) -> subprocess.CompletedProcess[str]:
    return subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), "development", *arguments],
        cwd=cwd or root,
        env=environment,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
        check=False,
        timeout=30,
    )


def calls(root: Path) -> list[list[str]]:
    log = root / "setup.log"
    if not log.exists():
        return []
    return [line.split("\t") for line in log.read_text(encoding="utf-8").splitlines()]


@pytest.mark.parametrize("policy", ["ask", "never", "allow"])
def test_setup_always_provisions_and_uses_exact_python(tmp_path: Path, policy: str) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    # The sync runs from the project root, whatever the caller's directory.
    environment["EXPECT_SYNC_CWD"] = bash_pwd(root)
    result = development(root, environment, "--elevation", policy, cwd=tmp_path)

    assert result.returncode == 0, result.stderr
    events = calls(root)
    project = bash_pwd(root)
    interpreter = posix(root / "managed tools/python")
    assert events[:3] == [
        ["packages", "install", *DEVELOPMENT, "--elevation", policy],
        ["packages", "env", "--format", "sh"],
        ["packages", "cache", "env", "--format", "nul"],
    ]
    # uv reads the provisioner's exact interpreter, never the caller's stale one.
    assert events[3] == ["uv", "sync", "--locked", f"UV_PYTHON={interpreter}"]
    assert events[4] == [
        "uv",
        "run",
        "--directory",
        project,
        "--locked",
        "python",
        f"{project}/tools/cmd/project/install-git-hooks.py",
        project,
        project,
    ]
    assert "Development environment ready." in result.stdout


@pytest.mark.parametrize("starter", ["python-workspace", "python-service"])
def test_development_writes_acts_configuration_when_it_provisions_act(
    tmp_path: Path, starter: str
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root, starter)
    if starter == "python-service":
        # The service declares its images as its README says: its bake file alone brings no act.
        template = REPOSITORY_ROOT / "scaffold/templates/starter/python-service"
        shutil.copy2(template / ".keroack/images.example.json", root / ".keroack/images.json")

    result = development(root, environment, cwd=tmp_path)

    assert result.returncode == 0, result.stderr
    # A python-service that declares its images develops with act, for a bare act and the
    # checkout's git act; a python-workspace does not.
    for scope in ([], ["--root", posix(root)]):
        written = ["packages", "act", "config", *scope, "--write"] in calls(root)
        assert written is (starter == "python-service"), scope


@pytest.mark.parametrize(
    ("overrides", "expected_status", "diagnostic"),
    [({"INSTALL_STATUS": "7"}, 7, ""), ({"EMPTY_ENV": "1"}, 1, "exact managed Python interpreter")],
)
def test_setup_failure_stops_before_dependencies(
    tmp_path: Path, overrides: dict[str, str], expected_status: int, diagnostic: str
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    environment.update(overrides)
    result = development(root, environment)

    assert result.returncode == expected_status
    assert diagnostic in result.stderr
    assert not any(event[0] == "uv" for event in calls(root))
    assert "Development environment ready." not in result.stdout


def test_a_failed_config_apply_names_each_file_it_writes(tmp_path: Path) -> None:
    root = tmp_path / "setup"
    environment = fixture_root(root)
    environment["APPLY_STATUS"] = "1"
    result = development(root, environment)

    assert result.returncode != 0
    assert (
        "config apply did not write the machine configuration's files: direnv's configuration, the "
        "user's tmpfiles rules and the cache cleanup units" in result.stderr
    )
    assert "Development environment ready." not in result.stdout


def test_invalid_policy_has_no_provisioning_effect(tmp_path: Path) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    result = development(root, environment, "--elevation", "automatic")

    assert result.returncode != 0
    assert "invalid elevation policy" in result.stderr
    assert not (root / "setup.log").exists()


@pytest.mark.parametrize(
    ("preparation", "sync_status", "cleanup_status", "hook_status", "status"),
    [
        ("true", 0, 0, 0, 0),
        ("false", 0, 0, 0, 1),
        ("false | true", 0, 0, 0, 1),
        ('echo "$UNSET_PREPARATION_VALUE"', 0, 0, 0, 1),
        ("true", 29, 0, 0, 29),
        ("true", 0, 31, 0, 31),
        ("true", 0, 0, 47, 47),
    ],
)
def test_setup_dependency_hook_runs_at_root_and_confines_transport(
    tmp_path: Path,
    preparation: str,
    sync_status: int,
    cleanup_status: int,
    hook_status: int,
    status: int,
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    environment.update(
        {
            "PROJECT_ROOT": bash_pwd(root),
            "CALLER_ROOT": bash_pwd(tmp_path),
            "GIT_CONFIG_COUNT": "0",
            "GIT_ALLOW_PROTOCOL": "https",
            "SYNC_STATUS": str(sync_status),
            "CLEANUP_STATUS": str(cleanup_status),
            "HOOK_STATUS": str(hook_status),
        }
    )
    (root / "working directory").mkdir()
    (root / "tools/prepare-python-dependencies.sh").write_text(
        'printf "prepare\\t%s\\n" "$PWD" >> "$SETUP_LOG"\n'
        'PREPARED_DIR="$PROJECT_ROOT/prepared transport"\n'
        'mkdir -- "$PREPARED_DIR"\n'
        'trap \'status=$?; rm -rf -- "$PREPARED_DIR"; '
        'printf "cleanup\\t%s\\n" "$status" >> "$SETUP_LOG"; '
        '(exit "$CLEANUP_STATUS"); exit "$status"\' EXIT\n'
        "export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=url.file:///synthetic.insteadOf\n"
        "export GIT_CONFIG_VALUE_0=https://example.invalid/source GIT_ALLOW_PROTOCOL=file\n"
        'cd -- "$PROJECT_ROOT/working directory"\n'
        f"{preparation}\n"
        'printf "prepared\\n" >> "$SETUP_LOG"\n',
        encoding="utf-8",
    )
    make_executable(
        root / "managed tools/uv",
        """#!/bin/bash
set -euo pipefail
printf 'uv' >> "$SETUP_LOG"
printf '\\t%s' "$@" >> "$SETUP_LOG"
printf '\\n' >> "$SETUP_LOG"
if [[ "$1" == sync ]]; then
[[ "$UV_PYTHON_DOWNLOADS" == never ]]
[[ "$GIT_CONFIG_COUNT" == 1 && "$GIT_ALLOW_PROTOCOL" == file ]]
[[ "$GIT_CONFIG_KEY_0" == url.file:///synthetic.insteadOf ]]
[[ "$GIT_CONFIG_VALUE_0" == https://example.invalid/source ]]
[[ -d "$PROJECT_ROOT/prepared transport" && "$PWD" == "$PROJECT_ROOT/working directory" ]]
exit "$SYNC_STATUS"
fi
[[ "$GIT_CONFIG_COUNT" == 0 && "$GIT_ALLOW_PROTOCOL" == https ]]
[[ ! -e "$PROJECT_ROOT/prepared transport" && "$PWD" == "$CALLER_ROOT" ]]
exit "$HOOK_STATUS"
""",
    )
    result = development(root, environment, cwd=tmp_path)
    assert result.returncode == status, result.stderr
    project = bash_pwd(root)
    expected = [
        ["packages", "install", *DEVELOPMENT, "--elevation", "ask"],
        ["packages", "env", "--format", "sh"],
        ["packages", "cache", "env", "--format", "nul"],
        ["prepare", project],
    ]
    if preparation == "true":
        expected += [["prepared"], ["uv", "sync", "--locked"]]
    expected += [["cleanup", str(sync_status if preparation == "true" else 1)]]
    if preparation == "true" and sync_status == cleanup_status == 0:
        expected += [
            [
                "uv",
                "run",
                "--directory",
                project,
                "--locked",
                "python",
                f"{project}/tools/cmd/project/install-git-hooks.py",
                project,
                project,
            ]
        ]
    if status == 0:
        expected += [["packages", "config", "apply"]]
    assert calls(root) == expected
    assert not (root / "prepared transport").exists()
    assert ("Development environment ready." in result.stdout) is (status == 0)


@pytest.mark.parametrize("entry", ["directory", "symlink", "dangling-symlink", "fifo"])
def test_setup_dependency_hook_rejects_nonregular_entries(tmp_path: Path, entry: str) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    hook = root / "tools/prepare-python-dependencies.sh"
    if entry == "directory":
        hook.mkdir()
    elif entry == "fifo":
        if not hasattr(os, "mkfifo"):
            pytest.skip("FIFOs are not available")
        os.mkfifo(hook)
    else:
        target = root / "target.sh"
        if entry == "symlink":
            target.write_text("exit 77\n", encoding="utf-8")
        hook.symlink_to(target)
    result = development(root, environment)
    assert result.returncode != 0
    # The plan names the hook, so nothing is provisioned before it is refused.
    assert "tools/prepare-python-dependencies.sh must be a regular file" in result.stderr
    assert calls(root) == []
    assert "Development environment ready." not in result.stdout


@pytest.mark.parametrize(
    ("producer_status", "command", "status"),
    [
        (0, "true", 0),
        (41, "true", 1),
        (0, "return 43", 43),
        (0, "exit 47", 47),
        (0, "kill -TERM $$", 143),
    ],
)
def test_activation_sources_only_complete_private_script_and_cleans_every_path(
    tmp_path: Path, producer_status: int, command: str, status: int
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    temporary = tmp_path / "private temporary files"
    temporary.mkdir()
    activation_log = tmp_path / "activation log"
    environment.update(
        TMPDIR=posix(temporary),
        ACTIVATION_PROBE="1",
        ACTIVATION_LOG=posix(activation_log),
        ACTIVATION_COMMAND=command,
        ENV_STATUS=str(producer_status),
    )
    result = development(root, environment)
    assert result.returncode == status, result.stderr
    if producer_status:
        assert not activation_log.exists(), "partial producer output was sourced"
    else:
        script, mode = activation_log.read_text().strip().split("\t")
        assert Path(script).parent == temporary
        assert mode == "600"
        assert not Path(script).exists()
    assert list(temporary.iterdir()) == []
    if status:
        assert not any(event[0] in {"uv", "install-git-hooks"} for event in calls(root))


def without_jq(root: Path, environment: dict[str, str], *, managed: bool = False) -> None:
    """A minimal first-use PATH; jq can be activated or installed."""
    path = root / "initial tools"
    path.mkdir()
    for name in ("bash", "git", "dirname", "mktemp", "rm", "stat"):
        executable = shutil.which(name)
        assert executable is not None, name
        shutil.copy2(executable, path / name)
    environment["PATH"] = posix(path)
    environment["FIXTURE_JQ"] = posix(Path(shutil.which("jq") or "jq"))
    environment["FIXTURE_CP"] = posix(Path(shutil.which("cp") or "cp"))
    if managed:
        shutil.copy2(environment["FIXTURE_JQ"], root / "managed tools/jq")


@pytest.mark.parametrize("task", ["install", "development", "warm"])
@pytest.mark.parametrize("managed", [False, True])
def test_first_use_plans_then_activates_or_installs_only_jq(
    tmp_path: Path, task: str, managed: bool
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment, managed=managed)
    environment["ACTIVATION_PROBE"] = "1"
    environment["ACTIVATION_LOG"] = posix(tmp_path / "activations")
    if task == "warm":
        # Warm ends with the plan's local CI, which renders the checkout's configuration and
        # runs git act. Pass --infra as this root so plan runs own-ci without a forged consumer dir.
        (root / "scaffold/templates").mkdir(parents=True)
        for rel in ("scaffold/templates/registry.toml", "provision/catalog.json"):
            shutil.copy2(REPOSITORY_ROOT / rel, root / rel)
        subprocess.run(["git", "init", "-q", posix(root)], check=True)
        alias = '!f() { printf "local-ci\\n" >> "$SETUP_LOG"; }; f'
        subprocess.run(["git", "-C", posix(root), "config", "alias.act", alias], check=True)
    result = subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), task],
        cwd=root,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    assert result.returncode == 0, result.stderr
    events = calls(root)
    preliminary = [] if task == "install" else [["packages", "env", "--format", "sh"]]
    if not managed and task != "install":
        preliminary += [
            ["packages", "install", "--capability", "jq", "--elevation", "never"],
            ["packages", "env", "--format", "sh"],
        ]
    options = [] if task == "install" else ["--elevation", "never" if task == "warm" else "ask"]
    assert events[: len(preliminary) + 1] == [
        *preliminary,
        ["packages", "install", *DEVELOPMENT, *options],
    ]
    activation_log = Path(environment["ACTIVATION_LOG"])
    activations = activation_log.read_text().splitlines() if activation_log.exists() else []
    assert len(activations) == (0 if task == "install" else 2 if managed else 3)
    assert all(line.endswith("\t600") for line in activations)
    assert all(not Path(line.split("\t")[0]).exists() for line in activations)
    assert any(event[0] == "uv" for event in events) is (task != "install")
    assert (["local-ci"] in events) is (task == "warm")


@pytest.mark.parametrize(
    "arguments",
    [
        ["development", "--elevation", "automatic"],
        ["development", "extra"],
        ["warm", "extra"],
        ["doctor"],
        ["refresh", "--invalid"],
        ["verify"],
        ["verify", "--drift", "extra"],
        ["bump", "short"],
    ],
)
def test_invalid_task_arguments_precede_first_use_prerequisites(
    tmp_path: Path, arguments: list[str]
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment)
    result = subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), *arguments],
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    assert result.returncode != 0
    assert "jq is required" not in result.stderr
    assert calls(root) == []


@pytest.mark.parametrize("defect", ["marker", "unsafe-hook"])
def test_planning_refusals_precede_first_use_activation(tmp_path: Path, defect: str) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment)
    if defect == "marker":
        (root / ".keroack/project.toml").write_text("invalid marker\n")
    else:
        hook = root / "tools/prepare-python-dependencies.sh"
        hook.symlink_to(root / "missing-hook")
    result = development(root, environment)
    assert result.returncode != 0
    assert "unable to plan" in result.stderr
    assert calls(root) == []


@pytest.mark.parametrize("managed", [False, True])
def test_doctor_startup_never_installs_jq(tmp_path: Path, managed: bool) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment, managed=managed)
    result = subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), "doctor", "--offline"],
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    assert not any(event[:2] == ["packages", "install"] for event in calls(root))
    assert ["packages", "env", "--format", "sh"] in calls(root)
    if not managed:
        assert result.returncode != 0
        assert "bash setup.sh development" in result.stderr


@pytest.mark.parametrize("arguments", [("refresh",), ("refresh", "--check"), ("verify", "--drift")])
@pytest.mark.parametrize("status", [0, 43])
def test_refresh_dispatch_needs_neither_a_plan_nor_jq(
    tmp_path: Path, arguments: tuple[str, ...], status: int
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment)
    environment["REFRESH_STATUS"] = str(status)
    for relative in ("pyproject.toml", "uv.lock", ".pre-commit-config.yaml"):
        (root / relative).unlink()
    # Planning would refuse this missing sync hook. Rendering does not consume it.
    with (root / ".keroack/project.toml").open("a") as marker:
        marker.write('\n[hooks]\npre-sync = "tools/missing-hook.sh"\n')

    result = subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), *arguments],
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )

    assert result.returncode == status, result.stdout + result.stderr
    assert result.stdout == "engine refresh output\n"
    assert result.stderr == "engine refresh diagnostic\n"
    assert calls(root) == [
        [
            "packages",
            "project",
            "refresh",
            "--root",
            bash_pwd(root),
            *([] if arguments == ("refresh",) else ["--check"]),
        ]
    ]


@pytest.mark.parametrize("stage", ["env", "prerequisite", "still-missing"])
def test_first_use_failures_stop_before_project_install(tmp_path: Path, stage: str) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment)
    if stage == "env":
        environment["ENV_STATUS"] = "41"
    elif stage == "prerequisite":
        environment["JQ_INSTALL_STATUS"] = "23"
    else:
        # Successful installation must still be followed by authoritative activation and a check.
        environment["FIXTURE_CP"] = "true"
    result = development(root, environment)
    assert result.returncode == (23 if stage == "prerequisite" else 1), result.stderr
    events = calls(root)
    assert not any(
        event[:3] == ["packages", "install", "--capability"] and event[3] != "jq"
        for event in events
    )
    assert not any(event[0] in {"uv", "install-git-hooks"} for event in events)
    if stage == "env":
        assert events == [["packages", "env", "--format", "sh"]]
    elif stage == "still-missing":
        assert "bash setup.sh development" in result.stderr
        assert events == [
            ["packages", "env", "--format", "sh"],
            ["packages", "install", "--capability", "jq", "--elevation", "never"],
            ["packages", "env", "--format", "sh"],
        ]


@pytest.mark.parametrize(
    ("arguments", "diagnostic"),
    [
        (["--elevation", "automatic"], "install accepts one --elevation"),
        (["--capability"], "--capability requires a value"),
        (["--unknown"], "unknown option"),
        (["jq", "--root", "jq=relative"], "root must be absolute"),
    ],
)
def test_missing_jq_install_rejects_invalid_input_without_installing(
    tmp_path: Path, arguments: list[str], diagnostic: str
) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment)
    temporary = tmp_path / "private argument files"
    temporary.mkdir()
    environment["TMPDIR"] = posix(temporary)
    result = subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), "install", *arguments],
        cwd=root,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    assert not any(event[:2] == ["packages", "install"] for event in calls(root))
    assert result.returncode != 0
    assert diagnostic in result.stderr
    assert list(temporary.iterdir()) == []


def test_missing_jq_install_honors_the_first_requested_root(tmp_path: Path) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    without_jq(root, environment)
    requested = f"jq={posix(tmp_path / 'chosen jq root')}"
    result = subprocess.run(
        [BASH or "bash", posix(root / "setup.sh"), "install", "jq", "--root", requested],
        cwd=root,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=30,
    )
    assert result.returncode == 0, result.stderr
    assert calls(root) == [["packages", "install", "jq", "--root", requested]]
    assert not (root / "managed tools/jq").exists()


@pytest.mark.parametrize("entry", ["missing", "symlink"])
def test_setup_requires_the_python_hook_installer(tmp_path: Path, entry: str) -> None:
    root = tmp_path / "setup with spaces"
    environment = fixture_root(root)
    installer = root / "tools/cmd/project/install-git-hooks.py"
    installer.unlink()
    if entry == "symlink":
        target = root / "installer.py"
        target.write_text("fixture\n", encoding="utf-8")
        installer.symlink_to(target)

    result = development(root, environment)

    assert result.returncode == 1, result.stderr
    assert "install-git-hooks.py must be a regular non-symlinked file" in result.stderr
    assert not any(event[:2] == ["uv", "run"] for event in calls(root))
    assert "Development environment ready." not in result.stdout
