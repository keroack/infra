"""Verified wheel and OCI inputs for the Python service image witness."""

import hashlib
import json
import os
import re
import shutil
import subprocess
import tempfile
import tomllib
from collections.abc import Mapping
from dataclasses import dataclass
from functools import cached_property
from pathlib import Path
from typing import Any
from urllib.parse import urlencode

from conftest import REPOSITORY_ROOT, bash

PACKAGES = REPOSITORY_ROOT / "provision/packages.sh"
FIXTURE = REPOSITORY_ROOT / "tests/testdata/python-service"
INDEX = "application/vnd.oci.image.index.v1+json"
MANIFEST = "application/vnd.oci.image.manifest.v1+json"
SHA256 = re.compile(r"sha256:[0-9a-f]{64}")
# The repository names and actual upstream index transport lengths in the accepted trial.
PUBLISHERS = {
    "docker/dockerfile": ("registry-1.docker.io", "auth.docker.io", "registry.docker.io", 9078),
    "library/python": ("registry-1.docker.io", "auth.docker.io", "registry.docker.io", 10365),
    "astral-sh/uv": ("ghcr.io", "ghcr.io", "ghcr.io", 2195),
}


@dataclass(frozen=True)
class Descriptor:
    digest: str
    size: int

    def __post_init__(self) -> None:
        assert SHA256.fullmatch(self.digest), self.digest
        assert self.size > 0, self

    @property
    def hex(self) -> str:
        return self.digest.removeprefix("sha256:")

    @classmethod
    def read(cls, record: Mapping[str, Any]) -> Descriptor:
        return cls(record["digest"], record["size"])

    def verify(self, path: Path) -> None:
        assert path.stat().st_size == self.size, f"{path}: expected {self.size} bytes"
        with path.open("rb") as stream:
            assert hashlib.file_digest(stream, "sha256").hexdigest() == self.hex, (
                f"{path}: expected {self.digest}"
            )


def prepare_wheels(project: Path, offline: bool) -> list[str]:
    arguments = ["project", "artifacts", "--root", str(FIXTURE)]
    if offline:
        arguments.append("--offline")
    result = bash(PACKAGES, *arguments, cwd=REPOSITORY_ROOT, check=False)
    assert result.returncode == 0, (
        f"Service wheels need project artifacts prepared: {result.stderr}"
    )
    cached = dict(line.split("\t", 1) for line in result.stdout.splitlines())
    entries = tomllib.loads((FIXTURE / ".keroack/project.toml").read_text())["artifacts"]
    wheelhouse = project / "fixture-wheels"
    wheelhouse.mkdir()
    constraints = []
    for entry in entries:
        filename = entry["url"].rsplit("/", 1)[-1]
        wheel = wheelhouse / filename
        shutil.copyfile(cached[entry["name"]], wheel)
        Descriptor(f"sha256:{entry['sha256']}", entry["size"]).verify(wheel)
        name, version, _ = filename.split("-", 2)
        constraints.append(f"{name.replace('_', '-')}=={version}")
    return constraints


def curl(*args: str, headers: str = "") -> bytes:
    result = subprocess.run(
        [
            "curl",
            "-q",
            "--silent",
            "--show-error",
            "--fail",
            "--location",
            "--max-redirs",
            "5",
            "--proto",
            "=https",
            "--proto-redir",
            "=https",
            "--connect-timeout",
            "15",
            "--max-time",
            "120",
            *args,
        ],
        input=headers.encode(),
        capture_output=True,
        timeout=125,
        env={"PATH": os.environ["PATH"]},
    )
    assert result.returncode == 0, result.stderr.decode(errors="replace")
    return result.stdout


@dataclass(frozen=True)
class InputImage:
    repository: str
    tag: str
    index: Descriptor

    @cached_property
    def authorization(self) -> str:
        _, authority, service, _ = PUBLISHERS[self.repository]
        query = urlencode({"service": service, "scope": f"repository:{self.repository}:pull"})
        response = json.loads(curl("--max-filesize", "65536", f"https://{authority}/token?{query}"))
        return "Authorization: Bearer " + response["token"]

    def fetch(self, kind: str, descriptor: Descriptor, destination: Path) -> None:
        host, _, _, _ = PUBLISHERS[self.repository]
        curl(
            "--header",
            "@-",
            "--output",
            str(destination),
            "--max-filesize",
            str(descriptor.size),
            f"https://{host}/v2/{self.repository}/{kind}/{descriptor.digest}",
            headers=f"{self.authorization}\nAccept: {INDEX}, {MANIFEST}\n",
        )


def image_inputs(dockerfile: str) -> list[InputImage]:
    references = re.findall(r"(?m)^(?:# syntax=|ARG (?:PYTHON|UV)_IMAGE=)(\S+)$", dockerfile)
    images = []
    for reference in references:
        name, digest = reference.split("@")
        name = name.removeprefix("docker.io/").removeprefix("ghcr.io/")
        repository, tag = name.split(":")
        images.append(InputImage(repository, tag, Descriptor(digest, PUBLISHERS[repository][3])))
    assert {image.repository for image in images} == PUBLISHERS.keys()
    assert len(images) == len(PUBLISHERS)
    return images


def download_dir() -> Path:
    if value := os.environ.get("KEROACK_DOWNLOAD_CACHE"):
        return Path(value)
    answer = bash(PACKAGES, "cache", "env", "--format", "json", cwd=REPOSITORY_ROOT)
    return Path(json.loads(answer.stdout)["variables"]["KEROACK_DOWNLOAD_CACHE"])


def write_link(path: Path, descriptor: Descriptor) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(descriptor.digest, encoding="ascii")


def stage_registry(
    root: Path, cache: Path, images: list[InputImage], *, offline: bool
) -> list[tuple[str, Descriptor]]:
    """Stage the sparse Distribution store whose readback the coordinator qualified."""
    store = root / "docker/registry/v2"

    def stage(image: InputImage, kind: str, descriptor: Descriptor) -> Path:
        saved = cache / f"service-oci-{descriptor.hex}"
        target = store / f"blobs/sha256/{descriptor.hex[:2]}/{descriptor.hex}/data"
        target.parent.mkdir(parents=True, exist_ok=True)
        assert not saved.is_symlink(), f"Expected a regular cache file: {saved}"
        if not saved.is_file():
            assert not offline, f"Missing {saved}. Prepare the service fixture in ordinary mode."
            cache.mkdir(parents=True, exist_ok=True)
            with tempfile.TemporaryDirectory(prefix=".service-oci-", dir=cache) as scratch:
                fetched = Path(scratch) / "blob"
                image.fetch(kind, descriptor, fetched)
                descriptor.verify(fetched)
                fetched.replace(saved)
        assert saved.stat().st_size == descriptor.size, f"{saved}: expected {descriptor.size} bytes"
        shutil.copyfile(saved, target)
        descriptor.verify(target)
        return target

    manifests = []
    for image in images:
        repo = store / "repositories" / image.repository
        index = json.loads(stage(image, "manifests", image.index).read_bytes())
        assert index["mediaType"] == INDEX
        [selected] = [
            entry
            for entry in index["manifests"]
            if entry["platform"]["os"] == "linux" and entry["platform"]["architecture"] == "amd64"
        ]
        assert selected["mediaType"] == MANIFEST
        child = Descriptor.read(selected)
        manifest = json.loads(stage(image, "manifests", child).read_bytes())
        assert manifest["mediaType"] == MANIFEST
        for record in [manifest["config"], *manifest["layers"]]:
            blob = Descriptor.read(record)
            stage(image, "blobs", blob)
            write_link(repo / f"_layers/sha256/{blob.hex}/link", blob)
        for descriptor in (image.index, child):
            write_link(repo / f"_manifests/revisions/sha256/{descriptor.hex}/link", descriptor)
            manifests.append((image.repository, descriptor))
        tag = repo / "_manifests/tags" / image.tag
        write_link(tag / "current/link", image.index)
        write_link(tag / f"index/sha256/{image.index.hex}/link", image.index)
    return manifests
