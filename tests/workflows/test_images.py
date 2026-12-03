import base64
import hashlib
import json
import os
import shlex
import shutil
import subprocess
from pathlib import Path
from subprocess import CompletedProcess

import pytest

from conftest import (
    BASH,
    REPOSITORY_ROOT,
    bash,
    cache_decoder_options,
    commit_all,
    git,
    initialize_repository,
    interrupt_bash,
    jq_windows_stdout,
    make_executable,
    posix,
)

pytestmark = pytest.mark.heavy

COMPOSE = REPOSITORY_ROOT / "tools/internal/images/compose-image-references.sh"
LAYER_CACHE = REPOSITORY_ROOT / "tools/internal/images/layer-cache.sh"
PROBE = REPOSITORY_ROOT / "tools/internal/images/probe-image-availability.sh"
PUBLISH = REPOSITORY_ROOT / "tools/internal/images/publish-image.sh"
REPOSITORY = "registry.example.invalid/acme/widget"
IMAGE = f"{REPOSITORY}@sha256:{'a' * 64}"


def test_compose_rejects_failed_hidden_index_flag_inspection(tmp_path: Path) -> None:
    repo, oid = image_repository(tmp_path)
    git(repo, "update-index", "--assume-unchanged", "--", "build/Dockerfile")
    (repo / "build/Dockerfile").write_text("FROM hidden-dirty\n", encoding="utf-8")
    before = (repo / ".git/index").read_bytes()
    tools = tmp_path / "fake git"
    tools.mkdir()
    make_executable(
        tools / "git",
        """#!/bin/bash
for argument in "$@"; do
  if [[ "$argument" == --no-assume-unchanged ]]; then
    echo 'injected index update failure' >&2
    exit 77
  fi
done
exec "$REAL_GIT" "$@"
""",
    )
    result = run_compose(
        repo,
        oid,
        check=False,
        REAL_GIT=shutil.which("git") or "",
        PATH=f"{tools}{os.pathsep}{os.environ['PATH']}",
    )
    assert result.returncode != 0
    assert "injected index update failure" in result.stderr
    assert not (repo / "github-output.txt").exists()
    assert (repo / ".git/index").read_bytes() == before


def run_compose(
    repo: Path, commit: str, build_paths: str = "build", *, check: bool = True, **overrides: str
) -> CompletedProcess[str]:
    env = {
        "BUILD_PATHS": build_paths,
        "COMMIT_OID": commit,
        "GITHUB_OUTPUT": (repo / "github-output.txt").as_posix(),
        "GIT_REF": "refs/heads/feature/example",
        "REPOSITORY": REPOSITORY,
        "SUFFIX": "runtime",
        "VERSION": "v1.2.3",
        **overrides,
    }
    return bash(COMPOSE, "compose", cwd=repo, check=check, env=env)


def compose(
    repo: Path,
    commit: str,
    build_paths: str = "build",
    *,
    git_ref: str = "refs/heads/feature/example",
    version: str = "v1.2.3",
) -> dict[str, str]:
    result = run_compose(repo, commit, build_paths, GIT_REF=git_ref, VERSION=version)
    assert result.stderr == ""
    values = dict(line.split("=", 1) for line in result.stdout.splitlines())
    assert not (repo / "github-output.txt").exists()
    assert set(values) == {"branch", "build_input", "cache", "full_commit", "version"}
    assert values["full_commit"].endswith(commit)
    return values


def compose_failure(repo: Path, commit: str, build_paths: str, message: str) -> None:
    result = run_compose(repo, commit, build_paths, check=False)
    assert (result.returncode != 0, message in result.stderr) == (True, True)


def export_context(repo: Path, commit: str, build_paths: str = "build") -> Path:
    destination = repo.parent / f"{repo.name}-context"
    result = bash(
        COMPOSE,
        "export",
        posix(destination),
        cwd=repo,
        env={"BUILD_PATHS": build_paths, "COMMIT_OID": commit},
    )
    assert result.stdout == result.stderr == ""
    return destination


def image_repository(path: Path) -> tuple[Path, str]:
    repo = path / "image repository"
    return repo, initialize_repository(
        repo,
        {
            "README.md": "unrelated\n",
            "build/Dockerfile": "FROM scratch\n",
            "build/app.sh": "#!/bin/sh\n",
            "build/file with spaces.txt": "space\n",
        },
    )


def submodule_repository(path: Path) -> tuple[Path, Path, str]:
    dependency = path / "dependency"
    initialize_repository(dependency, {"value.txt": "one\n"})
    repo, _ = image_repository(path)
    git(repo, "submodule", "add", "-q", posix(dependency), "build/vendor")
    return repo, dependency, commit_all(repo, "add vendored dependency")


def record_patch(repo: Path) -> str:
    diff = git(repo / "build/vendor", "diff", "HEAD", "--binary").stdout
    (repo / "build/vendor.patch").write_bytes(diff.encode())
    return commit_all(repo, "record vendor patch")


def run_fake_docker(
    path: Path, script: Path, command: str, case: str, **values: str
) -> tuple[CompletedProcess[str], list[list[str]], Path]:
    executable_dir = path / "bin"
    executable_dir.mkdir()
    log = path / "docker.jsonl"
    make_executable(
        executable_dir / "docker",
        """#!/usr/bin/env python
import json
import os
import sys
from pathlib import Path

if log := os.environ.get("FAKE_DOCKER_LOG"):
    with Path(log).open("a", encoding="utf-8") as stream:
        stream.write(json.dumps(sys.argv[1:]) + "\\n")
failures = {
    "missing-local": "Error: No such image: requested",
    "missing-remote": "no such manifest: requested",
    "missing-buildx": "ERROR: " + os.environ.get("IMAGE", "") + ": not found",
    "transport-buildx": "ERROR: registry endpoint not found while resolving transport",
    "authentication": "unauthorized: authentication required",
}
case = os.environ.get("FAKE_DOCKER_CASE", "available")
if message := failures.get(case):
    print(message, file=sys.stderr)
raise SystemExit(0 if case == "available" else 1 if case in failures else 125)
""",
    )
    output = path / "github-output.txt"
    result = bash(
        script,
        command,
        cwd=path,
        check=False,
        env={
            "FAKE_DOCKER_CASE": case,
            "FAKE_DOCKER_LOG": str(log),
            "GITHUB_OUTPUT": output.as_posix(),
            "PATH": f"{executable_dir}{os.pathsep}{os.environ['PATH']}",
            **values,
        },
    )
    calls = (
        [json.loads(line) for line in log.read_text(encoding="utf-8").splitlines()]
        if log.exists()
        else []
    )
    return result, calls, output


def test_compose_hashes_selected_git_records_and_scopes_references(tmp_path: Path) -> None:
    repo, commit = image_repository(tmp_path)
    git_ref = "refs/heads/feature/example"
    first = compose(repo, commit, git_ref=git_ref)
    version = compose(repo, commit, git_ref=git_ref, version="v9.8.7")
    other_ref = compose(repo, commit, git_ref="refs/heads/feature-example")
    ref_hash = hashlib.sha256(git_ref.encode()).hexdigest()
    assert first["build_input"] == version["build_input"]
    assert first["cache"] == version["cache"]
    assert all(first[name] != version[name] for name in ("version", "branch", "full_commit"))
    assert first["branch"] != other_ref["branch"]
    assert first["cache"] != other_ref["cache"]
    assert first["branch"].endswith(f"-branch-{ref_hash}")
    assert first["cache"].endswith(f":runtime-cache-{ref_hash}")
    assert ":runtime-build-" in first["build_input"]

    (repo / "build/Dockerfile").write_text("FROM busybox\n", encoding="utf-8")
    selected = compose(repo, commit_all(repo, "selected content"))
    (repo / "README.md").write_text("unrelated change\n", encoding="utf-8")
    unrelated = compose(repo, commit_all(repo, "unrelated content"))
    assert selected["build_input"] != first["build_input"]
    assert unrelated["build_input"] == selected["build_input"]

    (repo / "build/app.sh").chmod(0o755)
    git(repo, "update-index", "--chmod=+x", "build/app.sh")
    mode = compose(repo, commit_all(repo, "mode"))
    git(repo, "mv", "build/app.sh", "build/renamed.sh")
    renamed = compose(repo, commit_all(repo, "path"))
    assert mode["build_input"] != unrelated["build_input"]
    assert renamed["build_input"] != mode["build_input"]


def test_export_contains_only_committed_selected_content(tmp_path: Path) -> None:
    repo, _ = image_repository(tmp_path)
    executable = repo / "build/app.sh"
    executable.chmod(0o755)
    git(repo, "update-index", "--chmod=+x", "build/app.sh")
    link = repo / "build/app-link"
    try:
        link.symlink_to("app.sh")
        link_created = True
    except OSError:
        link_created = False
    commit = commit_all(repo, "context modes")
    for name in (".env", ".secrets", ".vars", ".input"):
        (repo / name).write_text("ambient\n", encoding="utf-8")
    context = export_context(repo, commit)
    expected = {"Dockerfile", "app.sh", "file with spaces.txt"}
    if link_created:
        expected.add("app-link")
    assert {path.name for path in (context / "build").iterdir()} == expected
    assert (context / "build/app.sh").read_text(encoding="utf-8") == "#!/bin/sh\n"
    if os.name != "nt":
        assert (context / "build/app.sh").stat().st_mode & 0o111
    if link_created:
        assert (context / "build/app-link").is_symlink()
        assert os.readlink(context / "build/app-link") == "app.sh"


def test_export_rejects_existing_or_raced_destination(tmp_path: Path) -> None:
    repo, commit = image_repository(tmp_path)
    environment = {"BUILD_PATHS": "build", "COMMIT_OID": commit}
    existing = tmp_path / "existing context"
    existing.mkdir()
    (existing / "ambient.txt").write_text("kept\n", encoding="utf-8")
    result = bash(COMPOSE, "export", posix(existing), cwd=repo, check=False, env=environment)
    assert (result.returncode != 0, "destination already exists" in result.stderr) == (True, True)
    assert {path.name for path in existing.iterdir()} == {"ambient.txt"}

    race_hook = tmp_path / "race-hook.sh"
    make_executable(
        race_hook,
        """function mv() {
destination="${!#}"
command mkdir -- "$destination"
printf 'raced\n' > "$destination/ambient.txt"
command mv "$@"
}
""",
    )
    raced = tmp_path / "raced context"
    result = bash(
        COMPOSE,
        "export",
        posix(raced),
        cwd=repo,
        check=False,
        env={**environment, "BASH_ENV": posix(race_hook)},
    )
    assert (result.returncode != 0, "appeared during publication" in result.stderr) == (True, True)
    assert {path.name for path in raced.iterdir()} == {"ambient.txt"}
    assert not list(tmp_path.glob(".keroack-image-context.*"))


def test_gitlink_and_recorded_patch_define_exported_context(tmp_path: Path) -> None:
    repo, dependency, first_commit = submodule_repository(tmp_path)
    first = compose(repo, first_commit)
    (dependency / "value.txt").write_text("two\n", encoding="utf-8", newline="\n")
    second_oid = commit_all(dependency, "second")
    vendor = repo / "build/vendor"
    git(vendor, "fetch", "-q", posix(dependency), second_oid)
    git(vendor, "checkout", "-q", "--detach", second_oid)
    git(repo, "add", "build/vendor")
    second = compose(repo, commit_all(repo, "advance gitlink"))
    assert second["build_input"] != first["build_input"]

    (vendor / "extra.txt").write_text("untracked\n", encoding="utf-8", newline="\n")
    head = git(repo, "rev-parse", "HEAD").stdout.strip()
    compose_failure(repo, head, "build", "not a clean checkout")
    (vendor / "extra.txt").unlink()
    (vendor / "value.txt").write_text("patched\n", encoding="utf-8", newline="\n")
    patched_commit = record_patch(repo)
    patched = compose(repo, patched_commit)
    compose_failure(repo, patched_commit, "build/vendor", "is outside BUILD_PATHS")
    (vendor / "value.txt").write_text("patched differently\n", encoding="utf-8", newline="\n")
    changed_commit = record_patch(repo)
    changed = compose(repo, changed_commit)
    assert changed["build_input"] != patched["build_input"]
    context = export_context(repo, changed_commit)
    assert (context / "build/vendor/value.txt").read_text(encoding="utf-8") == (
        "patched differently\n"
    )
    assert not (context / "build/vendor/.git").exists()


def test_nested_gitlink_content_is_exported_and_validated(tmp_path: Path) -> None:
    leaf = tmp_path / "nested dependency"
    initialize_repository(leaf, {"nested payload.txt": "nested committed content\n"})
    dependency = tmp_path / "dependency"
    initialize_repository(dependency, {"parent.txt": "parent\n"})
    git(dependency, "submodule", "add", "-q", posix(leaf), "nested")
    commit_all(dependency, "nested gitlink")
    repo, _ = image_repository(tmp_path)
    git(repo, "submodule", "add", "-q", posix(dependency), "build/vendor")
    git(repo, "submodule", "update", "--init", "--recursive")
    commit = commit_all(repo, "recursive dependency")
    context = export_context(repo, commit)
    assert (context / "build/vendor/nested/nested payload.txt").read_text(
        encoding="utf-8"
    ) == "nested committed content\n"
    assert not list(context.rglob(".git"))
    nested = repo / "build/vendor/nested"
    git(nested, "update-index", "--assume-unchanged", "nested payload.txt")
    (nested / "nested payload.txt").write_text("hidden dirty content", encoding="utf-8")
    result = run_compose(repo, commit, check=False)
    assert result.returncode != 0
    assert "not a clean checkout" in result.stderr


def test_compose_rejects_unsafe_or_uncommitted_inputs(tmp_path: Path) -> None:
    repo, commit = image_repository(tmp_path)
    compose_failure(repo, commit, "build\nmissing", "selects no Git records")
    (repo / "deploy/base").mkdir(parents=True)
    (repo / "deploy/base/deployment.yaml").write_text("deployment\n", encoding="utf-8")
    link = repo / "build-link"
    try:
        link.symlink_to("build", target_is_directory=True)
        link_created = True
    except OSError:
        link_created = False
    commit = commit_all(repo, "unsafe paths")
    for path in (".", "deploy", "deploy/base"):
        compose_failure(repo, commit, path, "must not cover deploy/")
    if link_created:
        compose_failure(repo, commit, "build-link", "must not be a symlink")
    for supplied in (commit[:12], "0" * 40):
        assert run_compose(repo, supplied, check=False).returncode
    for overrides, message in (
        ({"GIT_REF": "refs/heads/invalid ref"}, "GIT_REF must be one explicit ref"),
        ({"VERSION": f"v{'x' * 120}"}, "image tag is invalid or exceeds 128 characters"),
    ):
        result = run_compose(repo, commit, check=False, **overrides)
        assert (result.returncode != 0, message in result.stderr) == (True, True)

    for dirty_kind in ("staged", "unstaged", "untracked", "assume-unchanged", "skip-worktree"):
        case, case_commit = image_repository(tmp_path / dirty_kind)
        dockerfile = case / "build/Dockerfile"
        if dirty_kind == "staged":
            dockerfile.write_text("FROM staged\n", encoding="utf-8")
            git(case, "add", "build/Dockerfile")
        elif dirty_kind == "unstaged":
            dockerfile.write_text("FROM unstaged\n", encoding="utf-8")
        elif dirty_kind in ("assume-unchanged", "skip-worktree"):
            git(case, "update-index", f"--{dirty_kind}", "build/Dockerfile")
            dockerfile.write_text(f"FROM {dirty_kind}\n", encoding="utf-8")
        else:
            (case / "build/untracked.txt").write_text("untracked\n", encoding="utf-8")
        result = run_compose(case, case_commit, check=False)
        assert result.returncode
        output = case / "github-output.txt"
        assert not output.exists() or "build_input=" not in output.read_text(encoding="utf-8")


def test_probe_classifies_availability_and_operational_errors(tmp_path: Path) -> None:
    cases = (
        ("local", "manifest", "available", "available", True),
        ("local", "manifest", "missing-local", "missing", True),
        ("remote", "manifest", "missing-remote", "missing", True),
        ("remote", "manifest", "authentication", "error", False),
        ("remote", "buildx", "available", "available", True),
        ("remote", "buildx", "missing-buildx", "missing", True),
        ("remote", "buildx", "authentication", "error", False),
        ("remote", "buildx", "transport-buildx", "error", False),
    )
    for index, (mode, inspector, case, expected, success) in enumerate(cases):
        path = tmp_path / str(index)
        path.mkdir()
        result, calls, output = run_fake_docker(
            path, PROBE, "probe", case, IMAGE=IMAGE, MODE=mode, REMOTE_INSPECTOR=inspector
        )
        assert (result.returncode == 0) is success
        assert result.stdout == f"status={expected}\n"
        assert not output.exists()
        assert calls


def test_probe_rejects_a_malformed_image_reference_fail_closed(tmp_path: Path) -> None:
    result, calls, output = run_fake_docker(
        tmp_path, PROBE, "probe", "available", IMAGE="not a valid image", MODE="local"
    )
    assert result.returncode == 2
    assert "Malformed image reference" in result.stderr
    assert result.stdout == "status=error\n"
    assert not output.exists()
    assert calls == []


def test_publish_tags_once_and_pushes_only_for_true(tmp_path: Path) -> None:
    source = f"{REPOSITORY}:source"
    destinations = f"{REPOSITORY}:first\n{REPOSITORY}:second\n{REPOSITORY}:first"
    for push in ("false", "true"):
        path = tmp_path / push
        path.mkdir()
        result, calls, _ = run_fake_docker(
            path,
            PUBLISH,
            "publish",
            "available",
            DESTINATIONS=destinations,
            PUSH=push,
            SOURCE=source,
        )
        assert result.returncode == 0
        expected = [["tag", source, f"{REPOSITORY}:first"], ["tag", source, f"{REPOSITORY}:second"]]
        if push == "true":
            expected += [["push", f"{REPOSITORY}:first"], ["push", f"{REPOSITORY}:second"]]
        assert calls == expected


FAKE_CACHE_CURL = r"""#!/usr/bin/env python
import hashlib
import json
import os
import subprocess
import sys
from pathlib import Path

args = sys.argv[1:]
config = sys.stdin.read()
control = json.loads(Path(os.environ["FAKE_CURL_CONTROL"]).read_text(encoding="utf-8"))
log = Path(os.environ["FAKE_CURL_LOG"])
records = json.loads(log.read_text(encoding="utf-8")) if log.exists() else []
work = Path(args[args.index("--output") + 1]).parent
modes = subprocess.check_output(["stat", "-c", "%a", str(work), str(work / "cfg")]).splitlines()
records.append({
    "args": args,
    "stdin": config,
    "docker_auth_config": os.environ.get("DOCKER_AUTH_CONFIG"),
    "sslkeylogfile": os.environ.get("SSLKEYLOGFILE"),
    "work_mode": int(modes[0], 8),
    "config_mode": int(modes[1], 8),
    "environment": dict(os.environ) if os.environ.get("FAKE_CURL_CAPTURE_ENV") == "1" else None,
})
log.write_text(json.dumps(records), encoding="utf-8")
status = str(control.get("status", 200))
body = control.get("body", "")
Path(args[args.index("--output") + 1]).write_bytes(body.encode("utf-8"))
if "--dump-header" in args:
    digest = "sha256:" + hashlib.sha256(body.encode("utf-8")).hexdigest()
    header_digest = control.get("header_digest", digest)
    headers = f"HTTP/1.1 {status} OK\r\n"
    if header_digest is not None:
        header_name = control.get("header_name", "Docker-Content-Digest")
        headers += f"{header_name}: {header_digest}\r\n"
    Path(args[args.index("--dump-header") + 1]).write_bytes(headers.encode("utf-8"))
print(status, end="")
if control.get("exit_code", 0):
    raise SystemExit(control["exit_code"])
"""


# These descriptors follow BuildKit's exported manifest and index shapes.
CACHE_CONFIG_DESCRIPTOR = {
    "mediaType": "application/vnd.buildkit.cacheconfig.v0",
    "digest": "sha256:" + "b" * 64,
    "size": 24,
}
CACHE_LAYER_DESCRIPTOR = {
    "mediaType": "application/vnd.oci.image.layer.v1.tar+gzip",
    "digest": "sha256:" + "c" * 64,
    "size": 128,
}


def setup_layer_cache_probe(
    tmp_path: Path,
    *,
    authority: str = "registry.example.invalid",
    status: int = 200,
    body: str | None = None,
    header_digest: str | None = None,
    header_name: str = "Docker-Content-Digest",
    exit_code: int = 0,
    config_data: dict | str | None = None,
) -> tuple[dict[str, str], Path, Path, str, str, str]:
    tools = tmp_path / "tools"
    tools.mkdir(exist_ok=True)
    make_executable(tools / "curl", FAKE_CACHE_CURL)
    if body is None:
        body = json.dumps(
            {
                "schemaVersion": 2,
                "mediaType": "application/vnd.oci.image.manifest.v1+json",
                "config": CACHE_CONFIG_DESCRIPTOR,
                "layers": [CACHE_LAYER_DESCRIPTOR],
            }
        )
    digest = "sha256:" + hashlib.sha256(body.encode("utf-8")).hexdigest()
    control = {"status": status, "body": body, "exit_code": exit_code, "header_name": header_name}
    if header_digest is not None:
        control["header_digest"] = header_digest
    control_path = tmp_path / "curl-control.json"
    control_path.write_text(json.dumps(control), encoding="utf-8")
    curl_log = tmp_path / "curl-log.json"
    canary_raw = "cache-robot:fake-canary-secret-token"
    canary_b64 = base64.b64encode(canary_raw.encode()).decode()
    docker_config = tmp_path / "docker-config"
    docker_config.mkdir(mode=0o700, exist_ok=True)
    cfg_file = docker_config / "config.json"
    if isinstance(config_data, str):
        cfg_file.write_text(config_data, encoding="utf-8")
    else:
        payload = (
            config_data if config_data is not None else {"auths": {authority: {"auth": canary_b64}}}
        )
        cfg_file.write_text(json.dumps(payload), encoding="utf-8")
    scratch_root = tmp_path / "scratch"
    scratch_root.mkdir(mode=0o700, exist_ok=True)
    env = {
        "PATH": f"{tools}{os.pathsep}{os.environ['PATH']}",
        "TMPDIR": str(scratch_root),
        "DOCKER_CONFIG": str(docker_config),
        "FAKE_CURL_CONTROL": str(control_path),
        "FAKE_CURL_LOG": str(curl_log),
        "FAKE_CURL_CAPTURE_ENV": "0",
        "DOCKER_AUTH_CONFIG": '{"auths":{"leaked":{}}}',
        "SSLKEYLOGFILE": str(tmp_path / "sslkeys.log"),
    }
    return env, curl_log, scratch_root, digest, canary_raw, canary_b64


def run_layer_cache(
    tmp_path: Path, *arguments: str, env: dict[str, str] | None = None
) -> CompletedProcess[str]:
    decoder = cache_decoder_options() if arguments[0] == "resolve" else []
    return bash(LAYER_CACHE, *arguments, *decoder, cwd=tmp_path, env=env, check=False)


@pytest.mark.parametrize("thin", [False, True], ids=["runner-checkout", "explicit-artifact"])
def test_layer_cache_resolve_fetches_manifest_computes_digest_and_hides_canary(
    tmp_path: Path,
    thin: bool,
    monkeypatch: pytest.MonkeyPatch,
    cache_decoder_artifact: Path,
    request: pytest.FixtureRequest,
) -> None:
    if thin:
        infra = request.getfixturevalue("thin_image_tools")
        monkeypatch.setattr(
            __name__ + ".LAYER_CACHE", infra / "tools/internal/images/layer-cache.sh"
        )
        monkeypatch.setenv("KEROACK_TEST_CACHE_DECODER", str(cache_decoder_artifact))
    env, curl_log, scratch_root, digest, canary_raw, canary_b64 = setup_layer_cache_probe(tmp_path)
    env = jq_windows_stdout(tmp_path, env)
    tag_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'a' * 64}"
    result = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert os.name == "nt" or (tmp_path / "jq text output/translated").is_file()
    assert result.returncode == 0, result.stderr
    assert result.stdout.strip()
    assert json.loads(result.stdout) == {
        "status": "resolved",
        "requested": tag_ref,
        "digest": digest,
    }
    assert result.stderr == ""
    assert canary_raw not in result.stdout + result.stderr
    assert canary_b64 not in result.stdout + result.stderr
    records = json.loads(curl_log.read_text(encoding="utf-8"))
    assert len(records) == 1
    row = records[0]
    assert row["args"][:2] == ["-q", "--config"]
    assert row["args"][2] == "-"
    assert "--max-redirs" in row["args"]
    assert row["args"][row["args"].index("--max-redirs") + 1] == "0"
    assert row["args"][row["args"].index("--proto") + 1] == "=https"
    for flag in ("--connect-timeout", "--max-time"):
        assert float(row["args"][row["args"].index(flag) + 1]) > 0
    assert not {"--retry", "--location", "-L", "--insecure", "-k"}.intersection(row["args"])
    manifest_url = (
        "https://registry.example.invalid/v2/build-cache/org/repo/api/manifests/"
        f"cache-v2-{'a' * 64}"
    )
    assert row["args"][-1] == manifest_url
    assert f"Authorization: Basic {canary_b64}" in row["stdin"]
    assert all(canary_b64 not in a and canary_raw not in a for a in row["args"])
    assert row["sslkeylogfile"] is None
    assert row["work_mode"] == 0o700
    assert row["config_mode"] == 0o600
    assert not [p for p in scratch_root.rglob("*") if p != scratch_root / "infra"]


def test_layer_cache_resolve_accepts_oci_index_and_header_trailing_ows_and_cacert(
    tmp_path: Path,
) -> None:
    index_body = json.dumps(
        {
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.index.v1+json",
            "manifests": [CACHE_LAYER_DESCRIPTOR, CACHE_CONFIG_DESCRIPTOR],
        }
    )
    digest = "sha256:" + hashlib.sha256(index_body.encode("utf-8")).hexdigest()
    cacert = tmp_path / "harbor-ca.crt"
    cacert.write_text("-----BEGIN CERTIFICATE-----\n", encoding="utf-8")
    env, curl_log, _, resolved_digest, _, _ = setup_layer_cache_probe(
        tmp_path, body=index_body, header_digest=f"{digest}  "
    )
    tag_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'b' * 64}"
    result = run_layer_cache(tmp_path, "resolve", "--cacert", cacert.name, tag_ref, env=env)
    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout)["digest"] == resolved_digest
    row = json.loads(curl_log.read_text(encoding="utf-8"))[0]
    assert "--cacert" in row["args"]
    assert Path(row["args"][row["args"].index("--cacert") + 1]).resolve() == cacert.resolve()


@pytest.mark.parametrize(
    "errors",
    [
        [{"code": "MANIFEST_UNKNOWN"}],
        [{"code": "NAME_UNKNOWN"}],
        [{"code": "NOT_FOUND"}],
        [{"code": "NAME_UNKNOWN"}, {"code": "MANIFEST_UNKNOWN"}],
    ],
)
def test_layer_cache_resolve_classifies_structured_404_as_cold_miss(
    tmp_path: Path, errors: list[dict[str, str]]
) -> None:
    env, curl_log, scratch_root, _, canary_raw, canary_b64 = setup_layer_cache_probe(
        tmp_path, status=404, body=json.dumps({"errors": errors}), header_digest=""
    )
    tag_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'c' * 64}"
    result = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert result.returncode == 0, result.stderr
    assert json.loads(result.stdout) == {"status": "cold", "requested": tag_ref, "digest": None}
    assert f"layer-cache: cold miss for {tag_ref}" in result.stderr
    assert canary_raw not in result.stdout + result.stderr
    assert canary_b64 not in result.stdout + result.stderr
    assert len(json.loads(curl_log.read_text(encoding="utf-8"))) == 1
    assert not [p for p in scratch_root.rglob("*") if p != scratch_root / "infra"]


@pytest.mark.parametrize(
    ("case", "kwargs"),
    [
        ("text-404", {"status": 404, "body": "not found"}),
        ("empty-errors-404", {"status": 404, "body": '{"errors":[]}'}),
        (
            "unauthorized-errors-404",
            {"status": 404, "body": '{"errors":[{"code":"UNAUTHORIZED"}]}'},
        ),
        (
            "mixed-errors-404",
            {"status": 404, "body": '{"errors":[{"code":"MANIFEST_UNKNOWN"},{"code":"DENIED"}]}'},
        ),
        ("http-401", {"status": 401, "body": '{"errors":[{"code":"UNAUTHORIZED"}]}'}),
        ("http-401-unknown", {"status": 401, "body": '{"errors":[{"code":"NAME_UNKNOWN"}]}'}),
        ("http-302", {"status": 302, "body": ""}),
        ("http-500", {"status": 500, "body": "oops"}),
        ("curl-tls-failure", {"exit_code": 60, "body": ""}),
        ("curl-partial-body", {"exit_code": 18}),
        ("bad-manifest-json", {"status": 200, "body": "<html>ok</html>"}),
        (
            "non-v2-manifest",
            {
                "status": 200,
                "body": '{"schemaVersion":1,"manifests":[{"digest":"sha256:' + "a" * 64 + '"}]}',
            },
        ),
        ("empty-manifests-index", {"status": 200, "body": '{"schemaVersion":2,"manifests":[]}'}),
        (
            "config-digest-with-line-ending",
            {
                "body": json.dumps(
                    {
                        "schemaVersion": 2,
                        "config": {
                            **CACHE_CONFIG_DESCRIPTOR,
                            "digest": "sha256:" + "a" * 64 + "\n",
                        },
                        "layers": [],
                    }
                )
            },
        ),
        (
            "index-digest-with-line-ending",
            {
                "body": json.dumps(
                    {
                        "schemaVersion": 2,
                        "manifests": [
                            {**CACHE_LAYER_DESCRIPTOR, "digest": "sha256:" + "a" * 64 + "\n"}
                        ],
                    }
                )
            },
        ),
        (
            "malformed-layer-descriptor",
            {
                "body": json.dumps(
                    {
                        "schemaVersion": 2,
                        "config": CACHE_CONFIG_DESCRIPTOR,
                        "layers": [
                            {**CACHE_LAYER_DESCRIPTOR, "digest": "sha256:" + "b" * 64 + "\n"}
                        ],
                    }
                )
            },
        ),
        (
            "mixed-manifest-and-index",
            {
                "body": json.dumps(
                    {
                        "schemaVersion": 2,
                        "config": CACHE_CONFIG_DESCRIPTOR,
                        "layers": [],
                        "manifests": [CACHE_LAYER_DESCRIPTOR],
                    }
                )
            },
        ),
        ("header-digest-mismatch", {"status": 200, "header_digest": "sha256:" + "0" * 64}),
        (
            "mixed-case-header-digest-mismatch",
            {"header_name": "dOCkEr-coNTent-dIGeST", "header_digest": "sha256:" + "0" * 64},
        ),
    ],
)
def test_layer_cache_resolve_refuses_ambiguous_or_error_probe_responses(
    tmp_path: Path, case: str, kwargs: dict
) -> None:
    env, _, _, _, _, _ = setup_layer_cache_probe(tmp_path)
    tag_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'d' * 64}"
    control = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert control.returncode == 0, control.stderr
    env, _, scratch_root, _, canary_raw, canary_b64 = setup_layer_cache_probe(tmp_path, **kwargs)
    if case == "mixed-case-header-digest-mismatch":
        env["POSIXLY_CORRECT"] = "1"
    result = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert result.returncode != 0, case
    assert result.stdout == ""
    assert canary_raw not in result.stderr
    assert canary_b64 not in result.stderr
    assert not [p for p in scratch_root.rglob("*") if p != scratch_root / "infra"]


@pytest.mark.parametrize(
    ("case", "config_data"),
    [
        (
            "wrong-authority",
            {"auths": {"other.example.invalid": {"auth": base64.b64encode(b"u:p").decode()}}},
        ),
        (
            "substring-authority",
            {
                "auths": {
                    "registry.example.invalid/sub": {"auth": base64.b64encode(b"u:p").decode()}
                }
            },
        ),
        (
            "cred-helper-active",
            {
                "credHelpers": {"registry.example.invalid": "ecr-login"},
                "auths": {"registry.example.invalid": {"auth": base64.b64encode(b"u:p").decode()}},
            },
        ),
        (
            "creds-store-no-override",
            {
                "credsStore": "desktop",
                "auths": {"registry.example.invalid": {"auth": base64.b64encode(b"u:p").decode()}},
            },
        ),
        (
            "identity-token",
            {
                "auths": {
                    "registry.example.invalid": {
                        "auth": base64.b64encode(b"u:p").decode(),
                        "identitytoken": "tok",
                    }
                }
            },
        ),
        (
            "registry-token",
            {
                "auths": {
                    "registry.example.invalid": {
                        "auth": base64.b64encode(b"u:p").decode(),
                        "registrytoken": "tok",
                    }
                }
            },
        ),
        ("invalid-base64", {"auths": {"registry.example.invalid": {"auth": "not*base64"}}}),
        ("noncanonical-base64", {"auths": {"registry.example.invalid": {"auth": "dTpwYR=="}}}),
        (
            "missing-colon",
            {
                "auths": {
                    "registry.example.invalid": {"auth": base64.b64encode(b"useronly").decode()}
                }
            },
        ),
        (
            "empty-pass",
            {"auths": {"registry.example.invalid": {"auth": base64.b64encode(b"user:").decode()}}},
        ),
        (
            "empty-user",
            {"auths": {"registry.example.invalid": {"auth": base64.b64encode(b":pass").decode()}}},
        ),
        (
            "control-char",
            {
                "auths": {
                    "registry.example.invalid": {"auth": base64.b64encode(b"user:pa\nss").decode()}
                }
            },
        ),
        (
            "nul-char",
            {
                "auths": {
                    "registry.example.invalid": {
                        "auth": base64.b64encode(b"user:pa\x00ss").decode()
                    }
                }
            },
        ),
        ("malformed-json", "{bad-json"),
    ],
)
def test_layer_cache_resolve_refuses_invalid_or_helper_docker_config_before_curl(
    tmp_path: Path, case: str, config_data: dict | str
) -> None:
    env, _, _, _, _, _ = setup_layer_cache_probe(tmp_path)
    tag_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'e' * 64}"
    control = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert control.returncode == 0, control.stderr
    env, curl_log, scratch_root, _, _, _ = setup_layer_cache_probe(
        tmp_path, config_data=config_data
    )
    result = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert result.returncode != 0, case
    assert "missing or malformed auth" in result.stderr
    assert "jq:" not in result.stderr
    assert result.stdout == ""
    assert len(json.loads(curl_log.read_text())) == 1
    assert not [p for p in scratch_root.rglob("*") if p != scratch_root / "infra"]


@pytest.mark.parametrize(
    "document",
    [
        '{"auths":{"REG":{"auth":"dTpw"}},"CredsStore":"fixture"}',
        '{"auths":{"REG":{"auth":"dTpw","IdentityToken":"synthetic"}}}',
        '{"auths":{"REG":{"auth":"dTpw","identitytoken":false}}}',
        '{"auths":{"REG":{"auth":"dTpw","auth":"dTpw"}}}',
        '{"auths":{"other.example.invalid":{"auth":"dTpw"}},"auths":{"REG":{"auth":"dTpw"}}}',
        '{"auths":{"REG":{"auth":"dTpw"}},"credHelpers":{"REG":"fixture","REG":""}}',
        '{"auths":{"REG":{"auth":"dTpw"}},"credHelpers":{"REG":""},"credsStore":false}',
    ],
)
def test_layer_cache_refuses_ambiguous_wire_credential_controls(
    tmp_path: Path, document: str
) -> None:
    authority = "registry.example.invalid"
    env, curl_log, _, _, _, _ = setup_layer_cache_probe(
        tmp_path, config_data=document.replace('"REG"', json.dumps(authority))
    )
    result = run_layer_cache(tmp_path, "resolve", f"{authority}/cache/target:tag", env=env)
    assert result.returncode != 0
    assert "missing or malformed auth" in result.stderr
    assert not curl_log.exists()


def test_layer_cache_resolve_allows_creds_store_with_empty_cred_helper_override_and_rejects_symlink(
    tmp_path: Path,
) -> None:
    token = base64.b64encode(b"cache-robot:secret").decode()
    env, curl_log, _, digest, _, _ = setup_layer_cache_probe(
        tmp_path,
        config_data={
            "credsStore": "desktop",
            "credHelpers": {"registry.example.invalid": ""},
            "auths": {"registry.example.invalid": {"auth": token}},
        },
    )
    tag_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'f' * 64}"
    ok = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert ok.returncode == 0, ok.stderr
    assert json.loads(ok.stdout)["digest"] == digest

    real_cfg = Path(env["DOCKER_CONFIG"]) / "real.json"
    (Path(env["DOCKER_CONFIG"]) / "config.json").rename(real_cfg)
    (Path(env["DOCKER_CONFIG"]) / "config.json").symlink_to(real_cfg)
    refused = run_layer_cache(tmp_path, "resolve", tag_ref, env=env)
    assert refused.returncode != 0
    assert len(json.loads(curl_log.read_text(encoding="utf-8"))) == 1


def test_layer_cache_resolve_loopback_switch_allows_only_loopback_http(tmp_path: Path) -> None:
    token = base64.b64encode(b"fixture:fake-password").decode()
    env, curl_log, _, digest, _, _ = setup_layer_cache_probe(
        tmp_path,
        authority="127.0.0.1:5000",
        config_data={
            "auths": {
                "127.0.0.1:5000": {"auth": token},
                "registry.example.invalid": {"auth": token},
            }
        },
    )
    local_ref = f"127.0.0.1:5000/build-cache/org/repo/api:cache-v2-{'a' * 64}"
    env.update(http_proxy="http://proxy.example.invalid:3128", no_proxy="")
    ok = run_layer_cache(tmp_path, "resolve", "--allow-http-loopback", local_ref, env=env)
    assert ok.returncode == 0, ok.stderr
    assert json.loads(ok.stdout)["digest"] == digest
    row = json.loads(curl_log.read_text(encoding="utf-8"))[0]
    assert row["args"][row["args"].index("--proto") + 1] == "=http"
    assert ("--noproxy", "*") in zip(row["args"], row["args"][1:], strict=False)
    remote_ref = f"registry.example.invalid/build-cache/org/repo/api:cache-v2-{'a' * 64}"
    refused = run_layer_cache(tmp_path, "resolve", "--allow-http-loopback", remote_ref, env=env)
    assert refused.returncode != 0
    assert "localhost or 127.0.0.1" in refused.stderr
    assert len(json.loads(curl_log.read_text())) == 1


def test_layer_cache_resolve_hides_fake_canaries_from_trace_and_exported_environment(
    tmp_path: Path,
) -> None:
    assert BASH is not None
    env, curl_log, _, _, raw, encoded = setup_layer_cache_probe(tmp_path)
    # This subprocess receives only the fake environment, so recording it reads no live secret.
    result = subprocess.run(
        [
            BASH,
            "-x",
            posix(LAYER_CACHE),
            "resolve",
            "registry.example.invalid/p/api:main",
            *cache_decoder_options(),
        ],
        cwd=tmp_path,
        env={**env, "FAKE_CURL_CAPTURE_ENV": "1"},
        capture_output=True,
        text=True,
        check=False,
    )
    assert result.returncode == 0, result.stderr
    assert "Authorization: Basic" not in result.stderr
    record = json.loads(curl_log.read_text())[0]
    for canary in (raw, encoded):
        assert canary not in result.stdout + result.stderr
        assert canary not in json.dumps(record["environment"])
        assert canary not in json.dumps(record["args"])


def test_layer_cache_resolve_cleans_private_scratch_on_interruption(tmp_path: Path) -> None:
    env, curl_log, scratch, _, _, _ = setup_layer_cache_probe(tmp_path)
    curl = tmp_path / "tools/curl"
    recorder = curl.with_suffix(".py")
    curl.rename(recorder)
    make_executable(
        curl,
        f"""#!/bin/bash
set -euo pipefail
response="$(python {shlex.quote(posix(recorder))} "$@")"
interrupt_at_handoff
printf '%s' "$response"
""",
    )
    with interrupt_bash(
        LAYER_CACHE,
        "resolve",
        "registry.example.invalid/p/api:main",
        *cache_decoder_options(),
        cwd=tmp_path,
        env=env,
    ):
        (record,) = json.loads(curl_log.read_text())
        work = Path(record["args"][record["args"].index("--output") + 1]).parent
        assert work.resolve().parent == (scratch / "infra").resolve()
        assert work.is_dir()
        assert (work / "cfg").is_file()
        assert (record["work_mode"], record["config_mode"]) == (0o700, 0o600)
    assert not work.exists()
    assert not [p for p in scratch.rglob("*") if p != scratch / "infra"]


DIGEST_CACHE_REF = f"registry.example.invalid/p/api@sha256:{'a' * 64}"


@pytest.mark.parametrize(
    ("expected", "native_exit", "log_text", "accepted", "reason"),
    [
        (
            [DIGEST_CACHE_REF],
            0,
            (
                f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
                "#4 inferred cache manifest type: application/vnd.oci.image.manifest.v1+json done\n"
                "#8 [internal] load build definition\n#8 DONE 0.0s\n"
                f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
                "#4 DONE 0.0s\n"
                "#9 exporting to oci image format\n#9 DONE 0.1s\n"
            ),
            True,
            "accepted",
        ),
        ([], 0, "#1 [internal] load build definition\n#1 DONE 0.0s\n", True, "accepted"),
        (
            [DIGEST_CACHE_REF],
            0,
            (
                f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
                "#4 inferred cache manifest type: application/vnd.oci.image.manifest.v1+json done\n"
                "#4 ERROR: httpReadSeeker: failed open: secret canary must not copy\n"
                "#8 exporting to oci image format\n#8 DONE 0.1s\n"
            ),
            False,
            "cache-import-error",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 CANCELED\n",
            False,
            "cache-import-error",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE 0.0s\n#4 ERROR: late\n",
            False,
            "cache-import-error",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            "#6 [1/1] COPY input.txt /\n#6 CACHED\n#6 DONE 0.0s\n",
            False,
            "missing-import-observation",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 CACHED\n",
            False,
            "missing-import-observation",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE rubbish\n",
            False,
            "missing-import-observation",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 [1/1] mut\n#4 DONE 0.0s\n",
            False,
            "changed-vertex-identity",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            (
                f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
                "#4 DONE 0.0s\n"
                f"#5 importing cache manifest from {DIGEST_CACHE_REF}\n"
                "#5 DONE 0.0s\n"
            ),
            False,
            "duplicate-import-observation",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE 0.0s\n",
            False,
            "changed-vertex-identity",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
            "#8 [internal] load build definition\n#8 DONE 0.0s\n"
            f"#4 importing cache manifest from {DIGEST_CACHE_REF.replace('/api@', '/worker@')}\n"
            "#4 DONE 0.0s\n",
            False,
            "changed-vertex-identity",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE 0.0s\n"
            "#8 [internal] load build definition\n#8 DONE 0.0s\n"
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE 0.0s\n",
            False,
            "changed-vertex-identity",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            (
                "#4 importing cache manifest from registry.example.invalid/p/api:cache-v2-tag\n"
                "#4 DONE 0.0s\n"
            ),
            False,
            "unexpected-import",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            f"#5 DONE 0.0s\n#4 importing cache manifest from {DIGEST_CACHE_REF}\n",
            False,
            "missing-import-observation",
        ),
        ([], 0, "#8 CANCELED\n#8 DONE 0.0s\n", False, "progress-error"),
        (
            [],
            0,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE\n",
            False,
            "unexpected-import",
        ),
        (
            [DIGEST_CACHE_REF],
            0,
            (
                f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n"
                "#4 DONE 0.0s\n#8 ERROR writing cache export\n"
            ),
            False,
            "progress-error",
        ),
        (
            [DIGEST_CACHE_REF],
            17,
            f"#4 importing cache manifest from {DIGEST_CACHE_REF}\n#4 DONE 0.0s\n",
            False,
            "native-error",
        ),
    ],
)
def test_layer_cache_check_progress_judges_import_completion_and_vertex_errors(
    tmp_path: Path,
    expected: list[str],
    native_exit: int,
    log_text: str,
    accepted: bool,
    reason: str,
) -> None:
    log_path = tmp_path / "progress.log"
    if not accepted:
        log_path.write_text(
            "".join(
                f"#{i} importing cache manifest from {ref}\n#{i} DONE 0.0s\n"
                for i, ref in enumerate(expected, 1)
            ),
            encoding="utf-8",
        )
        control = run_layer_cache(tmp_path, "check-progress", str(log_path), "0", *expected)
        assert control.returncode == 0, control.stderr
    log_path.write_text(log_text, encoding="utf-8")
    result = run_layer_cache(tmp_path, "check-progress", str(log_path), str(native_exit), *expected)
    assert (result.returncode == 0) is accepted, result.stderr
    payload = json.loads(result.stdout)
    assert payload["accepted"] is accepted
    assert payload["reason"] == reason
    assert payload["native_exit"] == native_exit
    assert payload["expected_imports"] == expected
    if accepted and expected:
        assert payload["observed_imports"] == [
            {"reference": expected[0], "vertices": ["4"], "completed": True, "failed": False}
        ]
    if reason == "cache-import-error":
        assert payload["observed_imports"][0]["completed"] is False
        assert payload["observed_imports"][0]["failed"] is True
        assert payload["failed_vertices"] == ["4"]
    if reason == "progress-error":
        assert payload["failed_vertices"] == ["8"]
    assert "httpReadSeeker" not in result.stdout
    assert "secret canary must not copy" not in result.stdout
    assert "writing cache export" not in result.stdout


@pytest.mark.parametrize("use_mawk", [False, True], ids=["default-awk", "mawk"])
def test_layer_cache_check_progress_records_each_completed_digest_import(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, use_mawk: bool
) -> None:
    if use_mawk:
        mawk = shutil.which("mawk")
        if mawk is None:
            pytest.skip("mawk is not installed")
        make_executable(
            tmp_path / "awk", f'#!/bin/sh\nexec {shlex.quote(posix(Path(mawk)))} "$@"\n'
        )
        monkeypatch.setenv("PATH", str(tmp_path), prepend=os.pathsep)
    other = DIGEST_CACHE_REF.replace("/api@", "/worker@")
    log_path = tmp_path / "progress.log"
    log_path.write_text(
        f"#7 importing cache manifest from {DIGEST_CACHE_REF}\n"
        f"#3 importing cache manifest from {other}\n#7 DONE 0.1s\n#3 DONE\n"
    )
    result = run_layer_cache(
        tmp_path, "check-progress", str(log_path), "0", DIGEST_CACHE_REF, other
    )
    assert result.returncode == 0, result.stderr or result.stdout
    assert json.loads(result.stdout) == {
        "accepted": True,
        "reason": "accepted",
        "native_exit": 0,
        "expected_imports": [DIGEST_CACHE_REF, other],
        "observed_imports": [
            {"reference": DIGEST_CACHE_REF, "vertices": ["7"], "completed": True, "failed": False},
            {"reference": other, "vertices": ["3"], "completed": True, "failed": False},
        ],
        "unexpected_imports": [],
        "failed_vertices": [],
    }


def test_layer_cache_main_dispatches_help_and_rejects_bad_subcommand_or_tag_expected(
    tmp_path: Path,
) -> None:
    help_res = run_layer_cache(tmp_path, "--help")
    assert help_res.returncode == 0
    assert "resolve" in help_res.stdout
    assert "check-progress" in help_res.stdout
    bad_cmd = run_layer_cache(tmp_path, "unknown")
    assert bad_cmd.returncode != 0
    log_path = tmp_path / "progress.log"
    log_path.write_text("", encoding="utf-8")
    bad_exp = run_layer_cache(
        tmp_path, "check-progress", str(log_path), "0", "registry.example.invalid/p/api:tag"
    )
    assert bad_exp.returncode != 0
