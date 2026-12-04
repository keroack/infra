"""The estate's publisher (docs/container-builds.md, Delivery): the images it runs, pinned beside
the build toolchain, and deliver.sh's survey and fetch before a fake copy tool and fake GitHub."""

import base64
import gzip
import hashlib
import itertools
import json
import os
import re
import shutil
import subprocess
import tarfile
import threading
import time
from collections.abc import Callable, Iterator, Mapping
from datetime import UTC, datetime
from functools import partial
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from io import BytesIO
from pathlib import Path
from subprocess import CompletedProcess
from typing import Any

import pytest

from catalog_json import load_catalog, package
from conftest import REPOSITORY_ROOT, fail_tar_after_extraction, make_executable
from conftest import run as launch

TOOLCHAIN = json.loads(
    (REPOSITORY_ROOT / "tools/internal/images/toolchain.json").read_text(encoding="utf-8")
)
DELIVER = REPOSITORY_ROOT / "tools/cmd/images/deliver.sh"
HARBOR, PROJECT, NAME, BUILDER = "harbor.example.test", "core", "core-service", "keroack/core"
WORKER = "core-worker"
MIRROR = "ghcr.io/keroack"
HARBOR_IMAGE, MIRROR_IMAGE = f"{HARBOR}/{PROJECT}/{NAME}", f"{MIRROR}/{PROJECT}/{NAME}"
BUILD, CHECKS = ".github/workflows/build-image.yaml", ".github/workflows/quality.yaml"
ROWS = {
    "checks": f"builder {BUILDER} {BUILD} {CHECKS} push,workflow_dispatch",
    "none": f"builder {BUILDER} {BUILD} none workflow_dispatch",
}
EVENT = {"checks": "push", "none": "workflow_dispatch"}
CLUSTER, FETCH_IMAGE = "c" * 40, "registry.example.test/publisher@sha256:" + "f" * 64
C0, C1, C2, C3, C4, C5, C6, C7, C8, C9 = (
    hashlib.sha1(f"c{n}".encode()).hexdigest() for n in range(10)
)
ANOTHER = "sha256:" + "9" * 64
MANIFEST = "application/vnd.oci.image.manifest.v1+json"
INDEX = "application/vnd.oci.image.index.v1+json"
DELIVERY = "application/vnd.keroack.delivery.v1+json"
RECEIPT = "application/vnd.keroack.image-receipt.v1+json"
EMPTY = {
    "mediaType": "application/vnd.oci.empty.v1+json",
    "digest": "sha256:44136fa355b3678a1146ad16f7e8649e94fb4fc21fe77e8310c060f61caaff8a",
    "size": 2,
}
STATEMENT = (
    "Qualified by the success on main of each run named here, of the builder's build workflow and, "
    "where the delivery table names one, its checks workflow: conclusions of runs whose workflows "
    "the builder's authors control."
)
# Harbor's observed absence line, naming the repository asked at either side.
ABSENT = {
    HARBOR: "Error listing repository tags: fetching tags list: unknown: repository "
    "{repository} not found",
    "ghcr.io": "Error listing repository tags: fetching tags list: unknown: repository "
    "{repository} not found",
}
MANIFEST_FAILURE = (
    'time="2026-11-15T13:18:00Z" level=fatal msg="Error parsing image name '
    r'\"{reference}\": reading manifest {tag} in {image}: {answer}"'
)
AUTHORIZATION_REFUSALS = [
    "unauthorized: user name unknown",
    "denied: repository rehearsal/api not found",
    "forbidden: artifact rehearsal/api:tag not found",
    # Harbor 2.15.4's own answer to a read without the project's permission, through skopeo
    # 1.24.1, as observed for anonymous and foreign-robot reads (exit status 1).
    "unauthorized: unauthorized to access repository: rehearsal/api, action: pull: "
    "unauthorized to access repository: rehearsal/api, action: pull",
]
DENIAL_WORDS = ("unauthorized", "denied", "forbidden")
REFERENCE_REFUSALS = [
    (f"{word}-api", "denied: repository {path} not found") for word in DENIAL_WORDS
] + [
    ("un", "unauthorized: artifact {path}:{tag} not found"),
    # The only word sits in a token that holds a slash and is none of the four spellings set
    # aside: a helper that dropped every such token would read this absence and write.
    ("api", "unknown: repository {path} not found, denied/{path}"),
]

FAKE_SKOPEO = r"""#!/usr/bin/env python3
import hashlib
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
fixture = json.loads(Path(__file__).with_suffix(".json").read_text())
with open(fixture["log"], "a", encoding="utf-8") as log:
    log.write(json.dumps(args) + "\n")
with Path(__file__).with_suffix(".environment").open("a") as log:
    log.write(json.dumps(sorted(os.environ)) + "\n")
registries = Path(fixture["registries"])


def fail(message, status=1):
    print("time=\"2026-11-15T13:18:00Z\" level=info msg=\"skopeo fake\"", file=sys.stderr)
    if args[0] == "inspect":
        host, repository, tag, root = reference(args[-1])
        message = fixture["manifest_failure"].format(reference=args[-1], tag=tag or root,
                                                   image=f"{host}/{repository}", answer=message)
    print(message, file=sys.stderr)
    sys.exit(status)


def option(name):
    return args[args.index(name) + 1] if name in args else None


def reference(text):
    host, _, path = text.removeprefix("docker://").partition("/")
    repository, _, digest = path.partition("@")
    tag = None
    if not digest and ":" in path.rsplit("/", 1)[-1]:
        repository, _, tag = path.rpartition(":")
    return host, repository, tag, digest


def tags(host, repository):
    return registries / host / "tags" / repository.replace("/", "%2F")


def holds_key(host, authfile):
    key = registries / host / "authfile-key"
    return authfile is not None and key.read_text().strip() in Path(authfile).read_text()


def may_read(host, authfile, token):
    bearer = registries / host / "bearer"
    if token is not None and (not bearer.exists() or bearer.read_text().strip() != token):
        return False
    return not (registries / host / "private").exists() or holds_key(host, authfile)


def blob(host, digest):
    path = registries / host / "blobs" / digest.removeprefix("sha256:")
    if not path.is_file() or (registries / host / "lost" / path.name).exists():
        return None
    return path.read_bytes()


def manifest_of(text, authfile, token):
    host, repository, tag, digest = reference(text)
    if not may_read(host, authfile, token):
        fail("unauthorized: authentication required")
    if tag is not None:
        directory = tags(host, repository)
        if not directory.is_dir():
            message = (f"unknown: repository {repository} not found"
                       if host == "harbor.example.test" else "name unknown")
            fail(message)
        listed = directory / tag
        if not listed.is_file() and host == "harbor.example.test":
            fail(f"unknown: artifact {repository}:{tag} not found")
        digest = listed.read_text().strip() if listed.is_file() else ""
    data = blob(host, digest) if digest else None
    if data is None:
        fail("manifest unknown", 2)
    return host, data


def sha(data):
    return "sha256:" + hashlib.sha256(data).hexdigest()


def closure(data, read):
    result = {sha(data): data}
    manifest = json.loads(data)
    if not isinstance(manifest, dict):
        return result
    children = manifest.get("manifests", [])
    descriptors = children or [manifest["config"], *manifest["layers"]]
    for entry in descriptors:
        content = read(entry["digest"])
        if content is None or sha(content) != entry["digest"]:
            fail(f"Error copying blob {entry['digest']}: blob unknown to registry")
        result.update(closure(content, read) if children else {entry["digest"]: content})
    return result


operation = args[0]
failure = fixture.get("fail", "")
if failure:
    subcommand, host, message = failure.split(":", 2)
    if subcommand == operation and any(reference(a)[0] == host for a in args if a.startswith("docker://")):
        fail(message)
if operation == "list-tags":
    host, repository, _, _ = reference(args[-1])
    if not may_read(host, option("--authfile"), option("--registry-token")):
        fail("Error listing repository tags: fetching tags list: unauthorized")
    listed = tags(host, repository)
    if not listed.is_dir():
        fail((registries / host / "absent").read_text().strip().format(repository=repository))
    names = sorted(p.name for p in listed.iterdir())
    print(json.dumps({"Repository": f"{host}/{repository}", "Tags": names}))
elif operation == "inspect":
    if args[-1] == fixture.get("inspect_failure"):
        fail("fixture inspect refused", fixture.get("inspect_status", 1))
    host, data = manifest_of(args[-1], option("--authfile"), option("--registry-token"))
    if "--config" in args:
        config = json.loads(data)["config"]["digest"]
        data = blob(host, config)
        if data is None:
            fail(f"Error reading blob {config}: blob unknown to registry")
    sys.stdout.buffer.write(data)
elif operation == "copy":
    source, destination = args[-2:]
    if destination == fixture.get("copy_failure_destination"):
        fail("fixture copy refused")
    race = fixture.get("before_copy", {}).pop(destination, None)
    if race:
        Path(__file__).with_suffix(".json").write_text(json.dumps(fixture))
        host, repository, tag, _ = reference(destination)
        listed = tags(host, repository) / tag
        listed.parent.mkdir(parents=True, exist_ok=True)
        listed.write_text(race)
    if source.startswith("docker://"):
        host, data = manifest_of(source, option("--src-authfile"), option("--src-registry-token"))
        blobs = closure(data, lambda d: blob(host, d))
    else:
        layout = Path(source.removeprefix("oci:"))
        (index,) = json.loads((layout / "index.json").read_text())["manifests"]
        data = (layout / "blobs/sha256" / index["digest"][7:]).read_bytes()
        blobs = closure(data, lambda d: (layout / "blobs/sha256" / d[7:]).read_bytes())
    if destination.startswith("oci:"):
        layout = Path(destination.removeprefix("oci:"))
        (layout / "blobs/sha256").mkdir(parents=True, exist_ok=True)
        if fixture.get("redigest"):
            data = json.dumps(json.loads(data), indent=1).encode()
            blobs[sha(data)] = data
        for d, content in blobs.items():
            if d != fixture.get("omit_oci_blob", {}).get(host):
                (layout / "blobs/sha256" / d[7:]).write_bytes(content)
        (layout / "oci-layout").write_text('{"imageLayoutVersion":"1.0.0"}')
        index = {"mediaType": json.loads(data)["mediaType"], "digest": sha(data), "size": len(data)}
        index_bytes = json.dumps({"schemaVersion": 2, "manifests": [index]}).encode()
        prefix = registries / "copy-index-prefix"
        if prefix.exists():
            index_bytes = prefix.read_bytes() + index_bytes[1:]
        (layout / "index.json").write_bytes(index_bytes)
    else:
        host, repository, tag, _ = reference(destination)
        if not holds_key(host, option("--dest-authfile") or option("--authfile")):
            fail("Error writing manifest: unauthorized: authentication required")
        (registries / host / "blobs").mkdir(parents=True, exist_ok=True)
        for d, content in blobs.items():
            if d != fixture.get("omit_registry_blob", {}).get(host):
                (registries / host / "blobs" / d[7:]).write_bytes(content)
                (registries / host / "lost" / d[7:]).unlink(missing_ok=True)
        if tag is not None:
            listed = tags(host, repository) / tag
            if listed.exists() and (registries / host / "immutable").exists():
                name = repository.rpartition("/")[2]
                fail(f"Error writing manifest: Failed to process request due to '{name}:{tag}' "
                     "configured as immutable.")
            listed.parent.mkdir(parents=True, exist_ok=True)
            listed.write_text(sha(data))
            moved = fixture.get("after_copy", {}).get(destination)
            if moved:
                listed.write_text(moved)
        if option("--digestfile"):
            Path(option("--digestfile")).write_text(fixture.get("digestfile", sha(data)))
else:
    fail(f"unexpected skopeo operation: {args}", 91)
"""


# curl as fetch runs it, logging arguments, environment names and transfer results.
FAKE_CURL = r"""#!/usr/bin/env python3
import json
import os
import subprocess
import sys
from pathlib import Path

fixture = json.loads(Path(__file__).with_suffix(".json").read_text())
result = subprocess.run([fixture["real"], *sys.argv[1:]], stdout=subprocess.PIPE)
with open(fixture["log"], "a", encoding="utf-8") as log:
    log.write(json.dumps({"arguments": sys.argv[1:], "environment": sorted(os.environ),
        "code": result.returncode, "writeout": result.stdout.decode()}) + "\n")
sys.stdout.buffer.write(result.stdout)
sys.exit(result.returncode)
"""


def digest(data: bytes) -> str:
    return "sha256:" + hashlib.sha256(data).hexdigest()


def descriptor(media_type: str, data: bytes) -> dict[str, Any]:
    return {"mediaType": media_type, "digest": digest(data), "size": len(data)}


Image = tuple[bytes, dict[str, bytes]]


def repeated_configuration(data: bytes) -> bytes:
    return (
        b'{"config":{"Labels":{"org.opencontainers.image.source":'
        b'"https://github.com/keroack/core"},"User":"0"},'
        + data[1:].replace(b'"config": {"Labels": {}}', b'"config":{"User":"1002"}')
    )


REPEATED_CONFIGS: dict[str, Callable[[bytes], bytes]] = {
    "an earlier and a later config object": repeated_configuration,
    "identical scalar labels": lambda data: data.replace(
        b'"Labels": {}', b'"Labels":{"repeat":1,"repeat":1}'
    ),
    "an array object's repeated key": lambda data: (
        data[:-1] + b',"extra":[{"repeat":1,"repeat":2}]}'
    ),
    "a repeated empty container": lambda data: data[:-1] + b',"extra":{},"extra":[]}',
}


def complex_configuration(data: bytes) -> bytes:
    return data[:-1] + b',"nested":[[],{},[{"same":1},{"same":2}]],"number":1e2}'


def oci_image(
    *,
    platform: tuple[str, str] = ("linux", "amd64"),
    source_label: str | None = None,
    layer: bytes,
    manifest_extra: dict[str, Any] | None = None,
    layer_extra: dict[str, Any] | None = None,
    config_extra: dict[str, Any] | None = None,
    manifest_tail: bytes = b"",
    config_tail: bytes = b"",
    manifest_transform: Callable[[bytes], bytes] | None = None,
    config_transform: Callable[[bytes], bytes] | None = None,
) -> Image:
    """An image's manifest and blobs. Each extra's members follow those already there, and a tail
    follows a document's bytes, inside what its digest and size cover."""
    labels = {} if source_label is None else {"org.opencontainers.image.source": source_label}
    config = {"architecture": platform[1], "os": platform[0], "config": {"Labels": labels}}
    config_bytes = json.dumps(config | (config_extra or {})).encode() + config_tail
    if config_transform is not None:
        config_bytes = config_transform(config_bytes)
    layers = [descriptor("application/vnd.oci.image.layer.v1.tar", layer) | (layer_extra or {})]
    manifest = {
        "schemaVersion": 2,
        "mediaType": MANIFEST,
        "config": descriptor("application/vnd.oci.image.config.v1+json", config_bytes),
        "layers": layers,
    }
    manifest = {k: v for k, v in (manifest | (manifest_extra or {})).items() if v is not None}
    manifest_bytes = json.dumps(manifest).encode() + manifest_tail
    if manifest_transform is not None:
        manifest_bytes = manifest_transform(manifest_bytes)
    return manifest_bytes, {digest(data): data for data in (manifest_bytes, config_bytes, layer)}


def record_image(*layers: tuple[str, bytes], **changes: Any) -> Image:
    manifest = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": MANIFEST,
            "artifactType": DELIVERY,
            "config": EMPTY,
            "layers": [descriptor(media_type, data) for media_type, data in layers],
        }
        | changes
    ).encode()
    return manifest, {digest(data): data for data in (manifest, b"{}", *(d for _, d in layers))}


def oci_archive(
    path: Path,
    *,
    link: bool = False,
    drop_blob: bool = False,
    two_manifests: bool = False,
    index: bytes | None = None,
    sparse: int = 0,
    members: dict[str, bytes] | None = None,
    index_extra: dict[str, Any] | None = None,
    index_transform: Callable[[bytes], bytes] | None = None,
    unreadable: bool = False,
    compressed: bool = False,
    crafted_compressed: bool = False,
    stray: tuple[str, str] | None = None,
    corrupt_layer: bool = False,
    rooted_image: Image | None = None,
    duplicate: str | None = None,
    **image: Any,
) -> str:
    """A tar shaped like BuildKit's OCI export of oci_image's image, and its root digest. sparse
    adds a member of 512 stored bytes whose PAX headers declare that real size."""
    manifest, blobs = rooted_image if rooted_image is not None else oci_image(**image)
    root = descriptor(MANIFEST if rooted_image is None else INDEX, manifest) | (index_extra or {})
    listed = {"schemaVersion": 2, "manifests": [root] * (2 if two_manifests else 1)}
    index_bytes = json.dumps(listed).encode() if index is None else index
    if index_transform is not None:
        index_bytes = index_transform(index_bytes)
    with tarfile.open(path, "w", format=tarfile.PAX_FORMAT) as archive:
        for directory in ("blobs/", "blobs/sha256/"):
            entry = tarfile.TarInfo(directory)
            entry.type, entry.mode = tarfile.DIRTYPE, 0o755
            archive.addfile(entry)
        files = {f"blobs/sha256/{d[7:]}": data for d, data in blobs.items()}
        if drop_blob:
            del files[f"blobs/sha256/{digest(image['layer'])[7:]}"]
        if corrupt_layer:
            files[f"blobs/sha256/{digest(image['layer'])[7:]}"] = bytes(len(image["layer"]))
        files |= {"index.json": index_bytes, "oci-layout": b'{"imageLayoutVersion":"1.0.0"}'}
        files |= members or {}
        entries = list(files.items())
        if duplicate is not None:
            assert duplicate in files
            entries.insert(0, (duplicate, b"conflicting entry"))
        for name, data in entries:
            entry = tarfile.TarInfo(name)
            entry.size = len(data)
            archive.addfile(entry, BytesIO(data))
        if sparse:
            entry = tarfile.TarInfo("blobs/sha256/" + "d" * 64)
            entry.size = 512
            entry.pax_headers = {
                "GNU.sparse.size": str(sparse),
                "GNU.sparse.numblocks": "1",
                "GNU.sparse.map": "0,512",
            }
            archive.addfile(entry, BytesIO(bytes(512)))
        if link:
            entry = tarfile.TarInfo("blobs/sha256/" + "e" * 64)
            entry.type, entry.linkname = tarfile.SYMTYPE, "/etc/passwd"
            archive.addfile(entry)
        if stray:
            entry = tarfile.TarInfo(stray[0])
            entry.gname, entry.size = stray[1], 4096
            entry.pax_headers = {"mtime": str(10**17)}
            archive.addfile(entry, BytesIO(bytes(entry.size)))
    if unreadable:
        with path.open("r+b") as archive_bytes:
            archive_bytes.seek(148)
            archive_bytes.write(b"0000000\0")
    if compressed:
        path.write_bytes(gzip.compress(path.read_bytes(), compresslevel=0))
    if crafted_compressed:
        compressed_bytes = gzip.compress(path.read_bytes(), compresslevel=0, mtime=0)
        extra = b"x" * 245 + b"ustar" + b"x" * 262
        path.write_bytes(
            compressed_bytes[:3]
            + bytes([compressed_bytes[3] | 4])
            + compressed_bytes[4:10]
            + len(extra).to_bytes(2, "little")
            + extra
            + compressed_bytes[10:]
        )
    return root["digest"]


def write_layout(directory: Path, image: Image) -> str:
    manifest, blobs = image
    (directory / "blobs/sha256").mkdir(parents=True)
    for d, data in blobs.items():
        (directory / "blobs/sha256" / d[7:]).write_bytes(data)
    (directory / "oci-layout").write_text('{"imageLayoutVersion":"1.0.0"}')
    index = {"schemaVersion": 2, "manifests": [descriptor(MANIFEST, manifest)]}
    (directory / "index.json").write_text(json.dumps(index))
    return digest(manifest)


def words(document: dict[str, Any], kind: str | None = None) -> list[str]:
    return [w["text"] for w in document["words"] if kind is None or w["kind"] == kind]


class Publisher:
    """deliver.sh's world: a delivery table, a work directory, the credential files and the fake
    copy tool before the registries it keeps."""

    def __init__(self, root: Path) -> None:
        self.root = root.resolve()
        self.work = self.root / "work"
        self.work.mkdir()
        self.registries = self.root / "registries"
        self.log = self.root / "skopeo.jsonl"
        self.curl_log = self.root / "curl.jsonl"
        (self.root / "bin").mkdir()
        make_executable(self.root / "bin/skopeo", FAKE_SKOPEO)
        make_executable(self.root / "bin/curl", FAKE_CURL)
        self.skopeo_fixture = self.root / "bin/skopeo.json"
        self.skopeo_fixture.write_text(
            json.dumps(
                {
                    "log": str(self.log),
                    "registries": str(self.registries),
                    "manifest_failure": MANIFEST_FAILURE,
                }
            )
        )
        (self.root / "bin/curl.json").write_text(
            json.dumps({"log": str(self.curl_log), "real": shutil.which("curl")})
        )
        self.authfiles = {}
        for host, marker in ((HARBOR, "immutable"), ("ghcr.io", "private")):
            (self.registries / host).mkdir(parents=True)
            key = hashlib.sha256(host.encode()).hexdigest()
            (self.registries / host / "authfile-key").write_text(key)
            (self.registries / host / marker).write_text("")
            (self.registries / host / "absent").write_text(ABSENT[host])
            self.authfiles[host] = self.root / f"{host}.authfile"
            self.authfiles[host].write_text(json.dumps({"auths": {host: {"auth": key}}}))
        (self.registries / "ghcr.io/immutable").write_text("")
        self.token = self.root / "token"
        self.token.write_text("fixture-read-token\n")
        self.table = self.root / "table"
        self.write_table()
        self.environment = {"PATH": f"{self.root / 'bin'}{os.pathsep}{os.environ['PATH']}"}

    def skopeo_control(self, **changes: Any) -> None:
        self.skopeo_fixture.write_text(
            json.dumps(json.loads(self.skopeo_fixture.read_text()) | changes)
        )

    def table_lines(
        self,
        form: str = "none",
        stale_after: int = 1800,
        names: tuple[str, ...] = (NAME,),
        max_archive_bytes: int = 1048576,
        scheme: str = "https",
        reader: str = "private",
    ) -> list[str]:
        return [
            f"harbor {scheme}://{HARBOR} {PROJECT}",
            f"mirror {MIRROR} {reader}",
            f"max-archive-bytes {max_archive_bytes}",
            f"stale-after {stale_after}",
            f"cluster {CLUSTER}",
            f"images {FETCH_IMAGE} {TOOLCHAIN['skopeo']}",
            f"{ROWS[form]} {','.join(names)}",
        ]

    def write_table(
        self,
        form: str = "none",
        stale_after: int = 1800,
        names: tuple[str, ...] = (NAME,),
        max_archive_bytes: int = 1048576,
        scheme: str = "https",
        reader: str = "private",
    ) -> None:
        lines = self.table_lines(form, stale_after, names, max_archive_bytes, scheme, reader)
        self.table.write_text("\n".join(lines) + "\n")

    def run(self, *arguments: str, env: dict[str, str] | None = None) -> CompletedProcess[str]:
        # By its path, as its launcher runs it: `bash FILE` would not read the first line's -p.
        return launch(
            [str(DELIVER), *arguments],
            cwd=self.root,
            env={**self.environment, **(env or {})},
            check=False,
        )

    def survey(self, *extra: str, env: dict[str, str] | None = None) -> CompletedProcess[str]:
        mirror = str(self.authfiles["ghcr.io"])
        common = ("--table", str(self.table), "--work", str(self.work), "--mirror-authfile", mirror)
        return self.run("survey", *common, *extra, env=env)

    def fetch(
        self, api: str, *extra: str, env: dict[str, str] | None = None
    ) -> CompletedProcess[str]:
        common = ("--table", str(self.table), "--work", str(self.work))
        token = ("--github-token-file", str(self.token), "--github-api", api)
        return self.run("fetch", *common, *token, *extra, env=env)

    def import_(self, *extra: str, env: dict[str, str] | None = None) -> CompletedProcess[str]:
        return self.run(
            "import",
            "--table",
            str(self.table),
            "--work",
            str(self.work),
            "--harbor-authfile",
            str(self.authfiles[HARBOR]),
            *extra,
            env=env,
        )

    def mirror(self, *, env: dict[str, str] | None = None) -> CompletedProcess[str]:
        return self.run(
            "mirror",
            "--table",
            str(self.table),
            "--work",
            str(self.work),
            "--mirror-authfile",
            str(self.authfiles["ghcr.io"]),
            env=env,
        )

    def fresh_pass(self) -> None:
        self.work = self.root / f"work-{len(list(self.root.glob('work*')))}"
        self.work.mkdir()

    def tag(self, host: str, tag: str, name: str = NAME) -> str | None:
        repository = f"{PROJECT}/{name}" if host == HARBOR else f"keroack/{PROJECT}/{name}"
        path = self.registries / host / "tags" / repository.replace("/", "%2F") / tag
        return path.read_text() if path.exists() else None

    def calls(self) -> list[list[str]]:
        if not self.log.exists():
            return []
        return [json.loads(line) for line in self.log.read_text().splitlines()]

    def document(self, step: str) -> dict[str, Any]:
        return json.loads((self.work / f"{step}.json").read_text())

    def seed(
        self, host: str, tag: str, image: Image, *, lost: bool = False, name: str = NAME
    ) -> str:
        manifest, blobs = image
        (self.registries / host / "blobs").mkdir(exist_ok=True)
        for d, data in blobs.items():
            (self.registries / host / "blobs" / d[7:]).write_bytes(data)
        repository = f"{PROJECT}/{name}" if host == HARBOR else f"keroack/{PROJECT}/{name}"
        listed = self.registries / host / "tags" / repository.replace("/", "%2F")
        listed.mkdir(parents=True, exist_ok=True)
        (listed / tag).write_text(digest(manifest))
        if lost:
            (self.registries / host / "lost").mkdir(exist_ok=True)
            (self.registries / host / "lost" / digest(manifest)[7:]).write_text("")
        return digest(manifest)


@pytest.fixture
def publisher(tmp_path: Path) -> Publisher:
    return Publisher(tmp_path)


def test_the_copy_tool_is_pinned_by_its_immutable_tag_and_digest() -> None:
    assert re.match(
        r"^quay\.io/containers/skopeo:v[0-9]+\.[0-9]+\.[0-9]+-immutable@sha256:[0-9a-f]{64}$",
        TOOLCHAIN.get("skopeo", ""),
    )


def test_jq_is_the_catalogs_jq_by_digest() -> None:
    jq = package(load_catalog(), "jq")["pin"]
    assert re.fullmatch(
        rf"ghcr\.io/jqlang/jq:{re.escape(jq)}@sha256:[0-9a-f]{{64}}", TOOLCHAIN.get("jq", "")
    )


def unreadable(line: int) -> str:
    return f"line {line} is not one the publisher reads: nothing read"


TABLE_REFUSALS: dict[str, tuple[Callable[[list[str]], list[str]], str]] = {
    "unknown key": (lambda lines: [*lines, "colour blue"], unreadable(8)),
    "no harbor line": (lambda lines: lines[1:], "has no harbor line: nothing read"),
    "a name under two builders": (
        lambda lines: [*lines, f"builder keroack/other {BUILD} none workflow_dispatch {NAME}"],
        f"names {NAME} twice: nothing read",
    ),
    "a cluster that is not 40 hex": (
        lambda lines: [*lines[:4], "cluster c0ffee", *lines[5:]],
        unreadable(5),
    ),
    "a workflow outside .github/workflows": (
        lambda lines: [*lines[:6], f"builder {BUILDER} build-image.yaml none push {NAME}"],
        unreadable(7),
    ),
    "a checks field that is neither a workflow nor none": (
        lambda lines: [*lines[:6], f"builder {BUILDER} {BUILD} quality.yaml push {NAME}"],
        unreadable(7),
    ),
    "a blank line": (lambda lines: [*lines[:3], "", *lines[3:]], unreadable(4)),
    "an event outside push, workflow_dispatch, and workflow_run": (
        lambda lines: [*lines[:6], f"builder {BUILDER} {BUILD} none pull_request {NAME}"],
        unreadable(7),
    ),
    "duplicate event in builder row": (
        lambda lines: [*lines[:6], f"builder {BUILDER} {BUILD} none push,push {NAME}"],
        "names event push twice: nothing read",
    ),
    "duplicate workflow_run event in three-event builder row": (
        lambda lines: [
            *lines[:6],
            f"builder {BUILDER} {BUILD} none workflow_run,workflow_dispatch,workflow_run {NAME}",
        ],
        "names event workflow_run twice: nothing read",
    ),
    "four events in builder row": (
        lambda lines: [
            *lines[:6],
            f"builder {BUILDER} {BUILD} none push,workflow_dispatch,workflow_run,push {NAME}",
        ],
        unreadable(7),
    ),
    "duplicate stage row": (
        lambda lines: [*lines, "stage core-build-cache/stage", "stage other-stage"],
        "names stage twice: nothing read",
    ),
    "invalid stage prefix with uppercase": (
        lambda lines: [*lines, "stage Core-Stage"],
        unreadable(8),
    ),
    "invalid stage prefix with traversal": (
        lambda lines: [*lines, "stage ../escape"],
        unreadable(8),
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", TABLE_REFUSALS)
def test_the_publisher_refuses_a_table_it_cannot_read(publisher: Publisher, case: str) -> None:
    change, refusal = TABLE_REFUSALS[case]
    publisher.table.write_text("\n".join(change(publisher.table_lines())) + "\n")
    result = publisher.survey()
    assert result.returncode == 1, result.stderr
    assert f"the delivery table {publisher.table} {refusal}" in result.stderr
    assert not publisher.log.exists()
    assert not (publisher.work / "survey.json").exists()


CREDENTIAL_REFUSALS = {
    "survey given the GitHub token": ("survey", "--github-token-file"),
    "survey given the Harbor robot": ("survey", "--harbor-authfile"),
    "fetch given the mirror's credential": ("fetch", "--mirror-authfile"),
    "fetch given the Harbor robot": ("fetch", "--harbor-authfile"),
    "import given the mirror's credential": ("import", "--mirror-authfile"),
    "import given the GitHub token": ("import", "--github-token-file"),
    "mirror given the Harbor robot": ("mirror", "--harbor-authfile"),
    "mirror given the GitHub token": ("mirror", "--github-token-file"),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", CREDENTIAL_REFUSALS)
def test_each_command_holds_its_own_credential_alone(publisher: Publisher, case: str) -> None:
    step, flag = CREDENTIAL_REFUSALS[case]
    own = {
        "survey": ("--mirror-authfile", publisher.authfiles["ghcr.io"]),
        "fetch": ("--github-token-file", publisher.token),
        "import": ("--harbor-authfile", publisher.authfiles[HARBOR]),
        "mirror": ("--mirror-authfile", publisher.authfiles["ghcr.io"]),
    }[step]
    result = publisher.run(
        step,
        "--table",
        str(publisher.table),
        "--work",
        str(publisher.work),
        own[0],
        str(own[1]),
        flag,
        str(publisher.authfiles[HARBOR]),
    )
    assert result.returncode == 1, result.stderr
    assert f"{flag} is not {step}'s: each command holds its own credential alone" in result.stderr
    assert not publisher.log.exists()
    assert not list(publisher.work.iterdir())


@pytest.mark.heavy
def test_survey_records_both_registries_and_holds_what_differs(publisher: Publisher) -> None:
    images = {commit: oci_image(layer=commit.encode()) for commit in (C1, C2, C3)}
    record = record_image((DELIVERY, b'{"schema":1}'))
    harbor = {
        C1: publisher.seed(HARBOR, C1, images[C1]),
        f"{C1}.delivery": publisher.seed(HARBOR, f"{C1}.delivery", record),
        C2: publisher.seed(HARBOR, C2, images[C2]),
    }
    mirror = {
        C1: publisher.seed("ghcr.io", C1, images[C1]),
        f"{C1}.delivery": publisher.seed("ghcr.io", f"{C1}.delivery", record),
        C2: publisher.seed("ghcr.io", C2, oci_image(layer=b"another")),
        C3: publisher.seed("ghcr.io", C3, images[C3]),
    }
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey["repositories"] == {NAME: {"harbor": harbor, "mirror": mirror}}
    assert [(w["kind"], w["set"]) for w in survey["words"]] == [
        ("held", f"{BUILDER}@{C2}"),
        ("held", f"{BUILDER}@{C3}"),
    ]
    assert words(survey) == [
        f"{HARBOR_IMAGE}:{C2} is {harbor[C2]} in Harbor and {mirror[C2]} in the mirror: held, "
        "nothing written; an operator decides which digest stands and deletes the tag at the other "
        "registry",
        f"{HARBOR_IMAGE}:{C3} is {mirror[C3]} in the mirror and Harbor does not list it: held, "
        "nothing written; an operator restores it into Harbor or deletes it at the mirror",
    ]
    assert (survey["restores"], survey["records"]) == ([], [])
    calls = publisher.calls()
    assert not [call for call in calls if call[-1].startswith("docker://") and call[0] == "copy"]
    harbor_calls = [
        call for call in calls if any(a.startswith(f"docker://{HARBOR}/") for a in call)
    ]
    assert harbor_calls
    assert not [c for c in harbor_calls if "--authfile" in c or "--src-authfile" in c]


@pytest.mark.heavy
def test_survey_writes_more_tags_than_one_argument_holds(publisher: Publisher) -> None:
    image = oci_image(layer=b"one image")
    for n in range(330):
        tag = f"{n:03d}" + "t" * 125
        for host in (HARBOR, "ghcr.io"):
            publisher.seed(host, tag, image)
    result = publisher.survey(env={"REPOSITORIES": "fixture-inherited-document"})
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert len(survey["repositories"][NAME]["harbor"]) == 330
    assert survey["words"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("scheme", ["http", "https"])
def test_survey_reads_without_tls_verification_only_for_an_http_harbor(
    publisher: Publisher, scheme: str
) -> None:
    lines = publisher.table_lines()
    publisher.table.write_text(
        "\n".join([f"harbor {scheme}://{HARBOR} {PROJECT}", *lines[1:]]) + "\n"
    )
    image = oci_image(layer=b"c1")
    publisher.seed(HARBOR, C1, image, lost=True)
    publisher.seed("ghcr.io", C1, image)
    publisher.seed(HARBOR, f"{C2}.delivery", record_image((DELIVERY, b'{"schema":1}')))
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    calls = publisher.calls()
    assert {call[0] for call in calls} == {"list-tags", "inspect", "copy"}
    hosts = {
        a.removeprefix("docker://").split("/")[0] for c in calls for a in c if "docker://" in a
    }
    assert hosts == {HARBOR, "ghcr.io"}
    if scheme == "https":
        assert not [call for call in calls if any("tls-verify" in a for a in call)]
        return
    for call in calls:
        copy = ["--src-tls-verify=false", "--dest-tls-verify=false"]
        expected = copy if call[0] == "copy" else ["--tls-verify=false"]
        assert call[1 : 1 + len(expected)] == expected, call


@pytest.mark.heavy
@pytest.mark.parametrize("mirrored", [True, False], ids=["the mirror holds it", "lost"])
def test_survey_pulls_what_harbor_lists_and_no_longer_serves(
    publisher: Publisher, mirrored: bool
) -> None:
    image = oci_image(layer=b"c1")
    lost = publisher.seed(HARBOR, C1, image, lost=True)
    if mirrored:
        publisher.seed("ghcr.io", C1, image)
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey["repositories"][NAME]["harbor"] == {C1: None}
    assert result.stderr.splitlines()[0].endswith('manifest unknown"')
    if mirrored:
        (restore,) = survey["restores"]
        layout = Path(restore["layout"])
        assert (restore["name"], restore["tag"], restore["digest"]) == (NAME, C1, lost)
        assert layout == publisher.work / "survey/pull" / NAME / C1
        index = json.loads((layout / "index.json").read_text())
        assert [m["digest"] for m in index["manifests"]] == [lost]
        assert survey["words"] == []
    else:
        assert survey["restores"] == []
        assert survey["words"] == [
            {
                "kind": "refused",
                "set": f"{BUILDER}@{C1}",
                "text": f"{HARBOR_IMAGE}:{C1}: Harbor lists it and neither Harbor nor the mirror "
                "serves it: lost",
            }
        ]


@pytest.mark.heavy
def test_survey_pulls_the_records_harbor_holds_and_the_mirror_lacks(publisher: Publisher) -> None:
    image = oci_image(layer=b"c1")
    publisher.seed(HARBOR, C1, image)
    publisher.seed("ghcr.io", C1, image)
    record = publisher.seed(
        HARBOR, f"{C1}.delivery", record_image((DELIVERY, b'{"schema":1}'), (RECEIPT, b"receipt"))
    )
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    layout = publisher.work / "survey/pull" / NAME / f"{C1}.delivery"
    assert survey["records"] == [
        {"name": NAME, "commit": C1, "digest": record, "layout": str(layout)}
    ]
    (copy,) = [call for call in publisher.calls() if call[0] == "copy"]
    assert [
        "inspect",
        "--raw",
        "--config",
        "--no-creds",
        f"docker://{HARBOR_IMAGE}@{record}",
    ] in publisher.calls()
    assert "--src-no-creds" in copy
    assert copy[-2:] == [f"docker://{HARBOR_IMAGE}@{record}", f"oci:{layout}"]
    assert survey["words"] == []


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("side", "refusal"),
    [
        (
            "mirror",
            "Error listing repository tags: fetching tags list: "
            "unauthorized: authentication required",
        ),
        ("harbor", "unauthorized: username unknown"),
        ("mirror", "unauthorized: username unknown"),
    ]
    + [(side, refusal) for side in ("harbor", "mirror") for refusal in AUTHORIZATION_REFUSALS],
)
def test_survey_reads_an_absent_repository_as_empty_and_stops_on_any_other_refusal(
    publisher: Publisher, side: str, refusal: str
) -> None:
    (publisher.registries / "ghcr.io/absent").write_text(
        "name unknown: repository name not known to registry"
    )
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    assert publisher.document("survey")["repositories"] == {NAME: {"harbor": {}, "mirror": {}}}
    (publisher.work / "survey.json").unlink()
    host, who, image = {
        "harbor": (HARBOR, "Harbor", HARBOR_IMAGE),
        "mirror": ("ghcr.io", "the mirror", MIRROR_IMAGE),
    }[side]
    publisher.skopeo_control(fail=f"list-tags:{host}:{refusal}")
    result = publisher.survey()
    assert result.returncode == 1
    assert f"{who} refused {image} ({refusal}): nothing more is read this pass" in result.stderr
    assert not (publisher.work / "survey.json").exists()
    assert writes(publisher) == []


@pytest.mark.heavy
def test_the_restore_survey_pulls_the_mirrors_tags_within_its_bounds(publisher: Publisher) -> None:
    images = {
        C1: oci_image(layer=b"c1"),
        f"{C1}.delivery": record_image((DELIVERY, b'{"schema":1}')),
        "latest": oci_image(layer=b"c1"),
        C2: oci_image(platform=("linux", "arm64"), layer=b"c2"),
        C3: oci_image(layer=b"c" * 1048577),
        C8: oci_image(layer=b"c8", layer_extra={"urls": ["https://example.test/layer"]}),
    }
    seeded = {tag: publisher.seed("ghcr.io", tag, image) for tag, image in images.items()}
    result = publisher.survey("--restore")
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey["mode"] == "restore"
    assert [(r["tag"], r["digest"]) for r in survey["restores"]] == [
        (C1, seeded[C1]),
        (f"{C1}.delivery", seeded[f"{C1}.delivery"]),
    ]
    refused = {w["set"]: w["text"] for w in survey["words"]}
    assert set(refused) == {
        f"{BUILDER}@{C2}",
        f"{BUILDER}@{C3}",
        f"{BUILDER}@{C8}",
        f"{NAME}:latest",
    }
    assert all(w["kind"] == "refused" for w in survey["words"])
    assert all(
        text.endswith(", outside the bounds a restore may copy: refused")
        for text in refused.values()
    )
    assert refused[f"{BUILDER}@{C2}"].startswith(
        f"{MIRROR_IMAGE}:{C2}: its platform is linux/arm64"
    )
    assert refused[f"{BUILDER}@{C8}"].startswith(
        f"{MIRROR_IMAGE}:{C8}: a descriptor names external URLs"
    )
    assert survey["records"] == []


PULL_REFUSALS: dict[str, tuple[Image, str]] = {
    C4: (
        oci_image(layer=b"c4", layer_extra={"size": -1}),
        "a descriptor's size is not a non-negative integer",
    ),
    C5: (
        oci_image(layer=b"c5", layer_extra={"URLs": ["https://example.test/layer"]}),
        'its manifest has the key "URLs", an OCI field in another case',
    ),
    C6: (
        oci_image(layer=b"c6", manifest_tail=oci_image(layer=b"c6")[0]),
        "its manifest is not one JSON object",
    ),
    C7: (
        oci_image(layer=b"c7", config_extra={"OS": "windows"}),
        'its config has the key "OS", an OCI field in another case',
    ),
    C8: (
        oci_image(layer=b"c8", manifest_extra={"layers": "x"}),
        "its manifest is not an OCI image manifest",
    ),
    C9: (
        oci_image(
            layer=b"c9",
            manifest_extra={
                "config": {
                    "mediaType": "application/vnd.example+json",
                    "digest": ANOTHER,
                    "size": 2,
                }
            },
        ),
        "its config is application/vnd.example+json",
    ),
    C0: (oci_image(layer=b"c0", config_tail=b"{}"), "its config is not one JSON object"),
    C1: (
        oci_image(layer=b"c1", manifest_transform=lambda data: b'{"layers":[],' + data[1:]),
        "its manifest is not one JSON object",
    ),
    C2: (
        oci_image(layer=b"c2", config_transform=repeated_configuration),
        "its config is not one JSON object",
    ),
    C3: (
        oci_image(layer=b"c3", config_transform=REPEATED_CONFIGS["identical scalar labels"]),
        "its config is not one JSON object",
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize(
    "tag", PULL_REFUSALS, ids=["c4", "c5", "c6", "c7", "c8", "c9", "c0", "c1", "c2", "c3"]
)
def test_a_pull_reads_its_manifest_and_config_as_one_object_with_exact_keys(
    publisher: Publisher, tag: str
) -> None:
    image, fault = PULL_REFUSALS[tag]
    publisher.seed("ghcr.io", tag, image)
    result = publisher.survey("--restore")
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    text = f"{MIRROR_IMAGE}:{tag}: {fault}, outside the bounds a restore may copy: refused"
    assert survey["words"] == [{"kind": "refused", "set": f"{BUILDER}@{tag}", "text": text}]
    assert survey["restores"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("failing", ["the copy", "the configuration's read"])
def test_survey_refuses_a_tag_whose_pull_fails_and_reads_on(
    publisher: Publisher, failing: str
) -> None:
    image = oci_image(layer=b"c1")
    publisher.seed(HARBOR, C1, image, lost=True)
    publisher.seed("ghcr.io", C1, image)
    publisher.seed(HARBOR, f"{C2}.delivery", record_image((DELIVERY, b'{"schema":1}')))
    line = f"Error copying blob sha256:{'a' * 64}: blob unknown to registry"
    publisher.skopeo_control(fail=f"copy:ghcr.io:{line}")
    if failing == "the configuration's read":
        config = json.loads(image[0])["config"]["digest"]
        (publisher.registries / "ghcr.io/lost").mkdir()
        (publisher.registries / "ghcr.io/lost" / config[7:]).write_text("")
        line = MANIFEST_FAILURE.format(
            reference=f"docker://{MIRROR_IMAGE}@{digest(image[0])}",
            tag=digest(image[0]),
            image=MIRROR_IMAGE,
            answer=f"Error reading blob {config}: blob unknown to registry",
        )
        publisher.skopeo_control(fail="")
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey["words"] == [
        {
            "kind": "refused",
            "set": f"{BUILDER}@{C1}",
            "text": f"{MIRROR_IMAGE}:{C1}: the copy tool could not pull it ({line}), outside the "
            "bounds a restore may copy: refused",
        }
    ]
    assert survey["restores"] == []
    assert [r["commit"] for r in survey["records"]] == [C2]
    assert not (publisher.work / "survey/pull" / NAME / C1).exists()


@pytest.mark.heavy
@pytest.mark.parametrize("side", ["Harbor", "the mirror"])
def test_survey_stops_when_a_registry_refuses_a_read(publisher: Publisher, side: str) -> None:
    image = oci_image(layer=b"c1")
    publisher.seed(HARBOR, C1, image)
    if side == "Harbor":
        line = "Error reading manifest: received unexpected HTTP status: 500 Internal Server Error"
        publisher.skopeo_control(fail=f"inspect:{HARBOR}:{line}")
        line = MANIFEST_FAILURE.format(
            reference=f"docker://{HARBOR_IMAGE}:{C1}", tag=C1, image=HARBOR_IMAGE, answer=line
        )
        refusal = f"Harbor refused {HARBOR_IMAGE}:{C1} ({line})"
    else:
        publisher.seed("ghcr.io", C1, image, lost=True)
        line = MANIFEST_FAILURE.format(
            reference=f"docker://{MIRROR_IMAGE}:{C1}",
            tag=C1,
            image=MIRROR_IMAGE,
            answer="manifest unknown",
        )
        refusal = f"the mirror refused {MIRROR_IMAGE}:{C1} ({line})"
    result = publisher.survey()
    assert result.returncode == 1
    assert f"{refusal}: nothing more is read this pass" in result.stderr
    assert not (publisher.work / "survey.json").exists()


RECORD_SHAPES: dict[str, tuple[Image, str]] = {
    "another artifact type": (
        record_image((DELIVERY, b"{}"), artifactType="application/vnd.example.other+json"),
        "its artifact type is application/vnd.example.other+json",
    ),
    "a config that is not the empty one": (
        record_image(
            (DELIVERY, b"{}"), config=descriptor("application/vnd.oci.image.config.v1+json", b"{}")
        ),
        "its config is not the empty descriptor",
    ),
    "three layers": (
        record_image((DELIVERY, b"{}"), (RECEIPT, b"1"), (RECEIPT, b"2")),
        "it has 3 layers",
    ),
    "a layer of another media type": (
        record_image((DELIVERY, b"{}"), ("application/octet-stream", b"other")),
        f"layer {digest(b'other')} is outside a delivery record",
    ),
    "a layer over 1048576 bytes": (
        record_image((DELIVERY, b" " * 1048577)),
        f"layer {digest(b' ' * 1048577)} is outside a delivery record",
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", RECORD_SHAPES)
def test_survey_pulls_a_record_only_of_the_records_shape(publisher: Publisher, case: str) -> None:
    record, fault = RECORD_SHAPES[case]
    lines = publisher.table_lines(max_archive_bytes=8388608)
    publisher.table.write_text("\n".join(lines) + "\n")
    image = oci_image(layer=b"c1")
    publisher.seed(HARBOR, C1, image)
    publisher.seed("ghcr.io", C1, image)
    publisher.seed(HARBOR, f"{C1}.delivery", record)
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    text = f"{HARBOR_IMAGE}:{C1}.delivery: {fault}, outside the bounds a restore may copy: refused"
    assert survey["words"] == [
        {"kind": "refused", "set": f"{BUILDER}@{C1}", "text": text, "fence": True}
    ]
    assert survey["records"] == []


@pytest.mark.heavy
def test_survey_refuses_a_pull_whose_copy_changes_its_digest(publisher: Publisher) -> None:
    image = oci_image(layer=b"c1")
    publisher.seed(HARBOR, C1, image, lost=True)
    publisher.seed("ghcr.io", C1, image)
    publisher.skopeo_control(redigest=True)
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    text = f"{MIRROR_IMAGE}:{C1}: the copy changed its digest, outside the bounds a restore may "
    assert survey["words"] == [
        {"kind": "refused", "set": f"{BUILDER}@{C1}", "text": text + "copy: refused"}
    ]
    assert survey["restores"] == []


def linked(root: Path) -> str:
    (root / "link").symlink_to(root / "work", target_is_directory=True)
    return str(root / "link")


WORK_REFUSALS: dict[str, Callable[[Path], str]] = {
    "a relative path": lambda root: "work",
    "a symlink to the work directory": linked,
    "an absent directory": lambda root: str(root / "absent"),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", WORK_REFUSALS)
def test_each_step_refuses_a_work_directory_it_cannot_use(publisher: Publisher, case: str) -> None:
    work = WORK_REFUSALS[case](publisher.root)
    credentials = {
        "survey": ("--mirror-authfile", str(publisher.authfiles["ghcr.io"])),
        "fetch": ("--github-token-file", str(publisher.token)),
        "import": ("--harbor-authfile", str(publisher.authfiles[HARBOR])),
        "mirror": ("--mirror-authfile", str(publisher.authfiles["ghcr.io"])),
    }
    for step, credential in credentials.items():
        result = publisher.run(step, "--table", str(publisher.table), "--work", work, *credential)
        assert result.returncode == 1, (step, result.stderr)
        assert (
            "--work must be an existing directory the caller owns, named by its canonical "
            "absolute path"
        ) in result.stderr
    assert not publisher.log.exists()
    assert not publisher.curl_log.exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("step", "survey"),
    [
        ("survey", "pass"),
        ("fetch", None),
        ("fetch", "restore"),
        ("import", None),
        ("import", "restore"),
        ("import", "pass"),
        ("import", "import"),
        ("mirror", None),
        ("mirror", "restore"),
        ("mirror", "pass"),
        ("mirror", "mirror"),
    ],
    ids=[
        "survey again",
        "fetch before survey",
        "fetch after a restore survey",
        "import before survey",
        "import after restore survey",
        "import before fetch",
        "import again",
        "mirror before survey",
        "mirror after restore survey",
        "mirror before fetch",
        "mirror again",
    ],
)
def test_a_step_runs_once_and_after_what_it_needs(
    publisher: Publisher, step: str, survey: str | None
) -> None:
    if survey is not None:
        (publisher.work / "survey.json").write_text(
            json.dumps({"schema": 1, "mode": survey, "words": [], "records": [], "restores": []})
        )
    if survey in {"import", "mirror"}:
        (publisher.work / f"{survey}.json").write_text("{}")
    if step == "survey":
        result = publisher.survey()
        refusal = f"survey has already run in {publisher.work}: one pass runs each step once"
    elif step == "fetch":
        result = publisher.fetch("http://127.0.0.1:9")
        refusal = (
            f"fetch needs survey.json from survey, which has not run in {publisher.work}: nothing "
            "read"
        )
    elif step == "import":
        result = publisher.import_()
        needed = "fetch" if survey == "pass" else "survey"
        refusal = (
            f"import has already run in {publisher.work}: one pass runs each step once"
            if survey == "import"
            else f"import needs {needed}.json from {needed}, which has not run in "
            f"{publisher.work}: nothing read"
        )
    else:
        result = publisher.mirror()
        needed = "fetch" if survey == "pass" else "survey"
        refusal = (
            f"mirror has already run in {publisher.work}: one pass runs each step once"
            if survey == "mirror"
            else f"mirror needs {needed}.json from {needed}, which has not run in "
            f"{publisher.work}: nothing read"
        )
    assert result.returncode == 1
    assert refusal in result.stderr
    assert not publisher.log.exists()
    assert not publisher.curl_log.exists()


# fetch: a fake GitHub before the publisher's fetch.


class GitHub:
    """GitHub's API as fetch reads it, from a dictionary of paths, a path with its exact query
    before the path alone, and the storage its artifact downloads redirect to, at another host and
    port."""

    def __init__(self, url: str, storage: str) -> None:
        self.url, self.storage = url, storage
        self.routes: dict[str, tuple[int, dict[str, str], bytes]] = {}
        self.requests: list[dict[str, Any]] = []
        self.blobs: dict[str, bytes] = {}
        self.storage_routes: dict[str, tuple[int, dict[str, str], bytes]] = {}
        self.downloads: list[dict[str, str]] = []
        self.token = "fixture-read-token"
        self.start = time.time()

    def stamp(self, age: float) -> str:
        """A GitHub time, age seconds before the test started."""
        return datetime.fromtimestamp(self.start - age, UTC).strftime("%Y-%m-%dT%H:%M:%SZ")

    def json(self, path: str, document: Any) -> None:
        self.routes[path] = (
            200,
            {"Content-Type": "application/json"},
            json.dumps(document).encode(),
        )

    def download(self, artifact: int, data: bytes, builder: str = BUILDER) -> None:
        self.routes[f"/repos/{builder}/actions/artifacts/{artifact}/zip"] = (
            302,
            {"Location": f"{self.storage}/blob/{artifact}"},
            b"",
        )
        self.blobs[str(artifact)] = data

    def paths(self) -> list[str]:
        return [request["path"] for request in self.requests]


@pytest.fixture
def fake_github() -> Iterator[GitHub]:
    """The API on one loopback server, and the storage on another, which answers 400 to a request
    that carries Authorization."""
    state: list[GitHub] = []

    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def answer(self, status: int, headers: dict[str, str], body: bytes) -> None:
            self.send_response(status)
            for name, value in headers.items():
                self.send_header(name, value)
            chunked = headers.get("Transfer-Encoding") == "chunked"
            if not chunked and "Content-Length" not in headers:
                self.send_header("Content-Length", str(len(body)))
            self.send_header("Connection", "close")
            self.close_connection = True
            self.end_headers()
            try:
                if chunked:
                    for start in range(0, len(body), 65536):
                        chunk = body[start : start + 65536]
                        self.wfile.write(f"{len(chunk):x}\r\n".encode() + chunk + b"\r\n")
                    self.wfile.write(b"0\r\n\r\n")
                else:
                    self.wfile.write(body)
            except BrokenPipeError, ConnectionResetError:
                pass

        def log_message(self, *arguments: object) -> None:
            pass

    class Api(Handler):
        def do_GET(self) -> None:
            github = state[0]
            path, _, query = self.path.partition("?")
            github.requests.append({"path": path, "query": query, "headers": dict(self.headers)})
            answer = github.routes.get(
                self.path, github.routes.get(path, (404, {}, b'{"message":"Not Found"}'))
            )
            if self.headers.get("Authorization") != f"Bearer {github.token}":
                answer = (401, {}, b'{"message":"Bad credentials"}')
            self.answer(*answer)

    class Storage(Handler):
        def do_GET(self) -> None:
            github = state[0]
            github.downloads.append(dict(self.headers))
            data = github.blobs.get(self.path.removeprefix("/blob/"))
            if "Authorization" in self.headers or data is None:
                self.answer(400 if data is not None else 404, {}, b"")
            else:
                self.answer(*github.storage_routes.get(self.path, (200, {}, data)))

    servers = [ThreadingHTTPServer(("127.0.0.1", 0), kind) for kind in (Api, Storage)]
    api, storage = (server.server_address[1] for server in servers)
    state.append(GitHub(f"http://127.0.0.1:{api}", f"http://localhost:{storage}"))
    for server in servers:
        threading.Thread(target=server.serve_forever, daemon=True).start()
    try:
        yield state[0]
    finally:
        for server in servers:
            server.shutdown()
            server.server_close()


TARGETS = {NAME: NAME}


def descriptor_of(targets: dict[str, str]) -> dict[str, Any]:
    """.keroack/images.json declaring each target, sent to its name under Harbor's project."""
    return {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {
            target: {"repository": f"{HARBOR}/{PROJECT}/{name}", "build_paths": ["Dockerfile"]}
            for target, name in targets.items()
        },
    }


DESCRIPTOR = descriptor_of(TARGETS)


class Builds:
    """The runs and artifacts GitHub lists for one builder under its row's form, for the
    targets its descriptor declares, each sent to its name."""

    def __init__(
        self,
        github: GitHub,
        directory: Path,
        form: str,
        targets: dict[str, str] = TARGETS,
        builder: str = BUILDER,
        build_workflow: str = BUILD,
    ) -> None:
        self.github, self.directory, self.form, self.targets = github, directory, form, targets
        self.builder = builder
        self.build_workflow = build_workflow
        self.descriptor: Any = descriptor_of(targets)
        self.runs: dict[str, list[dict[str, Any]]] = {build_workflow: []}
        if form == "checks":
            self.runs[CHECKS] = []
        self.artifacts: dict[int, list[tuple[dict[str, Any], bytes]]] = {}
        self.archives: dict[int, bytes] = {}
        self.roots: dict[int, str] = {}
        self.receipts: dict[int, bytes] = {}
        self.refs: list[dict[str, Any]] = []

    def declare(self, label: str, sha: str, kind: str = "commit") -> None:
        """A tag under refs/tags/, label naming it from there, on a Git object of that kind."""
        self.refs += refs((label, kind, sha))

    def run(
        self, run: int, commit: str, workflow: str, age: float, **changes: Any
    ) -> dict[str, Any]:
        stamp = self.github.stamp(age)
        listed = {
            "id": run,
            "path": workflow,
            "head_branch": "main",
            "head_sha": commit,
            "event": EVENT[self.form],
            "status": "completed",
            "conclusion": "success",
            "created_at": stamp,
            "updated_at": stamp,
            "run_started_at": stamp,
            "repository": {"full_name": self.builder},
            "head_repository": {"full_name": self.builder},
        } | changes
        self.runs[workflow].append(listed)
        return listed

    def artifact(
        self, run: int, ident: int, commit: str, name: str, data: bytes, **changes: Any
    ) -> dict[str, Any]:
        listed = {
            "id": ident,
            "name": name,
            "size_in_bytes": len(data),
            "expired": False,
            "created_at": self.runs[self.build_workflow][-1]["run_started_at"],
            "digest": digest(data),
            "workflow_run": {"id": run, "head_sha": commit},
        } | changes
        self.artifacts.setdefault(run, []).append((listed, data))
        return listed

    def build(
        self,
        run: int,
        commit: str,
        *,
        age: float = 5,
        archive: dict[str, Any] | None = None,
        artifact: dict[str, Any] | None = None,
        artifacts: bool = True,
        **changes: Any,
    ) -> dict[str, Any]:
        listed = self.run(run, commit, self.build_workflow, age, **changes)
        self.artifacts.setdefault(run, [])
        if artifacts:
            # The first target's archive is <run>0 and the receipt <run>1; further targets follow.
            for n, target in enumerate(self.targets):
                path = self.directory / f"{run}.{target}.oci.tar"
                root = oci_archive(
                    path, layer=f"{commit} {run} {target}".encode(), **(archive or {})
                )
                ident = run * 10 + (n + 1 if n else 0)
                self.artifact(
                    run, ident, commit, f"{target}.oci.tar", path.read_bytes(), **(artifact or {})
                )
                if not n:
                    self.roots[run], self.archives[run] = root, path.read_bytes()
            self.receipts[run] = json.dumps({"schema": 1, "source_commit": commit}).encode()
            self.artifact(run, run * 10 + 1, commit, "images-receipt.json", self.receipts[run])
        return listed

    def check(self, run: int, commit: str, *, age: float = 5, **changes: Any) -> dict[str, Any]:
        return self.run(run, commit, CHECKS, age, **changes)

    def qualify(self, run: int, commit: str, **build: Any) -> None:
        self.build(run, commit, **build)
        if self.form == "checks":
            self.check(run + 100, commit)

    def serve(self, *, chain: tuple[str, ...] = (C3, C2, C1)) -> None:
        github = self.github
        github.json(f"/repos/{self.builder}/branches/main", {"commit": {"sha": chain[0]}})
        parents = [*chain[1:], None]
        github.json(
            f"/repos/{self.builder}/commits",
            [
                {"sha": c, "parents": [{"sha": p}] if p else []}
                for c, p in zip(chain, parents, strict=True)
            ],
        )
        github.json(f"/repos/{self.builder}{DECLARATIONS}", self.refs)
        tagged = {r["object"]["sha"] for r in self.refs if r["object"]["type"] == "commit"}
        for workflow, listed in self.runs.items():
            path = f"/repos/{self.builder}/actions/workflows/{workflow.rsplit('/', 1)[1]}/runs"
            github.json(path, {"total_count": len(listed), "workflow_runs": listed})
            # The exact query for one commit's runs, as fetch asks it of an owed commit.
            for sha in tagged | {r["head_sha"] for r in listed}:
                own = [r for r in listed if r["head_sha"] == sha]
                github.json(
                    f"{path}?branch=main&head_sha={sha}&per_page=100",
                    {"total_count": len(own), "workflow_runs": own},
                )
        for run, artifacts in self.artifacts.items():
            listed = [a for a, _ in artifacts]
            github.json(
                f"/repos/{self.builder}/actions/runs/{run}/artifacts",
                {"total_count": len(listed), "artifacts": listed},
            )
            for a, data in artifacts:
                github.download(a["id"], data, self.builder)
        if self.descriptor is not None:
            served = self.descriptor
            body = served if isinstance(served, bytes) else json.dumps(served).encode()
            github.routes[f"/repos/{self.builder}/contents/.keroack/images.json"] = (200, {}, body)


DELIVERED = {C1: "sha256:" + "1" * 64, f"{C1}.delivery": "sha256:" + "2" * 64}
Repositories = Mapping[str, Mapping[str, str | None]]


def write_survey(
    publisher: Publisher,
    *,
    harbor: Repositories | None = None,
    mirror: Repositories | None = None,
    records: list[dict[str, str]] | None = None,
    words: tuple[tuple[str, str], ...] = (),
) -> None:
    """survey.json as a pass's survey wrote it, from each name's Harbor and mirror maps and its
    words as (kind, set); core-service's c1 delivered unless the case says otherwise."""
    sides = {
        "harbor": {NAME: DELIVERED, **(harbor or {})},
        "mirror": {NAME: DELIVERED, **(mirror or {})},
    }
    document = {
        "schema": 1,
        "mode": "pass",
        "repositories": {
            name: {side: names.get(name, {}) for side, names in sides.items()}
            for name in sorted({*sides["harbor"], *sides["mirror"]})
        },
        "restores": [],
        "records": records or [],
        "words": [{"kind": kind, "set": s, "text": f"{s} is {kind}"} for kind, s in words],
    }
    (publisher.work / "survey.json").write_text(json.dumps(document))


@pytest.fixture
def world(publisher: Publisher, fake_github: GitHub, tmp_path: Path) -> Callable[[str], Builds]:
    """A pass's world before fetch under a builder row's form: the table, survey.json, GitHub."""

    def build(
        form: str = "none",
        stale_after: int = 1800,
        targets: dict[str, str] = TARGETS,
        max_archive_bytes: int = 1048576,
    ) -> Builds:
        names = tuple(dict.fromkeys(targets.values()))
        publisher.write_table(form, stale_after, names, max_archive_bytes)
        write_survey(publisher)
        archives = tmp_path / "archives"
        archives.mkdir(exist_ok=True)
        return Builds(fake_github, archives, form, targets)

    return build


def fetched(publisher: Publisher, github: GitHub, *extra: str) -> dict[str, Any]:
    result = publisher.fetch(github.url, *extra)
    assert result.returncode == 0, result.stderr
    assert (publisher.work / "fetch.json").is_file(), result.stderr
    return publisher.document("fetch")


def blob_of(layout: Path, descriptor: dict[str, Any]) -> bytes:
    data = (layout / "blobs/sha256" / descriptor["digest"][7:]).read_bytes()
    assert digest(data) == descriptor["digest"]
    return data


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case", ["both uploads", "missing receipt", "workflow", "run", "sha", "earlier"]
)
def test_estate_publisher_binds_the_manual_job_upload_on_mains_first_parent_walk(
    publisher: Publisher, fake_github: GitHub, tmp_path: Path, case: str
) -> None:
    builder = "keroack/infra"
    workflow = ".github/workflows/job-image.yaml"
    ci = ".github/workflows/ci.yaml"
    authority = "ghcr.io"
    destination = f"{authority}/keroack/job"
    lines = publisher.table_lines(names=("job",))
    lines[0] = f"harbor https://{authority} keroack"
    lines[-1] = f"builder {builder} {workflow} none workflow_dispatch job"
    lines.append("profile job dual")
    publisher.table.write_text("\n".join(lines) + "\n")
    write_survey(publisher, harbor={"job": {}}, mirror={"job": {}})
    builds = Builds(fake_github, tmp_path, "none", {"job": "job"}, builder, workflow)
    builds.descriptor = (REPOSITORY_ROOT / ".keroack/images.json").read_bytes()
    builds.runs[ci] = []
    builds.run(202, C2, ci, 90, event="push")
    builds.run(203, C3, ci, 5, event="push")
    builds.run(204, C3, workflow, 2, head_branch="v1.0.0", event="push")
    builds.run(102, C2, workflow, 20, path=ci if case == "workflow" else workflow)
    image = dual_index()
    path = tmp_path / "job.oci.tar"
    root = oci_archive(path, rooted_image=image)
    archive = path.read_bytes()
    archive_changes: dict[str, dict[str, Any]] = {
        "run": {"workflow_run": {"id": 101, "head_sha": C2}},
        "sha": {"workflow_run": {"id": 102, "head_sha": C1}},
        "earlier": {"created_at": fake_github.stamp(60)},
    }
    builds.artifact(102, 1020, C2, "job.oci.tar", archive, **archive_changes.get(case, {}))
    receipt_document = dual_receipt(C2, "job", "job", image, archive)
    receipt_document["images"]["job"]["repository"] = destination
    receipt = json.dumps(receipt_document).encode()
    if case != "missing receipt":
        builds.artifact(102, 1021, C2, "images-receipt.json", receipt)
    builds.serve()
    document = fetched(publisher, fake_github)
    paths = fake_github.paths()
    assert f"/repos/{builder}/actions/workflows/ci.yaml/runs" not in paths
    assert [
        request["query"]
        for request in fake_github.requests
        if request["path"] == f"/repos/{builder}/contents/.keroack/images.json"
    ] == ([] if case == "workflow" else [f"ref={C2}"])
    archive_path = f"/repos/{builder}/actions/artifacts/1020/zip"
    receipt_path = f"/repos/{builder}/actions/artifacts/1021/zip"
    if case != "both uploads":
        assert document["sets"] == []
        assert archive_path not in paths
        assert receipt_path not in paths
        if case == "missing receipt":
            assert (
                f"{builder}@{C2} run 102: a declared dual image requires "
                "a same-attempt producer receipt: refused"
            ) in words(document, "refused")
        return
    assert len(document["sets"]) == 1, words(document, "refused")
    (bound,) = document["sets"]
    assert (bound["set"], bound["run"]) == (f"{builder}@{C2}", 102)
    (member,) = bound["members"]
    assert (member["target"], member["name"], member["digest"]) == ("job", "job", root)
    index, blobs = layout_image(member["layout"])
    assert (index, blobs) == image
    assert archive_path in paths
    assert receipt_path in paths
    record = Path(bound["record"]["layout"])
    (entry,) = json.loads((record / "index.json").read_text())["manifests"]
    delivery, evidence = json.loads(blob_of(record, entry))["layers"]
    delivered = json.loads(blob_of(record, delivery))
    assert delivered["qualification"]["build"] == {
        "workflow": workflow,
        "run": 102,
        "event": "workflow_dispatch",
    }
    assert delivered["images"][0]["harbor"] == f"{destination}:{C2}"
    assert delivered["images"][0]["artifact"] == {
        "id": 1020,
        "name": "job.oci.tar",
        "digest": digest(archive),
        "bytes": len(archive),
    }
    assert delivered["receipt"] == {"artifact": 1021, "digest": digest(receipt)}
    retained = blob_of(record, evidence)
    assert retained == receipt
    children = {
        "linux/" + child["platform"]["architecture"]: digest(blobs[child["digest"]])
        for child in json.loads(index)["manifests"]
    }
    assert children.keys() == {"linux/amd64", "linux/arm64"}
    assert json.loads(retained)["export"]["archives"]["job"] == {
        "digest": root,
        "sha256": digest(archive).removeprefix("sha256:"),
        "children": children,
    }


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "form"),
    [("Harbor's records over 128 KiB", "none"), ("a run's commit message over 128 KiB", "checks")],
    ids=["Harbor's records over 128 KiB", "a run's commit message over 128 KiB"],
)
def test_fetch_reads_documents_over_one_arguments_bound(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str, form: str
) -> None:
    builds = world(form)
    builds.qualify(102, C2)
    if form == "checks":
        message = {"message": "m" * 140000}
        builds.build(103, C3, head_commit=message)
        builds.check(203, C3, head_commit=message)
    else:
        builds.qualify(103, C3)
        records = {
            f"{hashlib.sha1(f'r{n}'.encode()).hexdigest()}.delivery": ANOTHER for n in range(3300)
        }
        write_survey(
            publisher, harbor={NAME: DELIVERED | records}, mirror={NAME: DELIVERED | records}
        )
    builds.serve()
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C3}"], case


@pytest.mark.heavy
@pytest.mark.parametrize("form", ["checks", "none"])
def test_fetch_binds_the_newest_qualified_commit_and_builds_its_record(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], form: str
) -> None:
    builds = world(form)
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve()
    document = fetched(publisher, fake_github)
    (bound,) = document["sets"]
    assert (bound["set"], bound["run"]) == (f"{BUILDER}@{C3}", 103)
    (member,) = bound["members"]
    layout = Path(member["layout"])
    assert (member["target"], member["name"], member["digest"]) == (NAME, NAME, builds.roots[103])
    assert layout == publisher.work / "fetch" / BUILDER / C3 / "images" / NAME
    (root,) = json.loads((layout / "index.json").read_text())["manifests"]
    assert root == {"mediaType": MANIFEST, "digest": builds.roots[103], "size": root["size"]}
    manifest = json.loads(blob_of(layout, root))
    for blob in [manifest["config"], *manifest["layers"]]:
        blob_of(layout, blob)
    record = Path(bound["record"]["layout"])
    (entry,) = json.loads((record / "index.json").read_text())["manifests"]
    assert entry["digest"] == bound["record"]["digest"]
    assert entry["artifactType"] == DELIVERY
    manifest = json.loads(blob_of(record, entry))
    assert (manifest["artifactType"], manifest["config"]) == (DELIVERY, EMPTY)
    assert [layer["mediaType"] for layer in manifest["layers"]] == [DELIVERY, RECEIPT]
    archive = builds.archives[103]
    expected = {
        "schema": 1,
        "builder": BUILDER,
        "commit": C3,
        "qualification": {
            "statement": STATEMENT,
            "build": {"workflow": BUILD, "run": 103, "event": EVENT[form]},
            "checks": {"workflow": CHECKS, "run": 203, "event": "push"}
            if form == "checks"
            else None,
        },
        "images": [
            {
                "target": NAME,
                "run": 103,
                "artifact": {
                    "id": 1030,
                    "name": f"{NAME}.oci.tar",
                    "digest": digest(archive),
                    "bytes": len(archive),
                },
                "digest": builds.roots[103],
                "harbor": f"{HARBOR_IMAGE}:{C3}",
                "mirror": f"{MIRROR_IMAGE}:{C3}",
            }
        ],
        "supersedes": [C2],
        "publisher": {
            "cluster": CLUSTER,
            "fetch_image": FETCH_IMAGE,
            "copy_image": TOOLCHAIN["skopeo"],
        },
        "receipt": {"artifact": 1031, "digest": digest(builds.receipts[103])},
    }
    delivery = blob_of(record, manifest["layers"][0])
    assert json.loads(delivery) == expected
    assert delivery == json.dumps(expected, sort_keys=True, separators=(",", ":")).encode()
    assert blob_of(record, manifest["layers"][1]) == builds.receipts[103]
    assert document["words"] == []
    assert all(
        r["headers"].get("Authorization") == f"Bearer {fake_github.token}"
        for r in fake_github.requests
    )
    assert any(CHECKS.rsplit("/", 1)[1] in path for path in fake_github.paths()) is (
        form == "checks"
    )
    assert [path.name for path in (publisher.work / "fetch").iterdir()] == ["keroack"]
    assert [r["query"] for r in fake_github.requests if r["path"] == DESCRIPTOR_PATH] == [
        f"ref={C3}"
    ]


@pytest.mark.heavy
def test_fetch_binds_nothing_already_delivered(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds]
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve()
    delivered = {C3: "sha256:" + "3" * 64, f"{C3}.delivery": "sha256:" + "4" * 64}
    write_survey(publisher, harbor={NAME: delivered}, mirror={NAME: delivered})
    document = fetched(publisher, fake_github)
    assert document["sets"] == []
    assert not [path for path in fake_github.paths() if "/artifacts" in path]


ARCHIVE_REFUSALS: dict[str, tuple[dict[str, Any], str]] = {
    **{
        case: ({"archive": {"config_transform": change}}, "(the config is not one JSON object)")
        for case, change in REPEATED_CONFIGS.items()
    },
    "a repeated manifest key": (
        {"archive": {"manifest_transform": lambda data: b'{"layers":[],' + data[1:]}},
        "(the manifest is not one JSON object)",
    ),
    "repeated annotation keys": (
        {
            "archive": {
                "manifest_transform": lambda data: (
                    data[:-1] + b',"annotations":{"repeat":"x","repeat":"x"}}'
                )
            }
        },
        "(the manifest is not one JSON object)",
    ),
    "a repeated index key": (
        {"archive": {"index_transform": lambda data: b'{"manifests":[],' + data[1:]}},
        "(index.json is not one JSON object)",
    ),
    "nested containers and a rewritten number": (
        {"archive": {"config_transform": complex_configuration}},
        "",
    ),
    "bytes not the digest": (
        {"artifact": {"digest": digest(b"other")}},
        f"its bytes hash to {{archive}} and GitHub records {digest(b'other')}: refused",
    ),
    "a null digest": (
        {"artifact": {"digest": None}},
        "its bytes hash to {archive} and GitHub records none: refused",
    ),
    "over the bound": (
        {"artifact": {"size_in_bytes": 1048577}},
        f"{NAME}.oci.tar: 1048577 bytes, over the 1048576 a delivery may carry: refused",
    ),
    "a symlink entry": (
        {"archive": {"link": True}},
        f"(entry blobs/sha256/{'e' * 64} is a link or a device)",
    ),
    "an arm64 config": (
        {"archive": {"platform": ("linux", "arm64")}},
        "(its platform is linux/arm64)",
    ),
    "a missing blob": ({"archive": {"drop_blob": True}}, " is missing)"),
    "two manifests": ({"archive": {"two_manifests": True}}, "(index.json lists 2 manifests)"),
    "the organization's source label": (
        {"archive": {"source_label": "https://github.com/keroack/core"}},
        "its configuration links it to https://github.com/keroack/core, a repository of keroack: "
        "refused",
    ),
    "another owner's source label": (
        {"archive": {"source_label": "https://github.com/other/core"}},
        "",
    ),
    "a tar it cannot list": ({"archive": {"unreadable": True}}, "(it is not a readable tar)"),
    "a gzip named .oci.tar": ({"archive": {"compressed": True}}, "(it is not a readable tar)"),
    "a gzip with ustar at the checked offset": (
        {"archive": {"crafted_compressed": True}},
        "(it is not a readable tar)",
    ),
    "a group name that spoofs the size column": (
        {"archive": {"stray": ("blobs/sha256/" + "d" * 64, "g 5")}},
        "(entry  is not part of an OCI layout)",
    ),
    "a date column out of range": (
        {"archive": {"stray": ("x blobs/sha256/" + "d" * 64, "")}},
        f"(entry blobs/sha256/{'d' * 64} is not part of an OCI layout)",
    ),
    "a manifest without its media type": (
        {"archive": {"manifest_extra": {"mediaType": None}}},
        "(the manifest is not an OCI image manifest)",
    ),
    "entries over the archive's bytes": (
        {"archive": {"sparse": 1073741824}},
        "(its entries list … bytes, more than the archive's …)",
    ),
    "an index of two JSON documents": (
        {"archive": {"index": b'{"schemaVersion":2,"manifests":[]}' * 2}},
        "(index.json is not one JSON object)",
    ),
    "an index listing no manifest": (
        {"archive": {"index": b'{"schemaVersion":2,"manifests":[]}'}},
        "(index.json lists 0 manifests)",
    ),
    "an index entry with urls": (
        {"archive": {"index_extra": {"urls": ["https://example.test/m"]}}},
        "(… names external URLs)",
    ),
    "an index entry for arm64": (
        {"archive": {"index_extra": {"platform": {"os": "linux", "architecture": "arm64"}}}},
        "(its platform is linux/arm64)",
    ),
    "an entry outside the layout": (
        {"archive": {"members": {"other.txt": b"x"}}},
        "(entry other.txt is not part of an OCI layout)",
    ),
    "a sparse entry of 17 digits": (
        {"archive": {"sparse": 10**16}},
        f"(entry blobs/sha256/{'d' * 64} is not part of an OCI layout)",
    ),
    "an index whose manifest is a string": (
        {"archive": {"index": b'{"schemaVersion":2,"manifests":["x"]}'}},
        "(the manifest is not an OCI image manifest)",
    ),
    "a manifest of two JSON documents": (
        # The manifest's bytes twice: Builds writes the layer f"{commit} {run} {target}".
        {"archive": {"manifest_tail": oci_image(layer=f"{C3} 103 {NAME}".encode())[0]}},
        "(the manifest is not one JSON object)",
    ),
    "a layer key URLs": (
        {"archive": {"layer_extra": {"URLs": ["https://example.test/layer"]}}},
        '(the manifest has the key "URLs", an OCI field in another case)',
    ),
    "a layer key url\u017f": (
        {"archive": {"layer_extra": {"url\u017f": ["https://example.test/layer"]}}},
        '(the manifest has the key "url\u017f", an OCI field in another case)',
    ),
    "a Layers key after layers": (
        {"archive": {"manifest_extra": {"Layers": []}}},
        '(the manifest has the key "Layers", an OCI field in another case)',
    ),
    "a config labels key naming the organization": (
        {
            "archive": {
                "config_extra": {
                    "labels": {"org.opencontainers.image.source": "https://github.com/keroack/core"}
                }
            }
        },
        '(the config has the key "labels", an OCI field in another case)',
    ),
    "a config of two JSON documents": (
        {"archive": {"config_tail": b"{}"}},
        "(the config is not one JSON object)",
    ),
    "an index entry of size -1": (
        {
            "archive": {
                "index": json.dumps(
                    {
                        "schemaVersion": 2,
                        "manifests": [{"mediaType": MANIFEST, "digest": ANOTHER, "size": -1}],
                    }
                ).encode()
            }
        },
        "(the manifest is not an OCI image manifest)",
    ),
    "a layer descriptor of size -1": (
        {"archive": {"layer_extra": {"size": -1}}},
        "(the manifest is not an OCI image manifest)",
    ),
    "a config that is a string": (
        {"archive": {"manifest_extra": {"config": "x"}}},
        "(the manifest is not an OCI image manifest)",
    ),
    "a bzip2 layer": (
        {"archive": {"layer_extra": {"mediaType": "application/vnd.oci.image.layer.v1.tar+bzip2"}}},
        "(layer … has the media type application/vnd.oci.image.layer.v1.tar+bzip2)",
    ),
    "a layer with urls": (
        {"archive": {"layer_extra": {"urls": ["https://example.test/layer"]}}},
        "(… names external URLs)",
    ),
    "a layer descriptor of size 999": (
        {"archive": {"layer_extra": {"size": 999}}},
        "(blob … has … bytes, not 999)",
    ),
    "a layer blob of other bytes": (
        {"archive": {"corrupt_layer": True}},
        "(blob … does not hash to its digest)",
    ),
    "a manifest over 4194304 bytes": (
        {
            "archive": {"manifest_extra": {"annotations": {"pad": "x" * 4194304}}},
            "max_archive_bytes": 8388608,
        },
        "(the manifest is not an OCI image manifest)",
    ),
    "the organization's source as a manifest annotation": (
        {
            "archive": {
                "manifest_extra": {
                    "annotations": {
                        "org.opencontainers.image.source": "https://github.com/keroack/core"
                    }
                }
            }
        },
        "its configuration links it to https://github.com/keroack/core, a repository of keroack: "
        "refused",
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", ARCHIVE_REFUSALS)
def test_fetch_refuses_an_archive_github_does_not_vouch_for(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    change, refusal = ARCHIVE_REFUSALS[case]
    builds = world(max_archive_bytes=change.get("max_archive_bytes", 1048576))
    builds.qualify(102, C2)
    builds.qualify(103, C3, **{k: v for k, v in change.items() if k != "max_archive_bytes"})
    if case == "a gzip with ustar at the checked offset":
        compressed_bytes = builds.archives[103]
        assert compressed_bytes[:2] == b"\x1f\x8b"
        assert compressed_bytes[257:262] == b"ustar"
        plain = gzip.decompress(compressed_bytes)
        with tarfile.open(fileobj=BytesIO(plain), mode="r:") as archive:
            assert sum(entry.size for entry in archive) <= len(compressed_bytes)
            index_file = archive.extractfile("index.json")
            assert index_file is not None
            assert json.load(index_file)["manifests"][0]["digest"] == builds.roots[103]
    builds.serve()
    document = fetched(publisher, fake_github)
    if not refusal:
        assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C3}"]
        assert document["words"] == []
        return
    assert document["sets"] == []
    (word,) = document["words"]
    assert (word["kind"], word["set"]) == ("refused", f"{BUILDER}@{C3}")
    assert word["text"].startswith(f"{BUILDER}@{C3} ")
    # An ellipsis stands for words the case does not fix; the rest is said in order.
    fragments = refusal.format(archive=digest(builds.archives[103])).split("…")
    assert re.search(".*".join(map(re.escape, fragments)), word["text"]), word["text"]
    if case == "over the bound":
        assert f"/repos/{BUILDER}/actions/artifacts/1030/zip" not in fake_github.paths()
    assert not (publisher.work / "fetch" / BUILDER / C3).exists()


def unbound(field: str, value: str, expected: str, run: int = 103) -> str:
    return (
        f"{BUILDER} run {run}: its {field} is {value} where the table admits {expected}: not bound"
    )


LISTING_CASES: dict[str, tuple[str, Callable[[Builds], object], str]] = {
    "a path that differs": (
        "none",
        lambda b: b.build(103, C3, path=".github/workflows/other.yaml"),
        unbound("path", ".github/workflows/other.yaml", BUILD),
    ),
    "a pull_request event": (
        "none",
        lambda b: b.build(103, C3, event="pull_request"),
        unbound("event", "pull_request", "workflow_dispatch"),
    ),
    "a checks run by schedule": (
        "checks",
        lambda b: (b.build(103, C3), b.check(203, C3, event="schedule")),
        unbound("event", "schedule", "push,workflow_dispatch", 203),
    ),
    "a fork's head repository": (
        "none",
        lambda b: b.build(103, C3, head_repository={"full_name": "fork/core"}),
        unbound("head_repository.full_name", "fork/core", BUILDER),
    ),
    "an archive of an earlier attempt": (
        "none",
        lambda b: b.build(103, C3, artifact={"created_at": b.github.stamp(600)}),
        f"{BUILDER}@{C3} run 103: .keroack/images.json declares {NAME} and the run holds no "
        f"artifact for {NAME}: "
        "a partial set, nothing imported",
    ),
    "two artifacts of one name": (
        "none",
        lambda b: (b.build(103, C3), b.artifact(103, 1039, C3, f"{NAME}.oci.tar", b.archives[103])),
        f"{BUILDER}@{C3} run 103: GitHub lists 2 artifacts named {NAME}.oci.tar for its latest "
        "attempt: refused",
    ),
    "an expired archive": (
        "none",
        lambda b: b.build(103, C3, artifact={"expired": True}),
        f"{BUILDER}@{C3} run 103: artifact {NAME}.oci.tar has expired: a full re-run of run 103 "
        f"of {BUILD}, where GitHub still allows one, builds it again",
    ),
    "two expired runs": (
        "none",
        lambda b: (
            b.build(103, C3, artifact={"expired": True}),
            b.build(104, C3, artifact={"expired": True}),
            b.build(105, C3, artifacts=False),
        ),
        f"{BUILDER}@{C3} run 103: artifact {NAME}.oci.tar has expired: a full re-run of run 104 "
        f"of {BUILD}, where GitHub still allows one, builds it again",
    ),
    "a re-run after expiry": (
        "none",
        lambda b: (
            b.build(103, C3),
            b.artifact(
                103,
                1029,
                C3,
                f"{NAME}.oci.tar",
                b.archives[102],
                expired=True,
                created_at=b.github.stamp(600),
            ),
        ),
        "",
    ),
    "two successful runs": ("none", lambda b: (b.build(103, C3), b.build(104, C3)), ""),
    "another branch": (
        "none",
        lambda b: b.build(103, C3, head_branch="release"),
        unbound("head_branch", "release", "main"),
    ),
    "another repository": (
        "none",
        lambda b: b.build(103, C3, repository={"full_name": "other/core"}),
        unbound("repository.full_name", "other/core", BUILDER),
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", LISTING_CASES)
def test_fetch_binds_a_run_by_githubs_listing_and_its_latest_attempt(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    form, change, refusal = LISTING_CASES[case]
    builds = world(form)
    builds.qualify(102, C2)
    change(builds)
    builds.serve()
    document = fetched(publisher, fake_github)
    if not refusal:
        (bound,) = document["sets"]
        assert (bound["set"], bound["run"]) == (f"{BUILDER}@{C3}", 103)
        assert bound["members"][0]["digest"] == builds.roots[103]
        return
    assert words(document, "refused") == [refusal]
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C2}"]


QUALIFICATION_CASES: dict[str, tuple[str, Callable[[Builds], object], str | None, list[str]]] = {
    "a build before and no checks run": (
        "checks",
        lambda b: b.build(103, C3, age=120),
        C2,
        [f"stale {BUILDER}: main is at {C3} and {CHECKS} did not succeed for it"],
    ),
    "a build before and a failed checks run": (
        "checks",
        lambda b: (b.build(103, C3, age=120), b.check(203, C3, age=120, conclusion="failure")),
        C2,
        [f"stale {BUILDER}: main is at {C3} and {CHECKS} did not succeed for it"],
    ),
    "a build before without artifacts": (
        "checks",
        lambda b: b.build(103, C3, age=120, artifacts=False),
        C2,
        [
            f"refused {BUILDER}@{C3} run 103: .keroack/images.json declares {NAME} and the run "
            "holds no artifact for "
            f"{NAME}: a partial set, nothing imported",
            f"stale {BUILDER}: main is at {C3} and no run of {BUILD} succeeded for it",
        ],
    ),
    "a failed build and a successful checks run before": (
        "checks",
        lambda b: (b.build(103, C3, age=120, conclusion="failure"), b.check(203, C3, age=120)),
        C2,
        [f"stale {BUILDER}: main is at {C3} and no run of {BUILD} succeeded for it"],
    ),
    "no run of either workflow": ("checks", lambda b: None, C2, []),
    # Now is the test's start and later: a time a second old is already stale after one second.
    "a build now and no checks run": ("checks", lambda b: b.build(103, C3, age=-30), C2, []),
    "no run and the previous build before": ("none", lambda b: None, C2, ["S3 {c2}"]),
    "a qualified build before": ("none", lambda b: b.build(103, C3, age=120), C3, ["S3 {c3}"]),
    "a qualified build held, the previous build before": (
        "none",
        lambda b: b.build(103, C3, age=120),
        C2,
        [],
    ),
    "a qualified build held at its binding": (
        "none",
        lambda b: b.build(103, C3, age=120),
        None,
        ["F14 {c3}"],
    ),
    "a refused newer build, the previous build before": (
        "none",
        lambda b: b.build(103, C3, artifacts=False),
        C2,
        [
            f"refused {BUILDER}@{C3} run 103: .keroack/images.json declares {NAME} and the run "
            f"holds no artifact for {NAME}: a partial set, nothing imported"
        ],
    ),
    "a qualified build now": ("none", lambda b: b.build(103, C3, age=-30), C3, []),
}
QUALIFICATION_SURVEYS: dict[str, dict[str, Any]] = {
    "a qualified build held, the previous build before": {"words": (("held", f"{BUILDER}@{C3}"),)},
    "a qualified build held at its binding": {"harbor": {NAME: DELIVERED | {C3: ANOTHER}}},
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", QUALIFICATION_CASES)
def test_fetch_qualifies_a_commit_by_the_runs_its_row_names(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    form, change, candidate, said = QUALIFICATION_CASES[case]
    builds = world(form, stale_after=1)
    builds.build(102, C2, age=120)
    if form == "checks":
        builds.check(202, C2)
    change(builds)
    builds.serve()
    write_survey(publisher, **QUALIFICATION_SURVEYS.get(case, {}))
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{c}" for c in [candidate] if c]
    run = {C2: builds.runs[BUILD][0], C3: builds.runs[BUILD][-1]}
    known = {
        f"S3 {{{name}}}": f"stale {BUILDER}: {commit} (run {run[commit]['id']}) is the newest "
        f"success of {BUILD} on main and is undelivered since {run[commit]['updated_at']}"
        for name, commit in (("c2", C2), ("c3", C3))
    }
    known["F14 {c3}"] = (
        f"held {HARBOR_IMAGE}:{C3} is {ANOTHER} in Harbor and run 103 built "
        f"{builds.roots.get(103)}, and no delivery record at both registries names {ANOTHER}: "
        "held, nothing written; an operator decides which digest stands and deletes the tag where "
        "it does not"
    )
    assert [f"{w['kind']} {w['text']}" for w in document["words"]] == [
        known.get(w, w) for w in said
    ]
    assert not [w for w in document["words"] if " run " in w["text"] and "not bound" in w["text"]]


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("descriptor", "refusal"),
    [
        (
            {
                **DESCRIPTOR,
                "images": {
                    NAME: {"repository": f"registry.example.test/core/{NAME}", "build_paths": ["x"]}
                },
            },
            f"target {NAME}: its descriptor sends it to registry.example.test/core/{NAME}, "
            f"outside {HARBOR}/{PROJECT}/: refused",
        ),
        (
            {
                **DESCRIPTOR,
                "images": {NAME: {"repository": f"{HARBOR}/{PROJECT}/other", "build_paths": ["x"]}},
            },
            f"target {NAME}: its descriptor sends it to {HARBOR}/{PROJECT}/other, a name the "
            f"table does not give {BUILDER}: refused",
        ),
        (
            None,
            ": .keroack/images.json at this commit is absent or invalid (GitHub answered 404): "
            "refused",
        ),
        (
            json.dumps(DESCRIPTOR).encode() * 2,
            ": .keroack/images.json at this commit is absent or invalid (it is not one JSON "
            "object): refused",
        ),
        (
            descriptor_of({"api": NAME, "worker": NAME}),
            f"target worker: its descriptor sends it to {HARBOR_IMAGE}, where it also sends target "
            "api: refused",
        ),
        (
            descriptor_of({"../record": NAME}),
            ": .keroack/images.json at this commit is absent or invalid "
            "(descriptor.jq refuses it): refused",
        ),
        (
            b'{"schema":2,' + json.dumps(DESCRIPTOR).encode()[1:],
            ": .keroack/images.json at this commit is absent or invalid "
            "(it is not one JSON object): refused",
        ),
    ],
    ids=[
        "F6",
        "F7",
        "F13",
        "two JSON objects",
        "two targets to one name",
        "a target named ../record",
        "a repeated descriptor key",
    ],
)
def test_fetch_keeps_each_builder_inside_its_names(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    descriptor: Any,
    refusal: str,
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.descriptor = descriptor
    builds.serve()
    document = fetched(publisher, fake_github)
    assert document["sets"] == []
    assert words(document, "refused") == [
        f"{BUILDER}@{c}{'' if refusal[0] == ':' else ' '}{refusal}" for c in (C3, C2)
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("target", ["record", "download"])
def test_fetch_keeps_each_member_layout_apart_from_the_record(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], target: str
) -> None:
    builds = world(targets={target: NAME})
    builds.qualify(103, C3)
    builds.serve()
    sets = fetched(publisher, fake_github)["sets"]
    commit = publisher.work / "fetch" / BUILDER / C3
    assert [[m["layout"] for m in s["members"]] for s in sets] == [
        [str(commit / "images" / target)]
    ]
    member = json.loads((commit / "images" / target / "index.json").read_text())
    assert [m["digest"] for m in member["manifests"]] == [builds.roots[103]]
    assert sets[0]["record"]["layout"] == str(commit / "record")
    record = json.loads((commit / "record/index.json").read_text())
    assert [m["digest"] for m in record["manifests"]] == [sets[0]["record"]["digest"]]


@pytest.mark.heavy
@pytest.mark.parametrize("same", [False, True], ids=["another digest", "the same digest"])
def test_fetch_holds_a_harbor_tag_its_binding_does_not_match(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], same: bool
) -> None:
    builds = world()
    builds.qualify(103, C3)
    builds.serve()
    served = builds.roots[103] if same else "sha256:" + "9" * 64
    write_survey(publisher, harbor={NAME: DELIVERED | {C3: served}})
    document = fetched(publisher, fake_github)
    if same:
        assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C3}"]
        assert document["words"] == []
        return
    assert document["sets"] == []
    assert document["words"] == [
        {
            "kind": "held",
            "set": f"{BUILDER}@{C3}",
            "text": f"{HARBOR_IMAGE}:{C3} is {served} in Harbor and run 103 built "
            f"{builds.roots[103]}, and no delivery record at both registries names {served}: "
            "held, nothing written; an operator decides which digest "
            "stands and deletes the tag where it does not",
        }
    ]
    assert not (publisher.work / "fetch" / BUILDER / C3).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case",
    [
        "Harbor no longer serves it",
        "expired",
        "Harbor no longer lists it",
        "Harbor lists another record",
    ],
)
def test_fetch_stops_at_a_commit_the_mirror_lists(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3, artifact={"expired": case == "expired"})
    builds.serve()
    mirror = {C3: "sha256:" + "3" * 64, f"{C3}.delivery": "sha256:" + "4" * 64}
    harbor: Mapping[str, str | None] = {C3: None, f"{C3}.delivery": None}
    held: tuple[tuple[str, str], ...] = ()
    if case == "Harbor no longer lists it":
        harbor = DELIVERED
        held = (("held", f"{BUILDER}@{C3}"),)
    elif case == "Harbor lists another record":
        harbor = {C3: mirror[C3], f"{C3}.delivery": ANOTHER}
        held = (("held", f"{BUILDER}@{C3}"),)
    write_survey(publisher, harbor={NAME: harbor}, mirror={NAME: mirror}, words=held)
    document = fetched(publisher, fake_github)
    assert (document["sets"], document["words"]) == ([], [])
    assert not [path for path in fake_github.paths() if "/artifacts" in path]


Layers = list[tuple[str, bytes]]


def compact(document: Any) -> str:
    return json.dumps(document, sort_keys=True, separators=(",", ":"))


def candidate_record(publisher: Publisher, github: GitHub) -> Layers:
    """A pending record begins as the record a first fetch builds for c3, its candidate: its layers.
    The work directory and GitHub's requests are then left as a new pass finds them."""
    record = fetched(publisher, github)["sets"][0]["record"]
    layout = Path(record["layout"])
    manifest = json.loads(blob_of(layout, record))
    layers = [(layer["mediaType"], blob_of(layout, layer)) for layer in manifest["layers"]]
    for path in publisher.work.iterdir():
        if path.is_file():
            path.unlink()
    github.requests.clear()
    return layers


def edited(layers: Layers, change: Callable[[dict[str, Any]], object]) -> Layers:
    """The layers, with the delivery document changed."""
    document = json.loads(layers[0][1])
    change(document)
    return [(DELIVERY, compact(document).encode()), *layers[1:]]


def pulled(tmp_path: Path, name: str, layers: Layers) -> dict[str, str]:
    """c3's record as survey pulled it from Harbor under a name: its records[] entry."""
    layout = tmp_path / "pulled" / name
    image = record_image(*layers)
    return {
        "name": name,
        "commit": C3,
        "digest": write_layout(layout, image),
        "layout": str(layout),
    }


def f15(name: str, recorded: str, bound: str) -> str:
    return (
        f"{HARBOR}/{PROJECT}/{name}:{C3}.delivery in Harbor binds {recorded} and run 103 binds "
        f"{bound}: held, nothing written; an operator decides whether the record stands"
    )


def f16(commit: str, why: str) -> str:
    return (
        f"{BUILDER}@{commit}: Harbor holds a delivery record the mirror lacks, and no run binds it "
        f"again ({why}): held, nothing written; an operator decides whether it stands"
    )


@pytest.mark.heavy
@pytest.mark.parametrize("held", [False, True], ids=["binds", "held"])
def test_fetch_ends_its_search_at_a_pending_set_that_binds(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    tmp_path: Path,
    held: bool,
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve()
    layers = candidate_record(publisher, fake_github)
    if held:
        layers = edited(layers, lambda d: d["images"][0].update(digest=ANOTHER))
    record = pulled(tmp_path, NAME, layers)
    write_survey(
        publisher, harbor={NAME: DELIVERED | {f"{C3}.delivery": record["digest"]}}, records=[record]
    )
    document = fetched(publisher, fake_github)
    if held:
        (word,) = document["words"]
        assert (word["kind"], word["set"]) == ("held", f"{BUILDER}@{C3}")
        assert word["text"].startswith(f"{HARBOR_IMAGE}:{C3}.delivery in Harbor binds ")
        assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C2}"]
        return
    assert [(s["set"], s["record"]) for s in document["sets"]] == [
        (f"{BUILDER}@{C3}", {"digest": record["digest"], "layout": record["layout"]})
    ]
    assert f"/repos/{BUILDER}/actions/runs/102/artifacts" not in fake_github.paths()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case",
    ["a name mirrored and a name pending", "two pulled records", "a name mirrored and a name held"],
)
def test_fetch_reads_a_set_with_two_names_by_every_name(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    tmp_path: Path,
    case: str,
) -> None:
    builds = world(targets={NAME: NAME, WORKER: WORKER})
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve()
    layers = candidate_record(publisher, fake_github)
    bound = json.loads(layers[0][1])
    service = pulled(tmp_path, NAME, layers)
    if case == "two pulled records":
        layers = edited(layers, lambda d: d["publisher"].update(cluster="d" * 40))
    elif case == "a name mirrored and a name held":
        layers = edited(layers, lambda d: d["qualification"]["build"].update(run=999))
    worker = pulled(tmp_path, WORKER, layers)
    tag = f"{C3}.delivery"
    harbor = {NAME: DELIVERED | {tag: service["digest"]}, WORKER: {tag: worker["digest"]}}
    if case == "two pulled records":
        write_survey(publisher, harbor=harbor, records=[service, worker])
    else:
        write_survey(publisher, harbor=harbor, mirror={NAME: harbor[NAME]}, records=[worker])
    document = fetched(publisher, fake_github)
    if case == "a name mirrored and a name pending":
        assert [(s["set"], s["record"]) for s in document["sets"]] == [
            (f"{BUILDER}@{C3}", {"digest": worker["digest"], "layout": worker["layout"]})
        ]
    elif case == "a name mirrored and a name held":
        recorded = json.loads(layers[0][1])
        assert words(document) == [
            f15(
                WORKER,
                compact({"qualification": recorded["qualification"]}),
                compact({"qualification": bound["qualification"]}),
            )
        ]
        assert document["sets"] == []
    else:
        assert words(document) == [
            f15(WORKER, f"the record {worker['digest']}", f"the record {service['digest']}")
        ]
        # Held at its binding, c3 is passed over and c2 is the candidate.
        assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C2}"]


@pytest.mark.heavy
def test_fetch_holds_a_pending_record_under_a_name_its_set_does_not_write(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], tmp_path: Path
) -> None:
    builds = world()
    publisher.write_table(names=(NAME, WORKER))
    builds.qualify(103, C3)
    builds.serve()
    layers = candidate_record(publisher, fake_github)
    records = [pulled(tmp_path, name, layers) for name in (NAME, WORKER)]
    write_survey(
        publisher,
        harbor={r["name"]: {f"{C3}.delivery": r["digest"]} for r in records},
        records=records,
    )
    document = fetched(publisher, fake_github)
    assert words(document) == [f15(WORKER, f"a record under {WORKER}", f"the names {NAME}")]
    assert document["sets"] == []


PENDING_CASES: dict[str, tuple[Callable[[Layers], Layers], str | None]] = {
    "matching": (lambda layers: layers, None),
    "another publisher": (
        lambda layers: edited(layers, lambda d: d["publisher"].update(cluster="d" * 40)),
        None,
    ),
    "another supersedes": (
        lambda layers: edited(layers, lambda d: d.update(supersedes=[C2])),
        None,
    ),
    "another digest": (
        lambda layers: edited(layers, lambda d: d["images"][0].update(digest=ANOTHER)),
        "images",
    ),
    "another qualification": (
        lambda layers: edited(layers, lambda d: d["qualification"]["build"].update(run=999)),
        "qualification",
    ),
    "a qualification over 128 KiB": (
        lambda layers: edited(layers, lambda d: d["qualification"].update(statement="s" * 140000)),
        "qualification",
    ),
    "another receipt": (
        lambda layers: edited(layers, lambda d: d["receipt"].update(artifact=999)),
        "receipt",
    ),
    "a duplicate key": (
        lambda layers: [
            (DELIVERY, b'{"commit":"' + C2.encode() + b'",' + layers[0][1][1:]),
            *layers[1:],
        ],
        "an unreadable record",
    ),
    "another spelling": (
        lambda layers: [
            (DELIVERY, json.dumps(json.loads(layers[0][1]), sort_keys=True).encode()),
            *layers[1:],
        ],
        "an unreadable record",
    ),
    "schema written 1.0": (
        lambda layers: [
            (DELIVERY, layers[0][1].replace(b'"schema":1', b'"schema":1.0')),
            *layers[1:],
        ],
        "an unreadable record",
    ),
    "a third layer": (lambda layers: [*layers, (RECEIPT, b"third")], "an unreadable record"),
    "two delivery layers": (
        lambda layers: [layers[0], edited(layers, lambda d: d.update(commit=C2))[0]],
        "an unreadable record",
    ),
    "a receipt layer of other bytes": (
        lambda layers: [layers[0], (RECEIPT, b"other bytes")],
        "an unreadable record",
    ),
    "expired": (
        lambda layers: layers,
        f"{BUILDER}@{C3} run 103: artifact {NAME}.oci.tar has expired: a full re-run of run 103 of "
        f"{BUILD}, where GitHub still allows one, builds it again",
    ),
    "no bound run": (lambda layers: layers, f"no bound run of {BUILD}"),
    "no bound checks run": (lambda layers: layers, f"no bound run of {CHECKS}"),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", PENDING_CASES)
def test_fetch_accepts_a_pending_record_only_when_its_binding_holds(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    tmp_path: Path,
    case: str,
) -> None:
    change, held = PENDING_CASES[case]
    builds = world("checks" if case == "no bound checks run" else "none")
    builds.qualify(103, C3)
    builds.serve()
    layers = candidate_record(publisher, fake_github)
    record = pulled(tmp_path, NAME, change(layers))
    if case == "expired":
        builds.artifacts[103][0][0]["expired"] = True
    if case.startswith("no bound"):
        builds.runs[BUILD if case == "no bound run" else CHECKS].clear()
    builds.serve()
    harbor = DELIVERED | {C3: builds.roots[103], f"{C3}.delivery": record["digest"]}
    write_survey(publisher, harbor={NAME: harbor}, records=[record])
    receipt_read = publisher.root / "receipt-read"
    if case in {"matching", "a duplicate key"}:
        real_jq = shutil.which("jq")
        assert real_jq is not None
        make_executable(
            publisher.root / "bin/jq",
            f"""#!/usr/bin/env python3
import os
import sys
from pathlib import Path

args = sys.argv[1:]
if any(a == "--slurpfile" and args[i + 1] == "delivery" for i, a in enumerate(args[:-1])):
    Path({str(receipt_read)!r}).touch()
os.execv({real_jq!r}, [{real_jq!r}, *args])
""",
        )
    document = fetched(publisher, fake_github)
    if case in {"matching", "a duplicate key"}:
        assert receipt_read.exists() is (case == "matching")
    if held is None:
        (bound,) = document["sets"]
        assert bound["record"] == {"digest": record["digest"], "layout": record["layout"]}
        assert bound["members"][0]["digest"] == builds.roots[103]
        assert document["words"] == []
        assert not (publisher.work / "fetch" / BUILDER / C3 / "record").exists()
        return
    assert document["sets"] == []
    recorded, bound = json.loads(change(layers)[0][1]), json.loads(layers[0][1])
    if held in bound:
        text = f15(NAME, compact({held: recorded[held]}), compact({held: bound[held]}))
    elif held == "an unreadable record":
        trusted = ("supersedes", "publisher")
        text = f15(NAME, held, compact({k: v for k, v in bound.items() if k not in trusted}))
    else:
        text = f16(C3, held)
    assert document["words"] == [{"kind": "held", "set": f"{BUILDER}@{C3}", "text": text}]


@pytest.mark.heavy
@pytest.mark.parametrize("names", [(NAME,), (NAME, WORKER)], ids=["one name", "c0 under two names"])
def test_fetch_names_a_pending_record_its_walk_does_not_reach(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    tmp_path: Path,
    names: tuple[str, ...],
) -> None:
    builds = world(targets={name: name for name in names})
    builds.qualify(103, C3)
    builds.serve(chain=(C3, C2, C1, C0))
    never_read = str(tmp_path / "never-read")
    pending = [*((name, C0) for name in names), (NAME, C9)]
    records = [
        {"name": n, "commit": c, "digest": ANOTHER, "layout": never_read} for n, c in pending
    ]
    write_survey(publisher, records=records)
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C3}"]
    assert [(w["kind"], w["set"], w["text"]) for w in document["words"]] == [
        ("held", f"{BUILDER}@{C0}", f16(C0, "an older set")),
        ("held", f"{BUILDER}@{C9}", f16(C9, "outside the commits of main this pass reads")),
    ]


@pytest.mark.heavy
def test_fetch_never_binds_a_commit_whose_record_the_survey_refused(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds]
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve()
    write_survey(
        publisher,
        harbor={NAME: DELIVERED | {f"{C3}.delivery": ANOTHER}},
        words=(("refused", f"{BUILDER}@{C3}"),),
    )
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C2}"]


LIMITED = {"x-ratelimit-remaining": "0"}
ARTIFACTS_103 = f"/repos/{BUILDER}/actions/runs/103/artifacts"
DESCRIPTOR_PATH = f"/repos/{BUILDER}/contents/.keroack/images.json"
RUNS = f"/repos/{BUILDER}/actions/workflows/build-image.yaml/runs"


# Each case: what GitHub answers wrongly, and the F9 that stops the pass.
GITHUB_STOPS: dict[str, tuple[Callable[[GitHub], object], str]] = {
    "an artifact list counting fewer than it lists": (
        lambda github: github.json(
            ARTIFACTS_103, json.loads(github.routes[ARTIFACTS_103][2]) | {"total_count": 1}
        ),
        f"GitHub answered an unreadable body for {ARTIFACTS_103}?per_page=100",
    ),
    "a 500 for the build runs": (
        lambda github: github.routes.update({RUNS: (500, {}, b"")}),
        f"GitHub answered 500 for {RUNS}?branch=main&per_page=100",
    ),
    "an unreadable branch": (
        lambda github: github.json(f"/repos/{BUILDER}/branches/main", {"commit": {}}),
        f"GitHub answered an unreadable body for /repos/{BUILDER}/branches/main",
    ),
    "an archive past its bound as it downloads": (
        lambda github: github.download(1030, bytes(1048577)),
        "GitHub answered more bytes than its bound for "
        f"/repos/{BUILDER}/actions/artifacts/1030/zip",
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", GITHUB_STOPS)
def test_fetch_stops_when_github_answers_what_it_cannot_read(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    change, stop = GITHUB_STOPS[case]
    builds = world()
    builds.qualify(103, C3)
    builds.serve()
    change(fake_github)
    result = publisher.fetch(fake_github.url)
    assert result.returncode == 1
    assert f"{stop}: nothing changed this pass" in result.stderr
    assert not (publisher.work / "fetch.json").exists()


def f17(who: str, status: str, path: str) -> str:
    return f"{who}: GitHub answered {status} for {path}: refused"


# Each case: the routes it changes, the words fetch says, and the commits it binds.
GITHUB_REFUSALS: dict[
    str, tuple[dict[str, tuple[int, dict[str, str], bytes]], list[str], list[str]]
] = {
    "an archive answered 410": (
        {f"/repos/{BUILDER}/actions/artifacts/1030/zip": (410, {}, b"")},
        [
            f"{BUILDER}@{C3} run 103: artifact {NAME}.oci.tar has expired: a full re-run of run "
            f"103 of {BUILD}, where GitHub still allows one, builds it again"
        ],
        [],
    ),
    "a receipt answered 410": (
        {f"/repos/{BUILDER}/actions/artifacts/1031/zip": (410, {}, b"")},
        [],
        [C3],
    ),
    "a receipt of other bytes": (
        {f"/repos/{BUILDER}/actions/artifacts/1031/zip": (200, {}, b"other receipt bytes")},
        [
            f"{BUILDER}@{C3} artifact 1031 images-receipt.json: its bytes hash to "
            f"{digest(b'other receipt bytes')} and GitHub records {{receipt}}: refused"
        ],
        [],
    ),
    "a receipt listed without a digest": (
        {},
        [
            f"{BUILDER}@{C3} artifact 1031 images-receipt.json: its bytes hash to "
            "{receipt} and GitHub records none: refused"
        ],
        [],
    ),
    "a rate limit on the commits": (
        {f"/repos/{BUILDER}/commits": (429, {}, b"")},
        [f17(BUILDER, "429 (a rate limit)", f"/repos/{BUILDER}/commits?sha={C3}&per_page=100")],
        [],
    ),
    "a rate limit on the build runs": (
        {RUNS: (403, LIMITED, b"")},
        [f17(BUILDER, "403 (a rate limit)", f"{RUNS}?branch=main&per_page=100")],
        [],
    ),
    "a rate limit on a download": (
        {f"/repos/{BUILDER}/actions/artifacts/1030/zip": (429, {}, b"")},
        [f17(BUILDER, "429 (a rate limit)", f"/repos/{BUILDER}/actions/artifacts/1030/zip")],
        [],
    ),
    "an archive deleted": (
        {f"/repos/{BUILDER}/actions/artifacts/1030/zip": (404, {}, b"")},
        [f17(f"{BUILDER}@{C3}", "404", f"/repos/{BUILDER}/actions/artifacts/1030/zip")],
        [],
    ),
    "a receipt deleted": (
        {f"/repos/{BUILDER}/actions/artifacts/1031/zip": (404, {}, b"")},
        [f17(f"{BUILDER}@{C3}", "404", f"/repos/{BUILDER}/actions/artifacts/1031/zip")],
        [],
    ),
    "a rate limit on an artifact list, by its remaining count": (
        {ARTIFACTS_103: (403, LIMITED, b"")},
        [f17(BUILDER, "403 (a rate limit)", f"{ARTIFACTS_103}?per_page=100")],
        [],
    ),
    "a rate limit on an artifact list, by retry-after": (
        {ARTIFACTS_103: (403, {"retry-after": "60"}, b"")},
        [f17(BUILDER, "403 (a rate limit)", f"{ARTIFACTS_103}?per_page=100")],
        [],
    ),
    "a 429 on the descriptor": (
        {DESCRIPTOR_PATH: (429, {}, b"")},
        [f17(BUILDER, "429 (a rate limit)", f"{DESCRIPTOR_PATH}?ref={C3}")],
        [],
    ),
    "a rate limit on the branch": (
        {f"/repos/{BUILDER}/branches/main": (403, LIMITED, b"")},
        [f17(BUILDER, "403 (a rate limit)", f"/repos/{BUILDER}/branches/main")],
        [],
    ),
    "an artifact list over one page": (
        {},
        [f"{BUILDER}@{C3} run 103: GitHub lists 101 artifacts for it, more than one page: refused"],
        [C2],
    ),
    "a descriptor over its bound": (
        {DESCRIPTOR_PATH: (200, {}, json.dumps(DESCRIPTOR).encode().ljust(1048577))},
        [
            f"{BUILDER}@{c}: .keroack/images.json at this commit is absent or invalid (it is over "
            "1048576 bytes): refused"
            for c in (C3, C2)
        ],
        [],
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", GITHUB_REFUSALS)
def test_fetch_refuses_what_github_no_longer_serves_or_limits_and_reads_on(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    routes, said, bound = GITHUB_REFUSALS[case]
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    if case == "a receipt listed without a digest":
        next(a for a, _ in builds.artifacts[103] if a["name"] == "images-receipt.json")[
            "digest"
        ] = None
    builds.serve()
    fake_github.routes |= routes
    if case == "an artifact list over one page":
        listed = json.loads(fake_github.routes[ARTIFACTS_103][2])
        fake_github.json(ARTIFACTS_103, listed | {"total_count": 101})
    document = fetched(publisher, fake_github)
    assert words(document) == [text.format(receipt=digest(builds.receipts[103])) for text in said]
    assert [s["commit"] for s in document["sets"]] == bound
    assert {w["set"] for w in document["words"]} <= {f"{BUILDER}@{C3}", f"{BUILDER}@{C2}", None}
    for commit in (C2, C3):
        assert (publisher.work / "fetch" / BUILDER / commit).exists() == (commit in bound)


@pytest.fixture
def two_pending_sets(publisher: Publisher, fake_github: GitHub) -> None:
    builds = Builds(fake_github, publisher.root, "none")
    for run, chain in ((102, (C2, C1)), (103, (C3, C2, C1))):
        builds.qualify(run, chain[0])
        builds.serve(chain=chain)
        assert publisher.survey().returncode == 0
        fetched(publisher, fake_github)
        imported(publisher)
        publisher.fresh_pass()
    assert publisher.survey().returncode == 0


@pytest.mark.heavy
@pytest.mark.usefixtures("two_pending_sets")
def test_fetch_binds_a_builders_pending_sets_oldest_first(
    publisher: Publisher, fake_github: GitHub
) -> None:
    document = fetched(publisher, fake_github)
    assert [entry["commit"] for entry in document["sets"]] == [C2, C3]
    assert not document["words"]


@pytest.mark.heavy
@pytest.mark.usefixtures("two_pending_sets")
@pytest.mark.parametrize(
    ("run", "bound"),
    [pytest.param(102, [], id="on the older"), pytest.param(103, [C2], id="on the newer")],
)
def test_a_limit_never_leaves_an_older_pending_set_behind_a_bound_one(
    publisher: Publisher, fake_github: GitHub, run: int, bound: list[str]
) -> None:
    path = f"/repos/{BUILDER}/actions/runs/{run}/artifacts"
    fake_github.routes[path] = (429, {}, b"")
    document = fetched(publisher, fake_github)
    assert [entry["commit"] for entry in document["sets"]] == bound
    assert document["words"] == [
        {
            "kind": "refused",
            "set": None,
            "text": f17(BUILDER, "429 (a rate limit)", f"{path}?per_page=100"),
        }
    ]


@pytest.mark.heavy
@pytest.mark.usefixtures("two_pending_sets")
def test_a_rate_limit_ends_the_builders_pass_and_keeps_what_it_bound(
    publisher: Publisher, fake_github: GitHub
) -> None:
    record = next(r for r in publisher.document("survey")["records"] if r["commit"] == C2)
    path = ARTIFACTS_103
    fake_github.routes[path] = (403, LIMITED, b"")
    document = fetched(publisher, fake_github)
    assert [(s["set"], s["record"]) for s in document["sets"]] == [
        (f"{BUILDER}@{C2}", {"digest": record["digest"], "layout": record["layout"]})
    ]
    assert document["words"] == [
        {
            "kind": "refused",
            "set": None,
            "text": f17(BUILDER, "403 (a rate limit)", f"{path}?per_page=100"),
        }
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("status", [401, 403], ids=["401", "403 without a rate limit's headers"])
def test_fetch_stops_when_github_refuses_the_token(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], status: int
) -> None:
    builds = world()
    builds.qualify(103, C3)
    builds.serve()
    if status == 401:
        fake_github.token = "another-token"
    else:
        fake_github.routes[f"/repos/{BUILDER}/branches/main"] = (403, {}, b"")
    result = publisher.fetch(fake_github.url)
    assert result.returncode == 1
    assert (
        f"GitHub refused the read token ({status}): nothing read, nothing changed" in result.stderr
    )
    assert not (publisher.work / "fetch.json").exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "launch",
    [
        {"SHELLOPTS": "xtrace:allexport"},
        {"TOKEN": "fixture-inherited-token"},
        {"TOKEN": "fixture-inherited-token", "_DELIVER_CLEAN": "1"},
        {"TOKEN": "fixture-inherited-token", "BASH_FUNC_exec%%": "() { :; }"},
    ],
    ids=[
        "inherited shell options",
        "exported token",
        "exported clean guard",
        "inherited exec function",
    ],
)
def test_the_token_reaches_no_command_line_output_or_file(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], launch: dict[str, str]
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve()
    marker = "marker-" + hashlib.sha256(str(time.time()).encode()).hexdigest()[:16]
    fake_github.token = marker
    publisher.token.write_text(marker + "\n")
    fixture_home = publisher.root / "home"
    fixture_home.mkdir()
    (fixture_home / ".curlrc").write_text("verbose\n")
    result = publisher.fetch(
        fake_github.url,
        env={**launch, "HOME": str(fixture_home), "CURL_HOME": str(publisher.root / "curl-home")},
    )
    assert result.returncode == 0, result.stderr
    assert marker not in result.stdout + result.stderr
    for path in publisher.work.rglob("*"):
        if path.is_file():
            assert marker.encode() not in path.read_bytes(), path
    calls = publisher.curl_log.read_text().splitlines()
    assert calls
    assert not [call for call in calls if marker in call]
    for call in map(json.loads, calls):
        names = set(call["environment"])
        assert {"PATH", "HOME"} <= names
        forbidden = names.intersection(
            {
                "TOKEN",
                "WORDS",
                "REPOSITORIES",
                "SETS",
                "BINDING",
                "CURL_HOME",
                "SHELLOPTS",
                "_DELIVER_CLEAN",
            }
        )
        assert not forbidden, sorted(forbidden)
    assert fake_github.requests
    for request in fake_github.requests:
        assert request["headers"]["Authorization"] == f"Bearer {marker}"
        assert marker not in request["path"] + request["query"]
        assert marker not in json.dumps(
            {k: v for k, v in request["headers"].items() if k != "Authorization"}
        )
    assert fake_github.downloads
    assert not [headers for headers in fake_github.downloads if "Authorization" in headers]


@pytest.mark.heavy
@pytest.mark.parametrize("array", ["restores", "records", "words"])
def test_survey_writes_large_output_arrays(publisher: Publisher, array: str) -> None:
    image = record_image((DELIVERY, b"{}")) if array == "records" else oci_image(layer=b"one")
    expected = []
    for n in range(512):
        tag = f"{n:040x}.delivery" if array == "records" else f"{n:03d}" + "t" * 125
        root = publisher.seed("ghcr.io" if array != "records" else HARBOR, tag, image)
        if array == "restores":
            publisher.seed(HARBOR, tag, image, lost=True)
        if array == "words":
            expected.append(
                {
                    "kind": "held",
                    "set": f"{NAME}:{tag}",
                    "text": f"{HARBOR_IMAGE}:{tag} is {root} in the mirror and Harbor does not "
                    "list it: held, nothing written; an operator restores it into Harbor or "
                    "deletes it at the mirror",
                }
            )
        else:
            expected.append(
                {
                    "name": NAME,
                    "commit" if array == "records" else "tag": tag[:40]
                    if array == "records"
                    else tag,
                    "digest": root,
                    "layout": str(publisher.work / "survey/pull" / NAME / tag),
                }
            )
    assert len(compact(expected).encode()) > 131072
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey[array] == expected
    assert len(compact(survey[array]).encode()) > 131072
    assert all(survey[other] == [] for other in ("restores", "records", "words") if other != array)


@pytest.mark.heavy
def test_fetch_writes_sets_larger_than_one_argument(
    publisher: Publisher, fake_github: GitHub, tmp_path: Path
) -> None:
    lines = publisher.table_lines()[:-1]
    write_survey(publisher)
    expected = []
    for n in range(16):
        builder, run = f"keroack/builder-{n}", 1000 + 100 * n
        targets = {
            f"b{n:02d}-t{t:02d}-" + "x" * 40: f"b{n:02d}-n{t:02d}-" + "y" * 48 for t in range(32)
        }
        lines.append(
            f"builder {builder} {BUILD} none workflow_dispatch {','.join(targets.values())}"
        )
        directory = tmp_path / f"archives-{n}"
        directory.mkdir()
        builds = Builds(fake_github, directory, "none", targets, builder)
        builds.qualify(run, C3)
        builds.serve(chain=(C3,))
        assert all(len(compact(a).encode()) < 131072 for a, _ in builds.artifacts[run])
        members, images = [], []
        for (target, name), (artifact, _) in zip(
            targets.items(), builds.artifacts[run][:-1], strict=True
        ):
            manifest = oci_image(layer=f"{C3} {run} {target}".encode())[0]
            members.append(
                {
                    "target": target,
                    "name": name,
                    "digest": digest(manifest),
                    "layout": str(publisher.work / "fetch" / builder / C3 / "images" / target),
                }
            )
            images.append(members[-1] | {"run": run, "artifact": artifact})
            assert (
                len(compact({"target": target, "name": name, "artifact": artifact}).encode())
                < 131072
            )
        assert len(compact(images).encode()) < 131072
        expected.append(
            {
                "set": f"{builder}@{C3}",
                "builder": builder,
                "commit": C3,
                "run": run,
                "members": members,
            }
        )
    publisher.table.write_text("\n".join(lines) + "\n")
    assert len(compact(expected).encode()) > 131072
    document = fetched(publisher, fake_github)
    assert [{k: v for k, v in s.items() if k != "record"} for s in document["sets"]] == expected
    assert len(compact(document["sets"]).encode()) > 131072
    for bound in document["sets"]:
        layout = Path(bound["record"]["layout"])
        manifest = json.loads(blob_of(layout, bound["record"]))
        delivery = json.loads(blob_of(layout, manifest["layers"][0]))
        assert len(delivery["images"]) == 32
        assert len(compact(delivery["images"]).encode()) < 131072
    assert document["words"] == []


@pytest.mark.heavy
def test_a_limit_on_a_pending_download_ends_the_builders_pass(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], tmp_path: Path
) -> None:
    builds = world(stale_after=1)
    builds.qualify(102, C2, age=120)
    builds.qualify(103, C3, age=120)
    builds.serve()
    record = pulled(tmp_path, NAME, candidate_record(publisher, fake_github))
    pending = {
        "name": NAME,
        "commit": C9,
        "digest": ANOTHER,
        "layout": str(tmp_path / "never-read"),
    }
    write_survey(
        publisher,
        harbor={NAME: DELIVERED | {f"{C3}.delivery": record["digest"], f"{C9}.delivery": ANOTHER}},
        records=[record, pending],
    )
    path = f"/repos/{BUILDER}/actions/artifacts/1030/zip"
    fake_github.routes[path] = (429, {}, b"")
    document = fetched(publisher, fake_github)
    assert document == {
        "schema": 1,
        "sets": [],
        "words": [
            {"kind": "refused", "set": None, "text": f17(BUILDER, "429 (a rate limit)", path)}
        ],
    }
    assert fake_github.paths()[-1] == path
    assert fake_github.paths().count(path) == 1
    assert not (publisher.work / "fetch" / BUILDER / C3).exists()


@pytest.mark.heavy
def test_a_limit_on_the_second_builder_keeps_the_first_builders_sets(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], tmp_path: Path
) -> None:
    first = world()
    first.qualify(103, C3)
    first.serve()
    expected = fetched(publisher, fake_github)["sets"]
    (publisher.work / "fetch.json").unlink()
    fake_github.requests.clear()
    builder = "keroack/other"
    lines = [*publisher.table_lines(), f"builder {builder} {BUILD} none workflow_dispatch {WORKER}"]
    publisher.table.write_text("\n".join(lines) + "\n")
    second = Builds(fake_github, tmp_path, "none", {WORKER: WORKER}, builder)
    second.qualify(302, C2)
    second.qualify(303, C3)
    second.serve()
    path = f"/repos/{builder}/contents/.keroack/images.json"
    fake_github.routes[path] = (403, LIMITED, b"")
    document = fetched(publisher, fake_github)
    assert document["sets"] == expected
    assert document["words"] == [
        {
            "kind": "refused",
            "set": None,
            "text": f17(builder, "403 (a rate limit)", f"{path}?ref={C3}"),
        }
    ]
    assert fake_github.paths()[-1] == path
    assert fake_github.paths().count(path) == 1
    assert not (publisher.work / "fetch" / builder / C3).exists()


@pytest.mark.heavy
def test_tar_reads_each_operation_from_standard_input(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds]
) -> None:
    builds = world()
    builds.qualify(103, C3)
    builds.serve()
    real_tar = shutil.which("tar")
    assert real_tar is not None
    log = publisher.root / "tar.jsonl"
    archive = publisher.work / "fetch" / BUILDER / C3 / "download" / f"{NAME}.oci.tar"
    make_executable(
        publisher.root / "bin/tar",
        f"""#!/usr/bin/env python3
import json
import os
import sys

expected = os.stat({str(archive)!r})
actual = os.fstat(0)
try:
    position = os.lseek(0, 0, os.SEEK_CUR)
except OSError:
    position = None
with open({str(log)!r}, "a") as log:
    log.write(json.dumps({{
        "arguments": sys.argv[1:], "position": position,
        "archive_input": (actual.st_dev, actual.st_ino) == (expected.st_dev, expected.st_ino)
    }}) + "\\n")
os.execv({real_tar!r}, [{real_tar!r}, *sys.argv[1:]])
""",
    )
    for tool in (
        "env",
        "python3",
        "dirname",
        "jq",
        "sha256sum",
        "stat",
        "mktemp",
        "mkdir",
        "rm",
        "mv",
        "chmod",
        "rmdir",
    ):
        executable = shutil.which(tool)
        assert executable is not None, tool
        (publisher.root / "bin" / tool).symlink_to(executable)
    publisher.environment["PATH"] = str(publisher.root / "bin")
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C3}"]
    listing, extraction = [json.loads(line) for line in log.read_text().splitlines()]
    assert listing["arguments"] == ["--numeric-owner", "-tvf", "-"]
    assert listing["archive_input"]
    assert listing["position"] == 0
    assert extraction["arguments"][:2] == ["-xf", "-"]
    assert extraction["archive_input"]
    assert extraction["position"] == 0


LIMIT_TRANSFERS = {
    "a declared 429 with an empty middle field": (
        429,
        {"retry-after": "60"},
        bytes(1048577),
        False,
        63,
    ),
    "a chunked 403 with only remaining": (
        403,
        {"x-ratelimit-remaining": "0", "Transfer-Encoding": "chunked"},
        bytes(1048577),
        False,
        63,
    ),
    "a declared 403 with only retry-after": (403, {"retry-after": "60"}, bytes(1048577), False, 63),
    "a chunked 429 at storage": (
        429,
        {"retry-after": "60", "Transfer-Encoding": "chunked"},
        bytes(1048577),
        True,
        63,
    ),
    "an interrupted 403 with retry-after": (
        403,
        {"retry-after": "60", "Content-Length": "100"},
        b"part",
        False,
        18,
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("request_kind", ["descriptor", "member", "receipt"])
@pytest.mark.parametrize("case", LIMIT_TRANSFERS)
def test_github_classifies_status_before_transfer_failure(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    tmp_path: Path,
    request_kind: str,
    case: str,
) -> None:
    first = world()
    first.qualify(103, C3)
    first.serve()
    completed = fetched(publisher, fake_github)["sets"]
    (publisher.work / "fetch.json").unlink()
    publisher.curl_log.unlink()
    fake_github.requests.clear()
    builder, following = "keroack/limited", "keroack/following"
    lines = [
        *publisher.table_lines(),
        f"builder {builder} {BUILD} none workflow_dispatch {WORKER}",
        f"builder {following} {BUILD} none workflow_dispatch following-service",
    ]
    publisher.table.write_text("\n".join(lines) + "\n")
    second = Builds(fake_github, tmp_path, "none", {WORKER: WORKER}, builder)
    second.qualify(302, C2)
    second.qualify(303, C3)
    second.serve()
    third = Builds(
        fake_github, tmp_path, "none", {"following-service": "following-service"}, following
    )
    third.qualify(503, C3)
    third.serve()
    path, storage_id = {
        "descriptor": (f"/repos/{builder}/contents/.keroack/images.json", "descriptor-limit"),
        "member": (f"/repos/{builder}/actions/artifacts/3030/zip", "3030"),
        "receipt": (f"/repos/{builder}/actions/artifacts/3031/zip", "3031"),
    }[request_kind]
    status, headers, body, storage, code = LIMIT_TRANSFERS[case]
    response = (status, headers, body)
    if storage:
        fake_github.blobs[storage_id] = b"fixture-redirect"
        fake_github.routes[path] = (
            302,
            {"Location": f"{fake_github.storage}/blob/{storage_id}"},
            b"",
        )
        fake_github.storage_routes[f"/blob/{storage_id}"] = response
    else:
        fake_github.routes[path] = response
    requested = f"{path}?ref={C3}" if request_kind == "descriptor" else path
    document = fetched(publisher, fake_github)
    assert document["sets"][:1] == completed
    assert [s["builder"] for s in document["sets"]] == [BUILDER, following]
    assert document["words"] == [
        {
            "kind": "refused",
            "set": None,
            "text": f17(builder, f"{status} (a rate limit)", requested),
        }
    ]
    own = [p for p in fake_github.paths() if p.startswith(f"/repos/{builder}/")]
    assert own[-1] == path
    assert own.count(path) == 1
    assert not (publisher.work / "fetch" / builder / C3).exists()
    calls = [json.loads(line) for line in publisher.curl_log.read_text().splitlines()]
    (limited_call,) = [
        call for call in calls if call["arguments"][-1] == fake_github.url + requested
    ]
    assert limited_call["code"] == code
    assert (
        limited_call["writeout"]
        == f"{status}\n{headers.get('x-ratelimit-remaining', '')}\n{headers.get('retry-after', '')}"
    )
    assert fake_github.downloads
    assert all("Authorization" not in download for download in fake_github.downloads)


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["a pipe", "no headers", "only remaining"])
def test_github_keeps_writeout_headers_on_their_own_lines(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    builds = world()
    builds.qualify(103, C3)
    builds.serve()
    path = f"/repos/{BUILDER}/branches/main"
    if case == "a pipe":
        fake_github.routes[path] = (403, {"x-ratelimit-remaining": "5|x"}, b"")
        result = publisher.fetch(fake_github.url)
        assert result.returncode == 1
        assert "GitHub refused the read token (403): nothing read, nothing changed" in result.stderr
        assert not (publisher.work / "fetch.json").exists()
    else:
        if case == "only remaining":
            fake_github.routes[path] = (403, LIMITED, b"")
        document = fetched(publisher, fake_github)
        if case == "no headers":
            assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C3}"]
            assert document["words"] == []
        else:
            assert document["sets"] == []
            assert document["words"] == [
                {"kind": "refused", "set": None, "text": f17(BUILDER, "403 (a rate limit)", path)}
            ]
            assert fake_github.paths() == [path]


GENERIC_CONFIGS: dict[str, tuple[Image, str | None]] = {
    "a repeated key": (
        oci_image(layer=b"generic", config_transform=repeated_configuration),
        "its config is not one JSON object",
    ),
    "an array root": (
        oci_image(layer=b"generic", config_transform=lambda _: b"[]"),
        "its config is not one JSON object",
    ),
    "another OCI case": (
        oci_image(layer=b"generic", config_extra={"OS": "windows"}),
        'its config has the key "OS", an OCI field in another case',
    ),
    "nested containers and a rewritten number": (
        oci_image(
            layer=b"generic", platform=("linux", "arm64"), config_transform=complex_configuration
        ),
        None,
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", GENERIC_CONFIGS)
def test_survey_reads_a_generic_configuration_before_copy(publisher: Publisher, case: str) -> None:
    image, fault = GENERIC_CONFIGS[case]
    root = publisher.seed(HARBOR, "latest", image, lost=True)
    publisher.seed("ghcr.io", "latest", image)
    config = image[1][json.loads(image[0])["config"]["digest"]]
    if case == "a repeated key":
        assert config.count(b'"config"') == 2
        assert json.loads(config)["config"] == {"User": "1002"}
        assert b'"User":"0"' in config
        assert b'"org.opencontainers.image.source"' in config
    if fault is None:
        assert b"1e2" in config
        rewritten = subprocess.run(
            ["jq", "-c", "."], input=config, capture_output=True, check=False
        )
        assert rewritten.returncode == 0, rewritten.stderr
        assert b"1e2" not in rewritten.stdout
        assert json.loads(rewritten.stdout)["number"] == 100
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    calls = publisher.calls()
    if fault is None:
        assert survey["restores"] == [
            {
                "name": NAME,
                "tag": "latest",
                "digest": root,
                "layout": str(publisher.work / "survey/pull" / NAME / "latest"),
            }
        ]
        assert survey["words"] == []
        config_reads = [i for i, call in enumerate(calls) if "--config" in call]
        copies = [i for i, call in enumerate(calls) if call[0] == "copy"]
        assert len(config_reads) == 1
        assert config_reads[0] < copies[0]
    else:
        assert survey["restores"] == []
        assert survey["words"] == [
            {
                "kind": "refused",
                "set": f"{NAME}:latest",
                "text": f"{MIRROR_IMAGE}:latest: {fault}, "
                "outside the bounds a restore may copy: refused",
            }
        ]
        assert not [call for call in calls if call[0] == "copy"]


@pytest.mark.heavy
def test_survey_refuses_a_repeated_key_in_the_copied_index(publisher: Publisher) -> None:
    image = oci_image(layer=b"copied")
    publisher.seed(HARBOR, C1, image, lost=True)
    publisher.seed("ghcr.io", C1, image)
    (publisher.registries / "copy-index-prefix").write_bytes(b'{"schemaVersion":2,')
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey["restores"] == []
    assert survey["words"] == [
        {
            "kind": "refused",
            "set": f"{BUILDER}@{C1}",
            "text": f"{MIRROR_IMAGE}:{C1}: index.json is not one JSON object, "
            "outside the bounds a restore may copy: refused",
        }
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("document_kind", ["index", "manifest"])
def test_fetch_checks_a_pulled_records_documents_before_selecting_members(
    publisher: Publisher,
    fake_github: GitHub,
    world: Callable[..., Builds],
    tmp_path: Path,
    document_kind: str,
) -> None:
    builds = world()
    builds.qualify(103, C3)
    builds.serve()
    layers = candidate_record(publisher, fake_github)
    record = pulled(tmp_path, NAME, layers)
    layout = Path(record["layout"])
    index = layout / "index.json"
    if document_kind == "index":
        index.write_bytes(b'{"manifests":[],' + index.read_bytes()[1:])
    else:
        manifest = blob_of(layout, record)
        manifest = b'{"layers":[],' + manifest[1:]
        entry = descriptor(MANIFEST, manifest)
        (layout / "blobs/sha256" / entry["digest"][7:]).write_bytes(manifest)
        index.write_text(json.dumps({"schemaVersion": 2, "manifests": [entry]}))
        record["digest"] = entry["digest"]
    write_survey(
        publisher,
        harbor={NAME: DELIVERED | {C3: builds.roots[103], f"{C3}.delivery": record["digest"]}},
        records=[record],
    )
    document = fetched(publisher, fake_github)
    bound = {
        k: v for k, v in json.loads(layers[0][1]).items() if k not in {"publisher", "supersedes"}
    }
    assert document["sets"] == []
    assert document["words"] == [
        {
            "kind": "held",
            "set": f"{BUILDER}@{C3}",
            "text": f15(NAME, "an unreadable record", compact(bound)),
        }
    ]


def prepare_import(
    publisher: Publisher,
    github: GitHub,
    *,
    two: bool = False,
    scheme: str = "https",
    reader: str = "private",
) -> Builds:
    targets = {"api": NAME, "worker": WORKER} if two else TARGETS
    publisher.write_table(names=tuple(targets.values()), scheme=scheme, reader=reader)
    if reader.startswith("public "):
        (publisher.registries / "ghcr.io/private").unlink()
        (publisher.registries / "ghcr.io/bearer").write_text(reader.split()[1])
    directory = publisher.root / "archives"
    directory.mkdir(exist_ok=True)
    builds = Builds(github, directory, "none", targets)
    builds.qualify(103, C3)
    builds.serve(chain=(C3,))
    assert publisher.survey().returncode == 0
    fetched(publisher, github)
    return builds


def layout_image(layout: str) -> Image:
    directory = Path(layout)
    (entry,) = json.loads((directory / "index.json").read_text())["manifests"]
    return blob_of(directory, entry), {
        f"sha256:{path.name}": path.read_bytes() for path in (directory / "blobs/sha256").iterdir()
    }


def writes(publisher: Publisher, start: int = 0) -> list[list[str]]:
    return [
        c for c in publisher.calls()[start:] if c[0] == "copy" and c[-1].startswith("docker://")
    ]


def imported(publisher: Publisher, *extra: str) -> dict[str, Any]:
    result = publisher.import_(*extra)
    assert result.returncode == 0, result.stderr
    return publisher.document("import")


@pytest.mark.heavy
def test_import_writes_the_bound_set_then_its_record(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github, two=True)
    (bound,) = publisher.document("fetch")["sets"]
    start = len(publisher.calls())
    result = imported(publisher)
    assert result == {"schema": 1, "mode": "pass", "imported": [f"{BUILDER}@{C3}"], "words": []}
    copied = writes(publisher, start)
    expected = [(m["name"], C3, m["digest"]) for m in bound["members"]]
    expected += [(m["name"], f"{C3}.delivery", bound["record"]["digest"]) for m in bound["members"]]
    assert [c[-1] for c in copied] == [
        f"docker://{HARBOR}/{PROJECT}/{n}:{t}" for n, t, _ in expected
    ]
    for name, tag, root in expected:
        assert publisher.tag(HARBOR, tag, name) == root
    for call in copied:
        assert "--all" in call
        assert "--preserve-digests" in call
        assert call[call.index("--dest-authfile") + 1] == str(publisher.authfiles[HARBOR])
        assert "--digestfile" in call
    assert not any("ghcr.io" in a for c in publisher.calls()[start:] for a in c)
    assert all("--no-creds" in c for c in publisher.calls()[start:] if c[0] == "inspect")


@pytest.mark.heavy
@pytest.mark.parametrize("step", ["survey", "fetch record", "fetch member"])
def test_import_writes_nothing_for_a_held_set(
    publisher: Publisher, fake_github: GitHub, step: str
) -> None:
    prepare_import(publisher, fake_github, two=True)
    bound = publisher.document("fetch")["sets"][0]
    member = bound["members"][0]
    image = layout_image(member["layout"])
    publisher.seed(HARBOR, C3, image, lost=True)
    publisher.seed("ghcr.io", C3, image)
    publisher.fresh_pass()
    # The restore is pulled before worker's later record disagreement holds the same set.
    if step == "survey":
        publisher.seed(HARBOR, f"{C3}.delivery", record_image((DELIVERY, b"{}")), name=WORKER)
        publisher.seed(
            "ghcr.io", f"{C3}.delivery", record_image((DELIVERY, b'{"different":1}')), name=WORKER
        )
    elif step == "fetch member":
        publisher.seed(HARBOR, C3, oci_image(layer=b"different member"), name=WORKER)
    else:
        layers = layout_image(bound["record"]["layout"])
        document = json.loads(layers[0])
        delivery = layers[1][document["layers"][0]["digest"]]
        changed = json.loads(delivery)
        changed["qualification"]["build"]["run"] = 999
        publisher.seed(
            HARBOR,
            f"{C3}.delivery",
            record_image(
                (DELIVERY, compact(changed).encode()),
                (RECEIPT, layers[1][document["layers"][1]["digest"]]),
            ),
            name=WORKER,
        )
    assert publisher.survey().returncode == 0
    assert publisher.document("survey")["restores"]
    fetched(publisher, fake_github)
    assert any(w["kind"] == "held" for w in publisher.document(step.split()[0])["words"])
    start = len(publisher.calls())
    assert imported(publisher)["imported"] == []
    assert writes(publisher, start) == []


@pytest.mark.heavy
@pytest.mark.parametrize("record", [False, True], ids=["member", "record"])
@pytest.mark.parametrize("equal", [False, True], ids=["different", "equal"])
def test_import_reads_a_refused_tag_back(
    publisher: Publisher, fake_github: GitHub, record: bool, equal: bool
) -> None:
    prepare_import(publisher, fake_github)
    bound = publisher.document("fetch")["sets"][0]
    entry = bound["record"] if record else bound["members"][0]
    tag = f"{C3}.delivery" if record else C3
    image = layout_image(entry["layout"]) if equal else oci_image(layer=b"raced")
    raced = publisher.seed(HARBOR, "fixture-race", image)
    publisher.skopeo_control(before_copy={f"docker://{HARBOR_IMAGE}:{tag}": raced})
    start = len(publisher.calls())
    result = imported(publisher)
    calls = publisher.calls()[start:]
    copy = next(
        i
        for i, c in enumerate(calls)
        if c[0] == "copy" and c[-1] == f"docker://{HARBOR_IMAGE}:{tag}"
    )
    assert calls[copy + 1] == ["inspect", "--raw", "--no-creds", f"docker://{HARBOR_IMAGE}:{tag}"]
    assert result["imported"] == ([f"{BUILDER}@{C3}"] if equal else [])
    if not equal:
        assert words(result, "held") == [
            f"{HARBOR_IMAGE}:{tag} is {raced} in Harbor and run 103 built {entry['digest']}, "
            f"and no delivery record at both registries names {raced}: held, nothing written; "
            "an operator decides which digest stands and deletes the tag where it does not"
        ]
        assert calls[-1][0] == "inspect"


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case", ["correct", "different", "read refused", "already restored", "conflict"]
)
def test_import_restores_what_harbor_lists_and_no_longer_serves(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    image = oci_image(layer=b"lost")
    expected = publisher.seed(HARBOR, C1, image, lost=True)
    restored = publisher.seed(
        "ghcr.io", C1, image if case != "different" else oci_image(layer=b"other")
    )
    builds = Builds(fake_github, publisher.root, "none")
    builds.serve(chain=(C1,))
    assert publisher.survey().returncode == 0
    fetched(publisher, fake_github)
    if case == "read refused":
        publisher.skopeo_control(inspect_failure=f"docker://{HARBOR_IMAGE}:{C1}")
    elif case == "already restored":
        (publisher.registries / HARBOR / "lost" / expected[7:]).unlink()
    elif case == "conflict":
        publisher.seed(HARBOR, C1, oci_image(layer=b"conflict"))
    start = len(publisher.calls())
    result = imported(publisher)
    copied = writes(publisher, start)
    if case in {"read refused", "already restored", "conflict"}:
        assert copied == []
    else:
        assert [c[-1] for c in copied] == [f"docker://{HARBOR_IMAGE}@{restored}"]
    if case == "correct":
        assert words(result, "notice") == [
            f"{HARBOR_IMAGE}@{expected}: Harbor lists it and serves no manifest: "
            "restored from the mirror"
        ]
        assert (publisher.registries / HARBOR / "blobs" / expected[7:]).exists()
        assert not (publisher.registries / HARBOR / "lost" / expected[7:]).exists()
    elif case in {"different", "conflict"}:
        assert words(result, "held") == [
            f"{HARBOR_IMAGE}:{C1}: Harbor lists it and serves no manifest, and the mirror's "
            f"{restored} does not restore it: held, nothing written; "
            "an operator decides which digest stands"
        ]
    elif case == "read refused":
        line = MANIFEST_FAILURE.format(
            reference=f"docker://{HARBOR_IMAGE}:{C1}",
            tag=C1,
            image=HARBOR_IMAGE,
            answer="fixture inspect refused",
        )
        assert words(result, "refused") == [
            f"Harbor refused {HARBOR_IMAGE}:{C1} ({line}): the set is not imported"
        ]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case",
    [
        "name",
        "builder",
        "commit",
        "commit suffix",
        "member layout",
        "record layout",
        "repeated index",
        "malformed index",
        "object manifests",
    ],
)
def test_import_refuses_a_destination_outside_the_table(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    prepare_import(publisher, fake_github, two=True)
    document = publisher.document("fetch")
    bound = document["sets"][0]
    member = bound["members"][1]
    reference = f"{HARBOR}/{PROJECT}/{WORKER}:{C3}"
    if case in {"name", "builder"}:
        member["name"] = "other"
        if case == "builder":
            with publisher.table.open("a") as table:
                table.write(f"builder keroack/other {BUILD} none workflow_dispatch other\n")
        reference = f"{HARBOR}/{PROJECT}/other:{C3}"
        why = f"other is not a name of {BUILDER}"
    elif case in {"commit", "commit suffix"}:
        bound["commit"] = C3[:-1] if case == "commit" else f"{C3}.delivery"
        reference = f"{HARBOR_IMAGE}:{bound['commit']}"
        why = f"{bound['commit']} is not 40 hex"
    else:
        entry = bound["record"] if case == "record layout" else member
        index = Path(entry["layout"]) / "index.json"
        if case == "record layout":
            reference = f"{HARBOR_IMAGE}:{C3}.delivery"
        if case in {"member layout", "record layout"}:
            entry["digest"] = ANOTHER
            listed = json.loads(index.read_text())["manifests"][0]["digest"]
        elif case == "object manifests":
            value = json.loads(index.read_text())
            listed = value["manifests"][0]["digest"]
            value["manifests"] = {"first": value["manifests"][0]}
            index.write_text(json.dumps(value))
        else:
            index.write_bytes(
                b'{"manifests":[],' + index.read_bytes()[1:] if case == "repeated index" else b"["
            )
            listed = "nothing"
        why = f"its layout names {listed}, not {entry['digest']}"
    (publisher.work / "fetch.json").write_text(json.dumps(document))
    start = len(publisher.calls())
    result = imported(publisher)
    if case in {"commit", "commit suffix"}:
        assert words(result, "refused") == [
            "import refused fetch.json: its binding in fetch.json is not a whole set "
            "(commit is not forty lowercase hex): the set is not imported"
        ]
        assert publisher.calls()[start:] == []
    else:
        assert words(result, "refused") == [
            f"import refused {reference} ({why}): the set is not imported"
        ]
    assert result["imported"] == []
    assert reference not in [c[-1].removeprefix("docker://") for c in writes(publisher, start)]


@pytest.mark.heavy
@pytest.mark.parametrize("control", ["digestfile", "after_copy"])
def test_import_checks_the_digest_file_and_successful_copy_readback(
    publisher: Publisher, fake_github: GitHub, control: str
) -> None:
    prepare_import(publisher, fake_github)
    changed = publisher.seed(HARBOR, "fixture-other", oci_image(layer=b"other"))
    value: Any = changed if control == "digestfile" else {f"docker://{HARBOR_IMAGE}:{C3}": changed}
    publisher.skopeo_control(**{control: value})
    result = imported(publisher)
    assert result["imported"] == []
    assert words(result, "refused" if control == "digestfile" else "held")
    assert publisher.tag(HARBOR, f"{C3}.delivery") is None


@pytest.mark.heavy
def test_the_restore_import_copies_commit_tags_before_their_records(publisher: Publisher) -> None:
    publisher.write_table(names=(NAME, WORKER))
    roots = {
        (name, C3): publisher.seed("ghcr.io", C3, oci_image(layer=name.encode()), name=name)
        for name in (NAME, WORKER)
    }
    record = record_image(
        (
            DELIVERY,
            compact(
                {
                    "images": [
                        {"harbor": f"{HARBOR}/{PROJECT}/{name}:{C3}", "digest": roots[name, C3]}
                        for name in (NAME, WORKER)
                    ]
                }
            ).encode(),
        )
    )
    for name in (NAME, WORKER):
        roots[name, f"{C3}.delivery"] = publisher.seed(
            "ghcr.io", f"{C3}.delivery", record, name=name
        )
    assert publisher.survey("--restore").returncode == 0
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    assert result.returncode == 0, result.stderr
    assert result.stdout == f"delivery of {PROJECT}: 0 delivered, 0 refused, 0 held, 0 stale\n"
    copied = writes(publisher, start)
    assert [c[-1].endswith(".delivery") for c in copied] == [False, False, True, True]
    assert words(publisher.document("import"), "notice") == [
        f"{HARBOR}/{PROJECT}/{n}:{t}: restored from the mirror as {roots[n, t]}"
        for n, t in [(NAME, C3), (WORKER, C3), (NAME, f"{C3}.delivery"), (WORKER, f"{C3}.delivery")]
    ]
    assert all(publisher.tag(HARBOR, t, n) == d for (n, t), d in roots.items())


@pytest.mark.heavy
@pytest.mark.parametrize("changed", [False, True], ids=["interrupted", "retained bytes"])
def test_import_completes_a_set_cut_between_two_record_writes(
    publisher: Publisher, fake_github: GitHub, changed: bool
) -> None:
    prepare_import(publisher, fake_github, two=True)
    bound = publisher.document("fetch")["sets"][0]
    image = layout_image(bound["record"]["layout"])
    if changed:
        manifest = json.loads(image[0])
        layers = [(d["mediaType"], image[1][d["digest"]]) for d in manifest["layers"]]
        layers = edited(
            layers, lambda d: d.update(publisher={"untrusted": "anything"}, supersedes=[C0])
        )
        image = record_image(*layers, annotations={"retained": "as pulled"})
    original = publisher.seed(HARBOR, f"{C3}.delivery", image)
    for member in bound["members"]:
        publisher.seed(HARBOR, C3, layout_image(member["layout"]), name=member["name"])
    publisher.fresh_pass()
    assert publisher.survey().returncode == 0
    document = fetched(publisher, fake_github)
    assert document["sets"][0]["record"]["layout"].startswith(str(publisher.work / "survey/pull"))
    start = len(publisher.calls())
    assert imported(publisher)["imported"] == [f"{BUILDER}@{C3}"]
    assert [c[-1] for c in writes(publisher, start)] == [
        f"docker://{HARBOR}/{PROJECT}/{WORKER}:{C3}.delivery"
    ]
    assert publisher.tag(HARBOR, f"{C3}.delivery", WORKER) == original
    assert (publisher.registries / HARBOR / "blobs" / original[7:]).read_bytes() == image[0]


@pytest.mark.heavy
def test_import_holds_a_member_record_already_standing_at_another_digest(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github, two=True)
    bound = publisher.document("fetch")["sets"][0]
    image = layout_image(bound["record"]["layout"])
    first = publisher.seed(HARBOR, f"{C3}.delivery", image)
    publisher.seed("ghcr.io", f"{C3}.delivery", image)
    manifest = json.loads(image[0])
    layers = [(d["mediaType"], image[1][d["digest"]]) for d in manifest["layers"]]
    changed = publisher.seed(
        HARBOR,
        f"{C3}.delivery",
        record_image(*layers, annotations={"outer": "different"}),
        name=WORKER,
    )
    for member in bound["members"]:
        publisher.seed(HARBOR, C3, layout_image(member["layout"]), name=member["name"])
    publisher.fresh_pass()
    assert publisher.survey().returncode == 0
    fetched(publisher, fake_github)
    start = len(publisher.calls())
    result = imported(publisher)
    assert result["imported"] == []
    assert words(result, "held") == [
        f"{HARBOR_IMAGE}:{C3}.delivery is {first} in Harbor and run 103 built {changed}, "
        f"and no delivery record at both registries names {first}: held, nothing written; "
        "an operator decides which digest stands and deletes the tag where it does not"
    ]
    assert writes(publisher, start) == []


@pytest.mark.heavy
def test_import_uses_no_layout_of_a_refused_binding(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github)
    document = publisher.document("fetch")
    document["sets"] = []
    document["words"] = [{"kind": "refused", "set": f"{BUILDER}@{C3}", "text": "a refused binding"}]
    (publisher.work / "fetch.json").write_text(json.dumps(document))
    start = len(publisher.calls())
    assert imported(publisher)["imported"] == []
    assert writes(publisher, start) == []


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("mode", "files", "missing"),
    [
        ("pass", {}, "survey"),
        ("pass", {"survey": {"mode": "restore"}}, "survey"),
        ("pass", {"survey": {"mode": "pass"}}, "fetch"),
        ("restore", {}, "survey"),
        ("restore", {"survey": {"mode": "pass"}}, "survey"),
    ],
)
def test_import_needs_each_predecessor_in_its_mode(
    publisher: Publisher, mode: str, files: dict[str, Any], missing: str
) -> None:
    for step, document in files.items():
        (publisher.work / f"{step}.json").write_text(
            json.dumps({"words": [], "restores": [], **document})
        )
    result = publisher.import_(*(["--restore"] if mode == "restore" else []))
    assert result.returncode == 1
    assert (
        f"import needs {missing}.json from {missing}, which has not run in "
        f"{publisher.work}: nothing read" in result.stderr
    )
    assert publisher.calls() == []


@pytest.mark.heavy
def test_import_runs_with_only_the_named_environment(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github)
    result = publisher.import_(
        env={
            "TOKEN": "fixture",
            "WORDS": "fixture",
            "_DELIVER_CLEAN": "1",
            "BASH_FUNC_exec%%": "() { :; }",
        }
    )
    assert result.returncode == 0, result.stderr
    assert publisher.document("import")["imported"] == [f"{BUILDER}@{C3}"]
    names = [
        set(json.loads(line))
        for line in (publisher.root / "bin/skopeo.environment").read_text().splitlines()
    ]
    assert names
    assert all(not (n & {"TOKEN", "WORDS", "_DELIVER_CLEAN", "BASH_FUNC_exec%%"}) for n in names)


@pytest.mark.heavy
def test_the_publisher_keeps_its_privileged_executable_launch() -> None:
    assert DELIVER.stat().st_mode & 0o111 == 0o111
    assert DELIVER.read_text().splitlines()[0] == "#!/bin/bash -p"
    assert "/bin/bash -p -c" in DELIVER.read_text()


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["equal", "equal race", "different race", "unknown name"])
def test_the_restore_import_rechecks_its_destinations(publisher: Publisher, case: str) -> None:
    image = oci_image(layer=b"restore")
    root = publisher.seed("ghcr.io", C3, image)
    assert publisher.survey("--restore").returncode == 0
    if case == "equal":
        publisher.seed(HARBOR, C3, image)
    elif "race" in case:
        raced = publisher.seed(
            HARBOR, "fixture-race", image if case == "equal race" else oci_image(layer=b"other")
        )
        publisher.skopeo_control(before_copy={f"docker://{HARBOR_IMAGE}:{C3}": raced})
    else:
        document = publisher.document("survey")
        document["restores"][0]["name"] = "alien"
        (publisher.work / "survey.json").write_text(json.dumps(document))
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    document = publisher.document("import")
    if case == "unknown name":
        assert result.returncode == 1
        assert words(document, "refused") == [
            f"import refused {HARBOR}/{PROJECT}/alien:{C3} "
            "(alien is not a name of the table): the set is not imported"
        ]
        assert publisher.calls()[start:] == []
    elif case == "different race":
        assert result.returncode == 1
        assert words(document, "held") == [
            f"{HARBOR_IMAGE}:{C3}: Harbor lists it and serves no manifest, and the mirror's "
            f"{root} does not restore it: held, nothing written; "
            "an operator decides which digest stands"
        ]
        assert publisher.tag(HARBOR, C3) == raced
    else:
        assert result.returncode == 0, result.stderr
        assert words(document, "notice") == [
            f"{HARBOR_IMAGE}:{C3}: restored from the mirror as {root}"
        ]
        assert publisher.tag(HARBOR, C3) == root
        if case == "equal":
            assert writes(publisher, start) == []


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["ordinary", "oversized", "redirect target"])
def test_import_keeps_completed_sets_after_a_builders_limit(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    builds = prepare_import(publisher, fake_github)
    first = publisher.document("fetch")["sets"][0]
    builds.qualify(102, C2)
    builds.serve(chain=(C2,))
    publisher.fresh_pass()
    assert publisher.survey().returncode == 0
    second = fetched(publisher, fake_github)["sets"][0]
    for bound in (first, second):
        publisher.seed(
            HARBOR, f"{bound['commit']}.delivery", layout_image(bound["record"]["layout"])
        )
    other = "keroack/following"
    with publisher.table.open("a") as table:
        table.write(f"builder {other} {BUILD} none workflow_dispatch {WORKER}\n")
    following = Builds(fake_github, publisher.root, "none", {WORKER: WORKER}, other)
    following.qualify(509, C9)
    following.serve(chain=(C9,))
    builds.serve(chain=(C3, C2))
    if case == "ordinary":
        fake_github.routes[ARTIFACTS_103] = (429, {}, b"")
    elif case == "oversized":
        fake_github.routes[f"/repos/{BUILDER}/actions/artifacts/1030/zip"] = (
            429,
            {},
            bytes(1048577),
        )
    else:
        fake_github.storage_routes["/blob/1030"] = (
            403,
            {"retry-after": "60", "Transfer-Encoding": "chunked"},
            bytes(1048577),
        )
    publisher.fresh_pass()
    assert publisher.survey().returncode == 0
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [f"{BUILDER}@{C2}", f"{other}@{C9}"]
    assert [(w["kind"], w["set"]) for w in document["words"]] == [("refused", None)]
    start = len(publisher.calls())
    assert imported(publisher)["imported"] == [f"{BUILDER}@{C2}", f"{other}@{C9}"]
    assert not [c for c in writes(publisher, start) if c[-1].endswith(f":{C3}")]
    result, delivered = mirrored(publisher)
    assert result.returncode == 1
    assert delivered["delivered"] == [f"{BUILDER}@{C2}", f"{other}@{C9}"]
    assert result.stdout == f"delivery of {PROJECT}: 2 delivered, 1 refused, 0 held, 0 stale\n"
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None


def mirrored(publisher: Publisher) -> tuple[CompletedProcess[str], dict[str, Any]]:
    result = publisher.mirror()
    assert (publisher.work / "mirror.json").is_file(), result.stderr
    return result, publisher.document("mirror")


def full_pass(publisher: Publisher, github: GitHub) -> tuple[CompletedProcess[str], dict[str, Any]]:
    assert publisher.survey().returncode == 0
    fetched(publisher, github)
    imported(publisher)
    return mirrored(publisher)


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("reader", "scheme"), [("private", "https"), ("public QQ==", "https"), ("private", "http")]
)
def test_the_pass_delivers_a_bound_set_once_a_reader_can_pull_it(
    publisher: Publisher, fake_github: GitHub, reader: str, scheme: str
) -> None:
    prepare_import(publisher, fake_github, two=True, reader=reader, scheme=scheme)
    bound = publisher.document("fetch")["sets"][0]
    imported(publisher)
    shutil.rmtree(publisher.work / "fetch")
    start = len(publisher.calls())
    result, document = mirrored(publisher)
    assert result.returncode == 0, result.stderr
    assert result.stdout == f"delivery of {PROJECT}: 1 delivered, 0 refused, 0 held, 0 stale\n"
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    assert words(document, "delivered") == [
        f"{BUILDER}@{C3}: delivered, {HARBOR}/{PROJECT}/{m['name']}@{m['digest']} "
        f"and its record {bound['record']['digest']} at both registries"
        for m in bound["members"]
    ]
    copied = writes(publisher, start)
    assert [c[-1].endswith(".delivery") for c in copied] == [False, False, True, True]
    for call in copied:
        assert call[-2].startswith(f"docker://{HARBOR}/")
        assert "@sha256:" in call[-2]
        assert "--src-no-creds" in call
        assert call[call.index("--dest-authfile") + 1] == str(publisher.authfiles["ghcr.io"])
        assert "--all" in call
        assert "--preserve-digests" in call
    pulls = [c for c in publisher.calls()[start:] if c[0] == "copy" and c[-1].startswith("oci:")]
    member_pulls = [call for call in pulls if not call[-2].endswith(bound["record"]["digest"])]
    record_pulls = [call for call in pulls if call[-2].endswith(bound["record"]["digest"])]
    assert len(member_pulls) == 4
    assert len(record_pulls) == 4
    for call in pulls:
        if call[-2].startswith(f"docker://{HARBOR}"):
            assert "--src-no-creds" in call
        elif reader == "private":
            assert call[call.index("--src-authfile") + 1] == str(publisher.authfiles["ghcr.io"])
        else:
            assert "--src-registry-token" in call
            assert call[call.index("--src-registry-token") + 1] == "QQ=="
            assert "--src-authfile" not in call
    if reader.startswith("public "):
        inspections = [c for c in publisher.calls()[start:] if "--registry-token" in c]
        assert len(inspections) == 4
        assert all("--authfile" not in c for c in inspections)
    for m in bound["members"]:
        assert publisher.tag("ghcr.io", C3, m["name"]) == m["digest"]
        assert publisher.tag("ghcr.io", f"{C3}.delivery", m["name"]) == bound["record"]["digest"]
    checks = publisher.work / "mirror/check"
    assert not list(checks.rglob("index.json"))
    calls = publisher.calls()[start:]
    last_reader = max(i for i, c in enumerate(calls) if c in member_pulls)
    first_record = min(
        i for i, c in enumerate(calls) if c in copied and c[-1].endswith(".delivery")
    )
    assert last_reader < first_record
    for call in record_pulls:
        if call[-2].startswith(f"docker://{HARBOR}"):
            assert calls.index(call) < first_record
        else:
            repository = call[-2].split("@", 1)[0]
            write = next(c for c in copied if c[-1] == f"{repository}:{C3}.delivery")
            assert calls.index(write) < calls.index(call)
    for call in calls:
        expected = (
            ["--src-tls-verify=false", "--dest-tls-verify=false"]
            if call[0] == "copy"
            else ["--tls-verify=false"]
        )
        if scheme == "http":
            assert call[1 : 1 + len(expected)] == expected
        else:
            assert not any("tls-verify" in a for a in call)


@pytest.mark.heavy
def test_the_pass_run_again_writes_nothing(publisher: Publisher, fake_github: GitHub) -> None:
    prepare_import(publisher, fake_github, two=True)
    imported(publisher)
    assert mirrored(publisher)[0].returncode == 0
    publisher.fresh_pass()
    start = len(publisher.calls())
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 0, result.stderr
    assert document["delivered"] == []
    assert writes(publisher, start) == []
    assert publisher.document("fetch")["sets"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["different member", "no bound run"])
def test_a_planted_record_never_reaches_the_mirror(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    builds = prepare_import(publisher, fake_github)
    bound = publisher.document("fetch")["sets"][0]
    publisher.seed(HARBOR, f"{C3}.delivery", layout_image(bound["record"]["layout"]))
    if case == "different member":
        publisher.seed(HARBOR, C3, oci_image(layer=b"planted"))
    else:
        builds.runs[BUILD].clear()
        builds.serve(chain=(C3,))
    publisher.fresh_pass()
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 1
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None
    assert document["delivered"] == []
    text = "\n".join(words(publisher.document("fetch"), "held"))
    assert (
        "and run 103 built" if case == "different member" else f"no bound run of {BUILD}"
    ) in text


@pytest.mark.heavy
def test_the_mirror_is_never_copied_into_harbor(publisher: Publisher, fake_github: GitHub) -> None:
    publisher.seed("ghcr.io", C3, oci_image(layer=b"mirror only"))
    builds = Builds(fake_github, publisher.root, "none")
    builds.serve(chain=(C3,))
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 1
    assert "Harbor does not list it" in "\n".join(words(publisher.document("survey"), "held"))
    assert writes(publisher) == []
    assert publisher.tag(HARBOR, C3) is None
    assert document["delivered"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("when", ["before mirror", "after copy"])
def test_a_differing_mirror_tag_is_held_and_nothing_is_written(
    publisher: Publisher, fake_github: GitHub, when: str
) -> None:
    prepare_import(publisher, fake_github, two=True)
    bound = publisher.document("fetch")["sets"][0]
    imported(publisher)
    (publisher.registries / "ghcr.io/immutable").unlink()
    changed = publisher.seed(
        "ghcr.io", C3 if when == "before mirror" else "fixture-other", oci_image(layer=b"different")
    )
    if when == "after copy":
        publisher.skopeo_control(after_copy={f"docker://{MIRROR_IMAGE}:{C3}": changed})
    start = len(publisher.calls())
    result, document = mirrored(publisher)
    assert result.returncode == 1
    assert result.stdout == f"delivery of {PROJECT}: 0 delivered, 0 refused, 1 held, 0 stale\n"
    assert document["delivered"] == []
    assert words(document, "held") == [
        f"{HARBOR_IMAGE}:{C3} is {bound['members'][0]['digest']} in Harbor and {changed} "
        "in the mirror: held, nothing written; an operator decides which digest stands "
        "and deletes the tag at the other registry"
    ]
    assert len(writes(publisher, start)) == (0 if when == "before mirror" else 1)
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None


@pytest.mark.heavy
def test_a_mirror_refusal_leaves_the_set_undelivered(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github)
    imported(publisher)
    publisher.skopeo_control(copy_failure_destination=f"docker://{MIRROR_IMAGE}:{C3}")
    result, document = mirrored(publisher)
    assert result.returncode == 1
    assert words(document, "refused") == [
        f"the mirror refused {MIRROR_IMAGE} (fixture copy refused): "
        "Harbor holds it, the set is not delivered"
    ]
    assert document["delivered"] == []
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None


@pytest.mark.heavy
def test_a_set_interrupted_after_import_is_delivered_by_the_next_pass(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github, two=True)
    original = publisher.document("fetch")["sets"][0]["record"]["digest"]
    imported(publisher)
    publisher.fresh_pass()
    start = len(publisher.calls())
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 0, result.stderr
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    assert publisher.document("fetch")["sets"][0]["record"]["layout"].startswith(
        str(publisher.work / "survey/pull")
    )
    assert all("ghcr.io" in c[-1] for c in writes(publisher, start))
    assert publisher.tag("ghcr.io", f"{C3}.delivery", WORKER) == original


@pytest.fixture
def pending_before_candidate(publisher: Publisher, fake_github: GitHub) -> None:
    builds = Builds(fake_github, publisher.root, "none")
    builds.qualify(102, C2)
    builds.serve(chain=(C2, C1))
    publisher.skopeo_control(copy_failure_destination=f"docker://{MIRROR_IMAGE}:{C2}")
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 1
    assert document["delivered"] == []
    assert publisher.tag(HARBOR, f"{C2}.delivery") is not None
    builds.qualify(103, C3)
    builds.serve()
    publisher.fresh_pass()


@pytest.mark.heavy
@pytest.mark.usefixtures("pending_before_candidate")
@pytest.mark.parametrize("case", ["a pending set before a candidate", "two pending sets"])
def test_mirror_leaves_a_builders_newer_sets_until_its_older_set_is_delivered(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    if case == "two pending sets":
        assert publisher.survey().returncode == 0
        fetched(publisher, fake_github)
        imported(publisher)
        publisher.fresh_pass()

    result, document = full_pass(publisher, fake_github)
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None
    assert publisher.tag("ghcr.io", C3) is None
    assert result.returncode == 1
    assert words(document, "notice") == [
        f"{BUILDER}@{C3}: left for the next pass behind {BUILDER}@{C2}, which was not delivered"
    ]

    publisher.skopeo_control(copy_failure_destination=None)
    publisher.fresh_pass()
    result, document = full_pass(publisher, fake_github)
    assert document["delivered"] == [f"{BUILDER}@{C2}", f"{BUILDER}@{C3}"]
    assert not words(publisher.document("fetch"), "held")
    assert result.returncode == 0, result.stderr


@pytest.mark.heavy
@pytest.mark.usefixtures("pending_before_candidate")
@pytest.mark.parametrize("case", ["held at import", "held at the mirror", "fenced"])
def test_mirror_leaves_nothing_behind_a_held_or_fenced_set(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    assert publisher.survey().returncode == 0
    fetch = fetched(publisher, fake_github)
    if case == "held at import":
        publisher.seed(HARBOR, C2, oci_image(layer=b"another digest"))
    import_document = imported(publisher)
    if case == "held at the mirror":
        publisher.seed("ghcr.io", C2, oci_image(layer=b"another digest"))
    elif case == "fenced":
        fetch["sets"][0]["members"] = []
        (publisher.work / "fetch.json").write_text(json.dumps(fetch))

    result, document = mirrored(publisher)
    assert result.returncode == 1
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    assert not words(document, "notice")
    kind = "refused" if case == "fenced" else "held"
    step = import_document if case == "held at import" else document
    assert [w["set"] for w in step["words"] if w["kind"] == kind] == [f"{BUILDER}@{C2}"]


@pytest.mark.heavy
@pytest.mark.usefixtures("pending_before_candidate")
def test_mirror_leaves_newer_sets_only_of_the_builder_whose_import_failed(
    publisher: Publisher, fake_github: GitHub
) -> None:
    other = "keroack/following"
    with publisher.table.open("a") as table:
        table.write(f"builder {other} {BUILD} none workflow_dispatch {WORKER}\n")
    following = Builds(fake_github, publisher.root, "none", {WORKER: WORKER}, other)
    following.qualify(509, C9)
    following.serve(chain=(C9,))
    assert publisher.survey().returncode == 0
    fetched(publisher, fake_github)
    publisher.skopeo_control(inspect_failure=f"docker://{HARBOR_IMAGE}:{C2}")
    assert imported(publisher)["imported"] == [f"{BUILDER}@{C3}", f"{other}@{C9}"]

    result, document = mirrored(publisher)
    assert document["delivered"] == [f"{other}@{C9}"]
    assert result.returncode == 1
    assert words(document, "notice") == [
        f"{BUILDER}@{C3}: left for the next pass behind {BUILDER}@{C2}, which was not delivered"
    ]


@pytest.mark.heavy
def test_the_pass_counts_a_rate_limit_as_refused(publisher: Publisher, fake_github: GitHub) -> None:
    fake_github.routes[f"/repos/{BUILDER}/branches/main"] = (429, {}, b"")
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 1
    assert result.stdout == f"delivery of {PROJECT}: 0 delivered, 1 refused, 0 held, 0 stale\n"
    assert publisher.document("fetch")["words"][0]["set"] is None
    assert document["words"] == []


@pytest.mark.heavy
def test_the_pass_counts_staleness_without_holding_the_set(
    publisher: Publisher, fake_github: GitHub
) -> None:
    publisher.write_table(stale_after=1)
    builds = Builds(fake_github, publisher.root, "none")
    builds.qualify(103, C3, age=120)
    builds.serve(chain=(C3,))
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 1
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    assert result.stdout == f"delivery of {PROJECT}: 1 delivered, 0 refused, 0 held, 1 stale\n"


def oci_index(*images: Image, transform: Callable[[bytes], bytes] | None = None) -> Image:
    root = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": INDEX,
            "manifests": [descriptor(MANIFEST, m) for m, _ in images],
        }
    ).encode()
    if transform:
        root = transform(root)
    return root, {digest(root): root} | {
        d: data for _, blobs in images for d, data in blobs.items()
    }


def dual_index(case: str = "complete") -> Image:
    arm_layer = (
        b"arm64" if case in {"config platform", "missing layer", "unavailable layer"} else b"shared"
    )
    arm = oci_image(
        platform=("linux", "amd64" if case == "config platform" else "arm64"),
        layer=arm_layer,
        config_extra=None if case == "config platform" else {"variant": "v8"},
        layer_extra={"size": 999} if case == "shared layer size" else None,
    )
    amd = oci_image(layer=b"shared")

    def configure(body: bytes) -> bytes:
        index = json.loads(body)
        first, second = index["manifests"]
        first["platform"] = {"os": "linux", "architecture": "arm64", "variant": "v8"}
        second["platform"] = {"os": "linux", "architecture": "amd64"}
        match case:
            case "child size":
                first["size"] += 1
            case "nested index":
                first["mediaType"] = INDEX
            case "external descriptor":
                first["urls"] = ["https://example.test/manifest"]
            case "duplicate platform":
                second["platform"] = first["platform"]
            case "unsupported variant":
                first["platform"]["variant"] = "v9"
            case "partial index":
                index["manifests"].pop()
            case _:
                pass
        index["annotations"] = {"fixture": "arm64 comes first"}
        if case == "root source":
            index["annotations"]["org.opencontainers.image.source"] = (
                "https://github.com/keroack/core"
            )
        return json.dumps(index, indent=2).encode() + b"\n"

    root, blobs = oci_index(arm, amd, transform=configure)
    match case:
        case "missing child":
            del blobs[digest(arm[0])]
        case "missing layer":
            del blobs[digest(arm_layer)]
        case _:
            pass
    return root, blobs


def offline_delivery_routes(publisher: Publisher, github: GitHub) -> None:
    routes = {}
    for path, (status, headers, body) in github.routes.items():
        if status == 302:
            status, headers, body = 200, {}, github.blobs[headers["Location"].rsplit("/", 1)[-1]]
        routes[path] = [status, headers, base64.b64encode(body).decode()]
    (publisher.root / "bin/github.json").write_text(json.dumps(routes))
    make_executable(
        publisher.root / "bin/curl",
        r"""#!/usr/bin/env python3
import base64
import json
import sys
from pathlib import Path
from urllib.parse import urlsplit

assert "fixture-read-token" in sys.stdin.read()
routes = json.loads(Path(__file__).with_name("github.json").read_text())
request = urlsplit(sys.argv[-1])
assert request.hostname == "api.github.com"
fallback = routes.get(request.path, (404, {}, ""))
status, headers, body = routes.get(request.path + "?" + request.query, fallback)
Path(sys.argv[sys.argv.index("-o") + 1]).write_bytes(base64.b64decode(body))
print(status, "", "", headers.get("Link", ""), sep="\n")
""",
    )


def dual_receipt(
    commit: str, target: str, name: str, image: Image, archive: bytes
) -> dict[str, Any]:
    children = {
        "linux/" + leaf["platform"]["architecture"]: leaf["digest"]
        for leaf in json.loads(image[0])["manifests"]
    }
    seal = {
        "digest": digest(image[0]),
        "sha256": digest(archive).removeprefix("sha256:"),
        "children": children,
    }
    receipt = {
        "schema": 1,
        "source_commit": commit,
        "git_ref": "refs/heads/main",
        "images": {
            target: {
                "repository": f"{HARBOR}/{PROJECT}/{name}",
                "container_client": "remote",
                "source": "built",
                "published": False,
                "digest": None,
                "reference": None,
                "platforms": ["linux/amd64", "linux/arm64"],
            }
        },
        "export": {"buildkit": "v0.34.2", "archives": {target: seal}},
    }
    return receipt


def attach_dual_receipt(
    builds: Builds, run: int, commit: str, target: str, image: Image, archive: bytes
) -> None:
    builds.descriptor["images"][target]["platforms"] = ["linux/amd64", "linux/arm64"]
    builds.artifacts[run] = [
        (row, data) for row, data in builds.artifacts[run] if row["name"] != "images-receipt.json"
    ]
    receipt = dual_receipt(commit, target, builds.targets[target], image, archive)
    builds.artifact(run, run * 10 + 1, commit, "images-receipt.json", json.dumps(receipt).encode())


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case",
    [
        "complete",
        "scoped",
        "missing receipt",
        "early receipt",
        "duplicate receipt",
        "missing child seal",
        "wrong child seal",
        "wrong archive seal",
        "wrong root seal",
        "duplicate receipt key",
        "wrong commit",
        "legacy policy",
        "legacy receipt",
        "legacy descriptor",
        "duplicate tar child",
        "failed tar extraction",
    ],
)
def test_declared_dual_intake_requires_matching_same_attempt_receipt(
    publisher: Publisher, case: str
) -> None:
    if case != "legacy policy":
        with publisher.table.open("a") as table:
            table.write(f"profile {NAME} dual\n")
    github = GitHub("https://api.github.com", "https://artifact.example.test")
    builds = Builds(github, publisher.root, "none")
    if case != "legacy descriptor":
        builds.descriptor["images"][NAME]["platforms"] = ["linux/amd64", "linux/arm64"]
    scope = {
        "gitlink": "third_party/acme/sdk",
        "path": "contracts/product/python",
        "tree": "1" * 40,
    }
    if case == "scoped":
        builds.descriptor["images"][NAME]["build_paths"].append(
            {
                "gitlink": scope["gitlink"],
                "directories": [{"path": scope["path"], "tree": scope["tree"]}],
            }
        )
    image = dual_index()
    archive: dict[str, Any] = {"rooted_image": image}
    if case == "duplicate tar child":
        arm = json.loads(image[0])["manifests"][0]["digest"]
        archive["duplicate"] = f"blobs/sha256/{arm[7:]}"
    if case == "failed tar extraction":
        fail_tar_after_extraction(publisher.root / "bin")
    builds.qualify(103, C3, archive=archive)
    builds.artifacts[103] = [
        (listed, data)
        for listed, data in builds.artifacts[103]
        if listed["name"] != "images-receipt.json"
    ]
    receipt = dual_receipt(C3, NAME, NAME, image, builds.archives[103])
    if case == "scoped":
        receipt["images"][NAME]["scoped_inputs"] = [
            {**scope, "repository": "acme/sdk", "commit": "2" * 40}
        ]
    seal = receipt["export"]["archives"][NAME]
    children = seal["children"]
    if case == "missing child seal":
        del children["linux/arm64"]
    elif case == "wrong child seal":
        children["linux/arm64"] = ANOTHER
    elif case == "wrong archive seal":
        seal["sha256"] = ANOTHER.removeprefix("sha256:")
    elif case == "wrong root seal":
        seal["digest"] = ANOTHER
    elif case == "wrong commit":
        receipt["source_commit"] = C2
    elif case == "legacy receipt":
        receipt = {"schema": 1, "source_commit": C3}
    if case not in {"missing receipt", "legacy descriptor"}:
        data = json.dumps(receipt).encode()
        if case == "duplicate receipt key":
            data = b'{"source_commit": 1, ' + data[1:]
        changes = {"created_at": github.stamp(360)} if case == "early receipt" else {}
        builds.artifact(103, 1031, C3, "images-receipt.json", data, **changes)
        if case == "duplicate receipt":
            builds.artifact(103, 1032, C3, "images-receipt.json", data)
    builds.serve(chain=(C3,))
    offline_delivery_routes(publisher, github)
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    document = fetched(publisher, github)
    if case in {"complete", "scoped"}:
        (bound,) = document["sets"]
        (member,) = bound["members"]
        assert member["digest"] == digest(image[0])
        assert layout_image(member["layout"]) == image
        assert not words(document, "refused")
    else:
        assert document["sets"] == []
        reason = {
            "legacy policy": "disagrees with the trusted image profile",
            "legacy descriptor": "disagrees with the trusted image profile",
            "duplicate tar child": "repeats the tar path",
            "failed tar extraction": "tar extraction failed",
        }.get(case, "same-attempt producer receipt")
        assert any(reason in message for message in words(document, "refused"))


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("first", "second", "selected"),
    [
        ("archive", "complete", 104),
        ("duplicate receipt", "complete", 104),
        ("mixed-size duplicate receipt", "complete", 104),
        ("mixed-size duplicate receipt", None, None),
        ("oversized receipt", "complete", 104),
        ("bad receipt digest", "complete", 104),
        ("bad archive digest", "complete", 104),
        ("oversized archive", "complete", 104),
        ("complete", "complete", 103),
        ("archive", "receipt", None),
    ],
)
def test_dual_intake_selects_the_first_whole_attempt(
    publisher: Publisher, first: str, second: str | None, selected: int | None
) -> None:
    with publisher.table.open("a") as table:
        table.write(f"profile {NAME} dual\n")
    github = GitHub("https://api.github.com", "https://artifact.example.test")
    builds = Builds(github, publisher.root, "none")
    builds.descriptor["images"][NAME]["platforms"] = ["linux/amd64", "linux/arm64"]
    image = dual_index()
    # GitHub lists the higher run ID first here. Selection uses the admitted run order.
    for run, scope in ((104, second), (103, first)):
        if scope is None:
            continue
        artifact = (
            {"digest": None}
            if scope == "bad archive digest"
            else {"size_in_bytes": 1048577}
            if scope == "oversized archive"
            else {}
        )
        builds.qualify(run, C3, archive={"rooted_image": image}, artifact=artifact)
        builds.artifacts[run] = [
            (row, data)
            for row, data in builds.artifacts[run]
            if row["name"] == f"{NAME}.oci.tar" and scope != "receipt"
        ]
        if scope != "archive":
            payload = json.dumps(dual_receipt(C3, NAME, NAME, image, builds.archives[run])).encode()
            metadata = {"digest": "no seal"} if scope == "bad receipt digest" else {}
            if scope == "oversized receipt":
                payload = payload.ljust(1048577, b" ")
            builds.artifact(run, run * 10 + 1, C3, "images-receipt.json", payload, **metadata)
            if scope in {"duplicate receipt", "mixed-size duplicate receipt"}:
                duplicate = (
                    payload.ljust(1048577, b" ") if scope.startswith("mixed-size") else payload
                )
                builds.artifact(run, run * 10 + 2, C3, "images-receipt.json", duplicate)
    builds.serve(chain=(C3,))
    offline_delivery_routes(publisher, github)
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    document = fetched(publisher, github)
    if selected is None:
        assert document["sets"] == []
        assert any("same-attempt producer receipt" in text for text in words(document, "refused"))
        return
    assert len(document["sets"]) == 1, document["words"]
    (bound,) = document["sets"]
    assert bound["run"] == selected
    record, _ = layout_image(bound["record"]["layout"])
    statement = json.loads(
        blob_of(Path(bound["record"]["layout"]), json.loads(record)["layers"][0])
    )
    assert statement["images"][0]["artifact"]["id"] == selected * 10
    assert statement["receipt"]["artifact"] == selected * 10 + 1


@pytest.mark.heavy
@pytest.mark.parametrize("receipt", ["bounded", "absent", "mixed-size duplicate"])
def test_single_intake_preserves_optional_legacy_receipt(
    publisher: Publisher, receipt: str
) -> None:
    github = GitHub("https://api.github.com", "https://artifact.example.test")
    builds = Builds(github, publisher.root, "none")
    builds.qualify(104, C3)
    builds.qualify(103, C3)
    if receipt == "absent":
        builds.artifacts[103] = [builds.artifacts[103][0]]
    elif receipt == "mixed-size duplicate":
        builds.artifact(
            103, 1032, C3, "images-receipt.json", builds.receipts[103].ljust(1048577, b" ")
        )
    builds.serve(chain=(C3,))
    offline_delivery_routes(publisher, github)
    assert publisher.survey().returncode == 0
    (bound,) = fetched(publisher, github)["sets"]
    (member,) = bound["members"]
    assert bound["run"] == 103
    assert member["digest"] == builds.roots[103]
    record, _ = layout_image(bound["record"]["layout"])
    layers = json.loads(record)["layers"]
    statement = json.loads(blob_of(Path(bound["record"]["layout"]), layers[0]))
    if receipt != "absent":
        assert statement["receipt"] == {"artifact": 1031, "digest": digest(builds.receipts[103])}
        assert blob_of(Path(bound["record"]["layout"]), layers[1]) == builds.receipts[103]
    else:
        assert statement["receipt"] is None
        assert len(layers) == 1


@pytest.mark.heavy
@pytest.mark.parametrize("name", [NAME, "unknown"])
def test_dual_profile_requires_one_owned_name(publisher: Publisher, name: str) -> None:
    with publisher.table.open("a") as table:
        table.write(f"profile {name} dual\n" * (2 if name == NAME else 1))
    result = publisher.survey()
    assert result.returncode == 1
    reason = f"for {name} twice" if name == NAME else f"for unowned {name}"
    assert f"names a profile {reason}" in result.stderr
    assert publisher.calls() == []


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "fault"),
    [
        ("complete", ""),
        ("legacy policy", "disagrees with the trusted image profile"),
        ("legacy archive", "the manifest is not an OCI image manifest"),
        ("missing child", "is missing"),
        ("missing layer", "is missing"),
        ("config platform", "its platform is linux/amd64"),
        ("root source", "its configuration links it to https://github.com/keroack/core"),
        ("child size", "bytes, not"),
        ("shared layer size", "conflicting descriptors"),
        ("nested index", "two runnable"),
        ("external descriptor", "external URLs"),
        ("duplicate platform", "two runnable"),
        ("unsupported variant", "two runnable"),
        ("partial index", "two runnable"),
    ],
)
def test_receive_binds_the_trusted_dual_profile_and_exact_closure(
    publisher: Publisher, case: str, fault: str
) -> None:
    if case != "legacy policy":
        with publisher.table.open("a") as table:
            table.write(f"profile {NAME} dual\n")
    image = dual_index(case)
    github = GitHub("https://api.github.com", "https://artifact.example.test")
    builds = Builds(github, publisher.root, "none")
    builds.qualify(103, C3, archive=None if case == "legacy archive" else {"rooted_image": image})
    attach_dual_receipt(builds, 103, C3, NAME, image, builds.archives[103])
    builds.serve(chain=(C3,))
    offline_delivery_routes(publisher, github)
    survey = publisher.survey()
    assert survey.returncode == 0, survey.stderr
    document = fetched(publisher, github)
    if fault:
        assert document["sets"] == []
        assert any(fault in message for message in words(document, "refused"))
        return
    assert len(document["sets"]) == 1, document["words"]
    (bound,) = document["sets"]
    (member,) = bound["members"]
    assert member["digest"] == digest(image[0])
    assert layout_image(member["layout"]) == image
    imported(publisher)
    result, outcome = mirrored(publisher)
    assert result.returncode == 0, result.stderr
    assert outcome["delivered"] == [f"{BUILDER}@{C3}"]
    for host in (HARBOR, "ghcr.io"):
        assert publisher.tag(host, C3) == digest(image[0])
        assert publisher.tag(host, f"{C3}.delivery") == bound["record"]["digest"]
        for seal, data in image[1].items():
            assert (publisher.registries / host / "blobs" / seal[7:]).read_bytes() == data


@pytest.mark.heavy
@pytest.mark.parametrize("broken", [None, "ghcr.io", HARBOR, "copy layout", "restore write"])
def test_restore_requires_both_dual_leaves_before_the_record(
    publisher: Publisher, broken: str | None
) -> None:
    # Restoration uses an already durable record and the legacy table.
    image = dual_index("unavailable layer")
    root = publisher.seed("ghcr.io", C3, image)
    record = record_image(
        (
            DELIVERY,
            compact({"images": [{"harbor": f"{HARBOR_IMAGE}:{C3}", "digest": root}]}).encode(),
        )
    )
    record_root = publisher.seed("ghcr.io", f"{C3}.delivery", record)
    if broken == HARBOR:
        publisher.seed(HARBOR, C3, image)
    if broken in {"ghcr.io", HARBOR}:
        unavailable = publisher.registries / broken / "lost"
        unavailable.mkdir()
        (unavailable / digest(b"arm64")[7:]).touch()
    elif broken == "copy layout":
        publisher.skopeo_control(omit_oci_blob={"ghcr.io": digest(b"arm64")})
    elif broken == "restore write":
        publisher.skopeo_control(omit_registry_blob={HARBOR: digest(b"arm64")})
    result = publisher.survey("--restore")
    assert result.returncode == 0, result.stderr
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    if broken:
        assert result.returncode == 1, result.stderr
        assert publisher.tag(HARBOR, f"{C3}.delivery") is None
        assert not [call for call in writes(publisher, start) if call[-1].endswith(".delivery")]
        if broken == "restore write":
            assert all(
                f"{HARBOR_IMAGE}:{C3}: restored" not in text
                for text in words(publisher.document("import"), "notice")
            )
        return
    assert result.returncode == 0, result.stderr
    assert publisher.tag(HARBOR, C3) == root
    assert publisher.tag(HARBOR, f"{C3}.delivery") == record_root
    assert [call[-1] for call in writes(publisher, start)] == [
        f"docker://{HARBOR_IMAGE}:{C3}",
        f"docker://{HARBOR_IMAGE}:{C3}.delivery",
    ]
    (pull,) = [
        call
        for call in publisher.calls()[:start]
        if call[0] == "copy" and call[-2] == f"docker://{MIRROR_IMAGE}@{root}"
    ]
    assert "--all" in pull
    assert "--preserve-digests" in pull
    for seal, data in image[1].items():
        assert (publisher.registries / HARBOR / "blobs" / seal[7:]).read_bytes() == data


@pytest.mark.heavy
@pytest.mark.parametrize("host", [HARBOR, "ghcr.io"])
def test_mirror_refuses_a_successful_copy_without_a_complete_dual_layout(
    publisher: Publisher, host: str
) -> None:
    with publisher.table.open("a") as table:
        table.write(f"profile {NAME} dual\n")
    image = dual_index("unavailable layer")
    github = GitHub("https://api.github.com", "https://artifact.example.test")
    builds = Builds(github, publisher.root, "none")
    builds.qualify(103, C3, archive={"rooted_image": image})
    attach_dual_receipt(builds, 103, C3, NAME, image, builds.archives[103])
    builds.serve(chain=(C3,))
    offline_delivery_routes(publisher, github)
    assert publisher.survey().returncode == 0
    assert fetched(publisher, github)["sets"]
    imported(publisher)
    publisher.skopeo_control(omit_oci_blob={host: digest(b"arm64")})
    result, outcome = mirrored(publisher)
    assert result.returncode == 1, result.stderr
    assert outcome["delivered"] == []
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None
    assert any(f"blob {digest(b'arm64')} is missing" in message for message in words(outcome))


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "fault"),
    [
        ("complete", "bytes, over 1000"),
        ("child size", "bytes, not"),
        ("config platform", "its platform is linux/amd64"),
        ("shared layer size", "conflicting descriptors"),
    ],
)
def test_restore_bounds_dual_metadata_before_the_copy_tool_moves_layers(
    publisher: Publisher, case: str, fault: str
) -> None:
    publisher.write_table(max_archive_bytes=1000 if case == "complete" else 1048576)
    publisher.seed("ghcr.io", C3, dual_index(case))
    result = publisher.survey("--restore")
    assert result.returncode == 0, result.stderr
    survey = publisher.document("survey")
    assert survey["restores"] == []
    assert any(fault in message for message in words(survey, "refused"))
    assert not [call for call in publisher.calls() if call[0] == "copy"]


@pytest.mark.heavy
def test_a_pass_cannot_repair_a_lost_record_while_a_dual_leaf_is_missing(
    publisher: Publisher, fake_github: GitHub
) -> None:
    image = dual_index("unavailable layer")
    root = publisher.seed(HARBOR, C3, image)
    publisher.seed("ghcr.io", C3, image)
    record = record_image(
        (
            DELIVERY,
            compact({"images": [{"harbor": f"{HARBOR_IMAGE}:{C3}", "digest": root}]}).encode(),
        )
    )
    publisher.seed(HARBOR, f"{C3}.delivery", record, lost=True)
    publisher.seed("ghcr.io", f"{C3}.delivery", record)
    (publisher.registries / HARBOR / "lost" / digest(b"arm64")[7:]).touch()
    Builds(fake_github, publisher.root, "none").serve(chain=(C3,))
    assert publisher.survey().returncode == 0
    assert fetched(publisher, fake_github)["sets"] == []
    start = len(publisher.calls())
    outcome = imported(publisher)
    assert any("an anonymous reader cannot pull" in message for message in words(outcome))
    assert not [call for call in writes(publisher, start) if call[-1].endswith(".delivery")]


@pytest.mark.heavy
def test_pending_dual_import_checks_every_member_before_writing_the_sibling_record(
    publisher: Publisher,
) -> None:
    publisher.write_table(names=(NAME, WORKER))
    with publisher.table.open("a") as table:
        table.write(f"profile {WORKER} dual\n")
    github = GitHub("https://api.github.com", "https://artifact.example.test")
    builds = Builds(github, publisher.root, "none", {"api": NAME, "worker": WORKER})
    builds.qualify(103, C3)
    image = dual_index("unavailable layer")
    path = publisher.root / "dual.oci.tar"
    oci_archive(path, rooted_image=image, layer=b"unused")
    builds.artifacts[103] = [
        (row, data) for row, data in builds.artifacts[103] if row["name"] != "worker.oci.tar"
    ]
    builds.artifact(103, 1032, C3, "worker.oci.tar", path.read_bytes())
    attach_dual_receipt(builds, 103, C3, "worker", image, path.read_bytes())
    builds.serve(chain=(C3,))
    offline_delivery_routes(publisher, github)
    assert publisher.survey().returncode == 0
    (first,) = fetched(publisher, github)["sets"]
    for member in first["members"]:
        publisher.seed(HARBOR, C3, layout_image(member["layout"]), name=member["name"])
    root = publisher.seed(HARBOR, f"{C3}.delivery", layout_image(first["record"]["layout"]))
    lost = publisher.registries / HARBOR / "lost"
    lost.mkdir()
    layer = lost / digest(b"arm64")[7:]
    layer.touch()

    publisher.fresh_pass()
    assert publisher.survey().returncode == 0
    (pending,) = fetched(publisher, github)["sets"]
    assert pending["record"]["layout"].startswith(str(publisher.work / "survey/pull"))
    start = len(publisher.calls())
    refused = imported(publisher)
    assert refused["imported"] == []
    assert words(refused, "refused")
    assert writes(publisher, start) == []
    assert publisher.tag(HARBOR, f"{C3}.delivery", WORKER) is None

    layer.unlink()
    publisher.fresh_pass()
    result, outcome = full_pass(publisher, github)
    assert result.returncode == 0, result.stderr
    assert outcome["delivered"] == [f"{BUILDER}@{C3}"]
    for host in (HARBOR, "ghcr.io"):
        assert publisher.tag(host, f"{C3}.delivery", WORKER) == root


@pytest.mark.heavy
def test_a_record_refused_in_survey_fences_its_siblings_but_other_sets_restore(
    publisher: Publisher,
) -> None:
    publisher.write_table(names=(NAME, WORKER))
    for name, commit in ((NAME, C3), (WORKER, C3), (NAME, C2)):
        root = publisher.seed(
            "ghcr.io", commit, oci_image(layer=(name + commit).encode()), name=name
        )
        delivery = compact(
            {"images": [{"harbor": f"{HARBOR}/{PROJECT}/{name}:{commit}", "digest": root}]}
        ).encode()
        record = record_image((DELIVERY, delivery))
        publisher.seed("ghcr.io", f"{commit}.delivery", record, name=name)
        if name == WORKER:
            lost = publisher.registries / "ghcr.io/lost"
            lost.mkdir()
            (lost / digest(delivery)[7:]).touch()
    assert publisher.survey("--restore").returncode == 0
    survey = publisher.document("survey")
    assert any(f"{WORKER}:{C3}.delivery" in msg for msg in words(survey, "refused"))
    result = publisher.import_("--restore")
    assert result.returncode == 1, result.stderr
    assert publisher.tag(HARBOR, f"{C3}.delivery") is None
    assert publisher.tag(HARBOR, f"{C3}.delivery", WORKER) is None
    assert publisher.tag(HARBOR, f"{C2}.delivery") == publisher.tag("ghcr.io", f"{C2}.delivery")


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("host", "failure"), [(HARBOR, "lost"), ("ghcr.io", "lost"), ("ghcr.io", "copied")]
)
@pytest.mark.parametrize("attachment", [DELIVERY, RECEIPT], ids=["delivery", "receipt"])
def test_matching_record_manifests_need_readable_attachments_for_delivery(
    publisher: Publisher, fake_github: GitHub, host: str, failure: str, attachment: str
) -> None:
    prepare_import(publisher, fake_github, two=True)
    (bound,) = publisher.document("fetch")["sets"]
    imported(publisher)
    record = layout_image(bound["record"]["layout"])
    record_root = publisher.seed("ghcr.io", f"{C3}.delivery", record)
    layer = next(
        d["digest"] for d in json.loads(record[0])["layers"] if d["mediaType"] == attachment
    )
    lost = publisher.registries / host / "lost"
    lost.mkdir()
    marker = lost / layer[7:]
    if failure == "lost":
        marker.touch()
    else:
        publisher.skopeo_control(omit_oci_blob={host: layer})
    result, outcome = mirrored(publisher)
    assert result.returncode == 1, result.stderr
    assert outcome["delivered"] == []
    assert any(record_root in text and layer in text for text in words(outcome, "refused"))
    assert publisher.tag(host, f"{C3}.delivery") == record_root

    marker.unlink(missing_ok=True)
    publisher.skopeo_control(omit_oci_blob={})
    publisher.fresh_pass()
    result, outcome = full_pass(publisher, fake_github)
    assert result.returncode == 0, result.stderr
    assert outcome["delivered"] == [f"{BUILDER}@{C3}"]
    assert publisher.tag("ghcr.io", f"{C3}.delivery", WORKER) == record_root


@pytest.mark.heavy
def test_restore_refuses_completion_after_a_copy_omits_the_record_attachment(
    publisher: Publisher,
) -> None:
    root = publisher.seed("ghcr.io", C3, oci_image(layer=b"restored member"))
    delivery = compact({"images": [{"harbor": f"{HARBOR_IMAGE}:{C3}", "digest": root}]}).encode()
    record_root = publisher.seed("ghcr.io", f"{C3}.delivery", record_image((DELIVERY, delivery)))
    publisher.skopeo_control(omit_registry_blob={HARBOR: digest(delivery)})
    assert publisher.survey("--restore").returncode == 0
    result = publisher.import_("--restore")
    assert result.returncode == 1, result.stderr
    assert publisher.tag(HARBOR, f"{C3}.delivery") == record_root
    outcome = publisher.document("import")
    assert any(digest(delivery) in text for text in words(outcome, "refused"))
    assert all(".delivery: restored" not in text for text in words(outcome, "notice"))


@pytest.mark.heavy
@pytest.mark.parametrize("operation", ["publish", "restore"])
def test_a_legacy_manifest_with_an_empty_manifests_field_keeps_its_declared_type(
    publisher: Publisher, fake_github: GitHub, operation: str
) -> None:
    extra: dict[str, Any] = {"manifests": []}
    if operation == "publish":
        builds = Builds(fake_github, publisher.root, "none")
        builds.qualify(103, C3, archive={"manifest_extra": extra})
        builds.serve(chain=(C3,))
        result, outcome = full_pass(publisher, fake_github)
        assert result.returncode == 0, result.stderr
        assert outcome["delivered"] == [f"{BUILDER}@{C3}"]
    else:
        root = publisher.seed("ghcr.io", C3, oci_image(layer=b"legacy", manifest_extra=extra))
        delivery = compact(
            {"images": [{"harbor": f"{HARBOR_IMAGE}:{C3}", "digest": root}]}
        ).encode()
        record = publisher.seed("ghcr.io", f"{C3}.delivery", record_image((DELIVERY, delivery)))
        assert publisher.survey("--restore").returncode == 0
        result = publisher.import_("--restore")
        assert result.returncode == 0, result.stderr
        assert publisher.tag(HARBOR, C3) == root
        assert publisher.tag(HARBOR, f"{C3}.delivery") == record


@pytest.mark.heavy
def test_bounded_restore_counts_a_shared_dual_blob_once_at_the_exact_limit(
    publisher: Publisher,
) -> None:
    image = dual_index()
    size = sum(map(len, image[1].values()))
    publisher.write_table(max_archive_bytes=size)
    root = publisher.seed("ghcr.io", C3, image)
    assert publisher.survey("--restore").returncode == 0
    assert [r["digest"] for r in publisher.document("survey")["restores"]] == [root]
    result = publisher.import_("--restore")
    assert result.returncode == 0, result.stderr
    assert publisher.tag(HARBOR, C3) == root


GENERIC_MIRROR = {
    **GENERIC_CONFIGS,
    "a repeated manifest key": (
        oci_image(layer=b"generic", manifest_transform=lambda d: b'{"layers":[],' + d[1:]),
        "its manifest is not one JSON object",
    ),
    "a non-object manifest": (
        (b"[]", {digest(b"[]"): b"[]"}),
        "its manifest is not one JSON object",
    ),
    "another manifest case": (
        oci_image(layer=b"generic", manifest_extra={"Layers": []}),
        'its manifest has the key "Layers", an OCI field in another case',
    ),
    "a repeated index": (
        oci_index(oci_image(layer=b"generic"), transform=lambda d: b'{"manifests":[],' + d[1:]),
        "its manifest is not one JSON object",
    ),
    "a case-conflicting index": (
        oci_index(oci_image(layer=b"generic"), transform=lambda d: b'{"Manifests":[],' + d[1:]),
        'its manifest has the key "Manifests", an OCI field in another case',
    ),
    "a repeated child manifest": (
        oci_index(
            oci_image(layer=b"generic", manifest_transform=lambda d: b'{"layers":[],' + d[1:])
        ),
        "its manifest is not one JSON object",
    ),
    "a repeated child config": (
        oci_index(oci_image(layer=b"generic", config_transform=repeated_configuration)),
        "its config is not one JSON object",
    ),
    "an empty record config": (record_image((DELIVERY, b"{}")), None),
    "an index of two platforms": (
        oci_index(
            oci_image(layer=b"amd64"), oci_image(layer=b"arm64", platform=("linux", "arm64"))
        ),
        None,
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", GENERIC_MIRROR)
def test_mirror_checks_generic_documents_the_survey_only_listed(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    image, fault = GENERIC_MIRROR[case]
    root = publisher.seed(HARBOR, "latest", image)
    builds = Builds(fake_github, publisher.root, "none")
    builds.serve(chain=(C3,))
    assert publisher.survey().returncode == 0
    assert publisher.document("survey")["repositories"][NAME]["harbor"] == {"latest": root}
    assert not [c for c in publisher.calls() if c[0] == "copy" or "--config" in c]
    fetched(publisher, fake_github)
    imported(publisher)
    start = len(publisher.calls())
    result, document = mirrored(publisher)
    if fault:
        assert publisher.tag("ghcr.io", "latest") is None
        assert writes(publisher, start) == []
        assert result.returncode == 1
        assert words(document, "refused") == [
            f"{HARBOR_IMAGE}:latest: {fault}, outside the bounds a restore may copy: refused"
        ]
    else:
        assert result.returncode == 0, result.stderr
        assert publisher.tag("ghcr.io", "latest") == root
        assert (publisher.registries / "ghcr.io/blobs" / root[7:]).read_bytes() == image[0]
        for d, data in image[1].items():
            assert (publisher.registries / "ghcr.io/blobs" / d[7:]).read_bytes() == data
        assert document["words"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("host", [HARBOR, "ghcr.io"])
def test_mirror_requires_every_members_blobs_before_any_record(
    publisher: Publisher, fake_github: GitHub, host: str
) -> None:
    prepare_import(publisher, fake_github, two=True)
    bound = publisher.document("fetch")["sets"][0]
    imported(publisher)
    for member in bound["members"]:
        publisher.seed("ghcr.io", C3, layout_image(member["layout"]), name=member["name"])
    member = bound["members"][1]
    image = layout_image(member["layout"])
    layer = json.loads(image[0])["layers"][0]["digest"]
    lost = publisher.registries / host / "lost"
    lost.mkdir(exist_ok=True)
    (lost / layer[7:]).write_text("")
    result, document = mirrored(publisher)
    assert result.returncode == 1
    side = "Harbor" if host == HARBOR else "the mirror"
    who = "a reader" if host == HARBOR else "the publisher"
    assert words(document, "refused") == [
        f"{BUILDER}@{C3} {HARBOR}/{PROJECT}/{WORKER}@{member['digest']}: "
        f"{who} cannot pull it from {side} (Error copying blob {layer}: "
        "blob unknown to registry): the set is not delivered"
    ]
    assert document["delivered"] == []
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None
    assert publisher.tag("ghcr.io", f"{C3}.delivery", WORKER) is None
    assert not list((publisher.work / "mirror/check").rglob("index.json"))


@pytest.mark.heavy
@pytest.mark.parametrize("record", [False, True], ids=["member", "later record"])
def test_mirror_checks_the_record_at_every_member_repository(
    publisher: Publisher, fake_github: GitHub, record: bool
) -> None:
    prepare_import(publisher, fake_github, two=True)
    bound = publisher.document("fetch")["sets"][0]
    imported(publisher)
    member = bound["members"][1] if record else bound["members"][0]
    tag = f"{C3}.delivery" if record else C3
    expected = bound["record"]["digest"] if record else member["digest"]
    changed = publisher.seed(HARBOR, tag, oci_image(layer=b"changed"), name=member["name"])
    start = len(publisher.calls())
    result, document = mirrored(publisher)
    assert result.returncode == 1
    assert words(document, "held") == [
        f"{HARBOR}/{PROJECT}/{member['name']}:{tag} is {changed} in Harbor "
        f"where this pass binds {expected}: held, nothing written"
    ]
    assert document["delivered"] == []
    if not record:
        assert writes(publisher, start) == []
    assert publisher.tag("ghcr.io", f"{C3}.delivery", WORKER) is None


@pytest.mark.heavy
@pytest.mark.parametrize("case", ["unknown name", "other builder", "commit"])
def test_mirror_keeps_destinations_inside_the_table(
    publisher: Publisher, fake_github: GitHub, case: str
) -> None:
    prepare_import(publisher, fake_github, two=True)
    imported(publisher)
    document = publisher.document("fetch")
    bound = document["sets"][0]
    if case == "commit":
        bound["commit"] = C3[:-1]
        for member in bound["members"]:
            publisher.seed(
                HARBOR, bound["commit"], layout_image(member["layout"]), name=member["name"]
            )
            publisher.seed(
                HARBOR,
                f"{bound['commit']}.delivery",
                layout_image(bound["record"]["layout"]),
                name=member["name"],
            )
        (publisher.work / "import.json").write_text(
            json.dumps(
                {
                    "schema": 1,
                    "mode": "pass",
                    "imported": [f"{BUILDER}@{bound['commit']}"],
                    "words": [],
                }
            )
        )
    else:
        member = bound["members"][0]
        publisher.seed(HARBOR, C3, layout_image(member["layout"]), name="alien")
        publisher.seed(
            HARBOR, f"{C3}.delivery", layout_image(bound["record"]["layout"]), name="alien"
        )
        bound["members"][0]["name"] = "alien"
        if case == "other builder":
            with publisher.table.open("a") as table:
                table.write(f"builder keroack/other {BUILD} none workflow_dispatch alien\n")
    (publisher.work / "fetch.json").write_text(json.dumps(document))
    start = len(publisher.calls())
    result, document = mirrored(publisher)
    assert result.returncode == 1
    assert document["delivered"] == []
    assert writes(publisher, start) == []
    if case == "commit":
        assert words(document, "refused") == [
            "mirror refused fetch.json: its binding in fetch.json is not a whole set "
            "(commit is not forty lowercase hex): the set is not mirrored"
        ]
        assert publisher.calls()[start:] == []


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("files", "missing"),
    [
        ({}, "survey"),
        ({"survey": {"mode": "restore"}}, "survey"),
        ({"survey": {"mode": "pass"}}, "fetch"),
        ({"survey": {"mode": "pass"}, "fetch": {}}, "import"),
        ({"survey": {"mode": "pass"}, "fetch": {}, "import": {"mode": "restore"}}, "import"),
    ],
)
def test_mirror_needs_every_predecessor(
    publisher: Publisher, files: dict[str, Any], missing: str
) -> None:
    for step, doc in files.items():
        arrays: dict[str, Any] = {
            "survey": {"words": []},
            "fetch": {"words": [], "sets": []},
            "import": {"words": [], "imported": []},
        }
        (publisher.work / f"{step}.json").write_text(json.dumps(arrays[step] | doc))
    result = publisher.mirror()
    assert result.returncode == 1
    assert (
        f"mirror needs {missing}.json from {missing}, which has not run in "
        f"{publisher.work}: nothing read" in result.stderr
    )
    assert publisher.calls() == []


@pytest.mark.heavy
def test_help_names_only_steps_the_publisher_runs(publisher: Publisher) -> None:
    help_ = publisher.run("--help")
    names = re.findall(r"deliver.sh (\w+)", help_.stdout)
    assert names == ["survey", "fetch", "import", "mirror"]
    for step in names:
        publisher.fresh_pass()
        own = (
            "--github-token-file"
            if step == "fetch"
            else "--harbor-authfile"
            if step == "import"
            else "--mirror-authfile"
        )
        result = publisher.run(
            step,
            own,
            str(publisher.token if step == "fetch" else publisher.authfiles[HARBOR]),
            "--table",
            str(publisher.table),
            "--work",
            str(publisher.work),
        )
        assert f"Unknown argument: {step}" not in result.stderr
        if step != "survey":
            assert f"{step} needs survey.json from survey" in result.stderr


@pytest.mark.heavy
def test_mirror_runs_with_only_the_named_environment(
    publisher: Publisher, fake_github: GitHub
) -> None:
    prepare_import(publisher, fake_github)
    imported(publisher)
    result = publisher.mirror(
        env={
            "TOKEN": "fixture",
            "WORDS": "fixture",
            "_DELIVER_CLEAN": "1",
            "BASH_FUNC_exec%%": "() { :; }",
        }
    )
    assert result.returncode == 0, result.stderr
    assert publisher.document("mirror")["delivered"] == [f"{BUILDER}@{C3}"]
    names = [
        set(json.loads(line))
        for line in (publisher.root / "bin/skopeo.environment").read_text().splitlines()
    ]
    assert all(not (n & {"TOKEN", "WORDS", "_DELIVER_CLEAN", "BASH_FUNC_exec%%"}) for n in names)


@pytest.mark.heavy
@pytest.mark.parametrize("absent", ["harbor", "mirror", "both"])
def test_a_first_delivery_creates_an_absent_repository(
    publisher: Publisher, fake_github: GitHub, absent: str
) -> None:
    for side, host, repository in (
        ("harbor", HARBOR, f"{PROJECT}/{NAME}"),
        ("mirror", "ghcr.io", f"keroack/{PROJECT}/{NAME}"),
    ):
        if absent != side and absent != "both":
            (publisher.registries / host / "tags" / repository.replace("/", "%2F")).mkdir(
                parents=True
            )
    prepare_import(publisher, fake_github)
    bound = publisher.document("fetch")["sets"][0]
    assert imported(publisher)["imported"] == [f"{BUILDER}@{C3}"]
    result, document = mirrored(publisher)
    assert result.returncode == 0, result.stderr
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    assert words(document, "delivered") == [
        f"{BUILDER}@{C3}: delivered, {HARBOR_IMAGE}@{bound['members'][0]['digest']} "
        f"and its record {bound['record']['digest']} at both registries"
    ]
    assert result.stdout == f"delivery of {PROJECT}: 1 delivered, 0 refused, 0 held, 0 stale\n"
    for host in (HARBOR, "ghcr.io"):
        assert publisher.tag(host, C3) == bound["members"][0]["digest"]
        assert publisher.tag(host, f"{C3}.delivery") == bound["record"]["digest"]


@pytest.mark.heavy
@pytest.mark.parametrize("side", ["harbor", "mirror"])
@pytest.mark.parametrize("word", DENIAL_WORDS)
def test_survey_sets_aside_authorization_words_in_an_absent_name(
    publisher: Publisher, side: str, word: str
) -> None:
    name = f"{word}-api"
    publisher.write_table(names=(name,))
    other_host, other_path = {
        "harbor": ("ghcr.io", f"keroack/{PROJECT}/{name}"),
        "mirror": (HARBOR, f"{PROJECT}/{name}"),
    }[side]
    (publisher.registries / other_host / "tags" / other_path.replace("/", "%2F")).mkdir(
        parents=True
    )
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    assert publisher.document("survey")["repositories"] == {name: {"harbor": {}, "mirror": {}}}
    assert writes(publisher) == []


@pytest.mark.heavy
@pytest.mark.parametrize("component", ["project", "owner"])
@pytest.mark.parametrize("word", DENIAL_WORDS)
def test_survey_sets_aside_authorization_words_in_an_absent_project_or_owner(
    publisher: Publisher, component: str, word: str
) -> None:
    original, replacement = {
        "project": (f" {PROJECT}\n", f" {word}\n"),
        "owner": (f"mirror {MIRROR} ", f"mirror ghcr.io/{word} "),
    }[component]
    publisher.table.write_text(publisher.table.read_text().replace(original, replacement))
    result = publisher.survey()
    assert result.returncode == 0, result.stderr
    assert publisher.document("survey")["repositories"] == {NAME: {"harbor": {}, "mirror": {}}}
    assert writes(publisher) == []


@pytest.fixture
def named_import(publisher: Publisher, fake_github: GitHub, name: str) -> dict[str, Any]:
    publisher.write_table(names=(name,))
    builds = Builds(fake_github, publisher.root, "none", {NAME: name})
    builds.qualify(103, C3)
    builds.serve(chain=(C3,))
    listed = [
        publisher.registries / host / "tags" / repository.replace("/", "%2F")
        for host, repository in (
            (HARBOR, f"{PROJECT}/{name}"),
            ("ghcr.io", f"keroack/{PROJECT}/{name}"),
        )
    ]
    for directory in listed:
        directory.mkdir(parents=True)
    assert publisher.survey().returncode == 0
    fetched(publisher, fake_github)
    for directory in listed:
        directory.rmdir()
    return publisher.document("fetch")["sets"][0]


@pytest.mark.heavy
@pytest.mark.parametrize("side", ["harbor", "mirror"])
@pytest.mark.parametrize("name", [f"{word}-api" for word in DENIAL_WORDS])
def test_first_delivery_sets_aside_authorization_words_in_an_absent_name(
    publisher: Publisher, named_import: dict[str, Any], side: str, name: str
) -> None:
    if side == "mirror":
        publisher.seed(HARBOR, C3, layout_image(named_import["members"][0]["layout"]), name=name)
        publisher.seed(
            HARBOR, f"{C3}.delivery", layout_image(named_import["record"]["layout"]), name=name
        )
    assert imported(publisher)["imported"] == [f"{BUILDER}@{C3}"]
    result, document = mirrored(publisher)
    assert result.returncode == 0, result.stderr
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    for host in (HARBOR, "ghcr.io"):
        assert publisher.tag(host, C3, name) == named_import["members"][0]["digest"]
        assert publisher.tag(host, f"{C3}.delivery", name) == named_import["record"]["digest"]


@pytest.mark.heavy
def test_mirror_sets_aside_authorization_words_in_a_harbor_tag(
    publisher: Publisher, fake_github: GitHub
) -> None:
    root = publisher.seed(HARBOR, "Denied-1", oci_image(layer=b"generic"))
    builds = Builds(fake_github, publisher.root, "none")
    builds.serve(chain=(C3,))
    assert publisher.survey().returncode == 0
    fetched(publisher, fake_github)
    imported(publisher)
    result, document = mirrored(publisher)
    assert result.returncode == 0, result.stderr
    assert publisher.tag(HARBOR, "Denied-1") == root
    assert publisher.tag("ghcr.io", "Denied-1") == root
    assert document["words"] == []


@pytest.mark.heavy
@pytest.mark.parametrize("side", ["harbor", "mirror"])
@pytest.mark.parametrize(("name", "refusal"), REFERENCE_REFUSALS)
def test_a_named_tag_list_keeps_authorization_refusals(
    publisher: Publisher, side: str, name: str, refusal: str
) -> None:
    publisher.write_table(names=(name,))
    for host, repository in (
        (HARBOR, f"{PROJECT}/{name}"),
        ("ghcr.io", f"keroack/{PROJECT}/{name}"),
    ):
        (publisher.registries / host / "tags" / repository.replace("/", "%2F")).mkdir(parents=True)
    host, path = {
        "harbor": (HARBOR, f"{PROJECT}/{name}"),
        "mirror": ("ghcr.io", f"keroack/{PROJECT}/{name}"),
    }[side]
    message = "Error listing repository tags: fetching tags list: " + refusal.format(
        path=path, tag=C3
    )
    publisher.skopeo_control(fail=f"list-tags:{host}:{message}")
    result = publisher.survey()
    assert result.returncode == 1
    assert message in result.stderr
    assert not (publisher.work / "survey.json").exists()
    assert writes(publisher) == []


@pytest.mark.heavy
@pytest.mark.parametrize("side", ["harbor", "mirror"])
@pytest.mark.parametrize(("name", "refusal"), REFERENCE_REFUSALS)
def test_a_named_tag_read_keeps_authorization_refusals(
    publisher: Publisher, named_import: dict[str, Any], side: str, name: str, refusal: str
) -> None:
    if side == "mirror":
        publisher.seed(HARBOR, C3, layout_image(named_import["members"][0]["layout"]), name=name)
        publisher.seed(
            HARBOR, f"{C3}.delivery", layout_image(named_import["record"]["layout"]), name=name
        )
        assert imported(publisher)["imported"] == [f"{BUILDER}@{C3}"]
    host, path = {
        "harbor": (HARBOR, f"{PROJECT}/{name}"),
        "mirror": ("ghcr.io", f"keroack/{PROJECT}/{name}"),
    }[side]
    publisher.skopeo_control(fail=f"inspect:{host}:{refusal.format(path=path, tag=C3)}")
    start = len(publisher.calls())
    if side == "harbor":
        document = imported(publisher)
        assert document["imported"] == []
        assert words(document, "refused")
    else:
        result, document = mirrored(publisher)
        assert result.returncode == 1
        assert document["delivered"] == []
        assert words(document, "refused")
    assert 'msg="Error parsing image name' in words(document, "refused")[0]
    assert writes(publisher, start) == []


@pytest.mark.heavy
@pytest.mark.parametrize("side", ["harbor", "mirror"])
@pytest.mark.parametrize(
    "message",
    [
        "fixture inspect refused",
        "404 page not found",
        "project rehearsal not found",
        "unauthorized: fixture not found",
        "unauthorized: username unknown",
        *AUTHORIZATION_REFUSALS,
    ],
)
def test_a_tag_read_keeps_other_failures_as_refusals(
    publisher: Publisher, fake_github: GitHub, side: str, message: str
) -> None:
    prepare_import(publisher, fake_github)
    if side == "mirror":
        bound = publisher.document("fetch")["sets"][0]
        publisher.seed(HARBOR, C3, layout_image(bound["members"][0]["layout"]))
        publisher.seed(HARBOR, f"{C3}.delivery", layout_image(bound["record"]["layout"]))
        assert imported(publisher)["imported"] == [f"{BUILDER}@{C3}"]
    image = HARBOR_IMAGE if side == "harbor" else MIRROR_IMAGE
    publisher.skopeo_control(fail=f"inspect:{HARBOR if side == 'harbor' else 'ghcr.io'}:{message}")
    message = MANIFEST_FAILURE.format(
        reference=f"docker://{image}:{C3}", tag=C3, image=image, answer=message
    )
    start = len(publisher.calls())
    if side == "harbor":
        document = imported(publisher)
        assert words(document, "refused") == [
            f"Harbor refused {image}:{C3} ({message}): the set is not imported"
        ]
        assert document["imported"] == []
        # Import's refusal is aggregated by mirror without delivering the set.
        result, final = mirrored(publisher)
    else:
        result, final = mirrored(publisher)
        assert words(final, "refused") == [
            f"the mirror refused {image} ({message}): Harbor holds it, the set is not delivered"
        ]
    assert result.returncode == 1
    assert final["delivered"] == []
    assert writes(publisher, start) == []


def incomplete_member(binding: dict[str, Any], *, field: str) -> dict[str, Any]:
    return binding | {"members": [binding["members"][0], binding["members"][1] | {field: ""}]}


def incomplete_record(
    binding: dict[str, Any], *, field: str, value: str | None = None, missing: bool = False
) -> dict[str, Any]:
    record = dict(binding["record"])
    if missing:
        del record[field]
    else:
        record[field] = value
    return binding | {"record": record}


WHOLE_SET_REFUSALS: dict[str, tuple[Callable[[dict[str, Any]], Any], str, bool]] = {
    "non-object": (lambda b: [], "the binding is not an object", False),
    "empty builder": (lambda b: b | {"builder": ""}, "builder is not a non-empty string", True),
    "missing builder": (
        lambda b: {k: v for k, v in b.items() if k != "builder"},
        "builder is not a non-empty string",
        True,
    ),
    "unknown builder": (
        lambda b: b | {"builder": "unlisted/builder"},
        "builder unlisted/builder owns no name of the table",
        True,
    ),
    "short commit": (lambda b: b | {"commit": C3[:-1]}, "commit is not forty lowercase hex", False),
    "record suffix": (
        lambda b: b | {"commit": f"{C3}.delivery"},
        "commit is not forty lowercase hex",
        False,
    ),
    "empty members": (lambda b: b | {"members": []}, "members is not a non-empty array", True),
    "missing members": (
        lambda b: {k: v for k, v in b.items() if k != "members"},
        "members is not a non-empty array",
        True,
    ),
    "first member": (
        lambda b: b | {"members": ["broken", b["members"][1]]},
        "members[0] is not an object with non-empty name, digest and layout strings",
        True,
    ),
    **{
        f"later member {field}": (
            partial(incomplete_member, field=field),
            "members[1] is not an object with non-empty name, digest and layout strings",
            True,
        )
        for field in ("name", "digest", "layout")
    },
    **{
        f"missing record {field}": (
            partial(incomplete_record, field=field, missing=True),
            "record is not an object with non-empty digest and layout strings",
            True,
        )
        for field in ("digest", "layout")
    },
    "missing record": (
        lambda b: {k: v for k, v in b.items() if k != "record"},
        "record is not an object with non-empty digest and layout strings",
        True,
    ),
    **{
        f"record {field} {value}": (
            partial(incomplete_record, field=field, value=value),
            "record is not an object with non-empty digest and layout strings",
            True,
        )
        for field in ("digest", "layout")
        for value in ("", None)
    },
    "unattributable": (
        lambda b: b | {"builder": "", "members": [b["members"][0] | {"name": "alien"}]},
        "builder is not a non-empty string",
        False,
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("step", ["import", "mirror"])
@pytest.mark.parametrize("case", WHOLE_SET_REFUSALS)
def test_a_step_refuses_a_fetch_binding_that_is_not_a_whole_set(
    publisher: Publisher, step: str, case: str
) -> None:
    publisher.write_table(names=(NAME, WORKER))
    members = []
    for name in (NAME, WORKER):
        layout = publisher.root / name
        root = write_layout(layout, oci_image(layer=name.encode()))
        members.append({"name": name, "digest": root, "layout": str(layout)})
    record = publisher.root / "record"
    bound = {
        "builder": BUILDER,
        "commit": C3,
        "set": "forged@identity",
        "members": members,
        "record": {
            "digest": write_layout(record, record_image((DELIVERY, b"{}"))),
            "layout": str(record),
        },
    }
    change, reason, attributable = WHOLE_SET_REFUSALS[case]
    malformed = change(bound)
    # Claims from refused bindings must not leak into generic reconciliation.
    claims = (
        {
            m["name"]: {malformed["commit"]: m["digest"]}
            for m in (malformed.get("members") or [])
            if isinstance(m, dict) and m.get("name") in (NAME, WORKER)
        }
        if isinstance(malformed, dict)
        else {}
    )
    write_survey(publisher, harbor={NAME: {}, WORKER: {}} | claims, mirror={NAME: {}, WORKER: {}})
    (publisher.work / "fetch.json").write_text(json.dumps({"sets": [malformed], "words": []}))
    if step == "mirror":
        # Include the identities the old entry filter would ask for, so it cannot mask the defect.
        identity = (
            f"{malformed.get('builder', 'null')}@{malformed.get('commit', 'null')}"
            if isinstance(malformed, dict)
            else "null@null"
        )
        (publisher.work / "import.json").write_text(
            json.dumps({"mode": "pass", "imported": [identity, f"{BUILDER}@{C3}"], "words": []})
        )
    start = len(publisher.calls())
    result = publisher.import_() if step == "import" else publisher.mirror()
    assert (publisher.work / f"{step}.json").is_file(), result.stderr
    document = publisher.document(step)
    identity = f"{BUILDER}@{C3}" if attributable else "fetch.json"
    action = "imported" if step == "import" else "mirrored"
    assert document["words"] == [
        {
            "kind": "refused",
            "set": identity,
            "text": f"{step} refused {identity}: its binding in fetch.json is not a whole set "
            f"({reason}): the set is not {action}",
        }
    ]
    assert publisher.calls()[start:] == []
    assert document["imported" if step == "import" else "delivered"] == []
    assert result.returncode == (0 if step == "import" else 1)


@pytest.mark.heavy
def test_a_pass_destination_requires_its_builder(publisher: Publisher) -> None:
    # Load the privileged production functions without executing main or adding a testing mode.
    source = DELIVER.read_text().rsplit('\nmain "$@"', 1)[0]
    harness = publisher.root / "destination.sh"
    make_executable(
        harness,
        source
        + r"""
ARG[--table]="$1"
read_table "$1"
SET_ID=fetch.json
if destination_check pass core-service bad-commit "" bad-commit; then exit 0; fi
printf '%s\n' "$WORDS"
exit 19
""",
    )
    result = launch([str(harness), str(publisher.table)], cwd=publisher.root, check=False)
    assert result.returncode == 19, result.stderr
    assert words(json.loads('{"words":' + result.stdout.strip() + "}"), "refused") == [
        f"import refused {HARBOR_IMAGE}:bad-commit "
        "(core-service is not a name of an empty builder): the set is not imported"
    ]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case",
    [
        "absent",
        "pull refused",
        "outside",
        "other builder",
        "different",
        "lost",
        "unreadable",
        "missing images",
        "empty images",
        "bad member",
        "empty harbor",
        "empty digest",
    ],
)
def test_restore_requires_every_records_members_before_any_record(
    publisher: Publisher, case: str
) -> None:
    other, other_builder = "other-service", "keroack/other"
    publisher.write_table(names=(NAME, WORKER))
    with publisher.table.open("a") as table:
        table.write(f"builder {other_builder} {BUILD} none workflow_dispatch {other}\n")
    images = {name: oci_image(layer=name.encode()) for name in (NAME, WORKER, other)}
    roots = {name: digest(image[0]) for name, image in images.items()}
    for name, image in images.items():
        if case != "absent" or name != WORKER:
            publisher.seed("ghcr.io", C3, image, name=name)
    members = [
        {"harbor": f"{HARBOR}/{PROJECT}/{name}:{C3}", "digest": roots[name]}
        for name in (NAME, WORKER)
    ]
    document: dict[str, Any] = {"builder": "forged/authority", "images": members}
    if case in {"outside", "other builder"}:
        members[1]["harbor"] = (
            f"{HARBOR}/{PROJECT}/{other if case == 'other builder' else 'alien'}:{C3}"
        )
    elif case == "missing images":
        del document["images"]
    elif case == "empty images":
        document["images"] = []
    elif case == "bad member":
        document["images"] = ["not a member"]
    elif case == "empty harbor":
        members[1]["harbor"] = ""
    elif case == "empty digest":
        members[1]["digest"] = ""
    raw = compact(document).encode() + (b" " if case == "unreadable" else b"")
    for name in (NAME, WORKER):
        publisher.seed("ghcr.io", f"{C3}.delivery", record_image((DELIVERY, raw)), name=name)
    independent_record = publisher.seed(
        "ghcr.io",
        f"{C3}.delivery",
        record_image(
            (
                DELIVERY,
                compact(
                    {
                        "images": [
                            {"harbor": f"{HARBOR}/{PROJECT}/{other}:{C3}", "digest": roots[other]}
                        ]
                    }
                ).encode(),
            )
        ),
        name=other,
    )
    publisher.fresh_pass()
    if case == "pull refused":
        publisher.skopeo_control(
            copy_failure_destination=f"oci:{publisher.work}/survey/pull/{WORKER}/{C3}"
        )
    assert publisher.survey("--restore").returncode == 0
    if case == "different":
        publisher.seed(HARBOR, C3, oci_image(layer=b"wrong"), name=WORKER)
    elif case == "lost":
        publisher.seed(HARBOR, C3, images[WORKER], lost=True, name=WORKER)
        publisher.skopeo_control(
            copy_failure_destination=f"docker://{HARBOR}/{PROJECT}/{WORKER}:{C3}"
        )
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    assert result.returncode == 1, result.stderr
    prefix = f"{HARBOR_IMAGE}:{C3}.delivery: "
    if case == "unreadable":
        finding = "its record is unreadable"
    elif case in {"missing images", "empty images", "bad member", "empty harbor", "empty digest"}:
        finding = "its record has no non-empty images array of members with harbor and digest"
    elif case in {"outside", "other builder"}:
        finding = (
            f"its record names {members[1]['harbor']}, which is not a member of "
            f"{BUILDER}@{C3} in the table"
        )
    else:
        finding = (
            f"its record names {HARBOR}/{PROJECT}/{WORKER}@{roots[WORKER]}, which Harbor "
            f"does not serve at {HARBOR}/{PROJECT}/{WORKER}:{C3} after this restore"
        )
    refused = [w for w in publisher.document("import")["words"] if w["kind"] == "refused"]
    assert {
        "kind": "refused",
        "set": f"{BUILDER}@{C3}",
        "text": prefix + finding + ": the record is not restored",
    } in refused
    assert all(publisher.tag(HARBOR, f"{C3}.delivery", name) is None for name in (NAME, WORKER))
    assert publisher.tag(HARBOR, f"{C3}.delivery", other) == independent_record
    assert not [
        c
        for c in writes(publisher, start)
        if c[-1] in (f"docker://{HARBOR}/{PROJECT}/{n}:{C3}.delivery" for n in (NAME, WORKER))
    ]
    if case in {"outside", "other builder"}:
        inspections = [c[-1] for c in publisher.calls()[start:] if c[0] == "inspect"]
        # Only the independent set may inspect its own reference; A must not follow it.
        assert inspections.count(f"docker://{HARBOR_IMAGE}:{C3}") == 2
        assert inspections.count(f"docker://{HARBOR}/{PROJECT}/{other}:{C3}") == 3
        assert not any("/alien:" in c for c in inspections)


@pytest.mark.heavy
@pytest.mark.parametrize("reverse", [False, True])
def test_restore_validates_all_records_before_writing_any_of_the_set(
    publisher: Publisher, reverse: bool
) -> None:
    publisher.write_table(names=(NAME, WORKER))
    roots = {
        name: publisher.seed("ghcr.io", C3, oci_image(layer=name.encode()), name=name)
        for name in (NAME, WORKER)
    }
    for name in (NAME, WORKER):
        document = {
            "images": [
                {
                    "harbor": f"{HARBOR}/{PROJECT}/{name}:{C3}",
                    "digest": roots[name] if name == NAME else ANOTHER,
                }
            ]
        }
        publisher.seed(
            "ghcr.io",
            f"{C3}.delivery",
            record_image((DELIVERY, compact(document).encode())),
            name=name,
        )
    publisher.fresh_pass()
    assert publisher.survey("--restore").returncode == 0
    survey = publisher.document("survey")
    commits = [r for r in survey["restores"] if not r["tag"].endswith(".delivery")]
    records = [r for r in survey["restores"] if r["tag"].endswith(".delivery")]
    survey["restores"] = commits + (records[::-1] if reverse else records)
    (publisher.work / "survey.json").write_text(json.dumps(survey))
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    assert result.returncode == 1, result.stderr
    assert any(
        w["kind"] == "refused"
        and w["set"] == f"{BUILDER}@{C3}"
        and "after this restore: the record is not restored" in w["text"]
        for w in publisher.document("import")["words"]
    )
    assert all(publisher.tag(HARBOR, f"{C3}.delivery", name) is None for name in (NAME, WORKER))
    assert all(not c[-1].endswith(".delivery") for c in writes(publisher, start))


@pytest.mark.heavy
@pytest.mark.parametrize("step", ["import", "mirror"])
@pytest.mark.parametrize("order", ["malformed only", "valid first", "malformed first"])
def test_a_refused_binding_fences_its_set(publisher: Publisher, step: str, order: str) -> None:
    bindings: list[dict[str, Any]] = []
    for commit in (C3, C2):
        image = oci_image(layer=commit.encode())
        layout = publisher.root / commit
        root = write_layout(layout, image)
        record = publisher.root / f"{commit}.record"
        binding = {
            "builder": BUILDER,
            "commit": commit,
            "set": "forged@identity",
            "run": 103,
            "members": [{"name": NAME, "digest": root, "layout": str(layout)}],
            "record": {
                "digest": write_layout(record, record_image((DELIVERY, b"{}"))),
                "layout": str(record),
            },
        }
        bindings.append(binding)
        if step == "mirror" or commit == C3:
            publisher.seed(HARBOR, commit, image, lost=step == "import")
        if step == "mirror":
            publisher.seed(HARBOR, f"{commit}.delivery", layout_image(str(record)))
    valid, independent = bindings
    malformed = valid | {"members": []}
    entries = {
        "malformed only": [malformed],
        "valid first": [valid, malformed],
        "malformed first": [malformed, valid],
    }[order]
    write_survey(publisher, harbor={NAME: {C3: valid["members"][0]["digest"]}}, mirror={NAME: {}})
    survey = publisher.document("survey")
    if step == "import":
        survey["repositories"][NAME]["harbor"][C3] = None
        survey["restores"] = [valid["members"][0] | {"tag": C3}]
    (publisher.work / "survey.json").write_text(json.dumps(survey))
    (publisher.work / "fetch.json").write_text(
        json.dumps({"sets": [*entries, independent], "words": []})
    )
    if step == "mirror":
        (publisher.work / "import.json").write_text(
            json.dumps(
                {"mode": "pass", "imported": [f"{BUILDER}@{c}" for c in (C3, C2)], "words": []}
            )
        )
    start = len(publisher.calls())
    result = publisher.import_() if step == "import" else publisher.mirror()
    document = publisher.document(step)
    fenced_digest = valid["members"][0]["digest"]
    assert not [
        call
        for call in publisher.calls()[start:]
        if any(C3 in argument or fenced_digest in argument for argument in call)
    ], "a refused set reached registry work"
    assert document["imported" if step == "import" else "delivered"] == [f"{BUILDER}@{C2}"]
    assert words(document, "refused") == [
        f"{step} refused {BUILDER}@{C3}: its binding in fetch.json is not a whole set "
        f"(members is not a non-empty array): the set is not {step}ed"
    ]
    assert words(document, "held") == []
    assert all(w["kind"] in {"refused", "delivered"} for w in document["words"])
    assert result.returncode == (0 if step == "import" else 1), result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize("builder", [BUILDER, "keroack/unknown", "", None, 7, [], {}])
def test_a_refused_binding_claims_only_its_builders_names(
    publisher: Publisher, builder: Any
) -> None:
    publisher.table.write_text(
        "\n".join(
            [
                *publisher.table_lines(),
                f"builder keroack/other {BUILD} none workflow_dispatch {WORKER}",
            ]
        )
        + "\n"
    )
    digests = {
        name: publisher.seed(HARBOR, C3, oci_image(layer=name.encode()), name=name)
        for name in (NAME, WORKER)
    }
    write_survey(
        publisher,
        harbor={name: {C3: root} for name, root in digests.items()},
        mirror={NAME: {}, WORKER: {}},
    )
    (publisher.work / "fetch.json").write_text(
        json.dumps(
            {
                "sets": [
                    {"builder": builder, "commit": C3, "members": [{"name": n} for n in digests]}
                ],
                "words": [],
            }
        )
    )
    (publisher.work / "import.json").write_text(
        json.dumps({"mode": "pass", "imported": [], "words": []})
    )
    result = publisher.mirror()
    assert publisher.tag("ghcr.io", C3, WORKER) == digests[WORKER]
    expected = (WORKER,) if builder == BUILDER else (NAME, WORKER)
    assert {call[-1] for call in writes(publisher)} == {
        f"docker://{MIRROR}/{PROJECT}/{name}:{C3}" for name in expected
    }
    assert all(publisher.tag(HARBOR, C3, name) == root for name, root in digests.items())
    if builder == BUILDER:
        assert publisher.tag("ghcr.io", C3, NAME) is None
        assert not any(
            f"/{PROJECT}/{NAME}" in argument for call in publisher.calls() for argument in call
        ), "the refused builder's fenced set reached registry work"
    document = publisher.document("mirror")
    assert len(words(document, "refused")) == 1
    assert words(document, "held") == []
    assert document["delivered"] == []
    assert result.returncode == 1, result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("step", "mode", "predecessor", "field"),
    [
        (step, mode, predecessor, field)
        for step, mode, predecessor, fields in (
            ("fetch", "pass", "survey", ("words", "records")),
            ("import", "pass", "survey", ("words", "restores")),
            ("import", "pass", "fetch", ("words", "sets")),
            ("import", "restore", "survey", ("words", "restores")),
            ("mirror", "pass", "survey", ("words",)),
            ("mirror", "pass", "fetch", ("words", "sets")),
            ("mirror", "pass", "import", ("words", "imported")),
        )
        for field in fields
    ],
)
@pytest.mark.parametrize("fault", ["missing", "null", "string", "object", "multiple"])
def test_a_step_requires_whole_predecessor_documents(
    publisher: Publisher, step: str, mode: str, predecessor: str, field: str, fault: str
) -> None:
    documents: dict[str, Any] = {
        "survey": {"mode": mode, "words": [], "records": [], "restores": [], "repositories": {}},
        "fetch": {"words": [], "sets": []},
        "import": {"mode": "pass", "words": [], "imported": []},
    }
    if fault == "missing":
        del documents[predecessor][field]
    elif fault != "multiple":
        documents[predecessor][field] = {"null": None, "string": "empty", "object": {}}[fault]
    for name, document in documents.items():
        if name == step or (mode == "restore" and name != "survey"):
            continue
        raw = json.dumps(document)
        (publisher.work / f"{name}.json").write_text(
            raw * (2 if name == predecessor and fault == "multiple" else 1)
        )
    partial = publisher.work / step
    partial.mkdir()
    marker = partial / "preserved"
    marker.write_text("partial step evidence")
    if step == "fetch":
        result = publisher.fetch("http://127.0.0.1:9")
    elif step == "import":
        result = publisher.import_(*(["--restore"] if mode == "restore" else []))
    else:
        result = publisher.mirror()
    assert result.returncode != 0, result.stderr
    assert (
        f"{step} needs {predecessor}.json from {predecessor}, which has not run in "
        f"{publisher.work}: nothing read"
    ) in result.stderr
    assert not (publisher.work / f"{step}.json").exists()
    assert publisher.calls() == []
    assert not publisher.curl_log.exists()
    assert marker.read_text() == "partial step evidence"


@pytest.mark.heavy
def test_restore_requires_pullable_members(publisher: Publisher) -> None:
    other, other_builder = "other-service", "keroack/other"
    publisher.write_table(names=(NAME, WORKER))
    with publisher.table.open("a") as table:
        table.write(f"builder {other_builder} {BUILD} none workflow_dispatch {other}\n")
    images = {name: oci_image(layer=name.encode()) for name in (NAME, WORKER, other)}
    roots: dict[str, str] = {}
    records: dict[str, str] = {}
    for name, image in images.items():
        roots[name] = publisher.seed("ghcr.io", C3, image, name=name)
        publisher.seed(HARBOR, C3, image, name=name)
    for name in (NAME, WORKER, other):
        members = (NAME, WORKER) if name != other else (other,)
        record = record_image(
            (
                DELIVERY,
                compact(
                    {
                        "images": [
                            {"harbor": f"{HARBOR}/{PROJECT}/{member}:{C3}", "digest": roots[member]}
                            for member in members
                        ]
                    }
                ).encode(),
            )
        )
        records[name] = publisher.seed("ghcr.io", f"{C3}.delivery", record, name=name)
    layer = json.loads(images[WORKER][0])["layers"][0]["digest"]
    lost = publisher.registries / HARBOR / "lost"
    lost.mkdir()
    (lost / layer[7:]).touch()
    assert publisher.survey("--restore").returncode == 0
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    assert result.returncode == 1, result.stderr
    expected = [
        f"{HARBOR}/{PROJECT}/{name}:{C3}.delivery: its record names "
        f"{HARBOR}/{PROJECT}/{WORKER}@{roots[WORKER]}, whose manifest Harbor serves and which "
        f"an anonymous reader cannot pull (Error copying blob {layer}: blob unknown to registry): "
        f"the record is not restored; an operator removes {HARBOR}/{PROJECT}/{WORKER}:{C3} "
        "before restoring again"
        for name in (NAME, WORKER)
    ]
    document = publisher.document("import")
    assert words(document, "refused") == expected
    assert [w["set"] for w in document["words"] if w["kind"] == "refused"] == [
        f"{BUILDER}@{C3}"
    ] * 2
    assert words(document, "held") == []
    assert all(publisher.tag(HARBOR, f"{C3}.delivery", n) is None for n in (NAME, WORKER))
    assert publisher.tag(HARBOR, f"{C3}.delivery", other) == records[other]
    calls = publisher.calls()[start:]
    assert [c[-1] for c in writes(publisher, start)] == [
        f"docker://{HARBOR}/{PROJECT}/{other}:{C3}.delivery"
    ]
    pulls = [c for c in calls if c[0] == "copy" and c[-1].startswith("oci:")]
    assert len(pulls) == 4
    for name in (NAME, WORKER, other):
        reference = f"docker://{HARBOR}/{PROJECT}/{name}@{roots[name]}"
        inspection = ["inspect", "--raw", "--no-creds", reference]
        pull = [
            "copy",
            "--all",
            "--preserve-digests",
            "--src-no-creds",
            reference,
            f"oci:{publisher.work}/import/check/{name}/harbor",
        ]
        assert inspection in calls
        assert pull in calls
        tag_check = ["inspect", "--raw", "--no-creds", f"docker://{HARBOR}/{PROJECT}/{name}:{C3}"]
        assert calls.index(tag_check) < calls.index(inspection) < calls.index(pull)
        assert calls.index(pull) < calls.index(writes(publisher, start)[0])
        assert not (publisher.work / f"import/check/{name}/harbor").exists()
    record_pull = next(c for c in pulls if c[-2].endswith(records[other]))
    assert calls.index(writes(publisher, start)[0]) < calls.index(record_pull)


@pytest.mark.heavy
@pytest.mark.parametrize("outcome", ["success", "lost", "empty diagnostic"])
@pytest.mark.parametrize(
    "variant", ["same member", "names share digest", "one name changes digest"]
)
def test_restore_pulls_each_member_once(publisher: Publisher, outcome: str, variant: str) -> None:
    publisher.write_table(names=(NAME, WORKER))
    commits = (C3, C2) if variant == "one name changes digest" else (C3,)
    expected_pulls = []
    expected_tag_checks = []
    expected_record_pulls = []
    for commit in commits:
        image = oci_image(layer=commit.encode())
        names = (NAME, WORKER) if variant == "names share digest" else (NAME,)
        members = []
        for name in names:
            root = publisher.seed(HARBOR, commit, image, name=name)
            publisher.seed("ghcr.io", commit, image, name=name)
            members.append({"harbor": f"{HARBOR}/{PROJECT}/{name}:{commit}", "digest": root})
            # A failed first member stops that record's traversal.
            if name == NAME or outcome == "success":
                expected_pulls.append(f"docker://{HARBOR}/{PROJECT}/{name}@{root}")
                expected_tag_checks.append(f"docker://{HARBOR}/{PROJECT}/{name}:{commit}")
        record = record_image((DELIVERY, compact({"images": members}).encode()))
        for name in (NAME, WORKER):
            root = publisher.seed("ghcr.io", f"{commit}.delivery", record, name=name)
            expected_record_pulls.append(f"docker://{HARBOR}/{PROJECT}/{name}@{root}")
        if outcome == "lost":
            lost = publisher.registries / HARBOR / "lost"
            lost.mkdir(exist_ok=True)
            layer = json.loads(image[0])["layers"][0]["digest"]
            (lost / layer[7:]).touch()
    assert publisher.survey("--restore").returncode == 0
    if outcome == "empty diagnostic":
        publisher.skopeo_control(fail=f"copy:{HARBOR}:")
    start = len(publisher.calls())
    result = publisher.import_("--restore")
    assert result.returncode == (0 if outcome == "success" else 1), result.stderr
    calls = publisher.calls()[start:]
    pulls = [c for c in calls if c[0] == "copy" and c[-1].startswith("oci:")]
    assert sorted(c[-2] for c in pulls) == sorted(
        expected_pulls + (expected_record_pulls if outcome == "success" else [])
    )
    for tag, reference in zip(expected_tag_checks, expected_pulls, strict=True):
        checks = [i for i, c in enumerate(calls) if c == ["inspect", "--raw", "--no-creds", tag]]
        assert len(checks) == 2, (
            "each record must recheck its commit tag before consulting the pull cache"
        )
        pull = next(c for c in pulls if c[-2] == reference)
        assert checks[0] < calls.index(pull) < checks[1]
    assert not list((publisher.work / "import/check").rglob("index.json"))
    if outcome != "success":
        assert writes(publisher, start) == []
        refusals = words(publisher.document("import"), "refused")
        assert len(refusals) == len(commits) * 2
        assert all("an anonymous reader cannot pull" in text for text in refusals)
        if outcome == "empty diagnostic":
            assert all(
                "cannot pull (): the record is not restored; an operator removes" in text
                for text in refusals
            )
    else:
        first_write = min(i for i, c in enumerate(calls) if c in writes(publisher, start))
        assert all(calls.index(pull) < first_write for pull in pulls if pull[-2] in expected_pulls)
        assert all(
            calls.index(pull) > first_write for pull in pulls if pull[-2] in expected_record_pulls
        )


# Delivery owed by a tag (Amendment 18): refs/tags/deliver/<label> declares its commit owed, and
# nothing newer of its builder is bound before that commit's set is delivered.

DECLARATIONS = "/git/matching-refs/tags/deliver"
PAGE = f"/repos/{BUILDER}/commits"
T1, T2, T3 = (hashlib.sha1(name.encode()).hexdigest() for name in ("t1", "t2", "t3"))
TREE, BLOB = (hashlib.sha1(name.encode()).hexdigest() for name in ("tree", "blob"))
X = [hashlib.sha1(f"x{n}".encode()).hexdigest() for n in range(10)]
THREE = {C3: "sha256:" + "5" * 64, f"{C3}.delivery": "sha256:" + "6" * 64}


def refs(*entries: tuple[str, str, str]) -> list[dict[str, Any]]:
    """The matching-refs answer for (name under refs/tags/, object type, object ID) entries."""
    return [
        {
            "ref": f"refs/tags/{name}",
            "node_id": "n",
            "object": {"type": kind, "sha": sha, "url": "u"},
        }
        for name, kind, sha in entries
    ]


def answer(github: GitHub, path: str, document: Any) -> GitHub:
    """GitHub answers 200 for the path: the document as JSON, or bytes as they are."""
    if isinstance(document, bytes):
        github.routes[path] = (200, {}, document)
    else:
        github.json(path, document)
    return github


def declared(github: GitHub, *entries: tuple[str, str, str]) -> GitHub:
    return answer(github, f"/repos/{BUILDER}{DECLARATIONS}", refs(*entries))


def history(*rows: tuple[str, ...]) -> list[dict[str, Any]]:
    """A page of commits: each row a commit, then its parents, first parent first."""
    return [{"sha": sha, "parents": [{"sha": p} for p in parents]} for sha, *parents in rows]


def anchored(sha: str) -> str:
    return f"{PAGE}?sha={sha}&per_page=100"


def answered_at(github: GitHub, path: str, status: int) -> GitHub:
    github.routes[path] = (status, {}, b'{"message":"No commit found"}')
    return github


def missing(github: GitHub, path: str) -> GitHub:
    github.routes[path] = (404, {}, b'{"message":"Not Found"}')
    return github


def only(github: GitHub, commit: str) -> GitHub:
    """GitHub's listing of build runs keeps only that commit's."""
    kept = [
        r for r in json.loads(github.routes[RUNS][2])["workflow_runs"] if r["head_sha"] == commit
    ]
    return answer(github, RUNS, {"total_count": len(kept), "workflow_runs": kept})


def tag_object(github: GitHub, sha: str, kind: str, target: str) -> GitHub:
    return answer(
        github,
        f"/repos/{BUILDER}/git/tags/{sha}",
        {"sha": sha, "tag": "a", "object": {"type": kind, "sha": target, "url": "u"}},
    )


def mirrored_three(publisher: Publisher) -> Publisher:
    """The survey: C3 mirrored, besides C1."""
    write_survey(publisher, harbor={NAME: DELIVERED | THREE}, mirror={NAME: DELIVERED | THREE})
    return publisher


def delivery_of(bound: dict[str, Any]) -> dict[str, Any]:
    record = Path(bound["record"]["layout"])
    (entry,) = json.loads((record / "index.json").read_text())["manifests"]
    return json.loads(blob_of(record, json.loads(blob_of(record, entry))["layers"][0]))


def waits(head: str, owed: str, labels: str, builder: str = BUILDER) -> tuple[str, str]:
    return (
        "notice",
        f"{builder}@{head}: outside this pass's binding range, which ends at {owed}, tagged "
        f"{labels}: it waits for that delivery",
    )


def owed_notice(
    commit: str, labels: str, rest: str = "bound for this pass", builder: str = BUILDER
) -> tuple[str, str]:
    return ("notice", f"{builder}@{commit}: tagged {labels}, {rest}")


def late(commit: str, labels: str, boundary: str) -> tuple[str, str]:
    return (
        "refused",
        f"{BUILDER}@{commit}: tagged {labels}, it is late: main's first parents reach {boundary}, "
        "which the mirror lists, first: refused while the tag stands; a new commit the owner "
        "accepts can carry its change, or the owner withdraws the tag",
    )


def outside(kind: str, sha: str, labels: str, head: str) -> tuple[str, str]:
    return (
        "notice",
        f"{BUILDER}: the {kind} {sha}, tagged {labels}, lies outside main's first parents from "
        f"{head}: no delivery waits for it",
    )


def unresolved(
    labels: str, gap: str, head: str, last: str, builder: str = BUILDER
) -> tuple[str, str]:
    return (
        "refused",
        f"{builder}: the placement of {labels} is unresolved at {gap}, from {head} verified to "
        f"{last}: nothing of {builder} is bound this pass: refused",
    )


def incomplete(builder: str, status: str, path: str) -> str:
    return (
        f"{builder}: GitHub answered {status} for {path}: its delivery tags are incomplete, and "
        f"nothing of {builder} is bound this pass: refused"
    )


def said(document: dict[str, Any]) -> list[tuple[str, str]]:
    return [(w["kind"], w["text"]) for w in document["words"]]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "labels",
    [("deliver/a", "deliver/b"), ("deliver/b",), ()],
    ids=["two labels", "one label left", "the last label withdrawn"],
)
def test_an_owed_commit_binds_before_every_newer_commit(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], labels: tuple[str, ...]
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    for label in labels:
        builds.declare(label, C2)
    builds.serve()
    document = fetched(publisher, fake_github)
    (bound,) = document["sets"]
    assert bound["commit"] == (C2 if labels else C3)
    # Without the tag, C3's record names the owed C2 superseded.
    assert delivery_of(bound)["supersedes"] == ([] if labels else [C2])
    shown = ", ".join(labels)
    assert said(document) == ([waits(C3, C2, shown), owed_notice(C2, shown)] if labels else [])


@pytest.mark.heavy
def test_owed_commits_are_delivered_in_their_order_one_pass_each(
    publisher: Publisher, fake_github: GitHub
) -> None:
    builds = Builds(fake_github, publisher.root, "none")
    for run, commit in ((102, C2), (103, C3), (104, C4), (105, C5)):
        builds.qualify(run, commit)
    builds.declare("deliver/first", C2)
    builds.declare("deliver/second", C4)
    builds.serve(chain=(C5, C4, C3, C2, C1))
    passes = [
        (C2, [], [waits(C5, C2, "deliver/first"), owed_notice(C2, "deliver/first")]),
        (C4, [C3], [waits(C5, C4, "deliver/second"), owed_notice(C4, "deliver/second")]),
        (C5, [], []),
    ]
    delivered: list[str] = []
    for commit, supersedes, notices in passes:
        result, document = full_pass(publisher, fake_github)
        assert result.returncode == 0, result.stderr
        assert document["delivered"] == [f"{BUILDER}@{commit}"]
        fetch = publisher.document("fetch")
        (bound,) = fetch["sets"]
        assert delivery_of(bound)["supersedes"] == supersedes
        assert said(fetch) == notices
        delivered.append(commit)
        assert [c for c in (C2, C3, C4, C5) if publisher.tag("ghcr.io", f"{c}.delivery")] == (
            delivered
        )
        publisher.fresh_pass()


LINK = '<https://api.github.com/repositories/1/git/matching-refs/tags/deliver?page=2>; rel="next"'
UNREADABLE = "GitHub answered an unreadable body for {path}: nothing changed this pass"


def type_conflict(builder: str, sha: str, path: str, types: str) -> str:
    return (
        f"GitHub answered conflicting object types for {builder}@{sha} at {path} ({types}): "
        "nothing changed this pass"
    )


# Each case: builder B's answer, then whether B binds (its commit), refuses (its word's status) or
# stops the pass (the last line).
DECLARATION_ANSWERS: dict[str, tuple[tuple[int, dict[str, str], bytes], str, str]] = {
    "an empty answer": ((200, {}, b"[]"), "binds", C3),
    "a tag": ((200, {}, json.dumps(refs(("deliver/a", "commit", C2))).encode()), "binds", C2),
    "a nested label": (
        (200, {}, json.dumps(refs(("deliver/team/a", "commit", C2))).encode()),
        "binds",
        C2,
    ),
    "an adjacent namespace": (
        (200, {}, json.dumps(refs(("deliverable/a", "commit", C2))).encode()),
        "binds",
        C3,
    ),
    "a 404": (
        (404, {}, b'{"message":"Not Found"}'),
        "stops",
        "GitHub answered 404 for {path}: nothing changed this pass",
    ),
    "a 409": (
        (409, {}, b'{"message":"Git Repository is empty."}'),
        "stops",
        "GitHub answered 409 for {path}: nothing changed this pass",
    ),
    "an object": (
        (200, {}, json.dumps(refs(("deliver/a", "commit", C2))[0]).encode()),
        "stops",
        UNREADABLE,
    ),
    "two JSON values": ((200, {}, b"[] []"), "stops", UNREADABLE),
    "a ref that is not a string": (
        (200, {}, json.dumps([{"ref": 7, "object": {"type": "commit", "sha": C2}}]).encode()),
        "stops",
        UNREADABLE,
    ),
    "an object ID that is not forty hex": (
        (200, {}, json.dumps(refs(("deliver/a", "commit", C2[:39]))).encode()),
        "stops",
        UNREADABLE,
    ),
    "an object ID with a trailing line break": (
        (200, {}, json.dumps(refs(("deliver/a", "commit", C2 + "\n"))).encode()),
        "stops",
        UNREADABLE,
    ),
    "an invalid full ref outside the selected namespace": (
        (200, {}, json.dumps(refs(("deliverable/.hidden", "commit", C2))).encode()),
        "stops",
        UNREADABLE,
    ),
    "an object of no Git type": (
        (200, {}, json.dumps(refs(("deliver/a", "gift", C2))).encode()),
        "stops",
        UNREADABLE,
    ),
    "one ref twice": (
        (200, {}, json.dumps(refs(("deliver/a", "commit", C2)) * 2).encode()),
        "stops",
        UNREADABLE,
    ),
    "a repeated field": (
        (
            200,
            {},
            (
                '[{"ref":"refs/tags/deliver/a","ref":"refs/tags/deliver/b",'
                f'"object":{{"type":"commit","sha":"{C2}"}}}}]'
            ).encode(),
        ),
        "stops",
        UNREADABLE,
    ),
    "one object of two types": (
        (200, {}, json.dumps(refs(("deliver/a", "commit", C2), ("deliver/b", "tag", C2))).encode()),
        "stops",
        type_conflict("keroack/b", C2, "{path}", "commit, tag"),
    ),
    **{
        f"an invalid ref with {suffix!r}": (
            (200, {}, json.dumps(refs((f"deliver/{suffix}", "commit", C2))).encode()),
            "stops",
            UNREADABLE,
        )
        for suffix in (
            "",
            "a..b",
            "a.lock/b",
            "a//b",
            "a.",
            "a\nforged",
            "a\x00",
            "a@{b",
            "a:b",
            "a\\b",
            "a b",
            "a[b",
        )
    },
    "a next page": ((200, {"Link": LINK}, b"[]"), "refuses", "200 with a next page"),
    "over its bound": ((200, {}, b"[" + b" " * 1048576 + b"]"), "refuses", "more bytes"),
    "a rate limit": ((429, {}, b"<html>limited</html>"), "refuses", "429 (a rate limit)"),
    "a rate limit past the bound": (
        (429, {"retry-after": "60"}, b" " * 1048577),
        "refuses",
        "429 (a rate limit)",
    ),
    "a 403 rate limit": (
        (403, {"x-ratelimit-remaining": "0"}, b""),
        "refuses",
        "403 (a rate limit)",
    ),
    "a refused token": (
        (403, {}, b'{"message":"Forbidden"}'),
        "stops",
        "GitHub refused the read token (403): nothing read, nothing changed",
    ),
    "a refused token past the bound": (
        (403, {}, b" " * 1048577),
        "stops",
        "GitHub refused the read token (403): nothing read, nothing changed",
    ),
    "an unexpected status past the bound": (
        (409, {}, b" " * 1048577),
        "stops",
        "GitHub answered 409 for {path}: nothing changed this pass",
    ),
}


@pytest.fixture
def declaration_builders(
    publisher: Publisher, fake_github: GitHub, tmp_path: Path
) -> dict[str, Builds]:
    builders = {}
    lines = publisher.table_lines()[:-1]
    write_survey(publisher)
    for runs, builder in zip((100, 300, 500), ("keroack/a", "keroack/b", "keroack/c"), strict=True):
        name = builder.removeprefix("keroack/") + "-service"
        lines.append(f"builder {builder} {BUILD} none workflow_dispatch {name}")
        (tmp_path / name).mkdir()
        builds = Builds(fake_github, tmp_path / name, "none", {name: name}, builder)
        builds.qualify(runs + 2, C2)
        builds.qualify(runs + 3, C3)
        builds.serve()
        builders[builder] = builds
    publisher.table.write_text("\n".join(lines) + "\n")
    return builders


@pytest.mark.heavy
@pytest.mark.parametrize("case", DECLARATION_ANSWERS)
def test_each_builder_reads_one_complete_declaration_before_it_binds(
    publisher: Publisher, fake_github: GitHub, declaration_builders: dict[str, Builds], case: str
) -> None:
    response, outcome, expected = DECLARATION_ANSWERS[case]
    path = f"/repos/keroack/b{DECLARATIONS}"
    fake_github.routes[path] = response
    result = publisher.fetch(fake_github.url)
    reads = [fake_github.paths().count(f"/repos/{b}{DECLARATIONS}") for b in declaration_builders]
    if outcome == "stops":
        assert result.returncode == 1
        assert result.stderr.splitlines()[-1] == expected.format(path=path)
        assert not (publisher.work / "fetch.json").exists()
        assert reads == [1, 1, 0]
        return
    assert result.returncode == 0, result.stderr
    document = publisher.document("fetch")
    bound = {s["builder"]: s["commit"] for s in document["sets"]}
    assert bound == {"keroack/a": C3, "keroack/c": C3} | (
        {"keroack/b": expected} if outcome == "binds" else {}
    )
    refusals = {
        "200 with a next page": incomplete("keroack/b", expected, path),
        "more bytes": incomplete("keroack/b", "more bytes than its bound", path),
        "429 (a rate limit)": f17("keroack/b", expected, path),
        "403 (a rate limit)": f17("keroack/b", expected, path),
    }
    if outcome == "refuses":
        assert document["words"] == [{"kind": "refused", "set": None, "text": refusals[expected]}]
    else:
        label = (
            json.loads(response[2])[0]["ref"].removeprefix("refs/tags/") if expected == C2 else ""
        )
        assert said(document) == (
            [waits(C3, C2, label, "keroack/b"), owed_notice(C2, label, builder="keroack/b")]
            if label
            else []
        )
    assert reads == [1, 1, 1]
    calls = [json.loads(line) for line in publisher.curl_log.read_text().splitlines()]
    for call in calls:
        paged = call["arguments"][-1].endswith(DECLARATIONS) or "head_sha=" in call["arguments"][-1]
        assert call["writeout"].count("\n") == (3 if paged else 2)
    (b_call,) = [c for c in calls if c["arguments"][-1] == fake_github.url + path]
    status, headers, _ = response
    fields = (headers.get(name, "") for name in ("x-ratelimit-remaining", "retry-after", "Link"))
    assert b_call["writeout"] == "\n".join((str(status), *fields))
    if case == "a rate limit past the bound":
        assert b_call["code"] == 63


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case", ["direct", "annotations", "side row", "side row reversed", "named second parent"]
)
def test_every_object_type_agrees_before_binding(
    publisher: Publisher, fake_github: GitHub, declaration_builders: dict[str, Builds], case: str
) -> None:
    builder = "keroack/b"
    base = f"/repos/{builder}"
    b = declaration_builders[builder]
    b.qualify(304, C4)
    b.serve(chain=(C4, C3, C2, C1))
    sha, types = X[0], "commit, tree"
    path, tags = base + DECLARATIONS, []
    entries = [("deliver/a", "tree", sha)]
    if case == "direct":
        sha, types = C2, "commit, tag"
        entries = [("deliver/a", "commit", sha), ("deliver/b", "tag", T1)]
        path = f"{base}/git/tags/{T1}"
        tags = [path]
        answer(fake_github, path, {"sha": T1, "object": {"type": "tag", "sha": sha}})
        answer(
            fake_github,
            f"{base}/git/tags/{sha}",
            {"sha": sha, "object": {"type": "tree", "sha": X[0]}},
        )
    elif case == "annotations":
        types = "blob, tree"
        entries = [("deliver/a", "tag", T1), ("deliver/b", "tag", T2)]
        tags = [f"{base}/git/tags/{t}" for t in (T1, T2)]
        path = tags[-1]
        for tag, tag_path, kind in zip((T1, T2), tags, ("tree", "blob"), strict=True):
            answer(fake_github, tag_path, {"sha": tag, "object": {"type": kind, "sha": sha}})
    elif case.startswith("side row"):
        entries.append(("deliver/b", "commit", C2))
        if case.endswith("reversed"):
            entries.reverse()
        write_survey(publisher, mirror={"b-service": {f"{sha}.delivery": ANOTHER}})
        page = f"{base}/commits"
        answer(fake_github, page, history((C4, C3), (C3, C2)))
        path = f"{page}?sha={C2}&per_page=100"
        answer(fake_github, path, history((C2, C1), (C1,), (sha,)))
    else:
        answer(fake_github, f"{base}/commits", history((C4, C3, sha), (C3, C2), (C2, C1), (C1,)))
    answer(fake_github, base + DECLARATIONS, refs(*entries))

    result = publisher.fetch(fake_github.url)

    assert result.returncode == 1
    assert result.stderr.splitlines() == [type_conflict(builder, sha, path, types)]
    assert not (publisher.work / "fetch.json").exists()
    paths = fake_github.paths()
    assert [paths.count(f"/repos/{b}{DECLARATIONS}") for b in declaration_builders] == [1, 1, 0]
    assert not any(p.startswith("/repos/keroack/c/") for p in paths)
    assert not any(
        r["path"].startswith(base)
        and (r["path"].startswith(base + "/contents/") or "head_sha=" in r["query"])
        for r in fake_github.requests
    )
    assert [p for p in paths if p.startswith(base + "/git/tags/")] == tags


MERGED = history((C4, C3, C9), (C9, C8), (C8,), (C3, C2))
ROOTED = history((C2, C1), (C1, C0), (C0,))


def continued_history(github: GitHub) -> GitHub:
    path = anchored(C2)
    github.routes[path] = (
        200,
        {"Link": f'<{github.url}{path}&page=2>; rel="next"'},
        json.dumps(ROOTED).encode(),
    )
    return github


# Each case: what GitHub answers beyond C4's first-parent chain to C1, the mirrored C1, then the
# commits fetch binds with its words and the anchors of the commits it reads, or the line that
# stops the pass. The last field is its ordered tag-object reads.
PLACEMENTS: dict[str, tuple[Callable[[GitHub, Publisher], object], str, Any, list[str]]] = {
    "an owed commit past a page a merge filled": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C2)),
            answer(g, PAGE, MERGED),
            continued_history(g),
        ),
        "binds",
        ([C2], [waits(C4, C2, "deliver/a"), owed_notice(C2, "deliver/a")], [C4, C2]),
        [],
    ),
    "a side commit the first page lists": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C9)),
            answer(g, PAGE, MERGED),
            continued_history(g),
        ),
        "binds",
        ([C4], [outside("commit", C9, "deliver/a", C4)], [C4, C2]),
        [],
    ),
    "an older candidate only the further page reaches": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C9)),
            answer(g, PAGE, MERGED),
            answer(g, anchored(C2), ROOTED),
            only(g, C2),
        ),
        "binds",
        ([], [outside("commit", C9, "deliver/a", C4)], [C4, C2]),
        [],
    ),
    "a commit behind a mirrored one": (
        lambda g, p: (declared(g, ("deliver/a", "commit", C2)), mirrored_three(p)),
        "binds",
        ([C4], [late(C2, "deliver/a", C3)], [C4]),
        [],
    ),
    "a commit behind a mirrored one on a continued page": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C2)),
            mirrored_three(p),
            answer(g, PAGE, history((C4, C3), (C3, C2))),
            continued_history(g),
        ),
        "binds",
        ([C4], [late(C2, "deliver/a", C3)], [C4, C2]),
        [],
    ),
    "an anchor its page lacks": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C9)),
            answer(g, PAGE, MERGED),
            answer(g, anchored(C2), history((C1, C0), (C0,))),
        ),
        "stops",
        UNREADABLE.format(path=anchored(C2)),
        [],
    ),
    "a parent another page contradicts": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C9)),
            answer(g, PAGE, MERGED),
            answer(g, anchored(C2), history((C2, C1), (C1,), (C3, C1))),
        ),
        "stops",
        UNREADABLE.format(path=anchored(C2)),
        [],
    ),
    "two rows for one commit": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C2)),
            answer(g, PAGE, history((C4, C3), (C3, C2), (C2, C1), (C1,), (C3, C1))),
        ),
        "stops",
        UNREADABLE.format(path=anchored(C4)),
        [],
    ),
    "a repeated parents field": (
        lambda g, p: answer(
            g,
            PAGE,
            json.dumps(history((C4, C3), (C3, C2), (C2, C1), (C1,)))
            .replace('"parents"', '"parents": [], "parents"', 1)
            .encode(),
        ),
        "stops",
        UNREADABLE.format(path=anchored(C4)),
        [],
    ),
    "a cycle of first parents": (
        lambda g, p: answer(g, PAGE, history((C4, C3), (C3, C2), (C2, C3))),
        "stops",
        f"GitHub answered first parents of {BUILDER} from {C4} that form a cycle: "
        "nothing changed this pass",
        [],
    ),
    "the allowance spent": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C9)),
            answer(g, PAGE, history((C4, C3), (C3, X[0]))),
            [answer(g, anchored(X[n]), history((X[n], X[n + 1]))) for n in range(9)],
        ),
        "binds",
        ([], [unresolved("deliver/a", "the bound of 8 further reads", C4, X[7])], [C4, *X[:8]]),
        [],
    ),
    "seven tags past a page GitHub does not hold": (
        lambda g, p: (
            declared(g, *((f"deliver/t{n}", "commit", X[n]) for n in range(1, 8))),
            answer(g, PAGE, history((C4, C3), (C3, X[0]))),
            missing(g, anchored(X[0])),
        ),
        "binds",
        (
            [],
            [
                unresolved(
                    "deliver/t1, deliver/t2, deliver/t3, deliver/t4, deliver/t5, 2 more",
                    f"GitHub's 404 for {anchored(X[0])}",
                    C4,
                    C3,
                )
            ],
            [C4, X[0]],
        ),
        [],
    ),
    "a further page answered 422": (
        lambda g, p: (
            declared(g, ("deliver/a", "commit", C9)),
            answer(g, PAGE, MERGED),
            answered_at(g, anchored(C2), 422),
        ),
        "stops",
        f"GitHub answered 422 for {anchored(C2)}: nothing changed this pass",
        [],
    ),
    "an annotated tag": (
        lambda g, p: (declared(g, ("deliver/a", "tag", T1)), tag_object(g, T1, "commit", C2)),
        "binds",
        ([C2], [waits(C4, C2, "deliver/a"), owed_notice(C2, "deliver/a")], [C4]),
        [T1],
    ),
    "a nested annotation": (
        lambda g, p: (
            declared(g, ("deliver/a", "tag", T1)),
            tag_object(g, T1, "tag", T2),
            tag_object(g, T2, "commit", C2),
        ),
        "binds",
        ([C2], [waits(C4, C2, "deliver/a"), owed_notice(C2, "deliver/a")], [C4]),
        [T1, T2],
    ),
    "an annotated tag of the mirrored commit": (
        lambda g, p: (declared(g, ("deliver/a", "tag", T1)), tag_object(g, T1, "commit", C1)),
        "binds",
        ([C4], [], [C4]),
        [T1],
    ),
    "an annotated tree": (
        lambda g, p: (declared(g, ("deliver/a", "tag", T1)), tag_object(g, T1, "tree", TREE)),
        "binds",
        ([C4], [outside("tree", TREE, "deliver/a", C4)], [C4]),
        [T1],
    ),
    "an annotated tree beside a first page a merge filled": (
        lambda g, p: (
            declared(g, ("deliver/a", "tag", T1)),
            tag_object(g, T1, "tree", TREE),
            answer(g, PAGE, MERGED),
            answer(g, anchored(C2), ROOTED),
        ),
        "binds",
        ([C4], [outside("tree", TREE, "deliver/a", C4)], [C4]),
        [T1],
    ),
    "a tag on a blob beside more history than the bound reads": (
        lambda g, p: (
            declared(g, ("deliver/a", "blob", BLOB)),
            answer(g, PAGE, history((C4, C3), (C3, X[0]))),
            [answer(g, anchored(X[n]), history((X[n], X[n + 1]))) for n in range(9)],
        ),
        "binds",
        ([C4], [outside("blob", BLOB, "deliver/a", C4)], [C4]),
        [],
    ),
    "a tag object GitHub does not hold": (
        lambda g, p: declared(g, ("deliver/a", "tag", T1)),
        "binds",
        (
            [],
            [unresolved("deliver/a", f"GitHub's 404 for /repos/{BUILDER}/git/tags/{T1}", C4, C1)],
            [C4],
        ),
        [T1],
    ),
    "a cycle of tag objects": (
        lambda g, p: (
            declared(g, ("deliver/a", "tag", T1)),
            tag_object(g, T1, "tag", T2),
            tag_object(g, T2, "tag", T1),
        ),
        "binds",
        ([], [unresolved("deliver/a", f"a cycle of tag objects at {T1}", C4, C1)], [C4]),
        [T1, T2],
    ),
    "a tag object two declarations reach, the direct one first": (
        lambda g, p: (
            declared(g, ("deliver/a", "tag", T1), ("deliver/b", "tag", T3)),
            tag_object(g, T1, "commit", C2),
            tag_object(g, T3, "tag", T1),
        ),
        "binds",
        (
            [C2],
            [waits(C4, C2, "deliver/a, deliver/b"), owed_notice(C2, "deliver/a, deliver/b")],
            [C4],
        ),
        [T1, T3],
    ),
    "a tag object two declarations reach, the nested one first": (
        lambda g, p: (
            declared(g, ("deliver/a", "tag", T3), ("deliver/b", "tag", T1)),
            tag_object(g, T3, "tag", T1),
            tag_object(g, T1, "commit", C2),
        ),
        "binds",
        (
            [C2],
            [waits(C4, C2, "deliver/a, deliver/b"), owed_notice(C2, "deliver/a, deliver/b")],
            [C4],
        ),
        [T3, T1],
    ),
    "a tag object of another ID": (
        lambda g, p: (
            declared(g, ("deliver/a", "tag", T1)),
            answer(
                g,
                f"/repos/{BUILDER}/git/tags/{T1}",
                {"sha": T2, "object": {"type": "commit", "sha": C2, "url": "u"}},
            ),
        ),
        "stops",
        UNREADABLE.format(path=f"/repos/{BUILDER}/git/tags/{T1}"),
        [T1],
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", PLACEMENTS)
def test_fetch_places_each_declaration_by_first_parents_from_the_head(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    setup, outcome, expected, tag_ids = PLACEMENTS[case]
    builds = world()
    for run, commit in ((102, C2), (103, C3), (104, C4)):
        builds.qualify(run, commit)
    builds.serve(chain=(C4, C3, C2, C1))
    setup(fake_github, publisher)
    result = publisher.fetch(fake_github.url)
    assert [path for path in fake_github.paths() if "/git/tags/" in path] == [
        f"/repos/{BUILDER}/git/tags/{sha}" for sha in tag_ids
    ]
    if outcome == "stops":
        assert result.returncode == 1
        assert result.stderr.splitlines()[-1] == expected
        assert not (publisher.work / "fetch.json").exists()
        return
    commits, words_said, anchors = expected
    assert result.returncode == 0, result.stderr
    document = publisher.document("fetch")
    assert [s["commit"] for s in document["sets"]] == commits
    assert said(document) == words_said
    assert [r["query"] for r in fake_github.requests if r["path"] == PAGE] == [
        f"sha={anchor}&per_page=100" for anchor in anchors
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("field", ["ref via", "ref label", "tag label"])
def test_tag_placement_uses_only_the_ref_and_typed_object_ids(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], field: str
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(104, C4)
    builds.serve(chain=(C4, C3, C2, C1))
    namespace = f"/repos/{BUILDER}{DECLARATIONS}"
    tag = f"/repos/{BUILDER}/git/tags/{T1}"
    declarations = refs(("deliver/a", "tag", T1))
    if field == "ref via":
        declarations[0]["object"].update(via=[T1], label="forged")
    elif field == "ref label":
        declarations[0]["object"]["label"] = "forged"
    answer(fake_github, namespace, declarations)
    tag_object(fake_github, T1, "commit", C2)
    if field == "tag label":
        reply = json.loads(fake_github.routes[tag][2])
        reply["object"]["label"] = "forged"
        answer(fake_github, tag, reply)

    document = fetched(publisher, fake_github)

    assert [p for p in fake_github.paths() if "/git/tags/" in p] == [tag]
    assert [s["commit"] for s in document["sets"]] == [C2]
    assert said(document) == [waits(C4, C2, "deliver/a"), owed_notice(C2, "deliver/a")]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case", ["tree", "404", "cycle", "independent cycle", "inexact record tag"]
)
def test_only_a_resolved_commit_can_use_exact_mirror_membership(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(104, C4)
    builds.serve(chain=(C4, C3, C2, C1))
    tag = f"/repos/{BUILDER}/git/tags/{T1}"
    last = C1
    tags: list[str] = []
    if case == "tree":
        declared(fake_github, ("deliver/a", "tree", TREE))
        witness = f"{TREE}.delivery"
        commits, words = [C4], [outside("tree", TREE, "deliver/a", C4)]
    elif case == "inexact record tag":
        declared(fake_github, ("deliver/a", "commit", C2))
        witness = f"{C2}.delivery\n"
        commits, words = [C2], [waits(C4, C2, "deliver/a"), owed_notice(C2, "deliver/a")]
    else:
        witness = f"{T1}.delivery"
        entries = [("deliver/a", "tag", T1)]
        tags = [tag]
        if case == "404":
            missing(fake_github, tag)
            gap = f"GitHub's 404 for {tag}"
        else:
            tag_object(fake_github, T1, "tag", T2)
            tag_object(fake_github, T2, "tag", T1)
            tags.append(f"/repos/{BUILDER}/git/tags/{T2}")
            gap = f"a cycle of tag objects at {T1}"
        if case == "independent cycle":
            answer(fake_github, PAGE, history((C4, C3), (C3, C2)))
            entries.append(("deliver/b", "commit", C2))
            last = C3
        declared(fake_github, *entries)
        commits, words = [], [unresolved("deliver/a", gap, C4, last)]
    write_survey(publisher, mirror={NAME: DELIVERED | {witness: ANOTHER}})

    document = fetched(publisher, fake_github)

    assert [p for p in fake_github.paths() if "/git/tags/" in p] == tags
    assert [r["query"] for r in fake_github.requests if r["path"] == PAGE] == [
        f"sha={C4}&per_page=100"
    ]
    assert said(document) == words
    assert [s["commit"] for s in document["sets"]] == commits


@pytest.mark.heavy
@pytest.mark.parametrize(
    "case",
    [
        "cached suffix",
        "cycle",
        "fresh ninth",
        "eighth 404",
        "404 with independent tag",
        "nine tag objects",
        "seven tags and history",
        "eight tags then history",
    ],
)
def test_supplementary_reads_share_eight_requests(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(104, C4)
    builds.serve(chain=(C4, C3, C2, C1))
    tags = [T1, T2, T3, *X[:6]]
    paths = [f"/repos/{BUILDER}/git/tags/{sha}" for sha in tags]
    reads, labels, last = paths[:8], "deliver/a", C1
    entries = [("deliver/a", "tag", T1)]
    bound = "the bound of 8 further reads"
    gap, notices, owed = bound, [], []
    if case in {"nine tag objects", "seven tags and history", "eight tags then history"}:
        count = {"nine tag objects": 9, "seven tags and history": 7, "eight tags then history": 8}[
            case
        ]
        for tag, successor in itertools.pairwise(tags[:count]):
            tag_object(fake_github, tag, "tag", successor)
        tag_object(fake_github, tags[count - 1], "commit", C2)
        if count < 9:
            answer(fake_github, PAGE, history((C4, C3), (C3, C2)))
            # C2's row suffices to place C2, although the row for its named parent is still missing.
            answer(fake_github, anchored(C2), history((C2, C1)))
            last = C3
            if count == 7:
                reads, gap = [*paths[:7], anchored(C2)], ""
    else:
        entries.append(("deliver/b", "tag", T2))
        labels = "deliver/b"
        tag_object(fake_github, T1, "commit", C2)
        for tag, successor in itertools.pairwise(tags[1:8]):
            tag_object(fake_github, tag, "tag", successor)
        if case == "cached suffix":
            tag_object(fake_github, tags[7], "tag", T1)
            gap, labels = "", "deliver/a, deliver/b"
        elif case == "cycle":
            tag_object(fake_github, tags[7], "tag", T2)
            entries.append(("deliver/c", "commit", C9))
            answer(fake_github, PAGE, history((C4, C3), (C3, C2)))
            gap, last = f"a cycle of tag objects at {T2}", C3
        elif case == "fresh ninth":
            tag_object(fake_github, tags[7], "tag", tags[8])
            owed = [owed_notice(C2, "deliver/a", "not bound this pass")]
        else:
            missing(fake_github, paths[7])
            gap = f"GitHub's 404 for {paths[7]}"
            owed = [owed_notice(C2, "deliver/a", "not bound this pass")]
            if case == "404 with independent tag":
                entries += [("deliver/c", "tag", tags[8]), ("deliver/d", "tree", TREE)]
                notices = [outside("tree", TREE, "deliver/d", C4)]
    declared(fake_github, *entries)

    document = fetched(publisher, fake_github)

    assert [
        f"{r['path']}?{r['query']}" if r["query"] else r["path"]
        for r in fake_github.requests
        if r["path"] == PAGE or "/git/tags/" in r["path"]
    ] == [anchored(C4), *reads]
    assert [s["commit"] for s in document["sets"]] == ([] if gap else [C2])
    assert said(document) == (
        [*notices, unresolved(labels, gap, C4, last), *owed]
        if gap
        else [waits(C4, C2, labels), owed_notice(C2, labels)]
    )
    assert not any(
        r["path"] == DESCRIPTOR_PATH and r["query"] == f"ref={C4}" for r in fake_github.requests
    )


@pytest.mark.heavy
@pytest.mark.parametrize("source", ["tag", "history"])
@pytest.mark.parametrize(
    "case", ["oversized", "continued", "rate limit", "404", "refused token past the bound"]
)
def test_supplementary_metadata_status_and_continuation(
    publisher: Publisher,
    fake_github: GitHub,
    declaration_builders: dict[str, Builds],
    case: str,
    source: str,
) -> None:
    builder = "keroack/b"
    base = f"/repos/{builder}"
    last = C1
    body: object
    if source == "tag":
        answer(fake_github, base + DECLARATIONS, refs(("deliver/a", "tag", T1)))
        path = f"{base}/git/tags/{T1}"
        body = {"sha": T1, "object": {"type": "commit", "sha": C2}}
    else:
        answer(fake_github, base + DECLARATIONS, refs(("deliver/a", "commit", C2)))
        answer(fake_github, base + "/commits", history((C3, C2)))
        path = f"{base}/commits?sha={C2}&per_page=100"
        body = history((C2, C1), (C1,))
        last = C3
    encoded = json.dumps(body).encode()
    separator = "&" if source == "history" else "?"
    link = f'<{fake_github.url}{path}{separator}page=2>; rel="next"'
    reply, status = {
        "oversized": ((200, {}, encoded + b" " * 1048576), "more bytes than its bound"),
        "continued": ((200, {"Link": link}, encoded), "200 with a next page"),
        "rate limit": ((429, {}, b" " * 1048577), "429 (a rate limit)"),
        "404": ((404, {}, b""), "404"),
        "refused token past the bound": ((403, {}, b" " * 1048577), "403"),
    }[case]
    fake_github.routes[path] = reply

    result = publisher.fetch(fake_github.url)
    reads = [fake_github.paths().count(f"/repos/{b}{DECLARATIONS}") for b in declaration_builders]
    calls = [json.loads(line) for line in publisher.curl_log.read_text().splitlines()]
    (call,) = [c for c in calls if c["arguments"][-1] == fake_github.url + path]
    if case in {"oversized", "rate limit", "refused token past the bound"}:
        assert call["code"] == 63
    if case == "refused token past the bound":
        assert result.returncode == 1
        assert (
            result.stderr.splitlines()[-1]
            == "GitHub refused the read token (403): nothing read, nothing changed"
        )
        assert reads == [1, 1, 0]
        assert not (publisher.work / "fetch.json").exists()
        return

    assert result.returncode == 0, result.stderr
    document = publisher.document("fetch")
    bound = [("keroack/a", C3), ("keroack/c", C3)]
    if case == "continued" and source == "history":
        bound.insert(1, (builder, C2))
        words = [waits(C3, C2, "deliver/a", builder), owed_notice(C2, "deliver/a", builder=builder)]
    else:
        words = [
            ("refused", f17(builder, status, path))
            if case == "rate limit"
            else unresolved("deliver/a", f"GitHub's {status} for {path}", C3, last, builder)
        ]
    assert [(s["builder"], s["commit"]) for s in document["sets"]] == bound
    assert said(document) == words
    assert reads == [1, 1, 1]


@pytest.mark.heavy
def test_a_late_tag_is_refused_on_every_pass_beside_newer_deliveries(
    publisher: Publisher, fake_github: GitHub
) -> None:
    builds = Builds(fake_github, publisher.root, "none")
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.serve(chain=(C3, C2, C1))
    assert full_pass(publisher, fake_github)[1]["delivered"] == [f"{BUILDER}@{C3}"]
    record = publisher.tag("ghcr.io", f"{C3}.delivery")
    builds.qualify(104, C4)
    builds.declare("deliver/a", C2)
    builds.serve(chain=(C4, C3, C2, C1))
    for delivered, boundary in ((C4, C3), (None, C4)):
        publisher.fresh_pass()
        result, document = full_pass(publisher, fake_github)
        assert result.returncode == 1
        assert result.stdout.startswith(f"delivery of {PROJECT}: {int(bool(delivered))} delivered")
        assert document["delivered"] == ([f"{BUILDER}@{delivered}"] if delivered else [])
        fetch = publisher.document("fetch")
        assert [w["set"] for w in fetch["words"]] == [f"{BUILDER}@{C2}"]
        assert said(fetch) == [late(C2, "deliver/a", boundary)]
        assert C2 not in [s["commit"] for s in fetch["sets"]]
        assert publisher.tag("ghcr.io", f"{C2}.delivery") is None
        assert publisher.tag("ghcr.io", f"{C3}.delivery") == record


@pytest.mark.heavy
def test_both_binding_loops_end_at_the_oldest_owed_commit(
    publisher: Publisher, fake_github: GitHub
) -> None:
    builds = Builds(fake_github, publisher.root, "none")
    builds.qualify(100, C0)
    builds.serve(chain=(C0,))
    assert full_pass(publisher, fake_github)[1]["delivered"] == [f"{BUILDER}@{C0}"]
    # C1 and C3 are left pending: imported, never mirrored.
    for run, chain in ((101, (C1, C0)), (103, (C3, C2, C1, C0))):
        builds.qualify(run, chain[0])
        builds.serve(chain=chain)
        publisher.fresh_pass()
        assert publisher.survey().returncode == 0
        fetched(publisher, fake_github)
        imported(publisher)
    builds.qualify(102, C2)
    builds.qualify(104, C4)
    builds.declare("deliver/a", C2)
    builds.serve(chain=(C5, C4, C3, C2, C1, C0))
    publisher.fresh_pass()
    assert publisher.survey().returncode == 0
    document = fetched(publisher, fake_github)
    # The older pending C1 first, then the owed C2; the newer pending C3 and candidate C4 wait,
    # C3 without a hold.
    assert [s["commit"] for s in document["sets"]] == [C1, C2]
    assert said(document) == [waits(C5, C2, "deliver/a"), owed_notice(C2, "deliver/a")]
    imported(publisher)
    result, mirror = mirrored(publisher)
    assert result.returncode == 0, result.stderr
    assert mirror["delivered"] == [f"{BUILDER}@{C1}", f"{BUILDER}@{C2}"]
    # Generic reconciliation may copy C3's image tag; never a newer record.
    assert publisher.tag("ghcr.io", C3) == publisher.tag(HARBOR, C3)
    assert [c for c in (C3, C4) if publisher.tag("ghcr.io", f"{c}.delivery")] == []


@pytest.mark.heavy
def test_an_owed_head_follows_its_mirrored_boundarys_sibling_rebind(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], tmp_path: Path
) -> None:
    builds = world(targets={NAME: NAME, WORKER: WORKER})
    builds.qualify(103, C3)
    builds.serve()
    layers = candidate_record(publisher, fake_github)
    worker = pulled(tmp_path, WORKER, layers)
    service = {**DELIVERED, f"{C3}.delivery": pulled(tmp_path, NAME, layers)["digest"]}
    harbor = {NAME: service, WORKER: {f"{C3}.delivery": worker["digest"]}}
    write_survey(publisher, harbor=harbor, mirror={NAME: service}, records=[worker])
    builds.qualify(104, C4)
    builds.declare("deliver/a", C4)
    builds.serve(chain=(C4, C3, C2, C1))
    document = fetched(publisher, fake_github)
    assert [s["commit"] for s in document["sets"]] == [C3, C4]
    assert document["sets"][0]["record"]["layout"] == worker["layout"]
    assert said(document) == [owed_notice(C4, "deliver/a")]


QUERY = f"?branch=main&head_sha={C2}&per_page=100"


def targeted(workflow: str) -> str:
    return f"/repos/{BUILDER}/actions/workflows/{workflow.rsplit('/', 1)[1]}/runs{QUERY}"


def lookup(workflow: str) -> str:
    return (
        f"{BUILDER}@{C2}: GitHub's runs of {workflow} for it at {targeted(workflow)} are "
        "incomplete or contradict its listing: none is taken to be absent, and nothing of "
        f"{BUILDER} is bound this pass: refused"
    )


def listing(
    builds: Builds,
    workflow: str,
    *runs: dict[str, Any],
    query: str = "",
    headers: dict[str, str] | None = None,
    **fields: Any,
) -> Builds:
    """GitHub's listing of the workflow's runs on main, or its answer to that query."""
    path = f"/repos/{BUILDER}/actions/workflows/{workflow.rsplit('/', 1)[1]}/runs{query}"
    body = {"total_count": len(runs), "workflow_runs": list(runs)} | fields
    builds.github.routes[path] = (200, headers or {}, json.dumps(body).encode())
    return builds


def exact(builds: Builds, workflow: str, *runs: dict[str, Any], **fields: Any) -> Builds:
    """GitHub's answer to the exact query for C2's runs of the workflow."""
    return listing(builds, workflow, *runs, query=QUERY, **fields)


def of(builds: Builds, workflow: str, commit: str) -> dict[str, Any]:
    return next(r for r in builds.runs[workflow] if r["head_sha"] == commit)


def served(builds: Builds) -> Builds:
    builds.serve()
    return builds


def limited_at(builds: Builds, path: str) -> Builds:
    builds.github.routes[path] = (429, {}, b"<html>a rate limit</html>")
    return builds


# Each case: the row's form, what changes from C2 and C3 qualified with C2 tagged, then the build
# run, checks run and archive artifact C2 binds with, or None, and the refusal said, if any.
LOOKUPS: dict[
    str, tuple[str, Callable[[Builds], object], tuple[int, int | None, int] | None, str]
] = {
    "a build run only the exact query lists": (
        "none",
        lambda b: listing(b, BUILD, of(b, BUILD, C3)),
        (102, None, 1020),
        "",
    ),
    "a checks run only the exact query lists": (
        "checks",
        lambda b: listing(b, CHECKS, of(b, CHECKS, C3)),
        (102, 202, 1020),
        "",
    ),
    "the current attempt's archive": (
        "none",
        lambda b: (
            b.artifact(
                102, 1029, C2, f"{NAME}.oci.tar", b.archives[102], created_at=b.github.stamp(600)
            ),
            served(b),
            listing(
                b,
                BUILD,
                of(b, BUILD, C3),
                of(b, BUILD, C2) | {"run_attempt": 1, "run_started_at": b.github.stamp(600)},
            ),
            exact(b, BUILD, of(b, BUILD, C2) | {"run_attempt": 2}),
        ),
        (102, None, 1020),
        "",
    ),
    "two runs, the earliest bound": (
        "none",
        lambda b: (b.build(112, C2), served(b)),
        (102, None, 1020),
        "",
    ),
    "a later attempt not yet finished": (
        "none",
        lambda b: exact(
            b,
            BUILD,
            of(b, BUILD, C2) | {"run_attempt": 2, "status": "in_progress", "conclusion": None},
        ),
        None,
        "",
    ),
    "a run of another workflow path": (
        "none",
        lambda b: (
            listing(b, BUILD, of(b, BUILD, C3)),
            exact(b, BUILD, of(b, BUILD, C2) | {"path": ".github/workflows/other.yaml"}),
        ),
        None,
        unbound("path", ".github/workflows/other.yaml", BUILD, 102),
    ),
    "a count above the runs listed": (
        "none",
        lambda b: exact(b, BUILD, of(b, BUILD, C2), total_count=2),
        None,
        lookup(BUILD),
    ),
    "a count below the runs listed": (
        "none",
        lambda b: exact(b, BUILD, of(b, BUILD, C2), of(b, BUILD, C2) | {"id": 112}, total_count=1),
        None,
        lookup(BUILD),
    ),
    "another commit's run": (
        "none",
        lambda b: exact(b, BUILD, of(b, BUILD, C2), of(b, BUILD, C3) | {"id": 199}),
        None,
        lookup(BUILD),
    ),
    "a run the listing shows by another event": (
        "none",
        lambda b: listing(b, BUILD, of(b, BUILD, C3), of(b, BUILD, C2) | {"event": "pull_request"}),
        (102, None, 1020),
        "",
    ),
    "one run twice": (
        "none",
        lambda b: exact(b, BUILD, of(b, BUILD, C2), of(b, BUILD, C2)),
        None,
        lookup(BUILD),
    ),
    "a run the listing gives another commit": (
        "none",
        lambda b: exact(b, BUILD, of(b, BUILD, C2) | {"id": 103}),
        None,
        lookup(BUILD),
    ),
    "an attempt older than the listing's": (
        "none",
        lambda b: (
            listing(b, BUILD, of(b, BUILD, C3), of(b, BUILD, C2) | {"run_attempt": 3}),
            exact(b, BUILD, of(b, BUILD, C2) | {"run_attempt": 2}),
        ),
        None,
        lookup(BUILD),
    ),
    "a checks answer with a next page": (
        "checks",
        lambda b: listing(b, CHECKS, of(b, CHECKS, C2), query=QUERY, headers={"Link": LINK}),
        None,
        lookup(CHECKS),
    ),
    "a rate limit": (
        "none",
        lambda b: limited_at(b, targeted(BUILD)),
        None,
        f17(BUILDER, "429 (a rate limit)", targeted(BUILD)),
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", LOOKUPS)
def test_the_owed_commits_runs_are_read_by_its_sha_for_each_workflow_of_its_row(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    form, change, bound, refusal = LOOKUPS[case]
    builds = world(form)
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.declare("deliver/a", C2)
    builds.serve()
    change(builds)
    document = fetched(publisher, fake_github)
    refused = words(document, "refused")
    if bound is None:
        assert document["sets"] == []
        assert refusal in refused if refusal else refused == []
    else:
        assert [s["commit"] for s in document["sets"]] == [C2]
        owed = document["sets"][0]
        qualification = delivery_of(owed)["qualification"]
        assert (
            qualification["build"]["run"],
            (qualification["checks"] or {}).get("run"),
            delivery_of(owed)["images"][0]["artifact"]["id"],
        ) == bound
        assert refused == []
    queries = [r["query"] for r in fake_github.requests if r["path"].endswith("/runs")]
    workflows = (BUILD, CHECKS) if form == "checks" else (BUILD,)
    asked = [QUERY.removeprefix("?")] * len(workflows)
    assert [q for q in queries if "head_sha" in q] == (
        asked[:1] if case == "a rate limit" else asked
    )


NOT_BOUND = "not bound this pass"


@pytest.mark.heavy
def test_labels_are_shown_as_bounded_single_line_data(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds]
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    for label in (
        "deliver/a/é",
        "deliver/" + "b" * 100,
        "deliver/c/λ",
        "deliver/100%",
        "deliver/d",
        "deliver/e",
        "deliver/f",
    ):
        builds.declare(label, C2)
    builds.serve()
    result = publisher.fetch(fake_github.url)
    assert result.returncode == 0, result.stderr
    document = publisher.document("fetch")
    shown = (
        "deliver/100%25, deliver/a/%C3%A9, deliver/"
        + "b" * 53
        + "..., deliver/c/%CE%BB, deliver/d, 2 more"
    )
    assert said(document) == [waits(C3, C2, shown), owed_notice(C2, shown)]
    # Each word is one line on standard error: none forged by a label.
    assert result.stderr.splitlines() == [w["text"] for w in document["words"]]


@pytest.mark.heavy
def test_a_limit_before_the_owed_commit_names_it_and_keeps_every_completed_set(
    publisher: Publisher, fake_github: GitHub, tmp_path: Path
) -> None:
    lines = publisher.table_lines()[:-1]
    mirrored = {C0: "sha256:" + "7" * 64, f"{C0}.delivery": "sha256:" + "8" * 64}
    write_survey(
        publisher,
        harbor={NAME: mirrored | {f"{C1}.delivery": ANOTHER}},
        mirror={NAME: mirrored},
        records=[{"name": NAME, "commit": C1, "digest": ANOTHER, "layout": "/never-read"}],
    )
    builders = ("keroack/first", BUILDER, "keroack/following")
    for runs, builder in zip((300, 100, 500), builders, strict=True):
        name = NAME if builder == BUILDER else builder.removeprefix("keroack/") + "-service"
        lines.append(f"builder {builder} {BUILD} none workflow_dispatch {name}")
        (tmp_path / name).mkdir()
        builds = Builds(fake_github, tmp_path / name, "none", {name: name}, builder)
        if builder == BUILDER:
            for run, commit in ((101, C1), (102, C2), (103, C3)):
                builds.qualify(run, commit)
            builds.declare("deliver/a", C2)
            builds.serve(chain=(C3, C2, C1, C0))
        else:
            builds.qualify(runs + 3, C3)
            builds.serve()
    publisher.table.write_text("\n".join(lines) + "\n")
    # The older pending C1's artifact listing is limited, with a body that is no JSON.
    path = f"/repos/{BUILDER}/actions/runs/101/artifacts"
    fake_github.routes[path] = (429, {}, b"<html>a rate limit</html>")
    document = fetched(publisher, fake_github)
    assert [s["set"] for s in document["sets"]] == [
        f"keroack/first@{C3}",
        f"keroack/following@{C3}",
    ]
    assert said(document) == [
        waits(C3, C2, "deliver/a"),
        ("refused", f17(BUILDER, "429 (a rate limit)", f"{path}?per_page=100")),
        owed_notice(
            C2,
            "deliver/a",
            f"{NOT_BOUND}: GitHub's rate limit at {path}?per_page=100 for {BUILDER}@{C1} ended "
            "its builder's pass first",
        ),
    ]


@pytest.mark.heavy
@pytest.mark.usefixtures("pending_before_candidate")
@pytest.mark.parametrize("failing", ["import", "mirror"])
def test_an_owed_set_left_behind_an_older_failure_is_named_with_its_labels(
    publisher: Publisher, fake_github: GitHub, failing: str
) -> None:
    declared(fake_github, ("deliver/a", "commit", C3))
    assert publisher.survey().returncode == 0
    fetch = fetched(publisher, fake_github)
    assert [s["commit"] for s in fetch["sets"]] == [C2, C3]
    assert said(fetch) == [owed_notice(C3, "deliver/a")]
    if failing == "import":
        publisher.skopeo_control(
            copy_failure_destination=None, inspect_failure=f"docker://{HARBOR_IMAGE}:{C2}"
        )
    imports = [C3] if failing == "import" else [C2, C3]
    assert imported(publisher)["imported"] == [f"{BUILDER}@{commit}" for commit in imports]
    result, document = mirrored(publisher)
    assert result.returncode == 1
    assert words(document, "notice") == [
        f"{BUILDER}@{C3}: left for the next pass behind {BUILDER}@{C2}, which was not delivered"
    ]
    assert publisher.tag("ghcr.io", f"{C3}.delivery") is None


def surveyed(publisher: Publisher, **survey: Any) -> Publisher:
    write_survey(publisher, **survey)
    return publisher


def pending_c2(publisher: Publisher) -> Publisher:
    """C2's record pending: Harbor lists it, the mirror does not, the survey pulled it."""
    return surveyed(
        publisher,
        harbor={NAME: DELIVERED | {f"{C2}.delivery": ANOTHER}},
        records=[{"name": NAME, "commit": C2, "digest": ANOTHER, "layout": "/never-read"}],
    )


def row(publisher: Publisher, line: str) -> Publisher:
    publisher.table.write_text("\n".join([*publisher.table_lines()[:-1], line]) + "\n")
    return publisher


def unrun(builds: Builds) -> Builds:
    for listed in builds.runs.values():
        listed.clear()
    return builds


def answered_with(builds: Builds, path: str, status: int) -> Builds:
    builds.github.routes[path] = (status, {}, b"")
    return builds


def obstructed(text: str, kind: str = "refused") -> tuple[str, str]:
    return (kind, f"{BUILDER}@{C2}: {text}")


EXPIRED = (
    f"{BUILDER}@{C2} run 102: artifact {NAME}.oci.tar has expired: a full re-run of run 102 of "
    f"{BUILD}, where GitHub still allows one, builds it again"
)
ANOTHER_COMMIT = "only a new commit the owner accepts can carry its change"
# Each case: the row's form, what changes besides C3 qualified and C2 tagged, main's chain, and
# the words fetch says before the last, which names C2 with its label.
REMEDIES: dict[
    str, tuple[str, Callable[[Builds, Publisher], object], tuple[str, ...], list[tuple[str, str]]]
] = {
    "no run off the head": (
        "none",
        lambda b, p: b,
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(f"GitHub lists no admitted run of {BUILD} for it: {ANOTHER_COMMIT}"),
        ],
    ),
    "no run at the head": (
        "none",
        lambda b, p: b,
        (C2, C1),
        [
            obstructed(
                f"GitHub lists no admitted run of {BUILD} for it: a dispatch of {BUILD} on main, "
                "while it is the head and if the workflow takes one, can run it"
            )
        ],
    ),
    "no run at the head of a row that admits push alone": (
        "none",
        lambda b, p: (unrun(b), row(p, f"builder {BUILDER} {BUILD} none push {NAME}")),
        (C2, C1),
        [obstructed(f"GitHub lists no admitted run of {BUILD} for it: {ANOTHER_COMMIT}")],
    ),
    "a young attempt": (
        "none",
        lambda b, p: b.build(102, C2, status="in_progress", conclusion=None),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(
                f"run 102 of {BUILD} is in_progress since {{stamp}}: it waits for that run",
                "notice",
            ),
        ],
    ),
    "an attempt as old as stale-after": (
        "none",
        lambda b, p: b.build(102, C2, age=1800, status="in_progress", conclusion=None),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(
                f"run 102 of {BUILD} is in_progress since {{stamp}}: an operator inspects its "
                "queue or job"
            ),
        ],
    ),
    "an old run's fresh attempt": (
        "none",
        lambda b, p: b.build(
            102, C2, status="queued", conclusion=None, created_at=b.github.stamp(7200)
        ),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(
                f"run 102 of {BUILD} is queued since {{stamp}}: it waits for that run", "notice"
            ),
        ],
    ),
    "a failed build": (
        "none",
        lambda b, p: b.build(102, C2, conclusion="failure"),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(
                f"run 102 of {BUILD} concluded failure: once its cause is resolved, a full re-run "
                "of it, where GitHub still allows one, can give it a successful run; otherwise "
                + ANOTHER_COMMIT
            ),
        ],
    ),
    "a failed required check beside a successful build": (
        "checks",
        lambda b, p: (b.build(102, C2), b.check(202, C2, conclusion="failure")),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(
                f"run 202 of {CHECKS} concluded failure: once its cause is resolved, a full "
                "re-run of it, where GitHub still allows one, can give it a successful run; "
                "otherwise " + ANOTHER_COMMIT
            ),
        ],
    ),
    "no checks run off the head": (
        "checks",
        lambda b, p: b.build(102, C2),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(f"GitHub lists no admitted run of {CHECKS} for it: {ANOTHER_COMMIT}"),
        ],
    ),
    "a young run beside a standing hold": (
        "none",
        lambda b, p: (
            b.build(102, C2, status="in_progress", conclusion=None),
            surveyed(p, words=(("held", f"{BUILDER}@{C2}"),)),
        ),
        (C3, C2, C1),
        [waits(C3, C2, "deliver/a")],
    ),
    "a pending record and a young re-run": (
        "none",
        lambda b, p: (b.build(102, C2, status="in_progress", conclusion=None), pending_c2(p)),
        (C3, C2, C1),
        [
            waits(C3, C2, "deliver/a"),
            obstructed(
                f"run 102 of {BUILD} is in_progress since {{stamp}}: it waits for that run",
                "notice",
            ),
            ("held", f16(C2, f"no bound run of {BUILD}")),
        ],
    ),
    "an expired archive under a pending record": (
        "none",
        lambda b, p: (b.build(102, C2, artifact={"expired": True}), pending_c2(p)),
        (C3, C2, C1),
        [waits(C3, C2, "deliver/a"), ("held", f16(C2, EXPIRED))],
    ),
    "an archive answered 410": (
        "none",
        lambda b, p: b.build(102, C2, artifact={"gone": True}),
        (C3, C2, C1),
        [waits(C3, C2, "deliver/a"), ("refused", EXPIRED)],
    ),
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", REMEDIES)
def test_an_owed_commit_not_bound_says_why_and_what_can_still_bind_it(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], case: str
) -> None:
    form, change, chain, said_first = REMEDIES[case]
    builds = world(form)
    builds.qualify(103, C3)
    builds.declare("deliver/a", C2)
    change(builds, publisher)
    builds.serve(chain=chain)
    # An archive listed as gone, beyond what GitHub lists, is answered 410 when downloaded.
    for artifact, _ in [a for listed in builds.artifacts.values() for a in listed]:
        if artifact.get("gone"):
            answered_with(builds, f"/repos/{BUILDER}/actions/artifacts/{artifact['id']}/zip", 410)
    document = fetched(publisher, fake_github)
    assert [s["commit"] for s in document["sets"]] == []
    stamp = next((r["run_started_at"] for r in builds.runs[BUILD] if r["head_sha"] == C2), "")
    expected = [(kind, text.replace("{stamp}", stamp)) for kind, text in said_first]
    assert said(document) == [*expected, owed_notice(C2, "deliver/a", NOT_BOUND)]


@pytest.mark.heavy
@pytest.mark.parametrize("tag", [None, C2, C3], ids=["untagged", "below an unbuilt head", "head"])
def test_the_newest_success_is_said_only_of_a_walk_that_skipped_nothing(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], tag: str | None
) -> None:
    builds = world(stale_after=1)
    builds.qualify(102, C2, age=120)
    if tag:
        builds.declare("deliver/a", tag)
    builds.serve()
    document = fetched(publisher, fake_github)
    assert [s["commit"] for s in document["sets"]] == [C2]
    run = builds.runs[BUILD][0]
    s3 = (
        "stale",
        f"{BUILDER}: {C2} (run 102) is the newest success of {BUILD} on main and is undelivered "
        f"since {run['updated_at']}",
    )
    expected = {
        None: [s3],
        C2: [waits(C3, C2, "deliver/a"), owed_notice(C2, "deliver/a")],
        C3: [
            (
                "refused",
                f"{BUILDER}@{C3}: GitHub lists no admitted run of {BUILD} for it: a dispatch of "
                f"{BUILD} on main, while it is the head and if the workflow takes one, can run it",
            ),
            s3,
            owed_notice(C3, "deliver/a", NOT_BOUND),
        ],
    }
    assert said(document) == expected[tag]


@pytest.mark.heavy
@pytest.mark.parametrize("vanished", [False, True], ids=["failed checks", "a vanished build run"])
def test_a_skipped_checks_head_keeps_its_own_outcome_on_every_deferral(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], vanished: bool
) -> None:
    builds = world("checks", stale_after=1)
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.build(104, C4, age=120)
    builds.check(204, C4, age=120, conclusion="failure")
    builds.declare("deliver/a", C2)
    builds.declare("deliver/b", C3)
    builds.serve(chain=(C4, C3, C2, C1))
    artifacts = f"/repos/{BUILDER}/actions/runs/104/artifacts"
    if vanished:
        del fake_github.routes[artifacts]
    head = (
        (
            "refused",
            f"{BUILDER}@{C4} run 104: GitHub answered 404 for {artifacts}?per_page=100, so this "
            "pass has no evidence of its archives: refused",
        )
        if vanished
        else ("stale", f"{BUILDER}: main is at {C4} and {CHECKS} did not succeed for it")
    )
    two = {C2: "sha256:" + "7" * 64, f"{C2}.delivery": "sha256:" + "8" * 64}
    for owed, label, delivered in ((C2, "deliver/a", {}), (C3, "deliver/b", two)):
        write_survey(
            publisher, harbor={NAME: DELIVERED | delivered}, mirror={NAME: DELIVERED | delivered}
        )
        document = fetched(publisher, fake_github)
        assert [s["commit"] for s in document["sets"]] == [owed]
        assert said(document) == [waits(C4, owed, label), head, owed_notice(owed, label)]
        publisher.fresh_pass()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("site", "path"),
    [
        ("descriptor", f"{DESCRIPTOR_PATH}?ref={C2}"),
        ("download", f"/repos/{BUILDER}/actions/artifacts/1020/zip"),
    ],
)
def test_a_limit_on_the_owed_commit_itself_names_where_its_pass_ended(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], site: str, path: str
) -> None:
    builds = world()
    builds.qualify(102, C2)
    builds.qualify(103, C3)
    builds.declare("deliver/a", C2)
    builds.serve()
    limited_at(builds, path.partition("?")[0])
    document = fetched(publisher, fake_github)
    assert document["sets"] == []
    assert said(document) == [
        waits(C3, C2, "deliver/a"),
        ("refused", f17(BUILDER, "429 (a rate limit)", path)),
        owed_notice(
            C2,
            "deliver/a",
            f"{NOT_BOUND}: GitHub's rate limit at {path} for {BUILDER}@{C2} ended its builder's "
            "pass first",
        ),
    ]


@pytest.mark.heavy
@pytest.mark.parametrize("owed", ["refused before", "bound"])
def test_a_limit_on_the_skipped_heads_evidence_explains_no_owed_set(
    publisher: Publisher, fake_github: GitHub, world: Callable[..., Builds], owed: str
) -> None:
    builds = world("checks", stale_after=1)
    if owed == "bound":
        builds.qualify(102, C2)
    else:
        builds.build(102, C2, conclusion="failure")
        builds.check(202, C2)
    builds.build(104, C4, age=120)
    builds.check(204, C4, age=120, conclusion="failure")
    builds.declare("deliver/a", C2)
    builds.serve(chain=(C4, C3, C2, C1))
    # The head's descriptor, read for its own outcome after the bindings, is limited.
    path = f"{DESCRIPTOR_PATH}?ref={C4}"
    limited_at(builds, path)
    document = fetched(publisher, fake_github)
    limit = ("refused", f17(BUILDER, "429 (a rate limit)", path))
    if owed == "bound":
        assert [s["commit"] for s in document["sets"]] == [C2]
        assert said(document) == [waits(C4, C2, "deliver/a"), limit, owed_notice(C2, "deliver/a")]
        return
    assert document["sets"] == []
    assert said(document) == [
        waits(C4, C2, "deliver/a"),
        obstructed(
            f"run 102 of {BUILD} concluded failure: once its cause is resolved, a full re-run of "
            "it, where GitHub still allows one, can give it a successful run; otherwise "
            + ANOTHER_COMMIT
        ),
        limit,
        owed_notice(C2, "deliver/a", NOT_BOUND),
    ]


@pytest.mark.heavy
def test_a_set_mirrored_under_one_name_lets_the_next_commit_advance_past_it(
    publisher: Publisher, fake_github: GitHub
) -> None:
    publisher.write_table(names=(NAME, WORKER))
    builds = Builds(fake_github, publisher.root, "none", {NAME: NAME, WORKER: WORKER})
    builds.qualify(102, C2)
    builds.serve(chain=(C2, C1))
    # C2's record reaches the mirror under its first name; the second name's copy fails.
    publisher.skopeo_control(
        copy_failure_destination=f"docker://{MIRROR}/{PROJECT}/{WORKER}:{C2}.delivery"
    )
    assert full_pass(publisher, fake_github)[1]["delivered"] == []
    assert publisher.tag("ghcr.io", f"{C2}.delivery") is not None
    assert publisher.tag("ghcr.io", f"{C2}.delivery", WORKER) is None
    publisher.skopeo_control(copy_failure_destination=None)
    for artifact, _ in builds.artifacts[102]:
        artifact["expired"] = True
    builds.qualify(103, C3)
    builds.declare("deliver/a", C2)
    builds.serve()
    publisher.fresh_pass()
    result, document = full_pass(publisher, fake_github)
    # The tagged C2 is met by its first mirrored name; its second name is held for good, a recorded
    # limit, and C3 is delivered past it.
    assert result.returncode == 1
    assert document["delivered"] == [f"{BUILDER}@{C3}"]
    fetch = publisher.document("fetch")
    assert [s["commit"] for s in fetch["sets"]] == [C3]
    assert said(fetch) == [("held", f16(C2, EXPIRED))]
    assert publisher.tag("ghcr.io", f"{C2}.delivery", WORKER) is None


def seed_staged_blobs(publisher: Publisher, image: Image, repo_path: str, tag: str) -> str:
    manifest, blobs = image
    (publisher.registries / HARBOR / "blobs").mkdir(exist_ok=True)
    for d, data in blobs.items():
        (publisher.registries / HARBOR / "blobs" / d[7:]).write_bytes(data)
    listed = publisher.registries / HARBOR / "tags" / repo_path.replace("/", "%2F")
    listed.mkdir(parents=True, exist_ok=True)
    (listed / tag).write_text(digest(manifest))
    return digest(manifest)


def staged_receipt_doc(
    commit: str,
    stage_prefix: str,
    entries: dict[str, tuple[str, Image, str, bool]],
    *,
    buildkit: str | None = "v0.34.2",
) -> dict[str, Any]:
    images_out: dict[str, Any] = {}
    staged_out: dict[str, Any] = {}
    for target, (name, image, source, is_dual) in entries.items():
        manifest, _ = image
        root_digest = digest(manifest)
        recipe_sha = hashlib.sha256(f"{commit}:{target}".encode()).hexdigest()
        img_obj: dict[str, Any] = {
            "repository": f"{HARBOR}/{PROJECT}/{name}",
            "recipe_sha256": recipe_sha,
            "source_tree": "1" * 40,
            "container_client": "remote",
            "source": source,
            "published": False,
            "digest": None,
            "reference": None,
        }
        st_obj: dict[str, Any] = {
            "ref": f"{HARBOR}/{stage_prefix}/{BUILDER.lower()}/{target}:build-v2-{recipe_sha}",
            "digest": root_digest,
        }
        if is_dual:
            img_obj["platforms"] = ["linux/amd64", "linux/arm64"]
            parsed = json.loads(manifest)
            st_obj["children"] = {
                f"linux/{m['platform']['architecture']}": m["digest"] for m in parsed["manifests"]
            }
        else:
            img_obj["platform"] = "linux/amd64"
        images_out[target] = img_obj
        staged_out[target] = st_obj
    return {
        "schema": 1,
        "source_commit": commit,
        "git_ref": "refs/heads/main",
        "images": images_out,
        "export": {"buildkit": buildkit, "staged": staged_out},
    }


@pytest.mark.heavy
@pytest.mark.parametrize("dual", [False, True], ids=["single", "dual"])
def test_staged_delivery_full_pass_with_workflow_run_and_reused_target(
    publisher: Publisher, fake_github: GitHub, dual: bool
) -> None:
    stage_prefix = "core-build-cache/stage"
    lines = [
        *publisher.table_lines(form="none", names=(NAME, WORKER))[:-1],
        f"builder {BUILDER} {BUILD} {CHECKS} push,workflow_dispatch,workflow_run {NAME},{WORKER}",
        f"stage {stage_prefix}",
    ]
    if dual:
        lines.append(f"profile {NAME} dual")
    publisher.table.write_text("\n".join(lines) + "\n")

    primary_image = dual_index() if dual else oci_image(layer=b"primary staged payload")
    worker_image = oci_image(layer=b"worker staged payload")
    entries = {
        NAME: (NAME, primary_image, "built", dual),
        WORKER: (WORKER, worker_image, "reused", False),
    }
    receipt_doc = staged_receipt_doc(C2, stage_prefix, entries)
    for target, (_, img, _, _) in entries.items():
        recipe_sha = receipt_doc["images"][target]["recipe_sha256"]
        seed_staged_blobs(
            publisher, img, f"{stage_prefix}/{BUILDER.lower()}/{target}", f"build-v2-{recipe_sha}"
        )

    builds = Builds(fake_github, publisher.root, "checks", {NAME: NAME, WORKER: WORKER})
    if dual:
        builds.descriptor["images"][NAME]["platforms"] = ["linux/amd64", "linux/arm64"]
    builds.run(102, C2, BUILD, 20, event="workflow_run")
    builds.run(202, C2, CHECKS, 30, event="push")
    builds.artifact(102, 1029, C2, "images-receipt.json", json.dumps(receipt_doc).encode())
    builds.serve(chain=(C2, C1))

    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 0, result.stderr
    assert result.stdout == f"delivery of {PROJECT}: 1 delivered, 0 refused, 0 held, 0 stale\n"
    assert document["delivered"] == [f"{BUILDER}@{C2}"]

    fetch_doc = publisher.document("fetch")
    bound = fetch_doc["sets"][0]
    for member in bound["members"]:
        assert "layout" not in member
        expected_digest = receipt_doc["export"]["staged"][member["target"]]["digest"]
        assert member["digest"] == expected_digest
        assert member["staged"] == (
            f"{HARBOR}/{stage_prefix}/{BUILDER.lower()}/{member['target']}@{expected_digest}"
        )
        if dual and member["target"] == NAME:
            assert member["dual"] is True
            assert member["children"] == receipt_doc["export"]["staged"][NAME]["children"]
        else:
            assert member["dual"] is False
            assert "children" not in member

    # Confirm import copied directly from Harbor staging with --src-authfile and --dest-authfile.
    import_copies = [
        call
        for call in publisher.calls()
        if call[0] == "copy"
        and call[-2].startswith(f"docker://{HARBOR}/{stage_prefix}/")
        and call[-1].startswith(f"docker://{HARBOR}/{PROJECT}/")
    ]
    assert len(import_copies) == 2
    for call in import_copies:
        assert call[call.index("--src-authfile") + 1] == str(publisher.authfiles[HARBOR])
        assert call[call.index("--dest-authfile") + 1] == str(publisher.authfiles[HARBOR])
        assert "--all" in call
        assert "--preserve-digests" in call

    assert publisher.tag(HARBOR, C2, NAME) == digest(primary_image[0])
    assert publisher.tag(HARBOR, C2, WORKER) == digest(worker_image[0])
    assert publisher.tag("ghcr.io", C2, NAME) == digest(primary_image[0])
    assert publisher.tag("ghcr.io", C2, WORKER) == digest(worker_image[0])


@pytest.mark.heavy
def test_archive_fallback_still_delivers_when_stage_row_is_declared(
    publisher: Publisher, fake_github: GitHub
) -> None:
    lines = [*publisher.table_lines(), "stage core-build-cache/stage"]
    publisher.table.write_text("\n".join(lines) + "\n")
    builds = Builds(fake_github, publisher.root, "none")
    builds.qualify(102, C2)
    builds.serve(chain=(C2, C1))
    result, document = full_pass(publisher, fake_github)
    assert result.returncode == 0, result.stderr
    assert document["delivered"] == [f"{BUILDER}@{C2}"]
    assert "layout" in publisher.document("fetch")["sets"][0]["members"][0]
    assert "staged" not in publisher.document("fetch")["sets"][0]["members"][0]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "fault",
    [
        "digest",
        "prefix",
        "bounds",
        "urls",
        "platform",
        "source-link",
        "dual-children",
        "both-layout-and-staged",
    ],
)
def test_staged_import_refuses_faults_atomically_without_writing_any_member(
    publisher: Publisher, fake_github: GitHub, fault: str
) -> None:
    stage_prefix = "core-build-cache/stage"
    dual = fault == "dual-children"
    lines = [
        *publisher.table_lines(form="none", names=(NAME, WORKER), max_archive_bytes=4096)[:-1],
        f"builder {BUILDER} {BUILD} none workflow_run {NAME},{WORKER}",
        f"stage {stage_prefix}",
    ]
    if dual:
        lines.append(f"profile {WORKER} dual")
    publisher.table.write_text("\n".join(lines) + "\n")

    first_image = oci_image(layer=b"valid first member")
    if fault == "bounds":
        second_image = oci_image(layer=b"x" * 5000)
    elif fault == "urls":
        second_image = oci_image(
            layer=b"layer", layer_extra={"urls": ["https://evil.example.invalid/blob"]}
        )
    elif fault == "platform":
        second_image = oci_image(layer=b"arm64 payload", platform=("linux", "arm64"))
    elif fault == "source-link":
        second_image = oci_image(
            layer=b"linked payload", source_label="https://github.com/keroack/private-repo"
        )
    elif fault == "dual-children":
        second_image = dual_index()
    else:
        second_image = oci_image(layer=b"second member")

    entries = {
        NAME: (NAME, first_image, "built", False),
        WORKER: (WORKER, second_image, "built", dual),
    }
    receipt_doc = staged_receipt_doc(C2, stage_prefix, entries)
    for target, (_, img, _, _) in entries.items():
        recipe_sha = receipt_doc["images"][target]["recipe_sha256"]
        seed_staged_blobs(
            publisher, img, f"{stage_prefix}/{BUILDER.lower()}/{target}", f"build-v2-{recipe_sha}"
        )

    builds = Builds(fake_github, publisher.root, "none", {NAME: NAME, WORKER: WORKER})
    if dual:
        builds.descriptor["images"][WORKER]["platforms"] = ["linux/amd64", "linux/arm64"]
    builds.run(102, C2, BUILD, 20, event="workflow_run")
    builds.artifact(102, 1029, C2, "images-receipt.json", json.dumps(receipt_doc).encode())
    builds.serve(chain=(C2, C1))

    assert publisher.survey().returncode == 0
    fetched(publisher, fake_github)

    # Inject post-fetch / registry faults to prove import enforces every invariant independently.
    fetch_path = publisher.work / "fetch.json"
    fetch_doc = json.loads(fetch_path.read_text(encoding="utf-8"))
    worker_member = next(m for m in fetch_doc["sets"][0]["members"] if m["target"] == WORKER)
    if fault == "digest":
        blob_path = publisher.registries / HARBOR / "blobs" / worker_member["digest"][7:]
        blob_path.write_bytes(b'{"tampered":true}')
    elif fault == "prefix":
        worker_member["staged"] = f"{HARBOR}/other-project/repo/{WORKER}@{worker_member['digest']}"
        fetch_path.write_text(json.dumps(fetch_doc), encoding="utf-8")
    elif fault == "dual-children":
        worker_member["children"]["linux/arm64"] = "sha256:" + "0" * 64
        fetch_path.write_text(json.dumps(fetch_doc), encoding="utf-8")
    elif fault == "both-layout-and-staged":
        worker_member["layout"] = str(publisher.work / "unused")
        fetch_path.write_text(json.dumps(fetch_doc), encoding="utf-8")

    result = publisher.import_()
    assert result.returncode == 0, result.stderr
    import_doc = publisher.document("import")
    assert import_doc["imported"] == []
    assert words(import_doc, "refused")
    # Atomic refusal: neither the valid first member nor the faulty second member was written!
    assert publisher.tag(HARBOR, C2, NAME) is None
    assert publisher.tag(HARBOR, C2, WORKER) is None
