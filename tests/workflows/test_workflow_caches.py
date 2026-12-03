import hashlib
import json
import os
import re
import subprocess
from pathlib import Path
from typing import Any

import pytest
import yaml

from conftest import (
    REPOSITORY_ROOT,
    bash,
    git,
    initialize_repository,
    make_executable,
    parse_github_output,
)

IMAGES_ACTION = REPOSITORY_ROOT / ".github/actions/images"
BUILD_IMAGES = REPOSITORY_ROOT / "tools/cmd/images/build.sh"
TOOLCHAIN = json.loads(
    (REPOSITORY_ROOT / "tools/internal/images/toolchain.json").read_text(encoding="utf-8")
)


def named_steps() -> dict[str, dict[str, Any]]:
    action = yaml.safe_load((IMAGES_ACTION / "action.yaml").read_text(encoding="utf-8"))
    return {step["name"]: step for step in action["runs"]["steps"]}


def test_images_action_provisions_only_for_docker_and_logs_in_nowhere() -> None:
    steps = named_steps()
    names = list(steps)
    assert names.index("Check the pin and read the descriptor") < names.index(
        "Provision the image tools"
    )
    # Docker, and so its tools, serve local CI alone; the estate's runners bring their own.
    docker = "steps.prepare.outputs.present == 'true' && steps.prepare.outputs.client == 'docker'"
    for name in names[names.index("Provision the image tools") : -1]:
        assert steps[name]["if"] == docker, name
    assert (
        steps["Build the declared images"]["if"]
        == "steps.prepare.outputs.present == 'true' && steps.prepare.outputs.changed != 'false'"
    )
    assert steps["Provision the image tools"]["env"] == {
        "CAPABILITIES": "bash docker git jq",
        "ELEVATION": "${{ inputs.elevation }}",
    }
    # The action holds no registry credential, and no step logs in.
    action = (IMAGES_ACTION / "action.yaml").read_text(encoding="utf-8")
    assert not re.search("login|password|secret", action, re.IGNORECASE)
    assert not any("nerdctl" in name.lower() for name in names)


def prepare_images(
    consumer: Path, output: Path, environment: dict[str, str]
) -> subprocess.CompletedProcess[str]:
    """Runs the images action's prepare step in a committed consumer, as a local action."""
    return bash(
        IMAGES_ACTION / "prepare.sh",
        cwd=consumer,
        check=False,
        env={
            "ACT": "",
            "ACTION_REF": "",
            "KEROACK_LOCAL_IMAGE_REPOSITORY": "",
            "GITHUB_EVENT_NAME": "push",
            "GITHUB_REF": "refs/heads/main",
            "GITHUB_ACTION_PATH": str(IMAGES_ACTION),
            "GITHUB_OUTPUT": str(output),
            **environment,
        },
    )


def prepare_policy(
    tmp_path: Path, environment: dict[str, str], files: dict[str, str] | None = None
) -> tuple[subprocess.CompletedProcess[str], Path]:
    """Runs the images action's prepare step in a repository with no descriptor unless given."""
    initialize_repository(tmp_path / "consumer", files)
    output = tmp_path / "github-output.txt"
    return prepare_images(tmp_path / "consumer", output, environment), output


def image_descriptor(*names: str) -> str:
    return json.dumps(
        {
            "schema": 1,
            "bake_file": "docker-bake.json",
            "images": {
                name: {"repository": f"registry.invalid/team/{name}", "build_paths": [name]}
                for name in names
            },
        }
    )


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("pinned", "reference", "gitlink"),
    [
        (True, "b" * 40, "a" * 40),
        (True, "a" * 40, None),
        (True, "", None),
        (False, "a" * 40, "none"),
        # The ref as the workflow wrote it must be the gitlink itself, not a name that resolves
        # to it.
        (True, "a" * 12, "a" * 40),
        (True, "A" * 40, "a" * 40),
        (True, "main", "a" * 40),
    ],
    ids=[
        "another pin",
        "its gitlink",
        "a local action",
        "no gitlink",
        "its short form",
        "its upper case",
        "a branch",
    ],
)
def test_the_action_runs_only_at_the_gitlink_it_is_pinned_to(
    tmp_path: Path, pinned: bool, reference: str, gitlink: str | None
) -> None:
    consumer = tmp_path / "consumer"
    initialize_repository(consumer, {".keroack/images.json": image_descriptor("api")})
    if pinned:
        cacheinfo = "160000," + "a" * 40 + ",third_party/keroack/infra"
        # Recorded in the index alone: the gitlink's checkout is not the action's to read.
        git(consumer, "update-index", "--add", "--cacheinfo", cacheinfo)
        git(consumer, "commit", "-q", "-m", "pin Infra")
    result = prepare_images(consumer, tmp_path / "output", {"ACTION_REF": reference})
    if gitlink is None:
        assert result.returncode == 0, result.stderr
        return
    assert result.returncode == 1
    assert (
        f"error: the workflow pins Infra at {reference}, and this checkout's gitlink is "
        f"{gitlink}: pin the action to the gitlink"
    ) in result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("act", "images", "targets", "client", "expected_targets"),
    [
        ("", ("api",), "", "remote", "api"),
        ("true", ("api",), "", "docker", "api"),
        ("", ("api", "worker"), "", "remote", "api worker"),
        ("true", ("api", "worker"), "", "docker", "api worker"),
        ("", ("core", "automation", "browser"), "core automation", "remote", "automation core"),
        ("", ("core", "automation", "browser"), "browser", "remote", "browser"),
    ],
)
def test_outside_act_the_action_exports_declared_images_and_publishes_nothing(
    tmp_path: Path,
    act: str,
    images: tuple[str, ...],
    targets: str,
    client: str,
    expected_targets: str,
) -> None:
    descriptor = {".keroack/images.json": image_descriptor(*images)}
    result, output = prepare_policy(tmp_path, {"ACT": act, "TARGETS": targets}, descriptor)
    assert result.returncode == 0, result.stderr
    outputs = parse_github_output(output)
    assert outputs.get("client") == client
    assert outputs.get("targets") == expected_targets
    assert not {"policy", "publish", "host"} & outputs.keys()


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("targets", "expected_error"),
    [
        ("missing", "unknown image target: missing"),
        ("api api", "duplicate image target: api"),
        ("../escape", "invalid image target: ../escape"),
        ("api\nworker", "targets cannot contain CR or LF"),
    ],
    ids=["unknown", "duplicate", "invalid", "newline"],
)
def test_prepare_rejects_invalid_target_selection(
    tmp_path: Path, targets: str, expected_error: str
) -> None:
    descriptor = {".keroack/images.json": image_descriptor("api", "worker")}
    result, output = prepare_policy(tmp_path, {"ACT": "", "TARGETS": targets}, descriptor)
    assert result.returncode != 0
    assert expected_error in result.stderr
    assert not output.exists() or "present" not in parse_github_output(output)


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("act", "targets", "accepted"),
    [
        ("true", "browser", True),
        ("true", "core", False),
        ("true", "", False),
        ("", "", True),
        ("", "core browser", True),
    ],
    ids=["act-single-subset", "act-dual-subset", "act-all-with-dual", "remote-all", "remote-mixed"],
)
def test_prepare_checks_dual_platform_requirement_against_selected_targets(
    tmp_path: Path, act: str, targets: str, accepted: bool
) -> None:
    descriptor = {
        ".keroack/images.json": json.dumps(
            {
                "schema": 1,
                "bake_file": "docker-bake.json",
                "images": {
                    "core": {
                        "repository": "registry.invalid/team/core",
                        "build_paths": ["core"],
                        "platforms": ["linux/amd64", "linux/arm64"],
                    },
                    "browser": {
                        "repository": "registry.invalid/team/browser",
                        "build_paths": ["browser"],
                    },
                },
            }
        )
    }
    result, output = prepare_policy(tmp_path, {"ACT": act, "TARGETS": targets}, descriptor)
    assert (result.returncode == 0) is accepted, result.stderr
    if not accepted:
        assert "requires the remote OCI exporter" in result.stderr
        assert "present" not in parse_github_output(output)
    else:
        outputs = parse_github_output(output)
        assert outputs["present"] == "true"


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("act", "repository", "accepted"),
    [
        ("true", "", True),
        ("true", "keroack.invalid/act/" + "a" * 64, False),
        ("true", "keroack.invalid/act/" + "a" * 32, True),
        ("true", "registry.invalid/team/" + "a" * 32, False),
        ("", "keroack.invalid/act/" + "a" * 32, False),
    ],
)
def test_local_image_policy_requires_the_namespace_local_ci_names(
    tmp_path: Path, act: str, repository: str, accepted: bool
) -> None:
    result, output = prepare_policy(
        tmp_path, {"ACT": act, "KEROACK_LOCAL_IMAGE_REPOSITORY": repository}
    )
    assert (result.returncode == 0) is accepted, result.stderr
    if not accepted:
        assert not output.exists()
        return
    if not repository:
        # A bare act names none: the checkout's own namespace comes from its Git directory.
        common = (tmp_path / "consumer/.git").resolve()
        digest = hashlib.sha256(f"keroack-act-repository:{common}".encode()).hexdigest()
        repository = f"keroack.invalid/act/{digest[:32]}"
    assert parse_github_output(output) == {
        "client": "docker",
        "repository": repository,
        "present": "false",
    }


def cache_reference(git_ref: str) -> str:
    digest = hashlib.sha256(f"api:{git_ref}".encode()).hexdigest()
    return f"registry.invalid/team/api:cache-v2-{digest}"


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("git_ref", "publish"),
    [
        ("refs/heads/main", "true"),
        ("refs/tags/v1.2.3", "true"),
        ("refs/heads/feature/example", "false"),
    ],
)
def test_registry_cache_policy_is_owned_by_the_shared_build_cli(
    tmp_path: Path, git_ref: str, publish: str
) -> None:
    repository = tmp_path / "consumer with spaces"
    initialize_repository(
        repository,
        {
            ".keroack/images.json": json.dumps(
                {
                    "schema": 1,
                    "bake_file": "docker-bake.json",
                    "images": {
                        "api": {
                            "repository": "registry.invalid/team/api",
                            "build_paths": ["service"],
                        }
                    },
                }
            ),
            "docker-bake.json": json.dumps(
                {"target": {"api": {"context": "service", "dockerfile": "Dockerfile"}}}
            ),
            "service/Dockerfile": "FROM scratch\nCOPY payload.txt /payload.txt\n",
            "service/payload.txt": "fixture\n",
            "version.txt": "v1.2.3\n",
        },
    )
    binaries = tmp_path / "fake tools"
    binaries.mkdir()
    make_executable(
        binaries / "docker",
        """#!/usr/bin/env python
import json
import os
import sys
from pathlib import Path

args = sys.argv[1:]
record = {"arguments": args}
log = Path(os.environ["CACHE_DOCKER_LOG"])
state = Path(os.environ["CACHE_DOCKER_STATE"])

def finish(code=0):
    with log.open("a", encoding="utf-8") as stream:
        stream.write(json.dumps(record) + "\\n")
    raise SystemExit(code)

if args[:2] == ["buildx", "version"]:
    print("github.com/docker/buildx v" + os.environ["CACHE_BUILDX"] + " fixture")
elif args[:2] == ["buildx", "bake"]:
    recipe = json.loads(Path(args[args.index("--file") + 1]).read_text())
    if "--print" in args:
        print(json.dumps(recipe))
    else:
        record["recipe"] = recipe
        name = args[-1]
        Path(args[args.index("--metadata-file") + 1]).write_text(
            json.dumps({name: {"containerimage.digest": "sha256:" + "a" * 64}})
        )
elif args[:3] == ["buildx", "imagetools", "inspect"]:
    if "--raw" in args:
        print("ERROR: " + args[-1].lower() + ": not found", file=sys.stderr)
        finish(1)
    if "--format" in args:
        print("sha256:" + "a" * 64)
elif args[:2] == ["buildx", "ls"]:
    if state.exists():
        builder = json.loads(state.read_text())
        print("|".join([builder["name"], "docker-container", "1", builder["name"] + "0",
                        builder["image"], builder["owner"]]))
elif args[:2] == ["buildx", "create"]:
    options = [args[index + 1] for index, value in enumerate(args) if value == "--driver-opt"]
    state.write_text(json.dumps({
        "name": args[args.index("--name") + 1],
        "image": next(value.removeprefix("image=") for value in options
                      if value.startswith("image=")),
        "owner": next(value.removeprefix("env.KEROACK_IMAGE_OWNER=") for value in options
                      if value.startswith("env.KEROACK_IMAGE_OWNER=")),
    }))
elif args[:2] == ["container", "inspect"]:
    print(os.environ["CACHE_BUILDKIT"])
elif args[:2] == ["buildx", "inspect"] or args[0] in ("tag", "push"):
    pass
else:
    print("unexpected docker operation", args, file=sys.stderr)
    finish(91)
finish()
""",
    )
    result = bash(
        BUILD_IMAGES,
        "build",
        "--repository-root",
        repository.as_posix(),
        "--git-ref",
        git_ref,
        "--policy",
        "registry",
        "--publish",
        publish,
        cwd=repository.parent,
        env={
            "CACHE_BUILDX": TOOLCHAIN["buildx"],
            "CACHE_BUILDKIT": TOOLCHAIN["buildkit"],
            "CACHE_DOCKER_LOG": str(tmp_path / "docker.jsonl"),
            "CACHE_DOCKER_STATE": str(tmp_path / "builder.json"),
            "PATH": f"{binaries}{os.pathsep}{os.environ['PATH']}",
        },
    )
    assert result.returncode == 0, result.stderr
    calls = [
        json.loads(line)
        for line in (tmp_path / "docker.jsonl").read_text(encoding="utf-8").splitlines()
    ]
    execution = next(call["recipe"] for call in calls if "recipe" in call)["target"]["api"]
    assert execution["platforms"] == ["linux/amd64"]
    current = cache_reference(git_ref)
    main = cache_reference("refs/heads/main")
    cache_from = execution["cache-from"]
    assert all(entry["type"] == "registry" for entry in cache_from)
    assert {entry["ref"] for entry in cache_from} == {current, main}
    assert len(cache_from) == len({current, main})
    assert execution["cache-to"] == (
        [
            {
                "type": "registry",
                "ref": current,
                "mode": "max",
                "compression": "zstd",
                "oci-mediatypes": "true",
                "force-compression": "true",
            }
        ]
        if publish == "true"
        else []
    )
