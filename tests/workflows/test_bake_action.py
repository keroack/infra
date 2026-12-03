import hashlib
import json
import os
import shutil
import stat
import sys
from collections.abc import Mapping
from pathlib import Path
from typing import Any

import pytest
import yaml

from conftest import REPOSITORY_ROOT, bash, commit_all, git, initialize_repository, make_executable

BAKE_ACTION = REPOSITORY_ROOT / ".github/actions/bake/action.yaml"
BAKE_SCRIPT = REPOSITORY_ROOT / ".github/actions/bake/bake.sh"
BAKE_DESCRIPTOR = REPOSITORY_ROOT / ".github/actions/bake/descriptor.jq"

NEUTRAL_ENV: dict[str, str] = {
    "ACT": "",
    "ACTION_REF": "",
    "BUILDKIT_HOST": "",
    "DOCKER_AUTH_CONFIG": "",
    "DOCKER_CONFIG": "",
    "GITHUB_BASE_SHA": "",
    "GITHUB_BEFORE_SHA": "",
    "GITHUB_EVENT_NAME": "",
    "GITHUB_OUTPUT": "",
    "GITHUB_REPOSITORY": "keroack/example",
    "GITHUB_STEP_SUMMARY": "",
    "KEROACK_BUILDKIT_TLS_DIR": "",
    "KEROACK_BUILDX_BINARY": "",
    "KEROACK_CARGO_BUILD_JOBS": "",
    "KEROACK_LAYER_CACHE_AUTHFILE": "",
    "KEROACK_LAYER_CACHE_CA": "",
    "KEROACK_LAYER_CACHE_PROJECT": "",
    "TARGETS": "",
}


def make_recording_stub(directory: Path, name: str, log: Path) -> Path:
    stub = directory / name
    make_executable(
        stub,
        f"""#!{sys.executable}
import json, os, pathlib, sys
record = {{
    "bin": {name!r},
    "argv": sys.argv[1:],
    "cwd": os.getcwd(),
    "env": {{
        k: os.environ.get(k)
        for k in (
            "BUILDKIT_HOST",
            "BUILDX_BAKE_DISABLE_VARS_ENV_LOOKUP",
            "BUILDX_BUILDER",
            "BUILDX_CONFIG",
            "DOCKER_AUTH_CONFIG",
            "DOCKER_CONFIG",
            "KEROACK_LAYER_CACHE_AUTHFILE",
            "SSL_CERT_FILE",
        )
    }},
}}
docker_cfg = os.environ.get("DOCKER_CONFIG")
if docker_cfg:
    cfg_path = pathlib.Path(docker_cfg) / "config.json"
    record["docker_config_exists"] = cfg_path.is_file()
    if cfg_path.is_file():
        record["docker_config_mode"] = oct(cfg_path.stat().st_mode & 0o777)
        record["docker_dir_mode"] = oct(pathlib.Path(docker_cfg).stat().st_mode & 0o777)
with open({str(log)!r}, "a", encoding="utf-8") as handle:
    handle.write(json.dumps(record) + "\\n")
""",
    )
    return stub


def read_calls(log: Path) -> list[dict[str, Any]]:
    if not log.exists():
        return []
    return [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines() if line]


def sample_ci_repo(root: Path, *, with_images: bool = True) -> str:
    files: dict[str, str] = {
        ".keroack/ci.json": json.dumps(
            {
                "schema": 1,
                "bake_file": "docker-bake.json",
                "checks": {
                    "core-ci": {"paths": ["services/core", "contracts/**"], "cache_source": "core"},
                    "gui-ci": {"paths": ["clients/gui", "contracts/dart/**"]},
                    "lint": {"paths": ["**/*.sh", "scripts/*.py"]},
                },
            },
            indent=2,
        )
        + "\n",
        "docker-bake.json": json.dumps(
            {
                "target": {
                    "core-ci": {"context": ".", "dockerfile": "Dockerfile", "target": "ci"},
                    "gui-ci": {"context": ".", "dockerfile": "Dockerfile", "target": "ci"},
                    "lint": {"context": ".", "dockerfile": "Dockerfile", "target": "ci"},
                }
            },
            indent=2,
        )
        + "\n",
        "services/core/main.rs": "fn main() {}\n",
        "clients/gui/app.dart": "void main() {}\n",
        "contracts/buf.yaml": "version: v2\n",
        "docs/notes.md": "notes\n",
    }
    if with_images:
        files[".keroack/images.json"] = (
            json.dumps(
                {
                    "schema": 1,
                    "bake_file": "docker-bake.json",
                    "images": {
                        "core": {
                            "repository": "registry.example.invalid:18443/app/core",
                            "build_paths": ["services/core"],
                        },
                        "gui-ci": {
                            "repository": "registry.example.invalid:18443/app/gui-ci",
                            "build_paths": ["clients/gui"],
                        },
                    },
                },
                indent=2,
            )
            + "\n"
        )
    return initialize_repository(root, files)


def run_bake(
    repo: Path, tmp_path: Path, *, env: Mapping[str, str] | None = None, check: bool = True
) -> tuple[Any, list[dict[str, Any]], dict[str, str]]:
    stub_dir = tmp_path / "stubs"
    stub_dir.mkdir(exist_ok=True)
    log = tmp_path / "calls.jsonl"
    if log.exists():
        log.unlink()
    buildx_stub = make_recording_stub(stub_dir, "buildx", log)
    make_recording_stub(stub_dir, "docker", log)
    output_file = tmp_path / "github_output"
    output_file.write_text("", encoding="utf-8")
    summary_file = tmp_path / "github_summary"
    summary_file.write_text("", encoding="utf-8")
    runner_temp = tmp_path / "runner_temp"
    runner_temp.mkdir(exist_ok=True)

    merged = {
        **NEUTRAL_ENV,
        "GITHUB_ACTION_PATH": str(BAKE_ACTION.parent),
        "GITHUB_OUTPUT": str(output_file),
        "GITHUB_STEP_SUMMARY": str(summary_file),
        "GITHUB_WORKSPACE": str(repo),
        "RUNNER_TEMP": str(runner_temp),
        "PATH": f"{stub_dir}{os.pathsep}{os.environ['PATH']}",
        **(env or {}),
    }
    if merged.get("BUILDKIT_HOST") and not merged.get("KEROACK_BUILDX_BINARY"):
        merged["KEROACK_BUILDX_BINARY"] = str(buildx_stub)

    result = bash(BAKE_SCRIPT, cwd=repo, env=merged, check=check)
    outputs: dict[str, str] = {}
    for line in output_file.read_text(encoding="utf-8").splitlines():
        if "=" in line:
            key, value = line.split("=", 1)
            outputs[key] = value
    return result, read_calls(log), outputs


def test_bake_action_manifest_exposes_lean_public_contract() -> None:
    source = BAKE_ACTION.read_text(encoding="utf-8")
    action = yaml.safe_load(source)
    assert action["runs"]["using"] == "composite"
    assert list(action["inputs"]) == ["targets"]
    assert action["inputs"]["targets"]["default"] == ""
    assert set(action["outputs"]) == {"selected", "skipped"}
    assert "secrets." not in source
    assert len(action["runs"]["steps"]) == 1
    step = action["runs"]["steps"][0]
    assert step["id"] == "bake"
    assert step["env"]["ACTION_REF"] == "${{ github.action_ref }}"
    assert step["env"]["TARGETS"] == "${{ inputs.targets }}"
    assert step["env"]["GITHUB_BASE_SHA"] == "${{ github.event.pull_request.base.sha }}"
    assert step["env"]["GITHUB_BEFORE_SHA"] == "${{ github.event.before }}"


@pytest.mark.heavy
@pytest.mark.parametrize(
    "payload",
    [
        {"schema": 2, "bake_file": "docker-bake.json", "checks": {"ci": {"paths": ["."]}}},
        {"schema": 1, "bake_file": "docker-bake.json", "checks": {}},
        {"schema": 1, "bake_file": "docker-bake.json", "checks": {"ci": {"paths": []}}},
        {"schema": 1, "bake_file": "../escape.json", "checks": {"ci": {"paths": ["."]}}},
        {"schema": 1, "bake_file": ".", "checks": {"ci": {"paths": ["."]}}},
        {"schema": 1, "bake_file": "docker-bake.json", "checks": {"ci": {"paths": ["../a"]}}},
        {"schema": 1, "bake_file": "docker-bake.json", "checks": {"ci": {"paths": ["/abs"]}}},
        {"schema": 1, "bake_file": "docker-bake.json", "checks": {"ci": {"paths": [".git/HEAD"]}}},
        {
            "schema": 1,
            "bake_file": "docker-bake.json",
            "checks": {"ci": {"paths": ["src"], "unknown": True}},
        },
        {
            "schema": 1,
            "bake_file": "docker-bake.json",
            "checks": {"ci": {"paths": ["src"], "cache_source": "bad/name"}},
        },
        {
            "schema": 1,
            "bake_file": "docker-bake.json",
            "extra": 1,
            "checks": {"ci": {"paths": ["src"]}},
        },
    ],
)
def test_bake_rejects_invalid_ci_descriptor(tmp_path: Path, payload: dict[str, Any]) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo)
    (repo / ".keroack/ci.json").write_text(json.dumps(payload) + "\n", encoding="utf-8")
    result, calls, _ = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "workflow_dispatch"}, check=False
    )
    assert result.returncode != 0
    assert "Invalid CI descriptor" in result.stderr
    assert calls == []


@pytest.mark.heavy
def test_bake_pull_request_path_scoping_and_zero_target_skip(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base = sample_ci_repo(repo)

    # Docs-only change: 0 targets affected -> exit 0 cleanly without calling buildx.
    (repo / "docs/notes.md").write_text("updated\n", encoding="utf-8")
    commit_all(repo, "docs update")
    result, calls, outputs = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_SHA": base}
    )
    assert result.returncode == 0
    assert calls == []
    assert outputs == {"selected": "", "skipped": "true"}

    # Changing services/core selects only core-ci.
    (repo / "services/core/main.rs").write_text("fn main() { println!(); }\n", encoding="utf-8")
    commit_all(repo, "core update")
    result, calls, outputs = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_SHA": base}
    )
    assert result.returncode == 0
    assert outputs == {"selected": "core-ci", "skipped": "false"}
    assert len(calls) == 1
    assert calls[0]["bin"] == "docker"
    assert calls[0]["argv"][:2] == ["buildx", "bake"]
    assert "--set" in calls[0]["argv"]
    assert "*.output=type=cacheonly" in calls[0]["argv"]
    assert "--progress=plain" in calls[0]["argv"]
    assert calls[0]["argv"][-1] == "core-ci"


@pytest.mark.heavy
@pytest.mark.parametrize(
    "control_file", [".keroack/ci.json", "docker-bake.json", ".github/workflows/quality.yaml"]
)
def test_bake_control_file_changes_run_all_targets(tmp_path: Path, control_file: str) -> None:
    repo = tmp_path / "repo"
    base = sample_ci_repo(repo)
    target_path = repo / control_file
    target_path.parent.mkdir(parents=True, exist_ok=True)
    if control_file.endswith(".json"):
        target_path.write_text(target_path.read_text(encoding="utf-8") + "\n", encoding="utf-8")
    else:
        target_path.write_text("name: Quality\n", encoding="utf-8")
    commit_all(repo, f"touch {control_file}")

    _, calls, outputs = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_SHA": base}
    )
    assert outputs == {"selected": "core-ci gui-ci lint", "skipped": "false"}
    assert calls[-1]["argv"][-3:] == ["core-ci", "gui-ci", "lint"]


@pytest.mark.heavy
def test_bake_push_uses_before_sha_and_fails_open_on_zero_sha(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    before = sample_ci_repo(repo)
    (repo / "scripts").mkdir()
    (repo / "scripts/check.py").write_text("print('ok')\n", encoding="utf-8")
    commit_all(repo, "add script")

    _, calls, outputs = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before}
    )
    assert outputs == {"selected": "lint", "skipped": "false"}
    assert calls[-1]["argv"][-1] == "lint"

    # Zero before SHA (initial branch push) fails open -> runs all targets.
    _, calls, outputs = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": "0" * 40}
    )
    assert outputs == {"selected": "core-ci gui-ci lint", "skipped": "false"}
    assert calls[-1]["argv"][-3:] == ["core-ci", "gui-ci", "lint"]


@pytest.mark.heavy
def test_bake_workflow_dispatch_handles_empty_and_explicit_targets(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo)

    _, calls, outputs = run_bake(repo, tmp_path, env={"GITHUB_EVENT_NAME": "workflow_dispatch"})
    assert outputs == {"selected": "core-ci gui-ci lint", "skipped": "false"}
    assert calls[-1]["argv"][-3:] == ["core-ci", "gui-ci", "lint"]

    _, calls, outputs = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "lint core-ci"}
    )
    assert outputs == {"selected": "core-ci lint", "skipped": "false"}
    assert calls[-1]["argv"][-2:] == ["core-ci", "lint"]

    bad, calls, _ = run_bake(
        repo,
        tmp_path,
        env={"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "unknown"},
        check=False,
    )
    assert bad.returncode != 0
    assert calls == []


@pytest.mark.heavy
@pytest.mark.parametrize("backend", ["remote-mtls", "remote-loopback", "local"])
def test_bake_supports_three_polymorphic_backends(tmp_path: Path, backend: str) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo)
    env: dict[str, str] = {"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "core-ci"}
    tls_dir = tmp_path / "tls"
    if backend == "remote-mtls":
        tls_dir.mkdir()
        for name in ("ca.crt", "tls.crt", "tls.key"):
            (tls_dir / name).write_text("dummy\n", encoding="utf-8")
        env["BUILDKIT_HOST"] = "tcp://buildkit.example.invalid:1234"
        env["KEROACK_BUILDKIT_TLS_DIR"] = str(tls_dir)
    elif backend == "remote-loopback":
        env["BUILDKIT_HOST"] = "tcp://127.0.0.1:1234"

    _, calls, outputs = run_bake(repo, tmp_path, env=env)
    assert outputs == {"selected": "core-ci", "skipped": "false"}
    if backend == "local":
        assert len(calls) == 1
        assert calls[0]["bin"] == "docker"
        assert calls[0]["argv"][:2] == ["buildx", "bake"]
        assert "--builder" not in calls[0]["argv"]
    else:
        assert len(calls) == 2
        create_call, bake_call = calls
        assert create_call["bin"] == "buildx"
        assert create_call["argv"][:5] == ["create", "--name", "keroack-bake", "--driver", "remote"]
        assert create_call["argv"][-1] == env["BUILDKIT_HOST"]
        assert create_call["env"]["BUILDX_CONFIG"] is not None
        assert create_call["env"]["BUILDKIT_HOST"] is None
        if backend == "remote-mtls":
            assert f"cacert={tls_dir / 'ca.crt'}" in create_call["argv"]
            assert f"cert={tls_dir / 'tls.crt'}" in create_call["argv"]
            assert f"key={tls_dir / 'tls.key'}" in create_call["argv"]
        else:
            assert "--driver-opt" not in create_call["argv"]
        assert bake_call["bin"] == "buildx"
        assert bake_call["argv"][:3] == ["bake", "--builder", "keroack-bake"]
        assert bake_call["env"]["BUILDX_CONFIG"] == create_call["env"]["BUILDX_CONFIG"]
        # Temp BUILDX_CONFIG cleaned up after run.
        assert not Path(create_call["env"]["BUILDX_CONFIG"]).exists()


@pytest.mark.heavy
def test_bake_wires_readonly_harbor_cache_from_and_cargo_build_jobs(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo, with_images=True)
    authfile = tmp_path / "auth.json"
    authfile.write_text('{"auths":{}}\n', encoding="utf-8")
    os.chmod(authfile, stat.S_IRUSR | stat.S_IWUSR)
    ca_file = tmp_path / "ca.crt"
    ca_file.write_text("ca\n", encoding="utf-8")

    _, calls, outputs = run_bake(
        repo,
        tmp_path,
        env={
            "GITHUB_EVENT_NAME": "workflow_dispatch",
            "GITHUB_REPOSITORY": "Keroack/Example-Repo",
            "BUILDKIT_HOST": "tcp://127.0.0.1:1234",
            "KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/cache",
            "KEROACK_LAYER_CACHE_AUTHFILE": str(authfile),
            "KEROACK_LAYER_CACHE_CA": str(ca_file),
            "KEROACK_CARGO_BUILD_JOBS": "2",
        },
    )
    assert outputs == {"selected": "core-ci gui-ci lint", "skipped": "false"}
    bake_call = calls[-1]
    argv = bake_call["argv"]

    core_hash = hashlib.sha256(b"core:refs/heads/main").hexdigest()
    gui_hash = hashlib.sha256(b"gui-ci:refs/heads/main").hexdigest()
    expected_core_cache = (
        f"core-ci.cache-from=type=registry,"
        f"ref=registry.example.invalid:18443/cache/keroack/example-repo/core:cache-v2-{core_hash}"
    )
    expected_gui_cache = (
        f"gui-ci.cache-from=type=registry,"
        f"ref=registry.example.invalid:18443/cache/keroack/example-repo/gui-ci:cache-v2-{gui_hash}"
    )
    assert expected_core_cache in argv
    assert expected_gui_cache in argv
    assert not any("lint.cache-from" in arg for arg in argv)
    # Checks must neutralize any cache-to from docker-bake.json and never export cache-to.
    assert [arg for arg in argv if "cache-to" in arg] == ["*.cache-to="]
    assert "core-ci.args.CARGO_BUILD_JOBS=2" in argv
    assert "gui-ci.args.CARGO_BUILD_JOBS=2" in argv
    assert "lint.args.CARGO_BUILD_JOBS=2" in argv
    assert bake_call["env"]["SSL_CERT_FILE"] == str(ca_file)
    assert bake_call["env"]["DOCKER_AUTH_CONFIG"] is None
    assert bake_call["env"]["KEROACK_LAYER_CACHE_AUTHFILE"] is None
    assert bake_call["docker_config_exists"] is True
    assert bake_call["docker_config_mode"] == "0o600"
    assert bake_call["docker_dir_mode"] == "0o700"
    assert not Path(bake_call["env"]["DOCKER_CONFIG"]).exists()


@pytest.mark.heavy
def test_bake_enforces_infra_gitlink_pin_when_action_ref_is_set(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo)
    bad, calls, _ = run_bake(
        repo,
        tmp_path,
        env={"GITHUB_EVENT_NAME": "workflow_dispatch", "ACTION_REF": "a" * 40},
        check=False,
    )
    assert bad.returncode != 0
    assert "gitlink" in bad.stderr
    assert calls == []


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("extra_env", "expected_error"),
    [
        (
            {"KEROACK_BUILDKIT_TLS_DIR": "/nonexistent"},
            "KEROACK_BUILDKIT_TLS_DIR requires BUILDKIT_HOST",
        ),
        (
            {"BUILDKIT_HOST": "tcp://127.0.0.1:1234", "KEROACK_BUILDKIT_TLS_DIR": "/nonexistent"},
            "must name a directory",
        ),
        (
            {"KEROACK_LAYER_CACHE_PROJECT": "registry.example.invalid:18443/cache"},
            "must be set together",
        ),
        ({"KEROACK_CARGO_BUILD_JOBS": "0"}, "positive integer"),
        ({"KEROACK_CARGO_BUILD_JOBS": "abc"}, "positive integer"),
    ],
)
def test_bake_fails_closed_on_invalid_backend_cache_or_jobs_env(
    tmp_path: Path, extra_env: dict[str, str], expected_error: str
) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo)
    bad, calls, _ = run_bake(
        repo,
        tmp_path,
        env={"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "core-ci", **extra_env},
        check=False,
    )
    assert bad.returncode != 0
    assert expected_error in bad.stderr
    assert calls == []


@pytest.mark.heavy
def test_bake_handles_blobless_clone_rename_and_non_ascii_paths_without_promisor_fetch(
    tmp_path: Path,
) -> None:
    origin = tmp_path / "origin.git"
    git(tmp_path, "init", "--bare", "-b", "main", str(origin))
    git(origin, "config", "uploadpack.allowFilter", "true")
    seed = tmp_path / "seed"
    sample_ci_repo(seed)
    (seed / "services/core/move.txt").write_text("move payload\n" * 20, encoding="utf-8")
    before_move = commit_all(seed, "add movable file on main")
    base_sha = before_move
    git(seed, "remote", "add", "origin", origin.as_uri())
    git(seed, "push", "-q", "origin", "main")

    # Move a file from services/core into clients/gui so rename detection needs the deleted blob.
    git(seed, "checkout", "-q", "-b", "feature")
    git(seed, "mv", "services/core/move.txt", "clients/gui/move.txt")
    # Change the moved blob OID so rename detection needs the deleted blob from origin.
    (seed / "clients/gui/move.txt").write_text("move payload\n" * 20 + "edited\n", encoding="utf-8")
    commit_all(seed, "rename across targets with edit")
    git(seed, "push", "-q", "origin", "feature")

    # Blobless clone mimicking actions/checkout (fetch-depth: 0, filter: blob:none).
    clone = tmp_path / "clone"
    git(
        tmp_path,
        "clone",
        "-q",
        "--filter=blob:none",
        "--branch",
        "feature",
        origin.as_uri(),
        str(clone),
    )
    # Break origin so any lazy promisor blob fetch fails immediately (no credentials).
    git(clone, "remote", "set-url", "origin", (tmp_path / "missing.git").as_uri())
    # Confirm the fixture actually reproduces the promisor crash without --no-renames.
    assert git(clone, "diff", "--name-only", f"{before_move}..HEAD", check=False).returncode != 0

    # push diff must avoid promisor fetches and select both old and new targets.
    _, calls, out = run_bake(
        clone, tmp_path, env={"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before_move}
    )
    assert out == {"selected": "core-ci gui-ci", "skipped": "false"}
    assert calls[-1]["argv"][-2:] == ["core-ci", "gui-ci"]

    # pull_request diff (merge-base..HEAD) must also work without promisor blob fetch.
    _, _, out_pr = run_bake(
        clone, tmp_path, env={"GITHUB_EVENT_NAME": "pull_request", "GITHUB_BASE_SHA": base_sha}
    )
    assert out_pr == {"selected": "core-ci gui-ci", "skipped": "false"}

    # Non-ASCII path must not be octal-quoted by core.quotePath into breaking prefix matching.
    before_unicode = git(seed, "rev-parse", "HEAD").stdout.strip()
    (seed / "services/core/café.txt").write_text("hi\n", encoding="utf-8")
    commit_all(seed, "non-ascii filename")
    _, _, out_u = run_bake(
        seed, tmp_path, env={"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before_unicode}
    )
    assert out_u == {"selected": "core-ci", "skipped": "false"}


@pytest.mark.heavy
def test_bake_initializes_only_public_infra_submodule_when_uninitialized(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    sample_ci_repo(repo)
    pin = "b" * 40
    private_pin = "c" * 40
    (repo / ".gitmodules").write_text(
        '[submodule "keroack/infra"]\n'
        "\tpath = third_party/keroack/infra\n"
        "\turl = https://github.com/keroack/infra.git\n"
        '[submodule "keroack/private"]\n'
        "\tpath = third_party/keroack/private\n"
        "\turl = https://github.com/keroack/private.git\n",
        encoding="utf-8",
    )
    git(repo, "add", ".gitmodules")
    git(repo, "update-index", "--add", "--cacheinfo", f"160000,{pin},third_party/keroack/infra")
    git(
        repo,
        "update-index",
        "--add",
        "--cacheinfo",
        f"160000,{private_pin},third_party/keroack/private",
    )
    (repo / "third_party/keroack/infra").mkdir(parents=True, exist_ok=True)
    (repo / "third_party/keroack/private").mkdir(parents=True, exist_ok=True)
    before = commit_all(repo, "register infra and private submodules")

    # Fake git shim intercepts ONLY `submodule update` so no real network call runs.
    shim_bin = tmp_path / "stubs"
    shim_bin.mkdir(exist_ok=True)
    sub_log = tmp_path / "submodule-calls.jsonl"
    real_git = shutil.which("git")
    assert real_git is not None
    git_shim = shim_bin / "git"
    git_shim.write_text(
        "#!/usr/bin/env python3\n"
        "import json, os, pathlib, subprocess, sys\n"
        f"REAL_GIT = {real_git!r}\n"
        f"LOG = pathlib.Path({str(sub_log)!r})\n"
        f"PIN = {pin!r}\n"
        "argv = sys.argv[1:]\n"
        "if 'submodule' in argv and 'update' in argv:\n"
        "    rec = {'argv': argv, 'prompt': os.environ.get('GIT_TERMINAL_PROMPT')}\n"
        "    with LOG.open('a', encoding='utf-8') as f:\n"
        "        f.write(json.dumps(rec) + '\\n')\n"
        "    infra = pathlib.Path('third_party/keroack/infra')\n"
        "    infra.mkdir(parents=True, exist_ok=True)\n"
        "    (infra / '.git').write_text('gitdir: fake\\n', encoding='utf-8')\n"
        "    sys.exit(0)\n"
        "if '-C' in argv and 'third_party/keroack/infra' in argv and 'rev-parse' in argv:\n"
        "    print(PIN)\n"
        "    sys.exit(0)\n"
        "sys.exit(subprocess.call([REAL_GIT, *argv]))\n",
        encoding="utf-8",
    )
    git_shim.chmod(0o755)

    # Zero-change push skips Bake and must NOT initialize the submodule.
    (repo / "README.md").write_text("unrelated\n", encoding="utf-8")
    commit_all(repo, "unrelated doc change")
    _, calls_skip, out_skip = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "push", "GITHUB_BEFORE_SHA": before}
    )
    assert out_skip == {"selected": "", "skipped": "true"}
    assert calls_skip == []
    assert not sub_log.exists()

    # Non-empty uninitialized third_party/keroack/infra must fail closed.
    stray = repo / "third_party/keroack/infra/stray.txt"
    stray.write_text("stray\n", encoding="utf-8")
    bad, _, _ = run_bake(
        repo,
        tmp_path,
        env={"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "core-ci"},
        check=False,
    )
    assert bad.returncode != 0
    assert "empty uninitialized submodule" in bad.stderr
    stray.unlink()

    # Selected target initializes only third_party/keroack/infra (never private sibling).
    _, calls_run, out_run = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "core-ci"}
    )
    assert out_run == {"selected": "core-ci", "skipped": "false"}
    assert len(calls_run) == 1
    sub_calls = [json.loads(line) for line in sub_log.read_text(encoding="utf-8").splitlines()]
    assert len(sub_calls) == 1
    assert sub_calls[0]["prompt"] == "0"
    argv = sub_calls[0]["argv"]
    assert "submodule.keroack/infra.url=https://github.com/keroack/infra.git" in argv
    assert "credential.helper=" in argv
    assert "http.followRedirects=false" in argv
    assert "protocol.file.allow=never" in argv
    assert argv[-8:] == [
        "submodule",
        "update",
        "--init",
        "--depth",
        "1",
        "--checkout",
        "--",
        "third_party/keroack/infra",
    ]
    assert not any("private" in a for a in argv)

    # Already initialized submodule skips re-running submodule update.
    _, _, _ = run_bake(
        repo, tmp_path, env={"GITHUB_EVENT_NAME": "workflow_dispatch", "TARGETS": "core-ci"}
    )
    assert len(sub_log.read_text(encoding="utf-8").splitlines()) == 1


@pytest.mark.heavy
def test_bake_trusts_different_owner_checkout(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    before = sample_ci_repo(repo)
    (repo / "services/core/main.rs").write_text("fn main() { /* edited */ }\n", encoding="utf-8")
    commit_all(repo, "edit core under different-owner checkout")

    _, calls, out = run_bake(
        repo,
        tmp_path,
        env={
            "GITHUB_EVENT_NAME": "push",
            "GITHUB_BEFORE_SHA": before,
            "GIT_TEST_ASSUME_DIFFERENT_OWNER": "1",
        },
    )
    assert out == {"selected": "core-ci", "skipped": "false"}
    assert calls[-1]["argv"][-1] == "core-ci"
