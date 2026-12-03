import hashlib
import json
import os
import re
import shutil
from pathlib import Path
from typing import Any

import pytest

from conftest import (
    GENERATED_STARTERS,
    HOST_ENGINE,
    REPOSITORY_ROOT,
    GeneratedFleet,
    bash,
    commit_all,
    git,
    isolated_create,
    make_executable,
    make_isolated_source,
    posix,
    read_json,
    read_text,
    read_toml,
    read_yaml,
    run,
    tree_digest,
    write_text,
)

# Each test renders whole projects: the heavy lane runs them after landing.
pytestmark = pytest.mark.heavy


@pytest.mark.parametrize("starter", GENERATED_STARTERS)
def test_rendered_workflows_reach_no_actions_cache(fleet: GeneratedFleet, starter: str) -> None:
    project = fleet.project(starter)
    infra = project / "third_party/keroack/infra"
    pin = git(project, "rev-parse", "HEAD:third_party/keroack/infra").stdout.strip()
    visited: set[Path] = set()

    def inspect(value: Any, repository: Path) -> None:
        if isinstance(value, list):
            for child in value:
                inspect(child, repository)
        elif isinstance(value, dict):
            for key, child in value.items():
                if key != "uses":
                    inspect(child, repository)
                    continue
                name, _, revision = child.partition("@")
                assert name.lower().split("/")[:2] != ["actions", "cache"], child
                if name.startswith("./"):
                    action = repository / name
                elif name.startswith("keroack/infra/"):
                    assert revision == pin, child
                    repository = infra
                    action = infra / name.removeprefix("keroack/infra/")
                else:
                    continue
                definition = next(action.glob("action.y*ml")) if action.is_dir() else action
                if definition not in visited:
                    visited.add(definition)
                    inspect(read_yaml(definition), repository)

    workflows = list((project / ".github/workflows").glob("*.y*ml"))
    assert workflows
    for workflow in workflows:
        inspect(read_yaml(workflow), project)
    assert infra / ".github/actions/lane/action.yaml" in visited


@pytest.mark.parametrize("starter", GENERATED_STARTERS)
def test_each_starter_renders_both_setup_stubs_as_they_are(
    fleet: GeneratedFleet, starter: str
) -> None:
    project = fleet.project(starter)
    for name in ("setup.sh", "setup.ps1"):
        template = REPOSITORY_ROOT / "scaffold" / "templates" / "base" / name
        assert (project / name).read_bytes() == template.read_bytes()


@pytest.mark.parametrize("name", ["setup.sh", "setup.ps1"])
def test_every_starters_setup_comes_from_one_source(name: str) -> None:
    templates = REPOSITORY_ROOT / "scaffold" / "templates"
    shared = templates / "base" / name
    content = read_text(shared)
    # The stub is the same in every consumer: the marker, the registry and the project's files
    # decide the rest.
    assert set(re.findall(r"__[A-Z][A-Z0-9_]*__", content)) == set()
    overriding = sorted(
        path.relative_to(templates).as_posix() for path in templates.rglob(name) if path != shared
    )
    assert overriding == []


def make_observed_setup_source(parent: Path) -> Path:
    source = make_isolated_source(parent)
    make_executable(
        source / "tools" / "cmd" / "project" / "setup.sh",
        """#!/bin/bash
set -euo pipefail
[[ "$1" == "$(cd -- "$SETUP_EXPECTED_ROOT" && pwd -P)" ]] || exit 91
shift
printf '%s\\0' "$@" > "$SETUP_ARGUMENTS_FILE"
exit 23
""",
    )
    (source / "fixture.txt").write_text("recorded fixture\n", encoding="utf-8")
    git(source, "add", "--all")
    git(source, "commit", "-q", "-m", "observe shared setup arguments")
    return source


@pytest.mark.parametrize("action", ["development", "plan", "verify"])
def test_rendered_setup_verifies_real_infra_before_forwarding_each_kind(
    tmp_path: Path, action: str
) -> None:
    source = make_observed_setup_source(tmp_path)
    arguments = (action, "--elevation", "never", "uv=/path with spaces", "")
    for starter in GENERATED_STARTERS:
        project = tmp_path / "projects with spaces" / starter
        isolated_create(source, project, starter)
        # setup.sh reads the recorded gitlink from HEAD, so the consumer
        # commits the scaffold before delegating to the shared runner.
        commit_all(project, "scaffold consumer")
        observed = tmp_path / f"{starter} arguments"
        result = bash(
            project / "setup.sh",
            *arguments,
            cwd=tmp_path,
            env={"SETUP_EXPECTED_ROOT": posix(project), "SETUP_ARGUMENTS_FILE": posix(observed)},
            check=False,
        )
        assert result.returncode == 23, result.stderr
        assert observed.read_bytes().split(b"\0")[:-1] == [
            value.encode("utf-8") for value in arguments
        ]


@pytest.mark.parametrize(
    ("state", "diagnostic"),
    [
        ("missing", "must be a regular, non-symlinked directory"),
        ("wrong-checkout", "is not checked out at its recorded gitlink"),
        ("dirty", "worktree is not clean"),
    ],
)
def test_rendered_setup_enforces_immutable_infra_trust(
    tmp_path: Path, state: str, diagnostic: str
) -> None:
    source = make_observed_setup_source(tmp_path)
    project = tmp_path / "consumer with spaces"
    isolated_create(source, project, "python-workspace")
    commit_all(project, "scaffold consumer")
    infra = project / "third_party" / "keroack" / "infra"
    observed = tmp_path / "shared runner arguments"
    env = {"SETUP_EXPECTED_ROOT": posix(project), "SETUP_ARGUMENTS_FILE": posix(observed)}
    baseline = bash(project / "setup.sh", "verify", cwd=tmp_path, env=env, check=False)
    assert baseline.returncode == 23, baseline.stderr
    observed.unlink()

    if state == "missing":
        infra.rename(tmp_path / "preserved uninitialized checkout")
    elif state == "wrong-checkout":
        git(infra, "commit", "-q", "--allow-empty", "-m", "unrecorded checkout commit")
    else:
        (infra / "fixture.txt").write_text("consumer patch\n", encoding="utf-8")
    before = tree_digest(project)

    result = bash(project / "setup.sh", "install", cwd=tmp_path, env=env, check=False)

    assert tree_digest(project) == before
    assert result.returncode != 0
    assert diagnostic in result.stderr
    assert not observed.exists()


def test_rendered_setup_runs_once_git_restores_its_infra(tmp_path: Path) -> None:
    source = make_observed_setup_source(tmp_path)
    project = tmp_path / "maintenance consumer with spaces"
    isolated_create(source, project, "python-workspace")
    commit_all(project, "scaffold consumer")
    infra = project / "third_party" / "keroack" / "infra"
    infra.rename(tmp_path / "preserved checkout")
    git(project, "config", "submodule.keroack/infra.url", posix(source))

    git(project, "submodule", "update", "--init", "--recursive")

    assert infra.is_dir()
    observed = tmp_path / "maintenance shared runner arguments"
    result = bash(
        project / "setup.sh",
        "refresh",
        cwd=tmp_path,
        env={"SETUP_EXPECTED_ROOT": posix(project), "SETUP_ARGUMENTS_FILE": posix(observed)},
        check=False,
    )
    assert result.returncode == 23, result.stderr
    assert observed.read_bytes() == b"refresh\0"


def temporary_leftovers(temporary: Path) -> list[Path]:
    """What a run left in its TMPDIR, apart from the emptied Infra temporary root."""
    root = temporary / "infra"
    remaining = [path for path in temporary.iterdir() if path != root]
    return remaining + (list(root.iterdir()) if root.is_dir() else [])


def test_template_preflight_rejects_corrupt_isolated_sources_without_destination_mutation(
    tmp_path: Path,
) -> None:
    base = make_isolated_source(tmp_path, "base source")
    cases = (
        ("missing-base", "source layer scaffold/templates/base is missing"),
        ("missing-toolchain", "source layer scaffold/templates/toolchain/python is missing"),
        ("missing-starter", "source layer scaffold/templates/starter/python-workspace is missing"),
        ("unknown-content-token", "contains unresolved token '__UNKNOWN_TOKEN__'"),
        ("unknown-path-token", "contains an unresolved token"),
        ("tokenized-nul", "contains tokens in a non-text file"),
        ("tokenized-invalid-utf8", "with tokens must be valid UTF-8 text"),
        ("duplicate-target", "template layer 'base' renders duplicate target"),
        ("casefold-target", "case-folded template collision"),
        ("prefix-target", "template file/directory-prefix collision"),
        ("casefold-prefix-target", "template file/directory-prefix collision"),
        ("reserved-managed-target", "collides with managed path '.gitmodules'"),
    )
    removed = {
        "missing-base": "base",
        "missing-toolchain": "toolchain/python",
        "missing-starter": "starter/python-workspace",
    }
    written = {
        "unknown-content-token": (("base/unknown.txt", b"__UNKNOWN_TOKEN__\n"),),
        "unknown-path-token": (("base/__UNKNOWN_TOKEN__.txt", b"unknown path token\n"),),
        "tokenized-nul": (("base/tokenized-nul.bin", b"__PROJECT_NAME__\0binary"),),
        "tokenized-invalid-utf8": (("base/tokenized-invalid.bin", b"__PROJECT_NAME__\xff"),),
        "duplicate-target": (
            ("base/__PROJECT_NAME__.txt", b"tokenized\n"),
            ("base/duplicate-target.txt", b"literal\n"),
        ),
        "casefold-target": (
            ("base/__PROJECT_NAME__.TXT", b"upper\n"),
            ("starter/python-workspace/casefold-target.txt", b"lower\n"),
        ),
        "prefix-target": (
            ("base/collision", b"file\n"),
            ("starter/python-workspace/collision/child", b"child\n"),
        ),
        "casefold-prefix-target": (
            ("base/Collision", b"file\n"),
            ("starter/python-workspace/collision/child", b"child\n"),
        ),
        "reserved-managed-target": (("base/.gitmodules", b"reserved\n"),),
    }
    (destinations := tmp_path / "destinations with spaces").mkdir()
    for case, diagnostic in cases:
        source = tmp_path / f"source {case}"
        git(tmp_path, "clone", "-q", "--no-local", posix(base), posix(source))
        templates = source / "scaffold" / "templates"
        if relative := removed.get(case):
            target = templates / relative
            if target.is_dir():
                shutil.rmtree(target)
            else:
                target.unlink()
        for relative, content in written.get(case, ()):
            path = templates / relative
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_bytes(content)
        git(source, "add", "--all")
        git(source, "commit", "-q", "-m", f"corrupt committed template: {case}")
        temporary = tmp_path / "temporary workspaces" / case
        temporary.mkdir(parents=True)
        destination = destinations / case
        result = isolated_create(
            source, destination, "python-workspace", env={"TMPDIR": posix(temporary)}, check=False
        )
        assert result.returncode != 0, case
        assert diagnostic in result.stderr, case
        assert not os.path.lexists(destination), case
        assert not temporary_leftovers(temporary), case
        assert not list(destinations.glob(".keroack-symlink-probe.*")), case


def test_layer_mapping_copies_token_free_binary_and_mode_without_invoking_sdks(
    tmp_path: Path,
) -> None:
    source = make_isolated_source(tmp_path)
    templates = source / "scaffold" / "templates"
    additions = {
        "base/layers/base.txt": b"base\n",
        "toolchain/dart/layers/dart.txt": b"dart toolchain\n",
        "toolchain/flutter/layers/profile.txt": b"flutter profile\n",
        "starter/flutter-app/layers/starter.txt": b"flutter starter\n",
        "base/layers/refined.txt": b"base refined\n",
        "toolchain/flutter/layers/refined.txt": b"profile refined\n",
        "starter/flutter-app/layers/refined.txt": b"starter refined\n",
        "toolchain/python/layers/wrong-profile.txt": b"wrong profile\n",
        "starter/dart-tui/layers/wrong-starter.txt": b"wrong starter\n",
    }
    for relative, content in additions.items():
        path = templates / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(content)
    binary = b"\0\xfftoken-free\r\n__not_a_renderer_token__\0"
    binary_relative = "scaffold/templates/base/assets/opaque.bin"
    binary_source = source / binary_relative
    binary_source.parent.mkdir()
    binary_source.write_bytes(binary)
    tokenized = source / "scaffold/templates/base/assets/tokenized.txt"
    tokenized.write_bytes(b"before\r\n__PROJECT_NAME__\r\nEOF")
    attributes = templates / "base/.gitattributes"
    write_text(attributes, read_text(attributes) + "assets/tokenized.txt -text\n")
    git(source, "add", "--all")
    git(source, "update-index", "--chmod=+x", "--", binary_relative)
    git(source, "commit", "-q", "-m", "layer and binary sentinels")
    fake_bin = tmp_path / "failing SDK commands"
    fake_bin.mkdir()
    for command in ("dart", "flutter"):
        make_executable(
            fake_bin / command, f"#!/bin/sh\necho '{command} was invoked' >&2\nexit 97\n"
        )
    temporary = tmp_path / "preflight temporary"
    temporary.mkdir()
    destination_parent = tmp_path / "destination parent with spaces"
    destination_parent.mkdir()
    destination = destination_parent / "intl"
    env = {"PATH": f"{fake_bin}{os.pathsep}{os.environ['PATH']}", "TMPDIR": posix(temporary)}
    isolated_create(source, destination, "flutter-app", env=env)
    assert {path.name: path.read_bytes() for path in (destination / "layers").iterdir()} == {
        "base.txt": b"base\n",
        "dart.txt": b"dart toolchain\n",
        "profile.txt": b"flutter profile\n",
        "starter.txt": b"flutter starter\n",
        "refined.txt": b"starter refined\n",
    }
    assert (destination / "assets" / "opaque.bin").read_bytes() == binary
    assert (destination / "assets" / "tokenized.txt").read_bytes() == b"before\r\nintl\r\nEOF"
    opaque_entry = git(destination, "ls-files", "--stage", "--", "assets/opaque.bin").stdout
    assert opaque_entry.startswith("100755 ")
    pubspec = read_yaml(destination / "pubspec.yaml")
    assert pubspec["name"] == "project_intl"
    assert pubspec["description"] == "Intl application"
    python_metadata = read_toml(destination / "pyproject.toml")
    assert python_metadata["project"]["name"] == "project-intl"
    locked = read_toml(destination / "uv.lock")["package"]
    root_package = next(package for package in locked if package["name"] == "project-intl")
    assert root_package["source"] == {"virtual": "."}
    assert root_package["dev-dependencies"] == {"dev": [{"name": "pre-commit"}]}
    android = (destination / "android" / "app" / "build.gradle.kts").read_text(encoding="utf-8")
    assert 'applicationId = "xyz.keroack.project_intl"' in android
    apple = (destination / "macos" / "Runner" / "Configs" / "AppInfo.xcconfig").read_text(
        encoding="utf-8"
    )
    assert "PRODUCT_BUNDLE_IDENTIFIER = xyz.keroack.projectIntl" in apple
    assert not temporary_leftovers(temporary)
    assert not list(destination_parent.glob(".keroack-symlink-probe.*"))


def test_dirty_staged_and_ignored_source_files_do_not_change_committed_output(
    tmp_path: Path,
) -> None:
    source = make_isolated_source(tmp_path)
    templates = source / "scaffold" / "templates"
    base = templates / "base"
    long_relative = "/".join(f"segment-{index}-{'x' * 40}" for index in range(5)) + "/value.txt"
    blob_source = source / "long-template-content"
    blob_source.write_text("committed long path\n", encoding="utf-8", newline="\n")
    blob = git(source, "hash-object", "-w", "--", blob_source.name).stdout.strip()
    blob_source.unlink()
    git(
        source,
        "update-index",
        "--add",
        "--cacheinfo",
        f"100644,{blob},scaffold/templates/base/{long_relative}",
    )
    git(source, "commit", "-q", "-m", "add long committed template path")
    committed = {
        name: (base / name).read_bytes()
        for name in (
            ".gitattributes",
            "LICENSE",
            "version.txt",
            ".claude/settings.json",
            ".worktreeinclude",
        )
    }
    (base / "LICENSE").unlink()
    (base / "version.txt").write_text("dirty source\n", encoding="utf-8")
    worktree_decoy = base / "worktree-decoy"
    worktree_decoy.write_text("uncommitted symlink target\n", encoding="utf-8")
    (base / ".gitattributes").unlink()
    (base / ".gitattributes").symlink_to(worktree_decoy.name)
    (base / "staged.txt").write_text("staged source\n", encoding="utf-8")
    (base / ".claude" / "settings.json").write_text("staged settings\n", encoding="utf-8")
    git(
        source,
        "add",
        "--",
        "scaffold/templates/base/staged.txt",
        "scaffold/templates/base/.claude/settings.json",
    )
    (base / ".claude" / "settings.json").write_text("dirty settings\n", encoding="utf-8")
    (base / ".worktreeinclude").write_text("dirty inclusion\n", encoding="utf-8")
    (source / ".git" / "info" / "exclude").write_text(
        "scaffold/templates/base/ignored.txt\n", encoding="utf-8", newline="\n"
    )
    (base / "ignored.txt").write_text("ignored source\n", encoding="utf-8")
    destination = tmp_path / "committed-only"
    isolated_create(
        source,
        destination,
        "python-workspace",
        env={
            "GIT_CONFIG_COUNT": "2",
            "GIT_CONFIG_KEY_1": "core.longpaths",
            "GIT_CONFIG_VALUE_1": "false",
        },
    )
    for name, content in committed.items():
        assert (destination / name).read_bytes() == content
    assert (
        git(destination, "-c", "core.longpaths=true", "show", f":{long_relative}").stdout
        == "committed long path\n"
    )
    assert not (destination / "staged.txt").exists()
    assert not (destination / "ignored.txt").exists()
    assert not (destination / worktree_decoy.name).exists()
    assert git(destination, "ls-files", "--stage", "third_party/keroack/infra").stdout.startswith(
        "160000 "
    )
    for relative in (".claude/settings.json", ".worktreeinclude"):
        (destination / relative).write_bytes(b"customized output\n")

    run([HOST_ENGINE, "--infra", source, "project", "refresh", "--root", destination], cwd=source)

    for relative in (".claude/settings.json", ".worktreeinclude"):
        assert (destination / relative).read_bytes() == committed[relative]
        assert git(destination, "show", f":{relative}").stdout.encode() == committed[relative]


def test_dependency_collisions_prefix_effective_names_for_all_starters(tmp_path: Path) -> None:
    cases = (
        ("python-workspace", "pytest", True, "virtual"),
        ("python-library", "hatchling", True, "editable"),
        ("python-service", "pre-commit", True, "editable"),
        ("dart-tui", "test", True, "virtual"),
        ("flutter-app", "go-router", True, "virtual"),
        ("python-workspace", "class", True, "virtual"),
        ("python-library", "await", True, "editable"),
        ("python-service", "yield", True, "editable"),
        ("dart-tui", "switch", True, "virtual"),
        ("flutter-app", "enum", True, "virtual"),
        ("go-module", "pre-commit", True, "virtual"),
        ("rust-workspace", "pre-commit", True, "virtual"),
        ("cmake-project", "all", True, "virtual"),
        ("dart-tui", "123-client", True, "virtual"),
    )
    source = make_isolated_source(tmp_path)
    for index, (starter, name, prefix, lock_source) in enumerate(cases):
        destination = tmp_path / f"identity-{index}"
        isolated_create(source, destination, starter, name=name)
        package = name.replace("-", "_")
        package = f"project_{package}" if prefix else package
        distribution = package.replace("_", "-")
        manifest = read_toml(destination / "pyproject.toml")
        assert manifest["project"]["name"] == distribution
        locked = read_toml(destination / "uv.lock")["package"]
        project = next(item for item in locked if item["name"] == distribution)
        assert project["source"] == {lock_source: "."}
        assert ("version" in project) == (lock_source == "virtual")


@pytest.mark.parametrize("selection", ["all", "linux", "windows,web,ios", "android,macos"])
def test_flutter_default_media_matches_native_oracle(
    fleet: GeneratedFleet, tmp_path: Path, selection: str
) -> None:
    expected = read_json(Path(__file__).parent / "fixtures/flutter_default_assets.json")["sha256"]
    targets = read_toml(fleet.source / "scaffold/templates/registry.toml")["toolchains"]["flutter"][
        "targets"
    ]
    if selection == "all":
        project = fleet.project("flutter-app")
        selected = set(targets)
    else:
        project = tmp_path / "selected Flutter defaults"
        isolated_create(fleet.source, project, "flutter-app", platforms=selection)
        selected = set(selection.split(","))
    actual = {
        path.relative_to(project).as_posix(): hashlib.sha256(path.read_bytes()).hexdigest()
        for platform in targets
        for path in (project / platform).rglob("*")
        if path.is_file() and path.suffix in {".png", ".ico"}
    }
    assert actual == {
        path: digest for path, digest in expected.items() if path.split("/", 1)[0] in selected
    }


@pytest.mark.parametrize(
    ("starter", "selection", "expected"),
    [
        ("flutter-app", "linux", "linux"),
        ("flutter-app", "windows,web,ios", "ios web windows"),
        ("flutter-app", "all", "android ios linux macos web windows"),
        ("dart-tui", "windows,linux", "linux windows"),
    ],
)
def test_selected_platforms_render_only_owned_targets_and_metadata(
    tmp_path: Path, starter: str, selection: str, expected: str
) -> None:
    source = make_isolated_source(tmp_path)
    project = tmp_path / "selected project with spaces"
    isolated_create(source, project, starter, platforms=selection)
    # The marker stores no selection: the rendered files hold it, as describe reads them.
    assert "platforms" not in read_toml(project / ".keroack/project.toml")["project"]
    described = run(
        [HOST_ENGINE, "--infra", source, "project", "describe", "--root", project], cwd=source
    )
    assert json.loads(described.stdout)["selected"] == expected.split()
    assert f"selected platforms: `{expected}`" in read_text(project / "README.md")
    if starter == "flutter-app":
        selected = expected.split()
        for platform in ("android", "ios", "linux", "macos", "web", "windows"):
            assert (project / platform).is_dir() == (platform in selected)
        metadata = read_yaml(project / ".metadata")["migration"]
        assert [entry["platform"] for entry in metadata["platforms"]] == ["root", *selected]
        assert metadata["unmanaged_files"] == ["lib/main.dart"] + (
            ["ios/Runner.xcodeproj/project.pbxproj"] if "ios" in selected else []
        )
        readme = read_text(project / "README.md")
        for platform in ("android", "ios", "linux", "macos", "web", "windows"):
            command = "apk" if platform == "android" else platform
            assert (f"flutter build {command} --release" in readme) == (platform in selected)
        assert ("flutter test --platform chrome" in readme) == ("web" in selected)
    for relative in ("README.md", "AGENTS.md", ".keroack/project.toml"):
        assert not re.search(r"__[A-Z][A-Z0-9_]*__", read_text(project / relative))
    for relative in ("README.md", "AGENTS.md"):
        assert "\n\n\n" not in read_text(project / relative), relative
    commit_all(project, "selected platform scaffold")
    before = tree_digest(project)
    run([HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project], cwd=source)
    assert tree_digest(project) == before
    (project / "README.md").unlink()
    run([HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project], cwd=source)
    assert not (project / "README.md").exists()
    # A retired platforms line selects nothing: refresh renders the project as its files say.
    marker = project / ".keroack/project.toml"
    write_text(marker, read_text(marker) + 'platforms = "unsupported"\n')
    before = tree_digest(project)
    run([HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project], cwd=source)
    assert tree_digest(project) == before


@pytest.mark.parametrize(
    ("content", "diagnostic"),
    [
        ("__UNKNOWN_TOKEN__\n", "contains unresolved token"),
        ("# __IF_PLATFORM_WINDOWS__\nmissing end\n", "contains invalid platform blocks"),
        (
            "# __IF_PLATFORM_WINDOWS__\n# __IF_PLATFORM_LINUX__\n"
            "# __END_PLATFORM__\n# __END_PLATFORM__\n",
            "contains invalid platform blocks",
        ),
        ("# __END_PLATFORM__\n", "contains invalid platform blocks"),
    ],
)
def test_unselected_platform_sources_still_receive_full_preflight(
    tmp_path: Path, content: str, diagnostic: str
) -> None:
    source = make_isolated_source(tmp_path)
    invalid = source / "scaffold/templates/starter/flutter-app/windows/invalid.txt"
    invalid.write_text(content, encoding="utf-8")
    commit_all(source, "malformed unselected platform source")
    project = tmp_path / "selected linux"
    result = isolated_create(source, project, "flutter-app", platforms="linux", check=False)
    assert result.returncode != 0
    assert diagnostic in result.stderr
    assert not project.exists()


def test_engine_creates_every_starter_and_empty_initialized_repository(tmp_path: Path) -> None:
    source = make_isolated_source(tmp_path)
    for starter in GENERATED_STARTERS:
        project = tmp_path / starter
        if starter == "python-library":
            project.mkdir()
            git(project, "init", "-q", "-b", "different")
        isolated_create(source, project, starter)
        marker = read_toml(project / ".keroack/project.toml")["project"]
        assert "kind" not in marker
        assert marker["id"] == starter
        assert git(project, "symbolic-ref", "HEAD").stdout.strip() == "refs/heads/main"
        assert (
            git(
                project / "third_party/keroack/infra", "config", "--get", "remote.origin.url"
            ).stdout.strip()
            == "https://github.com/keroack/infra.git"
        )
        assert git(project, "ls-files", "--stage", "third_party/keroack/infra").stdout.startswith(
            "160000 " + git(source, "rev-parse", "HEAD").stdout.strip() + " 0\t"
        )
        run(["uv", "lock", "--directory", project, "--check"], cwd=project)
        run(
            [HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project, "--check"],
            cwd=source,
        )
        assert (project / ".vscode/settings.json").read_bytes() == (
            project / ".vscode/settings_recommended.json"
        ).read_bytes()
        assert not git(project, "ls-files", ".vscode/settings.json").stdout.strip()


@pytest.mark.parametrize(
    ("signal_name", "expected_status"), [("HUP", 129), ("INT", 130), ("TERM", 143)]
)
def test_engine_creation_signal_cleans_candidate_before_publication(
    tmp_path: Path, signal_name: str, expected_status: int
) -> None:
    source = make_isolated_source(tmp_path)
    fake_bin = tmp_path / "fake tools"
    fake_bin.mkdir()
    make_executable(fake_bin / "uv", f'#!/bin/sh\nkill -s {signal_name} "$PPID"\nexec sleep 5\n')
    temporary = tmp_path / "temporaries"
    temporary.mkdir()
    destination = tmp_path / "destination"
    result = isolated_create(
        source,
        destination,
        "python-workspace",
        check=False,
        env={"PATH": f"{fake_bin}{os.pathsep}{os.environ['PATH']}", "TMPDIR": posix(temporary)},
    )
    assert result.returncode == expected_status, result.stderr
    assert not destination.exists()
    assert not list(temporary.iterdir())
    assert not list(tmp_path.glob(".keroack-symlink-probe-*"))


@pytest.mark.parametrize("existing", [False, True])
def test_engine_creation_destination_race_preserves_foreign_tree_and_index(
    tmp_path: Path, existing: bool
) -> None:
    source = make_isolated_source(tmp_path)
    fake_bin = tmp_path / "fake tools"
    fake_bin.mkdir()
    destination = tmp_path / "destination"
    if existing:
        destination.mkdir()
        git(destination, "init", "-q", "-b", "original")
    make_executable(
        fake_bin / "uv",
        '#!/bin/sh\nmkdir -p "$RACE_DESTINATION"\n'
        'printf foreign > "$RACE_DESTINATION/foreign"\nexit 0\n',
    )
    result = isolated_create(
        source,
        destination,
        "python-workspace",
        check=False,
        env={
            "PATH": f"{fake_bin}{os.pathsep}{os.environ['PATH']}",
            "RACE_DESTINATION": posix(destination),
        },
    )
    assert result.returncode != 0
    assert (destination / "foreign").read_bytes() == b"foreign"
    assert set(path.name for path in destination.iterdir()) == (
        {".git", "foreign"} if existing else {"foreign"}
    )
    if existing:
        assert git(destination, "symbolic-ref", "HEAD").stdout.strip() == "refs/heads/original"
        assert not git(destination, "ls-files").stdout.strip()


def test_a_new_starter_renders_its_toolchains_committed_validation(tmp_path: Path) -> None:
    source = make_isolated_source(tmp_path)
    registry = source / "scaffold/templates/registry.toml"
    with registry.open("a", encoding="utf-8") as output:
        output.write(
            '\n[starters.python-tool]\ntoolchain = "python"\n'
            'layers = ["starter/python-workspace"]\n'
        )
    commit_all(source, "declare a starter of an existing toolchain")
    # Creation reads the captured commit, including the toolchain's fragment.
    write_text(source / "scaffold/agents/python.md", "dirty worktree instructions\n")
    project = tmp_path / "new project"
    isolated_create(source, project, "python-tool")
    assert not (source / "scaffold/agents/python-tool.md").exists()
    agents = read_text(project / "AGENTS.md")
    header, rendered = agents.split("\n\n", 1)
    assert header.startswith("<!-- Rendered by Infra.")
    expected = [
        read_text(REPOSITORY_ROOT / "scaffold/agents/base.md"),
        "## Validation",
        read_text(REPOSITORY_ROOT / "scaffold/agents/python.md"),
        read_text(project / ".keroack/agents.md"),
    ]
    assert rendered == "\n\n".join(part.rstrip("\n") for part in expected) + "\n"


@pytest.mark.parametrize(
    "existing", ["absent", "earlier rendering", "hand-written", "mentioning Infra"]
)
def test_refresh_writes_a_package_component_s_version_module_only_where_it_may(
    tmp_path: Path, existing: str
) -> None:
    """Refresh writes a package component's version.py where the component holds none or holds
    Infra's rendering, an earlier revision's included, which carries Infra's line in its
    docstring; a module of the component's own, one that mentions that line elsewhere included,
    it leaves byte for byte, and refresh and its check name it without failing."""
    source = make_isolated_source(tmp_path)
    project = tmp_path / "components project"
    isolated_create(source, project, "python-workspace")
    rendered = (
        REPOSITORY_ROOT / "scaffold/templates/toolchain/python-package/version.py"
    ).read_bytes()
    component = project / "services/core"
    component.mkdir(parents=True)
    write_text(
        component / "pyproject.toml",
        '[project]\nname = "core"\ndynamic = ["version"]\n\n[tool.pytest.ini_options]\n\n'
        '[tool.hatch.version]\npath = "version.py"\n',
    )
    write_text(component / "uv.lock", "version = 1\n")
    write_text(component / "version.txt", "v0.2.0\n")
    module = component / "version.py"
    own = b'__version__ = "0.2.0"\n'
    if existing == "mentioning Infra":
        own += b"# Not the module Infra renders this file from.\n"
    if existing == "earlier rendering":
        module.write_bytes(
            rendered.replace(b"__version__ =", b"# an earlier revision\n__version__ =")
        )
    elif existing in {"hand-written", "mentioning Infra"}:
        module.write_bytes(own)
    marker = project / ".keroack/project.toml"
    write_text(marker, read_text(marker) + '\n[components.core]\npath = "services/core"\n')
    commit_all(project, "a package component")
    named = "services/core/version.py is the component's own"
    refreshed = run(
        [HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project], cwd=source
    )
    checked = run(
        [HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project, "--check"],
        cwd=source,
        check=False,
    )
    assert checked.returncode == 0, checked.stdout + checked.stderr
    if existing in {"hand-written", "mentioning Infra"}:
        assert module.read_bytes() == own
        assert named in refreshed.stderr
        assert named in checked.stderr
    else:
        assert module.read_bytes() == rendered
        assert "refreshed services/core/version.py" in refreshed.stdout
        assert named not in refreshed.stderr + checked.stderr


@pytest.mark.parametrize("version", ["missing", "linked"])
def test_refresh_writes_a_component_s_version_module_only_beside_its_version_txt(
    tmp_path: Path, version: str
) -> None:
    """Infra's version.py reads its component's version.txt, a link to one included, as the
    component's lane does: where the component holds none, the module could not import, so
    refresh writes none and names the component, and its check fails, naming it too."""
    source = make_isolated_source(tmp_path)
    project = tmp_path / "components project"
    isolated_create(source, project, "python-workspace")
    component = project / "services/core"
    component.mkdir(parents=True)
    write_text(
        component / "pyproject.toml",
        '[project]\nname = "core"\ndynamic = ["version"]\n\n[tool.pytest.ini_options]\n\n'
        '[tool.hatch.version]\npath = "version.py"\n',
    )
    write_text(component / "uv.lock", "version = 1\n")
    if version == "linked":
        write_text(component / "released.txt", "v0.2.0\n")
        (component / "version.txt").symlink_to("released.txt")
    marker = project / ".keroack/project.toml"
    write_text(marker, read_text(marker) + '\n[components.core]\npath = "services/core"\n')
    commit_all(project, f"a package component with its version.txt {version}")
    refreshed = run(
        [HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project], cwd=source
    )
    checked = run(
        [HOST_ENGINE, "--infra", source, "project", "refresh", "--root", project, "--check"],
        cwd=source,
        check=False,
    )
    named = "services/core has no version.txt for Infra's version.py to read"
    if version == "linked":
        assert (component / "version.py").is_file()
        assert checked.returncode == 0, checked.stdout + checked.stderr
        assert named not in refreshed.stdout + checked.stdout
    else:
        assert not (component / "version.py").exists()
        assert named in refreshed.stdout
        assert checked.returncode != 0
        assert f"drift: {named}" in checked.stdout
