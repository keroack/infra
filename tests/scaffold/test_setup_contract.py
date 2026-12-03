"""Public setup verbs keep Infra's own root and its consumers' managed files in step."""

import hashlib
import json
import os
import shlex
import shutil
import subprocess
import tomllib
from pathlib import Path

import pytest

from conftest import (
    BASH,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    bash_pwd,
    git,
    initialize_repository,
    make_executable,
    posix,
    started_files,
    tree_digest,
)

pytestmark = [pytest.mark.skipif(BASH is None, reason="Bash is not installed"), pytest.mark.heavy]

COMPONENT = '\n[components.server]\npath = "server"\n'
ENVRC_NATIVE_GAP = (
    b"# Native gap: direnv needs a sourceable bridge to the engine's environment "
    b"and watch records.\n"
)
REGISTRY = tomllib.loads((REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text())
# A python-service project's layers, stubs and link sets: every project's, then its toolchain's
# and its options'.
PYTHON = REGISTRY["toolchains"]["python"]
LAYERS, STUBS, LINKS = (
    (
        *REGISTRY["project"].get(field, []),
        *PYTHON.get(field, []),
        *(value for option in ("package", "images") for value in PYTHON[option].get(field, [])),
        *REGISTRY["project"]["images"].get(field, []),
    )
    for field in ("layers", "stubs", "links")
)
# What Infra owns in a python-service consumer with a Rust component: its stubs, then the shared
# files the templates hold (the engine renders the pre-commit configuration and AGENTS.md), the
# component's toolchain's own last.
COMPONENT_SHARED = REGISTRY["toolchains"]["rust"]["shared"]
SHARED = (
    *(path for path in REGISTRY["shared"] if path != ".pre-commit-config.yaml"),
    *COMPONENT_SHARED,
)


def template(relative: str) -> str:
    """What setup renders relative from: the template a toolchain's own shared file names, else
    the last of python-service's layers holding it."""
    if relative in COMPONENT_SHARED:
        return f"scaffold/templates/{COMPONENT_SHARED[relative]}"
    return next(
        source
        for layer in reversed(LAYERS)
        if (REPOSITORY_ROOT / (source := f"scaffold/templates/{layer}/{relative}")).is_file()
    )


# The resolver reads the selected layers and composition fragments from the pin.
INFRA_SOURCES = (
    "tools/cmd/project/setup.sh",
    "scaffold/templates/registry.toml",
    *(
        str(path.relative_to(REPOSITORY_ROOT))
        for directory in (
            *(f"scaffold/templates/{layer}" for layer in LAYERS),
            "scaffold/agents",
            "scaffold/pre-commit",
        )
        for path in sorted((REPOSITORY_ROOT / directory).rglob("*"))
        if path.is_file()
    ),
    *(template(relative) for relative in COMPONENT_SHARED),
    *(
        f"{provider}/rules/{rule}.md"
        for links in LINKS
        for rule in REGISTRY["links"][links].get("rules", [])
        for provider in (".agents", ".claude", ".qwen")
    ),
    *(
        f".agents/skills/{skill}/SKILL.md"
        for links in LINKS
        for skill in REGISTRY["links"][links].get("skills", [])
    ),
)
RECORD_CALL = (
    'printf "%s\\t%s" "${0##*/}" "$PWD" >> "$SETUP_LOG"\n'
    'printf "\\t%s" "$@" >> "$SETUP_LOG"\n'
    'printf "\\n" >> "$SETUP_LOG"\n'
    'if [[ "${SETUP_FAIL_AT:-0}" -eq "$(wc -l < "$SETUP_LOG")" ]]; then exit 43; fi\n'
)


def infra_fixture(root: Path) -> str:
    """A pinned Infra holding the setup sources, a launcher that plans with the real engine and
    logs its other calls, and a fake act, which git act runs once the launcher
    configures a checkout; returns its commit."""
    # The engine plans as the pinned Infra, from its own catalog and registry.
    files = {
        relative: (REPOSITORY_ROOT / relative).read_text()
        for relative in (*INFRA_SOURCES, "provision/catalog.json")
    }
    files["provision/packages.sh"] = (
        "#!/bin/bash\n"
        'if [[ "$1" == project && ! ( "$2" == artifacts && '
        '"${SETUP_FAKE_ARTIFACTS:-}" == 1 ) ]]; then\n'
        '  infra="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"\n'
        f'  exec "{posix(REPOSITORY_ROOT / HOST_ENGINE)}" --infra "$infra" "$@"\n'
        "fi\n"
        + RECORD_CALL
        + 'if [[ "$1 $2" == "env --format" && -n "${SETUP_PYTHON:-}" ]]; then\n'
        '  printf "export UV_PYTHON=%q\\n" "$SETUP_PYTHON"\n'
        "fi\n"
        'if [[ "$1" == verify ]]; then exit "${VERIFY_STATUS:-0}"; fi\n'
        'if [[ "$1 $2" == "act doctor" ]]; then echo "offline: ok the runner image"; fi\n'
        'if [[ "$1 $2 $3" == "act config --root" ]]; then\n'
        "  git -C \"$4\" config alias.act '!bash third_party/keroack/infra/fixture-act.sh'\n"
        "fi\n"
        'if [[ "$1 $2 $3" == "config apply --check" ]]; then\n'
        '  if [[ -n "${CONFIG_STALE:-}" ]]; then echo "config: stale $CONFIG_STALE"; exit 1; fi\n'
        '  echo "config: ok the files config apply writes"\n'
        "fi\n"
        "if [[ \"$1 $2\" == 'cache env' ]]; then\n"
        '  if [[ -n "${SETUP_CACHE_RECORDS:-}" ]]; then cat -- "$SETUP_CACHE_RECORDS"\n'
        "  else printf 'UV_CACHE_DIR\\0/cache/uv\\0GOMODCACHE\\0/cache/go-mod\\0DONE\\0\\0'; fi\n"
        '  exit "${SETUP_CACHE_STATUS:-0}"\n'
        "fi\n"
    )
    files["install.sh"] = "#!/bin/bash\n"
    files["fixture-act.sh"] = (
        "#!/bin/bash\n" + RECORD_CALL + 'if [[ -n "${SETUP_CACHE_OBSERVED:-}" ]]; then\n'
        '  printf "%s\\0" "${UV_CACHE_DIR-unset}" "${literal_1-unset}" '
        '"${WATCH_FILE-unset}" > "$SETUP_CACHE_OBSERVED"\n'
        "fi\n"
    )
    files["tools/cmd/project/install-git-hooks.py"] = "fixture\n"
    infra = root / "third_party/keroack/infra"
    upstream = root.parent / f"{root.name}-infra-upstream"
    initialize_repository(upstream, files)
    for relative in INFRA_SOURCES:
        (upstream / relative).chmod((REPOSITORY_ROOT / relative).stat().st_mode & 0o777)
    for script in ("tools/cmd/project/setup.sh", "provision/packages.sh", "install.sh"):
        (upstream / script).chmod(0o755)
    git(upstream, "add", "-A")
    git(upstream, "commit", "-qm", "modes", "--allow-empty")
    git(
        root,
        "-c",
        "protocol.file.allow=always",
        "submodule",
        "add",
        "-q",
        "--name",
        "keroack/infra",
        "--",
        posix(upstream),
        "third_party/keroack/infra",
    )
    return git(infra, "rev-parse", "HEAD").stdout.strip()


def render(relative: str, root: Path) -> str:
    """What setup renders for relative in root: the engine's AGENTS.md or pre-commit
    configuration, else its template."""
    operation = {"AGENTS.md": "agents", ".pre-commit-config.yaml": "pre-commit"}.get(relative)
    if operation is None:
        text = (REPOSITORY_ROOT / template(relative)).read_text()
        if "__INFRA_COMMIT__" not in text:
            return text
        # The images stub names its Infra pin, which refresh renders as the recorded gitlink.
        pin = git(root, "rev-parse", ":third_party/keroack/infra").stdout.strip()
        return text.replace("__INFRA_COMMIT__", pin)
    return subprocess.run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", operation, "--root", root],
        capture_output=True,
        text=True,
        check=True,
    ).stdout


GITMODULES = (
    '[submodule "keroack/infra"]\n\tpath = third_party/keroack/infra\n'
    "\turl = https://github.com/keroack/infra.git\n"
)


def consumer(tmp_path: Path, *, adopted: bool = True) -> tuple[Path, str, dict[str, str]]:
    """A python-service consumer with a Rust component, pinned at the fixture Infra; adopted ones
    carry the rendered stubs and shared files, others the copies rendered before the contract."""
    root = tmp_path / "consumer with spaces"
    initialize_repository(
        root,
        {
            "tracked.txt": "fixture\n",
            "server/Cargo.toml": "fixture\n",
            **started_files("python-service"),
            ".keroack/images.json": (
                '{"schema": 1, "bake_file": "docker-bake.json", "images": {"service": '
                '{"repository": "registry.example.invalid/demo", "build_paths": ["Dockerfile"]}}}\n'
            ),
        },
    )
    pin = infra_fixture(root)
    marker = root / ".keroack/project.toml"
    marker.parent.mkdir(exist_ok=True)
    marker.write_text('[project]\nschema = 1\nid = "example"\nname = "example"\n' + COMPONENT)
    (root / ".gitmodules").write_text(GITMODULES)
    subprocess.run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "refresh", "--root", root],
        capture_output=True,
        text=True,
        check=True,
        timeout=60,
    )
    if not adopted:
        for relative in STUBS + SHARED:
            (root / relative).write_text(f"# old {relative}\n")
    git(root, "add", "-A", ":!third_party/keroack/infra")
    git(root, "commit", "-qm", "consumer")
    environment = os.environ.copy()
    environment["SETUP_LOG"] = posix(tmp_path / "setup.log")
    return root, pin, environment


def setup(
    root: Path,
    environment: dict[str, str],
    *arguments: str,
    shared: bool = False,
    cwd: Path | None = None,
) -> subprocess.CompletedProcess[str]:
    """Runs the project's stub, or with shared the pinned shared setup itself."""
    runner = root / "third_party/keroack/infra/tools/cmd/project/setup.sh"
    command = (
        [BASH or "bash", posix(runner), posix(root)]
        if shared
        else [BASH or "bash", posix(root / "setup.sh")]
    )
    return subprocess.run(
        [*command, *arguments],
        cwd=root if cwd is None else cwd,
        env=environment,
        capture_output=True,
        text=True,
        check=False,
        timeout=60,
    )


def log(tmp_path: Path) -> list[str]:
    path = tmp_path / "setup.log"
    return path.read_text().splitlines() if path.exists() else []


@pytest.fixture
def warm_consumer(tmp_path: Path) -> tuple[Path, dict[str, str], list[str]]:
    root, _, environment = consumer(tmp_path)
    (root / "pyproject.toml").write_text("# dependencies are fake\n")
    (root / "uv.lock").write_text("version = 1\n")
    tools = tmp_path / "tools"
    tools.mkdir()
    for tool in ("uv", "cargo", "python"):
        make_executable(tools / tool, "#!/bin/bash\n" + RECORD_CALL)
    for key in ("UV_CACHE_DIR", "literal_1", "WATCH_FILE"):
        environment.pop(key, None)
    environment.update(
        PATH=f"{tools}{os.pathsep}{environment['PATH']}",
        SETUP_PYTHON=posix(tools / "python"),
        SETUP_FAKE_ARTIFACTS="1",
    )
    plan = json.loads(
        subprocess.run(
            [
                REPOSITORY_ROOT / HOST_ENGINE,
                "--infra",
                root / "third_party/keroack/infra",
                "project",
                "plan",
                "--root",
                root,
                "--execution",
                "host",
            ],
            capture_output=True,
            text=True,
            check=True,
            timeout=60,
        ).stdout
    )
    assert plan["warm"] == [
        {"path": ".", "run": "uv run --locked pre-commit install-hooks"},
        {"path": "server", "run": "cargo fetch --locked"},
    ]
    outside, cwd = bash_pwd(tmp_path), bash_pwd(root)
    calls = [
        (
            "packages.sh",
            outside,
            "install",
            *(arg for cap in plan["development"]["capabilities"] for arg in ("--capability", cap)),
            "--elevation",
            "never",
        ),
        ("packages.sh", outside, "env", "--format", "sh"),
        ("packages.sh", outside, "cache", "env", "--format", "nul"),
        *((shlex.split(command)[0], cwd, *shlex.split(command)[1:]) for command in plan["sync"]),
        (
            "uv",
            outside,
            "run",
            "--directory",
            cwd,
            "--locked",
            "python",
            f"{cwd}/third_party/keroack/infra/tools/cmd/project/install-git-hooks.py",
            cwd,
            bash_pwd(root / "third_party/keroack/infra"),
        ),
        ("packages.sh", outside, "act", "config", "--write"),
        ("packages.sh", outside, "act", "config", "--root", cwd, "--write"),
        ("packages.sh", outside, "config", "apply"),
        ("packages.sh", outside, "cache", "env", "--format", "nul"),
        ("packages.sh", outside, "project", "artifacts", "--root", cwd),
        *(
            (
                shlex.split(step["run"])[0],
                bash_pwd(root / step["path"]),
                *shlex.split(step["run"])[1:],
            )
            for step in plan["warm"]
        ),
        ("packages.sh", cwd, "act", "config", "--root", ".", "--write"),
        (
            "fixture-act.sh",
            cwd,
            "--json",
            "workflow_dispatch",
            "-W",
            ".github/workflows/quality.yaml",
        ),
    ]
    return root, environment, ["\t".join(call) for call in calls]


@pytest.mark.parametrize(
    ("failure", "status"),
    [
        pytest.param(None, 0, id="success"),
        pytest.param(1, 43, id="provision"),
        pytest.param(2, 1, id="activation"),
        pytest.param(3, 1, id="development-cache"),
        pytest.param(4, 43, id="sync"),
        pytest.param(5, 43, id="hooks"),
        pytest.param(6, 0, id="advisory-act-config"),
        pytest.param(7, 0, id="advisory-git-act-config"),
        pytest.param(8, 1, id="config-apply"),
        pytest.param(9, 1, id="warm-cache"),
        pytest.param(10, 43, id="artifacts"),
        pytest.param(11, 43, id="root-warm"),
        pytest.param(12, 43, id="component-warm"),
        pytest.param(13, 43, id="workflow-configuration"),
        pytest.param(14, 43, id="workflow"),
    ],
)
def test_warm_runs_development_artifacts_each_planned_step_and_the_consumer_workflow_in_order(
    tmp_path: Path,
    warm_consumer: tuple[Path, dict[str, str], list[str]],
    failure: int | None,
    status: int,
) -> None:
    root, environment, calls = warm_consumer
    if failure is not None:
        environment["SETUP_FAIL_AT"] = str(failure)

    result = setup(root, environment, "warm", cwd=tmp_path)

    assert result.returncode == status, result.stdout + result.stderr
    assert log(tmp_path) == (calls[:failure] if status else calls)
    if failure == 6:
        assert "warning: act's configuration was not written" in result.stderr
    if failure == 7:
        assert "warning: git act's configuration was not written" in result.stderr


@pytest.mark.parametrize(
    ("records", "producer_status", "expected"),
    [
        pytest.param(
            b"UV_CACHE_DIR\0<literal>\0literal_1\0<literal>\0"
            b"WATCH_FILE\0<literal>\0WATCH_FILE\0another watch\0DONE\0\0",
            0,
            (b"<literal>", b"<literal>", b"unset"),
            id="literal-values-and-watches",
        ),
        pytest.param(b"DONE\0\0", 0, (b"unset", b"unset", b"unset"), id="done-only"),
        pytest.param(
            b"UV_CACHE_DIR\0\0literal_1\0\0DONE\0\0", 0, (b"", b"", b"unset"), id="empty-values"
        ),
        pytest.param(b"", 0, None, id="empty-stream"),
        pytest.param(b"UV_CACHE_DIR\0<literal>\0", 0, None, id="missing-done"),
        pytest.param(b"UV_CACHE_DIR\0", 0, None, id="missing-value"),
        pytest.param(b"UV_CACHE_DIR\0<literal>", 0, None, id="unterminated-value"),
        pytest.param(b"DONE", 0, None, id="unterminated-key"),
        pytest.param(b"DONE\0", 0, None, id="truncated-done"),
        pytest.param(b"DONE\0nonempty\0", 0, None, id="nonempty-done-value"),
        pytest.param(b"DONE\0\0extra\0", 0, None, id="trailing-record"),
        pytest.param(b"DONE\0\0DONE\0\0", 0, None, id="nonterminal-done"),
        pytest.param(b"BAD-NAME\0<literal>\0DONE\0\0", 0, None, id="invalid-name"),
        pytest.param(b"9BAD\0<literal>\0DONE\0\0", 0, None, id="leading-digit"),
        pytest.param(b"\0<literal>\0DONE\0\0", 0, None, id="empty-name"),
        pytest.param(b"PATH\0<literal>\0DONE\0\0", 0, None, id="reserved-path"),
        pytest.param(b"UV_CACHE_DIR\0<literal>\0DONE\0\0", 17, None, id="failed-producer"),
    ],
)
def test_warm_consumes_cache_records_as_literal_data_before_running_more_work(
    tmp_path: Path,
    warm_consumer: tuple[Path, dict[str, str], list[str]],
    records: bytes,
    producer_status: int,
    expected: tuple[bytes, bytes, bytes] | None,
) -> None:
    root, environment, calls = warm_consumer
    sentinels = [tmp_path / name for name in ("substitution", "backticks", "statement")]
    literal = (
        f'  $(touch "{posix(sentinels[0])}") `touch "{posix(sentinels[1])}"`\n'
        f'"; touch "{posix(sentinels[2])}"; # $HOME ${{HOME}} *?[x] \\ tail\n '
    ).encode()
    stream, observed = tmp_path / "cache.records", tmp_path / "cache.observed"
    stream.write_bytes(records.replace(b"<literal>", literal))
    environment.update(
        SETUP_CACHE_RECORDS=posix(stream),
        SETUP_CACHE_STATUS=str(producer_status),
        SETUP_CACHE_OBSERVED=posix(observed),
    )

    result = setup(root, environment, "warm", cwd=tmp_path)

    assert result.returncode == (1 if expected is None else 0), result.stdout + result.stderr
    assert log(tmp_path) == (calls[:3] if expected is None else calls)
    assert not any(path.exists() for path in sentinels)
    if expected is None:
        assert "error: the cache configuration is invalid" in result.stderr
        assert not observed.exists()
    else:
        assert observed.read_bytes() == b"".join(
            value.replace(b"<literal>", literal) + b"\0" for value in expected
        )


@pytest.fixture
def infra_root(tmp_path: Path) -> tuple[Path, dict[str, str]]:
    """The serving Infra is this isolated checkout, never the host engine's default."""
    root = tmp_path / "infra with spaces"
    sources = [
        "setup.sh",
        "go.mod",
        ".gitleaks.toml",
        "pyproject.toml",
        "tools/cmd/project/setup.sh",
        "provision/catalog.json",
        ".keroack/project.toml",
        ".keroack/agents.md",
        "scaffold/templates/registry.toml",
        *(
            str(path.relative_to(REPOSITORY_ROOT))
            for path in (
                *(REPOSITORY_ROOT / "scaffold/pre-commit").glob("*.yaml"),
                *(REPOSITORY_ROOT / "scaffold/agents").glob("*.md"),
            )
        ),
    ]
    # Infra's own part is Python's, without a package or images.
    layers = (*REGISTRY["project"]["layers"], *PYTHON["layers"])
    sources.extend(
        str(path.relative_to(REPOSITORY_ROOT))
        for layer in layers
        for path in sorted((REPOSITORY_ROOT / f"scaffold/templates/{layer}").rglob("*"))
        if path.is_file()
    )
    files = {relative: (REPOSITORY_ROOT / relative).read_text() for relative in sources}
    files["provision/packages.sh"] = (
        "#!/bin/bash\n"
        'if [[ "$1" == project ]]; then\n'
        '  infra="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"\n'
        f'  exec "{posix(REPOSITORY_ROOT / HOST_ENGINE)}" --infra "$infra" "$@"\n'
        "fi\n"
        'printf "unexpected packages\\t%s\\n" "$*" >> "$SETUP_LOG"\n'
        "exit 97\n"
    )
    files["install.sh"] = '#!/bin/bash\necho "unexpected install" >> "$SETUP_LOG"\nexit 97\n'
    files.update(
        {
            "setup.ps1": "# Infra's own PowerShell entry point\n",
            ".envrc": "# customized root environment\nexport PROJECT_ONLY=1\n",
            ".github/workflows/quality.yaml": "# Infra's own workflow\n",
            "custom.txt": "unrelated root content\n",
        }
    )
    files["setup.sh"] += "\n# Infra's own Bash entry point\n"
    initialize_repository(root, files)
    environment = os.environ.copy()
    environment["SETUP_LOG"] = posix(tmp_path / "setup.log")
    result = setup(root, environment, "refresh")
    assert result.returncode == 0, result.stdout + result.stderr
    for relative in (*REGISTRY["project"]["stubs"], "custom.txt"):
        if relative != "AGENTS.md":
            assert (root / relative).read_text() == files[relative], relative
    git(root, "add", "-A")
    git(root, "commit", "-qm", "managed root outputs")
    return root, environment


def test_root_precommit_is_the_exact_raw_rendering() -> None:
    result = subprocess.run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "pre-commit", "--root", REPOSITORY_ROOT],
        capture_output=True,
        check=True,
        timeout=60,
    )
    assert (REPOSITORY_ROOT / ".pre-commit-config.yaml").read_bytes() == result.stdout


@pytest.mark.parametrize("arguments", [("refresh", "--check"), ("verify", "--drift")])
def test_root_drift_checks_and_refresh_preserve_the_root_boundary(
    tmp_path: Path, infra_root: tuple[Path, dict[str, str]], arguments: tuple[str, ...]
) -> None:
    root, environment = infra_root
    untouched = {
        relative: (root / relative).read_bytes()
        for relative in (
            "setup.sh",
            "setup.ps1",
            ".envrc",
            ".github/workflows/quality.yaml",
            "custom.txt",
        )
    }
    managed = {
        relative: (root / relative).read_bytes() for relative in (*REGISTRY["shared"], "AGENTS.md")
    }
    # Root hook paths prove this is Infra semantics, without a consumer gitlink.
    assert (
        b"entry: bash provision/packages.sh project map --root ."
        in managed[".pre-commit-config.yaml"]
    )
    assert b"third_party/keroack/infra/" not in managed[".pre-commit-config.yaml"]
    before = tree_digest(root)
    index = (root / ".git/index").read_bytes()
    result = setup(root, environment, *arguments)
    assert result.returncode == 0, result.stdout + result.stderr
    assert "drift:" not in result.stdout
    assert tree_digest(root) == before
    assert (root / ".git/index").read_bytes() == index

    config = root / ".pre-commit-config.yaml"
    # Change only an argument, retaining every hook ID.
    config.write_bytes(managed[config.name].replace(b"--maxkb=512", b"--maxkb=513", 1))
    assert config.read_bytes() != managed[config.name]
    (root / ".editorconfig").write_text("root = false\n")
    git(root, "add", ".editorconfig")
    (root / ".editorconfig").write_text("root = false\n# unstaged edit\n")
    (root / "AGENTS.md").write_text("# drifted instructions\n")
    (root / "untracked.txt").write_text("keep this too\n")
    before = tree_digest(root)
    index = (root / ".git/index").read_bytes()
    result = setup(root, environment, *arguments)
    assert result.returncode == 1, result.stdout + result.stderr
    assert {line for line in result.stdout.splitlines() if line.startswith("drift:")} == {
        f"drift: {relative} differs from the selected Infra rendering"
        for relative in (".pre-commit-config.yaml", ".editorconfig", "AGENTS.md")
    }
    assert tree_digest(root) == before
    assert (root / ".git/index").read_bytes() == index

    result = setup(root, environment, "refresh")
    assert result.returncode == 0, result.stdout + result.stderr
    assert set(result.stdout.splitlines()) == {
        f"refreshed {relative}"
        for relative in (".pre-commit-config.yaml", ".editorconfig", "AGENTS.md")
    }
    for relative, content in managed.items():
        assert (root / relative).read_bytes() == content, relative
    for relative, content in untouched.items():
        assert (root / relative).read_bytes() == content, relative
    assert (root / "untracked.txt").read_text() == "keep this too\n"
    assert (root / ".git/index").read_bytes() == index
    result = setup(root, environment, "refresh", "--check")
    assert result.returncode == 0, result.stdout + result.stderr
    assert not (root / ".gitmodules").exists()
    assert not (root / "third_party").exists()
    assert log(tmp_path) == []


def test_setup_retires_its_shell_renderer() -> None:
    source = (REPOSITORY_ROOT / "tools/cmd/project/setup.sh").read_text()
    assert "https://github.com/keroack/infra.git" not in source
    for name in (
        "stub_paths",
        "stub_template",
        "render_stub",
        "envrc_stub_lines",
        "resolved_directory",
        "report_drift",
        "refresh_stubs",
    ):
        assert f"function {name}()" not in source


def test_refresh_repairs_missing_managed_inputs_without_planning(tmp_path: Path) -> None:
    root, pin, environment = consumer(tmp_path)
    # A lane plan refuses an unfinished dependency-preparation hook; refresh repairs
    # the managed files without needing that hook or dependency manifests and locks.
    with (root / ".keroack/project.toml").open("a") as marker:
        marker.write('\n[hooks]\npre-sync = "tools/missing-hook.sh"\n')
    for relative in (".pre-commit-config.yaml", "setup.ps1", "AGENTS.md"):
        (root / relative).unlink()
    (root / "uv.lock").write_text("invalid lock\n")
    plan = subprocess.run(
        [REPOSITORY_ROOT / HOST_ENGINE, "project", "plan", "--root", root],
        capture_output=True,
        text=True,
        check=False,
        timeout=60,
    )
    assert plan.returncode != 0
    assert "hooks.pre-sync" in plan.stderr
    before, index = tree_digest(root), (root / ".git/index").read_bytes()
    result = setup(root, environment, "verify", "--drift")
    assert result.returncode == 1, result.stdout + result.stderr
    assert "drift: .pre-commit-config.yaml is missing" in result.stdout
    assert tree_digest(root) == before
    assert (root / ".git/index").read_bytes() == index

    result = setup(root, environment, "refresh")
    assert result.returncode == 0, result.stdout + result.stderr
    assert set(result.stdout.splitlines()) == {
        f"refreshed {relative}"
        for relative in (".pre-commit-config.yaml", "setup.ps1", "AGENTS.md")
    }
    assert setup(root, environment, "refresh", "--check").returncode == 0
    assert (root / "uv.lock").read_text() == "invalid lock\n"
    service = started_files("python-service")
    assert (root / "pyproject.toml").read_text() == service["pyproject.toml"]
    assert not (root / "tools/missing-hook.sh").exists()
    assert (root / ".git/index").read_bytes() == index
    assert git(root, "rev-parse", ":third_party/keroack/infra").stdout.strip() == pin
    assert log(tmp_path) == []


def test_refresh_renders_agy_s_hooks_file_into_a_consumer_without_it(tmp_path: Path) -> None:
    # Consumers that adopted an Infra from before the file get it when their pin moves.
    root, _, environment = consumer(tmp_path)
    hooks = root / ".agents/hooks.json"
    hooks.unlink(missing_ok=True)
    drift = setup(root, environment, "refresh", "--check")
    assert (drift.returncode, drift.stdout.splitlines()) == (
        1,
        ["drift: .agents/hooks.json is missing or is not a physical regular file"],
    )
    result = setup(root, environment, "refresh")
    assert (result.returncode, result.stdout.splitlines()) == (0, ["refreshed .agents/hooks.json"])
    template = REPOSITORY_ROOT / "scaffold/templates/base/.agents/hooks.json"
    assert hooks.read_bytes() == template.read_bytes()


def test_an_adopted_consumer_has_no_drift(tmp_path: Path) -> None:
    root, _, environment = consumer(tmp_path)
    result = setup(root, environment, "refresh", "--check")
    assert result.returncode == 0, result.stdout + result.stderr
    assert "drift:" not in result.stdout
    # What an older pin's bump, and the drift hook it rendered, run on the new pin.
    assert setup(root, environment, "verify", "--drift").returncode == 0
    assert setup(root, environment, "verify").returncode != 0


def test_drift_names_each_stub_link_and_the_rendered_hook_configuration(tmp_path: Path) -> None:
    root, _, environment = consumer(tmp_path)
    (root / "setup.ps1").write_text("# edited\n")
    (root / ".editorconfig").write_text("root = false\n")
    (root / ".envrc").write_text("export EXTRA=1\n" + (root / ".envrc").read_text())
    (root / ".claude/rules/python.md").unlink()
    (root / ".claude/rules/python.md").symlink_to(tmp_path / "elsewhere.md")
    config = root / ".pre-commit-config.yaml"
    config.write_text(config.read_text().replace("rev: ", "rev: v0.0.0-", 1))
    # The gitlink is Infra's only pin, from Infra's own repository.
    (root / ".gitmodules").write_text(GITMODULES.replace("keroack/infra.git", "fork/infra.git"))
    result = setup(root, environment, "refresh", "--check")
    assert result.returncode == 1
    assert "drift: .gitmodules does not register the canonical Infra submodule url" in (
        result.stdout
    )
    assert "drift: setup.ps1 differs from the selected Infra rendering" in result.stdout
    assert "drift: .envrc differs from the selected Infra rendering" in result.stdout
    assert "drift: .claude/rules/python.md does not resolve into Infra" in (result.stdout)
    assert (
        "drift: .pre-commit-config.yaml differs from the selected Infra rendering" in result.stdout
    )
    assert "drift: .editorconfig differs from the selected Infra rendering" in result.stdout
    assert "drift: setup.sh" not in result.stdout


def test_refresh_rewrites_the_stubs_and_keeps_project_envrc_lines(tmp_path: Path) -> None:
    root, _, environment = consumer(tmp_path, adopted=False)
    # A stub rendered before the contract passes a kind and a profile, which the shared setup no
    # longer takes: the shared setup itself replaces it.
    result = setup(root, environment, "refresh", shared=True)
    assert result.returncode == 0, result.stderr
    assert "note: .envrc opened with no stub block" in result.stdout
    for relative in STUBS + SHARED:
        assert (root / relative).read_text() == render(relative, root), relative
    assert os.access(root / "setup.sh", os.X_OK)
    envrc = root / ".envrc"
    envrc.write_text(envrc.read_text() + "export PROJECT_ONLY=1\n")
    (root / "setup.ps1").write_text("# drifted\n")
    result = setup(root, environment, "refresh")
    assert result.returncode == 0, result.stderr
    assert result.stdout.splitlines() == ["refreshed setup.ps1"]
    assert envrc.read_text() == render(".envrc", root) + "export PROJECT_ONLY=1\n"
    assert setup(root, environment, "refresh", "--check").returncode == 0
    # The project's own instructions follow Infra's in its AGENTS.md.
    (root / ".keroack/agents.md").write_text("## Project\n\nIts own.\n")
    assert "drift: AGENTS.md" in setup(root, environment, "refresh", "--check").stdout
    assert setup(root, environment, "refresh").stdout.splitlines() == ["refreshed AGENTS.md"]
    assert (root / "AGENTS.md").read_text().endswith("\n\n## Project\n\nIts own.\n")


@pytest.mark.parametrize("annotated", [False, True], ids=["legacy", "annotated"])
@pytest.mark.parametrize("newline", [b"\n", b"\r\n"], ids=["lf", "crlf"])
@pytest.mark.parametrize("final_newline", [False, True], ids=["no-final-newline", "final-newline"])
def test_refresh_migrates_known_envrc_openings_without_changing_suffix_bytes(
    tmp_path: Path, annotated: bool, newline: bytes, final_newline: bool
) -> None:
    root, _, environment = consumer(tmp_path)
    envrc = root / ".envrc"
    legacy = envrc.read_bytes().removeprefix(ENVRC_NATIVE_GAP)
    opening = (ENVRC_NATIVE_GAP if annotated else b"") + legacy
    # Legacy openings drift on their own; annotated ones may have a stale managed body.
    if annotated:
        opening = opening.replace(b"watch_file ", b"watch_file stale ", 1)
    suffix = b"\n# project-owned \xc3\xa9\r\nexport PROJECT_ONLY='  keep  '\r\n\t# tail  "
    if final_newline:
        suffix += newline
    envrc.write_bytes(opening.replace(b"\n", newline) + suffix)
    git(root, "add", ".envrc")
    before, index = tree_digest(root), (root / ".git/index").read_bytes()

    result = setup(root, environment, "refresh", "--check")

    assert result.returncode == 1, result.stdout + result.stderr
    assert (
        result.stdout.splitlines()[0] == "drift: .envrc differs from the selected Infra rendering"
    )
    assert tree_digest(root) == before
    assert (root / ".git/index").read_bytes() == index

    result = setup(root, environment, "refresh")

    assert result.returncode == 0, result.stdout + result.stderr
    assert result.stdout.splitlines() == ["refreshed .envrc"]
    assert envrc.read_bytes() == ENVRC_NATIVE_GAP + legacy + suffix
    assert envrc.read_bytes() == render(".envrc", root).encode() + suffix
    assert (root / ".git/index").read_bytes() == index
    before = tree_digest(root)
    result = setup(root, environment, "refresh", "--check")
    assert result.returncode == 0, result.stdout + result.stderr
    assert tree_digest(root) == before
    assert (root / ".git/index").read_bytes() == index
    assert setup(root, environment, "refresh").stdout == ""
    assert tree_digest(root) == before


@pytest.mark.parametrize(
    "opening",
    [
        b"# Keroack's environment is project-owned\n",
        b"# Native gap: unrelated project environment.\n",
        ENVRC_NATIVE_GAP + b"# unrelated summary\n",
        b"# Keroack's environment, from the pinned Infra's direnv library (Infra's\n"
        b"# unrelated summary\n",
        b"export PROJECT_ONLY=1\n",
    ],
    ids=[
        "similar-summary",
        "different-reason",
        "intervening-summary",
        "different-summary-continuation",
        "later-sentinel",
    ],
)
def test_refresh_does_not_admit_an_unrelated_envrc_opening(tmp_path: Path, opening: bytes) -> None:
    root, _, environment = consumer(tmp_path)
    envrc = root / ".envrc"
    legacy = envrc.read_bytes().removeprefix(ENVRC_NATIVE_GAP)
    envrc.write_bytes(opening + legacy + b"export DO_NOT_RETAIN=1\n")

    result = setup(root, environment, "refresh")

    assert result.returncode == 0, result.stdout + result.stderr
    assert "note: .envrc opened with no stub block; it is replaced whole" in result.stdout
    assert envrc.read_bytes() == ENVRC_NATIVE_GAP + legacy


@pytest.mark.parametrize("defect", ["invalid-marker", "linked-marker-directory"])
def test_bump_refuses_invalid_marker_before_moving_the_pin(tmp_path: Path, defect: str) -> None:
    root, old, environment = consumer(tmp_path)
    infra = root / "third_party/keroack/infra"
    git(infra, "commit", "--allow-empty", "-qm", "next pin")
    new = git(infra, "rev-parse", "HEAD").stdout.strip()
    git(infra, "checkout", "-q", "--detach", old)
    if defect == "invalid-marker":
        (root / ".keroack/project.toml").write_text("invalid marker\n")
    else:
        destination = tmp_path / "marker directory"
        (root / ".keroack").rename(destination)
        (root / ".keroack").symlink_to(destination, target_is_directory=True)
    before, index = tree_digest(root), (root / ".git/index").read_bytes()

    result = setup(root, environment, "bump", new)

    assert result.returncode != 0, result.stdout + result.stderr
    assert git(root, "rev-parse", ":third_party/keroack/infra").stdout.strip() == old
    assert git(infra, "rev-parse", "HEAD").stdout.strip() == old
    assert (root / ".git/index").read_bytes() == index
    assert tree_digest(root) == before
    assert log(tmp_path) == []


@pytest.mark.parametrize("drift", [False, True])
def test_bump_moves_the_gitlink_and_nothing_else(tmp_path: Path, drift: bool) -> None:
    root, old, environment = consumer(tmp_path)
    infra = root / "third_party/keroack/infra"
    with (root / ".keroack/project.toml").open("a") as marker:
        marker.write('\n[hooks]\npre-sync = "tools/missing-hook.sh"\n')
    if drift:
        (root / "setup.ps1").write_text("# committed project edit\n")
    git(root, "add", ".keroack/project.toml", "setup.ps1")
    git(root, "commit", "-qm", "project sync hook pending")
    (infra / "marker.txt").write_text("next\n")
    new_setup = infra / "tools/cmd/project/setup.sh"
    new_setup.write_text(
        new_setup.read_text().replace('\nmain "$@"\n', '\nprintf "new-pin setup\\n"\nmain "$@"\n')
    )
    git(infra, "add", "marker.txt", "tools/cmd/project/setup.sh")
    git(infra, "commit", "-qm", "next")
    new = git(infra, "rev-parse", "HEAD").stdout.strip()
    git(infra, "checkout", "-q", "--detach", old)
    # Bump and its new-pin check must also work with no jq available.
    tools = tmp_path / "bump tools"
    tools.mkdir()
    for name in ("bash", "git", "dirname"):
        executable = shutil.which(name)
        assert executable is not None, name
        shutil.copy2(executable, tools / name)
    environment["PATH"] = posix(tools)
    images = root / ".github/workflows/build-image.yaml"
    pinned = images.read_text()
    quality = root / ".github/workflows/quality.yaml"
    pinned_quality = quality.read_text()
    result = setup(root, environment, "bump", new)
    # The gitlink is the only pin, and bump moves it alone: both workflow stubs, which name the
    # gitlink's commit, stay as they were and drift until refresh rewrites them.
    assert result.returncode == 1, result.stdout + result.stderr
    assert "new-pin setup\n" in result.stdout
    assert (
        "drift: .github/workflows/build-image.yaml differs from the selected Infra rendering"
        in result.stdout
    )
    assert (
        "drift: .github/workflows/quality.yaml differs from the selected Infra rendering"
        in result.stdout
    )
    assert ("drift: setup.ps1 differs from the selected Infra rendering" in result.stdout) is drift
    assert git(root, "rev-parse", ":third_party/keroack/infra").stdout.strip() == new
    assert git(infra, "rev-parse", "HEAD").stdout.strip() == new
    assert images.read_text() == pinned
    assert f"keroack/infra/.github/actions/images@{old}\n" in pinned
    assert quality.read_text() == pinned_quality
    assert f"keroack/infra/.github/actions/plan@{old}\n" in pinned_quality
    assert "rewrote" not in result.stdout
    assert git(root, "status", "--porcelain").stdout == "M  third_party/keroack/infra\n"
    assert setup(root, environment, "bump", "main").returncode != 0


@pytest.mark.parametrize("cached", [True, False])
def test_doctor_asks_each_tool_offline_and_the_engine_for_the_jobs(
    tmp_path: Path, cached: bool
) -> None:
    root, _, environment = consumer(tmp_path)
    (root / "uv.lock").write_text("version = 1\n")
    tools = tmp_path / "tools"
    tools.mkdir()
    # uv's dry run plans from the lock alone and names what it would download.
    make_executable(
        tools / "uv",
        '#!/bin/bash\nprintf "uv\\t%s\\t%s\\n" "$*" "$UV_CACHE_DIR" >> "$SETUP_LOG"\n'
        + ("echo 'Would install 1 package'\n" if cached else "echo 'Would download 1 package'\n"),
    )
    make_executable(tools / "cargo", '#!/bin/bash\nprintf "cargo\\t%s\\n" "$*" >> "$SETUP_LOG"\n')
    environment["PATH"] = f"{tools}{os.pathsep}{environment['PATH']}"

    result = setup(root, environment, "doctor", "--offline")

    assert result.returncode == (0 if cached else 1), result.stdout + result.stderr
    calls = log(tmp_path)
    uv = [call for call in calls if call.startswith("uv\t")]
    assert len(uv) == 1
    assert uv[0].startswith("uv\tsync --locked --offline --dry-run ")
    assert uv[0].endswith("\t/cache/uv")
    assert "cargo\tfetch --locked --offline" in calls
    cwd = bash_pwd(root)
    infra = f"{cwd}/third_party/keroack/infra"
    actions = (
        f"--workflow\t{infra}/.github/actions/plan/action.yaml"
        f"\t--workflow\t{infra}/.github/actions/lane/action.yaml"
    )
    assert f"packages.sh\t{cwd}\tact\tdoctor\t--root\t{cwd}\t{actions}" in calls
    assert "offline: ok the crates Cargo.lock names" in result.stdout
    assert "offline: ok the runner image" in result.stdout
    if cached:
        assert "offline: ok the packages uv.lock names" in result.stdout
    else:
        assert "offline: missing the packages uv.lock names" in result.stdout
        assert "Run 'bash setup.sh warm' online" in result.stdout
    assert setup(root, environment, "doctor").returncode == 1


def test_doctor_fails_on_drift_in_the_files_config_apply_writes(tmp_path: Path) -> None:
    """The machine's collector timer failed for a day after Infra removed the engine binary its
    unit named, and nothing said so (2026-10-22); the cache placement, direnv's configuration and
    the tmpfiles rules drift as silently."""
    root, _, environment = consumer(tmp_path)
    (root / "uv.lock").write_text("version = 1\n")
    tools = tmp_path / "tools"
    tools.mkdir()
    make_executable(tools / "uv", "#!/bin/bash\necho 'Would install 1 package'\n")
    make_executable(tools / "cargo", "#!/bin/bash\n")
    environment["PATH"] = f"{tools}{os.pathsep}{environment['PATH']}"
    environment["CONFIG_STALE"] = "/state/keroack/infra/cache-placement.env"

    result = setup(root, environment, "doctor", "--offline")

    assert result.returncode == 1, result.stdout + result.stderr
    assert f"packages.sh\t{bash_pwd(root)}\tconfig\tapply\t--check" in log(tmp_path)
    assert "config: stale /state/keroack/infra/cache-placement.env" in result.stdout
    assert "offline: missing" not in result.stdout
    assert "Run 'bash setup.sh warm'" not in result.stdout


def test_doctor_reports_the_go_module_caches_size(tmp_path: Path) -> None:
    """Go's module cache has no cleaner but Go's own full clean, so the operator reads its size
    and chooses when to run it."""
    root, _, environment = consumer(tmp_path)
    modules = tmp_path / "go modules"
    (modules / "cache").mkdir(parents=True)
    (modules / "cache" / "module.zip").write_bytes(b"m" * (2 << 20))
    records = tmp_path / "cache records"
    records.write_bytes(b"UV_CACHE_DIR\0/cache/uv\0GOMODCACHE\0" + bytes(modules) + b"\0DONE\0\0")
    environment["SETUP_CACHE_RECORDS"] = str(records)

    result = setup(root, environment, "doctor", "--offline")

    expected = subprocess.run(
        ["du", "-sh", "--", modules], capture_output=True, text=True, check=True
    ).stdout.split()[0]
    assert f"go-mod: {expected} in {modules}; 'go clean -modcache' empties it\n" in result.stdout


def test_doctor_finds_the_declared_artifacts_where_warm_keeps_them(tmp_path: Path) -> None:
    root, _, environment = consumer(tmp_path)
    body = b"tool\n"
    digest = hashlib.sha256(body).hexdigest()
    with (root / ".keroack/project.toml").open("a", encoding="utf-8") as marker:
        marker.write(
            f'[[artifacts]]\nname = "tool.jar"\nurl = "https://example.invalid/tool.jar"\n'
            f'sha256 = "{digest}"\nsize = {len(body)}\n'
        )
    downloads = tmp_path / "downloads"
    downloads.mkdir()
    environment["KEROACK_DOWNLOAD_CACHE"] = str(downloads)
    result = setup(root, environment, "doctor", "--offline")
    assert result.returncode == 1
    assert "offline: missing the declared artifacts" in result.stdout
    (downloads / f"tool.jar-{digest}").write_bytes(body)
    result = setup(root, environment, "doctor", "--offline")
    assert "offline: ok the declared artifacts" in result.stdout, result.stdout + result.stderr


def test_the_stub_refuses_a_pin_that_is_not_checked_out(tmp_path: Path) -> None:
    root, _, environment = consumer(tmp_path)
    infra = root / "third_party/keroack/infra"
    git(infra, "commit", "-q", "--allow-empty", "-m", "moved")
    result = setup(root, environment, "check")
    assert result.returncode == 1
    assert "is not checked out at its recorded gitlink" in result.stderr
    assert log(tmp_path) == []


def test_the_stub_and_the_shared_setup_hold_no_kind(tmp_path: Path) -> None:
    for stub in ("setup.sh", "setup.ps1"):
        text = (REPOSITORY_ROOT / "scaffold/templates/base" / stub).read_text()
        assert "__PROJECT_KIND__" not in text
    make_executable(tmp_path / "unused", "#!/bin/bash\n")


def test_setup_refresh_check_enforces_canonical_submodule_store_and_hook_view(
    tmp_path: Path,
) -> None:
    canonical, pin, environment = consumer(tmp_path / "canonical")
    result = setup(canonical, environment, "refresh", "--check")
    assert result.returncode == 0, result.stdout + result.stderr
    assert (canonical / ".agents/rules/bash.md").resolve() == (
        canonical / "third_party/keroack/infra/.agents/rules/bash.md"
    ).resolve()
    hook_view = subprocess.run(
        [BASH or "bash", posix(canonical / ".agents/hooks/run.sh"), "view"],
        cwd=canonical,
        capture_output=True,
        text=True,
        check=False,
    )
    assert hook_view.returncode == 0, hook_view.stderr
    assert hook_view.stdout.strip() == posix(
        canonical / f".git/modules/keroack/infra/keroack-hook/{pin}"
    )

    standalone, standalone_pin, standalone_env = consumer(tmp_path / "standalone")
    infra = standalone / "third_party/keroack/infra"
    (infra / ".git").unlink()
    shutil.move(str(standalone / ".git/modules/keroack/infra"), str(infra / ".git"))
    git(infra, "config", "--unset", "core.worktree")
    before_source = tree_digest(infra)
    before_index = (standalone / ".git/index").read_bytes()
    before_head = git(infra, "rev-parse", "HEAD").stdout.strip()
    assert before_head == standalone_pin
    rejected = setup(standalone, standalone_env, "refresh", "--check")
    assert rejected.returncode != 0
    assert (
        "third_party/keroack/infra must use the registered keroack/infra submodule Git directory"
        in rejected.stderr
    )
    assert tree_digest(infra) == before_source
    assert (standalone / ".git/index").read_bytes() == before_index
    assert git(infra, "rev-parse", "HEAD").stdout.strip() == before_head
    standalone_hook = subprocess.run(
        [BASH or "bash", posix(standalone / ".agents/hooks/run.sh"), "view"],
        cwd=standalone,
        capture_output=True,
        text=True,
        check=False,
    )
    assert standalone_hook.returncode != 0
    assert "holds no commit" in standalone_hook.stderr


@pytest.mark.parametrize("hide_untracked", [False, True])
def test_setup_refuses_untracked_infra_files_even_when_git_hides_them(
    tmp_path: Path, hide_untracked: bool
) -> None:
    root, _, environment = consumer(tmp_path)
    infra = root / "third_party/keroack/infra"
    if hide_untracked:
        git(infra, "config", "status.showUntrackedFiles", "no")
    (infra / "untracked.txt").write_text("untracked\n", encoding="utf-8")
    before = tree_digest(root)

    result = setup(root, environment, "refresh", "--check")

    assert result.returncode != 0
    assert "third_party/keroack/infra worktree is not clean" in result.stderr
    assert log(tmp_path) == []
    assert tree_digest(root) == before


def test_setup_ignores_replacement_objects_and_preserves_submodule_index(tmp_path: Path) -> None:
    root, pin, environment = consumer(tmp_path)
    infra = root / "third_party/keroack/infra"
    store = root / ".git/modules/keroack/infra"
    packages = infra / "provision/packages.sh"
    stat = packages.stat()
    os.utime(packages, ns=(stat.st_atime_ns, stat.st_mtime_ns + 5_000_000_000))
    before_store = {p.relative_to(store): p.read_bytes() for p in store.rglob("*") if p.is_file()}
    before_root_index = (root / ".git/index").read_bytes()

    ok = setup(root, environment, "refresh", "--check")
    assert ok.returncode == 0, ok.stderr
    assert {
        p.relative_to(store): p.read_bytes() for p in store.rglob("*") if p.is_file()
    } == before_store
    assert (root / ".git/index").read_bytes() == before_root_index

    packages.write_text("#!/bin/bash\necho evil\n", encoding="utf-8")
    git(infra, "add", "provision/packages.sh")
    dirty_tree = git(infra, "write-tree").stdout.strip()
    forged = git(infra, "commit-tree", dirty_tree, "-p", pin, "-m", "forged").stdout.strip()
    git(infra, "replace", pin, forged)
    assert git(infra, "status", "--porcelain=v1").stdout == ""

    bad = setup(root, environment, "refresh", "--check")
    assert bad.returncode != 0
    assert "third_party/keroack/infra worktree is not clean" in bad.stderr
    assert log(tmp_path) == []
