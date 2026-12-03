from collections.abc import Mapping
from pathlib import Path

import pytest

from conftest import REPOSITORY_ROOT, bash, commit_all, git, initialize_repository

pytestmark = pytest.mark.heavy

DETECT = REPOSITORY_ROOT / "tools/ci/detect-changed-scopes.sh"

# These tests also run inside the hosted integration job, where ACT, GITHUB_REF,
# GITHUB_EVENT_NAME, and GITHUB_OUTPUT are already populated. Neutralize all of
# them so a case exercises only the inputs it declares.
NEUTRAL_ENVIRONMENT = {"ACT": "", "GITHUB_EVENT_NAME": "", "GITHUB_OUTPUT": "", "GITHUB_REF": ""}


def detect(
    repo: Path, *args: str, output: Path, env: Mapping[str, str] | None = None, check: bool = True
) -> dict[str, str]:
    output.write_text("", encoding="utf-8")
    merged = {**NEUTRAL_ENVIRONMENT, "GITHUB_OUTPUT": output.as_posix(), **(env or {})}
    result = bash(DETECT, *args, cwd=repo, env=merged, check=check)
    assert output.read_text(encoding="utf-8") == ""
    return dict(line.split("=", 1) for line in result.stdout.splitlines())


def build_repository(path: Path, changed: Mapping[str, str]) -> tuple[str, str]:
    base = initialize_repository(path, {"README.md": "fixture\n", "version.txt": "v0.1.0\n"})
    for relative, content in changed.items():
        destination = path / relative
        destination.parent.mkdir(parents=True, exist_ok=True)
        destination.write_text(content, encoding="utf-8", newline="\n")
    return base, commit_all(path, "change")


@pytest.mark.parametrize(
    ("relative", "dart", "flutter", "service_pipeline"),
    [
        # One row per classification literal: inert provider directory, root
        # markdown, the named inert top-level files, inert .github tooling
        # directories, each Dart and Flutter lane literal, a root scalar path
        # and a nested unrecognized path (both shared), and the unrecognized
        # default. Other spellings of the same literals add no signal.
        (".agents/rules/bash.md", "false", "false", "false"),
        ("README.md", "false", "false", "false"),
        ("SECURITY.md", "false", "false", "false"),
        (
            "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
            "false",
            "false",
            "true",
        ),
        ("scaffold/templates/toolchain/python-images/Dockerfile", "false", "false", "true"),
        ("scaffold/templates/base/.github/workflows/quality.yaml", "true", "true", "true"),
        (".github/actions/cache-project-dependencies/action.yaml", "true", "true", "true"),
        ("tests/workflows/test_shared_automation.py", "true", "true", "true"),
        ("tests/scaffold/test_app_test_modes.py", "true", "true", "false"),
        ("provision/internal/act/act.go", "true", "true", "true"),
        (".github/actions/plan/plan.sh", "true", "true", "true"),
        (".github/actions/pin.sh", "true", "true", "true"),
        (".github/actions/lane/action.yaml", "true", "true", "true"),
        (".github/actions/provision-tools/action.yaml", "true", "true", "true"),
        (".github/actions/images/action.yaml", "false", "false", "true"),
        ("docs/container-builds.md", "false", "false", "true"),
        ("docs/local-act-validation.md", "true", "true", "true"),
        ("docs/service-promotion.md", "false", "false", "true"),
        ("docs/provisioning.md", "false", "false", "false"),
        ("docs/branch-protection.md", "false", "false", "false"),
        ("tests/workflows/test_images.py", "false", "false", "true"),
        ("tests/fixtures/service-pipeline/docker-bake.json", "false", "false", "true"),
        ("tests/workflows/test_image_delivery.py", "false", "false", "true"),
        ("tools/internal/images/image-backend.sh", "false", "false", "true"),
        ("tools/native/layer-cache-decoder/main.go", "false", "false", "true"),
        ("tools/ci/build-layer-cache-decoder.sh", "false", "false", "true"),
        ("scaffold/templates/starter/python-service/src/app.py", "false", "false", "true"),
        ("scaffold/templates/starter/dart-tui/pubspec.yaml", "true", "false", "false"),
        ("scaffold/templates/toolchain/dart/setup.sh", "true", "false", "false"),
        ("scaffold/templates/starter/flutter-app/pubspec.yaml", "false", "true", "false"),
        ("scaffold/templates/toolchain/flutter/setup.sh", "false", "true", "false"),
        ("provision/catalog.json", "true", "true", "true"),
        ("scaffold/templates/registry.toml", "true", "true", "true"),
        ("version.txt", "true", "true", "true"),
        # An unrecognized path is shared by definition, never inert.
        ("brand-new-surface/thing.txt", "true", "true", "true"),
        # A documentation path nested under a template is template content.
        ("scaffold/templates/starter/flutter-app/docs/usage.md", "false", "true", "false"),
    ],
)
def test_single_path_selects_its_lanes(
    tmp_path: Path, relative: str, dart: str, flutter: str, service_pipeline: str
) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(repo, {relative: "changed\n"})
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": dart, "flutter": flutter, "service_pipeline": service_pipeline}


def test_inherited_dart_toolchain_files_select_both_application_lanes(tmp_path: Path) -> None:
    toolchain = REPOSITORY_ROOT / "scaffold/templates/toolchain"

    def rendered_paths(layer: str) -> set[str]:
        root = toolchain / layer
        return {path.relative_to(root).as_posix() for path in root.rglob("*") if not path.is_dir()}

    dart = rendered_paths("dart")

    assert dart
    for index, relative in enumerate(sorted(dart - rendered_paths("flutter"))):
        repo = tmp_path / f"shared {index}"
        base, _ = build_repository(
            repo, {f"scaffold/templates/toolchain/dart/{relative}": "changed\n"}
        )
        assert detect(repo, "--base", base, output=tmp_path / "output.txt") == {
            "dart": "true",
            "flutter": "true",
            "service_pipeline": "false",
        }


def test_disjoint_lane_paths_combine(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(
        repo,
        {
            "scaffold/templates/starter/dart-tui/bin/tool.dart": "a\n",
            "scaffold/templates/starter/flutter-app/lib/app.dart": "b\n",
            "tools/cmd/images/build.sh": "c\n",
        },
    )
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": "true", "flutter": "true", "service_pipeline": "true"}


def test_inert_path_does_not_mask_a_lane_path(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(
        repo,
        {
            "docs/publication.md": "a\n",
            "scaffold/templates/starter/flutter-app/lib/app.dart": "b\n",
        },
    )
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": "false", "flutter": "true", "service_pipeline": "false"}


def test_cross_lane_rename_reports_both_sides(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    source = "scaffold/templates/starter/dart-tui/bin/tool.dart"
    destination = "scaffold/templates/starter/flutter-app/lib/tool.dart"
    base = initialize_repository(repo, {source: "void main() {}\n"})
    (repo / destination).parent.mkdir(parents=True, exist_ok=True)
    git(repo, "mv", source, destination)
    commit_all(repo, "move across lanes")

    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    # Rename detection would report only the destination and hide the Dart side.
    assert values == {"dart": "true", "flutter": "true", "service_pipeline": "false"}


def test_path_with_a_space_is_not_split(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    # Word splitting would yield ".../dart-tui/my" plus a root-level "file.dart",
    # and that unrecognized second path would wrongly select the Flutter lane.
    base, _ = build_repository(
        repo, {"scaffold/templates/starter/dart-tui/my file.dart": "void main() {}\n"}
    )
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": "true", "flutter": "false", "service_pipeline": "false"}


def test_non_ascii_path_is_read_verbatim(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    # Without -z, Git wraps the name in quotes and octal-escapes its non-ASCII
    # bytes. The escaped spelling starts with a quote, so it no longer matches
    # the inert docs/ prefix and would select both lanes.
    base, _ = build_repository(repo, {"docs/café.md": "note\n"})
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": "false", "flutter": "false", "service_pipeline": "false"}


def test_empty_diff_selects_no_lane(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base = initialize_repository(repo)
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": "false", "flutter": "false", "service_pipeline": "false"}


@pytest.mark.parametrize(
    "environment",
    [
        {"ACT": "true"},
        {"GITHUB_EVENT_NAME": "workflow_dispatch"},
        {"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/main"},
    ],
    ids=["act", "workflow-dispatch", "push-to-main"],
)
def test_indeterminate_event_runs_every_lane(
    tmp_path: Path, environment: Mapping[str, str]
) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(repo, {"docs/publication.md": "docs only\n"})
    git(repo, "update-ref", "refs/remotes/origin/main", base)
    # A documentation-only change would otherwise select neither lane.
    values = detect(repo, "--base", "", output=tmp_path / "output.txt", env=environment)
    assert values == {"dart": "true", "flutter": "true", "service_pipeline": "true"}


def test_act_overrides_an_explicit_base(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(repo, {"docs/publication.md": "docs only\n"})
    values = detect(repo, "--base", base, output=tmp_path / "output.txt", env={"ACT": "true"})
    assert values == {"dart": "true", "flutter": "true", "service_pipeline": "true"}


def test_branch_push_scopes_against_the_merge_base(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(repo, {"docs/publication.md": "docs only\n"})
    git(repo, "update-ref", "refs/remotes/origin/main", base)
    values = detect(
        repo,
        "--base",
        "",
        output=tmp_path / "output.txt",
        env={"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/feature"},
    )
    assert values == {"dart": "false", "flutter": "false", "service_pipeline": "false"}


def test_branch_push_without_a_tracked_default_branch_runs_every_lane(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    build_repository(repo, {"docs/publication.md": "docs only\n"})
    values = detect(
        repo,
        "--base",
        "",
        output=tmp_path / "output.txt",
        env={"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/feature"},
    )
    assert values == {"dart": "true", "flutter": "true", "service_pipeline": "true"}


@pytest.mark.parametrize("base", ["0" * 40], ids=["unborn"])
def test_unresolvable_base_runs_every_lane(tmp_path: Path, base: str) -> None:
    repo = tmp_path / "repo"
    build_repository(repo, {"docs/publication.md": "docs only\n"})
    values = detect(repo, "--base", base, output=tmp_path / "output.txt")
    assert values == {"dart": "true", "flutter": "true", "service_pipeline": "true"}


def test_head_revision_is_selectable(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base, head = build_repository(
        repo, {"scaffold/templates/starter/dart-tui/bin/tool.dart": "void main() {}\n"}
    )
    (repo / "scaffold/templates/starter/flutter-app/lib").mkdir(parents=True)
    (repo / "scaffold/templates/starter/flutter-app/lib/app.dart").write_text(
        "void main() {}\n", encoding="utf-8", newline="\n"
    )
    commit_all(repo, "later flutter change")

    values = detect(repo, "--base", base, "--head", head, output=tmp_path / "output.txt")
    assert values == {"dart": "true", "flutter": "false", "service_pipeline": "false"}


def test_repository_is_selectable_from_another_directory(tmp_path: Path) -> None:
    repo = tmp_path / "repo with space"
    base, _ = build_repository(repo, {"docs/publication.md": "docs only\n"})
    elsewhere = tmp_path / "elsewhere"
    elsewhere.mkdir()
    values = detect(
        elsewhere, "--base", base, "--repository", repo.as_posix(), output=tmp_path / "output.txt"
    )
    assert values == {"dart": "false", "flutter": "false", "service_pipeline": "false"}


def test_output_falls_back_to_stdout(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    base, _ = build_repository(repo, {"docs/publication.md": "docs only\n"})
    result = bash(
        DETECT, "--base", base, cwd=repo, env={**NEUTRAL_ENVIRONMENT, "GITHUB_OUTPUT": ""}
    )
    assert result.stdout.splitlines() == ["dart=false", "flutter=false", "service_pipeline=false"]


@pytest.mark.parametrize(
    "arguments",
    [("--unknown",), ("--base",), ("detect", "extra")],
    ids=["unknown", "base", "extra"],
)
def test_invalid_usage_is_rejected(tmp_path: Path, arguments: tuple[str, ...]) -> None:
    repo = tmp_path / "repo"
    initialize_repository(repo)
    result = bash(DETECT, *arguments, cwd=repo, env=NEUTRAL_ENVIRONMENT, check=False)
    assert result.returncode == 1
    assert "Usage:" in result.stderr
    assert result.stdout == ""


def test_help_reports_usage(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    initialize_repository(repo)
    result = bash(DETECT, "--help", cwd=repo, env=NEUTRAL_ENVIRONMENT)
    assert "Usage:" in result.stdout


def test_absent_repository_directory_is_rejected(tmp_path: Path) -> None:
    repo = tmp_path / "repo"
    initialize_repository(repo)
    result = bash(
        DETECT,
        "--repository",
        (tmp_path / "absent").as_posix(),
        cwd=repo,
        env=NEUTRAL_ENVIRONMENT,
        check=False,
    )
    assert result.returncode == 2
    assert "does not exist" in result.stderr
