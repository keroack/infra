"""The project's version for hatchling's code source: version.txt's release (SemVer 2.0.0,
translated 1:1 to PEP 440 for pre-releases) and the commit the sources come from,
MAJOR.MINOR.PATCH[(a|b|rc)N]+<oid>[.dirty]. Infra renders this file, and
`bash setup.sh refresh` rewrites it.

Git names the commit in a checkout, and none before its first (+unknown, so development
can install the package); a source distribution's PKG-INFO keeps the version it was
built with; PROJECT_GIT_OID names the commit anywhere else, as in an image build."""

import os
import re
import subprocess
from pathlib import Path

ROOT = Path(__file__).resolve().parent
RELEASE = re.compile(
    r"v((?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*))(?:-(alpha|beta|rc)\.(0|[1-9]\d*))?\n?"
)
PRERELEASE = {"alpha": "a", "beta": "b", "rc": "rc"}


def git(*arguments: str) -> str | None:
    command = ["git", "-C", str(ROOT), *arguments]
    try:
        completed = subprocess.run(command, capture_output=True, text=True, check=True)
    except OSError, subprocess.CalledProcessError:
        return None
    return completed.stdout.strip()


def project_version() -> str:
    built = ROOT / "PKG-INFO"
    if built.is_file():
        for line in built.read_text(encoding="utf-8").splitlines():
            if line.startswith("Version: "):
                return line.removeprefix("Version: ")
    release = RELEASE.fullmatch((ROOT / "version.txt").read_text(encoding="utf-8"))
    if release is None:
        raise ValueError("version.txt must hold one vMAJOR.MINOR.PATCH[-(alpha|beta|rc).N] line")
    oid = git("rev-parse", "--short", "HEAD")
    if oid is None:
        in_checkout = git("rev-parse", "--git-dir") is not None
        oid = "unknown" if in_checkout else os.environ.get("PROJECT_GIT_OID", "")
    elif git("status", "--porcelain"):
        oid += ".dirty"
    if not re.fullmatch(r"[0-9a-f]+(\.dirty)?|unknown", oid):
        raise ValueError("a Git checkout or PROJECT_GIT_OID must name the commit")
    core, kind, number = release.group(1), release.group(2), release.group(3)
    pep440 = f"{core}{PRERELEASE[kind]}{number}" if kind is not None else core
    return f"{pep440}+{oid}"


__version__ = project_version()
