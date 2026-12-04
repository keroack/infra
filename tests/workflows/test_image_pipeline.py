import base64
import gzip
import hashlib
import json
import os
import shlex
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
from datetime import UTC, datetime
from io import BytesIO
from itertools import pairwise
from pathlib import Path
from subprocess import CompletedProcess

import pytest
import yaml

from conftest import (
    BASH,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    bash,
    bash_fixture_command,
    bash_pwd,
    cache_decoder_options,
    commit_all,
    fail_tar_after_extraction,
    git,
    initialize_repository,
    interrupt_bash,
    jq_windows_stdout,
    make_executable,
    path_from_bash,
    posix,
    run,
)

BUILD_IMAGES = REPOSITORY_ROOT / "tools/cmd/images/build.sh"
TOOLCHAIN = json.loads(
    (REPOSITORY_ROOT / "tools/internal/images/toolchain.json").read_text(encoding="utf-8")
)
type ResolvedCache = tuple[Path, dict[str, str], Path, list[str], str, str]
type EstateProducer = tuple[Path, dict[str, str], Path, Path, str, str]


def image_fixture(tmp_path: Path) -> Path:
    repository = tmp_path / "consumer with spaces"
    descriptor = {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {
            name: {
                "repository": f"registry.example.invalid/org/{name}",
                "build_paths": [f"components/{name}"],
            }
            for name in ("api", "worker")
        },
    }
    recipe = {
        "target": {
            name: {
                "context": f"components/{name}",
                "dockerfile": "Dockerfile",
                "args": {"FLAVOR": name},
            }
            for name in ("api", "worker")
        }
    }
    files = {
        ".keroack/images.json": json.dumps(descriptor),
        "docker-bake.json": json.dumps(recipe),
        "version.txt": "v1.0.0\n",
        "README.md": "Not a build input\n",
        "deploy/readme.txt": "Not a build input\n",
    }
    for name in ("api", "worker"):
        files[f"components/{name}/Dockerfile"] = "FROM scratch\nCOPY payload.txt /payload.txt\n"
        files[f"components/{name}/payload.txt"] = name
    initialize_repository(repository, files)
    return repository


def docker_fixture(tmp_path: Path) -> dict[str, str]:
    executable = tmp_path / "fake tools"
    executable.mkdir()
    make_executable(
        executable / "docker",
        """#!/usr/bin/env python
import json
import os
import subprocess
import sys
from pathlib import Path

sys.stdout.reconfigure(newline="\\n")
args = sys.argv[1:]
record = {"args": args}
log = Path(os.environ["PIPELINE_DOCKER_LOG"])
def finish(code=0):
    with log.open("a", encoding="utf-8") as stream:
        stream.write(json.dumps(record) + "\\n")
    raise SystemExit(code)

if args[:2] == ["buildx", "version"]:
    print("github.com/docker/buildx v0.38.1 fixture")
elif args[:2] == ["buildx", "bake"]:
    recipe = json.loads(Path(args[args.index("--file") + 1]).read_text())
    if "--print" in args:
        print(json.dumps(recipe))
    else:
        name = args[-1]
        target = recipe["target"][name]
        root = Path(target["context"])
        record["recipe"] = recipe
        if os.environ.get("PIPELINE_RECORD_CONFIG") == "true":
            record["docker_config"] = str(Path(os.environ["DOCKER_CONFIG"]).resolve())
            record["buildx_config"] = str(Path(os.environ["BUILDX_CONFIG"]).resolve())
            record["docker_auth_override"] = "DOCKER_AUTH_CONFIG" in os.environ
        if os.environ.get("PIPELINE_RECORD_SCOPE") == "true":
            record["scoped_files"] = {
                p.relative_to(Path.cwd()).as_posix(): p.read_text()
                for p in Path.cwd().glob("third_party/**/*") if p.is_file()
            }
        record["files"] = sorted(p.name for p in root.rglob("*") if p.is_file())
        if name == "job":
            record["context_files"] = sorted(
                p.relative_to(root).as_posix() for p in root.rglob("*") if p.is_file()
            )
            required = set(json.loads(os.environ["PIPELINE_JOB_INPUTS"]))
            if required <= set(record["context_files"]):
                info = subprocess.run(
                    ["bash", root / "provision/packages.sh", "engine-info"],
                    cwd=root, capture_output=True, text=True,
                )
                record["engine_info"] = info.stdout
                if info.returncode:
                    print(info.stderr, file=sys.stderr)
                    finish(56)
        else:
            record["payload"] = (root / "payload.txt").read_text()
        if name == os.environ.get("PIPELINE_FAIL_TARGET"):
            finish(53)
        if os.environ.get("PIPELINE_REFUSE_SECOND_SOLVE") == "true" and "--no-cache" in args:
            print("second solve refused", file=sys.stderr)
            finish(55)
        metadata_path = Path(args[args.index("--metadata-file") + 1])
        if "PIPELINE_METADATA_TEXT" in os.environ:
            text = os.environ["PIPELINE_METADATA_TEXT"].replace("__TARGET__", name)
            if text != "ABSENT":
                metadata_path.write_text(text)
        else:
            metadata_path.write_text(
                json.dumps({name: {"containerimage.digest": "sha256:" + "a" * 64}})
            )
        if "--progress=plain" in args:
            for entry in target.get("cache-from", []):
                print(
                    f"#4 importing cache manifest from {entry['ref']}\\n#4 DONE 0.0s",
                    file=sys.stderr,
                )
elif args[:2] in (["image", "inspect"], ["manifest", "inspect"]):
    if os.environ.get("PIPELINE_CACHE_HIT") != "true":
        print("manifest unknown", file=sys.stderr)
        finish(1)
elif args[:2] == ["buildx", "ls"]:
    state = log.with_suffix(".builder.json")
    if state.exists():
        builder = json.loads(state.read_text())
        print("|".join([builder["name"], "docker-container", "1",
                        builder["name"] + "0", builder["image"], builder["owner"]]))
    if os.environ.get("PIPELINE_FOREIGN_BUILDER") == "true":
        print("foreign|docker-container|1|foreign0|moby/buildkit:mutable|")
elif args[:2] == ["buildx", "create"]:
    options = [args[i + 1] for i, value in enumerate(args) if value == "--driver-opt"]
    builder = {"name": args[args.index("--name") + 1],
               "image": next(value.removeprefix("image=") for value in options
                             if value.startswith("image=")),
               "owner": next(value.removeprefix("env.KEROACK_IMAGE_OWNER=") for value in options
                             if value.startswith("env.KEROACK_IMAGE_OWNER="))}
    log.with_suffix(".builder.json").write_text(json.dumps(builder))
    print("fixture builder")
elif args[:2] == ["buildx", "inspect"]:
    if "--format" in args:
        print("unknown flag: --format", file=sys.stderr)
        finish(125)
elif args[:2] == ["container", "inspect"]:
    print(os.environ["PIPELINE_BUILDKIT"])
elif args[:3] == ["buildx", "imagetools", "inspect"]:
    if "--raw" in args and os.environ.get("PIPELINE_CACHE_HIT") != "true":
        print("ERROR: " + args[-1] + ": not found", file=sys.stderr)
        finish(1)
    print("sha256:" + "a" * 64)
elif args[0] not in ("tag", "push", "pull"):
    print("unexpected docker operation", args, file=sys.stderr)
    finish(91)
finish()
""",
    )
    return {
        "PATH": f"{executable}{os.pathsep}{os.environ['PATH']}",
        "PIPELINE_DOCKER_LOG": str(tmp_path / "docker.jsonl"),
        "PIPELINE_BUILDKIT": TOOLCHAIN["buildkit"],
    }


def image_arguments(repository: Path, action: str, *arguments: str) -> list[str]:
    decoder = (
        cache_decoder_options()
        if action == "build" and "--layer-cache" in arguments and "--cache-decoder" not in arguments
        else []
    )
    return [
        action,
        "--repository-root",
        repository.as_posix(),
        "--git-ref",
        "refs/heads/main",
        *arguments,
        *decoder,
    ]


def invoke(
    repository: Path,
    environment: dict[str, str],
    action: str = "plan",
    *arguments: str,
    cwd: Path | None = None,
) -> CompletedProcess[str]:
    return bash(
        BUILD_IMAGES,
        *image_arguments(repository, action, *arguments),
        cwd=cwd or repository.parent,
        env=environment,
        check=False,
    )


def plan(repository: Path, environment: dict[str, str]) -> dict:
    result = invoke(repository, environment)
    assert result.returncode == 0, result.stderr
    return json.loads(result.stdout)


def calls(environment: dict[str, str]) -> list[dict]:
    path = Path(environment["PIPELINE_DOCKER_LOG"])
    return [json.loads(line) for line in path.read_text(encoding="utf-8").splitlines()]


def permitted(arguments: list[str]) -> list[str]:
    """The entitlements a Buildx call grants, as its --allow flags name them."""
    return [value for flag, value in pairwise(arguments) if flag == "--allow"]


def nerdctl_fixture(tmp_path: Path, repository: Path) -> dict[str, str]:
    executable = tmp_path / "nerdctl tools"
    executable.mkdir()
    state_root = tmp_path / "builder state"
    state_root.mkdir(mode=0o700)
    (state_root / "nerdctl").mkdir(mode=0o700)
    builder = "fixture-buildkit"
    builder_root = state_root / builder
    (builder_root / "socket").mkdir(parents=True)
    (builder_root / "cache").mkdir()
    address = tmp_path / "containerd.sock"
    for path in (address, builder_root / "socket/buildkitd.sock"):
        os.mknod(path, stat.S_IFSOCK | 0o600)
    owner = hashlib.sha256(
        b"".join(
            str(value).encode() + b"\0"
            for value in (
                repository.resolve(),
                builder,
                state_root.resolve(),
                address.resolve(),
                "images",
                "overlayfs",
                TOOLCHAIN["buildkit"],
            )
        )
    ).hexdigest()
    metadata = tmp_path / "builder.json"
    metadata.write_text(
        "\n".join(
            json.dumps(value)
            for value in (
                "docker.io/" + TOOLCHAIN["buildkit"],
                owner,
                True,
                {
                    "Type": "bind",
                    "RW": True,
                    "Source": str(builder_root / "socket"),
                    "Destination": "/run/buildkit",
                },
                {
                    "Type": "bind",
                    "RW": True,
                    "Source": str(builder_root / "cache"),
                    "Destination": "/var/lib/buildkit",
                },
            )
        ),
        encoding="utf-8",
    )
    script = r"""#!/usr/bin/env python3
import json
import os
import sys
from pathlib import Path

client = Path(sys.argv[0]).name
args = sys.argv[1:]
record = {"client": client, "args": args, "buildx_config": os.environ.get("BUILDX_CONFIG")}
log = Path(os.environ["PIPELINE_DOCKER_LOG"])
def finish(code=0):
    with log.open("a", encoding="utf-8") as stream:
        stream.write(json.dumps(record) + "\n")
    raise SystemExit(code)
store = Path(os.environ["FAKE_IMAGE_STORE"])
images = json.loads(store.read_text()) if store.exists() else []
if client == "docker":
    print("Docker must not be invoked", file=sys.stderr)
    finish(95)
if client == "buildx":
    if args == ["version"]:
        print("github.com/docker/buildx v0.38.1 fixture")
    elif args[0] == "bake":
        recipe = json.loads(Path(args[args.index("--file") + 1]).read_text())
        if "--print" in args:
            print(json.dumps(recipe))
        else:
            target = recipe["target"][args[-1]]
            record["recipe"] = recipe
            context = Path(target["context"])
            record["files"] = sorted(
                str(p.relative_to(context)) for p in context.rglob("*") if p.is_file())
            if args[-1] == os.environ.get("PIPELINE_FAIL_TARGET"):
                finish(53)
            Path(target["output"][0]["dest"]).write_text(json.dumps(target["tags"]))
            Path(args[args.index("--metadata-file") + 1]).write_text(
                json.dumps({args[-1]: {"containerimage.digest": "sha256:" + "c" * 64}})
            )
    elif args[0] == "create":
        assert args[args.index("--driver") + 1] == "remote"
        assert args[-1].startswith("unix://")
        assert "--use" not in args
    elif args[0] == "inspect":
        pass
    elif args[:2] == ["imagetools", "inspect"]:
        if "--raw" in args and os.environ.get("PIPELINE_CACHE_HIT") != "true":
            print("ERROR: " + args[-1] + ": not found", file=sys.stderr)
            finish(1)
        print("sha256:" + "a" * 64)
    else:
        finish(91)
else:
    if args == ["--version"]:
        print("nerdctl version " + os.environ.get("FAKE_NERDCTL_VERSION", "2.4.1"))
        finish()
    assert args[:8] == ["--data-root", os.environ["IMAGE_BUILDER_STATE_ROOT"] + "/nerdctl",
                        "--address", os.environ["IMAGE_CONTAINERD_ADDRESS"],
                        "--namespace", "images", "--snapshotter", "overlayfs"]
    args = args[8:]
    record["operation"] = args
    if args[:2] == ["container", "inspect"]:
        print(Path(os.environ["FAKE_BUILDER_METADATA"]).read_text())
    elif args[:2] == ["image", "inspect"]:
        if os.environ.get("FAKE_INSPECT_FAILURE"):
            print(os.environ["FAKE_INSPECT_FAILURE"], file=sys.stderr)
            finish(1)
        if args[-1] not in images and os.environ.get("PIPELINE_CACHE_HIT") != "true":
            print('time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\\n'
                  'no such image: ' + args[-1] + '"', file=sys.stderr)
            finish(1)
        print("[]")
    elif args[0] == "load":
        if os.environ.get("FAKE_LOAD_FAILURE") == "true":
            finish(54)
        images += json.loads(Path(args[args.index("--input") + 1]).read_text())
        store.write_text(json.dumps(images))
    elif args[0] == "pull":
        images.append(args[-1])
        store.write_text(json.dumps(images))
    elif args[0] == "tag":
        assert args[1] in images
        images.append(args[2])
        store.write_text(json.dumps(images))
    elif args[0] == "push":
        assert args[-1] in images
    else:
        finish(92)
finish()
"""
    for client in ("buildx", "nerdctl", "docker"):
        make_executable(executable / client, script)
    return {
        "PATH": f"{executable}{os.pathsep}{os.environ['PATH']}",
        "PIPELINE_DOCKER_LOG": str(tmp_path / "nerdctl.jsonl"),
        "FAKE_IMAGE_STORE": str(tmp_path / "images.json"),
        "FAKE_BUILDER_METADATA": str(metadata),
        "IMAGE_CONTAINER_CLIENT": "nerdctl",
        "IMAGE_CONTAINERD_ADDRESS": str(address),
        "IMAGE_CONTAINERD_NAMESPACE": "images",
        "IMAGE_BUILDER_STATE_ROOT": str(state_root),
        "IMAGE_BUILDX_BINARY": str(executable / "buildx"),
    }


REMOTE_TOOLS = r"""#!/usr/bin/env python
import base64
import io
import json
import os
import subprocess
import sys
import tarfile
from pathlib import Path

client = Path(sys.argv[0]).name
sys.stdout.reconfigure(newline="\n")
args = sys.argv[1:]
record = {"client": client, "args": args}
log = Path(os.environ["PIPELINE_DOCKER_LOG"])
def finish(code=0):
    with log.open("a", encoding="utf-8") as stream:
        stream.write(json.dumps(record) + "\n")
    raise SystemExit(code)
if client != "buildx":
    print(client + " must not be invoked", file=sys.stderr)
    finish(95)
if args == ["version"]:
    print("github.com/docker/buildx v0.38.1 fixture")
elif args[0] == "bake":
    recipe = json.loads(Path(args[args.index("--file") + 1]).read_text())
    if "--print" in args:
        print(json.dumps(recipe))
    else:
        record["recipe"] = recipe
        target = recipe["target"][args[-1]]
        context = Path(target["context"])
        context_bytes = b"\0".join(
            p.read_bytes() for p in context.rglob("*") if p.is_file() and not p.is_symlink()
        )
        canary = b"cache-robot:fake-canary-secret"
        record["context_has_canary"] = any(
            value in context_bytes
            for value in (canary, canary.split(b":")[1], base64.b64encode(canary))
        )
        record["context_symlinks"] = [str(p) for p in context.rglob("*") if p.is_symlink()]
        if contexts := target.get("contexts"):
            record["named_context_directories"] = {
                name: Path(path).is_dir() for name, path in contexts.items()
            }
        record["run_secret_mount"] = (
            b"--mount=type=secret" in Path(target["dockerfile"]).read_bytes()
        )
        record["environment"] = (
            dict(os.environ) if os.environ.get("FAKE_CAPTURE_ENV") == "1" else None
        )
        output_parent = Path(recipe["target"][args[-1]]["output"][0]["dest"]).parent
        record["archive_parent_mode"] = int(
            subprocess.check_output(["stat", "-c", "%a", str(output_parent)]), 8
        )
        record["progress_no_trunc"] = os.environ.get("PROGRESS_NO_TRUNC")
        record["docker_auth_config_present"] = "DOCKER_AUTH_CONFIG" in os.environ
        record["ssl_cert_file"] = os.environ.get("SSL_CERT_FILE")
        record["ssl_key_log_present"] = "SSLKEYLOGFILE" in os.environ
        record["env_secret_names"] = [
            k
            for k in os.environ
            if "AUTHFILE" in k or "SECRET" in k or "TOKEN" in k
        ]
        if progress := os.environ.get("FAKE_BAKE_PROGRESS"):
            print(progress.replace("__TARGET__", args[-1]), file=sys.stderr, end="")
        elif "--progress=plain" in args:
            for entry in recipe["target"][args[-1]].get("cache-from", []):
                print(
                    f"#4 importing cache manifest from {entry['ref']}\n#4 DONE 0.0s",
                    file=sys.stderr,
                )
        destination = Path(target["output"][0]["dest"])
        digest = os.environ.get("FAKE_IMAGE_DIGEST", "sha256:" + "c" * 64)
        fixture = os.environ.get("FAKE_OCI_ARCHIVE")
        if "--no-cache" in args:
            fixture = os.environ.get("FAKE_REBUILD_ARCHIVE", fixture)
            digest = os.environ.get("FAKE_REBUILD_DIGEST", digest)
        if fixture:
            destination.write_bytes(Path(fixture).read_bytes())
        else:
            digests = os.environ.get("FAKE_ARCHIVE_DIGESTS", digest).split()
            manifests = [{"digest": d} for d in digests]
            index = json.dumps({"schemaVersion": 2, "manifests": manifests}).encode()
            with tarfile.open(destination, "w") as archive:
                entry = tarfile.TarInfo("index.json")
                entry.size = len(index)
                archive.addfile(entry, io.BytesIO(index))
        Path(args[args.index("--metadata-file") + 1]).write_text(
            json.dumps({args[-1]: {"containerimage.digest": digest}})
        )
        if args[-1] == os.environ.get("PIPELINE_FAIL_AFTER_ARCHIVE"):
            print("quota exceeded during export", file=sys.stderr)
            finish(54)
elif args[0] == "create":
    pass
elif args[0] == "inspect" and "--bootstrap" in args:
    print("Name:          keroack-remote\nDriver:        remote")
    version = os.environ.get("FAKE_BUILDKIT_VERSION", "v0.34.2")
    if version:
        print("BuildKit version: " + version)
else:
    finish(91)
finish()
"""


def remote_fixture(tmp_path: Path) -> tuple[dict[str, str], Path, list[str]]:
    """Standalone Buildx before a runner's BuildKit daemon, Docker and nerdctl refusing any call,
    an empty export directory, and the arguments that select them."""
    executable = tmp_path / "remote tools"
    executable.mkdir()
    for client in ("buildx", "docker", "nerdctl"):
        make_executable(executable / client, REMOTE_TOOLS)
    exports = (tmp_path / "exports").resolve()
    exports.mkdir(mode=0o700)
    environment = {
        "PATH": f"{executable}{os.pathsep}{os.environ['PATH']}",
        "PIPELINE_DOCKER_LOG": str(tmp_path / "remote.jsonl"),
        "FAKE_CAPTURE_ENV": "0",
    }
    arguments = ["--container-client", "remote", "--buildkit-host", "tcp://127.0.0.1:1234"]
    arguments += [
        "--export-directory",
        bash_pwd(exports),
        "--buildx-binary",
        f"{bash_pwd(executable)}/buildx",
    ]
    return environment, exports, arguments


@pytest.mark.heavy
@pytest.mark.parametrize(
    "documents",
    ['{"buildx":"0.38."}\n{"buildx":"1"}', '{"buildx":38}', '{"buildx":"0.38.1\\n"}', ""],
    ids=["multiple-documents", "non-string", "trailing-newline", "empty"],
)
def test_remote_buildx_pin_requires_a_single_version_string(tmp_path: Path, documents: str) -> None:
    environment, _, arguments = remote_fixture(tmp_path)
    (tmp_path / "toolchain.json").write_text(documents, encoding="utf-8")
    if BASH is None:
        pytest.skip("Bash is not installed")
    result = run(
        [
            BASH,
            "-c",
            'source "$1"; image_backend_frontend_setup "$2"; image_backend_version "$2"',
            "bash",
            posix(REPOSITORY_ROOT / "tools/internal/images/image-backend.sh"),
            posix(tmp_path),
        ],
        cwd=tmp_path,
        env={
            **environment,
            "IMAGE_CONTAINER_CLIENT": "remote",
            "IMAGE_BUILDX_BINARY": arguments[-1],
        },
        check=False,
    )
    assert result.returncode != 0
    assert "Cannot read pinned Buildx version." in result.stderr
    assert [row["args"] for row in calls(environment)] == [["version"]]


@pytest.mark.heavy
def test_remote_build_exports_one_oci_archive_per_image_and_records_its_daemon(
    tmp_path: Path,
) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    environment = jq_windows_stdout(tmp_path, environment)
    result = invoke(repository, environment, "build", *arguments)
    assert os.name == "nt" or (tmp_path / "jq text output/translated").is_file()
    assert result.returncode == 0, result.stderr
    receipt = json.loads(result.stdout)
    for name in ("api", "worker"):
        assert (exports / f"{name}.oci.tar").is_file()
    assert sorted(path.name for path in exports.iterdir()) == ["api.oci.tar", "worker.oci.tar"]
    rows = calls(environment)
    builds = [row for row in rows if "--metadata-file" in row["args"]]
    assert [(row["args"][-1], "--no-cache" in row["args"]) for row in builds] == [
        ("api", False),
        ("worker", False),
    ]
    for row in builds:
        name = row["args"][-1]
        target = row["recipe"]["target"][name]
        assert target["tags"] == [receipt["images"][name]["build_input"]]
        output = target["output"]
        assert len(output) == 1
        staged = path_from_bash(output[0]["dest"], cwd=tmp_path)
        assert row["archive_parent_mode"] == 0o700
        assert {key: value for key, value in output[0].items() if key != "dest"} == {
            "type": "oci",
            "rewrite-timestamp": "true",
        }
        assert staged.name == f"{name}.oci.tar"
        assert staged.parent != exports
        assert not exports.is_relative_to(staged.parent)
        (allowed,) = permitted(row["args"])
        permission, _, destination = allowed.partition("=")
        assert permission == "fs.write"
        assert path_from_bash(destination, cwd=tmp_path) == staged.parent
    (create,) = [row["args"] for row in rows if row["args"][0] == "create"]
    assert create[create.index("--driver") + 1] == "remote"
    assert create[-1] == "tcp://127.0.0.1:1234"
    forbidden = {"imagetools", "load", "pull", "push", "tag"}
    assert not [row for row in rows if row["client"] != "buildx" or row["args"][0] in forbidden]
    assert receipt.get("export") == {
        "buildkit": "v0.34.2",
        "archives": {
            name: {
                "digest": "sha256:" + "c" * 64,
                "sha256": hashlib.sha256((exports / f"{name}.oci.tar").read_bytes()).hexdigest(),
            }
            for name in ("api", "worker")
        },
    }
    for image in receipt["images"].values():
        assert image["container_client"] == "remote"
        assert (image["source"], image["published"]) == ("built", False)
        assert image["digest"] is image["reference"] is None


@pytest.mark.heavy
def test_remote_build_rejects_duplicate_target_flag(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    result = invoke(
        repository, environment, "build", *arguments, "--target", "api", "--target", "api"
    )
    assert result.returncode != 0
    assert "Duplicate image target" in result.stderr
    assert list(exports.iterdir()) == []


@pytest.mark.heavy
def test_remote_plan_is_daemon_free_and_has_its_own_identity(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    bake = repository / "docker-bake.json"
    configuration = json.loads(bake.read_text())
    configuration["target"]["api"]["contexts"] = {"peer": "components/api"}
    bake.write_text(json.dumps(configuration))
    commit_all(repository, "Select a named context")
    docker = plan(repository, docker_fixture(tmp_path))
    environment, _, arguments = remote_fixture(tmp_path)
    result = invoke(repository, environment, "plan", *arguments)
    assert result.returncode == 0, result.stderr
    remote = json.loads(result.stdout)
    translated = invoke(repository, jq_windows_stdout(tmp_path, environment), "plan", *arguments)
    assert translated.returncode == 0, translated.stderr
    assert json.loads(translated.stdout) == remote
    assert all(row["args"] == ["version"] or "--print" in row["args"] for row in calls(environment))
    for name, image in remote["images"].items():
        assert image["recipe_sha256"] != docker["images"][name]["recipe_sha256"]
        assert image["recipe"]["output"] == [{"type": "oci", "rewrite-timestamp": "true"}]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "platforms",
    [
        ["linux/arm64", "linux/amd64"],
        ["linux/amd64"],
        ["linux/amd64", "linux/amd64"],
        ["linux/amd64", "windows/arm64"],
        ["linux/amd64", "linux/arm64", "linux/386"],
        None,
    ],
)
def test_dual_opt_in_is_exact_and_remote_only(tmp_path: Path, platforms: list[str] | None) -> None:
    repository = image_fixture(tmp_path)
    descriptor_path = repository / ".keroack/images.json"
    descriptor = json.loads(descriptor_path.read_text())
    descriptor["images"]["api"]["platforms"] = platforms
    descriptor_path.write_text(json.dumps(descriptor))
    commit_all(repository, "declare selected build platforms")
    environment, _, arguments = remote_fixture(tmp_path)
    result = invoke(repository, environment, "plan", *arguments)
    if platforms != ["linux/arm64", "linux/amd64"]:
        assert result.returncode != 0
        assert "Invalid image descriptor" in result.stderr
        assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()
        return
    assert result.returncode == 0, result.stderr
    images = json.loads(result.stdout)["images"]
    assert (
        images["api"]["platforms"]
        == images["api"]["recipe"]["platforms"]
        == ["linux/amd64", "linux/arm64"]
    )
    assert images["worker"]["platform"] == "linux/amd64"
    assert "platforms" not in images["worker"]
    local = docker_fixture(tmp_path)
    selected = invoke(repository, local, "plan", "--target", "worker")
    assert selected.returncode == 0, selected.stderr
    assert json.loads(selected.stdout)["images"]["worker"]["platform"] == "linux/amd64"
    rejected = invoke(repository, local, "plan", "--target", "api")
    assert rejected.returncode != 0
    assert "requires the remote OCI exporter" in rejected.stderr


@pytest.mark.heavy
def test_an_image_tags_with_its_own_version_file_among_its_build_paths(tmp_path: Path) -> None:
    """An image naming a committed version file among its build paths tags with it; one naming
    none tags with the root version.txt, as every image did before, and a file outside its build
    paths is refused before any build tool runs."""
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    before = plan(repository, environment)
    assert {name: image["refs"]["version"] for name, image in before["images"].items()} == {
        name: f"registry.example.invalid/org/{name}:v1.0.0-{name}" for name in ("api", "worker")
    }
    descriptor_path = repository / ".keroack/images.json"
    descriptor = json.loads(descriptor_path.read_text())
    descriptor["images"]["api"]["version"] = "components/api/version.txt"
    descriptor_path.write_text(json.dumps(descriptor))
    (repository / "components/api/version.txt").write_text("v2.0.0-rc.1\n")
    commit_all(repository, "version the api image on its own")
    after = plan(repository, environment)
    assert (
        after["images"]["api"]["refs"]["version"]
        == "registry.example.invalid/org/api:v2.0.0-rc.1-api"
    )
    worker = {
        key: ref for key, ref in before["images"]["worker"]["refs"].items() if key != "full_commit"
    }
    assert {key: after["images"]["worker"]["refs"][key] for key in worker} == worker
    descriptor["images"]["api"]["version"] = "components/worker/version.txt"
    descriptor_path.write_text(json.dumps(descriptor))
    (repository / "components/worker/version.txt").write_text("v3.0.0\n")
    commit_all(repository, "name a version outside the api image's build paths")
    Path(environment["PIPELINE_DOCKER_LOG"]).unlink()
    refused = invoke(repository, environment)
    assert refused.returncode != 0
    assert "Invalid image descriptor" in refused.stderr
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "bad_version", ["1.0.0\n", "v01.0.0\n", "v1.0.0-dev.1\n", "v1.0.0-rc.01\n"]
)
def test_image_plan_refuses_non_semver_version_file(tmp_path: Path, bad_version: str) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    (repository / "version.txt").write_text(bad_version, encoding="utf-8")
    commit_all(repository, "invalid version")
    refused = invoke(repository, environment)
    assert refused.returncode != 0
    assert "Invalid committed version.txt" in refused.stderr


REMOTE_POLICY = (
    "The remote client exports archives and publishes nothing: build with --policy local."
)
REMOTE_ADDRESS = (
    "--buildkit-host must name the runner's BuildKit daemon as tcp://HOST:PORT or unix:///PATH."
)
REMOTE_EXPORT = (
    "--export-directory must be an existing empty directory the caller owns, named by its "
    "canonical absolute path."
)
REMOTE_ALONE = "--buildkit-host and --export-directory are for the remote client alone."
REMOTE_REFUSALS = {
    "registry policy": REMOTE_POLICY,
    "publication": REMOTE_POLICY,
    "builder": "The remote client names its daemon with --buildkit-host, not --builder.",
    "nonempty export": REMOTE_EXPORT,
    "missing export": REMOTE_EXPORT,
    "linked export": REMOTE_EXPORT,
    "linked parent": REMOTE_EXPORT,
    "empty address": REMOTE_ADDRESS,
    "http address": REMOTE_ADDRESS,
    "docker address": REMOTE_ALONE,
    "docker export": REMOTE_ALONE,
}


@pytest.mark.heavy
@pytest.mark.parametrize("case", REMOTE_REFUSALS)
def test_remote_settings_are_refused_before_any_call(tmp_path: Path, case: str) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)

    def replaced(flag: str, value: str) -> list[str]:
        changed = list(arguments)
        changed[changed.index(flag) + 1] = value
        return changed

    root = bash_pwd(tmp_path)
    if case == "nonempty export":
        (exports / "kept").write_text("")
    if case == "linked export":
        link_directory(tmp_path / "link", exports)
    if case == "linked parent":
        link_directory(tmp_path / "parent link", tmp_path)
    selected = {
        "registry policy": [*arguments, "--policy", "registry"],
        "publication": [*arguments, "--publish", "true"],
        "builder": [*arguments, "--builder", "x"],
        "nonempty export": arguments,
        "missing export": replaced("--export-directory", f"{root}/missing"),
        "linked export": replaced("--export-directory", f"{root}/link"),
        "linked parent": replaced("--export-directory", f"{root}/parent link/{exports.name}"),
        "empty address": replaced("--buildkit-host", ""),
        "http address": replaced("--buildkit-host", "http://x"),
        "docker address": ["--container-client", "docker", "--buildkit-host", "tcp://h:1"],
        "docker export": ["--container-client", "docker", "--export-directory", bash_pwd(exports)],
    }[case]
    result = invoke(repository, environment, "build", *selected)
    assert result.returncode != 0
    assert f"error: {REMOTE_REFUSALS[case]}" in result.stderr
    assert not result.stdout
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "digests",
    # Buildx reports c; a second manifest beside it is refused like another in its place.
    ["sha256:" + "d" * 64, f"sha256:{'c' * 64} sha256:{'d' * 64}"],
    ids=["another manifest", "a second manifest"],
)
def test_remote_archive_must_hold_the_manifest_buildx_reports(tmp_path: Path, digests: str) -> None:
    repository = image_fixture(tmp_path)
    environment, _, arguments = remote_fixture(tmp_path)
    environment["FAKE_ARCHIVE_DIGESTS"] = digests
    output = tmp_path / "receipt.json"
    result = invoke(repository, environment, "build", *arguments, "--output", output.as_posix())
    assert result.returncode != 0
    assert "Image api archive does not hold the one manifest Buildx reports." in result.stderr
    assert not output.exists()


@pytest.mark.heavy
@pytest.mark.parametrize("action", ["plan", "build"])
def test_output_with_missing_parent_never_attempts_an_alternate_write(
    tmp_path: Path, action: str
) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    attempted = tmp_path / "unexpected-writer"
    mktemp = bash_fixture_command("mktemp", tmp_path)
    make_executable(
        Path(environment["PATH"].split(os.pathsep)[0]) / "mktemp",
        f"""#!/bin/bash
if [[ "${{*: -1}}" == /.keroack-receipt.* || "${{*: -1}}" == //.keroack-receipt.* ]]; then
  touch -- {shlex.quote(attempted.as_posix())}
  exit 73
fi
exec {mktemp} "$@"
""",
    )
    result = invoke(repository, environment, action, "--output", "absent/receipt.json")
    assert not attempted.exists()
    assert result.returncode != 0
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize("action", ["plan", "build"])
def test_output_preserves_literal_leaf_and_resolves_linked_parent(
    tmp_path: Path, action: str
) -> None:
    repository = image_fixture(tmp_path)
    ending = "" if os.name == "nt" else "\n"
    physical = tmp_path / f"receipts !{ending}"
    physical.mkdir()
    link = tmp_path / "linked parent"
    link_directory(link, physical)
    receipt = physical / f"receipt !.json{ending}"
    receipt.write_bytes(b"prior receipt")
    result = invoke(
        repository, docker_fixture(tmp_path), action, "--output", "linked parent/" + receipt.name
    )
    assert result.returncode == 0, result.stderr
    assert receipt.read_bytes() != b"prior receipt"
    assert json.loads(receipt.read_text())["schema"] == 1
    assert list(physical.iterdir()) == [receipt]


def link_directory(link: Path, target: Path) -> None:
    if os.name == "nt":
        run(["cmd.exe", "/d", "/c", "mklink", "/J", str(link), str(target)], cwd=link.parent)
        assert link.is_junction()
    else:
        link.symlink_to(target, target_is_directory=True)


def receipt_move_fixture(tools: Path, output: str, *, directory_conflict: bool = False) -> None:
    move = bash_fixture_command("mv", tools.parent)
    make_executable(
        tools / "mv",
        f"""#!/bin/bash
set -euo pipefail
destination="${{*: -1}}"
if [[ "$destination" != {shlex.quote(output)} ]]; then
  exec {move} "$@"
fi
if {str(directory_conflict).lower()}; then
  mkdir -- "$destination"
  printf 'preserve me' > "$destination/unrelated.txt"
  exec {move} "$@"
fi
{move} "$@"
interrupt_at_handoff
""",
    )


@pytest.mark.heavy
def test_signal_at_receipt_rename_keeps_committed_archive_and_replacement(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    receipt = tmp_path / "receipt.json"
    receipt.write_bytes(b"prior receipt")
    output = f"{bash_pwd(tmp_path)}/{receipt.name}"
    receipt_move_fixture(Path(environment["PATH"].split(os.pathsep)[0]), output)
    with interrupt_bash(
        BUILD_IMAGES,
        *image_arguments(repository, "build", *arguments, "--target", "api", "--output", output),
        cwd=repository.parent,
        env=environment,
        returncode=0,
    ):
        assert not list(tmp_path.glob(".keroack-receipt.*"))
        assert json.loads(receipt.read_text())["schema"] == 1
        assert (exports / "api.oci.tar").is_file()
    assert json.loads(receipt.read_text())["schema"] == 1
    assert (exports / "api.oci.tar").is_file()


@pytest.mark.heavy
def test_remote_daemon_version_must_be_readable(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment, _, arguments = remote_fixture(tmp_path)
    environment["FAKE_BUILDKIT_VERSION"] = ""
    result = invoke(repository, environment, "build", *arguments)
    assert result.returncode != 0
    assert "Cannot read the BuildKit version of the remote builder." in result.stderr
    assert not any("--metadata-file" in row["args"] for row in calls(environment))


FAKE_CURL = r"""#!/usr/bin/env python
import hashlib
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
config = sys.stdin.read()
control = json.loads(Path(os.environ["FAKE_CURL_CONTROL"]).read_text())
log = Path(os.environ["FAKE_CURL_LOG"])
records = json.loads(log.read_text()) if log.exists() else []
auth_headers = [line for line in config.splitlines() if "Authorization:" in line]
records.append({
    "args": args,
    "auth_present": bool(auth_headers),
    "sslkeylogfile": os.environ.get("SSLKEYLOGFILE"),
})
log.write_text(json.dumps(records))
status = str(control.get("status", 200))
body = control.get("body", "")
output_path = Path(args[args.index("--output") + 1])
output_path.write_bytes(body.encode())
if "--dump-header" in args:
    digest = "sha256:" + hashlib.sha256(body.encode()).hexdigest()
    header_digest = control.get("header_digest", digest)
    headers = f"HTTP/1.1 {status} OK\r\n"
    if header_digest:
        headers += f"Docker-Content-Digest: {header_digest}\r\n"
    Path(args[args.index("--dump-header") + 1]).write_bytes(headers.encode())
print(status, end="")
if control.get("exit_code", 0):
    raise SystemExit(control["exit_code"])
"""


def install_fake_curl(
    tmp_path: Path,
    environment: dict[str, str],
    *,
    authority: str,
    status: int = 200,
    body: str | None = None,
    exit_code: int = 0,
    config_data: dict | None = None,
) -> tuple[dict[str, str], Path, str]:
    tools = Path(environment["PATH"].split(os.pathsep)[0])
    make_executable(tools / "curl", FAKE_CURL)
    if body is None:
        body = json.dumps(
            {
                "schemaVersion": 2,
                "mediaType": "application/vnd.oci.image.manifest.v1+json",
                "config": {
                    "mediaType": "application/vnd.buildkit.cacheconfig.v0",
                    "digest": "sha256:" + "d" * 64,
                    "size": 12,
                },
                "layers": [],
            }
        )
    digest = "sha256:" + hashlib.sha256(body.encode()).hexdigest()
    control = tmp_path / "curl-control.json"
    control.write_text(json.dumps({"status": status, "body": body, "exit_code": exit_code}))
    curl_log = tmp_path / "curl-log.json"
    docker_config = tmp_path / "docker-config"
    docker_config.mkdir(mode=0o700, exist_ok=True)
    token = base64.b64encode(b"cache-robot:fake-canary-secret").decode()
    payload = config_data if config_data is not None else {"auths": {authority: {"auth": token}}}
    (docker_config / "config.json").write_text(json.dumps(payload))
    updated = {
        **environment,
        "DOCKER_CONFIG": str(docker_config),
        "FAKE_CURL_CONTROL": str(control),
        "FAKE_CURL_LOG": str(curl_log),
    }
    return updated, curl_log, digest


ESTATE_CANARIES = (b"cache-robot:fake-canary-secret", b"ambient-user:ambient-fixture-secret")
ESTATE_MARKERS = tuple(
    marker
    for canary in ESTATE_CANARIES
    for marker in (canary, canary.split(b":")[1], base64.b64encode(canary))
)


def estate_archive(
    path: Path, fault: str = "", *, payload: bytes = b"estate producer fixture\n"
) -> str:
    def add(archive: tarfile.TarFile, name: str, data: bytes) -> None:
        entry = tarfile.TarInfo(name)
        entry.size = len(data)
        archive.addfile(entry, BytesIO(data))

    def descriptor(kind: str, content: bytes) -> dict:
        return {
            "mediaType": f"application/vnd.oci.image.{kind}",
            "size": len(content),
            "digest": "sha256:" + hashlib.sha256(content).hexdigest(),
        }

    layer_bytes = BytesIO()
    with tarfile.open(fileobj=layer_bytes, mode="w") as layer:
        add(layer, "content.txt", payload)
    layer_data = gzip.compress(layer_bytes.getvalue(), mtime=0)
    layer_info = descriptor("layer.v1.tar+gzip", layer_data)
    blobs = {layer_info["digest"]: layer_data}
    leaves = []
    for arch in ("amd64", "arm64"):
        config = json.dumps(
            {
                "architecture": "amd64" if fault == "wrong config platform" else arch,
                "os": "linux",
                "rootfs": {
                    "type": "layers",
                    "diff_ids": [f"sha256:{hashlib.sha256(layer_bytes.getvalue()).hexdigest()}"],
                },
            }
        ).encode()
        config_info = descriptor("config.v1+json", config)
        manifest = json.dumps(
            {
                "schemaVersion": 2,
                "mediaType": "application/vnd.oci.image.manifest.v1+json",
                "config": config_info,
                "layers": [layer_info],
                "annotations": {"fixture.target.architecture": arch},
            }
        ).encode()
        leaf = descriptor("manifest.v1+json", manifest)
        leaf["platform"] = {"os": "linux", "architecture": arch}
        leaves.append(leaf)
        blobs[config_info["digest"]] = config
        if fault != "missing child" or arch != "arm64":
            blobs[leaf["digest"]] = manifest
    if fault == "missing layer":
        del blobs[layer_info["digest"]]
    elif fault == "duplicate platform":
        leaves[1]["platform"] = leaves[0]["platform"]
    elif fault == "duplicate child":
        leaves[1]["digest"] = leaves[0]["digest"]
    elif fault == "missing platform":
        leaves.pop()
    index = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": leaves,
        }
    ).encode()
    index_info = descriptor("index.v1+json", index)
    if fault != "missing manifest blob":
        blobs[index_info["digest"]] = (
            index + b"\n" if fault == "mismatched manifest bytes" else index
        )
    with tarfile.open(path, "w") as archive:
        add(archive, "oci-layout", b'{"imageLayoutVersion":"1.0.0"}')
        add(
            archive,
            "index.json",
            json.dumps({"schemaVersion": 2, "manifests": [index_info]}).encode(),
        )
        if fault == "duplicate tar child":
            add(archive, "blobs/sha256/" + leaves[1]["digest"][7:], b"conflicting child")
        for digest, data in blobs.items():
            add(archive, "blobs/sha256/" + digest[7:], data)
    return str(index_info["digest"])


@pytest.mark.heavy
@pytest.mark.parametrize("fault", ["", "different index", "missing layer"])
def test_remote_reproducibility_checks_both_dual_archives_before_handoff(
    tmp_path: Path, fault: str
) -> None:
    repository = image_fixture(tmp_path)
    descriptor_path = repository / ".keroack/images.json"
    descriptor = json.loads(descriptor_path.read_text())
    descriptor["images"]["api"]["platforms"] = ["linux/amd64", "linux/arm64"]
    descriptor_path.write_text(json.dumps(descriptor))
    commit_all(repository, "Declare a dual-platform target")
    environment, exports, arguments = remote_fixture(tmp_path)
    environment, probe, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    original = tmp_path / "original.oci.tar"
    digest = estate_archive(original)
    environment.update(FAKE_OCI_ARCHIVE=str(original), FAKE_IMAGE_DIGEST=digest)
    if fault:
        rebuilt = tmp_path / "rebuilt.oci.tar"
        rebuilt_digest = (
            estate_archive(rebuilt, payload=b"different content\n")
            if fault == "different index"
            else estate_archive(rebuilt, fault)
        )
        environment.update(FAKE_REBUILD_ARCHIVE=str(rebuilt), FAKE_REBUILD_DIGEST=rebuilt_digest)
    output = tmp_path / "receipt.json"
    output.write_text("prior receipt\n")
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--target",
        "api",
        "--layer-cache",
        "registry.example.invalid/build-cache/org/repo",
        "--verify-reproducibility",
        "--output",
        f"{bash_pwd(tmp_path)}/receipt.json",
    )
    assert (result.returncode == 0) == (not fault), result.stderr
    if fault == "different index":
        assert "not reproducible" in result.stderr
    elif fault:
        assert "Invalid dual OCI archive" in result.stderr
    first, second = (row for row in calls(environment) if "--metadata-file" in row["args"])
    assert "--no-cache" not in first["args"]
    assert "--no-cache" in second["args"]
    cached, uncached = (row["recipe"]["target"]["api"] for row in (first, second))
    assert cached.pop("cache-from")
    assert cached.pop("cache-to")
    assert cached["output"][0].pop("dest") != uncached["output"][0].pop("dest")
    assert cached == uncached
    assert len(json.loads(probe.read_text())) == 1
    if fault:
        assert output.read_text() == "prior receipt\n"
        assert not list(exports.iterdir())
    else:
        assert [path.name for path in exports.iterdir()] == ["api.oci.tar"]
        assert (exports / "api.oci.tar").read_bytes() == original.read_bytes()
        receipt = json.loads(output.read_text())
        assert receipt["export"]["archives"]["api"]["digest"] == digest


def estate_solves(environment: dict[str, str]) -> list[list[str]]:
    log = Path(environment["FAKE_SOLVE_LOG"])
    return [json.loads(line) for line in log.read_text().splitlines()] if log.exists() else []


@pytest.fixture
def estate_producer(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> EstateProducer:
    if sys.platform != "linux" or os.uname().machine != "x86_64":
        pytest.skip("the estate producer requires Linux x86-64")
    for name in (
        "DOCKER_AUTH_CONFIG",
        "KEROACK_LAYER_CACHE_PROJECT",
        "KEROACK_LAYER_CACHE_AUTHFILE",
        "KEROACK_LAYER_CACHE_CA",
    ):
        monkeypatch.delenv(name, raising=False)
    root = tmp_path / "infra"
    initialize_repository(root)
    descriptor = ".keroack/images.json"
    paths = [
        descriptor,
        "version.txt",
        "go.mod",
        "go.sum",
        "install.sh",
        "provision/catalog.json",
        "provision/packages.sh",
        "provision/cmd",
        "provision/internal",
        "tools/cmd/images",
        "tools/internal/images",
        "tools/internal/lib",
        ".github/actions/images/build.sh",
        ".github/actions/images/bin",
    ]
    for name in git(REPOSITORY_ROOT, "ls-files", "--", *paths).stdout.splitlines():
        destination = root / name
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(REPOSITORY_ROOT / name, destination)

    environment, _, arguments = remote_fixture(tmp_path)
    frontend = Path(arguments[-1])
    Path(environment["PIPELINE_DOCKER_LOG"]).touch()
    runner_temp = tmp_path / "runner"
    runner_temp.mkdir()
    output = runner_temp / "github-output"
    output.write_text("prior=keep")
    authority = "registry.example.invalid:18443"
    environment, probe_log, cache_digest = install_fake_curl(
        tmp_path, environment, authority=authority
    )
    # Observe synthetic values without emitting them or capturing the environment.
    probe = (
        "fixture_credential_in_env = any(\n"
        "    marker in os.fsencode(' '.join(os.environ.values()))\n"
        f"    for marker in {ESTATE_MARKERS!r}\n"
        ")\n"
    )
    curl = frontend.with_name("curl")
    make_executable(
        curl,
        FAKE_CURL.replace(
            "config = sys.stdin.read()",
            probe
            + """
if args[-1].startswith("https://github.com/docker/buildx/"):
    fixture = Path(os.environ["FAKE_BUILDX_DOWNLOAD"])
    destination = Path(args[args.index("--output") + 1])
    dest_mode = destination.parent.stat().st_mode & 0o777
    assert dest_mode == 0o700, dest_mode
    assert args[args.index("--max-filesize") + 1] == os.environ["FAKE_BUILDX_SIZE"]
    assert all(key not in os.environ for key in (
        "DOCKER_CONFIG", "DOCKER_AUTH_CONFIG", "KEROACK_LAYER_CACHE_AUTHFILE"
    ))
    Path(os.environ["FAKE_BOOTSTRAP_LOG"]).write_text(json.dumps(fixture_credential_in_env))
    destination.write_bytes(fixture.read_bytes())
    raise SystemExit(0)
config = sys.stdin.read()
""",
        ).replace(
            '    "auth_present": bool(auth_headers),',
            '    "auth_present": bool(auth_headers),\n'
            '    "fixture_credential_in_env": fixture_credential_in_env,\n'
            f'    "projected_auth": {base64.b64encode(ESTATE_CANARIES[0]).decode()!r} in config,\n'
            f'    "ambient_auth": {base64.b64encode(ESTATE_CANARIES[1]).decode()!r} in config,\n',
        ),
    )
    make_executable(
        frontend,
        REMOTE_TOOLS.replace(
            'if client != "buildx":',
            probe
            + """record["fixture_credential_in_env"] = fixture_credential_in_env
if client == "buildx" and args[:1] == ["bake"] and "--print" not in args:
    with Path(os.environ["FAKE_SOLVE_LOG"]).open("a") as stream:
        stream.write(json.dumps(args) + "\\n")
if client != "buildx":""",
        ).replace(
            '        record["recipe"] = recipe',
            """
        record["recipe"] = recipe
        source = Path(recipe["target"]["job"]["context"])
        warming = source / "tools/cmd/images/job/warming"
        import hashlib
        record["warming"] = {
            p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in warming.iterdir()
        }
        private = Path(os.environ["DOCKER_CONFIG"])
        auth = private / "config.json"
        record["docker_config"] = str(private)
        record["auth_modes"] = [p.stat().st_mode & 0o777 for p in (private, auth)]
        projection = Path(os.environ["FAKE_AUTHFILE"])
        record["auth_matches_projection"] = auth.read_bytes() == projection.read_bytes()
""",
        ),
    )
    catalog_path = root / "provision/catalog.json"
    catalog = json.loads(catalog_path.read_text())
    buildx = next(
        artifact for artifact in catalog["artifacts"] if artifact["id"] == "buildx-linux-x64"
    )
    buildx.update(
        size=frontend.stat().st_size, sha256=hashlib.sha256(frontend.read_bytes()).hexdigest()
    )
    catalog_path.write_text(json.dumps(catalog, indent=2) + "\n")
    run([HOST_ENGINE, "--infra", root, "project", "job-image"], cwd=root)
    input_commit = commit_all(root, "selected image inputs")
    (root / "README.md").write_text("dispatch input")
    head = commit_all(root, "dispatch this commit")
    selected = root / "tools/cmd/images/job/warming/pyproject.toml"
    with selected.open("a") as stream:
        stream.write("\n# main advanced after dispatch\n")
    epoch = int(git(root, "show", "-s", "--format=%ct", input_commit).stdout)
    with monkeypatch.context() as later:
        later.setenv("GIT_COMMITTER_DATE", f"{epoch + 30} +0000")
        commit_all(root, "advance selected inputs on main during dispatch")
    git(root, "checkout", "--detach", head)
    ca = tmp_path / "fixture-ca.crt"
    ca.write_text("fixture CA")
    authfile = str(Path(environment["DOCKER_CONFIG"]) / "config.json")
    ambient = tmp_path / "ambient-config"
    ambient.mkdir()
    ambient_auth = json.dumps(
        {"auths": {authority: {"auth": base64.b64encode(ESTATE_CANARIES[1]).decode()}}}
    )
    (ambient / "config.json").write_text(ambient_auth)
    oci = tmp_path / "fixture-image.tar"
    private_temp = tmp_path / "application temp"
    private_temp.mkdir(mode=0o700)
    environment.update(
        {
            "HOME": str(tmp_path),
            "KEROACK_ENGINE_CACHE": os.environ["KEROACK_ENGINE_CACHE"],
            "GITHUB_WORKSPACE": str(root),
            "GITHUB_OUTPUT": str(output),
            "RUNNER_TEMP": str(runner_temp),
            "TMPDIR": str(private_temp),
            "RUNNER_OS": "Linux",
            "RUNNER_ARCH": "X64",
            "ACT": "false",
            "GITHUB_REPOSITORY": "keroack/infra",
            "GITHUB_EVENT_NAME": "workflow_dispatch",
            "GITHUB_REF": "refs/heads/main",
            "GITHUB_JOB": "build",
            "GITHUB_SHA": head,
            "GITHUB_WORKFLOW_REF": "keroack/infra/.github/workflows/job-image.yaml@refs/heads/main",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "KEROACK_LAYER_CACHE_PROJECT": f"{authority}/estate-build-cache",
            "KEROACK_LAYER_CACHE_AUTHFILE": authfile,
            "KEROACK_LAYER_CACHE_CA": str(ca),
            "FAKE_AUTHFILE": authfile,
            "FAKE_OCI_ARCHIVE": str(oci),
            "FAKE_IMAGE_DIGEST": estate_archive(oci),
            "FAKE_SOLVE_LOG": str(tmp_path / "solves.jsonl"),
            "FAKE_BOOTSTRAP_LOG": str(tmp_path / "bootstrap.json"),
            "FAKE_BUILDX_DOWNLOAD": str(frontend),
            "FAKE_BUILDX_SIZE": str(buildx["size"]),
            "DOCKER_CONFIG": str(ambient),
            "DOCKER_AUTH_CONFIG": ambient_auth,
        }
    )
    return root, environment, output, probe_log, cache_digest, input_commit


def run_estate_producer(root: Path, environment: dict[str, str]) -> CompletedProcess[str]:
    path = REPOSITORY_ROOT / ".github/workflows/job-image.yaml"
    # Use the same checked-out command as GitHub, with a fallback to exercise the parent adapter.
    step = (
        yaml.safe_load(path.read_text())["jobs"]["build"]["steps"][1]["run"]
        if path.is_file()
        else ("bash .github/actions/images/build.sh --estate-job")
    )
    return run(shlex.split(step), cwd=root, env=environment, check=False)


@pytest.mark.heavy
@pytest.mark.parametrize(
    "outcome", ["warm", "cold", "git-environment", "probe", "import", "export"]
)
def test_estate_producer_solves_once_and_hands_off_only_complete_outputs(
    estate_producer: EstateProducer, outcome: str
) -> None:
    root, environment, output, probe_log, cache_digest, input_commit = estate_producer
    control = Path(environment["FAKE_CURL_CONTROL"])
    cache_ref = (
        environment["KEROACK_LAYER_CACHE_PROJECT"]
        + "/keroack/infra/job:cache-v2-"
        + hashlib.sha256(b"job:refs/heads/main").hexdigest()
    )
    imported = f"{cache_ref.rsplit(':', 1)[0]}@{cache_digest}"
    if outcome == "cold":
        control.write_text(
            json.dumps({"status": 404, "body": '{"errors":[{"code":"MANIFEST_UNKNOWN"}]}'})
        )
    elif outcome == "git-environment":
        neighbor = root.parent / "neighbor"
        initialize_repository(neighbor)
        environment["GIT_DIR"] = str(neighbor / ".git")
    elif outcome == "probe":
        control.write_text(json.dumps({"status": 401}))
    elif outcome == "import":
        environment["FAKE_BAKE_PROGRESS"] = (
            f"#4 importing cache manifest from {imported}\n#4 ERROR: fixture failed\n"
        )
    elif outcome == "export":
        environment["PIPELINE_FAIL_AFTER_ARCHIVE"] = "job"
    inode = output.stat().st_ino
    result = run_estate_producer(root, environment)
    success = outcome in {"warm", "cold", "git-environment"}
    assert (result.returncode == 0) == success, result.stderr
    assert output.stat().st_ino == inode
    probes = json.loads(probe_log.read_text())
    assert len(probes) == 1
    assert probes[0]["projected_auth"]
    assert not probes[0]["ambient_auth"]
    assert not probes[0]["fixture_credential_in_env"]
    assert json.loads(Path(environment["FAKE_BOOTSTRAP_LOG"]).read_text()) is False
    authority, _, project = environment["KEROACK_LAYER_CACHE_PROJECT"].partition("/")
    tag = cache_ref.rsplit(":", 1)[1]
    assert probes[0]["args"][-1] == (
        f"https://{authority}/v2/{project}/keroack/infra/job/manifests/{tag}"
    )
    recorded = calls(environment)
    solves = estate_solves(environment)
    assert len(solves) == (0 if outcome == "probe" else 1)
    assert {row["client"] for row in recorded} == {"buildx"}
    assert not any(row["fixture_credential_in_env"] for row in recorded)
    runner_temp = output.parent
    assert not any(p.is_dir() for p in runner_temp.glob(".keroack-*"))
    if not success:
        assert output.read_bytes() == b"prior=keep"
        assert not list(runner_temp.glob("**/*.oci.tar"))
        assert not list(runner_temp.glob("**/images-receipt.json"))
        return
    assert "Unknown option" not in result.stderr, result.stderr
    (argv,) = solves
    (solve,) = [row for row in recorded if row["args"] == argv]
    assert solve["args"][-1] == "job"
    target = solve["recipe"]["target"]["job"]
    assert target["target"] == "job"
    assert target["platforms"] == ["linux/amd64", "linux/arm64"]
    assert target["dockerfile"].endswith("/tools/cmd/images/job/Dockerfile")
    assert (
        target["args"]["PROJECT_GIT_OID"]
        == git(root, "rev-parse", "--short", input_commit).stdout.strip()
    )
    assert target["args"]["SOURCE_DATE_EPOCH"] == "0"
    warming = root / "tools/cmd/images/job/warming"
    assert solve["warming"] == {
        p.name: hashlib.sha256(p.read_bytes()).hexdigest() for p in warming.iterdir()
    }
    changed = warming / "pyproject.toml"
    main_bytes = git(root, "show", f"main:{changed.relative_to(root).as_posix()}").stdout.encode()
    assert solve["warming"][changed.name] != hashlib.sha256(main_bytes).hexdigest()
    assert (
        target["args"]["PROJECT_GIT_OID"]
        != git(root, "rev-parse", "--short", "main").stdout.strip()
    )
    assert target["output"][0]["type"] == "oci"
    assert target["cache-to"] == [
        {
            "type": "registry",
            "ref": cache_ref,
            "mode": "max",
            "compression": "zstd",
            "oci-mediatypes": "true",
            "force-compression": "true",
        }
    ]
    assert target.get("cache-from") == (
        [{"type": "registry", "ref": imported}] if outcome != "cold" else None
    )
    assert solve["auth_modes"] == [0o700, 0o600]
    assert solve["auth_matches_projection"]
    assert not solve["docker_auth_config_present"]
    assert "KEROACK_LAYER_CACHE_AUTHFILE" not in solve["env_secret_names"]
    assert solve["ssl_cert_file"] == environment["KEROACK_LAYER_CACHE_CA"]
    assert not Path(solve["docker_config"]).exists()
    assert not solve["context_has_canary"]
    assert not solve["run_secret_mount"]
    prior, receipt_line, archive_line, archives_line = output.read_text().splitlines()
    assert prior == "prior=keep"
    assert receipt_line.startswith("receipt=")
    assert archive_line.startswith("archive=")
    assert archives_line.startswith("archives=")
    receipt, archive = (Path(line.split("=", 1)[1]) for line in (receipt_line, archive_line))
    assert json.loads(archives_line.split("=", 1)[1]) == {"job": archive_line.split("=", 1)[1]}
    assert receipt.parent == archive.parent
    assert receipt.parent.parent == runner_temp
    assert (archive.name, receipt.name) == ("job.oci.tar", "images-receipt.json")
    document = json.loads(receipt.read_text())
    assert (document["schema"], document["source_commit"], document["git_ref"]) == (
        1,
        environment["GITHUB_SHA"],
        "refs/heads/main",
    )
    assert "owning_source" not in document
    assert list(document["images"]) == list(document["export"]["archives"]) == ["job"]
    image = document["images"]["job"]
    assert image["repository"] == "ghcr.io/keroack/job"
    assert image["platforms"] == ["linux/amd64", "linux/arm64"]
    assert image["published"] is False
    assert image["digest"] is None
    assert image["reference"] is None
    assert image["layer_cache"] == {
        "import_ref": cache_ref,
        "export_ref": cache_ref,
        "import_digest": cache_digest if outcome != "cold" else None,
        "import_completed": outcome != "cold",
    }
    with tarfile.open(archive) as stream:
        member = stream.extractfile("index.json")
        assert member is not None
        (index,) = json.load(member)["manifests"]

        def blob(descriptor: dict) -> bytes:
            stored = stream.extractfile("blobs/sha256/" + descriptor["digest"][7:])
            assert stored is not None
            content = stored.read()
            assert len(content) == descriptor["size"]
            assert hashlib.sha256(content).hexdigest() == descriptor["digest"][7:]
            return content

        leaves = json.loads(blob(index))["manifests"]
        children = {}
        for expected, leaf in zip(("amd64", "arm64"), leaves, strict=True):
            manifest = json.loads(blob(leaf))
            config = json.loads(blob(manifest["config"]))
            assert (config["os"], config["architecture"]) == ("linux", expected)
            assert leaf["platform"] == {"os": "linux", "architecture": expected}
            (layer,) = manifest["layers"]
            with tarfile.open(fileobj=BytesIO(blob(layer))) as contents:
                assert contents.getnames() == ["content.txt"]
            children[f"linux/{expected}"] = leaf["digest"]
    assert document["export"]["archives"]["job"] == {
        "digest": index["digest"],
        "sha256": hashlib.sha256(archive.read_bytes()).hexdigest(),
        "children": children,
    }
    for data in (
        result.stdout.encode(),
        result.stderr.encode(),
        output.read_bytes(),
        receipt.read_bytes(),
        archive.read_bytes(),
        probe_log.read_bytes(),
        json.dumps(recorded).encode(),
    ):
        assert all(marker not in data for marker in ESTATE_MARKERS)


@pytest.mark.heavy
@pytest.mark.parametrize(
    "seconds_remaining", [1, 0], ids=["one-second-short", "exactly-seven-days"]
)
def test_estate_producer_enforces_snapshot_publication_age(
    estate_producer: EstateProducer, seconds_remaining: int
) -> None:
    root, environment, output, _, _, _ = estate_producer
    snapshot = json.loads((root / "provision/catalog.json").read_bytes())["apt_snapshot"]
    start = datetime.strptime(snapshot, "%Y%m%dT%H%M%SZ").replace(tzinfo=UTC)
    epoch = int(start.timestamp()) + 7 * 24 * 60 * 60 - seconds_remaining
    tools = Path(environment["FAKE_BUILDX_DOWNLOAD"]).parent
    date = bash_fixture_command("date", root)
    make_executable(
        tools / "date",
        f"""#!/bin/bash
if [[ "$*" == '-u +%s' ]]; then
  echo {epoch}
else
  exec {date} "$@"
fi
""",
    )
    environment["TZ"] = "NZST-12NZDT,M9.5.0,M4.1.0"
    jq = bash_fixture_command("jq", root)
    # Reproduce the bootstrap's jq 1.6 DST shift with newer local jq versions.
    make_executable(
        tools / "jq",
        f"""#!/bin/bash
if [[ "$1" == -ser && "$2" == *mktime* && "$TZ" == {environment["TZ"]} ]]; then
  set -- "$1" "${{2/mktime/(mktime - 3600)}}" "$3"
fi
exec {jq} "$@"
""",
    )
    result = run_estate_producer(root, environment)
    if seconds_remaining:
        assert result.returncode != 0, result.stdout
        assert "at least seven days old" in result.stderr
        assert not estate_solves(environment)
        assert not Path(environment["FAKE_BOOTSTRAP_LOG"]).exists()
        assert output.read_bytes() == b"prior=keep"
    else:
        assert result.returncode == 0, result.stderr
        assert len(estate_solves(environment)) == 1


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("key", "value", "reason"),
    [
        ("GITHUB_REPOSITORY", "other/infra", "main manual producer"),
        ("GITHUB_JOB", "other", "main manual producer"),
        (
            "GITHUB_WORKFLOW_REF",
            "keroack/infra/.github/workflows/ci.yaml@refs/heads/main",
            "main manual producer",
        ),
        (
            "GITHUB_WORKFLOW_REF",
            "keroack/infra/.github/workflows/job-image.yaml@refs/heads/other",
            "main manual producer",
        ),
        ("GITHUB_REF", "refs/heads/other", "main manual producer"),
        ("GITHUB_REF", "refs/tags/main", "main manual producer"),
        ("GITHUB_EVENT_NAME", "push", "main manual producer"),
        ("GITHUB_EVENT_NAME", "pull_request", "main manual producer"),
        ("ACT", "true", "main manual producer"),
        ("RUNNER_OS", "macOS", "Linux x86-64"),
        ("RUNNER_ARCH", "ARM64", "Linux x86-64"),
        ("GITHUB_SHA", "abcd", "dispatch SHA"),
        ("GITHUB_SHA", "advanced main", "dispatch SHA"),
        ("GITHUB_WORKSPACE", "other checkout", "Infra workflow checkout"),
        ("KEROACK_LAYER_CACHE_PROJECT", "", "projected layer-cache"),
        ("KEROACK_LAYER_CACHE_AUTHFILE", "", "projected layer-cache"),
        ("KEROACK_LAYER_CACHE_CA", "", "projected layer-cache"),
        ("cache projection", "all absent", "projected layer-cache"),
    ],
)
def test_estate_producer_refuses_job_and_projection_mismatches(
    estate_producer: EstateProducer, key: str, value: str, reason: str
) -> None:
    root, environment, output, probe_log, _, _ = estate_producer
    if value == "advanced main":
        value = git(root, "rev-parse", "main").stdout.strip()
    if value == "other checkout":
        value = str(root.parent)
    if key == "cache projection":
        for name in (
            "KEROACK_LAYER_CACHE_PROJECT",
            "KEROACK_LAYER_CACHE_AUTHFILE",
            "KEROACK_LAYER_CACHE_CA",
        ):
            del environment[name]
    else:
        environment[key] = value
    inode = output.stat().st_ino
    result = run_estate_producer(root, environment)
    assert result.returncode != 0
    assert reason in result.stderr, result.stderr
    assert output.stat().st_ino == inode
    assert output.read_bytes() == b"prior=keep"
    assert not probe_log.exists()
    assert not calls(environment)


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("fault", "reason"),
    [
        ("missing", "committed, unchanged regular file"),
        ("untracked", "committed, unchanged regular file"),
        ("symlink", "committed, unchanged regular file"),
        ("dirty", "committed, unchanged regular file"),
        ("image", "declare only the job image for ghcr.io/keroack/job"),
        ("destination", "declare only the job image for ghcr.io/keroack/job"),
        ("bake path", "declare only the job image for ghcr.io/keroack/job"),
        ("target", "select only the generated Dockerfile"),
        ("stage", "select only the generated Dockerfile"),
        ("Dockerfile path", "select only the generated Dockerfile"),
        ("Dockerfile stage", "select only the generated Dockerfile"),
        ("snapshot recipe", "generated recipe drift"),
        ("uname", "Linux x86-64"),
        ("GNU", "requires GNU tar"),
        ("size", "Buildx size or checksum"),
        ("checksum", "Buildx size or checksum"),
        ("version", "Buildx 0.38.1 is required"),
    ],
)
def test_estate_producer_refuses_configuration_and_tool_mismatches(
    estate_producer: EstateProducer, fault: str, reason: str
) -> None:
    root, environment, output, probe_log, _, _ = estate_producer
    descriptor = root / ".keroack/images.json"
    bake = root / "tools/cmd/images/job.bake.json"
    dockerfile = root / "tools/cmd/images/job/Dockerfile"
    frontend = Path(environment["FAKE_BUILDX_DOWNLOAD"])
    if fault == "missing":
        descriptor.unlink()
    elif fault == "untracked":
        git(root, "rm", "--cached", ".keroack/images.json")
        git(root, "commit", "-qm", "untrack descriptor")
        environment["GITHUB_SHA"] = git(root, "rev-parse", "HEAD").stdout.strip()
    elif fault == "symlink":
        elsewhere = root.parent / "images.json"
        descriptor.rename(elsewhere)
        descriptor.symlink_to(elsewhere)
        environment["GITHUB_SHA"] = commit_all(root, "symlinked descriptor")
    elif fault == "dirty":
        with descriptor.open("a") as stream:
            stream.write("\n")
    elif fault in {"uname", "GNU"}:
        name, response = ("uname", "Linux aarch64") if fault == "uname" else ("tar", "fixture tar")
        make_executable(frontend.with_name(name), f"#!/bin/sh\nprintf '%s\\n' '{response}'\n")
    elif fault == "checksum":
        data = frontend.read_bytes()
        frontend.write_bytes(data[:-1] + b" ")
    elif fault in {"size", "version"}:
        catalog = root / "provision/catalog.json"
        data = json.loads(catalog.read_text())
        buildx = next(row for row in data["artifacts"] if row["id"] == "buildx-linux-x64")
        if fault == "size":
            buildx["size"] += 1
            environment["FAKE_BUILDX_SIZE"] = str(buildx["size"])
        else:
            frontend.write_text(frontend.read_text().replace("v0.38.1 fixture", "v0.37.0 fixture"))
            buildx["sha256"] = hashlib.sha256(frontend.read_bytes()).hexdigest()
        catalog.write_text(json.dumps(data, indent=2) + "\n")
        run([HOST_ENGINE, "--infra", root, "project", "job-image"], cwd=root)
        environment["GITHUB_SHA"] = commit_all(root, f"fixture Buildx {fault} mismatch")
    elif fault == "snapshot recipe":
        snapshot = json.loads((root / "provision/catalog.json").read_bytes())["apt_snapshot"]
        prereqs = dockerfile.with_name("install.sh")
        younger = datetime.now(UTC).strftime("%Y%m%dT%H%M%SZ")
        prereqs.write_text(prereqs.read_text().replace(snapshot, younger))
        environment["GITHUB_SHA"] = commit_all(root, "select a younger recipe snapshot")
    else:
        images = json.loads(descriptor.read_text())
        recipe = json.loads(bake.read_text())
        if fault == "image":
            images["images"]["other"] = images["images"]["job"]
        elif fault == "destination":
            images["images"]["job"]["repository"] += "-other"
        elif fault == "bake path":
            images["bake_file"] = "other.bake.json"
            shutil.copyfile(bake, root / images["bake_file"])
        elif fault == "target":
            recipe["target"]["system"] = recipe["target"]["job"] | {"target": "system"}
        elif fault == "stage":
            recipe["target"]["job"]["target"] = "system"
        elif fault == "Dockerfile path":
            other = dockerfile.with_name("Dockerfile.other")
            shutil.copyfile(dockerfile, other)
            recipe["target"]["job"]["dockerfile"] = other.relative_to(root).as_posix()
        elif fault == "Dockerfile stage":
            dockerfile.write_text(
                dockerfile.read_text().replace("FROM system AS job", "FROM system AS other")
            )
        descriptor.write_text(json.dumps(images))
        bake.write_text(json.dumps(recipe))
        environment["GITHUB_SHA"] = commit_all(root, f"fixture change {fault}")
    inode = output.stat().st_ino
    result = run_estate_producer(root, environment)
    assert result.returncode != 0
    assert reason in result.stderr, result.stderr
    assert output.stat().st_ino == inode
    assert output.read_bytes() == b"prior=keep"
    assert not probe_log.exists()
    assert [row["args"] for row in calls(environment)] == (
        [["version"]] if fault == "version" else []
    )
    assert not list(output.parent.glob(".keroack-*"))


ESTATE_HANDOFF_MISMATCH = """#!/usr/bin/env python
import gzip
import hashlib
import json
import os
import subprocess
import sys
from pathlib import Path

args = sys.argv[1:]
mv = os.environ["FIXTURE_MV"]
receipt = Path(args[-1])
if receipt.name != "images-receipt.json":
    os.execv(mv, [mv, *args])
subprocess.run([mv, *args], check=True)
archive = receipt.with_name("job.oci.tar")
case = os.environ["ESTATE_HANDOFF_MISMATCH"]
if case == "missing archive":
    archive.unlink()
elif case in ("symlink archive", "misnamed archive"):
    other = archive.with_name("other.oci.tar")
    archive.rename(other)
    if case == "symlink archive":
        archive.symlink_to(other)
elif case == "archive checksum":
    with archive.open("ab") as stream:
        stream.write(b"different archive bytes")
elif case == "missing receipt":
    receipt.unlink()
elif case == "malformed receipt":
    receipt.write_text("{")
else:
    document = json.loads(receipt.read_text())
    image = document["images"]["job"]
    member = document["export"]["archives"]["job"]
    if case == "wrong target":
        document["images"] = {"other": image}
    elif case == "wrong commit":
        document["source_commit"] = "1" * 40
    elif case == "wrong ref":
        document["git_ref"] = "refs/heads/other"
    elif case == "wrong platform":
        image["platforms"] = ["linux/arm64"]
    elif case == "missing child seal":
        del member["children"]["linux/arm64"]
    elif case == "wrong child seal":
        member["children"]["linux/arm64"] = "sha256:" + "1" * 64
    elif case == "wrong repository":
        image["repository"] += "-other"
    elif case == "wrong cache":
        image["layer_cache"]["import_completed"] = False
    elif case == "published":
        image["published"] = True
    elif case == "wrong manifest":
        member["digest"] = "sha256:" + "1" * 64
    elif case == "compressed archive":
        compressed = gzip.compress(archive.read_bytes())
        archive.write_bytes(compressed)
        member["sha256"] = hashlib.sha256(compressed).hexdigest()
    receipt.write_text(json.dumps(document))
"""


@pytest.mark.heavy
@pytest.mark.parametrize(
    "fault",
    [
        "missing archive",
        "symlink archive",
        "misnamed archive",
        "archive checksum",
        "compressed archive",
        "missing receipt",
        "malformed receipt",
        "wrong target",
        "wrong commit",
        "wrong ref",
        "wrong platform",
        "wrong repository",
        "wrong cache",
        "published",
        "wrong manifest",
        "missing manifest blob",
        "mismatched manifest bytes",
        "missing child",
        "missing layer",
        "missing platform",
        "duplicate platform",
        "duplicate child",
        "wrong config platform",
        "missing child seal",
        "wrong child seal",
        "duplicate tar child",
        "failed tar extraction",
    ],
)
def test_estate_producer_withholds_paths_for_mismatched_handoff(
    estate_producer: EstateProducer, fault: str
) -> None:
    root, environment, output, _, _, _ = estate_producer
    blob_fault = fault in {
        "missing manifest blob",
        "mismatched manifest bytes",
        "missing child",
        "missing layer",
        "missing platform",
        "duplicate platform",
        "duplicate child",
        "wrong config platform",
        "duplicate tar child",
        "failed tar extraction",
    }
    if fault == "failed tar extraction":
        fail_tar_after_extraction(Path(environment["FAKE_BUILDX_DOWNLOAD"]).parent)
    elif blob_fault:
        environment["FAKE_IMAGE_DIGEST"] = estate_archive(
            Path(environment["FAKE_OCI_ARCHIVE"]), fault
        )
    else:
        mv = shutil.which("mv")
        assert mv is not None
        environment.update(FIXTURE_MV=mv, ESTATE_HANDOFF_MISMATCH=fault)
        make_executable(
            Path(environment["FAKE_BUILDX_DOWNLOAD"]).with_name("mv"), ESTATE_HANDOFF_MISMATCH
        )
    inode = output.stat().st_ino
    result = run_estate_producer(root, environment)
    assert result.returncode != 0, result.stdout
    if blob_fault:
        assert "Invalid dual OCI archive" in result.stderr, result.stderr
    if fault == "duplicate tar child":
        assert "repeats the tar path" in result.stderr
    elif fault == "failed tar extraction":
        assert "tar extraction failed" in result.stderr
        assert not list(output.parent.glob("**/.oci-verify.*"))
    assert len(estate_solves(environment)) == 1, result.stderr
    assert output.stat().st_ino == inode
    assert output.read_bytes() == b"prior=keep"
    assert not list(output.parent.glob(".keroack-*"))


@pytest.mark.heavy
@pytest.mark.parametrize("prior", [True, False], ids=["existing-command-file", "no-command-file"])
def test_estate_producer_rolls_back_on_tool_cleanup_failure(
    estate_producer: EstateProducer, prior: bool
) -> None:
    root, environment, output, _, _, _ = estate_producer
    marker = root.parent / "tool-removal-refused"
    environment["FAULT_MARKER"] = str(marker)
    remove = bash_fixture_command("rm", root)
    make_executable(
        Path(environment["FAKE_BUILDX_DOWNLOAD"]).with_name("rm"),
        f"""#!/bin/bash
if [[ "${{*: -1}}" == */.keroack-buildx.* && ! -e "$FAULT_MARKER" ]]; then
  touch -- "$FAULT_MARKER"
  exit 73
fi
exec {remove} "$@"
""",
    )
    inode = output.stat().st_ino
    before = output.read_bytes()
    if not prior:
        output.unlink()
    result = run_estate_producer(root, environment)
    assert result.returncode != 0, result.stderr
    assert marker.is_file()
    assert len(estate_solves(environment)) == 1
    if prior:
        assert output.stat().st_ino == inode
        assert output.read_bytes() == before
    else:
        assert not output.exists()
    assert not list(output.parent.glob(".keroack-*"))
    assert not list(output.parent.glob("**/*.oci.tar"))
    assert not list(output.parent.glob("**/images-receipt.json"))


@pytest.mark.heavy
def test_estate_producer_cleans_private_state_on_interruption(
    estate_producer: EstateProducer,
) -> None:
    root, environment, output, _, _, _ = estate_producer
    mv = shutil.which("mv")
    assert mv is not None
    environment["FIXTURE_MV"] = mv
    make_executable(
        Path(environment["FAKE_BUILDX_DOWNLOAD"]).with_name("mv"),
        '#!/bin/bash\n"$FIXTURE_MV" "$@" || exit $?\n'
        'if [[ "${*: -1}" == */images-receipt.json ]]; then interrupt_at_handoff; fi\n',
    )
    inode = output.stat().st_ino
    with interrupt_bash(
        root / ".github/actions/images/build.sh", "--estate-job", cwd=root, env=environment
    ):
        assert len(list(output.parent.glob(".keroack-*"))) == 2
        assert output.stat().st_ino == inode
        assert output.read_bytes() == b"prior=keep"
    assert not list(output.parent.glob(".keroack-*"))
    assert not list(output.parent.glob("**/*.oci.tar"))
    assert not list(output.parent.glob("**/images-receipt.json"))
    assert output.stat().st_ino == inode
    assert output.read_bytes() == b"prior=keep"


@pytest.fixture
def resolved_cache(tmp_path: Path) -> ResolvedCache:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    prefix = "registry.example.invalid/build-cache/org/repo"
    environment, _, digest = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    control = invoke(repository, environment, "build", *arguments, "--layer-cache", prefix)
    assert control.returncode == 0, control.stderr
    published = json.loads(control.stdout)["export"]["archives"]
    (tmp_path / "worker-archive-input").write_bytes((exports / "worker.oci.tar").read_bytes())
    for archive in exports.iterdir():
        name = archive.name.removesuffix(".oci.tar")
        assert hashlib.sha256(archive.read_bytes()).hexdigest() == published[name]["sha256"]
        archive.unlink()
    Path(environment["PIPELINE_DOCKER_LOG"]).unlink()
    return repository, environment, exports, arguments, prefix, digest


@pytest.mark.heavy
@pytest.mark.parametrize("stage", ["manifest", "second-archive"])
@pytest.mark.parametrize("fault", ["io", "malformed"])
def test_checksum_refusal_is_checked_before_advancing(
    tmp_path: Path, resolved_cache: ResolvedCache, stage: str, fault: str
) -> None:
    repository, environment, exports, arguments, prefix, _ = resolved_cache
    control = Path(environment["FAKE_CURL_CONTROL"])
    manifest = json.loads(control.read_text())
    control.write_text(json.dumps({**manifest, "header_digest": ""}))
    sample = tmp_path / "checksum-input"
    sample.write_bytes(
        manifest["body"].encode()
        if stage == "manifest"
        else (tmp_path / "worker-archive-input").read_bytes()
    )
    fired = tmp_path / "checksum-fault"
    assert BASH is not None
    sha256sum = bash_fixture_command("sha256sum", tmp_path)
    command = [BASH, "-c", f'exec {sha256sum} "$@"', "bash"]
    make_executable(
        Path(environment["PATH"].split(os.pathsep)[0]) / "sha256sum",
        f"""#!/usr/bin/env python
import json
import os
import subprocess
import sys
from pathlib import Path

command = {command!r} + sys.argv[1:]
if sys.argv[1:]:
    raise SystemExit(subprocess.run(command).returncode)
data = sys.stdin.buffer.read()
selected = data == Path({str(sample)!r}).read_bytes()
if selected and {stage!r} == "second-archive":
    rows = Path(os.environ["PIPELINE_DOCKER_LOG"]).read_text().splitlines()
    arguments = json.loads(rows[-1])["args"]
    selected = "--metadata-file" in arguments and arguments[-1] == "worker"
if selected:
    Path({str(fired)!r}).write_text({stage!r})
    if {fault!r} == "malformed":
        sys.stdout.buffer.write(b"invalid checksum  -\\n")
        raise SystemExit(0)
result = subprocess.run(command, input=data, stdout=subprocess.PIPE)
sys.stdout.buffer.write(result.stdout)
if selected and {fault!r} == "io" and result.returncode == 0:
    raise SystemExit(74)
raise SystemExit(result.returncode)
""",
    )
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--layer-cache",
        prefix,
        "--output",
        output.as_posix(),
    )
    observed = [row["args"][-1] for row in calls(environment) if "--metadata-file" in row["args"]]
    assert observed == ([] if stage == "manifest" else ["api", "worker"])
    assert result.returncode != 0
    assert "checksum" in result.stderr
    assert fired.read_text() == stage
    assert not result.stdout
    assert not output.exists()
    assert not list(exports.iterdir())


@pytest.mark.heavy
def test_relative_layer_cache_ca_is_shared_by_probe_and_staged_solve(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment, _, arguments = remote_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    invocation = tmp_path / "caller"
    invocation.mkdir()
    ca = invocation / "CA with spaces.pem"
    ca.write_text("synthetic CA")
    environment.update(KEROACK_LAYER_CACHE_CA=ca.name, FAKE_CAPTURE_ENV="1")
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--target",
        "api",
        "--layer-cache",
        "registry.example.invalid/build-cache/service",
        cwd=invocation,
    )
    assert result.returncode == 0, result.stderr
    (probe,) = json.loads(curl_log.read_text())
    assert Path(probe["args"][probe["args"].index("--cacert") + 1]).resolve() == ca.resolve()
    (solve,) = [row for row in calls(environment) if "--metadata-file" in row["args"]]
    assert path_from_bash(solve["ssl_cert_file"], cwd=tmp_path) == ca


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("field", "invalid"),
    [
        ("mediaType", None),
        ("mediaType", 7),
        ("mediaType", ""),
        ("size", None),
        ("size", "12"),
        ("size", -1),
        ("size", 0.5),
        ("size", 1 << 63),
        ("size", 1.0),
    ],
)
def test_unrecognized_cache_descriptor_refuses_before_solving(
    tmp_path: Path, resolved_cache: ResolvedCache, field: str, invalid: object
) -> None:
    repository, environment, exports, arguments, prefix, _ = resolved_cache
    control = Path(environment["FAKE_CURL_CONTROL"])
    response = json.loads(control.read_text())
    body = json.loads(response["body"])
    if invalid is None:
        del body["config"][field]
    else:
        body["config"][field] = invalid
    wire_body = json.dumps(body)
    if invalid == 1.0:
        wire_body = wire_body.replace('"size": 1.0', '"size": 1e0')
    control.write_text(json.dumps({**response, "body": wire_body}))
    result = invoke(repository, environment, "build", *arguments, "--layer-cache", prefix)
    assert result.returncode != 0
    assert "unrecognized manifest" in result.stderr
    assert not any("--metadata-file" in row["args"] for row in calls(environment))
    assert not list(exports.iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("publication_port", "cache_port", "collides"),
    [("", ":443", True), (":443", "", True), ("", ":8443", False)],
)
def test_layer_cache_compares_effective_https_port_for_all_publications(
    tmp_path: Path, publication_port: str, cache_port: str, collides: bool
) -> None:
    repository = image_fixture(tmp_path)
    descriptor = repository / ".keroack/images.json"
    data = json.loads(descriptor.read_text())
    data["images"]["worker"]["repository"] = f"registry.example.invalid{publication_port}/cache/api"
    descriptor.write_text(json.dumps(data))
    commit_all(repository, "Declare separate worker publication")
    environment, _, arguments = remote_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    result = invoke(
        repository,
        environment,
        "plan",
        *arguments,
        "--target",
        "api",
        "--layer-cache",
        f"REGISTRY.example.invalid{cache_port}/cache",
    )
    assert (result.returncode != 0) == collides, result.stderr
    assert ("collides" in result.stderr) == collides
    assert not curl_log.exists()
    assert not any("--metadata-file" in row["args"] for row in calls(environment))


@pytest.mark.heavy
@pytest.mark.parametrize("thin", [False, True], ids=["runner-checkout", "explicit-artifact"])
def test_remote_explicit_layer_cache_is_independent_of_image_policy(
    tmp_path: Path,
    thin: bool,
    monkeypatch: pytest.MonkeyPatch,
    cache_decoder_artifact: Path,
    request: pytest.FixtureRequest,
) -> None:
    if thin:
        infra = request.getfixturevalue("thin_image_tools")
        monkeypatch.setattr(__name__ + ".BUILD_IMAGES", infra / "tools/cmd/images/build.sh")
        monkeypatch.setenv("KEROACK_TEST_CACHE_DECODER", str(cache_decoder_artifact))
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    prefix = "registry.example.invalid/build-cache/org/repo"
    environment, curl_log, manifest_digest = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    environment = jq_windows_stdout(tmp_path, environment)
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--policy",
        "local",
        "--publish",
        "false",
        "--layer-cache",
        prefix,
    )
    assert os.name == "nt" or (tmp_path / "jq text output/translated").is_file()
    assert result.returncode == 0, result.stderr
    rows = calls(environment)
    builds = [row for row in rows if "--metadata-file" in row["args"]]
    assert [(row["args"][-1], "--no-cache" in row["args"]) for row in builds] == [
        ("api", False),
        ("worker", False),
    ]
    assert curl_log.is_file()
    assert len(json.loads(curl_log.read_text())) == 2
    receipt = json.loads(result.stdout)
    for row in builds:
        target = row["args"][-1]
        assert "--progress=plain" in row["args"]
        assert row["progress_no_trunc"] == "1"
        main_hash = hashlib.sha256(f"{target}:refs/heads/main".encode()).hexdigest()
        expected_tag = f"{prefix}/{target}:cache-v2-{main_hash}"
        expected_digest_ref = f"{prefix}/{target}@{manifest_digest}"
        target_recipe = row["recipe"]["target"][target]
        assert target_recipe["cache-from"] == [{"type": "registry", "ref": expected_digest_ref}]
        assert target_recipe["cache-to"] == [
            {
                "type": "registry",
                "ref": expected_tag,
                "mode": "max",
                "compression": "zstd",
                "oci-mediatypes": "true",
                "force-compression": "true",
            }
        ]
        image = receipt["images"][target]
        assert image["published"] is False
        assert image["digest"] is image["reference"] is None
        assert image["layer_cache"] == {
            "import_ref": expected_tag,
            "import_digest": manifest_digest,
            "export_ref": expected_tag,
            "import_completed": True,
        }
        assert (exports / f"{target}.oci.tar").is_file()


@pytest.mark.heavy
@pytest.mark.parametrize("error_code", ["MANIFEST_UNKNOWN", "NAME_UNKNOWN", "NOT_FOUND"])
def test_remote_explicit_layer_cache_cold_miss_omits_cache_from(
    tmp_path: Path, error_code: str
) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    prefix = "registry.example.invalid/build-cache/org/repo"
    environment, curl_log, _ = install_fake_curl(
        tmp_path,
        environment,
        authority="registry.example.invalid",
        status=404,
        body=json.dumps({"errors": [{"code": error_code}]}),
    )
    environment = jq_windows_stdout(tmp_path, environment)
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--policy",
        "local",
        "--publish",
        "false",
        "--layer-cache",
        prefix,
    )
    assert os.name == "nt" or (tmp_path / "jq text output/translated").is_file()
    assert result.returncode == 0, result.stderr
    assert "layer-cache: cold miss for" in result.stderr
    assert len(json.loads(curl_log.read_text())) == 2
    receipt = json.loads(result.stdout)
    builds = [row for row in calls(environment) if "--metadata-file" in row["args"]]
    assert len(builds) == 2
    for row in builds:
        target = row["args"][-1]
        expected_tag = (
            f"{prefix}/{target}:cache-v2-"
            f"{hashlib.sha256(f'{target}:refs/heads/main'.encode()).hexdigest()}"
        )
        target_recipe = row["recipe"]["target"][target]
        assert "cache-from" not in target_recipe
        assert target_recipe["cache-to"] == [
            {
                "type": "registry",
                "ref": expected_tag,
                "mode": "max",
                "compression": "zstd",
                "oci-mediatypes": "true",
                "force-compression": "true",
            }
        ]
        assert receipt["images"][target]["layer_cache"] == {
            "import_ref": expected_tag,
            "import_digest": None,
            "export_ref": expected_tag,
            "import_completed": False,
        }
        assert (exports / f"{target}.oci.tar").is_file()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "curl_kwargs"),
    [
        ("text-404", {"status": 404, "body": "not found"}),
        ("http-401", {"status": 401, "body": '{"errors":[{"code":"UNAUTHORIZED"}]}'}),
        ("tls-failure", {"exit_code": 60, "body": ""}),
        ("partial-response", {"exit_code": 18}),
        (
            "cred-helper",
            {"config_data": {"credHelpers": {"registry.example.invalid": "ecr"}, "auths": {}}},
        ),
    ],
)
def test_remote_explicit_layer_cache_probe_refusal_starts_no_solve(
    tmp_path: Path, resolved_cache: ResolvedCache, case: str, curl_kwargs: dict
) -> None:
    repository, environment, exports, arguments, prefix, _ = resolved_cache
    environment, _, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid", **curl_kwargs
    )
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--layer-cache",
        prefix,
        "--output",
        output.as_posix(),
    )
    assert result.returncode != 0, case
    assert not result.stdout
    assert not output.exists()
    assert not list(exports.iterdir())
    assert not any("--metadata-file" in row["args"] for row in calls(environment))


@pytest.mark.heavy
def test_remote_explicit_layer_cache_d411_import_error_with_zero_exit_refuses_and_withholds_exports(
    tmp_path: Path, resolved_cache: ResolvedCache
) -> None:
    repository, environment, exports, arguments, prefix, manifest_digest = resolved_cache
    digest_ref = f"{prefix}/api@{manifest_digest}"
    environment["FAKE_BAKE_PROGRESS"] = (
        f"#4 importing cache manifest from {digest_ref}\n"
        "#4 inferred cache manifest type: application/vnd.oci.image.manifest.v1+json done\n"
        "#4 ERROR: httpReadSeeker: failed open: not found\n"
        "#8 exporting to oci image format\n#8 DONE 0.1s\n"
    )
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--target",
        "api",
        "--layer-cache",
        prefix,
        "--output",
        output.as_posix(),
    )
    assert result.returncode != 0
    assert "Layer cache verification failed for api (cache-import-error)." in result.stderr
    assert not result.stdout
    assert not output.exists()
    assert not list(exports.iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "progress_template", "extra_env"),
    [
        ("truncated-cached", "#4 importing cache manifest from __DIGEST_REF__\n#4 CACHED\n", {}),
        (
            "tag-form-observation",
            "#4 importing cache manifest from __TAG_REF__\n#4 DONE 0.0s\n",
            {},
        ),
        (
            "duplicate-import",
            "#4 importing cache manifest from __DIGEST_REF__\n#4 DONE 0.0s\n"
            "#5 importing cache manifest from __DIGEST_REF__\n#5 DONE 0.0s\n",
            {},
        ),
        ("canceled-import", "#4 importing cache manifest from __DIGEST_REF__\n#4 CANCELED\n", {}),
        (
            "sticky-import-error",
            "#4 importing cache manifest from __DIGEST_REF__\n#4 DONE 0.0s\n#4 ERROR: late\n",
            {},
        ),
        (
            "unrelated-export-error",
            "#4 importing cache manifest from __DIGEST_REF__\n#4 DONE 0.0s\n"
            "#8 ERROR writing layer quota\n",
            {},
        ),
    ],
)
def test_remote_explicit_layer_cache_rejects_faulty_progress(
    tmp_path: Path,
    resolved_cache: ResolvedCache,
    case: str,
    progress_template: str,
    extra_env: dict[str, str],
) -> None:
    repository, environment, exports, arguments, prefix, manifest_digest = resolved_cache
    main_hash = hashlib.sha256(b"api:refs/heads/main").hexdigest()
    tag_ref = f"{prefix}/api:cache-v2-{main_hash}"
    digest_ref = f"{prefix}/api@{manifest_digest}"
    environment["FAKE_BAKE_PROGRESS"] = progress_template.replace(
        "__DIGEST_REF__", digest_ref
    ).replace("__TAG_REF__", tag_ref)
    environment.update(extra_env)
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--target",
        "api",
        "--layer-cache",
        prefix,
        "--output",
        output.as_posix(),
    )
    assert result.returncode != 0, case
    assert not result.stdout
    assert not output.exists()
    assert not list(exports.iterdir())


@pytest.mark.heavy
def test_remote_explicit_layer_cache_export_failure_after_first_target_withholds_all_archives(
    tmp_path: Path, resolved_cache: ResolvedCache
) -> None:
    repository, environment, exports, arguments, prefix, _ = resolved_cache
    environment["PIPELINE_FAIL_AFTER_ARCHIVE"] = "worker"
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        *arguments,
        "--layer-cache",
        prefix,
        "--output",
        output.as_posix(),
    )
    assert result.returncode == 54
    assert not result.stdout
    assert not output.exists()
    assert not list(exports.iterdir())


@pytest.mark.heavy
def test_explicit_layer_cache_validates_cli_targets_and_collisions_before_probe(
    tmp_path: Path,
) -> None:
    repository = image_fixture(tmp_path)
    environment, _, arguments = remote_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    non_main = bash(
        BUILD_IMAGES,
        "build",
        "--repository-root",
        repository.as_posix(),
        "--git-ref",
        "refs/heads/feature",
        *arguments,
        "--layer-cache",
        "registry.example.invalid/build-cache/org/repo",
        cwd=repository.parent,
        env=environment,
        check=False,
    )
    assert non_main.returncode != 0
    assert "refs/heads/main" in non_main.stderr
    assert not curl_log.exists()

    preflight_dir = tmp_path / "preflight"
    preflight_dir.mkdir()
    preflight_env = nerdctl_fixture(preflight_dir, repository)
    preflight = bash(
        BUILD_IMAGES,
        "preflight",
        "--repository-root",
        repository.as_posix(),
        "--container-client",
        "nerdctl",
        "--builder",
        "fixture-buildkit",
        "--layer-cache",
        "registry.example.invalid/build-cache/org/repo",
        cwd=repository.parent,
        env=preflight_env,
        check=False,
    )
    assert preflight.returncode != 0
    assert "not supported for preflight" in preflight.stderr

    plan_args = ["--container-client", "remote", "--buildx-binary", arguments[-1]]
    for bad_prefix in (
        "https://registry.example.invalid/build-cache/org",
        "user@registry.example.invalid/build-cache/org",
        "registry/build-cache/org",
        "index.docker.io/build-cache/org",
        "docker.io/build-cache/org",
        "docker.io:443/build-cache/org",
        "registry-1.docker.io/build-cache/org",
        "registry.example.invalid/build-cache/org:tag",
        f"registry.example.invalid/build-cache/org@sha256:{'a' * 64}",
        "registry.example.invalid/build-cache/../org",
        "registry.example.invalid/build-cache/Org",
        "registry.example.invalid/build-cache/org/",
    ):
        bad = invoke(repository, environment, "plan", *plan_args, "--layer-cache", bad_prefix)
        assert bad.returncode != 0, bad_prefix
        assert "Invalid --layer-cache repository prefix." in bad.stderr
        assert not curl_log.exists()

    for collision_prefix in ("registry.example.invalid/org", "REGISTRY.example.invalid/org"):
        colliding = invoke(
            repository, environment, "plan", *plan_args, "--layer-cache", collision_prefix
        )
        assert colliding.returncode != 0
        assert "collides" in colliding.stderr

    # Targets incompatible with OCI repository component spelling fail when --layer-cache is passed,
    # while preserving existing target spelling when --layer-cache is omitted.
    upper_repo = tmp_path / "upper-repo"
    descriptor = {
        "schema": 1,
        "bake_file": "docker-bake.json",
        "images": {
            "Api": {
                "repository": "registry.example.invalid/org/api",
                "build_paths": ["components/api"],
            }
        },
    }
    recipe = {"target": {"Api": {"context": "components/api", "dockerfile": "Dockerfile"}}}
    initialize_repository(
        upper_repo,
        {
            ".keroack/images.json": json.dumps(descriptor),
            "docker-bake.json": json.dumps(recipe),
            "version.txt": "v1.0.0\n",
            "components/api/Dockerfile": "FROM scratch\n",
        },
    )
    assert invoke(upper_repo, environment, "plan", *plan_args).returncode == 0
    bad_target = invoke(
        upper_repo,
        environment,
        "plan",
        *plan_args,
        "--layer-cache",
        "registry.example.invalid/build-cache/org/repo",
    )
    assert bad_target.returncode != 0
    assert "incompatible with --layer-cache" in bad_target.stderr


@pytest.mark.heavy
def test_remote_receipt_cannot_replace_a_selected_archive(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    alias = tmp_path / "export-alias"
    link_directory(alias, exports)
    result = invoke(
        repository, environment, "build", *arguments, "--output", (alias / "api.oci.tar").as_posix()
    )
    assert result.returncode != 0, result.stderr
    assert "Output destination overlaps a selected archive" in result.stderr
    assert not result.stdout
    assert not any("--metadata-file" in row["args"] for row in calls(environment))
    assert not list(exports.iterdir())


@pytest.mark.heavy
def test_explicit_layer_cache_plan_is_probe_free_and_excludes_env_from_recipe_identity(
    tmp_path: Path,
) -> None:
    repository = image_fixture(tmp_path)
    base_env, _, base_args = remote_fixture(tmp_path)
    (tmp_path / "with-curl").mkdir()
    env_with_curl, curl_log, _ = install_fake_curl(
        tmp_path / "with-curl", base_env, authority="registry.example.invalid"
    )
    plan_args = ["--container-client", "remote", "--buildx-binary", base_args[-1]]
    no_cache = invoke(repository, base_env, "plan", *plan_args)
    assert no_cache.returncode == 0, no_cache.stderr
    plan_a = invoke(
        repository,
        base_env,
        "plan",
        *plan_args,
        "--layer-cache",
        "registry.example.invalid/build-cache/org/first",
    )
    assert plan_a.returncode == 0, plan_a.stderr
    planned_output = tmp_path / "plan.json"
    plan_b = invoke(
        repository,
        {**env_with_curl, "KEROACK_LAYER_CACHE_CA": str(tmp_path / "ca.crt")},
        "plan",
        *plan_args,
        "--layer-cache",
        "registry.example.invalid/build-cache/org/second",
        "--output",
        planned_output.as_posix(),
    )
    assert plan_b.returncode == 0, plan_b.stderr
    assert planned_output.is_file()
    assert not plan_b.stdout
    assert not curl_log.exists()
    data_none = json.loads(no_cache.stdout)
    data_a = json.loads(plan_a.stdout)
    data_b = json.loads(planned_output.read_text())
    assert "layer_cache" not in data_none["images"]["api"]
    assert (
        data_none["images"]["api"]["recipe_sha256"]
        == data_a["images"]["api"]["recipe_sha256"]
        == data_b["images"]["api"]["recipe_sha256"]
    )
    main_hash = hashlib.sha256(b"api:refs/heads/main").hexdigest()
    assert data_a["images"]["api"].get("layer_cache") == {
        "import_ref": f"registry.example.invalid/build-cache/org/first/api:cache-v2-{main_hash}",
        "import_digest": None,
        "export_ref": f"registry.example.invalid/build-cache/org/first/api:cache-v2-{main_hash}",
        "import_completed": None,
    }


@pytest.mark.heavy
@pytest.mark.parametrize("changed_input", ["helper", "decoder-lock"])
def test_layer_cache_helper_bytes_change_recipe_identity(
    tmp_path: Path, changed_input: str
) -> None:
    repository = image_fixture(tmp_path)
    environment, _, arguments = remote_fixture(tmp_path)
    infra = tmp_path / "infra"
    for directory in ("tools/cmd/images", "tools/internal/images", "tools/internal/lib"):
        shutil.copytree(REPOSITORY_ROOT / directory, infra / directory)
    script = infra / "tools/cmd/images/build.sh"
    args = [
        "plan",
        "--repository-root",
        str(repository),
        "--git-ref",
        "refs/heads/main",
        "--container-client",
        "remote",
        "--buildx-binary",
        arguments[-1],
    ]
    before = bash(script, *args, cwd=tmp_path, env=environment)
    if changed_input == "helper":
        helper = infra / "tools/internal/images/layer-cache.sh"
        helper.write_text(helper.read_text() + "\n# Test-only source identity change.\n")
    else:
        lock = infra / "tools/internal/images/toolchain.json"
        config = json.loads(lock.read_text())
        config["layer_cache_decoder"]["platforms"]["linux/amd64"]["sha256"] = "0" * 64
        lock.write_text(json.dumps(config))
    after = bash(script, *args, cwd=tmp_path, env=environment)
    first = json.loads(before.stdout)["images"]["api"]
    second = json.loads(after.stdout)["images"]["api"]
    assert first["source_tree"] == second["source_tree"]
    assert first["recipe_sha256"] != second["recipe_sha256"]


@pytest.mark.heavy
@pytest.mark.parametrize(
    "artifact", ["missing", "good", "size", "digest", "stamp", "identity", "symlink", "platform"]
)
def test_explicit_layer_cache_requires_verified_decoder_before_probe(
    tmp_path: Path, artifact: str, cache_decoder_artifact: Path, thin_image_tools: Path
) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    infra = thin_image_tools
    options: list[str] = []
    copy_log = tmp_path / "decoder-copies"
    if artifact != "missing":
        decoder = tmp_path / ("verified local decoder" + cache_decoder_artifact.suffix)
        if artifact == "size":
            decoder.write_bytes(b"short file")
        elif artifact == "symlink":
            decoder.symlink_to(cache_decoder_artifact)
        else:
            shutil.copyfile(cache_decoder_artifact, decoder)
        options = cache_decoder_options(decoder)
        if artifact == "good":
            head = shutil.which("head")
            assert head is not None
            make_executable(
                Path(environment["PATH"].split(os.pathsep)[0]) / "head",
                f"""#!/bin/bash
if [[ "${{*: -1}}" == {shlex.quote(options[1])} ]]; then
  printf 'copy\\n' >> {shlex.quote(posix(copy_log))}
fi
exec {shlex.quote(posix(Path(head)))} "$@"
""",
            )
    if artifact == "platform":
        arm64_size = TOOLCHAIN["layer_cache_decoder"]["platforms"]["linux/arm64"]["size"]
        foreign_machine = "x86_64" if decoder.stat().st_size == arm64_size else "aarch64"
        make_executable(
            Path(environment["PATH"].split(os.pathsep)[0]) / "uname",
            f"""#!/bin/bash
case "$1" in
  -s) printf 'Linux\\n' ;;
  -m) printf '{foreign_machine}\\n' ;;
esac
""",
        )
    if artifact in ("digest", "stamp", "identity"):
        lock = infra / "tools/internal/images/toolchain.json"
        config = json.loads(lock.read_text())
        record = config["layer_cache_decoder"]
        if artifact == "digest":
            for platform in record["platforms"].values():
                platform["sha256"] = "0" * 64
        elif artifact == "stamp":
            record["version"] = "9.9.9+" + record["producer"]
        else:
            record["producer"] = "0" * 40
        lock.write_text(json.dumps(config))
    result = bash(
        infra / "tools/cmd/images/build.sh",
        "build",
        "--repository-root",
        str(repository),
        "--git-ref",
        "refs/heads/main",
        "--layer-cache",
        "registry.example.invalid/build-cache/service",
        *arguments,
        *options,
        cwd=tmp_path,
        env=environment,
        check=False,
    )
    if artifact == "good":
        assert result.returncode == 0, result.stderr
        assert len(json.loads(curl_log.read_text())) == 2
        assert sorted(path.name for path in exports.iterdir()) == ["api.oci.tar", "worker.oci.tar"]
        assert copy_log.read_text() == "copy\n"
    else:
        assert result.returncode != 0
        expected = {
            "missing": "regular absolute path",
            "size": "size mismatch",
            "digest": "digest mismatch",
            "stamp": "stamp mismatch",
            "identity": "No valid locked layer-cache decoder",
            "symlink": "regular absolute path",
            "platform": "size mismatch",
        }
        assert expected[artifact] in result.stderr
        assert not curl_log.exists()
        assert not any("--metadata-file" in row["args"] for row in calls(environment))
        assert not list(exports.iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize("fault", ["config", "schema"])
def test_explicit_layer_cache_checks_native_types_before_solving(
    tmp_path: Path, fault: str
) -> None:
    repository = image_fixture(tmp_path)
    environment, exports, arguments = remote_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    if fault == "config":
        config_file = Path(environment["DOCKER_CONFIG"]) / "config.json"
        config = json.loads(config_file.read_text())
        config["currentContext"] = 42
        config_file.write_text(json.dumps(config))
    else:
        control_file = Path(environment["FAKE_CURL_CONTROL"])
        control = json.loads(control_file.read_text())
        control["body"] = control["body"].replace('"schemaVersion": 2', '"schemaVersion": 2.0', 1)
        control_file.write_text(json.dumps(control))
    receipt = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        "--layer-cache",
        "registry.example.invalid/cache/project",
        "--output",
        receipt.as_posix(),
        *arguments,
    )
    assert result.returncode != 0
    if fault == "config":
        assert "malformed auth" in result.stderr
        assert not curl_log.exists()
    else:
        assert "unrecognized manifest" in result.stderr
        assert len(json.loads(curl_log.read_text())) == 1
    assert not any("--metadata-file" in row["args"] for row in calls(environment))
    assert not receipt.exists()
    assert not list(exports.iterdir())


@pytest.mark.heavy
@pytest.mark.parametrize(
    "fault",
    [
        "second-move-refused",
        "interrupted-after-first-move",
        "interrupted-cross-filesystem-copy",
        "foreign-archive-destination",
        "directory-archive-destination",
    ],
)
def test_remote_archive_exposure_refusal_removes_only_attempts_archives(
    tmp_path: Path, resolved_cache: ResolvedCache, fault: str
) -> None:
    repository, environment, exports, arguments, prefix, _ = resolved_cache
    move = bash_fixture_command("mv", tmp_path)
    make_executable(
        Path(environment["PATH"].split(os.pathsep)[0]) / "mv",
        f"""#!/bin/bash
set -euo pipefail
source="${{@: -2:1}}"
destination="${{*: -1}}"
peer="${{destination%/*}}/unrelated.txt"
fault={shlex.quote(fault)}
case "$fault:${{source##*/}}" in
  directory-archive-destination:worker.oci.tar)
    mkdir -- "$destination"
    printf 'preserve me' > "$peer"
    ;;
  foreign-archive-destination:worker.oci.tar)
    printf 'unrelated archive' > "$destination"
    printf 'preserve me' > "$peer"
    ;;
  second-move-refused:worker.oci.tar)
    printf 'preserve me' > "$peer"
    exit 72
    ;;
  interrupted-after-first-move:api.oci.tar|interrupted-cross-filesystem-copy:api.oci.tar)
    # The export directory models a separate filesystem mount.
    if [[ "$fault" == interrupted-cross-filesystem-copy &&
          "$source" != "${{destination%/*}}/"* ]]; then
      printf 'partial cross-filesystem copy' > "$destination"
    else
      {move} "$@"
    fi
    printf 'preserve me' > "$peer"
    interrupt_at_handoff
    exit
    ;;
esac
exec {move} "$@"
""",
    )
    receipt = tmp_path / "receipt.json"
    expected_exit = (
        1
        if fault in ("foreign-archive-destination", "directory-archive-destination")
        else (72 if fault == "second-move-refused" else 143)
    )
    output = f"{bash_pwd(tmp_path)}/{receipt.name}"
    call = ("build", *arguments, "--layer-cache", prefix, "--output", output)
    if expected_exit == 143:
        with interrupt_bash(
            BUILD_IMAGES,
            *image_arguments(repository, *call),
            cwd=repository.parent,
            env=environment,
        ):
            staging = list(exports.glob(".keroack-stage.*"))
            assert len(staging) == 1
            assert sorted(path.name for path in staging[0].iterdir()) == ["worker.oci.tar"]
            assert tarfile.is_tarfile(exports / "api.oci.tar")
            assert not (exports / "worker.oci.tar").exists()
            assert (exports / "unrelated.txt").read_text() == "preserve me"
            assert not receipt.exists()
    else:
        result = invoke(repository, environment, *call)
        assert result.returncode == expected_exit, result.stderr
        assert not result.stdout
    assert not receipt.exists()
    expected_files = ["unrelated.txt"]
    if fault == "foreign-archive-destination":
        expected_files.append("worker.oci.tar")
        assert (exports / "worker.oci.tar").is_file()
        assert (exports / "worker.oci.tar").read_bytes() == b"unrelated archive"
    if fault == "directory-archive-destination":
        expected_files.append("worker.oci.tar")
        assert list((exports / "worker.oci.tar").iterdir()) == []
    assert sorted(path.name for path in exports.iterdir()) == expected_files
    assert (exports / "unrelated.txt").read_text() == "preserve me"


@pytest.mark.heavy
@pytest.mark.parametrize("fault", ["copying-receipt", "after-receipt-rename", "receipt-directory"])
def test_remote_interruption_removes_receipt_scratch_and_exposed_archives(
    tmp_path: Path, resolved_cache: ResolvedCache, fault: str
) -> None:
    repository, environment, exports, arguments, prefix, _ = resolved_cache
    receipt = tmp_path / "receipt.json"
    output = f"{bash_pwd(tmp_path)}/{receipt.name}"
    tools = Path(environment["PATH"].split(os.pathsep)[0])
    if fault == "copying-receipt":
        receipt.write_text("previous receipt")
        cat = bash_fixture_command("cat", tmp_path)
        make_executable(
            tools / "cat",
            f"""#!/bin/bash
set -euo pipefail
if [[ "${{*: -1}}" != */receipt.json ]]; then
  exec {cat} "$@"
fi
{cat} "$@"
interrupt_at_handoff
""",
        )
    else:
        receipt_move_fixture(tools, output, directory_conflict=fault == "receipt-directory")
    call = ("build", *arguments, "--layer-cache", prefix, "--output", output)
    if fault == "receipt-directory":
        result = invoke(repository, environment, *call)
        assert result.returncode == 1, result.stderr
        assert not result.stdout
    else:
        with interrupt_bash(
            BUILD_IMAGES,
            *image_arguments(repository, *call),
            cwd=repository.parent,
            env=environment,
            returncode=143 if fault == "copying-receipt" else 0,
        ):
            if fault == "copying-receipt":
                assert receipt.read_text() == "previous receipt"
                (prepared,) = tmp_path.glob(".keroack-receipt.*")
            else:
                assert not list(tmp_path.glob(".keroack-receipt.*"))
                prepared = receipt
            assert prepared.stat().st_size > 0
            document = json.loads(prepared.read_text())
            assert document["schema"] == 1
            assert set(document["export"]["archives"]) == {"api", "worker"}
            for target, archive in document["export"]["archives"].items():
                assert (
                    hashlib.sha256((exports / f"{target}.oci.tar").read_bytes()).hexdigest()
                    == (archive["sha256"])
                )
    assert not list(tmp_path.glob(".keroack-receipt.*"))
    if fault == "after-receipt-rename":
        assert json.loads(receipt.read_text())["schema"] == 1
        assert sorted(path.name for path in exports.iterdir()) == ["api.oci.tar", "worker.oci.tar"]
        return
    assert not list(exports.iterdir())
    if fault == "copying-receipt":
        assert receipt.read_text() == "previous receipt"
    elif fault == "receipt-directory":
        (unrelated,) = receipt.iterdir()
        assert unrelated.name == "unrelated.txt"
        assert unrelated.read_text() == "preserve me"


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("config_scope", "default_path"),
    [
        ("registry.example.invalid", True),
        ("registry.example.invalid@pull", False),
        ("registry.example.invalid/build-cache/org/repo/api@push", False),
    ],
)
def test_portable_explicit_layer_cache_refuses_conflicting_buildx_auth(
    tmp_path: Path, config_scope: str, default_path: bool
) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    buildx_config = (
        Path(environment["DOCKER_CONFIG"]) / "buildx"
        if default_path
        else tmp_path / "builder-selection"
    )
    scoped_config = buildx_config / "config" / config_scope / "config.json"
    scoped_config.parent.mkdir(parents=True)
    scoped_config.write_text(Path(environment["DOCKER_CONFIG"], "config.json").read_text())
    environment["BUILDX_CONFIG"] = "" if default_path else str(buildx_config)
    result = invoke(
        repository,
        environment,
        "build",
        "--layer-cache",
        "registry.example.invalid/build-cache/org/repo",
    )
    assert result.returncode != 0, result.stderr
    assert "Buildx scoped auth" in result.stderr
    assert not result.stdout
    assert scoped_config.is_file()
    assert not curl_log.exists()
    assert not any("--metadata-file" in row["args"] for row in calls(environment))


@pytest.mark.heavy
def test_portable_explicit_layer_cache_keeps_selected_builder_and_config_identity(
    tmp_path: Path,
) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment, curl_log, _ = install_fake_curl(
        tmp_path, environment, authority="registry.example.invalid"
    )
    config = Path(environment["DOCKER_CONFIG"])
    buildx = tmp_path / "existing-buildx"
    unrelated = buildx / "config/other.example.invalid/config.json"
    unrelated.parent.mkdir(parents=True)
    unrelated.write_text("{}")
    builder_state = Path(environment["PIPELINE_DOCKER_LOG"]).with_suffix(".builder.json")
    builder_state.write_text(
        json.dumps({"name": "selected", "image": TOOLCHAIN["buildkit"], "owner": ""})
    )
    environment.update(
        DOCKER_CONFIG=config.name,
        BUILDX_CONFIG=buildx.name,
        DOCKER_AUTH_CONFIG='{"auths":{"ambient":{}}}',
        PIPELINE_RECORD_CONFIG="true",
    )
    result = invoke(
        repository,
        environment,
        "build",
        "--target",
        "api",
        "--builder",
        "selected",
        "--layer-cache",
        "registry.example.invalid/build-cache/org/repo",
    )
    assert result.returncode == 0, result.stderr
    assert len(json.loads(curl_log.read_text())) == 1
    rows = calls(environment)
    assert not any(row["args"][:2] == ["buildx", "create"] for row in rows)
    (solve,) = [row for row in rows if "--metadata-file" in row["args"]]
    assert solve["args"][solve["args"].index("--builder") + 1] == "selected"
    assert solve["docker_config"] == str(config)
    assert solve["buildx_config"] == str(buildx)
    assert not solve["docker_auth_override"]
    assert unrelated.read_text() == "{}"


@pytest.mark.heavy
def test_explicit_layer_cache_policy_independence_native_reuse_and_canary_nonleak(
    tmp_path: Path,
) -> None:
    repository = image_fixture(tmp_path)
    # 1. Explicit cache overrides registry policy's current/main cache-from/cache-to.
    reg_dir = tmp_path / "reg"
    reg_dir.mkdir()
    reg_env = docker_fixture(reg_dir)
    prefix = "registry.example.invalid/build-cache/org/repo"
    reg_env, curl_log, manifest_digest = install_fake_curl(
        reg_dir, reg_env, authority="registry.example.invalid"
    )
    reg_env["DOCKER_AUTH_CONFIG"] = '{"auths":{"leaked":{}}}'
    reg_result = invoke(
        repository,
        reg_env,
        "build",
        "--policy",
        "registry",
        "--publish",
        "true",
        "--layer-cache",
        prefix,
    )
    assert reg_result.returncode == 0, reg_result.stderr
    assert len(json.loads(curl_log.read_text())) == 2
    reg_builds = [row for row in calls(reg_env) if "--metadata-file" in row["args"]]
    assert reg_builds[0]["recipe"]["target"]["api"]["cache-from"] == [
        {"type": "registry", "ref": f"{prefix}/api@{manifest_digest}"}
    ]
    assert reg_builds[0]["recipe"]["target"]["api"]["cache-to"] == [
        {
            "type": "registry",
            "ref": f"{prefix}/api:cache-v2-{hashlib.sha256(b'api:refs/heads/main').hexdigest()}",
            "mode": "max",
            "compression": "zstd",
            "oci-mediatypes": "true",
            "force-compression": "true",
        }
    ]
    assert json.loads(reg_result.stdout)["images"]["api"]["published"] is True

    # 2. Without --layer-cache, portable registry policy keeps current/main fallback behavior.
    plain_reg_dir = tmp_path / "plain-reg"
    plain_reg_dir.mkdir()
    plain_env = jq_windows_stdout(plain_reg_dir, docker_fixture(plain_reg_dir))
    plain_res = invoke(repository, plain_env, "build", "--policy", "registry", "--publish", "true")
    assert plain_res.returncode == 0, plain_res.stderr
    image = json.loads(plain_res.stdout)["images"]["api"]
    assert image["reference"] == f"registry.example.invalid/org/api@{image['digest']}"
    plain_builds = [row for row in calls(plain_env) if "--metadata-file" in row["args"]]
    main_hash = hashlib.sha256(b"api:refs/heads/main").hexdigest()
    assert plain_builds[0]["recipe"]["target"]["api"]["cache-from"] == [
        {"type": "registry", "ref": f"registry.example.invalid/org/api:cache-v2-{main_hash}"}
    ]

    # 3. Reused native images perform no cache probe or Bake solve.
    reuse_dir = tmp_path / "reuse"
    reuse_dir.mkdir()
    reuse_env = docker_fixture(reuse_dir)
    reuse_env, reuse_curl_log, _ = install_fake_curl(
        reuse_dir, reuse_env, authority="registry.example.invalid"
    )
    reuse_env["PIPELINE_CACHE_HIT"] = "true"
    reuse_res = invoke(
        repository,
        reuse_env,
        "build",
        "--policy",
        "local",
        "--layer-cache",
        prefix,
        "--cache-decoder",
        str(tmp_path / "unavailable decoder"),
    )
    assert reuse_res.returncode == 0, reuse_res.stderr
    assert not reuse_curl_log.exists()
    assert not any("--metadata-file" in row["args"] for row in calls(reuse_env))
    reuse_image = json.loads(reuse_res.stdout)["images"]["api"]
    assert reuse_image["source"] == "reused"
    assert reuse_image["layer_cache"]["import_digest"] is None
    assert reuse_image["layer_cache"]["import_completed"] is None

    # 4. Canary non-leak across remote build output, recipe, buildx env, and exports.
    canary_raw = "cache-robot:fake-canary-secret"
    canary_b64 = base64.b64encode(canary_raw.encode()).decode()
    rem_dir = tmp_path / "canary-remote"
    rem_dir.mkdir()
    rem_env, rem_exports, rem_args = remote_fixture(rem_dir)
    rem_env, rem_curl_log, _ = install_fake_curl(
        rem_dir, rem_env, authority="registry.example.invalid"
    )
    ca = rem_dir / "ca.crt"
    ca.write_text("fake test CA\n")
    rem_env.update(
        DOCKER_AUTH_CONFIG="fake-auth-config",
        SSLKEYLOGFILE=str(rem_dir / "tls-keys"),
        KEROACK_LAYER_CACHE_CA=ca.relative_to(repository.parent).as_posix(),
        FAKE_CAPTURE_ENV="1",
    )
    # Only this synthetic environment reaches the recorder; it contains no live credential.
    assert BASH is not None
    rem_res = subprocess.run(
        [
            BASH,
            posix(BUILD_IMAGES),
            "build",
            "--repository-root",
            repository.as_posix(),
            "--git-ref",
            "refs/heads/main",
            *rem_args,
            "--layer-cache",
            prefix,
            *cache_decoder_options(),
        ],
        cwd=repository.parent,
        env=rem_env,
        capture_output=True,
        text=True,
        check=False,
    )
    assert rem_res.returncode == 0, rem_res.stderr
    rem_rows = calls(rem_env)
    for secret in (canary_raw, canary_raw.split(":")[1], canary_b64):
        assert secret not in rem_res.stdout + rem_res.stderr
        assert secret not in json.dumps(rem_rows)
        for archive in rem_exports.iterdir():
            assert secret.encode() not in archive.read_bytes()
    assert all(not row.get("docker_auth_config_present") for row in rem_rows)
    for row in rem_rows:
        if "recipe" in row:
            assert row["context_has_canary"] is False
            assert not row["context_symlinks"]
            assert row["run_secret_mount"] is False
            assert row["environment"] is not None
    assert all(not row["ssl_key_log_present"] for row in rem_rows if "recipe" in row)
    assert all(
        path_from_bash(row["ssl_cert_file"], cwd=tmp_path) == ca
        for row in rem_rows
        if "recipe" in row
    )
    assert all(
        canary_b64 not in a and canary_raw not in a
        for r in json.loads(rem_curl_log.read_text())
        for a in r["args"]
    )


@pytest.mark.heavy
def test_nerdctl_plan_is_daemon_free_and_has_distinct_backend_identity(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    docker = plan(repository, docker_fixture(tmp_path))
    environment = nerdctl_fixture(tmp_path, repository)
    first = plan(repository, environment)
    assert first["images"]["api"]["container_client"] == "nerdctl"
    assert first["images"]["api"]["recipe_sha256"] != docker["images"]["api"]["recipe_sha256"]
    assert all(row["client"] == "buildx" for row in calls(environment))
    assert all(row["args"] == ["version"] or "--print" in row["args"] for row in calls(environment))
    assert not list(Path(environment["IMAGE_BUILDER_STATE_ROOT"]).glob(".keroack-image.*"))
    assert first == plan(repository, environment)


@pytest.mark.heavy
@pytest.mark.parametrize("registry", [False, True])
def test_nerdctl_build_preserves_context_export_and_publication_contract(
    tmp_path: Path, registry: bool
) -> None:
    repository = image_fixture(tmp_path)
    environment = jq_windows_stdout(tmp_path, nerdctl_fixture(tmp_path, repository))
    arguments = ("--policy", "registry", "--publish", "true") if registry else ()
    result = invoke(repository, environment, "build", "--builder", "fixture-buildkit", *arguments)
    assert result.returncode == 0, result.stderr
    rows = calls(environment)
    assert not any(row["client"] == "docker" for row in rows)
    builds = [row for row in rows if "--metadata-file" in row["args"]]
    assert [(row["args"][-1], "--no-cache" in row["args"]) for row in builds] == [
        ("api", False),
        ("worker", False),
    ]
    for row in builds:
        target = row["recipe"]["target"][row["args"][-1]]
        assert target["output"][0]["rewrite-timestamp"] == "true"
        assert target["output"][0]["type"] == "docker"
        assert target["output"][0]["dest"].startswith(environment["IMAGE_BUILDER_STATE_ROOT"])
        assert permitted(row["args"]) == [
            f"fs.write={os.path.dirname(target['output'][0]['dest'])}"
        ]
        assert target["args"]["SOURCE_DATE_EPOCH"] == "0"
        assert target["platforms"] == ["linux/amd64"]
        assert row["files"] == ["Dockerfile", "payload.txt"]
        if registry:
            assert target["cache-to"][0]["mode"] == "max"
            assert len(target["cache-from"]) == 1
        else:
            assert "cache-from" not in target
            assert "cache-to" not in target
    assert len([row for row in rows if row["args"][0] == "create"]) == 1
    operations = [row["operation"][0] for row in rows if "operation" in row]
    assert operations.count("load") == 2
    assert ("push" in operations) is registry
    assert not any(row["args"][0] in ("prune", "rm", "stop") for row in rows)
    for image in json.loads(result.stdout)["images"].values():
        assert image["published"] is registry
        assert (image["digest"] is not None) is registry


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("field", "value"),
    [
        (0, "moby/buildkit:foreign"),
        (1, "foreign-owner"),
        (2, False),
        (3, {"Type": "bind", "RW": True, "Source": "/foreign", "Destination": "/run/buildkit"}),
    ],
)
def test_nerdctl_rejects_foreign_builder_before_metadata_creation(
    tmp_path: Path, field: int, value: object
) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    path = Path(environment["FAKE_BUILDER_METADATA"])
    entries = [json.loads(line) for line in path.read_text().splitlines()]
    entries[field] = value
    path.write_text("\n".join(json.dumps(entry) for entry in entries), encoding="utf-8")
    result = invoke(repository, environment, "build", "--builder", "fixture-buildkit")
    assert result.returncode != 0
    assert "ownership or socket/cache binding" in result.stderr
    assert not result.stdout
    assert not any(
        row["args"][0] == "create" or "--metadata-file" in row["args"] for row in calls(environment)
    )


@pytest.mark.heavy
def test_nerdctl_preflight_only_verifies_existing_resources(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    state_root = Path(environment["IMAGE_BUILDER_STATE_ROOT"])
    before = sorted(str(path.relative_to(state_root)) for path in state_root.rglob("*"))
    result = invoke(repository, environment, "preflight", "--builder", "fixture-buildkit")
    assert result.returncode == 0, result.stderr
    assert sorted(str(path.relative_to(state_root)) for path in state_root.rglob("*")) == before
    assert not any(row["args"][0] in ("create", "inspect", "bake") for row in calls(environment))


@pytest.mark.heavy
def test_docker_preflight_is_rejected_without_client_calls(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    result = invoke(repository, environment, "preflight")
    assert result.returncode != 0
    assert "supported only for nerdctl" in result.stderr
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("failure", "expected"), [("FAKE_LOAD_FAILURE", 54), ("PIPELINE_FAIL_TARGET", 53)]
)
def test_nerdctl_failures_do_not_publish_complete_receipts(
    tmp_path: Path, failure: str, expected: int
) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    environment[failure] = "worker" if failure == "PIPELINE_FAIL_TARGET" else "true"
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        "--builder",
        "fixture-buildkit",
        "--output",
        output.as_posix(),
    )
    assert result.returncode == expected, result.stderr
    assert not output.exists()
    assert not list(Path(environment["IMAGE_BUILDER_STATE_ROOT"]).glob(".keroack-image.*"))


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("key", "value"),
    [
        ("IMAGE_CONTAINER_CLIENT", "podman"),
        ("IMAGE_CONTAINERD_NAMESPACE", "../foreign"),
        ("IMAGE_CONTAINERD_ADDRESS", "tcp://host:123"),
        ("IMAGE_NERDCTL_SNAPSHOTTER", "--other"),
    ],
)
def test_backend_configuration_rejected_before_frontend_or_client_calls(
    tmp_path: Path, key: str, value: str
) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    environment[key] = value
    result = invoke(repository, environment, "build", "--builder", "fixture-buildkit")
    assert result.returncode != 0
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("diagnostic", "missing"),
    [
        (r'time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\nno such image: {image}"', True),
        (
            'time="2026-09-14T17:00:00Z" level=error '
            'msg="failure inspecting image: missing content"\n'
            r'time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\nno such image: {image}"',
            False,
        ),
        (
            r'time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\n'
            'containerd image service failed: permission denied: {image}"',
            False,
        ),
        (
            r'time="2026-09-14T17:00:00Z" level=fatal msg="1 errors:\n'
            'no such image: registry.invalid/other:tag"',
            False,
        ),
    ],
)
def test_nerdctl_probe_distinguishes_absence_from_damaged_or_inaccessible_images(
    tmp_path: Path, diagnostic: str, missing: bool
) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    reference = "registry.invalid/fixture:tag"
    environment.update(
        {
            "IMAGE": reference,
            "MODE": "local",
            "FAKE_INSPECT_FAILURE": diagnostic.format(image=reference),
        }
    )
    result = bash(
        REPOSITORY_ROOT / "tools/internal/images/probe-image-availability.sh",
        cwd=repository,
        env=environment,
        check=False,
    )
    assert result.returncode == (0 if missing else 1)
    assert result.stdout == ("status=missing\n" if missing else "status=error\n")
    assert not list(Path(environment["IMAGE_BUILDER_STATE_ROOT"]).glob(".keroack-image.*"))


@pytest.mark.heavy
def test_nerdctl_missing_metadata_is_not_created_during_preflight(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    metadata = Path(environment["IMAGE_BUILDER_STATE_ROOT"]) / "nerdctl"
    metadata.rmdir()
    result = invoke(repository, environment, "preflight", "--builder", "fixture-buildkit")
    assert result.returncode != 0
    assert "preprovisioned nerdctl metadata" in result.stderr
    assert not metadata.exists()
    assert not any("operation" in row for row in calls(environment))


@pytest.mark.heavy
def test_nerdctl_symlinked_state_root_is_rejected_without_calls(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = nerdctl_fixture(tmp_path, repository)
    link = tmp_path / "state-link"
    link.symlink_to(environment["IMAGE_BUILDER_STATE_ROOT"], target_is_directory=True)
    environment["IMAGE_BUILDER_STATE_ROOT"] = str(link)
    result = invoke(repository, environment)
    assert result.returncode != 0
    assert "symlinks" in result.stderr
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.skipif(sys.platform != "linux", reason="the estate recipe consumes a Linux engine")
def test_estate_job_recipe_exports_the_engine_and_warming_inputs(tmp_path: Path) -> None:
    descriptor = ".keroack/images.json"
    dockerfile = "tools/cmd/images/job/Dockerfile"
    bake = "tools/cmd/images/job.bake.json"
    assert (REPOSITORY_ROOT / descriptor).is_file(), "the estate job descriptor must be committed"
    repository = tmp_path / "estate image"
    initialize_repository(repository)
    records = (
        bash(REPOSITORY_ROOT / "provision/packages.sh", "engine-info", cwd=REPOSITORY_ROOT)
        .stdout.rstrip("\0")
        .split("\0")
    )
    engine_inputs = {
        value for key, value in zip(records[::2], records[1::2], strict=True) if key == "input"
    }
    warming = f"{Path(dockerfile).parent}/warming"
    consumed = engine_inputs | {
        "install.sh",
        "provision/packages.sh",
        "provision/catalog.json",
        dockerfile,
        f"{Path(dockerfile).parent}/install.sh",
        f"{warming}/pyproject.toml",
        f"{warming}/uv.lock",
        f"{warming}/.pre-commit-config.yaml",
        f"{warming}/inputs.json",
    }
    selected_test_sources = {
        "provision/internal/act/images_test.go",
        "provision/internal/project/testdata/infra.json",
    }
    for path in consumed | selected_test_sources | {descriptor, bake, "version.txt"}:
        destination = repository / path
        destination.parent.mkdir(parents=True, exist_ok=True)
        shutil.copyfile(REPOSITORY_ROOT / path, destination)
    # Use the single-image Docker loader with the same generated job and selected inputs.
    local_descriptor = repository / descriptor
    local_images = json.loads(local_descriptor.read_text())
    assert local_images["images"]["job"].pop("platforms") == ["linux/amd64", "linux/arm64"]
    local_descriptor.write_text(json.dumps(local_images))
    commit_all(repository, "candidate source")

    environment = docker_fixture(tmp_path)
    environment["PIPELINE_JOB_INPUTS"] = json.dumps(sorted(consumed | selected_test_sources))
    for downloader in ("curl", "wget"):
        make_executable(tmp_path / "fake tools" / downloader, "#!/bin/sh\nexit 93\n")
    planned = plan(repository, environment)["images"]
    assert list(planned) == ["job"]
    image = planned["job"]
    assert image["repository"] == "ghcr.io/keroack/job"
    assert image["platform"] == "linux/amd64"
    assert image["recipe"]["context"] == "."
    assert image["recipe"]["target"] == "job"
    assert image["recipe"]["dockerfile"] == dockerfile
    assert not {bake, descriptor}.intersection(image["build_paths"])
    rejected = invoke(repository, environment, "plan", "--target", "system")
    assert rejected.returncode != 0
    assert "Unknown image target" in rejected.stderr

    solved = invoke(repository, environment, "build")
    assert solved.returncode == 0, solved.stderr
    solve = next(row for row in calls(environment) if "context_files" in row)
    assert set(solve["context_files"]) == consumed | selected_test_sources
    assert solve["engine_info"].rstrip("\0").split("\0") == records
    assert "org.opencontainers.image.source" not in image["recipe"]["labels"]
    assert "org.opencontainers.image.source" not in (repository / dockerfile).read_text()

    def identity() -> str:
        return str(plan(repository, environment)["images"]["job"]["recipe_sha256"])

    previous = image["recipe_sha256"]
    (repository / "README.md").write_text("An unrelated change\n")
    commit_all(repository, "unrelated")
    assert identity() == previous

    def generate(*arguments: str) -> CompletedProcess[str]:
        return run(
            [HOST_ENGINE, "--infra", repository, "project", "job-image", *arguments],
            cwd=repository,
            check=False,
        )

    current = generate("--check")
    assert current.returncode == 0, current.stderr
    for path, tail, diagnostic in (
        (bake, b"", ""),
        (dockerfile, b"\n# Recipe change\n", "generated recipe drift"),
        ("provision/internal/config/schema.json", b"\n", ""),
        (f"{warming}/uv.lock", b"\n", "frozen warming input"),
    ):
        changed = repository / path
        original = changed.read_bytes()
        changed.write_bytes(
            original + tail if tail else original.replace(b'"target": "job"', b'"target": "system"')
        )
        refused = invoke(repository, environment)
        assert refused.returncode != 0
        assert "dirty" in refused.stderr.lower()
        commit_all(repository, f"change {path}")
        assert identity() != previous, path
        if diagnostic:
            stale = generate("--check")
            assert stale.returncode != 0
            assert diagnostic in stale.stderr
        if path == dockerfile:
            rendered = generate()
            assert rendered.returncode == 0, rendered.stderr
            assert changed.read_bytes() == original
        else:
            changed.write_bytes(original)
        commit_all(repository, f"restore {path}")
        previous = identity()


@pytest.mark.heavy
def test_plan_tracks_each_effective_recipe_independently(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    first = plan(repository, environment)
    (repository / "README.md").write_text("Changed docs\n", encoding="utf-8")
    commit_all(repository, "docs")
    docs = plan(repository, environment)
    assert first["source_commit"] != docs["source_commit"]
    for name in ("api", "worker"):
        assert first["images"][name]["recipe_sha256"] == docs["images"][name]["recipe_sha256"]

    recipe_file = repository / "docker-bake.json"
    recipe = json.loads(recipe_file.read_text(encoding="utf-8"))
    recipe["target"]["worker"]["args"]["FLAVOR"] = "changed"
    recipe_file.write_text(json.dumps(recipe), encoding="utf-8")
    commit_all(repository, "worker recipe")
    changed = plan(repository, environment)
    assert docs["images"]["api"]["recipe_sha256"] == changed["images"]["api"]["recipe_sha256"]
    assert docs["images"]["worker"]["recipe_sha256"] != changed["images"]["worker"]["recipe_sha256"]


@pytest.mark.heavy
@pytest.mark.parametrize("client", ["docker", "nerdctl"])
@pytest.mark.parametrize("registry", [False, True])
def test_exported_source_identity_is_retained_separately_from_transport(
    tmp_path: Path, client: str, registry: bool
) -> None:
    owner = image_fixture(tmp_path / "owner")
    (owner / "owner.txt").write_text("Owning repository only")
    git(owner, "add", "owner.txt")
    run(
        ["git", "commit", "-qm", "owning source"],
        cwd=owner,
        env={"GIT_AUTHOR_DATE": "@1234567890 +0000", "GIT_COMMITTER_DATE": "@1234567890 +0000"},
    )
    owning_commit = git(owner, "rev-parse", "HEAD").stdout.strip()
    epoch = git(owner, "log", "-1", "--format=%ct").stdout.strip()
    repository = image_fixture(tmp_path)
    bake_file = repository / "docker-bake.json"
    bake = json.loads(bake_file.read_text())
    bake["target"]["worker"]["args"].update(PROJECT_GIT_OID=owning_commit, SOURCE_DATE_EPOCH=epoch)
    bake_file.write_text(json.dumps(bake))
    transport = commit_all(repository, "matching source arguments")
    assert owning_commit != transport
    assert epoch != git(repository, "log", "-1", "--format=%ct").stdout.strip()
    assert git(repository, "cat-file", "-e", owning_commit, check=False).returncode != 0
    assert (
        git(owner, "rev-parse", "HEAD:components").stdout
        == git(repository, "rev-parse", "HEAD:components").stdout
    )
    environment = (
        nerdctl_fixture(tmp_path, repository) if client == "nerdctl" else docker_fixture(tmp_path)
    )
    environment.update({"PROJECT_GIT_OID": "ambient", "SOURCE_DATE_EPOCH": "1"})
    arguments = ("--source-commit", owning_commit, "--source-date-epoch", epoch)
    planned = invoke(repository, environment, "plan", *arguments)
    assert planned.returncode == 0, planned.stderr
    expected = json.loads(planned.stdout)
    assert expected["owning_source"] == {"commit": owning_commit, "source_date_epoch": epoch}
    assert expected["source_commit"] == transport
    assert expected["git_ref"] == "refs/heads/main"
    default = plan(repository, environment)
    assert "owning_source" not in default
    for name, image in expected["images"].items():
        default_args = default["images"][name]["recipe"]["args"]
        assert (
            default_args["PROJECT_GIT_OID"]
            == git(
                repository, "log", "-1", "--format=%h", "--", f"components/{name}"
            ).stdout.strip()
        )
        assert default_args["SOURCE_DATE_EPOCH"] == "0"
        assert image["source_tree"] == default["images"][name]["source_tree"]
        assert image["recipe"]["args"]["PROJECT_GIT_OID"] == owning_commit
        assert image["recipe"]["args"]["SOURCE_DATE_EPOCH"] == epoch
        assert image["recipe_sha256"] != default["images"][name]["recipe_sha256"]
    output = tmp_path / "export receipt.json"
    built = invoke(
        repository,
        environment,
        "build",
        *arguments,
        *(("--builder", "fixture-buildkit") if client == "nerdctl" else ()),
        "--output",
        output.as_posix(),
        *(("--policy", "registry", "--publish", "true") if registry else ()),
    )
    assert built.returncode == 0, built.stderr
    receipt = json.loads(output.read_text())
    assert receipt["owning_source"] == expected["owning_source"]
    assert receipt["source_commit"] == transport
    assert receipt["git_ref"] == expected["git_ref"]
    for row in calls(environment):
        if "--metadata-file" in row["args"]:
            name = row["args"][-1]
            assert (
                row["recipe"]["target"][name]["args"] == expected["images"][name]["recipe"]["args"]
            )
    for name, image in receipt["images"].items():
        assert image["recipe_sha256"] == expected["images"][name]["recipe_sha256"]
        assert image["source_tree"] == expected["images"][name]["source_tree"]
        assert image["published"] is registry


@pytest.mark.heavy
@pytest.mark.parametrize("change", ["commit", "epoch", "inputs", "transport"])
def test_exported_recipe_binds_source_identity_and_inputs(tmp_path: Path, change: str) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    commit, epoch = "a" * 40, "1234567890"
    first = invoke(
        repository, environment, "plan", "--source-commit", commit, "--source-date-epoch", epoch
    )
    assert first.returncode == 0, first.stderr
    if change == "commit":
        commit = "a" * 39 + "b"
    elif change == "epoch":
        epoch = "9999999999"
    else:
        path = "components/api/payload.txt" if change == "inputs" else "README.md"
        (repository / path).write_text("Changed")
        commit_all(repository, change)
    second = invoke(
        repository, environment, "plan", "--source-commit", commit, "--source-date-epoch", epoch
    )
    assert second.returncode == 0, second.stderr
    before, after = json.loads(first.stdout), json.loads(second.stdout)
    assert (
        before["images"]["api"]["recipe_sha256"] == after["images"]["api"]["recipe_sha256"]
    ) is (change == "transport")
    assert (before["images"]["api"]["source_tree"] == after["images"]["api"]["source_tree"]) is (
        change != "inputs"
    )


@pytest.mark.heavy
@pytest.mark.parametrize(
    "arguments",
    [
        ("--source-commit", "a" * 40),
        ("--source-date-epoch", "1234567890"),
        *(
            ("--source-commit", oid, "--source-date-epoch", "1234567890")
            for oid in ("", "a" * 7, "G" * 40, "0" * 40)
        ),
        *(
            ("--source-commit", "a" * 40, "--source-date-epoch", epoch)
            for epoch in ("", "-1", "1.5", "01", "1e9", "10000000000")
        ),
        (
            "--source-commit",
            "a" * 40,
            "--source-commit",
            "b" * 40,
            "--source-date-epoch",
            "1234567890",
        ),
        ("--source-commit", "a" * 40, "--source-date-epoch", "1", "--source-date-epoch", "2"),
    ],
)
def test_invalid_owning_source_operands_fail_before_frontend_use(
    tmp_path: Path, arguments: tuple[str, ...]
) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    result = invoke(repository, environment, "build", *arguments)
    assert result.returncode != 0
    assert "owning source" in result.stderr
    assert not result.stdout
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
def test_owning_source_options_are_documented_and_refused_for_preflight(tmp_path: Path) -> None:
    help_result = bash(BUILD_IMAGES, "--help", cwd=tmp_path)
    assert "--source-commit FULL_OID --source-date-epoch SECONDS" in help_result.stdout
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    result = invoke(
        repository,
        environment,
        "preflight",
        "--source-commit",
        "a" * 40,
        "--source-date-epoch",
        "0",
    )
    assert result.returncode != 0
    assert "owning source" in result.stderr
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
@pytest.mark.parametrize("argument", ["PROJECT_GIT_OID", "SOURCE_DATE_EPOCH"])
def test_exported_identity_refuses_conflicting_bake_arguments(
    tmp_path: Path, argument: str
) -> None:
    repository = image_fixture(tmp_path)
    recipe_file = repository / "docker-bake.json"
    recipe = json.loads(recipe_file.read_text())
    recipe["target"]["api"]["args"][argument] = "conflicting"
    recipe_file.write_text(json.dumps(recipe))
    commit_all(repository, "conflicting identity")
    environment = docker_fixture(tmp_path)
    result = invoke(
        repository, environment, "build", "--source-commit", "a" * 40, "--source-date-epoch", "0"
    )
    assert result.returncode != 0
    assert "owning source conflicts" in result.stderr
    assert not result.stdout
    assert all("--metadata-file" not in row["args"] for row in calls(environment))


@pytest.mark.heavy
def test_output_is_explicit_and_selected_dirty_inputs_fail(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    ambient = tmp_path / "github output"
    environment["GITHUB_OUTPUT"] = str(ambient)
    expected = plan(repository, environment)
    result = invoke(repository, environment, cwd=repository / "components")
    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout) == expected
    assert not ambient.exists()
    routed = invoke(
        repository,
        {
            **environment,
            "GIT_GLOB_PATHSPECS": "1",
            "GIT_ICASE_PATHSPECS": "1",
            "GIT_LITERAL_PATHSPECS": "1",
            "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
        },
    )
    assert routed.returncode == 0, routed.stderr
    assert json.loads(routed.stdout) == expected
    (repository / "components/api/payload.txt").write_text("dirty", encoding="utf-8")
    result = invoke(repository, environment)
    assert result.returncode != 0
    assert "dirty" in result.stderr
    assert not result.stdout


@pytest.mark.heavy
def test_descriptor_group_cannot_silently_build_a_default_dockerfile(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    descriptor_file = repository / ".keroack/images.json"
    descriptor = json.loads(descriptor_file.read_text(encoding="utf-8"))
    descriptor["images"] = {
        "combined": {"repository": "registry.invalid/combined", "build_paths": ["Dockerfile"]}
    }
    descriptor_file.write_text(json.dumps(descriptor), encoding="utf-8")
    recipe_file = repository / "docker-bake.json"
    recipe = json.loads(recipe_file.read_text(encoding="utf-8"))
    recipe["group"] = {"combined": {"targets": ["api", "worker"]}}
    recipe_file.write_text(json.dumps(recipe), encoding="utf-8")
    (repository / "Dockerfile").write_text("FROM scratch\n", encoding="utf-8")
    commit_all(repository, "group without a concrete image target")
    result = invoke(repository, environment, "build")
    assert result.returncode != 0
    assert "must name a concrete Bake target" in result.stderr
    assert not result.stdout
    assert not Path(environment["PIPELINE_DOCKER_LOG"]).exists()


@pytest.mark.heavy
def test_local_target_names_are_valid_and_case_distinct(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    descriptor_file = repository / ".keroack/images.json"
    descriptor = json.loads(descriptor_file.read_text(encoding="utf-8"))
    recipe_file = repository / "docker-bake.json"
    recipe = json.loads(recipe_file.read_text(encoding="utf-8"))
    for name in ("API", "_api"):
        descriptor["images"][name] = descriptor["images"]["api"]
        recipe["target"][name] = recipe["target"]["api"]
    descriptor_file.write_text(json.dumps(descriptor), encoding="utf-8")
    recipe_file.write_text(json.dumps(recipe), encoding="utf-8")
    commit_all(repository, "distinct Bake names")
    result = plan(repository, environment)
    names = [
        image["build_input"].split(":")[0].rsplit("/", 1)[1] for image in result["images"].values()
    ]
    assert len(set(names)) == 4
    assert all(
        name.startswith("target-") and name.removeprefix("target-").isalnum() for name in names
    )
    assert all(name == name.lower() for name in names)


@pytest.mark.heavy
def test_explicit_root_trust_covers_selected_nested_gitlinks(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    leaf = tmp_path / "leaf dependency"
    initialize_repository(leaf, {"leaf.txt": "committed leaf\n"})
    dependency = tmp_path / "parent dependency"
    initialize_repository(dependency, {"parent.txt": "committed parent\n"})
    git(dependency, "submodule", "add", "-q", leaf.as_posix(), "nested")
    commit_all(dependency, "pin nested dependency")
    git(repository, "submodule", "add", "-q", dependency.as_posix(), "components/api/vendor")
    git(repository, "submodule", "update", "--init", "--recursive")
    commit_all(repository, "pin selected dependency")
    expected = plan(repository, environment)
    real_git = shutil.which("git")
    assert real_git is not None
    make_executable(
        tmp_path / "fake tools/git",
        """#!/bin/bash
set -euo pipefail
if [[ "${*: -2}" == 'rev-parse --show-toplevel' ]]; then
  root="$("$PIPELINE_REAL_GIT" "$@")"
  printf '%s/.\\n' "$root"
else
  exec "$PIPELINE_REAL_GIT" "$@"
fi
""",
    )
    actual = plan(
        repository,
        {**environment, "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1", "PIPELINE_REAL_GIT": real_git},
    )
    assert actual == expected


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("field", "value"),
    [
        ("output", ["type=registry"]),
        ("secret", ["id=token"]),
        ("cache-to", ["type=registry"]),
        ("args", {"MUTABLE": "${AMBIENT}"}),
        ("context", "https://example.invalid/source.git"),
    ],
)
def test_unsupported_recipe_cannot_start_a_build(tmp_path: Path, field: str, value: object) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    recipe_file = repository / "docker-bake.json"
    recipe = json.loads(recipe_file.read_text(encoding="utf-8"))
    recipe["target"]["api"][field] = value
    recipe_file.write_text(json.dumps(recipe), encoding="utf-8")
    commit_all(repository, "unsupported recipe")
    result = invoke(repository, environment, "build")
    assert result.returncode != 0
    assert not result.stdout
    log = Path(environment["PIPELINE_DOCKER_LOG"])
    if log.exists():
        assert not any("--metadata-file" in row["args"] for row in calls(environment))


@pytest.mark.heavy
def test_default_source_date_epoch_is_zero_while_git_oid_tracks_build_paths(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    first_oid = git(repository, "log", "-1", "--format=%h").stdout.strip()
    (repository / "components/worker/payload.txt").write_text("worker, changed", encoding="utf-8")
    git(repository, "add", "-A")
    run(
        ["git", "commit", "-qm", "change the worker"],
        cwd=repository,
        env={
            **os.environ,
            "GIT_AUTHOR_DATE": "@2000000000 +0000",
            "GIT_COMMITTER_DATE": "@2000000000 +0000",
        },
    )
    second_oid = git(repository, "log", "-1", "--format=%h").stdout.strip()
    environment = docker_fixture(tmp_path)
    result = invoke(repository, environment, "build")
    assert result.returncode == 0, result.stderr
    built = {
        row["args"][-1]: row["recipe"]["target"][row["args"][-1]]["args"]
        for row in calls(environment)
        if "--metadata-file" in row["args"]
    }
    assert {name: args["SOURCE_DATE_EPOCH"] for name, args in built.items()} == {
        "api": "0",
        "worker": "0",
    }
    assert {name: args["PROJECT_GIT_OID"] for name, args in built.items()} == {
        "api": first_oid,
        "worker": second_oid,
    }


@pytest.mark.heavy
def test_each_missing_image_is_built_once(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    result = invoke(repository, environment, "build")
    assert result.returncode == 0, result.stderr
    builds = [row for row in calls(environment) if "--metadata-file" in row["args"]]
    assert [(row["args"][-1], "--no-cache" in row["args"]) for row in builds] == [
        ("api", False),
        ("worker", False),
    ]
    receipt = json.loads(result.stdout)
    for image in receipt["images"].values():
        assert (image["source"], image["published"]) == ("built", False)
        assert image["digest"] is image["reference"] is None

    (tmp_path / "one-solve").mkdir()
    strict_env = docker_fixture(tmp_path / "one-solve")
    strict_env["PIPELINE_REFUSE_SECOND_SOLVE"] = "true"
    strict_output = tmp_path / "strict-receipt.json"
    strict = invoke(repository, strict_env, "build", "--output", strict_output.as_posix())
    assert strict.returncode == 0, strict.stderr
    assert strict_output.is_file()


@pytest.mark.heavy
@pytest.mark.parametrize(
    "metadata_text",
    [
        "ABSENT",
        "",
        "{not-json",
        "[]",
        "{}",
        json.dumps({"other": {"containerimage.digest": "sha256:" + "a" * 64}}),
        json.dumps({"__TARGET__": {}}),
        json.dumps({"__TARGET__": {"containerimage.digest": None}}),
        json.dumps({"__TARGET__": {"containerimage.digest": 123}}),
        json.dumps({"__TARGET__": {"containerimage.digest": "sha256:" + "A" * 64}}),
        json.dumps({"__TARGET__": {"containerimage.digest": "sha512:" + "a" * 64}}),
        json.dumps({"__TARGET__": {"containerimage.digest": "sha256:" + "a" * 63}}),
        json.dumps({"__TARGET__": {"containerimage.digest": "sha256:" + "a" * 64 + "\n"}}),
    ],
    ids=[
        "absent-file",
        "empty-file",
        "malformed-json",
        "non-object-root",
        "empty-object",
        "missing-target",
        "missing-digest-key",
        "null-digest",
        "nonstring-digest",
        "uppercase-digest",
        "wrong-algorithm",
        "short-digest",
        "terminal-lf",
    ],
)
def test_invalid_metadata_digest_is_refused_without_emitting_receipt(
    tmp_path: Path, metadata_text: str
) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment["PIPELINE_METADATA_TEXT"] = metadata_text
    output = tmp_path / "receipt.json"
    result = invoke(repository, environment, "build", "--output", output.as_posix())
    assert result.returncode != 0
    assert "did not report a valid containerimage.digest" in result.stderr
    assert not result.stdout
    assert not output.exists()


@pytest.mark.heavy
def test_native_failure_does_not_emit_complete_receipt(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment["PIPELINE_FAIL_TARGET"] = "worker"
    output = tmp_path / "receipt.json"
    result = invoke(repository, environment, "build", "--output", output.as_posix())
    assert result.returncode == 53
    assert not result.stdout
    assert not output.exists()


@pytest.mark.heavy
def test_local_build_uses_separate_committed_contexts_and_local_outputs(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    (repository / "ambient.txt").write_text("not selected", encoding="utf-8")
    result = invoke(repository, environment, "build")
    assert result.returncode == 0, result.stderr
    receipt = json.loads(result.stdout)
    assert set(receipt["images"]) == {"api", "worker"}
    builds = [row for row in calls(environment) if "--metadata-file" in row["args"]]
    assert [(row["args"][-1], "--no-cache" in row["args"]) for row in builds] == [
        ("api", False),
        ("worker", False),
    ]
    for row in builds:
        name = row["args"][-1]
        target = row["recipe"]["target"][name]
        assert row["files"] == ["Dockerfile", "payload.txt"]
        assert row["payload"] == name
        assert target["platforms"] == ["linux/amd64"]
        assert target["tags"][0].startswith("keroack.invalid/")
        assert target["output"] == [{"type": "docker", "rewrite-timestamp": "true"}]
        assert target["args"]["SOURCE_DATE_EPOCH"] == "0"
        assert "cache-from" not in target
        assert "cache-to" not in target
        assert receipt["images"][name]["published"] is False
        assert receipt["images"][name]["reference"] is None
    assert not any(row["args"][0] in ("pull", "push") for row in calls(environment))


@pytest.mark.heavy
def test_partial_publication_never_emits_a_complete_receipt(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment["PIPELINE_FAIL_TARGET"] = "worker"
    output = tmp_path / "receipt.json"
    result = invoke(
        repository,
        environment,
        "build",
        "--policy",
        "registry",
        "--publish",
        "true",
        "--output",
        output.as_posix(),
    )
    assert result.returncode == 53
    assert not output.exists()
    assert any(row["args"][0] == "push" for row in calls(environment))


SCOPED_PARENT = "third_party/acme/sdk"
SCOPED_PACKAGES = {"api": "contracts/internal/python", "worker": "contracts/product/python"}
SCOPED_WORKFLOW = ".github/workflows/build-image.yaml"


def scoped_image_fixture(
    repository: Path, dependency: Path, *, hosted: bool = False
) -> tuple[str, dict[str, dict[str, str]]]:
    descriptor_path = repository / ".keroack/images.json"
    descriptor = json.loads(descriptor_path.read_text(encoding="utf-8"))
    initialize_repository(
        dependency,
        {
            **{f"{child}/.package": target for target, child in SCOPED_PACKAGES.items()},
            "excluded": "no",
        },
    )
    git(
        dependency,
        "update-index",
        "--add",
        "--cacheinfo",
        "160000," + "9" * 40 + ",excluded-nested",
    )
    git(
        dependency,
        "config",
        "-f",
        ".gitmodules",
        "submodule.excluded-nested.path",
        "excluded-nested",
    )
    git(
        dependency, "config", "-f", ".gitmodules", "submodule.excluded-nested.url", "./inaccessible"
    )
    git(dependency, "add", "--", ".gitmodules")
    git(dependency, "commit", "-qm", "record excluded nested checkout")
    first = git(dependency, "rev-parse", "HEAD").stdout.strip()
    git(
        repository, "submodule", "add", "-q", "--name", "acme/sdk", posix(dependency), SCOPED_PARENT
    )
    git(
        repository,
        "config",
        "-f",
        ".gitmodules",
        "submodule.acme/sdk.url",
        "https://github.com/acme/sdk.git",
    )
    witnesses = {
        target: {
            "path": child,
            "tree": git(dependency, "rev-parse", f"{first}:{child}").stdout.strip(),
        }
        for target, child in SCOPED_PACKAGES.items()
    }
    if hosted:
        descriptor["images"].pop("worker")
        declarations = {"api": list(witnesses.values())}
    else:
        declarations = {target: [witness] for target, witness in witnesses.items()}
    for target, directories in declarations.items():
        descriptor["images"][target]["build_paths"].append(
            {"gitlink": SCOPED_PARENT, "directories": directories}
        )
    descriptor_path.write_text(json.dumps(descriptor), encoding="utf-8")
    commit_all(repository, "declare scoped SDKs")
    return first, witnesses


@pytest.mark.heavy
def test_scoped_sibling_plan_history_export_and_reuse(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    dependency = tmp_path / "sibling"
    parent = SCOPED_PARENT
    selected = SCOPED_PACKAGES
    first, witnesses = scoped_image_fixture(repository, dependency)
    environment["PIPELINE_RECORD_SCOPE"] = "true"
    baseline = git(repository, "rev-parse", "HEAD").stdout.strip()

    initial = plan(repository, environment)["images"]
    for target, witness in witnesses.items():
        assert initial[target]["scoped_inputs"] == [
            {"gitlink": parent, "repository": "acme/sdk", "commit": first, **witness}
        ]
    assert initial["api"]["source_tree"] != initial["worker"]["source_tree"]

    result = invoke(repository, environment, "build")
    assert result.returncode == 0, result.stderr
    receipt = json.loads(result.stdout)["images"]
    for target in selected:
        assert receipt[target]["source"] == "built"
        assert receipt[target]["scoped_inputs"] == initial[target]["scoped_inputs"]

    assert {
        row["args"][-1]: row["scoped_files"]
        for row in calls(environment)
        if "--metadata-file" in row["args"]
    } == {target: {f"{parent}/{child}/.package": target} for target, child in selected.items()}

    detached = tmp_path / "detached"
    (repository / parent).rename(detached)
    assert plan(repository, environment)["images"] == initial
    environment["PIPELINE_CACHE_HIT"] = "true"
    result = invoke(repository, environment, "build")
    assert result.returncode != 0
    assert "uninitialized" in result.stderr
    assert not result.stdout
    detached.rename(repository / parent)
    result = invoke(repository, environment, "build")
    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout)["images"]["api"]["source"] == "reused"
    payload = repository / parent / selected["api"] / ".package"
    git(
        repository / parent,
        "update-index",
        "--assume-unchanged",
        "--",
        f"{selected['api']}/.package",
    )
    payload.write_text("changed", encoding="utf-8")
    result = invoke(repository, environment, "build")
    assert result.returncode != 0
    assert "clean checkout" in result.stderr
    payload.write_text("api", encoding="utf-8")

    (dependency / "excluded").write_text("changed", encoding="utf-8")
    second = commit_all(dependency, "advance sibling without changing public trees")
    git(repository / parent, "fetch", "--no-tags", posix(dependency), second)
    git(repository / parent, "checkout", "--quiet", second)
    git(repository, "add", "--", parent)
    run(
        ["git", "commit", "-qm", "advance only the gitlink"],
        cwd=repository,
        env={"GIT_COMMITTER_DATE": "1600000000 +0000"},
    )
    pin_update = git(repository, "rev-parse", "HEAD").stdout.strip()
    updated = plan(repository, environment)["images"]
    for target, image in updated.items():
        assert image["scoped_inputs"][0]["tree"] == witnesses[target]["tree"]
        assert image["source_tree"] != initial[target]["source_tree"]
        assert image["recipe"]["args"]["PROJECT_GIT_OID"] == pin_update[:7]
        assert image["recipe"]["args"]["PROJECT_GIT_OID"] != baseline[:7]
        assert image["recipe"]["args"]["SOURCE_DATE_EPOCH"] == "0"
    (repository / "README.md").write_text("unrelated successor", encoding="utf-8")
    commit_all(repository, "update unrelated document")
    later = plan(repository, environment)["images"]
    for target, image in later.items():
        assert image["recipe_sha256"] == updated[target]["recipe_sha256"]


@pytest.mark.heavy
def test_scoped_sibling_builds_under_different_owner_and_rejects_unregistered_gitdir(
    tmp_path: Path,
) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    dependency = tmp_path / "sibling"
    first, witnesses = scoped_image_fixture(repository, dependency)
    environment["PIPELINE_RECORD_SCOPE"] = "true"
    different_owner = {**environment, "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1"}

    built = invoke(repository, different_owner, "build")
    assert built.returncode == 0, built.stderr
    receipt = json.loads(built.stdout)["images"]
    for target, witness in witnesses.items():
        assert receipt[target]["source"] == "built"
        assert receipt[target]["scoped_inputs"] == [
            {"gitlink": SCOPED_PARENT, "repository": "acme/sdk", "commit": first, **witness}
        ]
    assert {
        row["args"][-1]: row["scoped_files"]
        for row in calls(different_owner)
        if "--metadata-file" in row["args"]
    } == {
        target: {f"{SCOPED_PARENT}/{child}/.package": target}
        for target, child in SCOPED_PACKAGES.items()
    }

    outside = tmp_path / "outside"
    initialize_repository(outside, {"README.md": "unregistered\n"})
    git_pointer = repository / SCOPED_PARENT / ".git"
    original_pointer = git_pointer.read_text(encoding="utf-8")
    git_pointer.write_text(f"gitdir: {posix(outside / '.git')}\n", encoding="utf-8")
    try:
        rejected = invoke(repository, different_owner, "build")
        assert rejected.returncode != 0
        assert "Expected the registered Git directory" in rejected.stderr, rejected.stderr
        assert "dubious ownership" not in rejected.stderr, rejected.stderr
        assert not rejected.stdout
    finally:
        git_pointer.write_text(original_pointer, encoding="utf-8")

    # Symlinking an ancestor under .git/modules/ outside the common Git directory must fail
    # before invocation-scoped safe.directory trust is granted, even if the relocated store
    # points core.worktree back to the sibling checkout.
    modules_ancestor = repository / ".git/modules/acme"
    relocated_ancestor = tmp_path / "outside-modules-acme"
    modules_ancestor.rename(relocated_ancestor)
    link_directory(modules_ancestor, relocated_ancestor)
    sdk_config = relocated_ancestor / "sdk/config"
    original_sdk_config = sdk_config.read_text(encoding="utf-8")
    git(
        repository,
        "config",
        "--file",
        posix(sdk_config),
        "core.worktree",
        posix(repository / SCOPED_PARENT),
    )
    try:
        symlinked = invoke(repository, different_owner, "build")
        assert symlinked.returncode != 0
        assert "Expected the registered Git directory" in symlinked.stderr, symlinked.stderr
        assert "dubious ownership" not in symlinked.stderr, symlinked.stderr
        assert not symlinked.stdout
    finally:
        sdk_config.write_text(original_sdk_config, encoding="utf-8")
        modules_ancestor.unlink()
        relocated_ancestor.rename(modules_ancestor)


@pytest.mark.heavy
def test_scoped_git_view_refuses_aliases_overlaps_and_patches(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    scoped_image_fixture(repository, tmp_path / "sibling")
    path = repository / ".keroack/images.json"
    original = path.read_text(encoding="utf-8")
    for mutation, message in (
        ("case", "Expected a registered GitHub gitlink"),
        ("ordinary", "Overlapping build paths"),
        ("children", "Overlapping child directories"),
    ):
        descriptor = json.loads(original)
        api = descriptor["images"]["api"]["build_paths"]
        scoped = api[-1]
        if mutation == "case":
            scoped["gitlink"] = SCOPED_PARENT.replace("acme", "Acme")
        elif mutation == "ordinary":
            api.insert(0, "third_party")
        else:
            directory = scoped["directories"][0]
            scoped["directories"].append({**directory, "path": directory["path"] + "/nested"})
        path.write_text(json.dumps(descriptor), encoding="utf-8")
        commit_all(repository, f"declare {mutation} input")
        result = invoke(repository, environment)
        assert result.returncode != 0
        assert message in result.stderr, result.stderr
        assert not result.stdout
    path.write_text(original, encoding="utf-8")
    (repository / (SCOPED_PARENT + ".patch")).write_text("retained patch", encoding="utf-8")
    commit_all(repository, "record a scoped patch")
    result = invoke(repository, environment)
    assert result.returncode != 0
    assert "has a committed patch" in result.stderr
    assert not result.stdout


@pytest.mark.heavy
@pytest.mark.parametrize("empty", [False, True], ids=["with-contents", "empty-tree"])
def test_scoped_committed_patch_directory_refuses(tmp_path: Path, empty: bool) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    scoped_image_fixture(repository, tmp_path / "sibling")
    if empty:
        # Git's index does not retain empty trees. Construct their native commit records.
        def tree_with(treeish: str, name: str, oid: str) -> str:
            existing = git(repository, "ls-tree", treeish).stdout.splitlines()
            records = [r for r in existing if r.split("\t", 1)[1] != name]
            records.append(f"040000 tree {oid}\t{name}")
            result = subprocess.run(
                ["git", "mktree"],
                cwd=repository,
                input="\n".join(records) + "\n",
                text=True,
                capture_output=True,
                check=True,
            )
            return result.stdout.strip()

        oid = git(repository, "hash-object", "-w", "-t", "tree", os.devnull).stdout.strip()
        parts = SCOPED_PARENT.split("/")
        parts[-1] += ".patch"
        for end in range(len(parts) - 1, -1, -1):
            treeish = f"HEAD:{'/'.join(parts[:end])}" if end else "HEAD"
            oid = tree_with(treeish, parts[end], oid)
        head = git(repository, "commit-tree", oid, "-p", "HEAD", "-m", "record an empty patch tree")
        git(repository, "update-ref", "HEAD", head.stdout.strip())
    else:
        patch = repository / (SCOPED_PARENT + ".patch")
        patch.mkdir()
        (patch / "fragment").write_text("invalid patch directory", encoding="utf-8")
        commit_all(repository, "record a directory in the scoped patch slot")
    result = invoke(repository, environment)
    assert result.returncode != 0
    assert "has an invalid patch entry" in result.stderr
    assert not result.stdout


@pytest.mark.heavy
def test_scoped_named_context_plans_with_the_sibling_absent(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    scoped_image_fixture(repository, tmp_path / "sibling")
    bake = repository / "docker-bake.json"
    recipe = json.loads(bake.read_text(encoding="utf-8"))
    selected = f"{SCOPED_PARENT}/{SCOPED_PACKAGES['api']}"
    recipe["target"]["api"]["contexts"] = {"sdk": selected}
    bake.write_text(json.dumps(recipe), encoding="utf-8")
    commit_all(repository, "name the selected SDK context")
    initialized = plan(repository, environment)["images"]["api"]
    git(repository, "submodule", "deinit", "-f", "--", SCOPED_PARENT)
    absent = plan(repository, environment)["images"]["api"]
    assert absent == initialized
    assert absent["recipe"]["contexts"] == {"sdk": selected}

    recipe["target"]["api"]["contexts"] = {"sdk": selected + "/unselected"}
    bake.write_text(json.dumps(recipe), encoding="utf-8")
    commit_all(repository, "name a directory without a selected witness")
    result = invoke(repository, environment)
    assert result.returncode != 0
    assert "Named context must be a local directory" in result.stderr


@pytest.mark.heavy
def test_scoped_act_initializes_parent_and_leaves_excluded_gitlink(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    dependency = tmp_path / "sibling"
    pin, _ = scoped_image_fixture(repository, dependency)
    git(repository, "submodule", "deinit", "-f", "--", SCOPED_PARENT)
    git(repository, "config", "submodule.acme/sdk.url", posix(dependency))
    action = REPOSITORY_ROOT / ".github/actions/images"
    result = bash(
        action / "prepare.sh",
        "--sync",
        cwd=repository,
        check=False,
        env={"ACT": "true", "GITHUB_ACTION_PATH": posix(action), "GIT_ALLOW_PROTOCOL": "file"},
    )
    assert result.returncode == 0, result.stderr
    sibling = repository / SCOPED_PARENT
    assert git(sibling, "rev-parse", "HEAD").stdout.strip() == pin
    assert not (sibling / "excluded-nested/.git").exists()
    assert any(
        line.startswith("-9999999") and line.endswith(" excluded-nested")
        for line in git(sibling, "submodule", "status").stdout.splitlines()
    )


@pytest.mark.heavy
@pytest.mark.skipif(
    os.name == "nt", reason="the hosted action store uses Linux read-only permissions"
)
def test_scoped_hosted_archive_binds_the_workflow_before_export(tmp_path: Path) -> None:
    root_manager: tempfile.TemporaryDirectory[str] | None = None
    if sys.platform == "linux" and os.geteuid() == 0:
        # Under act, pytest runs as UID 0 with tmp_path and TMPDIR inside a 1000:1000 0700 host
        # directory; dropping CAP_DAC_OVERRIDE makes that parent untraversable. Stage this test
        # in a root-owned directory directly beneath /tmp so only the 0555/0444 store denies writes.
        root_manager = tempfile.TemporaryDirectory(prefix="keroack-hosted-", dir="/tmp")
        root = Path(root_manager.name).resolve()
        root.chmod(0o755)
    else:
        root = tmp_path

    work = root / "runner" / "_work"
    store = work / "_actions"
    try:
        checkout = work / "consumer" / "consumer"
        checkout.parent.mkdir(parents=True)
        image_fixture(root).rename(checkout)
        dependency = root / "sibling"
        pin, witnesses = scoped_image_fixture(checkout, dependency, hosted=True)
        git(checkout, "submodule", "deinit", "-f", "--", SCOPED_PARENT)
        infra_pin = "b" * 40
        git(
            checkout,
            "update-index",
            "--add",
            "--cacheinfo",
            f"160000,{infra_pin},third_party/keroack/infra",
        )
        workflow_path = checkout / SCOPED_WORKFLOW
        workflow_path.parent.mkdir(parents=True)
        template = REPOSITORY_ROOT / "scaffold/templates/toolchain/images" / SCOPED_WORKFLOW
        name = f"acme/sdk/.github/actions/source@{pin}"
        step = f"      - name: Prepare sibling image source\n        uses: {name}\n"
        anchor = "      - name: Build the declared images\n"
        workflow = template.read_text(encoding="utf-8").replace("__INFRA_COMMIT__", infra_pin)
        workflow_path.write_text(workflow.replace(anchor, step + anchor), encoding="utf-8")
        bake = checkout / "docker-bake.json"
        recipe = json.loads(bake.read_text(encoding="utf-8"))
        recipe["target"]["api"]["contexts"] = {"sdk": f"{SCOPED_PARENT}/{SCOPED_PACKAGES['api']}"}
        bake.write_text(json.dumps(recipe), encoding="utf-8")
        git(checkout, "add", "--", SCOPED_WORKFLOW, "docker-bake.json")
        git(checkout, "commit", "-qm", "bind the exact admitted workflow")
        commit = git(checkout, "rev-parse", "HEAD").stdout.strip()

        infra = store / "keroack" / "infra" / infra_pin
        for tree in ("tools/internal/lib", "tools/internal/images", "tools/cmd/images"):
            shutil.copytree(REPOSITORY_ROOT / tree, infra / tree)
        workflow_template = infra / template.relative_to(REPOSITORY_ROOT)
        workflow_template.parent.mkdir(parents=True)
        shutil.copyfile(template, workflow_template)
        action = infra / ".github/actions/images"
        action.mkdir(parents=True)
        shutil.copyfile(
            REPOSITORY_ROOT / ".github/actions/images/prepare.sh", action / "prepare.sh"
        )
        shutil.copyfile(
            REPOSITORY_ROOT / ".github/actions/images/action.yaml", action / "action.yaml"
        )
        wrapper = (REPOSITORY_ROOT / ".github/actions/images/build.sh").read_text(encoding="utf-8")
        environment, exports, arguments = remote_fixture(root)
        (action / "build.sh").write_text(
            wrapper.replace(
                "buildx=/usr/local/lib/docker/cli-plugins/docker-buildx",
                "buildx=" + shlex.quote(arguments[-1]),
            ),
            encoding="utf-8",
        )
        sdk = store / "acme" / "sdk" / pin
        manifest = sdk / ".github/actions/source/action.yaml"
        manifest.parent.mkdir(parents=True)
        manifest.write_text("name: SDK\nruns:\n  using: composite\n  steps: []\n", encoding="utf-8")
        shutil.copytree(dependency / "contracts", sdk / "contracts")
        for path in [*store.rglob("*"), store]:
            path.chmod(0o555 if path.is_dir() else 0o444)
        temp = work / "_temp"
        temp.mkdir()
        environment.update(
            {
                "ACT": "",
                "ACTION_REF": infra_pin,
                "GITHUB_ACTION_PATH": posix(action),
                "GITHUB_ACTION_REPOSITORY": "keroack/infra",
                "GITHUB_EVENT_NAME": "push",
                "GITHUB_JOB": "build",
                "GITHUB_OUTPUT": posix(temp / "prepare"),
                "GITHUB_REPOSITORY": "acme/consumer",
                "GITHUB_REF": "refs/heads/main",
                "GITHUB_SHA": commit,
                "GITHUB_WORKFLOW_SHA": commit,
                "GITHUB_WORKFLOW_REF": f"acme/consumer/{SCOPED_WORKFLOW}@refs/heads/main",
                "GITHUB_WORKSPACE": posix(checkout),
                "RUNNER_TEMP": posix(temp),
            }
        )
        if root_manager is not None:
            scratch_tmp = root / "tmp"
            scratch_tmp.mkdir(mode=0o700)
            environment.update(
                {
                    "GIT_CONFIG_GLOBAL": os.devnull,
                    "TMPDIR": posix(scratch_tmp),
                    "TEMP": posix(scratch_tmp),
                    "TMP": posix(scratch_tmp),
                }
            )

        def hosted_bash(
            script: Path, *args: str | os.PathLike[str], cwd: Path, env: dict[str, str]
        ) -> CompletedProcess[str]:
            # act container lanes run as root with CAP_DAC_OVERRIDE, where chmod 0555/0444 does not
            # make Bash's `[[ ! -w ]]` (faccessat AT_EACCESS) refuse writes unless the cap is
            # dropped.
            if sys.platform == "linux" and os.geteuid() == 0:
                assert BASH is not None
                return run(
                    [
                        "setpriv",
                        "--inh-caps=-dac_override",
                        "--bounding-set=-dac_override",
                        "--",
                        BASH,
                        posix(script),
                        *args,
                    ],
                    cwd=cwd,
                    env=env,
                    check=False,
                )
            return bash(script, *args, cwd=cwd, env=env, check=False)

        prepared = hosted_bash(action / "prepare.sh", cwd=checkout, env=environment)
        assert prepared.returncode == 0, prepared.stderr
        outputs = dict(
            line.split("=", 1)
            for line in (temp / "prepare").read_text(encoding="utf-8").splitlines()
        )
        environment["KEROACK_IMAGE_ACTION_REF"] = outputs["action_ref"]

        def build(**overrides: str) -> CompletedProcess[str]:
            return hosted_bash(
                infra / "tools/cmd/images/build.sh",
                *image_arguments(checkout, "build", *arguments),
                cwd=checkout,
                env=environment | overrides,
            )

        result = build()
        assert result.returncode == 0, result.stderr
        receipt = json.loads(result.stdout)
        assert receipt["images"]["api"]["scoped_inputs"] == [
            {"gitlink": SCOPED_PARENT, "repository": "acme/sdk", "commit": pin, **witness}
            for witness in witnesses.values()
        ]
        (solve,) = [row for row in calls(environment) if "--metadata-file" in row["args"]]
        assert solve["named_context_directories"] == {"sdk": True}
        (exports / "api.oci.tar").unlink()

        workflow_run_result = build(GITHUB_EVENT_NAME="workflow_run")
        assert workflow_run_result.returncode == 0, workflow_run_result.stderr
        (exports / "api.oci.tar").unlink()

        solves = 2

        def refused(message: str, **overrides: str) -> None:
            result = build(**overrides)
            assert result.returncode != 0
            assert message in result.stderr, result.stderr
            assert not result.stdout
            assert list(exports.iterdir()) == []
            assert (
                len([row for row in calls(environment) if "--metadata-file" in row["args"]])
                == solves
            )

        refused("no admitted hosted action", GITHUB_EVENT_NAME="pull_request")
        refused("no admitted hosted action", GITHUB_WORKFLOW_SHA="f" * 40)
        refused("no admitted hosted action", KEROACK_IMAGE_ACTION_REF="f" * 40)
        refused("no admitted hosted action", GITHUB_ACTION_PATH=posix(root))
        checkout_parent = checkout / SCOPED_PARENT
        (checkout_parent / "stray").touch()
        refused("Invalid initialized scoped checkout")
        (checkout_parent / "stray").unlink()

        manifest.parent.chmod(0o755)
        manifest.rename(manifest.with_name("other.yaml"))
        manifest.parent.chmod(0o555)
        refused("Expected the pinned sibling action manifest")
        manifest.parent.chmod(0o755)
        manifest.with_name("other.yaml").rename(manifest)
        manifest.parent.chmod(0o555)

        package = sdk / SCOPED_PACKAGES["api"]
        package.chmod(0o755)
        refused("writable downloaded-action directory")
        package.chmod(0o555)
        member = package / ".package"
        member.chmod(0o555)
        refused("Staged Git tree witness differs")
        member.chmod(0o644)
        member.write_text("substituted bytes", encoding="utf-8")
        member.chmod(0o444)
        refused("Staged Git tree witness differs")
        member.chmod(0o644)
        member.write_text("api", encoding="utf-8")
        member.chmod(0o444)

        descriptor = checkout / ".keroack/images.json"
        committed = descriptor.read_bytes()
        conflicting = json.loads(committed)
        conflicting["images"]["wrong-target"] = conflicting["images"].pop("api")
        conflicting["images"]["extra"] = conflicting["images"]["wrong-target"]
        descriptor.write_text(json.dumps(conflicting), encoding="utf-8")
        adapter = environment | {"GITHUB_OUTPUT": posix(temp / "composite-prepare")}
        prepared = hosted_bash(action / "prepare.sh", cwd=checkout, env=adapter)
        assert prepared.returncode == 0, prepared.stderr
        outputs = dict(
            line.split("=", 1)
            for line in (temp / "composite-prepare").read_text(encoding="utf-8").splitlines()
        )
        adapter.update(
            {
                "CLIENT": outputs["client"],
                "COMMIT_OID": outputs["commit_oid"],
                "GIT_REF": outputs["git_ref"],
                "KEROACK_IMAGE_ACTION_REF": outputs["action_ref"],
                "LOCAL_REPOSITORY": outputs["repository"],
                "GITHUB_OUTPUT": posix(temp / "composite-build"),
                "BUILDKIT_HOST": arguments[3],
            }
        )
        dirty = hosted_bash(action / "build.sh", cwd=checkout, env=adapter)
        assert dirty.returncode != 0
        assert "Selected image configuration is dirty" in dirty.stderr, dirty.stderr
        assert not (temp / "composite-build").exists()
        (temp / "keroack-images").rmdir()

        # Deliver the original worktree bytes as the CLI starts. The adapter
        # has already selected its target and receipt contract at this point.
        (temp / "committed-descriptor").write_bytes(committed)
        restore = root / "restore-before-cli"
        restore.mkdir()
        make_executable(
            restore / "bash",
            """#!/bin/bash
if [[ "$1" == */tools/cmd/images/build.sh ]]; then
  cp -- "$COMMITTED_DESCRIPTOR" "$GITHUB_WORKSPACE/.keroack/images.json"
fi
exec "$REAL_BASH" "$@"
""",
        )
        assert BASH is not None
        built = hosted_bash(
            action / "build.sh",
            cwd=checkout,
            env=adapter
            | {
                "PATH": f"{restore}{os.pathsep}{adapter['PATH']}",
                "COMMITTED_DESCRIPTOR": posix(temp / "committed-descriptor"),
                "REAL_BASH": BASH,
                "KEROACK_VERIFY_REPRODUCIBILITY": "true",
            },
        )
        assert built.returncode == 0, built.stderr
        handoff = dict(
            line.split("=", 1)
            for line in (temp / "composite-build").read_text(encoding="utf-8").splitlines()
        )
        composite_receipt = json.loads(Path(handoff["receipt"]).read_bytes())
        assert (
            composite_receipt["images"]["api"]["scoped_inputs"]
            == receipt["images"]["api"]["scoped_inputs"]
        )
        assert Path(handoff["archive"]).name == "api.oci.tar"
        assert Path(handoff["archive"]).is_file()
        assert [
            "--no-cache" in row["args"]
            for row in calls(environment)
            if "--metadata-file" in row["args"]
        ] == [False, False, False, True]

        solves += 2
        workflow_path.write_text(workflow + step, encoding="utf-8")
        git(checkout, "add", "--", SCOPED_WORKFLOW)
        git(checkout, "commit", "-qm", "move the dependency step out of place")
        successor = git(checkout, "rev-parse", "HEAD").stdout.strip()
        refused(
            "differs from the exact pinned image workflow",
            GITHUB_SHA=successor,
            GITHUB_WORKFLOW_SHA=successor,
        )
    finally:
        if store.exists():
            for path in [store, *store.rglob("*")]:
                if path.is_dir():
                    path.chmod(0o755)
        if root_manager is not None:
            root_manager.cleanup()


@pytest.mark.heavy
def test_cache_hit_does_not_start_a_builder(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment["PIPELINE_CACHE_HIT"] = "true"
    result = invoke(repository, environment, "build")
    assert result.returncode == 0, result.stderr
    assert all(
        image["source"] == "reused" for image in json.loads(result.stdout)["images"].values()
    )
    assert all(
        row["args"][:2] not in (["buildx", "create"], ["buildx", "inspect"])
        for row in calls(environment)
    )
    assert not any("--metadata-file" in row["args"] for row in calls(environment))


@pytest.mark.heavy
def test_foreign_builder_is_rejected_before_start(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    environment["PIPELINE_FOREIGN_BUILDER"] = "true"
    result = invoke(repository, environment, "build", "--builder", "foreign")
    assert result.returncode != 0
    assert "pinned BuildKit image" in result.stderr
    assert not any("--bootstrap" in row["args"] for row in calls(environment))
    assert not result.stdout


@pytest.mark.heavy
def test_escaping_source_symlink_cannot_reach_builder(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    environment = docker_fixture(tmp_path)
    (repository / "components/api/escape").symlink_to(tmp_path)
    commit_all(repository, "escaping source link")
    result = invoke(repository, environment, "build")
    assert result.returncode != 0
    assert "symlink outside" in result.stderr
    assert not any("--bootstrap" in row["args"] for row in calls(environment))


STAGED_FAKE_BUILDX = r"""#!/usr/bin/env python3
import hashlib
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
log = Path(os.environ["PIPELINE_DOCKER_LOG"])
store_path = Path(os.environ["FAKE_STAGE_STORE"])
record = {"client": Path(sys.argv[0]).name, "args": args}


def finish(code=0):
    with log.open("a", encoding="utf-8") as handle:
        handle.write(json.dumps(record) + "\n")
    raise SystemExit(code)


def manifest_for(target_name, platforms, salt=""):
    if len(platforms) == 2:
        amd = "sha256:" + hashlib.sha256(f"{target_name}:amd64:{salt}".encode()).hexdigest()
        arm = "sha256:" + hashlib.sha256(f"{target_name}:arm64:{salt}".encode()).hexdigest()
        doc = {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": amd,
                    "size": 512,
                    "platform": {"os": "linux", "architecture": "amd64"},
                },
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": arm,
                    "size": 512,
                    "platform": {"os": "linux", "architecture": "arm64"},
                },
            ],
        }
    else:
        cfg = "sha256:" + hashlib.sha256(f"{target_name}:cfg:{salt}".encode()).hexdigest()
        layer = "sha256:" + hashlib.sha256(f"{target_name}:layer:{salt}".encode()).hexdigest()
        doc = {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "config": {
                "mediaType": "application/vnd.oci.image.config.v1+json",
                "digest": cfg,
                "size": 128,
            },
            "layers": [
                {
                    "mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
                    "digest": layer,
                    "size": 256,
                }
            ],
        }
    body = json.dumps(doc, sort_keys=True, separators=(",", ":"))
    return body, "sha256:" + hashlib.sha256(body.encode()).hexdigest()


if args == ["version"]:
    print("github.com/docker/buildx v0.38.1 fixture")
elif args[0] == "create":
    pass
elif args[0] == "inspect" and "--bootstrap" in args:
    print("Name:          keroack-remote\nDriver:        remote")
    print("BuildKit version: " + os.environ.get("FAKE_BUILDKIT_VERSION", "v0.34.2"))
elif args[0] == "bake":
    recipe = json.loads(Path(args[args.index("--file") + 1]).read_text(encoding="utf-8"))
    if "--print" in args:
        print(json.dumps(recipe))
    else:
        name = args[-1]
        target = recipe["target"][name]
        record["recipe"] = recipe
        record["ssl_cert_file"] = os.environ.get("SSL_CERT_FILE")
        record["docker_auth_config_present"] = "DOCKER_AUTH_CONFIG" in os.environ
        if "--progress=plain" in args:
            for entry in target.get("cache-from", []):
                print(
                    f"#4 importing cache manifest from {entry['ref']}\n#4 DONE 0.0s",
                    file=sys.stderr,
                )
        out = target["output"][0]
        body, digest = manifest_for(name, target["platforms"])
        if "--no-cache" in args:
            digest = os.environ.get("FAKE_REBUILD_DIGEST", digest)
        elif out.get("type") == "registry":
            store = json.loads(store_path.read_text(encoding="utf-8"))
            if os.environ.get("FAKE_STAGE_OMIT_PUSH") != name:
                pushed_body = body
                if os.environ.get("FAKE_STAGE_CORRUPT_PUSH") == name:
                    pushed_body, _ = manifest_for(name, target["platforms"], salt="tampered")
                store[out["name"]] = pushed_body
                store_path.write_text(json.dumps(store), encoding="utf-8")
        Path(args[args.index("--metadata-file") + 1]).write_text(
            json.dumps({name: {"containerimage.digest": digest}}), encoding="utf-8"
        )
else:
    finish(91)
finish()
"""

STAGED_FAKE_CURL = r"""#!/usr/bin/env python3
import hashlib
import json
import os
import re
import sys
from pathlib import Path

args = sys.argv[1:]
config = sys.stdin.read()
store = json.loads(Path(os.environ["FAKE_STAGE_STORE"]).read_text(encoding="utf-8"))
log_path = Path(os.environ["FAKE_CURL_LOG"])
records = json.loads(log_path.read_text(encoding="utf-8")) if log_path.exists() else []
url = args[-1]
match = re.match(r"^https?://([^/]+)/v2/(.+)/manifests/([^/]+)$", url)
assert match, f"unexpected url: {url}"
ref = f"{match.group(1)}/{match.group(2)}:{match.group(3)}"
records.append({"url": url, "ref": ref, "auth_present": "Authorization:" in config})
log_path.write_text(json.dumps(records), encoding="utf-8")
output_path = Path(args[args.index("--output") + 1])
header_path = Path(args[args.index("--dump-header") + 1])
if ref in store:
    body = store[ref]
    digest = "sha256:" + hashlib.sha256(body.encode()).hexdigest()
    output_path.write_bytes(body.encode())
    header_path.write_bytes(f"HTTP/1.1 200 OK\r\nDocker-Content-Digest: {digest}\r\n".encode())
    print("200", end="")
else:
    body = json.dumps({"errors": [{"code": "NOT_FOUND"}]})
    output_path.write_bytes(body.encode())
    header_path.write_bytes(b"HTTP/1.1 404 Not Found\r\n")
    print("404", end="")
"""


def staged_remote_fixture(
    tmp_path: Path, *, authority: str = "registry.example.invalid:18443"
) -> tuple[dict[str, str], Path, Path, list[str]]:
    tools = tmp_path / "staged-tools"
    tools.mkdir()
    buildx = tools / "buildx"
    make_executable(buildx, STAGED_FAKE_BUILDX)
    make_executable(tools / "curl", STAGED_FAKE_CURL)
    store = tmp_path / "stage-store.json"
    store.write_text("{}", encoding="utf-8")
    curl_log = tmp_path / "stage-curl.json"
    docker_config = tmp_path / "stage-docker-config"
    docker_config.mkdir(mode=0o700)
    token = base64.b64encode(b"stage-robot:fake-canary-secret").decode()
    (docker_config / "config.json").write_text(
        json.dumps({"auths": {authority: {"auth": token}}}), encoding="utf-8"
    )
    ca = tmp_path / "harbor-ca.crt"
    ca.write_text("-----BEGIN CERTIFICATE-----\n", encoding="utf-8")
    env = {
        "PATH": f"{tools}{os.pathsep}{os.environ['PATH']}",
        "PIPELINE_DOCKER_LOG": str(tmp_path / "staged-buildx.jsonl"),
        "FAKE_STAGE_STORE": str(store),
        "FAKE_CURL_LOG": str(curl_log),
        "DOCKER_CONFIG": str(docker_config),
        "KEROACK_LAYER_CACHE_CA": str(ca),
    }
    args = [
        "--container-client",
        "remote",
        "--buildkit-host",
        "tcp://127.0.0.1:1234",
        "--buildx-binary",
        f"{bash_pwd(tools)}/buildx",
    ]
    return env, store, curl_log, args


@pytest.mark.heavy
def test_layer_cache_resolve_body_out_writes_verified_body_only_on_200(tmp_path: Path) -> None:
    assert BASH is not None
    env, store, _, _ = staged_remote_fixture(tmp_path)
    manifest = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "config": {
                "mediaType": "application/vnd.oci.image.config.v1+json",
                "digest": "sha256:" + "1" * 64,
                "size": 10,
            },
            "layers": [
                {
                    "mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
                    "digest": "sha256:" + "2" * 64,
                    "size": 20,
                }
            ],
        },
        sort_keys=True,
        separators=(",", ":"),
    )
    ref = "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo/api:build-v2-" + (
        "a" * 64
    )
    cold_out = tmp_path / "cold-body.json"
    cold = run(
        [
            BASH,
            posix(REPOSITORY_ROOT / "tools/internal/images/layer-cache.sh"),
            "resolve",
            "--body-out",
            posix(cold_out),
            ref,
        ],
        cwd=tmp_path,
        env={**os.environ, **env},
        check=False,
    )
    assert cold.returncode == 0, cold.stderr
    assert json.loads(cold.stdout)["status"] == "cold"
    assert not cold_out.exists()

    store.write_text(json.dumps({ref: manifest}), encoding="utf-8")
    hit_out = tmp_path / "hit-body.json"
    hit = run(
        [
            BASH,
            posix(REPOSITORY_ROOT / "tools/internal/images/layer-cache.sh"),
            "resolve",
            "--body-out",
            posix(hit_out),
            ref,
        ],
        cwd=tmp_path,
        env={**os.environ, **env},
        check=False,
    )
    assert hit.returncode == 0, hit.stderr
    parsed = json.loads(hit.stdout)
    assert parsed["status"] == "resolved"
    assert parsed["digest"] == "sha256:" + hashlib.sha256(manifest.encode()).hexdigest()
    assert hit_out.read_text(encoding="utf-8") == manifest


@pytest.mark.heavy
@pytest.mark.parametrize("dual", [False, True], ids=["single", "dual"])
def test_remote_staged_build_cold_push_then_content_addressed_reuse_skips_buildx(
    tmp_path: Path, dual: bool
) -> None:
    repository = image_fixture(tmp_path)
    if dual:
        desc_path = repository / ".keroack/images.json"
        desc = json.loads(desc_path.read_text(encoding="utf-8"))
        desc["images"]["api"]["platforms"] = ["linux/amd64", "linux/arm64"]
        desc_path.write_text(json.dumps(desc), encoding="utf-8")
        commit_all(repository, "declare dual api")
    env, _, curl_log, base_args = staged_remote_fixture(tmp_path)
    stage_prefix = "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo"
    cache_prefix = "registry.example.invalid:18443/jaaas-build-cache/keroack/demo"

    # Changing --stage-prefix must NOT change recipe_sha256.
    p1 = invoke(repository, env, "plan", *base_args, "--stage-prefix", stage_prefix)
    p2 = invoke(
        repository,
        env,
        "plan",
        *base_args,
        "--stage-prefix",
        "registry.example.invalid:18443/other-stage/keroack/demo",
    )
    assert p1.returncode == 0, p1.stderr
    assert p2.returncode == 0, p2.stderr
    plan1, plan2 = json.loads(p1.stdout), json.loads(p2.stdout)
    for name in ("api", "worker"):
        assert plan1["images"][name]["recipe_sha256"] == plan2["images"][name]["recipe_sha256"]
        assert plan1["images"][name]["recipe"]["output"] == [
            {"type": "registry", "oci-mediatypes": "true", "rewrite-timestamp": "true"}
        ]
    Path(env["PIPELINE_DOCKER_LOG"]).unlink(missing_ok=True)

    # First run: cold miss on both targets -> builds, pushes, and verifies pushed manifests.
    first = invoke(
        repository,
        env,
        "build",
        *base_args,
        "--stage-prefix",
        stage_prefix,
        "--layer-cache",
        cache_prefix,
    )
    assert first.returncode == 0, first.stderr
    receipt1 = json.loads(first.stdout)
    assert receipt1["export"]["buildkit"] == "v0.34.2"
    assert "archives" not in receipt1["export"]
    assert set(receipt1["export"]["staged"]) == {"api", "worker"}
    solves1 = [row for row in calls(env) if "--metadata-file" in row["args"]]
    assert [row["args"][-1] for row in solves1] == ["api", "worker"]
    for row in solves1:
        name = row["args"][-1]
        recipe_sha = receipt1["images"][name]["recipe_sha256"]
        expected_ref = f"{stage_prefix}/{name}:build-v2-{recipe_sha}"
        target_spec = row["recipe"]["target"][name]
        assert "tags" not in target_spec
        assert target_spec["output"] == [
            {
                "type": "registry",
                "oci-mediatypes": "true",
                "rewrite-timestamp": "true",
                "name": expected_ref,
            }
        ]
        assert not any(arg == "--allow" for arg in row["args"])
        assert receipt1["images"][name]["source"] == "built"
        assert receipt1["images"][name]["layer_cache"]["import_completed"] is False
        staged_entry = receipt1["export"]["staged"][name]
        assert staged_entry["ref"] == expected_ref
        assert staged_entry["digest"].startswith("sha256:")
        if dual and name == "api":
            assert set(staged_entry["children"]) == {"linux/amd64", "linux/arm64"}
        else:
            assert "children" not in staged_entry

    # Second run: both targets hit build-v2-<recipe_sha256> -> reused, zero buildx solves/creates,
    # zero layer-cache probes, export.buildkit is null!
    Path(env["PIPELINE_DOCKER_LOG"]).unlink()
    curl_log.unlink()
    second = invoke(
        repository,
        env,
        "build",
        *base_args,
        "--stage-prefix",
        stage_prefix,
        "--layer-cache",
        cache_prefix,
    )
    assert second.returncode == 0, second.stderr
    receipt2 = json.loads(second.stdout)
    assert receipt2["export"]["buildkit"] is None
    assert receipt2["export"]["staged"] == receipt1["export"]["staged"]
    for name in ("api", "worker"):
        assert receipt2["images"][name]["source"] == "reused"
        assert receipt2["images"][name]["layer_cache"]["import_digest"] is None
        assert receipt2["images"][name]["layer_cache"]["import_completed"] is None
    second_calls = calls(env)
    assert not any("--metadata-file" in row["args"] for row in second_calls)
    assert not any(row["args"][:1] in (["create"], ["inspect"]) for row in second_calls)
    probed_refs = [row["ref"] for row in json.loads(curl_log.read_text(encoding="utf-8"))]
    assert len(probed_refs) == 2
    assert all(":build-v2-" in r for r in probed_refs)

    # Third run: modify only worker -> api reused, worker rebuilt!
    (repository / "components/worker/payload.txt").write_text("worker v2\n", encoding="utf-8")
    commit_all(repository, "update worker only")
    Path(env["PIPELINE_DOCKER_LOG"]).unlink()
    third = invoke(
        repository,
        env,
        "build",
        *base_args,
        "--stage-prefix",
        stage_prefix,
        "--layer-cache",
        cache_prefix,
    )
    assert third.returncode == 0, third.stderr
    receipt3 = json.loads(third.stdout)
    assert receipt3["export"]["buildkit"] == "v0.34.2"
    assert receipt3["images"]["api"]["source"] == "reused"
    assert receipt3["images"]["worker"]["source"] == "built"
    solves3 = [row for row in calls(env) if "--metadata-file" in row["args"]]
    assert [row["args"][-1] for row in solves3] == ["worker"]


@pytest.mark.heavy
def test_remote_staged_verify_reproducibility_and_refusals(tmp_path: Path) -> None:
    repository = image_fixture(tmp_path)
    env, store, _, base_args = staged_remote_fixture(tmp_path)
    stage_prefix = "registry.example.invalid:18443/jaaas-build-cache/stage/keroack/demo"

    # --verify-reproducibility passes when rebuild matches containerimage.digest.
    ok = invoke(
        repository,
        env,
        "build",
        *base_args,
        "--target",
        "api",
        "--stage-prefix",
        stage_prefix,
        "--verify-reproducibility",
    )
    assert ok.returncode == 0, ok.stderr
    solves = [row for row in calls(env) if "--metadata-file" in row["args"]]
    assert len(solves) == 2
    rebuild_target = solves[1]["recipe"]["target"]["api"]
    assert "--no-cache" in solves[1]["args"]
    assert "tags" not in rebuild_target
    assert rebuild_target["output"] == [
        {"type": "image", "push": "false", "oci-mediatypes": "true", "rewrite-timestamp": "true"}
    ]

    # Non-reproducible rebuild fails loudly.
    bad_repro = invoke(
        repository,
        {**env, "FAKE_REBUILD_DIGEST": "sha256:" + "0" * 64},
        "build",
        *base_args,
        "--target",
        "api",
        "--stage-prefix",
        stage_prefix,
        "--verify-reproducibility",
    )
    assert bad_repro.returncode != 0
    assert "not reproducible" in bad_repro.stderr

    # Post-push digest mismatch is refused.
    store.write_text("{}", encoding="utf-8")
    corrupt = invoke(
        repository,
        {**env, "FAKE_STAGE_CORRUPT_PUSH": "api"},
        "build",
        *base_args,
        "--target",
        "api",
        "--stage-prefix",
        stage_prefix,
    )
    assert corrupt.returncode != 0
    assert "does not match Buildx digest" in corrupt.stderr

    # Mutual exclusion with --export-directory.
    exports = tmp_path / "exports"
    exports.mkdir()
    both = invoke(
        repository,
        env,
        "build",
        *base_args,
        "--export-directory",
        bash_pwd(exports),
        "--stage-prefix",
        stage_prefix,
    )
    assert both.returncode != 0
    assert "mutually exclusive" in both.stderr

    # Must be disjoint from --layer-cache.
    collide = invoke(
        repository,
        env,
        "plan",
        *base_args,
        "--layer-cache",
        stage_prefix,
        "--stage-prefix",
        stage_prefix,
    )
    assert collide.returncode != 0
    assert "disjoint from --layer-cache" in collide.stderr

    # Requires refs/heads/main.
    branch = invoke(
        repository,
        env,
        "plan",
        *base_args,
        "--stage-prefix",
        stage_prefix,
        "--git-ref",
        "refs/heads/feature",
    )
    assert branch.returncode != 0
    assert "refs/heads/main" in branch.stderr
