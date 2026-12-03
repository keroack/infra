"""The workspace verb: a new product's repositories, each scaffolded, set up, committed and
through its local CI, then registered with the coordinator as one workspace with its mission."""

import os
import shutil
import subprocess
from pathlib import Path

import pytest

from conftest import BASH, REPOSITORY_ROOT, bash_pwd, git, make_executable, posix

pytestmark = pytest.mark.heavy

WORKSPACE = REPOSITORY_ROOT / "tools/cmd/project/workspace.sh"

requires_bash = pytest.mark.skipif(BASH is None, reason="bash is required")


def fake_infra(tmp_path: Path) -> tuple[Path, Path]:
    """Record engine resolution, creation and each subsequent lifecycle boundary."""
    infra = tmp_path / "infra with spaces"
    (infra / "tools/cmd/project").mkdir(parents=True)
    shutil.copy2(WORKSPACE, infra / "tools/cmd/project/workspace.sh")
    log = tmp_path / "steps"
    engine = infra / "engine with spaces"
    make_executable(
        infra / "install.sh",
        f"""#!/bin/sh
set -eu
printf 'resolve' >> "{posix(log)}"
printf ' <%s>' "$@" >> "{posix(log)}"
printf '\\n' >> "{posix(log)}"
if [ "${{FAIL_AT:-}}" = resolve ]; then echo 'resolution failed' >&2; exit 41; fi
printf '%s\\n' "{posix(engine)}"
""",
    )
    make_executable(
        engine,
        f"""#!/bin/bash
set -euo pipefail
printf 'create' >> "{posix(log)}"
printf ' <%s>' "$@" >> "{posix(log)}"
printf '\\n' >> "{posix(log)}"
destination="$6"
if [[ "${{FAIL_AT:-}}" == create ]]; then echo 'creation failed' >&2; exit 42; fi
mkdir -p "$destination"
git -C "$destination" init -q
logged='printf "act %s %s\\n" "${{PWD##*/}}" "$*" >> "{posix(log)}"'
git -C "$destination" config alias.act "!f() {{ $logged; }}; f"
printf '#!/bin/bash\\nprintf "commit %%s\\\\n" "${{PWD##*/}}" >> "{posix(log)}"\\n' \\
  > "$destination/.git/hooks/post-commit"
chmod +x "$destination/.git/hooks/post-commit"
printf '#!/bin/bash\\nprintf "%%s %%s\\\\n" "${{PWD##*/}}" "$*" >> "{posix(log)}"\\n' \\
  > "$destination/setup.sh"
""",
    )
    return infra, log


IDENTITY = {
    "GIT_AUTHOR_NAME": "T",
    "GIT_AUTHOR_EMAIL": "t@example.invalid",
    "GIT_COMMITTER_NAME": "T",
    "GIT_COMMITTER_EMAIL": "t@example.invalid",
}


def coordinator(tmp_path: Path, log: Path) -> Path:
    command = tmp_path / "coordinator"
    make_executable(command, f'#!/bin/bash\nprintf "register %s\\n" "$*" >> "{posix(log)}"\n')
    return command


@requires_bash
@pytest.mark.parametrize("platforms", ["web,linux", "all"])
def test_a_workspace_starts_each_repository_and_registers_them_with_its_mission(
    tmp_path: Path, platforms: str
) -> None:
    infra, log = fake_infra(tmp_path)
    parent = tmp_path / "products with spaces"
    parent.mkdir()
    infra_root, parent_root = bash_pwd(infra), bash_pwd(parent)
    command = coordinator(tmp_path, log)

    result = subprocess.run(
        [
            BASH or "bash",
            posix(infra / "tools/cmd/project/workspace.sh"),
            "--parent",
            posix(parent),
            "--name",
            "beta",
            "--mission",
            "Ship the beta.",
            "--coordinator",
            posix(command),
            "python-service:beta-api",
            f"flutter-app:beta-app:{platforms}",
        ],
        capture_output=True,
        text=True,
        check=False,
        env={**os.environ, **IDENTITY},
    )

    assert result.returncode == 0, result.stderr
    assert log.read_text(encoding="utf-8").splitlines() == [
        f"resolve <--checkout> <{infra_root}> <engine-path>",
        f"create <--infra> <{infra_root}> <project> <create> "
        f"<--root> <{parent_root}/beta-api> <--starter> <python-service>",
        "beta-api development",
        "commit beta-api",
        "act beta-api workflow_dispatch -W .github/workflows/quality.yaml",
        f"create <--infra> <{infra_root}> <project> <create> "
        f"<--root> <{parent_root}/beta-app> <--starter> <flutter-app> "
        f"<--platforms> <{platforms}>",
        "beta-app development",
        "commit beta-app",
        "act beta-app workflow_dispatch -W .github/workflows/quality.yaml",
        "register workspace add beta --mission Ship the beta.",
        f"register repo add {parent_root}/beta-api --workspace beta --name beta-api",
        f"register repo add {parent_root}/beta-app --workspace beta --name beta-app",
    ]
    for repository in ("beta-api", "beta-app"):
        subject = git(parent / repository, "log", "-1", "--format=%s").stdout.strip()
        assert subject == f"feat: scaffold {repository}"


def test_workspace_retires_the_shell_renderer() -> None:
    assert "scaffold/bin/scaffold-project.sh" not in WORKSPACE.read_text(encoding="utf-8")


@requires_bash
@pytest.mark.parametrize(
    ("failure", "status", "diagnostic"),
    [("resolve", 41, "resolution failed"), ("create", 42, "creation failed")],
)
def test_workspace_stops_when_engine_resolution_or_creation_fails(
    tmp_path: Path, failure: str, status: int, diagnostic: str
) -> None:
    infra, log = fake_infra(tmp_path)
    parent = tmp_path / "products"
    parent.mkdir()
    infra_root, parent_root = bash_pwd(infra), bash_pwd(parent)
    command = coordinator(tmp_path, log)

    result = subprocess.run(
        [
            BASH or "bash",
            posix(infra / "tools/cmd/project/workspace.sh"),
            "--parent",
            posix(parent),
            "--name",
            "beta",
            "--mission",
            "Ship the beta.",
            "--coordinator",
            posix(command),
            "go-module:beta-tool",
            "python-service:beta-api",
        ],
        capture_output=True,
        text=True,
        check=False,
        env={**os.environ, **IDENTITY, "FAIL_AT": failure},
    )

    assert result.returncode == status, result.stderr
    assert diagnostic in result.stderr
    expected = [f"resolve <--checkout> <{infra_root}> <engine-path>"]
    if failure == "create":
        expected.append(
            f"create <--infra> <{infra_root}> <project> <create> "
            f"<--root> <{parent_root}/beta-tool> <--starter> <go-module>"
        )
    assert log.read_text(encoding="utf-8").splitlines() == expected
    assert list(parent.iterdir()) == []
    assert "COORDINATOR" not in result.stdout


@requires_bash
def test_a_workspace_without_a_coordinator_says_how_to_register(tmp_path: Path) -> None:
    infra, log = fake_infra(tmp_path)
    parent = tmp_path / "products"
    parent.mkdir()

    result = subprocess.run(
        [
            BASH or "bash",
            posix(infra / "tools/cmd/project/workspace.sh"),
            "--parent",
            posix(parent),
            "--name",
            "beta",
            "--mission",
            "Ship the beta.",
            "go-module:beta-tool",
        ],
        capture_output=True,
        text=True,
        check=False,
        env={**os.environ, **IDENTITY},
    )

    assert result.returncode == 0, result.stderr
    assert "workspace add beta --mission" in result.stdout
    assert f"repo add {bash_pwd(parent)}/beta-tool --workspace beta" in result.stdout
    assert not any(line.startswith("register") for line in log.read_text().splitlines())


@requires_bash
@pytest.mark.parametrize(
    "arguments",
    [
        ["--name", "beta", "--mission", "m", "go-module:tool"],
        ["--parent", ".", "--mission", "m", "go-module:tool"],
        ["--parent", ".", "--name", "beta", "go-module:tool"],
        ["--parent", ".", "--name", "beta", "--mission", "m"],
        ["--parent", ".", "--name", "beta", "--mission", "m", "tool"],
        ["--parent", ".", "--name", "b eta", "--mission", "m", "go-module:tool"],
    ],
)
def test_a_workspace_refuses_what_it_cannot_start(tmp_path: Path, arguments: list[str]) -> None:
    infra, log = fake_infra(tmp_path)

    result = subprocess.run(
        [BASH or "bash", posix(infra / "tools/cmd/project/workspace.sh"), *arguments],
        cwd=tmp_path,
        capture_output=True,
        text=True,
        check=False,
    )

    assert result.returncode != 0
    assert "Usage: workspace.sh" in result.stderr
    assert not log.exists()
