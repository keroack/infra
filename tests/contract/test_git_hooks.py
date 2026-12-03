import importlib.util
import json
import os
import shlex
import shutil
import stat
import subprocess
import sys
from contextlib import nullcontext
from pathlib import Path
from types import SimpleNamespace
from typing import BinaryIO, cast

import pytest
import yaml

from conftest import (
    BASH,
    REPOSITORY_ROOT,
    git,
    initialize_repository,
    make_executable,
    posix,
    rendered_pre_commit,
    run,
)

RECORDS = (".agents/PLANS.md", ".agents/TASKS.md")
PREVIOUS_ADAPTER = b"""#!/bin/bash

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
helper="$root/.agents/hooks/clean-execution-memory.py"
if [[ ! -f "$helper" ]]; then
  helper="$root/third_party/keroack/infra/.agents/hooks/clean-execution-memory.py"
fi
[[ -f "$helper" && ! -L "$helper" ]] || {
  printf 'error: native commit cleanup helper is unavailable in %s\\n' "$root" >&2
  exit 1
}
exec uv run --directory "$root" --locked python "$helper" "$hook_dir/pre-commit.framework" "$@"
"""
HOOK_DIR_ADAPTER = b"""#!/bin/bash

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
exec uv run --directory "$root" --locked python -m pre_commit hook-impl \\
  --config=.pre-commit-config.yaml --hook-type=pre-commit --hook-dir "$hook_dir" -- "$@"
"""
FOLDING_ADAPTER = b"""#!/bin/bash

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
command -v uv > /dev/null || {
  printf 'error: the pre-commit hook needs uv on PATH; add it or run "bash setup.sh development" in %s, then commit again\\n' "$root" >&2
  exit 1
}

# A preserved user hook runs here rather than inside pre-commit, which cannot
# resolve POSIX shebangs such as #!/bin/bash on native Windows.
legacy="$hook_dir/pre-commit.legacy"
legacy_status=0
if [[ -f "$legacy" && -x "$legacy" ]]; then
  PRE_COMMIT_RUNNING_LEGACY=1 "$legacy" "$@" || legacy_status=$?
fi

hooks=(uv run --directory "$root" --locked python -m pre_commit hook-impl
  --config=.pre-commit-config.yaml --hook-type=pre-commit -- "$@")
status=0
if [[ -t 1 ]]; then
  "${hooks[@]}" || status=$?
else
  # Callers without a terminal, such as agents, get failing hooks in full and a
  # count of the passing and skipped ones in place of a line each.
  "${hooks[@]}" | awk '
    /\\.\\.\\.(\\(no files to check\\))?(Passed|Skipped)$/ { quiet++; next }
    { print }
    END { if (quiet) printf "pre-commit: %d passed or skipped hook(s) not shown\\n", quiet }
  ' || status=$?
fi
exit $((legacy_status | status))
"""  # noqa: E501  (the adapter's exact bytes)
CHECKOUT_ADAPTER = b"""#!/bin/bash
# Git runs this adapter as its pre-commit and commit-msg hooks: pre-commit's hooks of the stage
# the hook's file name names, in the checkout's own locked environment, so linked checkouts
# sharing one hooks directory each run theirs.

set -euo pipefail

root="$(git rev-parse --show-toplevel)"
hook_dir="$(cd -- "${0%/*}" && pwd -P)"
hook="${0##*/}"
command -v uv > /dev/null || {
  printf 'error: the %s hook needs uv on PATH; add it or run "bash setup.sh development" in %s, then commit again\\n' "$hook" "$root" >&2
  exit 1
}

# A preserved user hook runs here rather than inside pre-commit, which cannot
# resolve POSIX shebangs such as #!/bin/bash on native Windows.
legacy="$hook_dir/$hook.legacy"
legacy_status=0
if [[ -f "$legacy" && -x "$legacy" ]]; then
  PRE_COMMIT_RUNNING_LEGACY=1 "$legacy" "$@" || legacy_status=$?
fi

hooks=(uv run --directory "$root" --locked python -m pre_commit hook-impl
  --config=.pre-commit-config.yaml --hook-type="$hook" -- "$@")
status=0
if [[ -t 1 ]]; then
  "${hooks[@]}" || status=$?
else
  # Callers without a terminal, such as agents, get failing hooks in full and a
  # count of the passing and skipped ones in place of a line each.
  "${hooks[@]}" | awk '
    /\\.\\.\\.(\\(no files to check\\))?(Passed|Skipped)$/ { quiet++; next }
    { print }
    END { if (quiet) printf "pre-commit: %d passed or skipped hook(s) not shown\\n", quiet }
  ' || status=$?
fi
exit $((legacy_status | status))
"""  # noqa: E501  (the adapter's exact bytes)
ANNOTATED_ADAPTER = CHECKOUT_ADAPTER.replace(
    b"#!/bin/bash\n",
    b"#!/bin/bash\n"
    b"# Native gap: Git hooks do not select each invoking checkout's "
    b"locked pre-commit environment.\n",
    1,
)
pytestmark = pytest.mark.skipif(BASH is None, reason="Bash is not installed")


@pytest.fixture
def project(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> Path:
    root = tmp_path / "-project with spaces"
    initialize_repository(root)
    for relative in (".agents/hooks/pre-commit.sh", "tools/cmd/project/install-git-hooks.py"):
        destination = root / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPOSITORY_ROOT / relative, destination)
    (root / ".gitignore").write_text("\n".join(RECORDS) + "\n", encoding="utf-8")
    # Stages as Infra's rendered configurations set them; the adapter is the commit-msg hook too.
    (root / ".pre-commit-config.yaml").write_text(
        "default_stages: [pre-commit, pre-push]\n"
        "repos:\n- repo: local\n  hooks:\n  - id: validation\n"
        "    name: validation\n    entry: bash validate.sh\n    language: system\n"
        "    always_run: true\n    pass_filenames: false\n",
        encoding="utf-8",
    )
    (root / "validate.sh").write_text("printf 'run\\n' >> validation.log\n", encoding="utf-8")
    git(root, "add", "--all")
    git(root, "commit", "--quiet", "--message", "fixture hooks")
    fake_bin = tmp_path / "fake tools"
    fake_bin.mkdir()
    make_executable(
        fake_bin / "uv",
        "#!/bin/bash\nset -euo pipefail\n"
        '[[ "$1" == run && "$2" == --directory && "$4" == --locked && "$5" == python ]]\n'
        '[[ "$3" == "$(git rev-parse --show-toplevel)" ]]\n'
        "shift 5\n"
        f'exec {shlex.quote(Path(sys.executable).as_posix())} "$@"\n',
    )
    monkeypatch.setenv("PATH", str(fake_bin) + os.pathsep + os.environ["PATH"])
    monkeypatch.setenv("PRE_COMMIT_HOME", str(tmp_path / "pre-commit cache"))
    install(root)
    return root


def install(root: Path, *, check: bool = True) -> subprocess.CompletedProcess[str]:
    return run(
        [sys.executable, root / "tools/cmd/project/install-git-hooks.py", posix(root), posix(root)],
        cwd=root,
        check=check,
    )


def write_records(root: Path, status: str = "completed") -> None:
    (root / ".agents").mkdir(exist_ok=True)
    (root / RECORDS[0]).write_bytes(f"# Status\r\n\r\n{status}\r\n".encode())
    (root / RECORDS[1]).write_bytes(b"local task work\n\x00\xff\n")
    (root / RECORDS[0]).chmod(0o751)


def file_state(paths: list[Path]) -> dict[Path, tuple[bytes, int]]:
    return {path: (path.read_bytes(), stat.S_IMODE(path.stat().st_mode)) for path in paths}


def commit(root: Path, *arguments: str) -> subprocess.CompletedProcess[str]:
    return git(
        root, "commit", "--quiet", "--message", "Keep this exact message", *arguments, check=False
    )


def generated_launcher(root: Path, tmp_path: Path) -> bytes:
    template = tmp_path / "hook template"
    run([sys.executable, "-m", "pre_commit", "init-templatedir", str(template)], cwd=root)
    return (template / "hooks/pre-commit").read_bytes().replace(b"\r\n", b"\n")


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("branch", "status"),
    [
        ("main", "active"),
        ("main", "completed"),
        ("main", "cancelled"),
        ("main", "unknown\n# Status\nactive"),
        ("feature", "completed"),
        ("detached", "completed"),
    ],
)
@pytest.mark.parametrize("failure", [None, "validation", "commit-message"])
def test_commits_and_push_preserve_local_records(
    project: Path, tmp_path: Path, branch: str, status: str, failure: str | None
) -> None:
    if branch == "detached":
        git(project, "switch", "--detach", "--quiet")
    elif branch == "feature":
        git(project, "switch", "--create", branch, "--quiet")
    write_records(project, status)
    before = file_state([project / name for name in RECORDS])
    snapshot = project / ".git/execution-records-old snapshot"
    snapshot.mkdir(parents=True)
    (snapshot / "PLANS.md").write_bytes(b"previous recovery data")
    if failure == "validation":
        (project / "validate.sh").write_text(
            "printf 'expected failure' >&2\nexit 1\n", encoding="utf-8"
        )
    elif failure == "commit-message":
        make_executable(project / ".git/hooks/commit-msg", "#!/bin/bash\nexit 1\n")
    (project / "README.md").write_text("staged product\n", encoding="utf-8")
    git(project, "add", "--all")
    (project / "README.md").write_text("unstaged product\n", encoding="utf-8")
    index = git(project, "ls-files", "--stage").stdout
    head = git(project, "rev-parse", "HEAD").stdout

    result = commit(project)

    assert (result.returncode == 0) == (failure is None), result.stderr
    assert file_state(list(before)) == before
    assert git(project, "ls-files", "--", *RECORDS).stdout == ""
    assert git(project, "ls-files", "--stage").stdout == index
    assert (project / "README.md").read_text(encoding="utf-8") == "unstaged product\n"
    assert (snapshot / "PLANS.md").read_bytes() == b"previous recovery data"
    if failure is None:
        assert git(project, "log", "-1", "--format=%B").stdout == "Keep this exact message\n\n"
        assert git(project, "show", "HEAD:README.md").stdout == "staged product\n"
    else:
        assert git(project, "rev-parse", "HEAD").stdout == head

    remote = tmp_path / "local remote.git"
    git(tmp_path, "init", "--bare", "--quiet", str(remote))
    git(project, "push", "--quiet", str(remote), "HEAD:refs/heads/records-check")
    assert file_state(list(before)) == before
    assert (snapshot / "PLANS.md").read_bytes() == b"previous recovery data"


@pytest.mark.heavy
def test_unborn_commit_preserves_local_records(project: Path) -> None:
    git(project, "symbolic-ref", "HEAD", "refs/heads/unborn")
    write_records(project)
    before = file_state([project / name for name in RECORDS])
    result = commit(project)
    assert result.returncode == 0, result.stderr
    assert git(project, "rev-list", "--count", "HEAD").stdout.strip() == "1"
    assert git(project, "log", "-1", "--format=%B").stdout == "Keep this exact message\n\n"
    assert file_state(list(before)) == before
    assert git(project, "ls-files", "--", *RECORDS).stdout == ""


@pytest.mark.heavy
@pytest.mark.parametrize("changed_record", RECORDS)
def test_forced_staged_records_remain_user_owned(project: Path, changed_record: str) -> None:
    write_records(project)
    git(project, "add", "--force", "--", *RECORDS)
    (project / changed_record).write_bytes(b"unstaged active work\n")
    before = {name: (project / name).read_bytes() for name in RECORDS}
    result = commit(project)
    assert result.returncode == 0, result.stderr
    assert {name: (project / name).read_bytes() for name in RECORDS} == before
    assert git(project, "ls-files", "--", *RECORDS).stdout.splitlines() == list(RECORDS)


@pytest.mark.heavy
@pytest.mark.parametrize("failure", [False, True])
def test_installer_is_idempotent_and_preserves_legacy_hook(project: Path, failure: bool) -> None:
    hooks = project / ".git/hooks"
    make_executable(
        hooks / "pre-commit.legacy",
        "#!/bin/bash\nprintf 'legacy\\n' >> legacy.log\n" + ("exit 1\n" if failure else ""),
    )
    before = file_state([hooks / "pre-commit", hooks / "commit-msg", hooks / "pre-commit.legacy"])
    assert (hooks / "commit-msg").read_bytes() == (hooks / "pre-commit").read_bytes()
    install(project)
    assert file_state(list(before)) == before
    assert not (hooks / "pre-commit.framework").exists()
    result = commit(project, "--allow-empty")
    assert (result.returncode == 0) != failure, result.stderr
    assert (project / "validation.log").read_text(encoding="utf-8") == "run\n"
    assert (project / "legacy.log").read_text(encoding="utf-8") == "legacy\n"


@pytest.mark.heavy
@pytest.mark.parametrize(
    "previous",
    [PREVIOUS_ADAPTER, HOOK_DIR_ADAPTER, FOLDING_ADAPTER],
    ids=["cleanup", "hook-dir", "pre-commit only"],
)
@pytest.mark.parametrize("modified", [False, True])
def test_installer_upgrades_only_exact_previous_adapter(
    project: Path, tmp_path: Path, previous: bytes, modified: bool
) -> None:
    hooks = project / ".git/hooks"
    (hooks / "pre-commit").write_bytes(previous + (b"# user edit\n" if modified else b""))
    framework = b"".join(
        b'INSTALL_PYTHON="${KEROACK_PRE_COMMIT_PYTHON:?current interpreter is required}"\n'
        if line.startswith(b"INSTALL_PYTHON=")
        else line
        for line in generated_launcher(project, tmp_path).splitlines(keepends=True)
    )
    (hooks / "pre-commit.framework").write_bytes(framework)
    snapshot = project / ".git/execution-records-retained snapshot"
    snapshot.mkdir(parents=True)
    (snapshot / "TASKS.md").write_bytes(b"retained")
    before = file_state([hooks / "pre-commit", hooks / "pre-commit.framework"])
    result = install(project, check=False)
    assert (result.returncode == 0) != modified, result.stderr
    assert (snapshot / "TASKS.md").read_bytes() == b"retained"
    if modified:
        assert "preserving unknown hook" in result.stderr
        assert file_state(list(before)) == before
    else:
        assert (hooks / "pre-commit").read_bytes() == (
            project / ".agents/hooks/pre-commit.sh"
        ).read_bytes()
        assert not (hooks / "pre-commit.framework").exists()
        write_records(project)
        original = file_state([project / name for name in RECORDS])
        result = commit(project, "--allow-empty")
        assert result.returncode == 0, result.stderr
        assert file_state(list(original)) == original


@pytest.mark.parametrize("target", ["pre-commit", "commit-msg"])
@pytest.mark.parametrize("newline", [b"\n", b"\r\n"], ids=["lf", "crlf"])
@pytest.mark.parametrize("modified", [False, True])
def test_installer_admits_only_exact_checkout_adapter(
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
    target: str,
    newline: bytes,
    modified: bool,
) -> None:
    installer = REPOSITORY_ROOT / "tools/cmd/project/install-git-hooks.py"
    spec = importlib.util.spec_from_file_location("adapter_admission_installer", installer)
    assert spec is not None
    assert spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    root, infra, common, template = (
        REPOSITORY_ROOT / name for name in ("checkout", "infra", "git", "template")
    )
    hooks = common / "hooks"
    files = {
        infra / ".agents/hooks/pre-commit.sh": ANNOTATED_ADAPTER,
        **{hooks / name: ANNOTATED_ADAPTER for name in ("pre-commit", "commit-msg")},
        **{template / "hooks" / name: b"" for name in ("pre-commit", "commit-msg")},
    }
    previous = CHECKOUT_ADAPTER + (b"# user edit\n" if modified else b"")
    files[hooks / target] = previous.replace(b"\n", newline)
    before = files.copy()
    monkeypatch.setattr(Path, "read_bytes", lambda path: files[path])
    monkeypatch.setattr(Path, "exists", lambda path: path == hooks or path in files)
    monkeypatch.setattr(Path, "stat", lambda path: SimpleNamespace(st_mode=0o100755))
    monkeypatch.setattr(module, "safe", lambda *args, **kwargs: None)
    monkeypatch.setattr(module, "checked", lambda *args, **kwargs: str(common))
    monkeypatch.setattr(module, "temporary_root", lambda: common)
    monkeypatch.setattr(
        module.subprocess, "run", lambda *args, **kwargs: SimpleNamespace(returncode=1)
    )
    monkeypatch.setattr(
        module.tempfile, "TemporaryDirectory", lambda **kwargs: nullcontext(template)
    )
    monkeypatch.setattr(module, "publish", lambda path, data, mode: files.__setitem__(path, data))
    monkeypatch.setattr(sys, "argv", [str(installer), str(root), str(infra)])

    status = module.main()
    error = capsys.readouterr().err

    assert (status == 0) != modified, error
    if modified:
        assert "preserving unknown hook" in error
        assert files == before
    else:
        assert all(
            files[hooks / name] == ANNOTATED_ADAPTER for name in ("pre-commit", "commit-msg")
        )
        installed = files.copy()
        assert module.main() == 0, capsys.readouterr().err
        assert files == installed


@pytest.mark.heavy
@pytest.mark.parametrize("target", ["pre-commit", "commit-msg"])
@pytest.mark.parametrize("newline", [b"\n", b"\r\n"], ids=["lf", "crlf"])
@pytest.mark.parametrize("modified", [False, True])
def test_installer_upgrades_only_exact_checkout_adapter(
    project: Path,
    monkeypatch: pytest.MonkeyPatch,
    capsys: pytest.CaptureFixture[str],
    target: str,
    newline: bytes,
    modified: bool,
) -> None:
    installer = REPOSITORY_ROOT / "tools/cmd/project/install-git-hooks.py"
    spec = importlib.util.spec_from_file_location("checkout_adapter_installer", installer)
    assert spec is not None
    assert spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    monkeypatch.setattr(sys, "argv", [str(installer), str(project), str(project)])
    monkeypatch.setenv("GIT_CONFIG_GLOBAL", os.devnull)
    monkeypatch.setenv("GIT_CONFIG_SYSTEM", os.devnull)
    monkeypatch.setenv("GIT_CONFIG_COUNT", "0")
    hooks = project / ".git/hooks"
    (project / ".agents/hooks/pre-commit.sh").write_bytes(ANNOTATED_ADAPTER)
    previous = CHECKOUT_ADAPTER + (b"# user edit\n" if modified else b"")
    (hooks / target).write_bytes(previous.replace(b"\n", newline))
    before = file_state(list(hooks.iterdir()))

    status = module.main()
    error = capsys.readouterr().err

    assert (status == 0) != modified, error
    if modified:
        assert "preserving unknown hook" in error
        assert file_state(list(hooks.iterdir())) == before
    else:
        for name in ("pre-commit", "commit-msg"):
            assert (hooks / name).read_bytes() == ANNOTATED_ADAPTER
        installed = file_state(list(hooks.iterdir()))
        assert module.main() == 0, capsys.readouterr().err
        assert file_state(list(hooks.iterdir())) == installed


@pytest.mark.parametrize(
    ("command", "opening"),
    [
        (".agents/hooks/pre-commit.sh", b"#!/bin/bash\n# Native gap: "),
        ("tools/cmd/project/install-git-hooks.py", b"# Native gap: "),
    ],
)
def test_installer_commands_open_with_native_gap_reasons(command: str, opening: bytes) -> None:
    contents = (REPOSITORY_ROOT / command).read_bytes()
    assert contents.startswith(opening)
    assert contents[len(opening) :].splitlines()[0].strip()


@pytest.mark.heavy
@pytest.mark.parametrize("target", ["pre-commit", "pre-commit.framework"])
@pytest.mark.parametrize("modified", [False, True])
def test_installer_recognizes_only_known_crlf_framework(
    project: Path, tmp_path: Path, target: str, modified: bool
) -> None:
    hooks = project / ".git/hooks"
    original = generated_launcher(project, tmp_path).replace(b"\n", b"\r\n")
    if modified:
        original += b"printf 'user behavior'\r\n"
    (hooks / target).write_bytes(original)
    before = file_state(list(hooks.iterdir()))
    result = install(project, check=False)
    assert (result.returncode == 0) != modified, result.stderr
    if modified:
        assert "preserving unknown hook" in result.stderr
        assert file_state(list(before)) == before
    else:
        assert not (hooks / "pre-commit.framework").exists()
        result = commit(project, "--allow-empty")
        assert result.returncode == 0, result.stderr
        assert (project / "validation.log").read_text(encoding="utf-8") == "run\n"


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("failure", "existing_sibling"), [("publish", False), ("publish", True), ("retire", True)]
)
def test_installer_failure_restores_original_bytes_and_modes(
    project: Path,
    tmp_path: Path,
    monkeypatch: pytest.MonkeyPatch,
    failure: str,
    existing_sibling: bool,
) -> None:
    spec = importlib.util.spec_from_file_location(
        "git_hook_installer", project / "tools/cmd/project/install-git-hooks.py"
    )
    assert spec is not None
    assert spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    hooks = project / ".git/hooks"
    active, sibling = hooks / "pre-commit", hooks / "pre-commit.framework"
    active.write_bytes(PREVIOUS_ADAPTER)
    active.chmod(0o751)
    if existing_sibling:
        sibling.write_bytes(generated_launcher(project, tmp_path))
        sibling.chmod(0o640)
    before = file_state(list(hooks.iterdir()))
    replace, unlink = os.replace, Path.unlink
    temporary_file = module.tempfile.NamedTemporaryFile
    outputs: list[BinaryIO] = []

    def track_output(*, dir: Path, prefix: str, delete: bool) -> BinaryIO:
        output = cast(BinaryIO, temporary_file(dir=dir, prefix=prefix, delete=delete))
        outputs.append(output)
        return output

    def fail_active_publish(source: Path, destination: Path) -> None:
        assert outputs
        assert all(output.closed for output in outputs)
        if failure == "publish" and destination == active:
            raise PermissionError("injected adapter publication failure")
        replace(source, destination)

    def fail_sibling_retirement(path: Path, *, missing_ok: bool = False) -> None:
        if failure == "retire" and path == sibling:
            raise PermissionError("injected framework retirement failure")
        unlink(path, missing_ok=missing_ok)

    monkeypatch.setenv("GIT_CONFIG_GLOBAL", os.devnull)
    monkeypatch.setenv("GIT_CONFIG_SYSTEM", os.devnull)
    monkeypatch.setattr(module.tempfile, "NamedTemporaryFile", track_output)
    monkeypatch.setattr(module.os, "replace", fail_active_publish)
    monkeypatch.setattr(Path, "unlink", fail_sibling_retirement)
    with pytest.raises(PermissionError, match="injected"):
        module.install(project, project)
    assert file_state(list(hooks.iterdir())) == before


@pytest.mark.heavy
@pytest.mark.parametrize("target", ["pre-commit", "pre-commit.framework", "pre-commit.legacy"])
@pytest.mark.parametrize("symlink", [False, True])
def test_installer_preserves_unknown_or_unsafe_hooks(
    project: Path, tmp_path: Path, target: str, symlink: bool
) -> None:
    hook = project / ".git/hooks" / target
    original = b"#!/bin/bash\n# user hook\nexit 0\n"
    hook.unlink(missing_ok=True)
    if symlink:
        outside = tmp_path / "outside hook"
        outside.write_bytes(original)
        hook.symlink_to(outside)
    else:
        hook.write_bytes(original)
    result = install(project, check=False)
    if target == "pre-commit.legacy" and not symlink:
        assert result.returncode == 0, result.stderr
    else:
        assert result.returncode != 0
        assert "unknown hook" in result.stderr or "unsafe hook storage" in result.stderr
    assert hook.read_bytes() == original
    assert hook.is_symlink() == symlink


@pytest.mark.heavy
def test_installer_refuses_hooks_path_configuration(project: Path) -> None:
    before = (project / ".git/hooks/pre-commit").read_bytes()
    git(project, "config", "core.hooksPath", "custom hooks")
    result = install(project, check=False)
    assert result.returncode != 0
    assert "core.hooksPath" in result.stderr
    assert (project / ".git/hooks/pre-commit").read_bytes() == before


@pytest.mark.heavy
def test_installer_preserves_symlinked_hook_directory(project: Path, tmp_path: Path) -> None:
    hooks = project / ".git/hooks"
    outside = tmp_path / "outside hooks"
    hooks.rename(outside)
    hooks.symlink_to(outside, target_is_directory=True)
    before = file_state(list(outside.iterdir()))
    result = install(project, check=False)
    assert result.returncode != 0
    assert "unsafe hook storage" in result.stderr
    assert hooks.is_symlink()
    assert file_state(list(before)) == before


@pytest.mark.heavy
@pytest.mark.parametrize("keep_linked", [False, True])
def test_linked_checkout_installation_keeps_primary_checkout_working(
    project: Path, tmp_path: Path, keep_linked: bool
) -> None:
    linked = tmp_path / "linked checkout"
    git(project, "worktree", "add", "--quiet", "--detach", str(linked))
    install(linked)
    if keep_linked:
        write_records(linked)
        linked_records = file_state([linked / name for name in RECORDS])
        result = commit(linked, "--allow-empty")
        assert result.returncode == 0, result.stderr
        assert file_state(list(linked_records)) == linked_records
    else:
        git(project, "worktree", "remove", str(linked))
    write_records(project)
    original = file_state([project / name for name in RECORDS])
    result = commit(project, "--allow-empty")
    assert result.returncode == 0, result.stderr
    assert file_state(list(original)) == original


@pytest.mark.heavy
@pytest.mark.skipif(os.name == "nt", reason="POSIX executable interpreter sentinel")
def test_shared_launcher_uses_current_checkout_interpreter_while_other_is_live(
    project: Path, tmp_path: Path, monkeypatch: pytest.MonkeyPatch
) -> None:
    linked = tmp_path / "other live checkout"
    git(project, "worktree", "add", "--quiet", "--detach", str(linked))
    foreign = tmp_path / "other python"
    foreign_log = tmp_path / "other interpreter.log"
    driver = (
        "import runpy, sys; "
        f"sys.executable = {posix(foreign)!r}; "
        "module = sys.argv[2]; sys.argv = sys.argv[2:]; "
        "runpy.run_module(module, run_name='__main__')"
    )
    make_executable(
        foreign,
        "#!/bin/bash\nset -euo pipefail\n"
        f"printf 'foreign\\n' >> {shlex.quote(posix(foreign_log))}\n"
        f'exec {shlex.quote(Path(sys.executable).as_posix())} -c {shlex.quote(driver)} "$@"\n',
    )
    installer = linked / "tools/cmd/project/install-git-hooks.py"
    install_driver = (
        "import runpy, sys; "
        f"sys.executable = {posix(foreign)!r}; "
        f"sys.argv = [{str(installer)!r}, {str(linked)!r}, {str(linked)!r}]; "
        f"runpy.run_path({str(installer)!r}, run_name='__main__')"
    )
    run([sys.executable, "-c", install_driver], cwd=linked)
    assert foreign_log.exists()
    foreign_log.unlink()
    monkeypatch.setenv("KEROACK_PRE_COMMIT_PYTHON", posix(foreign))
    write_records(project)
    original = file_state([project / name for name in RECORDS])
    result = commit(project, "--allow-empty")
    assert result.returncode == 0, result.stderr
    assert linked.exists()
    assert foreign.exists()
    assert not foreign_log.exists()
    assert file_state(list(original)) == original
    assert (project / "validation.log").read_text(encoding="utf-8") == "run\n"


@pytest.mark.heavy
@pytest.mark.parametrize("target", ["parent", "leaf"])
@pytest.mark.parametrize("tag", [0xA0000003, 0xA000000C, 0xA0000080])
def test_path_validation_rejects_name_surrogate_reparse_metadata(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, target: str, tag: int
) -> None:
    spec = importlib.util.spec_from_file_location(
        "reparse_boundary", REPOSITORY_ROOT / "tools/cmd/project/install-git-hooks.py"
    )
    assert spec is not None
    assert spec.loader is not None
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    parent = tmp_path / "metadata directory"
    parent.mkdir()
    leaf = parent / "hook"
    leaf.write_bytes(b"preserved")
    tagged = parent if target == "parent" else leaf
    original_lstat = Path.lstat

    def reparse_lstat(path: Path) -> os.stat_result:
        metadata = original_lstat(path)
        if path == tagged:
            return cast(
                os.stat_result, SimpleNamespace(st_mode=metadata.st_mode, st_reparse_tag=tag)
            )
        return metadata

    monkeypatch.setattr(Path, "lstat", reparse_lstat)
    with pytest.raises(ValueError, match="unsafe"):
        module.safe(leaf)
    assert leaf.read_bytes() == b"preserved"


@pytest.mark.skipif(os.name != "nt", reason="native Windows directory junction oracle")
def test_native_windows_junction_target_is_preserved(project: Path, tmp_path: Path) -> None:
    hooks = project / ".git/hooks"
    outside = tmp_path / "junction target"
    hooks.rename(outside)
    run(["cmd.exe", "/d", "/c", "mklink", "/J", str(hooks), str(outside)], cwd=project)
    before = file_state(list(outside.iterdir()))
    result = install(project, check=False)
    assert result.returncode != 0
    assert "unsafe" in result.stderr
    assert file_state(list(before)) == before


@pytest.mark.heavy
def test_consumer_commit_does_not_require_infra_cleanup_helper(project: Path) -> None:
    shutil.rmtree(project / ".agents/hooks")
    write_records(project)
    before = file_state([project / name for name in RECORDS])
    git(project, "add", "--all")
    result = commit(project)
    assert result.returncode == 0, result.stderr
    assert file_state(list(before)) == before
    assert (project / "validation.log").read_text(encoding="utf-8") == "run\n"


@pytest.mark.heavy
def test_commit_without_a_terminal_reports_only_failing_hooks_in_full(project: Path) -> None:
    (project / ".pre-commit-config.yaml").write_text(
        "repos:\n- repo: local\n  hooks:\n"
        "  - id: passing\n    name: passing check\n    entry: bash validate.sh\n"
        "    language: system\n    always_run: true\n    pass_filenames: false\n"
        "  - id: unmatched\n    name: unmatched check\n    entry: bash validate.sh\n"
        "    language: system\n    files: ^never-matches$\n"
        "  - id: failing\n    name: failing check\n"
        "    entry: bash -c 'echo run the exact fix >&2; exit 1'\n"
        "    language: system\n    always_run: true\n    pass_filenames: false\n",
        encoding="utf-8",
    )
    git(project, "add", ".pre-commit-config.yaml")

    result = commit(project)

    output = result.stdout + result.stderr
    assert result.returncode != 0
    assert "failing check" in output
    assert "run the exact fix" in output
    assert "passing check" not in output
    assert "unmatched check" not in output
    assert "pre-commit: 2 passed or skipped hook(s) not shown" in output
    assert (project / "validation.log").read_text(encoding="utf-8") == "run\n"


@pytest.mark.heavy
def test_commit_messages_meet_the_projects_commit_msg_hooks(project: Path) -> None:
    # The adapter runs as the commit-msg hook too, so the rendered message hook decides.
    message_hook = next(
        hook
        for repository in yaml.safe_load(rendered_pre_commit("python").read_text())["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "conventional-commit"
    )
    config = yaml.safe_load((project / ".pre-commit-config.yaml").read_text())
    config["repos"][0]["hooks"].append(message_hook)
    (project / ".pre-commit-config.yaml").write_text(yaml.safe_dump(config), encoding="utf-8")
    git(project, "add", ".pre-commit-config.yaml")
    refused = commit(project)
    assert refused.returncode != 0
    assert "Conventional Commits" in refused.stdout + refused.stderr
    assert "[skip ci]" not in refused.stdout + refused.stderr
    accepted = git(project, "commit", "--quiet", "--message", "chore: keep it", check=False)
    assert accepted.returncode == 0, accepted.stdout + accepted.stderr


@pytest.mark.heavy
def test_hook_without_uv_names_the_fix(project: Path, tmp_path: Path) -> None:
    git_executable = shutil.which("git")
    assert git_executable is not None
    tools = tmp_path / "only git"
    tools.mkdir()
    make_executable(
        tools / "git", f'#!/bin/sh\nexec {shlex.quote(posix(Path(git_executable)))} "$@"\n'
    )

    result = run(
        [BASH or "bash", posix(project / ".git/hooks/pre-commit")],
        cwd=project,
        env={"PATH": str(tools)},
        check=False,
    )

    assert result.returncode == 1
    assert "needs uv on PATH" in result.stderr
    assert '"bash setup.sh development"' in result.stderr
    assert not (project / "validation.log").exists()


@pytest.mark.heavy
@pytest.mark.parametrize("toolchain", ["dart", "flutter"])
def test_actual_template_sdk_hooks_preserve_application_context_and_index(
    project: Path, tmp_path: Path, toolchain: str
) -> None:
    from scaffold.test_sdk_git_context import sdk_fixture

    fixture = sdk_fixture(tmp_path / "SDK fixture")
    adapter = project / "third_party/keroack/infra/tools/cmd/project/run-sdk.sh"
    adapter.parent.mkdir(parents=True)
    shutil.copy2(REPOSITORY_ROOT / "tools/cmd/project/run-sdk.sh", adapter)
    template = yaml.safe_load((rendered_pre_commit(toolchain)).read_text())
    local = template["repos"][-1]
    sdk_hooks = [hook for hook in local["hooks"] if hook["id"] != "psscriptanalyzer"]
    (project / ".pre-commit-config.yaml").write_text(
        yaml.safe_dump({"repos": [{"repo": "local", "hooks": sdk_hooks}]}), encoding="utf-8"
    )
    (project / "pubspec.yaml").write_text("name: fake_sdk_consumer\n")
    (project / "lib").mkdir()
    (project / "lib/owned file.dart").write_text("void main() {}\n")
    git(project, "add", "--all")
    index = project / ".git/selected application index"
    shutil.copy2(project / ".git/index", index)
    expected_index = git(project, "ls-files", "--stage").stdout
    environment = {
        **fixture.environment,
        "PATH": str(fixture.tools) + os.pathsep + os.environ["PATH"],
        "GIT_DIR": posix(project / ".git"),
        "GIT_WORK_TREE": posix(project),
        "GIT_INDEX_FILE": posix(index),
        "GIT_COMMON_DIR": posix(project / ".git"),
        "GIT_OBJECT_DIRECTORY": posix(project / ".git/objects"),
    }
    result = run(
        ["git", "commit", "--quiet", "--message", "SDK fixture commit"],
        cwd=project,
        env=environment,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    result = run(
        [sys.executable, "-m", "pre_commit", "run", "--all-files", "--hook-stage", "pre-push"],
        cwd=project,
        env=environment,
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    calls = [json.loads(line) for line in fixture.capture.read_text().splitlines()]
    assert all(
        call["identity"] == fixture.sdk_head and call["context_present"] == [] for call in calls
    )
    assert all(call["cwd"] == str(project) for call in calls)
    assert all(call["sentinel"] == environment["SDK_SENTINEL"] for call in calls)
    # The lanes run the tests; no hook does.
    assert not [call for call in calls if call["argv"][0] == "test"]
    assert any(call["argv"][:3] == ["pub", "get", "--enforce-lockfile"] for call in calls)
    formats = [call for call in calls if call["argv"][0] == "format"]
    assert formats
    assert all(
        call["argv"] == ["format", "--output=none", "--set-exit-if-changed", "lib/owned file.dart"]
        for call in formats
    )
    assert (
        run(["git", "ls-files", "--stage"], cwd=project, env=environment).stdout == expected_index
    )
    assert git(project, "show", "HEAD:pubspec.yaml").stdout == "name: fake_sdk_consumer\n"


def test_hook_installer_has_no_shell_trampoline() -> None:
    assert not (REPOSITORY_ROOT / "tools/cmd/project/install-git-hooks.sh").exists()
