#!/usr/bin/env python3
# Native gap: the pinned BuildKit source archive ships a vendor tree but no isolated decoder module.
"""Materialize the isolated module from the exact official source archive."""

import json
import os
import shutil
import subprocess
import sys
import tarfile
from collections import defaultdict
from hashlib import file_digest
from pathlib import Path

TARGETS = ("linux/amd64", "linux/arm64", "darwin/amd64", "darwin/arm64", "windows/amd64")
MODULE = "github.com/moby/buildkit"


def main() -> None:
    executable, filename, output = map(Path, sys.argv[1:])
    module_root = Path(__file__).resolve().parent
    locked = json.loads((module_root / "source.lock.json").read_text())["buildkit"]
    output = output.resolve()
    output.mkdir()
    with filename.open("rb") as stream:
        if file_digest(stream, "sha256").hexdigest() != locked["archive_sha256"]:
            raise SystemExit("pinned source archive digest mismatch")
        stream.seek(0)
        with tarfile.open(fileobj=stream, mode="r:gz") as archive:
            archive.extractall(output, filter="data")
    upstream = output / ("buildkit-" + locked["commit"])
    source = module_root / "main.go"
    env = {
        "PATH": os.environ["PATH"],
        "HOME": str(output),
        "GOPROXY": "off",
        "GOSUMDB": "off",
        "GOTOOLCHAIN": "local",
        "GOENV": "off",
        "GOWORK": "off",
        "GOFLAGS": "-short",
        "CGO_ENABLED": "0",
        "GOCACHE": os.environ["GOCACHE"],
    }
    grouped = defaultdict(set)
    directories = {}
    for target in TARGETS:
        build_os, arch = target.split("/")
        listing = subprocess.check_output(
            [
                str(executable.resolve()),
                "list",
                "-mod=vendor",
                "-deps",
                "-f",
                '{{if and .Module (ne .ImportPath "command-line-arguments")}}'
                '{{.Module.Path}}{{"\t"}}{{.Module.Version}}{{"\t"}}{{.ImportPath}}{{"\t"}}{{.Dir}}{{end}}',
                str(source),
            ],
            cwd=upstream,
            env={**env, "GOOS": build_os, "GOARCH": arch},
            text=True,
        )
        for row in filter(None, listing.splitlines()):
            module, version, package, directory = row.split("\t")
            grouped[module, version or locked["version"]].add(package)
            directories[package] = Path(directory)
    vendor = output / "vendor"
    metadata = (upstream / "vendor/modules.txt").read_text().splitlines()
    go_versions = {MODULE: "## explicit; go 1.26.8"}
    for index, line in enumerate(metadata[:-1]):
        if line.startswith("# ") and metadata[index + 1].startswith("## "):
            go_versions[line.split()[1]] = metadata[index + 1]
    manifest = []
    for (module, version), packages in sorted(grouped.items()):
        manifest.extend([f"# {module} {version}", go_versions[module], *sorted(packages)])
    for package, package_dir in sorted(directories.items()):
        shutil.copytree(package_dir, vendor / package, dirs_exist_ok=True)
    (vendor / "modules.txt").write_text("\n".join(manifest) + "\n")
    mod = (
        "module github.com/keroack/infra/tools/native/layer-cache-decoder\n\n"
        "go 1.27.3\n\nrequire (\n"
    )
    mod += "".join(f"\t{module} {version}\n" for module, version in sorted(grouped))
    (output / "go.mod").write_text(mod + ")\n")
    notices = ["Layer-cache decoder upstream notices", ""]
    for module, version in sorted(grouped):
        directory = upstream if module == MODULE else upstream / "vendor" / module
        files = sorted(
            path
            for path in directory.iterdir()
            if path.is_file()
            and path.name.upper().startswith(
                ("LICENSE", "LICENCE", "NOTICE", "COPYING", "COPYRIGHT")
            )
        )
        if not files:
            raise SystemExit(f"missing license for {module}")
        notices.extend([f"{module} {version}", ""])
        for path in files:
            notices.extend([path.name, path.read_text().rstrip(), ""])
    (output / "NOTICES.txt").write_text("\n".join(notices), encoding="utf-8")
    pinned = set(grouped)
    checksums = []
    for line in (upstream / "go.sum").read_text().splitlines():
        path, revision, _ = line.split()
        if (path, revision.removesuffix("/go.mod")) in pinned:
            checksums.append(line)
    (output / "go.sum").write_text("\n".join(checksums) + "\n")


if __name__ == "__main__":
    main()
