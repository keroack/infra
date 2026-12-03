import json
import sys
from collections.abc import Mapping
from pathlib import Path
from typing import Any

import pytest

from conftest import REPOSITORY_ROOT, bash, commit_all, git, initialize_repository, make_executable

PREPARE_SCRIPT = REPOSITORY_ROOT / ".github/actions/images/prepare.sh"
BUILD_CLI = REPOSITORY_ROOT / "tools/cmd/images/build.sh"
TOOLCHAIN = json.loads(
    (REPOSITORY_ROOT / "tools/internal/images/toolchain.json").read_text(encoding="utf-8")
)

NEUTRAL_PREPARE_ENV: dict[str, str] = {
    "ACT": "",
    "ACTION_REF": "",
    "GITHUB_BEFORE_SHA": "",
    "GITHUB_EVENT_NAME": "",
    "GITHUB_HEAD_REF": "",
    "GITHUB_OUTPUT": "",
    "GITHUB_REF": "refs/heads/main",
    "GITHUB_STEP_SUMMARY": "",
    "KEROACK_LOCAL_IMAGE_REPOSITORY": "",
    "TARGETS": "",
}


def multi_image_repo(root: Path, *, dual: bool = False) -> str:
    images: dict[str, Any] = {
        "api": {
            "repository": "registry.example.invalid:18443/app/api",
            "build_paths": ["services/api", "version.txt"],
        },
        "worker": {
            "repository": "registry.example.invalid:18443/app/worker",
            "build_paths": ["services/worker", "version.txt"],
        },
    }
    if dual:
        images["api"]["platforms"] = ["linux/amd64", "linux/arm64"]
        images["worker"]["platforms"] = ["linux/amd64", "linux/arm64"]
    files = {
        ".keroack/images.json": json.dumps(
            {"schema": 1, "bake_file": "docker-bake.json", "images": images}, indent=2
        )
        + "\n",
        "docker-bake.json": json.dumps(
            {
                "target": {
                    "api": {"context": ".", "dockerfile": "services/api/Dockerfile"},
                    "worker": {"context": ".", "dockerfile": "services/worker/Dockerfile"},
                }
            },
            indent=2,
        )
        + "\n",
        "services/api/Dockerfile": "FROM scratch\n",
        "services/worker/Dockerfile": "FROM scratch\n",
        "version.txt": "v0.1.0\n",
        "docs/readme.md": "hello\n",
    }
    return initialize_repository(root, files)


def run_prepare(repo: Path, tmp_path: Path, env: Mapping[str, str]) -> tuple[Any, dict[str, str]]:
    output = tmp_path / "output"
    output.write_text("", encoding="utf-8")
    summary = tmp_path / "summary"
    summary.write_text("", encoding="utf-8")
    merged = {
        **NEUTRAL_PREPARE_ENV,
        "GITHUB_ACTION_PATH": str(PREPARE_SCRIPT.parent),
        "GITHUB_OUTPUT": str(output),
        "GITHUB_STEP_SUMMARY": str(summary),
        **env,
    }
    result = bash(PREPARE_SCRIPT, cwd=repo, env=merged)
    parsed: dict[str, str] = {}
    for line in output.read_text(encoding="utf-8").splitlines():
        if "=" in line:
            k, v = line.split("=", 1)
            parsed[k] = v
    return result, parsed


def make_fake_buildx(directory: Path, log: Path, *, dual: bool = False) -> Path:
    binary = directory / "fake-buildx"
    buildx_version = TOOLCHAIN["buildx"]
    make_executable(
        binary,
        f"""#!{sys.executable}
import hashlib, json, pathlib, sys, tarfile
argv = sys.argv[1:]
log = pathlib.Path({str(log)!r})
record = {{"argv": argv}}
if argv[:1] == ["version"]:
    print("github.com/docker/buildx v{buildx_version} 0000000")
    sys.exit(0)
if argv[:1] == ["inspect"]:
    print("Name: keroack-remote")
    print("BuildKit version: v0.29.0")
    sys.exit(0)
if argv[:1] == ["bake"] and "--print" in argv:
    file_path = argv[argv.index("--file") + 1]
    print(pathlib.Path(file_path).read_text(encoding="utf-8"))
    sys.exit(0)
if argv[:1] == ["bake"] and "--metadata-file" in argv:
    file_path = argv[argv.index("--file") + 1]
    meta_path = argv[argv.index("--metadata-file") + 1]
    target = argv[-1]
    recipe = json.loads(pathlib.Path(file_path).read_text(encoding="utf-8"))
    record["recipe"] = recipe
    dest = recipe["target"][target]["output"][0]["dest"]
    cfg_bytes = json.dumps({{"architecture": "amd64", "os": "linux"}}).encode()
    cfg_digest = "sha256:" + hashlib.sha256(cfg_bytes).hexdigest()
    layer_bytes = b"layer"
    layer_digest = "sha256:" + hashlib.sha256(layer_bytes).hexdigest()
    manifest = {{
        "schemaVersion": 2,
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "config": {{
            "mediaType": "application/vnd.oci.image.config.v1+json",
            "digest": cfg_digest,
            "size": len(cfg_bytes),
        }},
        "layers": [
            {{
                "mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
                "digest": layer_digest,
                "size": len(layer_bytes),
            }}
        ],
    }}
    manifest_bytes = json.dumps(manifest).encode()
    manifest_digest = "sha256:" + hashlib.sha256(manifest_bytes).hexdigest()
    if {dual!r}:
        arm_cfg = json.dumps({{"architecture": "arm64", "os": "linux"}}).encode()
        arm_cfg_digest = "sha256:" + hashlib.sha256(arm_cfg).hexdigest()
        arm_manifest = {{
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "config": {{
                "mediaType": "application/vnd.oci.image.config.v1+json",
                "digest": arm_cfg_digest,
                "size": len(arm_cfg),
            }},
            "layers": [
                {{
                    "mediaType": "application/vnd.oci.image.layer.v1.tar+zstd",
                    "digest": layer_digest,
                    "size": len(layer_bytes),
                }}
            ],
        }}
        arm_bytes = json.dumps(arm_manifest).encode()
        arm_digest = "sha256:" + hashlib.sha256(arm_bytes).hexdigest()
        index_obj = {{
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [
                {{
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": manifest_digest,
                    "size": len(manifest_bytes),
                    "platform": {{"os": "linux", "architecture": "amd64"}},
                }},
                {{
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": arm_digest,
                    "size": len(arm_bytes),
                    "platform": {{"os": "linux", "architecture": "arm64"}},
                }},
            ],
        }}
        root_bytes = json.dumps(index_obj).encode()
        root_digest = "sha256:" + hashlib.sha256(root_bytes).hexdigest()
        top_index = {{
            "schemaVersion": 2,
            "manifests": [
                {{
                    "mediaType": "application/vnd.oci.image.index.v1+json",
                    "digest": root_digest,
                    "size": len(root_bytes),
                }}
            ],
        }}
        blobs = {{
            cfg_digest: cfg_bytes,
            arm_cfg_digest: arm_cfg,
            layer_digest: layer_bytes,
            manifest_digest: manifest_bytes,
            arm_digest: arm_bytes,
            root_digest: root_bytes,
        }}
    else:
        root_digest = manifest_digest
        top_index = {{
            "schemaVersion": 2,
            "manifests": [
                {{
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": root_digest,
                    "size": len(manifest_bytes),
                }}
            ],
        }}
        blobs = {{
            cfg_digest: cfg_bytes,
            layer_digest: layer_bytes,
            manifest_digest: manifest_bytes,
        }}
    with tarfile.open(dest, "w") as tar:
        import io
        def add(name: str, data: bytes) -> None:
            info = tarfile.TarInfo(name=name)
            info.size = len(data)
            info.mode = 0o644
            tar.addfile(info, io.BytesIO(data))
        add("oci-layout", b'{{"imageLayoutVersion":"1.0.0"}}')
        add("index.json", json.dumps(top_index).encode())
        for d, b in blobs.items():
            add("blobs/sha256/" + d.split(":", 1)[1], b)
    meta = {{target: {{"containerimage.digest": root_digest}}}}
    pathlib.Path(meta_path).write_text(json.dumps(meta), encoding="utf-8")
with log.open("a", encoding="utf-8") as handle:
    handle.write(json.dumps(record) + "\\n")
""",
    )
    return binary


@pytest.mark.heavy
def test_prepare_skips_main_push_when_zero_paths_changed_and_builds_whole_set(
    tmp_path: Path,
) -> None:
    repo = tmp_path / "repo"
    before = multi_image_repo(repo)

    # Docs-only change: 0 targets' build_paths touched -> changed=false, targets="".
    (repo / "docs/readme.md").write_text("changed docs only\n", encoding="utf-8")
    commit_all(repo, "docs only")
    _, out = run_prepare(repo, tmp_path, {"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before})
    assert out["present"] == "true"
    assert out["changed"] == "false"
    assert out["targets"] == ""

    # One target changed -> build whole declared set so deliver.sh gets an atomic set!
    (repo / "services/api/Dockerfile").write_text("FROM scratch\nLABEL v=2\n", encoding="utf-8")
    commit_all(repo, "touch api")
    _, out = run_prepare(repo, tmp_path, {"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before})
    assert out["present"] == "true"
    assert out["changed"] == "true"
    assert out["targets"] == "api worker"

    # workflow_dispatch never skips even if docs-only commit is HEAD.
    (repo / "docs/readme.md").write_text("more docs\n", encoding="utf-8")
    commit_all(repo, "more docs")
    _, out = run_prepare(
        repo, tmp_path, {"GITHUB_EVENT_NAME": "workflow_dispatch", "GITHUB_BEFORE_SHA": before}
    )
    assert out["present"] == "true"
    assert out["changed"] == "true"
    assert out["targets"] == "api worker"


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("dual", "extra_env", "expected_jobs"),
    [
        (False, {"KEROACK_CARGO_BUILD_JOBS": "2"}, "2"),
        (True, {"KEROACK_CARGO_BUILD_JOBS": "2"}, "1"),
        (True, {"KEROACK_CARGO_BUILD_JOBS": "2", "KEROACK_CARGO_BUILD_JOBS_DUAL": "3"}, "3"),
        (False, {}, None),
    ],
)
def test_build_cli_wires_cargo_build_jobs_and_mtls_remote_buildkit(
    tmp_path: Path, dual: bool, extra_env: dict[str, str], expected_jobs: str | None
) -> None:
    repo = tmp_path / "repo"
    multi_image_repo(repo, dual=dual)
    log = tmp_path / "buildx.jsonl"
    fake_buildx = make_fake_buildx(tmp_path, log, dual=dual)
    exports = tmp_path / "exports"
    exports.mkdir()
    tls_dir = tmp_path / "tls"
    tls_dir.mkdir()
    for name in ("ca.crt", "tls.crt", "tls.key"):
        (tls_dir / name).write_text("dummy\n", encoding="utf-8")

    result = bash(
        BUILD_CLI,
        "build",
        "--repository-root",
        str(repo),
        "--git-ref",
        "refs/heads/main",
        "--target",
        "api",
        "--container-client",
        "remote",
        "--buildkit-host",
        "tcp://buildkit.example.invalid:1234",
        "--export-directory",
        str(exports),
        "--buildx-binary",
        str(fake_buildx),
        cwd=repo,
        env={"KEROACK_BUILDKIT_TLS_DIR": str(tls_dir), **extra_env},
    )
    assert result.returncode == 0, result.stderr
    calls = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines() if line]
    create_call = next(c for c in calls if c["argv"][:1] == ["create"])
    assert f"cacert={tls_dir / 'ca.crt'}" in create_call["argv"]
    assert f"cert={tls_dir / 'tls.crt'}" in create_call["argv"]
    assert f"key={tls_dir / 'tls.key'}" in create_call["argv"]
    bake_call = next(c for c in calls if "recipe" in c)
    args = bake_call["recipe"]["target"]["api"]["args"]
    if expected_jobs is None:
        assert "CARGO_BUILD_JOBS" not in args
    else:
        assert args["CARGO_BUILD_JOBS"] == expected_jobs


@pytest.mark.heavy
def test_prepare_handles_blobless_clone_rename_out_of_build_paths_and_non_ascii(
    tmp_path: Path,
) -> None:
    origin = tmp_path / "origin.git"
    git(tmp_path, "init", "--bare", "-b", "main", str(origin))
    git(origin, "config", "uploadpack.allowFilter", "true")
    seed = tmp_path / "seed"
    multi_image_repo(seed)
    (seed / "services/api/moved.txt").write_text("payload\n" * 20, encoding="utf-8")
    before_rename = commit_all(seed, "add file inside api build_paths")
    git(seed, "mv", "services/api/moved.txt", "docs/moved.txt")
    # Change the moved blob OID so rename detection needs the deleted blob from origin.
    (seed / "docs/moved.txt").write_text("payload\n" * 20 + "edited\n", encoding="utf-8")
    commit_all(seed, "move file out of api build_paths into docs")
    git(seed, "remote", "add", "origin", origin.as_uri())
    git(seed, "push", "-q", "origin", "main")

    clone = tmp_path / "clone"
    git(tmp_path, "clone", "-q", "--filter=blob:none", origin.as_uri(), str(clone))
    git(clone, "remote", "set-url", "origin", (tmp_path / "missing.git").as_uri())
    # Confirm the fixture actually reproduces the promisor crash without --no-renames.
    assert git(clone, "diff", "--name-only", f"{before_rename}..HEAD", check=False).returncode != 0

    # Without --no-renames, git diff crashes on promisor fetch or drops the old path.
    _, out = run_prepare(
        clone, tmp_path, {"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before_rename}
    )
    assert out["present"] == "true"
    assert out["changed"] == "true"
    assert out["targets"] == "api worker"

    # Non-ASCII filename under services/api must still trigger changed=true.
    before_unicode = git(seed, "rev-parse", "HEAD").stdout.strip()
    (seed / "services/api/café.txt").write_text("hi\n", encoding="utf-8")
    commit_all(seed, "non-ascii file in api")
    _, out_u = run_prepare(
        seed, tmp_path, {"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before_unicode}
    )
    assert out_u["changed"] == "true"


@pytest.mark.heavy
def test_build_cli_resolves_relative_buildkit_tls_dir_before_cd(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    multi_image_repo(repo)
    caller_cwd = tmp_path / "caller"
    rel_tls = caller_cwd / "rel-tls"
    rel_tls.mkdir(parents=True)
    for name in ("ca.crt", "tls.crt", "tls.key"):
        (rel_tls / name).write_text("dummy\n", encoding="utf-8")
    log = tmp_path / "buildx.jsonl"
    fake_buildx = make_fake_buildx(tmp_path, log)
    exports = tmp_path / "exports"
    exports.mkdir()

    result = bash(
        BUILD_CLI,
        "build",
        "--repository-root",
        str(repo),
        "--git-ref",
        "refs/heads/main",
        "--target",
        "api",
        "--container-client",
        "remote",
        "--buildkit-host",
        "tcp://buildkit.example.invalid:1234",
        "--export-directory",
        str(exports),
        "--buildx-binary",
        str(fake_buildx),
        cwd=caller_cwd,
        env={"KEROACK_BUILDKIT_TLS_DIR": "rel-tls"},
    )
    assert result.returncode == 0, result.stderr
    calls = [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines() if line]
    create_call = next(c for c in calls if c["argv"][:1] == ["create"])
    assert f"cacert={rel_tls / 'ca.crt'}" in create_call["argv"]
    assert f"cert={rel_tls / 'tls.crt'}" in create_call["argv"]
    assert f"key={rel_tls / 'tls.key'}" in create_call["argv"]


@pytest.mark.heavy
def test_images_action_trusts_different_owner_checkout(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    before = multi_image_repo(repo)
    (repo / "services/api/app.txt").write_text("v2\n", encoding="utf-8")
    head = commit_all(repo, "edit api under different-owner checkout")

    sync = bash(
        PREPARE_SCRIPT,
        "--sync",
        cwd=repo,
        env={
            **NEUTRAL_PREPARE_ENV,
            "GITHUB_ACTION_PATH": str(PREPARE_SCRIPT.parent),
            "GITHUB_EVENT_NAME": "push",
            "GITHUB_BEFORE_SHA": before,
            "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
        },
        check=False,
    )
    assert sync.returncode == 0, sync.stderr

    _, out = run_prepare(
        repo,
        tmp_path,
        {
            "GITHUB_EVENT_NAME": "push",
            "GITHUB_BEFORE_SHA": before,
            "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
        },
    )
    assert out["present"] == "true"
    assert out["changed"] == "true"
    assert out["commit_oid"] == head

    # Verify .github/actions/images/build.sh also trusts a different-owner workspace in remote mode.
    import shutil

    action_dir = tmp_path / "action-repo"
    for rel in (
        "tools/internal/lib",
        "tools/internal/images",
        "tools/cmd/images",
        ".github/actions/images",
    ):
        shutil.copytree(REPOSITORY_ROOT / rel, action_dir / rel)
    log = tmp_path / "buildx-owner.jsonl"
    fake_buildx = make_fake_buildx(tmp_path, log)
    build_sh = action_dir / ".github/actions/images/build.sh"
    build_sh.write_text(
        build_sh.read_text(encoding="utf-8").replace(
            "buildx=/usr/local/lib/docker/cli-plugins/docker-buildx", f"buildx={fake_buildx}", 1
        ),
        encoding="utf-8",
    )
    runner_temp = tmp_path / "runner-temp"
    runner_temp.mkdir()
    github_output = tmp_path / "build-output.txt"
    github_output.write_text("", encoding="utf-8")
    built = bash(
        build_sh,
        cwd=repo,
        env={
            "ACT": "",
            "CLIENT": "remote",
            "COMMIT_OID": head,
            "GIT_REF": "refs/heads/main",
            "GITHUB_ACTION_PATH": str(action_dir / ".github/actions/images"),
            "GITHUB_OUTPUT": str(github_output),
            "GITHUB_WORKSPACE": str(repo),
            "RUNNER_TEMP": str(runner_temp),
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "TARGETS": "api",
            "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
        },
        check=False,
    )
    assert built.returncode == 0, built.stderr
    assert "receipt=" in github_output.read_text(encoding="utf-8")
