"""Infra's per-user temporary root, `<system temp>/infra`, for this skill's disposable files."""

import os
import stat
import tempfile
from pathlib import Path


def temporary_root() -> Path:
    """Create the root private on first use. Its fixed name is shared by every user of the host,
    so a link, another user's directory, or one others can write is refused."""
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
