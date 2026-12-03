# Native gap: pre-commit does not guard shared Git hook ownership and roll back failed installation.
import hashlib
import os
import shlex
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

# Only these former Infra adapters are eligible for replacement without user ownership review.
PREVIOUS_ADAPTER_DIGESTS = frozenset(
    {
        "8ce3a15267f5da26178da269283be1d84d8a21dda604aa92840d2c157d2c9331",
        "aec939aeeb2290267f654802bb2c786015596ce4560600304b451a5daa575091",
        "c30d1b57790dc7e1165181fd431bd47d48ce90c40a74d89a5d5eec1d862d1492",
        "a9bfe06080676085f17ea139bda5cadca1bb1593b9d8c9c8c95e4eb4eef5874d",
    }
)
# The adapter serves each of these hooks under its name.
HOOK_TYPES = ("pre-commit", "commit-msg")


def temporary_root() -> Path:
    """Infra's per-user temporary root, `<system temp>/infra`, created private on first use. Its
    fixed name is shared by every user of the host, so a link, another user's directory, or one
    others can write is refused."""
    root = Path(tempfile.gettempdir()).resolve() / "infra"
    try:
        root.mkdir(mode=0o700)
    except FileExistsError:
        pass
    metadata = root.lstat()
    if (
        not stat.S_ISDIR(metadata.st_mode)
        or getattr(metadata, "st_reparse_tag", 0) & 0x20000000
        or (os.name != "nt" and (metadata.st_uid != os.geteuid() or metadata.st_mode & 0o022))
    ):
        raise RuntimeError(f"temporary root is not a private directory: {root}")
    return root


def checked(*arguments: str, cwd: Path) -> str:
    result = subprocess.run(
        arguments,
        cwd=cwd,
        capture_output=True,
        text=True,
        encoding="utf-8",
        check=False,
        timeout=300,
    )
    if result.returncode:
        raise ValueError(f"{arguments[0]} failed: {result.stderr.strip()} {result.stdout.strip()}")
    return result.stdout.strip()


def safe(path: Path, *, directory: bool = False) -> None:
    for ancestor in reversed(path.parents):
        metadata = ancestor.lstat()
        if unsafe_link(metadata) or not stat.S_ISDIR(metadata.st_mode):
            raise ValueError(f"unsafe hook storage directory: {ancestor}")
    try:
        metadata = path.lstat()
    except FileNotFoundError:
        return
    if unsafe_link(metadata) or not (
        stat.S_ISDIR(metadata.st_mode) if directory else stat.S_ISREG(metadata.st_mode)
    ):
        raise ValueError(f"unsafe hook storage: {path}")


def unsafe_link(metadata: os.stat_result) -> bool:
    # Windows name-surrogate reparse tags include junctions that lstat reports as directories.
    return stat.S_ISLNK(metadata.st_mode) or bool(
        getattr(metadata, "st_reparse_tag", 0) & 0x20000000
    )


def generated(contents: bytes, template: bytes, hook_type: str) -> bool:
    contents = contents.replace(b"\r\n", b"\n")
    start, end = b"# start templated\n", b"# end templated\n"
    if contents.count(start) != 1 or contents.count(end) != 1:
        return False
    before, rest = contents.split(start)
    middle, after = rest.split(end)
    expected_before, expected_rest = template.split(start)
    _, expected_after = expected_rest.split(end)
    if (before, after) != (expected_before, expected_after):
        return False
    lines = middle.decode("utf-8").splitlines()
    if len(lines) != 2 or not lines[0].startswith("INSTALL_PYTHON="):
        return False
    if (
        len(shlex.split(lines[0])) != 1
        or not lines[1].startswith("ARGS=(")
        or not lines[1].endswith(")")
    ):
        return False
    arguments = shlex.split(lines[1][6:-1])
    expected = ["hook-impl", "--config=.pre-commit-config.yaml", f"--hook-type={hook_type}"]
    return arguments in (expected, [*expected, "--skip-on-missing-config"])


def publish(path: Path, contents: bytes, mode: int) -> None:
    output = tempfile.NamedTemporaryFile(dir=path.parent, prefix=".install-hook-", delete=False)
    staged = Path(output.name)
    try:
        with output:
            output.write(contents)
            output.flush()
        staged.chmod(mode)
        os.replace(staged, path)
    finally:
        staged.unlink(missing_ok=True)


def install(root: Path, infra: Path) -> None:
    setting = subprocess.run(
        ["git", "config", "--get", "core.hooksPath"],
        cwd=root,
        capture_output=True,
        check=False,
        timeout=30,
    )
    if setting.returncode != 1:
        raise ValueError("preserving configured core.hooksPath; native hook installation refused")
    common = Path(
        checked("git", "rev-parse", "--path-format=absolute", "--git-common-dir", cwd=root)
    )
    hooks = common / "hooks"
    safe(hooks, directory=True)
    active, message, sibling = (
        hooks / name for name in ("pre-commit", "commit-msg", "pre-commit.framework")
    )
    for path in (active, message, sibling, *(hooks / f"{name}.legacy" for name in HOOK_TYPES)):
        if hooks.exists():
            safe(path)
    adapter_path = infra / ".agents/hooks/pre-commit.sh"
    safe(adapter_path)
    adapter = adapter_path.read_bytes()
    originals = {
        path: path.read_bytes() if path.exists() else None for path in (active, message, sibling)
    }
    original_modes = {
        path: stat.S_IMODE(path.stat().st_mode) for path in originals if path.exists()
    }
    with tempfile.TemporaryDirectory(
        prefix="git-hook-template.", dir=temporary_root()
    ) as temporary:
        checked(
            sys.executable,
            "-m",
            "pre_commit",
            "init-templatedir",
            *(argument for name in HOOK_TYPES for argument in ("--hook-type", name)),
            temporary,
            cwd=root,
        )
        launchers = {
            name: (Path(temporary) / "hooks" / name).read_bytes().replace(b"\r\n", b"\n")
            for name in HOOK_TYPES
        }
        for path, contents in originals.items():
            hook_type = "commit-msg" if path == message else "pre-commit"
            if (
                contents is not None
                and not (
                    path != sibling
                    and (
                        contents == adapter
                        or hashlib.sha256(contents.replace(b"\r\n", b"\n")).hexdigest()
                        in PREVIOUS_ADAPTER_DIGESTS
                    )
                )
                and not generated(contents, launchers[hook_type], hook_type)
            ):
                raise ValueError(f"preserving unknown hook: {path}")
        checked(sys.executable, "-m", "pre_commit", "install-hooks", cwd=root)
        if hooks.exists():
            safe(hooks, directory=True)
        else:
            hooks.mkdir(mode=0o755)
        for path, contents in originals.items():
            safe(path)
            if (path.read_bytes() if path.exists() else None) != contents or (
                path.exists() and stat.S_IMODE(path.stat().st_mode) != original_modes[path]
            ):
                raise ValueError(f"hook changed during installation: {path}")
        installed: list[Path] = []
        try:
            for path in (active, message):
                publish(path, adapter, 0o755)
                installed.append(path)
            if originals[sibling] is not None:
                sibling.unlink()
                installed.append(sibling)
        except OSError:
            for path in reversed(installed):
                original = originals[path]
                if original is None:
                    path.unlink()
                else:
                    publish(path, original, original_modes[path])
            raise
    print(f"Native pre-commit adapter installed at {active} and {message}")


def main() -> int:
    try:
        if len(sys.argv) != 3:
            raise ValueError("expected ROOT and INFRA_ROOT")
        install(Path(sys.argv[1]).absolute(), Path(sys.argv[2]).absolute())
        return 0
    except (OSError, ValueError, subprocess.TimeoutExpired) as error:
        print(f"error: {error}", file=sys.stderr)
        return 1


if __name__ == "__main__":
    sys.exit(main())
