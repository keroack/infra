"""The python-service starter's Dockerfile: its bases at the catalog's Python and uv by digest, and
an image of the locked dependencies and the project's wheels that builds again to one digest and
runs the declared console script as non-root."""

import hashlib
import json
import os
import re
import secrets
import shutil
import subprocess
import sys
import tarfile
import time
import tomllib
from contextlib import ExitStack
from dataclasses import dataclass
from pathlib import Path
from typing import IO, Any, BinaryIO

import pytest

from catalog_json import artifact, load_catalog, package
from conftest import REPOSITORY_ROOT, commit_all, git, write_text
from service_image_inputs import (
    INDEX,
    MANIFEST,
    Descriptor,
    download_dir,
    image_inputs,
    prepare_wheels,
    stage_registry,
)

TEMPLATE = REPOSITORY_ROOT / "scaffold/templates/toolchain/python-images"
STARTER = REPOSITORY_ROOT / "scaffold/templates/starter/python-service"
BUILD_IMAGES = REPOSITORY_ROOT / "tools/cmd/images/build.sh"
TOOLCHAIN = REPOSITORY_ROOT / "tools/internal/images/toolchain.json"
BUILD_STATE_OWNER = "io.keroack.service-fixture.builder"


def test_bases_are_the_catalogs_python_and_uv_by_digest() -> None:
    arguments = dict(re.findall(r"(?m)^ARG (\w+)=(\S+)$", (TEMPLATE / "Dockerfile").read_text()))
    catalog = load_catalog()
    python, uv = package(catalog, "python")["pin"], package(catalog, "uv")["pin"]
    digest = r"@sha256:[0-9a-f]{64}"
    assert re.fullmatch(
        rf"docker\.io/library/python:{re.escape(python)}-slim-[a-z]+{digest}",
        arguments["PYTHON_IMAGE"],
    )
    assert re.fullmatch(rf"ghcr\.io/astral-sh/uv:{re.escape(uv)}{digest}", arguments["UV_IMAGE"])


def test_the_frontend_is_the_catalogs_by_digest() -> None:
    frontend = artifact(load_catalog(), "dockerfile-frontend-image-linux-x64")["url"]
    first = (TEMPLATE / "Dockerfile").read_text(encoding="utf-8").splitlines()[0]
    assert first == f"# syntax={frontend.removeprefix('oci://')}"


def commit_service(tmp_path: Path, offline: bool) -> tuple[Path, str]:
    project = tmp_path / "service"
    for package_directory in ("src/demo_service", "contracts/src/demo_contracts"):
        (project / package_directory).mkdir(parents=True)
    for template in (TEMPLATE / "Dockerfile", STARTER / "Dockerfile.dockerignore"):
        write_text(project / template.name, template.read_text())
    constraints = prepare_wheels(project, offline)
    [backend] = [
        requirement for requirement in constraints if requirement.startswith("hatchling==")
    ]
    hatchling = f'[build-system]\nrequires = ["{backend}"]\nbuild-backend = "hatchling.build"\n'
    write_text(
        project / "pyproject.toml",
        '[project]\nname = "demo-service"\nversion = "0.1.0"\nrequires-python = ">=3.14"\n'
        'dependencies = ["demo-contracts"]\n[project.scripts]\ndemo-service = "demo_service:main"\n'
        '[tool.uv.sources]\ndemo-contracts = { path = "contracts" }\n'
        + hatchling
        + '\n[tool.uv]\nno-index = true\nfind-links = ["fixture-wheels"]\n'
        + f"build-constraint-dependencies = {json.dumps(constraints)}\n",
    )
    write_text(
        project / "contracts/pyproject.toml",
        '[project]\nname = "demo-contracts"\nversion = "0.2.0"\nrequires-python = ">=3.14"\n'
        + hatchling,
    )
    write_text(project / "contracts/src/demo_contracts/__init__.py", 'GREETING = "contracts"\n')
    write_text(
        project / "src/demo_service/__init__.py",
        "import os\n\nimport demo_contracts\n\n\ndef main() -> None:\n"
        "    print(demo_contracts.GREETING, demo_contracts.__file__, os.getuid())\n",
    )
    write_text(project / "version.txt", "v0.1.0\n")
    bake = {
        "target": {
            "service": {
                "context": ".",
                "dockerfile": "Dockerfile",
                "args": {"ENTRYPOINT": "demo-service"},
            }
        }
    }
    write_text(project / "docker-bake.json", json.dumps(bake))
    paths = [
        "Dockerfile",
        "Dockerfile.dockerignore",
        "pyproject.toml",
        "uv.lock",
        "fixture-wheels",
        "src",
        "contracts",
    ]
    descriptor = {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {
            "service": {
                "repository": "registry.example.invalid/test/python-service",
                "build_paths": paths,
            }
        },
    }
    (project / ".keroack").mkdir()
    write_text(project / ".keroack/images.json", json.dumps(descriptor))
    locked = subprocess.run(
        ["uv", "lock", "--offline", "--no-python-downloads", "--python", sys.executable],
        cwd=project,
        capture_output=True,
        text=True,
        timeout=120,
        env={
            "PATH": os.environ["PATH"],
            "HOME": str(tmp_path),
            "UV_CACHE_DIR": str(tmp_path / "uv"),
        },
    )
    assert locked.returncode == 0, locked.stderr
    packages = tomllib.loads((project / "uv.lock").read_text())["package"]
    assert {package["name"]: package["source"] for package in packages} == {
        "demo-contracts": {"directory": "contracts"},
        "demo-service": {"editable": "."},
    }
    git(project, "init", "-q", "-b", "main")
    return project, commit_all(project, "service")


class Docker:
    def __init__(self, root: Path) -> None:
        socket = os.environ.get("DOCKER_HOST", "unix:///var/run/docker.sock")
        assert socket.startswith("unix:///"), "The service fixture requires a Unix Docker socket"
        assert Path(socket.removeprefix("unix://")).is_socket(), f"Docker socket missing: {socket}"
        config = root / "docker"
        config.mkdir()
        write_text(config / "config.json", '{"auths":{"keroack.invalid":{"auth":""}}}\n')
        self.env = {
            "PATH": os.environ["PATH"],
            "HOME": str(root),
            "DOCKER_HOST": socket,
            "DOCKER_CONFIG": str(config),
            "BUILDKIT_PROGRESS": "plain",
            "GIT_CONFIG_GLOBAL": os.devnull,
            "GIT_CONFIG_SYSTEM": os.devnull,
            "LC_ALL": "C",
        }
        self.root = root

    def run(self, *args: str, stdin: BinaryIO | None = None) -> subprocess.CompletedProcess[bytes]:
        return subprocess.run(
            ["docker", *args],
            cwd=self.root,
            env=self.env,
            stdin=stdin,
            capture_output=True,
            timeout=240,
        )

    @staticmethod
    def require_success(result: subprocess.CompletedProcess[bytes]) -> None:
        assert result.returncode == 0, (
            f"{result.args!r} exited {result.returncode}: {result.stderr.decode(errors='replace')}"
        )

    def __call__(self, *args: str, stdin: BinaryIO | None = None) -> bytes:
        result = self.run(*args, stdin=stdin)
        self.require_success(result)
        if args[0] == "logs":
            return result.stdout + result.stderr
        return result.stdout

    def create_container(self, *args: str) -> str:
        container = self("container", "create", *args).decode().strip()
        assert re.fullmatch(r"[0-9a-f]{64}", container), (
            f"Invalid Docker container ID: {container!r}"
        )
        return container

    def inspect(self, kind: str, name: str) -> dict[str, Any] | None:
        result = self.run(kind, "inspect", "--", name)
        diagnostic = (
            result.stderr.decode(errors="replace")
            .strip()
            .removeprefix("Error response from daemon: ")
            .removeprefix("Error: ")
        )
        missing = (
            f"No such {kind}: {name}",
            f"{kind} {name} not found",
            f"get {name}: no such {kind}",
        )
        if (
            result.returncode > 0
            and result.stdout.strip() in (b"", b"[]")
            and diagnostic in missing
        ):
            return None
        self.require_success(result)
        records = json.loads(result.stdout) if result.stdout.strip() else None
        match records:
            case [dict() as record]:
                return record
            case _:
                raise AssertionError(
                    f"expected one Docker object for {kind} {name}: {result.stdout!r}"
                )

    def exec_when_ready(self, container: str, *args: str) -> bytes:
        for _ in range(30):
            result = self.run("exec", container, *args)
            if result.returncode == 0:
                return result.stdout
            time.sleep(0.2)
        self.require_success(result)
        return result.stdout

    def tags(self, repository: str) -> list[str]:
        return (
            self(
                "image",
                "ls",
                "--filter",
                f"reference={repository}/*",
                "--format",
                "{{.Repository}}:{{.Tag}}",
            )
            .decode()
            .splitlines()
        )


def start_registry(
    docker: Docker, cleanup: ExitStack, network: str, volume: str, image: str
) -> str:
    registry = docker.create_container(
        "--pull=never",
        "--name",
        f"{network}-registry",
        "--network",
        network,
        "--read-only",
        "--user",
        "65534:65534",
        "--cap-drop=ALL",
        "--mount",
        f"type=volume,source={volume},target=/fixture,readonly",
        image,
        "/fixture/registry.yml",
    )
    cleanup.callback(docker, "container", "rm", "--force", "--volumes", registry)
    docker("start", registry)
    return registry


@dataclass
class Builder:
    name: str
    worker_id: str | None = None
    created_volume: str | None = None

    @property
    def worker(self) -> str:
        return f"buildx_buildkit_{self.name}0"

    @property
    def state(self) -> str:
        return f"{self.worker}_state"

    def inspect_worker(self, docker: Docker, reference: str) -> dict[str, Any] | None:
        record = docker.inspect("container", reference)
        if record is not None:
            if self.worker_id is None or record.get("Id") != self.worker_id:
                raise AssertionError(f"Cannot corroborate worker ID for {reference}")
            assert (record["Config"].get("Labels") or {}).get(BUILD_STATE_OWNER) == self.name, (
                reference
            )
        return record

    def inspect_volume(self, docker: Docker) -> dict[str, Any] | None:
        record = docker.inspect("volume", self.state)
        if record is not None:
            assert self.created_volume == self.state, f"Cannot corroborate creation of {self.state}"
            assert record["Name"] == self.created_volume, self.state
            assert (record.get("Labels") or {}).get(BUILD_STATE_OWNER) == self.name, self.state
        return record


def remove_builder(docker: Docker, builder: Builder) -> None:
    def remove_worker(worker_id: str) -> None:
        if builder.inspect_worker(docker, worker_id) is not None:
            docker("container", "rm", "--force", "--volumes", worker_id)
            assert docker.inspect("container", worker_id) is None

    def remove_volume(name: str) -> None:
        if builder.inspect_volume(docker) is not None:
            docker("volume", "rm", name)
            assert docker.inspect("volume", name) is None

    # LIFO removes the worker before its state. Fall back even if native removal fails.
    with ExitStack() as remaining:
        if builder.created_volume is not None:
            remaining.callback(remove_volume, builder.created_volume)
        if builder.worker_id is not None:
            remaining.callback(remove_worker, builder.worker_id)
        builder.inspect_worker(docker, builder.worker)
        builder.inspect_volume(docker)
        docker("buildx", "rm", "--force", builder.name)


@pytest.fixture
def docker_cli(
    monkeypatch: pytest.MonkeyPatch,
) -> tuple[Docker, list[subprocess.CompletedProcess[bytes]]]:
    results: list[subprocess.CompletedProcess[bytes]] = []

    def run(args: list[str], **_: object) -> subprocess.CompletedProcess[bytes]:
        result = results.pop(0)
        assert args == result.args
        return result

    monkeypatch.setattr(subprocess, "run", run)
    docker = object.__new__(Docker)
    docker.root = REPOSITORY_ROOT
    docker.env = {}
    return docker, results


@pytest.mark.parametrize(
    ("kind", "diagnostic"),
    [
        ("container", "Error: No such container: fixture"),
        ("image", "Error response from daemon: No such image: fixture"),
        ("volume", "Error response from daemon: get fixture: no such volume"),
        ("network", "Error response from daemon: network fixture not found"),
    ],
)
def test_docker_inspect_distinguishes_a_missing_object_from_an_existing_one(
    docker_cli: tuple[Docker, list[subprocess.CompletedProcess[bytes]]], kind: str, diagnostic: str
) -> None:
    docker, results = docker_cli
    args = ["docker", kind, "inspect", "--", "fixture"]
    results.extend(
        [
            subprocess.CompletedProcess(args, 1, b"[]\n", (diagnostic + "\n").encode()),
            subprocess.CompletedProcess(args, 0, b'[{"Id":"owned"}]\n', b""),
        ]
    )
    assert docker.inspect(kind, "fixture") is None
    assert docker.inspect(kind, "fixture") == {"Id": "owned"}


@pytest.mark.parametrize(
    ("status", "output", "diagnostic", "expected"),
    [
        (1, b"", b"cannot connect to the Docker daemon", "cannot connect to the Docker daemon"),
        (1, b"[]\n", b"permission denied", "permission denied"),
        (1, b"[]\n", b"Error: No such container: another", "No such container: another"),
        (
            1,
            b'[{"Id":"owned"}]',
            b"Error: No such container: fixture",
            "No such container: fixture",
        ),
        (0, b"[]\n", b"", "expected one Docker object"),
    ],
)
def test_docker_inspect_rejects_unsuccessful_or_empty_identity(
    docker_cli: tuple[Docker, list[subprocess.CompletedProcess[bytes]]],
    status: int,
    output: bytes,
    diagnostic: bytes,
    expected: str,
) -> None:
    docker, results = docker_cli
    results.append(
        subprocess.CompletedProcess(
            ["docker", "container", "inspect", "--", "fixture"], status, output, diagnostic
        )
    )
    with pytest.raises(AssertionError, match=expected):
        docker.inspect("container", "fixture")


def test_waiting_for_docker_exec_uses_status_even_with_no_output(
    docker_cli: tuple[Docker, list[subprocess.CompletedProcess[bytes]]],
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    docker, results = docker_cli
    monkeypatch.setattr(time, "sleep", lambda _: None)
    args = ["docker", "exec", "fixture", "probe"]
    results.extend(
        [
            subprocess.CompletedProcess(args, 1, b"partial output", b"starting"),
            subprocess.CompletedProcess(args, 0, b"", b""),
        ]
    )
    assert docker.exec_when_ready("fixture", "probe") == b""
    assert not results


def docker_result(
    *args: str, status: int = 0, stdout: bytes = b"", stderr: bytes = b""
) -> subprocess.CompletedProcess[bytes]:
    return subprocess.CompletedProcess(["docker", *args], status, stdout, stderr)


@pytest.mark.parametrize(
    ("container", "failure"),
    [("a" * 64, None), ("a" * 64, "start fault"), ("unexpected", "Invalid Docker container ID")],
)
def test_registry_cleanup_registered_before_start(
    docker_cli: tuple[Docker, list[subprocess.CompletedProcess[bytes]]],
    container: str,
    failure: str | None,
) -> None:
    docker, results = docker_cli
    create = (
        "container create --pull=never --name net-registry --network net --read-only "
        "--user 65534:65534 --cap-drop=ALL "
        "--mount type=volume,source=data,target=/fixture,readonly image /fixture/registry.yml"
    ).split()
    results.append(docker_result(*create, stdout=(container + "\n").encode()))
    if container != "unexpected":
        results.extend(
            [
                docker_result(
                    "start",
                    container,
                    status=int(failure is not None),
                    stderr=b"start fault" if failure else b"",
                ),
                docker_result("container", "rm", "--force", "--volumes", container),
            ]
        )
    if failure:
        with pytest.raises(AssertionError, match=failure), ExitStack() as cleanup:
            start_registry(docker, cleanup, "net", "data", "image")
    else:
        with ExitStack() as cleanup:
            assert start_registry(docker, cleanup, "net", "data", "image") == container
            assert len(results) == 1
    assert not results


def inspection(
    kind: str, reference: str, record: dict[str, Any] | None
) -> subprocess.CompletedProcess[bytes]:
    args = (kind, "inspect", "--", reference)
    if record is None:
        return docker_result(
            *args, status=1, stdout=b"[]\n", stderr=f"Error: No such {kind}: {reference}\n".encode()
        )
    return docker_result(*args, stdout=json.dumps([record]).encode())


@pytest.mark.parametrize(
    ("worker_id", "buildx_failed", "remaining", "worker_rm_failed"),
    [
        ("a" * 64, False, False, False),
        (None, False, True, False),
        ("a" * 64, True, True, False),
        ("a" * 64, True, True, True),
    ],
    ids=["native removal", "orphan volume", "failed buildx removal", "failed fallback"],
)
def test_builder_cleans_owned_resources_and_preserves_failures(
    docker_cli: tuple[Docker, list[subprocess.CompletedProcess[bytes]]],
    worker_id: str | None,
    buildx_failed: bool,
    remaining: bool,
    worker_rm_failed: bool,
) -> None:
    docker, results = docker_cli
    builder = Builder("builder", worker_id)
    builder.created_volume = builder.state
    labels = {BUILD_STATE_OWNER: builder.name}
    worker = {"Id": worker_id, "Config": {"Labels": labels}} if worker_id else None
    volume = {"Name": builder.state, "Labels": labels}
    results.extend(
        [
            inspection("container", builder.worker, worker),
            inspection("volume", builder.state, volume),
            docker_result(
                "buildx",
                "rm",
                "--force",
                builder.name,
                status=int(buildx_failed),
                stderr=b"native buildx failure" if buildx_failed else b"",
            ),
        ]
    )
    if worker_id:
        results.append(inspection("container", worker_id, worker if remaining else None))
        if remaining:
            results.append(
                docker_result(
                    "container",
                    "rm",
                    "--force",
                    "--volumes",
                    worker_id,
                    status=int(worker_rm_failed),
                    stderr=b"worker removal failure" if worker_rm_failed else b"",
                )
            )
            if not worker_rm_failed:
                results.append(inspection("container", worker_id, None))
    results.append(inspection("volume", builder.state, volume if remaining else None))
    if remaining:
        results.extend(
            [
                docker_result("volume", "rm", builder.state),
                inspection("volume", builder.state, None),
            ]
        )
    if buildx_failed:
        failure = AssertionError("underlying solve failure")
        cleanup = ExitStack()
        cleanup.callback(remove_builder, docker, builder)
        message = "worker removal failure" if worker_rm_failed else "native buildx failure"
        with pytest.raises(AssertionError, match=message) as raised, cleanup:
            raise failure
        buildx_error = raised.value.__context__ if worker_rm_failed else raised.value
        assert isinstance(buildx_error, AssertionError)
        assert "native buildx failure" in str(buildx_error)
        assert buildx_error.__context__ is failure
    else:
        remove_builder(docker, builder)
    assert not results


@pytest.mark.parametrize(
    "reason",
    [
        "unknown worker",
        "replaced worker",
        "unknown volume",
        "foreign volume",
        "wrong volume identity",
    ],
)
def test_builder_declines_uncorroborated_ownership(
    docker_cli: tuple[Docker, list[subprocess.CompletedProcess[bytes]]], reason: str
) -> None:
    docker, results = docker_cli
    builder = Builder("builder")
    labels = {BUILD_STATE_OWNER: builder.name}
    if reason.endswith("worker"):
        if reason == "replaced worker":
            builder.worker_id = "a" * 64
        replacement = {"Id": "b" * 64, "Config": {"Labels": labels}}
        results.append(inspection("container", builder.worker, replacement))
        if builder.worker_id is not None:
            results.append(inspection("container", builder.worker_id, None))
        with pytest.raises(AssertionError, match="Cannot corroborate worker ID"):
            remove_builder(docker, builder)
    else:
        volume = {"Name": builder.state, "Labels": labels}
        if reason != "unknown volume":
            builder.created_volume = builder.state
        if reason == "foreign volume":
            labels[BUILD_STATE_OWNER] = "another"
        if reason == "wrong volume identity":
            volume["Name"] = "another"
        results.extend(
            [
                inspection("container", builder.worker, None),
                inspection("volume", builder.state, volume),
            ]
        )
        if builder.created_volume is not None:
            results.append(inspection("volume", builder.state, volume))
        with pytest.raises(AssertionError, match=builder.state):
            remove_builder(docker, builder)
    assert not results


def verified_export(docker: Docker, tag: str, progress: str, archive: Path) -> Descriptor:
    image = docker.inspect("image", tag)
    assert image is not None
    assert image.get("Descriptor"), "Docker must expose the loaded OCI descriptor"
    native = set(re.findall(r"exporting manifest (sha256:[0-9a-f]{64})", progress))
    descriptor = Descriptor.read(image["Descriptor"])
    assert image["Descriptor"]["mediaType"] == MANIFEST
    assert native == {descriptor.digest}
    assert image["Config"]["User"] == "10001:10001"
    docker("image", "save", "--platform", "linux/amd64", "--output", str(archive), tag)
    with tarfile.open(archive) as exported:

        def checked(record: Descriptor) -> IO[bytes]:
            member = exported.getmember(f"blobs/sha256/{record.hex}")
            assert member.isfile()
            assert member.size == record.size
            stream = exported.extractfile(member)
            assert stream is not None
            return stream

        index_stream = exported.extractfile("index.json")
        assert index_stream is not None
        with index_stream:
            [entry] = json.load(index_stream)["manifests"]
        assert Descriptor.read(entry) == descriptor
        assert entry["mediaType"] == MANIFEST
        with checked(descriptor) as stream:
            raw = stream.read()
        assert hashlib.sha256(raw).hexdigest() == descriptor.hex
        manifest = json.loads(raw)
        assert manifest["mediaType"] == MANIFEST
        config = Descriptor.read(manifest["config"])
        assert set(re.findall(r"exporting config (sha256:[0-9a-f]{64})", progress)) == {
            config.digest
        }
        with checked(config) as stream:
            contents = stream.read()
        assert hashlib.sha256(contents).hexdigest() == config.hex
        assert json.loads(contents)["config"]["User"] == "10001:10001"
        for layer in manifest["layers"]:
            blob = Descriptor.read(layer)
            with checked(blob) as stream:
                hashed = hashlib.sha256()
                for chunk in iter(lambda: stream.read(1024 * 1024), b""):
                    hashed.update(chunk)
                assert hashed.hexdigest() == blob.hex
    archive.unlink()
    return descriptor


@pytest.mark.heavy
def test_the_service_image_builds_again_to_one_digest_and_runs_its_script_as_non_root(
    tmp_path: Path,
) -> None:
    offline = os.environ.get("KEROACK_OFFLINE") == "1"
    if shutil.which("docker") is None and not offline:
        pytest.skip("Docker is not installed")
    assert shutil.which("docker"), "The prepared offline service fixture requires Docker"
    docker = Docker(tmp_path)
    project, source = commit_service(tmp_path, offline)
    images = image_inputs((project / "Dockerfile").read_text())
    storage = tmp_path / "registry"
    manifests = stage_registry(storage, download_dir(), images, offline=offline)

    toolchain = json.loads(TOOLCHAIN.read_text())
    worker_image = toolchain["buildkit"]
    registry_image = artifact(load_catalog(), "registry-image-linux-x64")["url"].removeprefix(
        "oci://"
    )
    for reference in (worker_image, registry_image):
        image = docker.inspect("image", reference)
        if image is None:
            assert not offline, f"Offline service fixture needs the pinned Docker image {reference}"
            docker("image", "pull", "--platform", toolchain["platform"], reference)
            image = docker.inspect("image", reference)
        assert image is not None
        assert (image.get("Descriptor") or {}).get("digest") == reference.split("@")[1], (
            f"Expected Docker's containerd image store and pinned input {reference}"
        )

    owner = f"keroack-service-{secrets.token_hex(12)}"
    volume = f"{owner}-inputs"
    identities = []
    with ExitStack() as cleanup:
        docker(
            "network",
            "create",
            "--internal",
            "--opt=com.docker.network.bridge.gateway_mode_ipv4=isolated",
            owner,
        )
        cleanup.callback(docker, "network", "rm", owner)
        network = docker.inspect("network", owner)
        assert network
        assert network["Internal"]
        docker("volume", "create", volume)
        cleanup.callback(docker, "volume", "rm", volume)
        write_text(
            storage / "registry.yml",
            """\
version: 0.1
log:
  level: info
  accesslog:
    disabled: false
storage:
  filesystem:
    rootdirectory: /fixture
  maintenance:
    uploadpurging:
      enabled: false
    readonly:
      enabled: true
http:
  addr: 0.0.0.0:5000
""",
        )
        seed_path = tmp_path / "seed.tar"
        with tarfile.open(seed_path, "w") as seed:
            seed.add(storage / "docker", arcname="docker")
            seed.add(storage / "registry.yml", arcname="registry.yml")
        with seed_path.open("rb") as seed_stream:
            docker(
                "run",
                "--rm",
                "-i",
                "--pull=never",
                "--network=none",
                "--entrypoint=tar",
                "--mount",
                f"type=volume,source={volume},target=/fixture",
                registry_image,
                "-xf",
                "-",
                "-C",
                "/fixture",
                stdin=seed_stream,
            )
        seed_path.unlink()
        registry = start_registry(docker, cleanup, owner, volume, registry_image)
        docker.exec_when_ready(registry, "wget", "-qO-", "http://127.0.0.1:5000/v2/")
        for repo, descriptor in manifests:
            raw = docker(
                "exec",
                registry,
                "wget",
                "-qO-",
                f"--header=Accept: {INDEX}, {MANIFEST}",
                f"http://127.0.0.1:5000/v2/{repo}/manifests/{descriptor.digest}",
            )
            assert Descriptor("sha256:" + hashlib.sha256(raw).hexdigest(), len(raw)) == descriptor

        container = docker.inspect("container", registry)
        assert container
        address = container["NetworkSettings"]["Networks"][owner]["IPAddress"] + ":5000"
        mirrors = tmp_path / "buildkitd.toml"
        write_text(
            mirrors,
            (
                f'[registry."docker.io"]\nmirrors = ["{address}"]\n'
                f'[registry."ghcr.io"]\nmirrors = ["{address}"]\n'
                f'[registry."{address}"]\nhttp = true\n'
            ),
        )
        for attempt in (1, 2):
            name = f"{owner}-{attempt}"
            builder = Builder(name)
            worker, state = builder.worker, builder.state
            local = f"keroack.invalid/test/python-service/{name}"
            receipt = tmp_path / f"{name}.json"
            assert docker.inspect("container", worker) is None
            assert docker.inspect("volume", state) is None
            assert docker.tags(local) == []
            docker(
                "buildx",
                "create",
                "--name",
                name,
                "--driver",
                "docker-container",
                "--driver-opt",
                f"image={worker_image}",
                "--driver-opt",
                f"network={owner}",
                "--buildkitd-config",
                str(mirrors),
            )
            try:
                label = f"{BUILD_STATE_OWNER}={name}"
                created_volume = (
                    docker("volume", "create", "--label", label, state).decode().strip()
                )
                assert created_volume == state
                builder.created_volume = created_volume
                # Buildx 0.38.1 attempts a pull while creating its worker, even with a
                # local pin. Give the native driver its named worker with pull=never.
                worker_id = docker.create_container(
                    "--pull=never",
                    "--name",
                    worker,
                    "--network",
                    owner,
                    "--dns",
                    "127.0.0.1",
                    "--privileged",
                    "--label",
                    label,
                    "--mount",
                    f"type=volume,source={state},target=/var/lib/buildkit,volume-nocopy",
                    worker_image,
                    "--config",
                    "/fixture-buildkitd.toml",
                )
                builder.worker_id = worker_id
                docker("cp", str(mirrors), f"{worker_id}:/fixture-buildkitd.toml")
                docker("start", worker_id)
                running = builder.inspect_worker(docker, worker)
                assert running is not None
                assert running["HostConfig"]["NetworkMode"] == owner
                usage = docker.exec_when_ready(worker_id, "buildctl", "du").decode()
                assert re.search(r"(?m)^Total:\s+0(?:\.0+)?B$", usage), usage
                seconds, nanos = divmod(time.time_ns(), 1_000_000_000)
                since = f"{seconds}.{nanos:09d}"
                built = subprocess.run(
                    [
                        "bash",
                        str(BUILD_IMAGES),
                        "build",
                        "--repository-root",
                        str(project),
                        "--commit-oid",
                        source,
                        "--git-ref",
                        "refs/heads/main",
                        "--builder",
                        name,
                        "--local-repository",
                        local,
                        "--output",
                        str(receipt),
                    ],
                    cwd=tmp_path,
                    env=docker.env,
                    capture_output=True,
                    text=True,
                    timeout=300,
                )
                assert built.returncode == 0, built.stderr
                assert builder.inspect_worker(docker, worker) is not None
                log = docker("logs", "--since", since, registry).decode().splitlines()
                for pin in images:
                    route = f"/v2/{pin.repository}/manifests/{pin.index.digest}"
                    assert any(
                        route in line and ('" 200 ' in line or "http.response.status=200" in line)
                        for line in log
                    ), (route, log)
                recorded = json.loads(receipt.read_bytes())
                assert recorded["source_commit"] == source
                service = recorded["images"]["service"]
                assert service["source"] == "built"
                assert service["published"] is False
                assert service["digest"] is None
                tag = service["build_input"]
                assert docker.tags(local) == [tag]
                identities.append(
                    (
                        service["source_tree"],
                        service["recipe_sha256"],
                        verified_export(docker, tag, built.stderr, tmp_path / "output.tar"),
                    )
                )
                runtime = f"{name}-runtime"
                try:
                    greeting, location, uid = (
                        docker(
                            "run",
                            "--pull=never",
                            "--rm",
                            "--network=none",
                            "--name",
                            runtime,
                            "--label",
                            label,
                            tag,
                        )
                        .decode()
                        .split()
                    )
                finally:
                    running = docker.inspect("container", runtime)
                    if running is not None:
                        assert (running["Config"].get("Labels") or {}).get(
                            BUILD_STATE_OWNER
                        ) == name
                        docker("container", "rm", "--force", "--volumes", runtime)
                assert (greeting, uid) == ("contracts", "10001")
                assert location.startswith(
                    "/opt/runtime/lib/python3.14/site-packages/demo_contracts/"
                )
            finally:
                try:
                    remove_builder(docker, builder)
                finally:
                    for tag in docker.tags(local):
                        docker("image", "rm", tag)
    assert identities[0] == identities[1]
