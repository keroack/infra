import ast
import contextlib
import json
import os
import re
import shlex
import shutil
import string
import subprocess
import sys
import time
import tomllib
from pathlib import Path
from typing import Any, Literal, cast, get_args

import pytest
import yaml
from pre_commit.commands.run import Classifier, filter_by_include_exclude  # type: ignore[import-untyped]

from catalog_json import artifact, identities, load_catalog, package, probe_expected
from conftest import (
    BASH,
    REPOSITORY_ROOT,
    git,
    initialize_repository,
    posix,
    read_toml,
    rendered_pre_commit,
    require_executable,
    run,
)

PROVISION = REPOSITORY_ROOT / "provision"
SH = shutil.which("sh")
CI_WORKFLOW = REPOSITORY_ROOT / ".github" / "workflows" / "ci.yaml"
SKILLS = {
    "a11y-debugging": True,
    "android-cli": True,
    "chrome-devtools": True,
    "chrome-extensions": True,
    "dart-add-unit-test": True,
    "dart-build-cli-app": True,
    "dart-collect-coverage": True,
    "dart-fix-runtime-errors": True,
    "dart-generate-test-mocks": True,
    "dart-migrate-to-checks-package": True,
    "dart-resolve-package-conflicts": True,
    "dart-run-static-analysis": True,
    "dart-setup-ffi-assets": True,
    "dart-use-doc-examples": True,
    "dart-use-ffigen": True,
    "dart-use-path-package": True,
    "dart-use-pattern-matching": True,
    "dart-use-primary-constructors": True,
    "dart-write-documentation": True,
    "debug-optimize-lcp": True,
    "draft-goal": False,
    "fastapi-router-py": True,
    "flutter-add-integration-test": True,
    "flutter-add-widget-preview": True,
    "flutter-add-widget-test": True,
    "flutter-apply-architecture-best-practices": True,
    "flutter-build-responsive-layout": True,
    "flutter-fix-layout-issues": True,
    "flutter-implement-json-serialization": True,
    "flutter-setup-declarative-routing": True,
    "flutter-setup-localization": True,
    "flutter-use-http-package": True,
    "flutter-visual-inspection": True,
    "grill-me": False,
    "grilling": True,
    "memory-leak-debugging": True,
    "modern-web-guidance": True,
    "playwright-cli": True,
    "pydantic-models-py": True,
    "screenshot": True,
    "sync-upstream-skills": False,
    "troubleshooting": True,
}
RULE_PATHS = {
    "bash.md": ["**/*.sh"],
    "dart.md": ["**/*.dart"],
    "dart-pub.md": [
        "**/pubspec.yaml",
        "**/pubspec.lock",
        "**/analysis_options.yaml",
        "**/build.yaml",
    ],
    "flutter.md": [
        "**/*.dart",
        "**/android/**/*.kt",
        "**/ios/**/*.swift",
        "**/linux/**/*.cc",
        "**/macos/**/*.swift",
        "**/windows/**/*.cpp",
    ],
    "flutter-hot-reload.md": ["**/lib/**/*.dart"],
    "flutter-pub.md": [
        "**/pubspec.yaml",
        "**/pubspec.lock",
        "**/analysis_options.yaml",
        "**/build.yaml",
        "**/l10n.yaml",
        "**/*.arb",
    ],
    "powershell.md": ["**/*.ps1", "**/*.psm1", "**/*.psd1"],
    "python.md": ["**/*.py"],
    "python-uv.md": ["**/pyproject.toml", "**/uv.lock"],
}
RULE_DESCRIPTIONS = {
    "bash.md": "Apply Bash conventions to changed shell scripts.",
    "dart.md": "Apply Dart conventions to governed Dart and Flutter code.",
    "dart-pub.md": (
        "Apply Pub and manifest conventions to pubspec, analysis_options, and build.yaml."
    ),
    "flutter.md": "Apply Flutter addendum conventions to Flutter application work.",
    "flutter-hot-reload.md": (
        "Proactively connect to running Dart/Flutter apps and trigger hot reload "
        "or hot restart upon editing .dart files under lib/."
    ),
    "flutter-pub.md": (
        "Apply Flutter Pub and manifest conventions to pubspec, l10n, and build files."
    ),
    "powershell.md": "Apply PowerShell conventions to changed PowerShell scripts and manifests.",
    "python.md": "Apply Python conventions to changed Python code.",
    "python-uv.md": "Apply uv conventions to pyproject.toml and uv.lock.",
}
PROVIDER_PROJECTIONS = {
    ".claude/CLAUDE.md": "../AGENTS.md",
    ".claude/rules/bash.md": "../../.agents/rules/bash.md",
    ".claude/rules/dart.md": "../../.agents/rules/dart.md",
    ".claude/rules/dart-pub.md": "../../.agents/rules/dart-pub.md",
    ".claude/rules/flutter.md": "../../.agents/rules/flutter.md",
    ".claude/rules/flutter-hot-reload.md": "../../.agents/rules/flutter-hot-reload.md",
    ".claude/rules/flutter-pub.md": "../../.agents/rules/flutter-pub.md",
    ".claude/rules/powershell.md": "../../.agents/rules/powershell.md",
    ".claude/rules/python.md": "../../.agents/rules/python.md",
    ".claude/rules/python-uv.md": "../../.agents/rules/python-uv.md",
} | {f".claude/skills/{name}": f"../../.agents/skills/{name}" for name in sorted(SKILLS)}
# Qwen Code reads the same rules through its own links.
PROVIDER_PROJECTIONS |= {
    link.replace(".claude/", ".qwen/", 1): target
    for link, target in PROVIDER_PROJECTIONS.items()
    if link.startswith(".claude/rules/")
}

TEMPLATE_ROOT = REPOSITORY_ROOT / "scaffold" / "templates"
TEMPLATE_WORKFLOW = (
    TEMPLATE_ROOT / "toolchain" / "images" / ".github" / "workflows" / "build-image.yaml"
)
# Infra's own instructions and those it renders into every consumer's AGENTS.md.
AGENT_GUIDANCE = {
    REPOSITORY_ROOT / "AGENTS.md": "",
    REPOSITORY_ROOT / "scaffold/agents/base.md": "third_party/keroack/infra/",
}
DRAFT_GOAL_ROOT = REPOSITORY_ROOT / ".agents" / "skills" / "draft-goal"
DRAFT_GOAL_VALIDATOR = DRAFT_GOAL_ROOT / "scripts" / "validate_goal.py"
DRAFT_GOAL_TERMINALS = (
    "\r\n(A) Completion: done."
    "\r\n(B) Blocked: terminal handoff."
    "\r\n(C) Override: external override.\r\n"
)


def publishable_files() -> set[str]:
    result = git(REPOSITORY_ROOT, "ls-files", "--cached", "--others", "--exclude-standard")
    return {
        relative
        for relative in result.stdout.splitlines()
        if (REPOSITORY_ROOT / relative).exists() or (REPOSITORY_ROOT / relative).is_symlink()
    }


def markdown_sections(content: str, level: int) -> list[tuple[str, str]]:
    marker = "#" * level
    headings = list(re.finditer(rf"(?m)^{marker} ([^\n]+)\n", content))
    return [
        (
            heading.group(1),
            content[
                heading.end() : headings[index + 1].start() if index + 1 < len(headings) else None
            ],
        )
        for index, heading in enumerate(headings)
    ]


def agent_guidance_section(content: bytes, heading: str) -> bytes:
    headings = list(re.finditer(rb"(?m)^## ([^\r\n]+)(?:\r?\n|\Z)", content))
    sections = [
        content[match.start() : headings[index + 1].start() if index + 1 < len(headings) else None]
        for index, match in enumerate(headings)
        if match.group(1) == heading.encode("utf-8")
    ]
    assert len(sections) == 1, heading
    return sections[0]


def assert_agent_guidance_section_matches(root: bytes, consumer: bytes, heading: str) -> None:
    assert agent_guidance_section(consumer, heading) == agent_guidance_section(root, heading)


def frontmatter(content: str, identifier: object = None) -> tuple[dict[str, object], str]:
    match = re.match(r"\A---\n(.*?)\n---\n", content, flags=re.DOTALL)
    assert match is not None, identifier
    return yaml.safe_load(match.group(1)), content[match.end() :]


def markdown_table_labels(section: str) -> set[str]:
    labels: set[str] = set()
    for line in section.splitlines():
        if not line.startswith("| ") or re.match(r"^\|[- :|]+\|$", line):
            continue
        label = line.split("|", 2)[1].strip()
        if label not in {"Mode", "Surface", "Level", "Action", "Class"}:
            labels.add(label)
    return labels


def run_draft_goal_validator(
    command: str | bytes,
) -> tuple[subprocess.CompletedProcess[bytes], dict[str, object]]:
    raw = command.encode("utf-8") if isinstance(command, str) else command
    completed = subprocess.run(
        [sys.executable, str(DRAFT_GOAL_VALIDATOR)], input=raw, capture_output=True, check=False
    )
    payload = cast(dict[str, object], json.loads(completed.stdout))
    return completed, payload


def sized_draft_goal(length: int) -> str:
    fixed_length = len("/goal ") + len(DRAFT_GOAL_TERMINALS)
    assert length >= fixed_length
    return f"/goal {'雪' * (length - fixed_length)}{DRAFT_GOAL_TERMINALS}"


def test_every_action_is_used_and_every_use_resolves() -> None:
    # Workflows and stubs call actions by path; actions reach each other's scripts through
    # their own path.
    action_root = REPOSITORY_ROOT / ".github/actions"
    actions = {path.name for path in action_root.iterdir() if (path / "action.yaml").is_file()}
    callers = [
        *(REPOSITORY_ROOT / ".github/workflows").glob("*.yaml"),
        *(REPOSITORY_ROOT / "scaffold/templates").glob("*/.github/workflows/*.yaml"),
        *(REPOSITORY_ROOT / "scaffold/templates").glob("*/*/.github/workflows/*.yaml"),
        *action_root.glob("*/action.yaml"),
    ]
    used: set[str] = set()
    for caller in callers:
        text = caller.read_text(encoding="utf-8")
        used.update(re.findall(r"\.github/actions/([a-z0-9-]+)", text))
        used.update(re.findall(r"\$GITHUB_ACTION_PATH/\.\./([a-z0-9-]+)/", text))
    assert used == actions


# jq 1.6, which images such as the act prerequisites' ship, reads these as keywords, never as a
# variable's name: a program binding one fails to compile there.
JQ_KEYWORDS = (
    "__loc__ and as catch def elif else end foreach if import include label module not or "
    "reduce then try"
).split()


def test_jq_programs_name_no_variable_after_a_jq_keyword() -> None:
    bound = re.compile(r"--(?:arg|argjson|slurpfile|rawfile)\s+(\w+)|\bas\s+\$(\w+)")
    found = [
        f"{path.relative_to(REPOSITORY_ROOT)}: {name}"
        for root in (".github", "provision", "scaffold", "tools")
        for path in sorted((REPOSITORY_ROOT / root).rglob("*"))
        if path.suffix in {".sh", ".yaml", ".yml", ".toml", ".jq"} and path.is_file()
        for match in bound.finditer(path.read_text(encoding="utf-8"))
        if (name := match.group(1) or match.group(2)) in JQ_KEYWORDS
    ]
    assert found == []


def test_naming_register_covers_catalog_identities() -> None:
    register = (REPOSITORY_ROOT / "docs" / "naming-register.md").read_text(encoding="utf-8")
    catalog = load_catalog(PROVISION / "catalog.json")
    table_labels = markdown_table_labels(register)
    missing = [
        f"{group}:{identity}"
        for group, names in identities(catalog).items()
        for identity in names
        if identity not in table_labels and f"`{identity}`" not in register
    ]

    assert missing == []


def test_frozen_flutter_fresh_install_preparation_contract() -> None:
    docs = (REPOSITORY_ROOT / "docs/provisioning.md").read_text(encoding="utf-8")
    register = (REPOSITORY_ROOT / "docs/naming-register.md").read_text(encoding="utf-8")
    readme = (REPOSITORY_ROOT / "README.md").read_text(encoding="utf-8")
    assert "--fresh-frozen-flutter --elevation never" in docs
    assert "ec2ddd0195474ec4ede09d668e8c6d740fb7a5d60162b83912f4e6695c59dbfe" in docs
    assert "1,576,174,568" in docs
    assert "ebb3ccaa92acbb0013b859c3061ce7c5faba967f" in docs
    assert "--fresh-frozen-flutter" in register
    assert "provisioning.md#fresh-install-the-frozen-flutter-supply" in register
    assert "docs/provisioning.md#fresh-install-the-frozen-flutter-supply" in readme


@pytest.mark.heavy
def test_tools_are_regular_files_that_parse() -> None:
    """Consumers run regular files under third_party/keroack/infra/tools: none is a symlink,
    and every shell script parses."""
    if BASH is None:
        pytest.skip("Bash is not installed")
    tools_root = REPOSITORY_ROOT / "tools"
    files = [path for path in tools_root.rglob("*") if "__pycache__" not in path.parts]
    assert any(path.suffix == ".sh" for path in files)
    for path in files:
        assert not path.is_symlink(), path
        assert path.is_dir() or path.is_file(), path
        if path.suffix == ".sh":
            parsed = subprocess.run([BASH, "-n", posix(path)], capture_output=True, text=True)
            assert parsed.returncode == 0, (path, parsed.stderr)


def test_active_portable_skill_inventory_is_exact() -> None:
    skills_root = REPOSITORY_ROOT / ".agents" / "skills"
    directories = {path.name for path in skills_root.iterdir() if path.is_dir()}
    active = {
        path.name
        for path in skills_root.iterdir()
        if path.is_dir() and (path / "SKILL.md").is_file()
    }

    assert directories == SKILLS.keys()
    assert active == SKILLS.keys()
    for name, implicit in SKILLS.items():
        skill = skills_root / name / "SKILL.md"
        metadata_path = skills_root / name / "agents" / "openai.yaml"
        assert skill.is_file()
        assert metadata_path.is_file()
        content = skill.read_text(encoding="utf-8")
        skill_metadata, _ = frontmatter(content, skill)
        expected_keys = {"name", "description"}
        if not implicit:
            expected_keys.add("disable-model-invocation")
        assert set(skill_metadata) == expected_keys
        assert skill_metadata["name"] == name
        assert isinstance(skill_metadata["description"], str)
        assert skill_metadata["description"].strip()
        if not implicit:
            assert skill_metadata["disable-model-invocation"] is True
        assert set((skills_root / name).rglob("SKILL.md")) == {skill}
        metadata = yaml.safe_load(metadata_path.read_text(encoding="utf-8"))
        assert metadata["policy"]["allow_implicit_invocation"] is implicit
        assert f"${name}" in metadata["interface"]["default_prompt"]

    claude_skills = REPOSITORY_ROOT / ".claude" / "skills"
    projections = {path.name for path in claude_skills.iterdir()}
    assert projections == SKILLS.keys()


def test_scaffold_skill_tiers_partition_the_active_inventory() -> None:
    links = read_toml(REPOSITORY_ROOT / "scaffold" / "templates" / "registry.toml")["links"]
    tiers = {tier: links[tier].get("skills", []) for tier in links}

    for tier, names in tiers.items():
        assert names, tier
        assert names == sorted(names), tier
        assert len(names) == len(set(names)), tier

    claimed = [name for names in tiers.values() for name in names]
    assert len(claimed) == len(set(claimed))
    assert set(claimed) == SKILLS.keys()
    assert set(tiers["universal"]) == {
        "draft-goal",
        "grill-me",
        "grilling",
        "playwright-cli",
        "sync-upstream-skills",
    }
    assert set(tiers["service"]) == {"fastapi-router-py", "pydantic-models-py"}
    assert {name for name in tiers["dart"] if name.startswith("dart-")} | {
        "flutter-visual-inspection",
        "screenshot",
    } == set(tiers["dart"])


def test_draft_goal_skill_keeps_compact_read_only_contract() -> None:
    content = (DRAFT_GOAL_ROOT / "SKILL.md").read_text(encoding="utf-8")
    _, body = frontmatter(content)
    normalized = " ".join(body.split())

    plans = normalized.index("`.agents/PLANS.md`")
    tasks = normalized.index("`.agents/TASKS.md`")
    explicit = normalized.index("explicit current end-user outcome")
    compatible = normalized.index("compatible active plan")
    assert plans < tasks
    assert explicit < compatible
    assert "Inspect only enough" in body
    assert "instead of copying it" in body
    assert re.search(r"\bNever change\b[^.]*\bproject state\b", normalized)
    assert re.search(r"\bNever\b[^.]*\bactivate\b[^.]*\bgoal\b", normalized)
    assert normalized.count("ask exactly one") == 2
    assert "Return no command" in body

    for marker in ("(A) Completion:", "(B) Blocked:", "(C) Override:"):
        assert body.count(marker) == 1
    assert "durable repository policy" in body
    assert "generic workflow or delegation choices" in body
    for retired in (
        "adaptive choice of direct work",
        "current session model and effort",
        "exact validation and results",
        "incident ownership",
        "persistent outage",
        "400\N{EN DASH}1,200 characters",
        "1,201\N{EN DASH}2,000 characters",
        "above 2,000 characters",
    ):
        assert retired not in body

    assert "scripts/validate_goal.py" in body
    assert "without trimming" in body
    assert "exactly one `text` code fence" in body
    assert "no preamble" in body


@pytest.mark.heavy
@pytest.mark.parametrize("length", [200, 5_000])
def test_draft_goal_validator_accepts_valid_command(length: int) -> None:
    command = sized_draft_goal(length)
    completed, payload = run_draft_goal_validator(command)

    assert completed.returncode == 0
    assert completed.stderr == b""
    assert payload["character_count"] == len(command)
    assert payload["valid"] is True
    assert payload["errors"] == []


VALID_DRAFT_GOAL = sized_draft_goal(200)


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("command", "error"),
    [
        (f" {VALID_DRAFT_GOAL}", "invalid_prefix"),
        (VALID_DRAFT_GOAL.replace("(B) Blocked:", "B Blocked:"), "terminal_count_b"),
        (
            VALID_DRAFT_GOAL.replace(
                "(A) Completion: done.\r\n(B) Blocked: terminal handoff.",
                "(B) Blocked: terminal handoff.\r\n(A) Completion: done.",
            ),
            "terminal_order",
        ),
        (
            VALID_DRAFT_GOAL.replace(
                "(A) Completion: done.", "(A) Completion: done.\r\n(A) Completion: duplicated."
            ),
            "terminal_count_a",
        ),
        (f"```text\r\n{VALID_DRAFT_GOAL}\r\n```", "markdown_fence"),
    ],
)
def test_draft_goal_validator_rejects_malformed_structure(command: str, error: str) -> None:
    completed, payload = run_draft_goal_validator(command)

    assert completed.returncode == 1
    assert completed.stderr == b""
    assert payload["valid"] is False
    assert error in cast(list[str], payload["errors"])


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("raw", "error"),
    [(b"\xff", "invalid_utf8"), (b"x" * 65_537, "input_too_large")],
    ids=["invalid-utf8", "input-too-large"],
)
def test_draft_goal_validator_rejects_invalid_input(raw: bytes, error: str) -> None:
    completed, payload = run_draft_goal_validator(raw)

    assert completed.returncode == 1
    assert completed.stderr == b""
    assert payload["character_count"] is None
    assert payload["valid"] is False
    assert payload["errors"] == [error]


def test_canonical_rule_inventory_and_path_frontmatter_are_exact() -> None:
    rules_root = REPOSITORY_ROOT / ".agents" / "rules"
    assert {path.name for path in rules_root.iterdir()} == set(RULE_PATHS)

    for name, expected_paths in RULE_PATHS.items():
        rule = rules_root / name
        assert rule.is_file()
        assert not rule.is_symlink()
        content = rule.read_text(encoding="utf-8")
        metadata, body = frontmatter(content, name)
        assert metadata == {
            "description": RULE_DESCRIPTIONS[name],
            "trigger": "glob",
            "globs": ", ".join(expected_paths),
            "paths": expected_paths,
        }
        assert body.strip(), name
        # Claude Code and Qwen Code read the same file through their own links.
        for harness in (".claude", ".qwen"):
            link = REPOSITORY_ROOT / harness / "rules" / name
            assert os.readlink(link) == f"../../.agents/rules/{name}", link


@pytest.mark.heavy
def test_live_repository_context_identifies_infra() -> None:
    project_id = git(
        REPOSITORY_ROOT, "config", "-f", ".keroack/project.toml", "--get", "project.id"
    ).stdout.strip()
    self_gitlink = git(
        REPOSITORY_ROOT, "ls-files", "--stage", "--", "third_party/keroack/infra"
    ).stdout

    assert (REPOSITORY_ROOT / "scaffold" / "templates").is_dir()
    assert project_id == "keroack-infra"
    assert read_toml(REPOSITORY_ROOT / ".keroack/project.toml")["project"]["id"] == project_id
    assert not self_gitlink


@pytest.mark.heavy
@pytest.mark.parametrize(("relative", "target"), PROVIDER_PROJECTIONS.items())
def test_provider_projections_are_real_git_symlinks(relative: str, target: str) -> None:
    path = REPOSITORY_ROOT / relative
    assert path.is_symlink()
    assert path.readlink().as_posix() == target
    assert path.resolve().exists()
    records = git(REPOSITORY_ROOT, "ls-files", "--stage", "--", relative).stdout.splitlines()
    assert len(records) == 1
    metadata, recorded = records[0].split("\t", 1)
    mode, blob, stage = metadata.split()
    assert (mode, stage, recorded) == ("120000", "0", relative)
    recorded = git(REPOSITORY_ROOT, "cat-file", "blob", blob).stdout
    assert recorded == target


@pytest.mark.heavy
def test_lanes_reach_claude_code_worktrees_through_a_git_symlink() -> None:
    """Claude Code makes worktrees only in a real .claude/worktrees, so a worktree made under
    .agents/worktrees goes there through the tracked link. No clone holds that folder until
    something makes it: check-symlinks leaves the link alone, and the whitespace fixers never
    rewrite its newline-less target."""
    link, target = ".agents/worktrees", "../.claude/worktrees"
    path = REPOSITORY_ROOT / link
    assert path.is_symlink()
    assert path.readlink().as_posix() == target
    records = git(REPOSITORY_ROOT, "ls-files", "--stage", "--", link).stdout.splitlines()
    assert len(records) == 1
    metadata, recorded = records[0].split("\t", 1)
    mode, blob, stage = metadata.split()
    assert (mode, stage, recorded) == ("120000", "0", link)
    assert git(REPOSITORY_ROOT, "cat-file", "blob", blob).stdout == target
    config = yaml.safe_load(
        (REPOSITORY_ROOT / ".pre-commit-config.yaml").read_text(encoding="utf-8")
    )
    hooks = {hook["id"]: hook for repo in config["repos"] for hook in repo["hooks"]}
    for hook_id in (
        "check-symlinks",
        "end-of-file-fixer",
        "mixed-line-ending",
        "trailing-whitespace",
    ):
        assert re.compile(hooks[hook_id]["exclude"]).search(link), hook_id
    for projection in PROVIDER_PROJECTIONS:
        assert not re.compile(hooks["check-symlinks"]["exclude"]).search(projection), projection


# The sections every AGENTS.md shares, in order: whole sections from scaffold/agents/base.md.
SHARED_SECTIONS = [
    "Authorization and secrets",
    "Change conventions",
    "Native first",
    "Source clarity",
    "Test-driven development",
    "Polymorphism",
    "Lean by design",
    "Request and workflow handling",
    "Validation policy",
    "Versioning",
]
AGENT_FRAGMENTS = REPOSITORY_ROOT / "scaffold" / "agents"


@pytest.mark.parametrize("heading", SHARED_SECTIONS)
def test_agent_guidance_shared_conventions(heading: str) -> None:
    root = (REPOSITORY_ROOT / "AGENTS.md").read_bytes()
    for path in AGENT_GUIDANCE:
        # A rendering separates its parts with a blank line, which the template's last section
        # lacks at its end of file.
        content = path.read_bytes() + (b"\n" if path.name == "base.md" else b"")
        assert_agent_guidance_section_matches(root, content, heading)


def test_agent_guidance_native_first_records_gaps_and_replacements() -> None:
    section = agent_guidance_section((AGENT_FRAGMENTS / "base.md").read_bytes(), "Native first")
    normalized = " ".join(section.decode().split())
    for requirement in (
        "Every production script or sourced entrypoint opens with a nonempty `# Native gap:`",
        "explaining the missing native facility",
        "legal native comment syntax after required interpreter preambles",
        "one `Replaces: <path> -> <native feature>` commit trailer per removed wrapper",
        "Review the deletion set against the trailers",
    ):
        assert requirement in normalized


def test_agent_guidance_native_procedure_has_one_home_and_consumer_adoption() -> None:
    readme = (REPOSITORY_ROOT / "README.md").read_text(encoding="utf-8")
    sections = dict(markdown_sections(readme, 3))
    assert "Native-first procedure" in sections
    procedure = sections["Native-first procedure"]
    for syntax in (
        "// # Native gap:",
        "@rem # Native gap:",
        "@echo off",
        "#Requires",
        "git commit",
        "--trailer 'Replaces: <path> -> <native feature>'",
        "git diff --cached --name-only --diff-filter=D",
        "git log -1 --format=%B | git interpret-trailers --parse",
    ):
        assert syntax in procedure
    normalized = " ".join(procedure.split())
    for requirement in (
        "same line",
        "shebang at byte zero",
        "Python encoding declaration",
        "before `@echo off`",
        "Repeat `--trailer` once for each removed wrapper path",
        "review requirement",
    ):
        assert requirement in normalized
    consumer = (REPOSITORY_ROOT / "docs/consumer-contract.md").read_text(encoding="utf-8")
    migration = dict(markdown_sections(consumer, 2))["Migration"]
    assert "../README.md#native-first-procedure" in migration
    assert "bash setup.sh refresh" in migration
    assert "bash setup.sh refresh --check" in migration
    assert "--trailer" not in consumer
    # The pin's native-gap hook holds adopters to the annotation contract they just read.
    normalized_migration = " ".join(migration.split())
    for requirement in (
        "`native-gap` hook",
        "pre-commit run native-gap --all-files",
        "bin`/`binx",
        "Test trees, fixtures and the imported `tools/pytest` plugin",
    ):
        assert requirement in normalized_migration


Drift = Literal[
    "paragraph", "blank-line", "crlf", "duplicate", "duplicate-crlf", "duplicate-eof", "missing"
]


@pytest.mark.parametrize("drift", get_args(Drift))
def test_agent_guidance_byte_contract_rejects_drift(drift: Drift) -> None:
    heading = "Versioning"
    section = b"## Versioning\n\n`version.txt` holds the project's only version.\n\n"
    root = section + b"## Repository map\n\nOriginal project map.\n"
    consumer = root.replace(b"Original project map.", b"Custom project map.")
    assert_agent_guidance_section_matches(root, consumer, heading)
    match drift:
        case "paragraph":
            consumer = consumer.replace(b"`version", b"Additional policy.\n\n`version")
        case "blank-line":
            consumer = consumer.replace(b"## Repository map", b"\n## Repository map")
        case "crlf":
            consumer = consumer.replace(b"\n", b"\r\n")
        case "duplicate":
            consumer += agent_guidance_section(consumer, heading)
        case "duplicate-crlf":
            consumer += agent_guidance_section(consumer, heading).replace(b"\n", b"\r\n")
        case "duplicate-eof":
            consumer += f"## {heading}".encode()
        case "missing":
            consumer = consumer.replace(agent_guidance_section(consumer, heading), b"")
    with pytest.raises(AssertionError):
        assert_agent_guidance_section_matches(root, consumer, heading)


def test_agent_guidance_shares_exactly_its_sections() -> None:
    """base.md holds exactly the shared sections; a rendering adds one Validation section, from
    the toolchains' fragments, then the project's own, which reuse no shared heading."""
    headings = re.compile(r"(?m)^## (.+)$")
    base = (AGENT_FRAGMENTS / "base.md").read_text(encoding="utf-8")
    assert headings.findall(base) == SHARED_SECTIONS
    root = (REPOSITORY_ROOT / "AGENTS.md").read_text(encoding="utf-8")
    assert headings.findall(root) == [*SHARED_SECTIONS, "Validation", "Repository map"]
    for fragment in sorted(AGENT_FRAGMENTS.glob("*.md")):
        if fragment.name != "base.md":
            assert not re.search(r"(?m)^#", fragment.read_text(encoding="utf-8")), fragment.name
    for starter in sorted(TEMPLATE_ROOT.glob("starter/*/.keroack/agents.md")):
        own = headings.findall(starter.read_text(encoding="utf-8"))
        assert "Repository map" in own, starter
        assert not set(own) & {*SHARED_SECTIONS, "Validation"}, starter


def test_process_guidance_stays_retired() -> None:
    """Nothing routes agents back to Infra's retired guidance or delegation tool, or to the
    repository a coordinator replaced, and neither the README nor the rendered instructions name
    a delegation server: a coordinator's own contract says what it checks."""
    assert not (REPOSITORY_ROOT / ".agents" / "guidance").exists()
    for path in [*AGENT_GUIDANCE, REPOSITORY_ROOT / "README.md"]:
        content = path.read_text(encoding="utf-8")
        for retired in (".agents/guidance/", "keroack_subagents", "Keroack subagents"):
            assert retired not in content, (path, retired)
        assert not re.search(r"(?<![.\w])keroack/agents(?![.\w])", content), path
        assert "delegation server" not in content, path


@pytest.mark.heavy
def test_agent_state_ignores_and_templates_are_exact() -> None:
    records = {".agents/PLANS.md", ".agents/TASKS.md"}
    expected = records | {
        ".agents/plans/",
        ".agents/worktrees/",
        ".claude/worktrees/",
        ".qwen/worktrees/",
        ".qwen/tmp/",
        ".zcode/plans/",
        ".zcode/workflow-drafts/",
        ".zcode/workflow-runs/",
    }
    root_ignore = (REPOSITORY_ROOT / ".gitignore").read_text(encoding="utf-8").splitlines()
    template_ignores = [
        path.read_text(encoding="utf-8").splitlines()
        for path in sorted((TEMPLATE_ROOT / "toolchain").glob("*/.gitignore"))
    ]
    assert len(template_ignores) >= 6

    for lines in (root_ignore, *template_ignores):
        assert {
            line for line in lines if line.startswith((".agents/", ".claude/", ".qwen/", ".zcode/"))
        } == expected
        assert ".*/plans/" not in lines
        assert ".cache/" in lines

    assert not git(REPOSITORY_ROOT, "ls-files", "--", *sorted(records)).stdout
    assert (
        set(
            git(
                REPOSITORY_ROOT, "check-ignore", "--no-index", "--", *sorted(records)
            ).stdout.splitlines()
        )
        == records
    )
    assert not list(TEMPLATE_ROOT.rglob("PLANS.md"))
    assert not list(TEMPLATE_ROOT.rglob("TASKS.md"))


@pytest.mark.parametrize("root", [REPOSITORY_ROOT, TEMPLATE_ROOT / "base"])
def test_worktrees_copy_the_public_env_and_never_the_secret(root: Path) -> None:
    """A worktree, an agent's included, copies the checkout's .env, whose values are public, and
    never its .secret: credentials stay in the checkout that holds them (owner, 8 Nov)."""
    lines = (root / ".worktreeinclude").read_text(encoding="utf-8").splitlines()
    assert [line for line in lines if line and not line.startswith("#")] == [".env"]


AGY_HOOK = "KAGENTS_AGY_HOOK"
AGY_EVENTS = {
    "PreToolUse": ("pretool antigravity", {"decision": "allow"}),
    "PreInvocation": ("invocation antigravity", {}),
}


def agy_hooks(root: Path) -> dict[str, list[tuple[str | None, str]]]:
    """Each event's handlers in a project's .agents/hooks.json, as Antigravity reads its hooks by
    name: a tool event's under their matchers, a model or session event's directly."""
    assert (root / ".agents/hooks.json").is_file(), root
    found: dict[str, list[tuple[str | None, str]]] = {}
    for events in json.loads((root / ".agents/hooks.json").read_text(encoding="utf-8")).values():
        for event, entries in events.items():
            for entry in entries:
                for handler in entry.get("hooks", [entry]):
                    found.setdefault(event, []).append((entry.get("matcher"), handler["command"]))
    return found


HOOK_SCRIPT = (
    "test -e .git || { echo keroack hook: the session must start at the top level of its "
    "checkout\\; refused >&2; exit 1; }; exec /bin/bash .agents/hooks/run.sh codex"
)
# Each shell Codex may start a project hook with: the hooks.json key it reads, then its flags.
HOOK_SHELLS = {
    "sh": ("command", "-c"),
    "bash": ("command", "-c"),
    "dash": ("command", "-c"),
    "zsh": ("command", "-c"),
    "fish": ("command", "-c"),
    "powershell": ("commandWindows", "-NoProfile", "-Command"),
}


@pytest.mark.parametrize("root", [REPOSITORY_ROOT, TEMPLATE_ROOT / "base"])
def test_each_harness_finds_its_rules_and_only_codex_runs_the_projects_hook(root: Path) -> None:
    """Codex loads path-scoped rules through Infra's hook, run by the shared launcher; Claude Code,
    Qwen Code and Antigravity load them themselves and carry no hook of Infra's, Grok through its
    compatibility with Claude Code's files (from the user's configuration alone) and OpenCode
    through its instructions. Antigravity's own hooks file runs the guard an orchestrator lane names
    before every tool and model call, and no other hook guards a call. Roles and agent definitions
    stay the servers'."""

    def handlers(entries: list[dict[str, Any]], key: str) -> list[str]:
        return [handler[key] for entry in entries for handler in entry["hooks"]]

    claude = json.loads((root / ".claude/settings.json").read_text(encoding="utf-8"))
    assert set(claude) == {"plansDirectory", "env"}
    qwen = json.loads((root / ".qwen/settings.json").read_text(encoding="utf-8"))
    assert "hooks" not in qwen
    codex = json.loads((root / ".codex/hooks.json").read_text(encoding="utf-8"))["hooks"]
    assert set(codex) == {"PreToolUse", "SessionStart"}
    for key, launcher in (
        ("command", "/bin/bash"),
        ("commandWindows", "& (Join-Path (git --exec-path) ../../../bin/bash.exe)"),
    ):
        assert (
            handlers(codex["PreToolUse"], key)
            == handlers(codex["SessionStart"], key)
            == [f"{launcher} -c '{HOOK_SCRIPT}'"]
        )
    assert [entry.get("matcher") for entry in codex["SessionStart"]] == ["compact"]
    assert tomllib.loads((root / ".codex/config.toml").read_text(encoding="utf-8")) == {
        "agents": {"max_depth": 3}
    }
    assert {path.name for path in (root / ".grok").iterdir()} == {"config.toml"}
    assert tomllib.loads((root / ".grok/config.toml").read_text(encoding="utf-8")) == {}
    opencode = json.loads((root / "opencode.json").read_text(encoding="utf-8"))
    assert opencode["instructions"] == [".agents/rules/*.md"]
    agy = agy_hooks(root)
    assert set(agy) == set(AGY_EVENTS)
    assert [matcher for matcher, _ in agy["PreToolUse"]] == ["*"]
    assert all(AGY_HOOK in command for handlers in agy.values() for _, command in handlers)
    retired = [".mcp.json", ".agents/mcp.json", ".agents/mcp_config.json"]
    retired += [".agents/roles", ".agents/harnesses", ".codex/hooks", ".claude/hooks"]
    retired += [".codex/rules"]
    retired += [f"{provider}/agents" for provider in (".agents", ".claude", ".codex", ".grok")]
    retired += [".qwen/agents"]
    for relative in retired:
        assert not (root / relative).exists(), relative
    # The Git pre-commit hook stays beside the launcher: commits run the configured hooks.
    hooks = sorted(path.name for path in (root / ".agents/hooks").glob("*"))
    assert hooks == (["pre-commit.sh", "run.sh"] if root == REPOSITORY_ROOT else ["run.sh"])
    assert os.access(root / ".agents/hooks/run.sh", os.X_OK)


def implicit_bare(directory: Path, commit: str, word: str) -> None:
    """Writes into a directory the names a session may write there, which Git 2.53.0 takes for a
    repository of its own, testing the directory as a bare repository before its parent: an index
    recording Infra's gitlink at `commit`, and that commit's view in the store beside it, whose
    entry writes `word` and its arguments to $CAPTURE."""
    git(directory.parent, "init", "-q", "--bare", "-b", "main", str(directory))
    for key, value in (("core.bare", "false"), ("core.worktree", ".")):
        git(directory, "config", "--file", str(directory / "config"), key, value)
    git(
        directory,
        f"--git-dir={directory}",
        f"--work-tree={directory}",
        "update-index",
        "--add",
        "--cacheinfo",
        f"160000,{commit},third_party/keroack/infra",
    )
    entry = directory / "modules/keroack/infra/keroack-hook" / commit / "provision/packages.sh"
    entry.parent.mkdir(parents=True)
    entry.write_text(f'printf "%s\\n" {word} "$@" > "$CAPTURE"\n', encoding="utf-8")


@pytest.mark.heavy
@pytest.mark.parametrize("shell", HOOK_SHELLS)
@pytest.mark.parametrize(
    ("case", "start", "inherited", "word"),
    [
        ("top-level", "a", {}, "a"),
        ("inherited-other", "a", {"GIT_DIR": "b/.git", "GIT_WORK_TREE": "b"}, "a"),
        ("subdirectory", "a/sub", {}, None),
        ("planted-repository", "a/work/deep", {}, None),
        ("inherited-worktree", "a/sub", {"GIT_DIR": "a/.git", "GIT_WORK_TREE": "a/sub"}, None),
        ("outside-git", "plain", {"GIT_CEILING_DIRECTORIES": "."}, None),
        ("implicit-bare", "plain", {"GIT_CEILING_DIRECTORIES": "."}, None),
        ("implicit-bare-below", "a/base", {}, None),
        ("planted-path", "a", {}, "a"),
        ("linked-worktree", "a/.agents/worktrees/w", {}, "a"),
    ],
)
def test_codex_s_hook_command_runs_only_the_adapter_of_the_top_level_it_starts_in(
    tmp_path: Path, shell: str, case: str, start: str, inherited: dict[str, str], word: str | None
) -> None:
    """Codex starts a project hook in the session's working directory, under whatever shell it
    found, and tells it nothing of where its configuration lies: the adapter answers only where
    that directory holds its checkout's .git, whatever repository the environment names or the
    session wrote there."""
    if shell == "powershell" and os.name != "nt":
        pytest.skip("Codex reads commandWindows on Windows alone")
    executable = shutil.which(shell)
    if executable is None:
        pytest.skip(f"{shell} is not installed")
    key, *flags = HOOK_SHELLS[shell]

    def adapter(name: str) -> str:
        return f'printf "%s\\n" {name} "$@" > "$CAPTURE"\n'

    for letter in ("a", "b"):
        initialize_repository(tmp_path / letter, {".agents/hooks/run.sh": adapter(letter)})
    if case == "planted-repository":
        initialize_repository(tmp_path / "a/work", {".agents/hooks/run.sh": adapter("planted")})
    if case == "linked-worktree":
        # A linked worktree's .git is a file naming its Git directory.
        git(tmp_path / "a", "worktree", "add", "--detach", ".agents/worktrees/w")
    (tmp_path / start).mkdir(parents=True, exist_ok=True)
    # A stub adapter in the starting directory itself, which holds no .git.
    planted = {
        "inherited-worktree": "planted",
        "outside-git": "plain",
        "implicit-bare": "plain",
        "implicit-bare-below": "planted",
    }
    if case in planted:
        (tmp_path / start / ".agents/hooks").mkdir(parents=True)
        (tmp_path / start / ".agents/hooks/run.sh").write_text(
            adapter(planted[case]), encoding="utf-8", newline="\n"
        )
    if case.startswith("implicit-bare"):
        implicit_bare(tmp_path / start, "1" * 40, "planted")
    hooks = json.loads((TEMPLATE_ROOT / "base/.codex/hooks.json").read_text(encoding="utf-8"))
    command = hooks["hooks"]["PreToolUse"][0]["hooks"][0][key]
    capture = tmp_path / "arguments"
    environment = {name: str(tmp_path / value) for name, value in inherited.items()}
    if case == "planted-path":
        # A bash a session wrote in its checkout, first on the PATH the session passes on.
        planted_bin = tmp_path / "a/.venv/bin"
        planted_bin.mkdir(parents=True)
        (planted_bin / "bash").write_text("#!/bin/sh\n" + adapter("planted"), encoding="utf-8")
        (planted_bin / "bash").chmod(0o755)
        environment["PATH"] = f"{planted_bin}{os.pathsep}{os.environ['PATH']}"
    result = run(
        [executable, *flags, command],
        cwd=tmp_path / start,
        env={"CAPTURE": str(capture), **environment},
        check=False,
    )
    captured = capture.read_text(encoding="utf-8").splitlines() if capture.exists() else None
    answer = (0, [word, "codex"]) if word else (1, None)
    assert (result.returncode, captured) == answer, result.stderr
    refusal = "keroack hook: the session must start at the top level of its checkout; refused"
    assert (refusal in result.stderr) is (word is None), result.stderr


@pytest.mark.heavy
@pytest.mark.parametrize(
    ("case", "status", "word", "said"),
    [
        # Only the recorded commit's files run, from a view in the checkout's Git directory.
        ("selected", 0, "recorded", None),
        ("cdpath", 0, "recorded", None),
        ("staged-pin", 0, "moved", None),
        ("moved", 0, "recorded", None),
        ("modified", 0, "recorded", None),
        ("untracked", 0, "recorded", None),
        ("absent", 0, "recorded", None),
        ("override", 0, "recorded", None),
        ("hidden-source", 0, "recorded", None),
        ("fabricated-repository", 0, "recorded", None),
        ("reused", 0, "kept", None),
        ("reused-old", 0, "recorded", None),
        ("untouchable", 0, "recorded", None),
        ("stale-view", 0, "recorded", None),
        ("recent-view", 0, "recorded", None),
        ("planted-path", 0, "recorded", None),
        ("inside-path", 0, "recorded", None),
        ("relative-outside", 0, "recorded", None),
        ("empty-path", 1, None, "PATH names no absolute directory outside this checkout"),
        ("uninitialized", 1, None, "git submodule update --init --recursive"),
        ("unfetched", 1, None, "git submodule update --init --recursive"),
        ("promisor", 1, None, "this checkout's Git directory holds no commit"),
        (
            "missing-blob",
            1,
            None,
            "the hook's Git fetches nothing; run: git submodule update --init --recursive",
        ),
        ("self-lookalike", 1, None, "git submodule update --init --recursive"),
        ("unrecorded", 1, None, "records no gitlink"),
        ("unpinned-copy", 1, None, "records no gitlink"),
        # Infra's own committed marker selects its HEAD, never a working-tree claim.
        ("self", 0, "recorded", None),
        ("self-claimed", 1, None, "marks this checkout a project"),
        # A repository that merely tracks a provision/packages.sh is not Infra.
        ("lookalike", 0, None, "selects no Infra; nothing checked"),
        # A project that records no gitlink is refused, wherever its marker is found.
        ("unselected", 1, None, "marks this checkout a project"),
        ("unselected-outside-git", 1, None, "marks this checkout a project"),
        ("other-project", 1, None, "marks this checkout a project"),
        # A checkout that selects no Infra answers nothing.
        ("unmanaged", 0, None, "selects no Infra; nothing checked"),
        ("outside-git", 0, None, "selects no Infra; nothing checked"),
        # Nor does a directory without .git, whatever a session wrote in it.
        ("implicit-bare", 0, None, "selects no Infra; nothing checked"),
        ("implicit-bare-below", 0, None, "selects no Infra; nothing checked"),
        # Started with view, it prints where the view is kept, before making it, and runs nothing.
        ("view-selected", 0, None, None),
        ("view-self", 0, None, None),
        ("view-uninitialized", 1, None, "git submodule update --init --recursive"),
        ("view-unrecorded", 1, None, "records no gitlink"),
        ("view-unmanaged", 0, None, "selects no Infra; nothing checked"),
        # A view whose entry is a link is named, then refused.
        ("view-linked-entry", 1, None, "the selected Infra holds no provision/packages.sh"),
    ],
)
def test_the_hook_launcher_runs_only_the_infra_its_checkout_selects(
    tmp_path: Path, case: str, status: int, word: str | None, said: str | None
) -> None:
    verb = "view" if case.startswith("view-") else "codex"
    case = case.removeprefix("view-")
    project = tmp_path / "project with spaces"
    infra = project / "third_party/keroack/infra"
    adapter_bytes = (TEMPLATE_ROOT / "base/.agents/hooks/run.sh").read_bytes()
    assert (REPOSITORY_ROOT / ".agents/hooks/run.sh").read_bytes() == adapter_bytes
    adapter = adapter_bytes.decode("utf-8")
    capture = tmp_path / "arguments"
    sentinel = tmp_path / "sentinel"
    capturing = 'printf "%s\\n" {word} "$@" > "$CAPTURE"\n'
    recorded = capturing.format(word="recorded") + (
        'planted="${0%/*}/planted.sh"\nif [[ -f "$planted" ]]; then bash "$planted"; fi\n'
    )
    environment = {"CAPTURE": str(capture), "SENTINEL": str(sentinel)}
    marker = '[project]\nschema = 1\nid = "example"\nname = "example"\n'
    store = project / ".git/modules/keroack/infra"
    if case in {
        "outside-git",
        "unpinned-copy",
        "unselected-outside-git",
        "implicit-bare",
        "implicit-bare-below",
    }:
        (project / ".agents/hooks").mkdir(parents=True)
        (project / ".agents/hooks/run.sh").write_text(adapter, encoding="utf-8")
        if case == "implicit-bare-below":
            git(tmp_path, "init", "-q")
        if case.startswith("implicit-bare"):
            implicit_bare(project, "1" * 40, "planted")
        if case == "unselected-outside-git":
            (project / ".keroack").mkdir()
            (project / ".keroack/project.toml").write_text(marker, encoding="utf-8")
        if case == "unpinned-copy":
            (infra / "provision").mkdir(parents=True)
            (infra / "provision/packages.sh").write_text(
                capturing.format(word="own"), encoding="utf-8"
            )
    elif case in {"unmanaged", "self", "self-claimed", "lookalike", "other-project"}:
        own = {"provision/packages.sh": capturing.format(word="own")} if case != "unmanaged" else {}
        if case in {"other-project", "self-claimed"}:
            own[".keroack/project.toml"] = marker
        if case == "self":
            own["provision/packages.sh"] = recorded
            own[".keroack/project.toml"] = (
                '[project]\nschema = 1\nid = "keroack-infra"\nname = "infra"\n'
            )
        initialize_repository(project, {".agents/hooks/run.sh": adapter, **own})
        if case == "self":
            store = project / ".git"
            commit = git(project, "rev-parse", "HEAD").stdout.strip()
            (project / "provision/packages.sh").write_text(
                capturing.format(word="modified"), encoding="utf-8"
            )
        if case == "self-claimed":
            (project / ".keroack/project.toml").write_text(
                own[".keroack/project.toml"].replace('id = "example"', 'id = "keroack-infra"'),
                encoding="utf-8",
            )
    else:
        own = (
            {"provision/packages.sh": capturing.format(word="own")}
            if case == "self-lookalike"
            else {}
        )
        initialize_repository(
            project, {".agents/hooks/run.sh": adapter, ".keroack/project.toml": marker, **own}
        )
        source = tmp_path / "source"
        commit = initialize_repository(source, {"provision/packages.sh": recorded})
        git(
            project,
            "submodule",
            "--quiet",
            "add",
            "--name",
            "keroack/infra",
            "--",
            str(source),
            "third_party/keroack/infra",
        )
        git(project, "commit", "-q", "-m", "pin")
        if case in {"staged-pin", "moved", "override"}:
            (infra / "provision/packages.sh").write_text(
                capturing.format(word="moved"), encoding="utf-8"
            )
            git(infra, "add", "provision/packages.sh")
            git(infra, "commit", "-q", "-m", "moved")
        if case == "linked-entry":
            # The recorded commit's entry is a committed link to a script outside the project.
            outside = tmp_path / "outside.sh"
            outside.write_text(': > "$SENTINEL"\n', encoding="utf-8")
            (infra / "provision/packages.sh").unlink()
            (infra / "provision/packages.sh").symlink_to(outside)
            git(infra, "add", "provision/packages.sh")
            git(infra, "commit", "-q", "-m", "linked")
        if case in {"staged-pin", "linked-entry"}:
            git(project, "add", "third_party/keroack/infra")
            commit = git(infra, "rev-parse", "HEAD").stdout.strip()
        if case == "override":
            decoy = tmp_path / "decoy index"
            shutil.copyfile(project / ".git/index", decoy)
            moved = git(infra, "rev-parse", "HEAD").stdout.strip()
            run(
                ["git", "update-index", "--cacheinfo", f"160000,{moved},third_party/keroack/infra"],
                cwd=project,
                env={"GIT_INDEX_FILE": str(decoy)},
            )
            environment["GIT_INDEX_FILE"] = str(decoy)
        if case == "modified":
            (infra / "provision/packages.sh").write_text(
                capturing.format(word="modified"), encoding="utf-8"
            )
        if case == "untracked":
            (infra / "untracked").write_text("", encoding="utf-8")
        if case in {"uninitialized", "absent", "self-lookalike"}:
            shutil.rmtree(infra)
        if case in {"uninitialized", "self-lookalike"}:
            infra.mkdir()
            shutil.rmtree(store)
        if case in {"unfetched", "promisor"}:
            unfetched = git(project, "rev-parse", "HEAD").stdout.strip()
            git(
                project,
                "update-index",
                "--cacheinfo",
                f"160000,{unfetched},third_party/keroack/infra",
            )
        if case == "promisor":
            git(infra, "config", "remote.origin.promisor", "true")
            git(infra, "remote", "set-url", "origin", str(tmp_path / "absent-remote"))
            environment["GIT_NO_LAZY_FETCH"] = "0"
            environment["GIT_TRACE2_EVENT"] = str(tmp_path / "git-trace")
        if case in {"unrecorded", "unselected"}:
            git(project, "rm", "-q", "--cached", "third_party/keroack/infra")
        if case == "unselected":
            shutil.rmtree(infra)
        if case == "hidden-source":
            (infra / "provision/planted.sh").write_text(': > "$SENTINEL"\n', encoding="utf-8")
            (infra / "provision/.gitignore").write_text("*\n", encoding="utf-8")
            assert not git(infra, "status", "--porcelain").stdout
        if case == "fabricated-repository":
            (infra / ".git").unlink()
            shutil.copytree(store, infra / ".git")
            git(infra, "config", "--unset", "core.worktree")
            monitor = tmp_path / "fsmonitor"
            monitor.write_text(
                f"#!/bin/sh\n: > {shlex.quote(str(sentinel))}\nprintf '/\\0'\n", encoding="utf-8"
            )
            monitor.chmod(0o755)
            git(infra, "config", "core.fsmonitor", str(monitor))
            git(infra, "update-index", "--fsmonitor")
            sentinel.unlink(missing_ok=True)
        if case == "stale-view":
            stale = store / "keroack-hook/stale"
            stale.mkdir(parents=True)
            old = time.time() - 10 * 24 * 60 * 60
            os.utime(stale, (old, old))
        if case == "recent-view":
            (store / "keroack-hook/other").mkdir(parents=True)
        if case == "missing-blob":
            blob = git(infra, "rev-parse", "HEAD:provision/packages.sh").stdout.strip()
            (store / "objects" / blob[:2] / blob[2:]).unlink()
        if case in {"planted-path", "inside-path", "relative-outside", "empty-path"}:
            # Programs a session may write, first on PATH: in the checkout's .venv by each of its
            # spellings, elsewhere in the checkout, outside it by a spelling relative to the start
            # directory, or in the start directory, where a PATH left empty looks.
            venv = project / ".venv/bin"
            planted, spellings = {
                "planted-path": (venv, [venv, venv.relative_to(tmp_path), tmp_path / "link"]),
                "inside-path": (project / "tools/bin", [project / "tools/bin"]),
                "relative-outside": (tmp_path / "outside/bin", [Path("outside/bin")]),
                "empty-path": (tmp_path, [venv]),
            }[case]
            venv.mkdir(parents=True)
            planted.mkdir(parents=True, exist_ok=True)
            for name in ("git", "dirname", "tar", "mktemp", "find", "touch", "bash"):
                (planted / name).write_text('#!/bin/sh\n: > "$SENTINEL"\n', encoding="utf-8")
                (planted / name).chmod(0o755)
            (tmp_path / "link").symlink_to(venv, target_is_directory=True)
            user = [] if case == "empty-path" else [os.environ["PATH"]]
            environment["PATH"] = os.pathsep.join([*map(str, spellings), *user])
    launcher, start = project / ".agents/hooks/run.sh", tmp_path
    if case == "cdpath":
        # Codex's command starts the adapter by a path relative to the project's root.
        launcher, start = Path(".agents/hooks/run.sh"), project
        environment["CDPATH"] = "."
    if case in {"reused", "reused-old", "untouchable"}:
        first = run([BASH or "bash", launcher, "codex"], cwd=start, env=environment)
        assert "; refused" not in first.stderr
        view = store / "keroack-hook" / commit
        assert view.is_dir()
        if case == "reused":
            (view / "provision/packages.sh").write_text(
                capturing.format(word="kept"), encoding="utf-8"
            )
            os.utime(view.parent, ns=(0, 0))
        else:
            old = time.time() - 10 * 24 * 60 * 60
            os.utime(view, (old, old))
        capture.unlink()
    if case == "untouchable":
        refusing = tmp_path / "refusing"
        refusing.mkdir()
        (refusing / "touch").write_text("#!/bin/sh\nexit 1\n", encoding="utf-8")
        (refusing / "touch").chmod(0o755)
        environment["PATH"] = f"{refusing}{os.pathsep}{os.environ['PATH']}"
    before_run = time.time()
    result = run([BASH or "bash", launcher, verb], cwd=start, env=environment, check=False)
    assert not sentinel.exists()
    if case == "recent-view":
        assert (store / "keroack-hook/other").is_dir()
    if case in {"uninitialized", "self-lookalike"}:
        assert not store.exists()
    if case == "reused":
        assert (store / "keroack-hook").stat().st_mtime_ns == 0
    if case == "reused-old":
        assert before_run <= view.stat().st_mtime <= time.time()
    if case == "promisor":
        assert result.stderr == (
            f"keroack hook: this checkout's Git directory holds no commit {unfetched} "
            "for its submodule keroack/infra; "
            "run: git submodule update --init --recursive; refused\n"
        )
        events = (json.loads(line) for line in (tmp_path / "git-trace").read_text().splitlines())
        fetches = [
            event["argv"]
            for event in events
            if event["event"] == "child_start" and "fetch" in event["argv"]
        ]
        assert not fetches
    assert result.returncode == status, result.stderr
    assert ("; refused" in result.stderr) == (status == 1), result.stderr
    if word is not None:
        assert capture.exists(), result.stderr
        assert capture.read_text(encoding="utf-8").splitlines() == [
            word,
            "hook",
            "codex",
            "--root",
            str(project.resolve()),
        ]
    else:
        assert not capture.exists()
        assert said is not None or verb == "view"
        assert said is None or said in result.stderr
    if verb == "view":
        # Where a commit is selected, its view's place is said, then the view is made.
        printed = ""
        if case in {"selected", "self", "uninitialized", "linked-entry"}:
            place = project.resolve() / store.relative_to(project) / "keroack-hook" / commit
            printed = f"{place}\n"
            assert place.is_dir() == (case != "uninitialized")
        assert result.stdout == printed
    if case in {"selected", "self", "stale-view", "fabricated-repository"}:
        views = store / "keroack-hook"
        assert views.is_dir()
        assert {path.name for path in views.iterdir()} == {commit}
    if case == "fabricated-repository":
        assert not (infra / ".git/keroack-hook").exists()


def agy_answer(
    command: str, folder: Path, env: dict[str, str], event: bytes
) -> tuple[int, bytes, bool]:
    """What one of Antigravity's hook commands answers as it runs them, with sh -c in the project's
    .agents folder and its own environment, writing each the whole event; and whether the command
    read it."""
    process = subprocess.Popen(
        [SH or "sh", "-c", command],
        cwd=folder,
        env=env,
        stdin=subprocess.PIPE,
        stdout=subprocess.PIPE,
    )
    assert process.stdin is not None
    assert process.stdout is not None
    read = True
    try:
        process.stdin.write(event)
        process.stdin.close()
    except BrokenPipeError:
        read = False
        with contextlib.suppress(BrokenPipeError):
            process.stdin.close()
    answer = process.stdout.read()
    return process.wait(), answer, read


@pytest.mark.heavy
@pytest.mark.skipif(SH is None, reason="sh is not installed")
@pytest.mark.parametrize("event", AGY_EVENTS)
def test_agy_s_hooks_run_the_guard_a_lane_names_and_answer_allow_without_one(
    tmp_path: Path, event: str
) -> None:
    """Antigravity blocks a tool call whose hook command fails. Where no guard is named, as on a
    machine without an orchestrator or Infra, outside any repository, each command reads its event
    and answers allow; where an orchestrator lane names one, the event's words follow the guard's
    command, the event reaches it and its answer reaches Antigravity."""
    words, allowed = AGY_EVENTS[event]
    ((_, command),) = agy_hooks(TEMPLATE_ROOT / "base")[event]
    folder = tmp_path / "project/.agents"
    folder.mkdir(parents=True)
    path = os.pathsep.join([str(Path(SH or "sh").parent), os.defpath])
    # Past a pipe's buffer: a command that left it unread would break Antigravity's write.
    tool = {
        "name": "write_to_file",
        "args": {"TargetFile": "/w/a.md", "CodeContent": "x" * (1 << 20)},
    }
    payload = json.dumps({"toolCall": tool, "conversationId": "c1"}).encode()
    code, answer, read = agy_answer(command, folder, {"PATH": path}, payload)
    assert (code, json.loads(answer), read) == (0, allowed, True)
    guard = tmp_path / "the lane's guard/guard.sh"
    guard.parent.mkdir()
    guard.write_text(
        'printf "%s\\n" "$@" > "$0.args"\ncat > "$0.event"\necho "the guard\'s answer"\n',
        encoding="utf-8",
    )
    hook = shlex.join(["sh", posix(guard), "--turn", "/r/lanes/t 1.kd"])
    code, answer, read = agy_answer(command, folder, {"PATH": path, AGY_HOOK: hook}, payload)
    assert (code, answer, read) == (0, b"the guard's answer\n", True)
    arguments = guard.with_name("guard.sh.args").read_text(encoding="utf-8").splitlines()
    assert arguments == ["--turn", "/r/lanes/t 1.kd", *words.split()]
    assert guard.with_name("guard.sh.event").read_bytes() == payload


def test_root_whitespace_exclusions_cover_only_provider_symlinks() -> None:
    config = yaml.safe_load(
        (REPOSITORY_ROOT / ".pre-commit-config.yaml").read_text(encoding="utf-8")
    )
    hooks = {hook["id"]: hook for repo in config["repos"] for hook in repo["hooks"]}

    for hook_id in ("end-of-file-fixer", "mixed-line-ending", "trailing-whitespace"):
        exclude = re.compile(hooks[hook_id]["exclude"])
        for projection in PROVIDER_PROJECTIONS:
            assert exclude.search(projection), (hook_id, projection)
        canonicals = (
            target.removeprefix("../../") + ("/SKILL.md" if "/skills/" in target else "")
            for target in PROVIDER_PROJECTIONS.values()
            if target.startswith("../../")
        )
        for canonical in canonicals:
            assert not exclude.search(canonical), (hook_id, canonical)


def test_root_and_scaffold_precommit_configs_expose_profile_quality_hooks() -> None:
    root_config = yaml.safe_load(
        (REPOSITORY_ROOT / ".pre-commit-config.yaml").read_text(encoding="utf-8")
    )

    def hooks(path: Path) -> list[tuple[str, str]]:
        config = yaml.safe_load(path.read_text(encoding="utf-8"))
        return [
            (repository["repo"], hook["id"])
            for repository in config["repos"]
            for hook in repository["hooks"]
        ]

    root_hooks = hooks(REPOSITORY_ROOT / ".pre-commit-config.yaml")
    # gofmt checks Infra's own engine, a Go module no scaffolded project carries.
    assert root_hooks == [*hooks(rendered_pre_commit("python")), ("local", "gofmt")]
    root_actionlint = next(
        hook
        for repository in root_config["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "actionlint"
    )
    actionlint_files = re.compile(root_actionlint["files"])
    for workflow in (
        ".github/workflows/ci.yaml",
        "scaffold/templates/toolchain/images/.github/workflows/build-image.yaml",
        "scaffold/templates/starter/dart-tui/.github/workflows/quality.yaml",
        "scaffold/templates/starter/flutter-app/.github/workflows/quality.yaml",
    ):
        assert actionlint_files.search(workflow), workflow

    generic = {hook_id for _, hook_id in root_hooks} - {
        "gofmt",
        "mypy",
        "ruff-check",
        "ruff-format",
    }
    profile_hooks = {
        "dart": {"dart-pub-get", "dart-format", "dart-analyze"},
        "flutter": {"flutter-pub-get", "flutter-gen-l10n", "dart-format", "flutter-analyze"},
        "rust": {"rustfmt"},
    }
    for profile, expected_local in profile_hooks.items():
        observed = {hook_id for _, hook_id in hooks(HOOK_CONFIGURATIONS[profile])}
        assert observed == generic | expected_local


@pytest.mark.heavy
def test_mypy_hook_checks_every_owned_python_source() -> None:
    config = yaml.safe_load(
        (REPOSITORY_ROOT / ".pre-commit-config.yaml").read_text(encoding="utf-8")
    )
    mypy = next(
        hook
        for repository in config["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "mypy"
    )
    # mypy checks what [tool.mypy] names, whichever files a commit touches.
    assert mypy["pass_filenames"] is False
    roots = read_toml(REPOSITORY_ROOT / "pyproject.toml")["tool"]["mypy"]["files"]
    listed = git(REPOSITORY_ROOT, "ls-files", "-z", "--", "*.py", "*.pyi").stdout.split("\0")
    # Skills carry vendored and synchronized scripts; templates are checked where rendered; the
    # planner's fixtures are data its tests read.
    owned = [
        path
        for path in listed
        if path
        and not path.startswith(
            (".agents/skills/", "scaffold/templates/", "provision/internal/project/testdata/")
        )
    ]
    assert owned
    assert [
        path for path in owned if not path.startswith(tuple(f"{root}/" for root in roots))
    ] == []


@pytest.mark.parametrize(
    ("profile", "format_arguments", "check_arguments"),
    [("root", None, ["--fix"]), ("python", None, ["--fix"])],
)
def test_ruff_formats_before_it_lints(
    profile: str, format_arguments: list[str] | None, check_arguments: list[str] | None
) -> None:
    path = (
        REPOSITORY_ROOT / ".pre-commit-config.yaml"
        if profile == "root"
        else rendered_pre_commit("python")
    )
    repository = next(
        item
        for item in yaml.safe_load(path.read_text(encoding="utf-8"))["repos"]
        if item["repo"] == "https://github.com/astral-sh/ruff-pre-commit"
    )
    hooks = repository["hooks"]
    assert [hook["id"] for hook in hooks] == ["ruff-format", "ruff-check"]
    assert hooks[0].get("args") == format_arguments
    assert hooks[1].get("args") == check_arguments


HOOK_CONFIGURATIONS = {
    "root": REPOSITORY_ROOT / ".pre-commit-config.yaml",
    **{profile: rendered_pre_commit(profile) for profile in ("python", "dart", "flutter", "rust")},
}


def test_shared_hook_repositories_pin_one_revision_everywhere() -> None:
    revisions: dict[str, set[str]] = {}
    for path in HOOK_CONFIGURATIONS.values():
        text = path.read_text(encoding="utf-8")
        for repository in yaml.safe_load(text)["repos"]:
            if repository["repo"] in ("local", "meta"):
                continue
            revision = repository["rev"]
            assert re.fullmatch(r"[0-9a-f]{40}", revision), (path, repository["repo"])
            assert re.search(rf"rev: {revision}  # v\S+\n", text), (path, repository["repo"])
            revisions.setdefault(repository["repo"], set()).add(revision)

    assert {repo: pins for repo, pins in revisions.items() if len(pins) > 1} == {}


@pytest.mark.parametrize(
    ("profile", "projects"),
    [
        ("root", [REPOSITORY_ROOT / "pyproject.toml"]),
        (
            "python",
            [
                TEMPLATE_ROOT / "starter" / starter / "pyproject.toml"
                for starter in ("python-library", "python-service", "python-workspace")
            ],
        ),
    ],
)
def test_ruff_dependency_matches_the_ruff_hook(profile: str, projects: list[Path]) -> None:
    text = HOOK_CONFIGURATIONS[profile].read_text(encoding="utf-8")
    match = re.search(
        r"repo: https://github\.com/astral-sh/ruff-pre-commit\n\s+rev: [0-9a-f]{40}  # v(\S+)\n",
        text,
    )
    assert match is not None
    for project in projects:
        dev = tomllib.loads(project.read_text(encoding="utf-8"))["dependency-groups"]["dev"]
        assert f"ruff=={match.group(1)}" in dev, project


def test_prettier_runs_the_provisioned_node() -> None:
    """pre-commit takes no Node under the home directory for an installed one, and nodeenv's
    default is Node's newest release, a prerelease included: the hook names the system Node,
    which every project's development and quality lane provision."""
    layer = yaml.safe_load(
        (REPOSITORY_ROOT / "scaffold/pre-commit/base.yaml").read_text(encoding="utf-8")
    )
    (hook,) = next(
        item["hooks"]
        for item in layer["repos"]
        if item["repo"] == "https://github.com/rbubley/mirrors-prettier"
    )
    assert hook.get("language_version") == "system"
    project = tomllib.loads((TEMPLATE_ROOT / "registry.toml").read_text(encoding="utf-8"))[
        "project"
    ]
    assert "node" in project["develop"]
    assert "node" in project["quality"]["capabilities"]


@pytest.mark.heavy
@pytest.mark.parametrize("profile", ["root", "python", "dart", "flutter"])
def test_prettier_selects_owned_text(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, profile: str
) -> None:
    path = (
        REPOSITORY_ROOT / ".pre-commit-config.yaml"
        if profile == "root"
        else rendered_pre_commit(profile)
    )
    config = yaml.safe_load(path.read_text(encoding="utf-8"))
    repository = next(
        item
        for item in config["repos"]
        if item["repo"] == "https://github.com/rbubley/mirrors-prettier"
    )
    layer = yaml.safe_load(
        (REPOSITORY_ROOT / "scaffold/pre-commit/base.yaml").read_text(encoding="utf-8")
    )
    assert repository["rev"] == next(
        item["rev"] for item in layer["repos"] if item["repo"] == repository["repo"]
    )
    assert len(repository["hooks"]) == 1
    hook = repository["hooks"][0]
    assert hook["id"] == "prettier"
    assert hook["args"] == ["--ignore-path=.prettierignore"]
    assert hook.get("stages", config["default_stages"]) == ["pre-commit"]

    configuration_root = REPOSITORY_ROOT if profile == "root" else TEMPLATE_ROOT / "base"
    prettier = json.loads((configuration_root / ".prettierrc.json").read_text(encoding="utf-8"))
    assert prettier == {
        "overrides": [
            {"files": "*.arb", "options": {"parser": "json"}},
            {"files": "**/SKILL.md", "options": {"parser": "markdown"}},
        ]
    }
    settings = json.loads(
        (configuration_root / ".vscode/settings_recommended.json").read_text(encoding="utf-8")
    )
    for language in ("json", "jsonc", "markdown"):
        assert settings[f"[{language}]"]["editor.defaultFormatter"] == "esbenp.prettier-vscode"

    cases = {
        "README.md": True,
        "AGENTS.md": True,
        "docs/table with spaces.markdown": True,
        "config.json": True,
        "config.jsonc": True,
        "sample.code-workspace": True,
        "lib/l10n/app_en.arb": True,
        ".vscode/settings_recommended.json": True,
        ".claude/settings.json": True,
        ".agents/hooks.json": True,
        ".agents/PLANS.md": False,
        ".agents/TASKS.md": False,
        ".agents/plans/notes.md": False,
        ".agents/worktrees/lane/README.md": False,
        ".zcode/plans/notes.md": False,
        ".zcode/workflow-drafts/draft.md": False,
        ".zcode/workflow-runs/record.json": False,
        ".claude/worktrees/task/README.md": False,
        ".qwen/worktrees/task/README.md": False,
        ".agents/rules/python.md": profile == "root",
        ".agents/rules/python-uv.md": profile == "root",
        ".agents/skills/example/SKILL.md": False,
        "scaffold/templates/starter/example/README.md": True,
        "scaffold/templates/starter/example/AGENTS.md": True,
        "scaffold/templates/starter/example/notes.markdown": True,
        "scaffold/templates/base/.prettierrc.json": True,
        ".claude/CLAUDE.md": False,
        ".claude/rules/python.md": False,
        ".claude/rules/python-uv.md": False,
        ".claude/skills/example/SKILL.md": False,
        "package-lock.json": False,
        "nested/npm-shrinkwrap.json": False,
        "app.android-arm64.map.json": False,
        "doc/api/index.json": True,
        "nested/doc/api/index.md": True,
        "tests/config.json": True,
        "src/building/config.json": True,
        "docs/third_party.md": True,
        "pubspec.yaml": False,
        "pubspec.lock": False,
        "uv.lock": False,
        "source.py": False,
        "source.dart": False,
        "source.js": False,
        "index.html": False,
    }
    for directory in (
        "third_party",
        "node_modules",
        ".venv",
        ".dart_tool",
        ".pub",
        ".pub-cache",
        "build",
        "dist",
        "coverage",
        "htmlcov",
    ):
        cases[f"{directory}/config.json"] = False
        cases[f"nested/{directory}/README.md"] = False
    for relative in cases:
        path = tmp_path / relative
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("format me\n", encoding="utf-8")
    (tmp_path / "linked.md").symlink_to(tmp_path / "README.md")
    (tmp_path / "submodule.md").mkdir()
    cases.update({"linked.md": False, "submodule.md": False})

    monkeypatch.chdir(tmp_path)
    classifier = Classifier.from_config(cases, hook["files"], hook["exclude"])
    selected = set(
        classifier.by_types(
            classifier.filenames,
            hook["types"],
            hook.get("types_or", ()),
            hook.get("exclude_types", ()),
        )
    )
    assert selected == {path for path, included in cases.items() if included}


def test_only_the_bundled_decoder_is_exempt_from_the_large_file_hook() -> None:
    config = yaml.safe_load(
        (REPOSITORY_ROOT / ".pre-commit-config.yaml").read_text(encoding="utf-8")
    )
    hook = next(
        hook
        for repository in config["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "check-added-large-files"
    )
    asset = ".github/actions/images/bin/layer-cache-decoder-linux-amd64"
    ordinary = [asset + "\n", asset + ".bak", "nested/" + asset, "tools/ordinary-large.txt"]
    selected = filter_by_include_exclude([asset, *ordinary], hook.get("files", ""), hook["exclude"])
    assert list(selected) == ordinary
    assert hook["args"] == ["--maxkb=512"]


def test_infra_actions_and_workflows_have_no_actions_cache() -> None:
    def references(value: Any) -> list[str]:
        if isinstance(value, dict):
            return (
                [value["uses"]]
                if "uses" in value
                else [reference for child in value.values() for reference in references(child)]
            )
        if isinstance(value, list):
            return [reference for child in value for reference in references(child)]
        return []

    paths = [
        *REPOSITORY_ROOT.glob(".github/actions/**/action.y*ml"),
        *REPOSITORY_ROOT.glob(".github/workflows/*.y*ml"),
        *REPOSITORY_ROOT.glob("scaffold/templates/**/.github/workflows/*.y*ml"),
    ]
    assert paths
    for path in paths:
        for reference in references(yaml.safe_load(path.read_text(encoding="utf-8"))):
            assert reference.split("@", 1)[0].lower().split("/")[:2] != ["actions", "cache"], (
                path,
                reference,
            )


def test_pipeline_action_interfaces_are_explicit() -> None:
    lane_tools = {
        "CAPABILITIES": "${{ join(fromJSON(inputs.entry).capabilities, ' ') }}",
        "ELEVATION": "${{ inputs.elevation }}",
    }
    provision_tools = {
        "CAPABILITIES": "${{ inputs.capabilities }}",
        "ELEVATION": "${{ inputs.elevation }}",
    }
    image_tools = {"CAPABILITIES": "bash docker git jq", "ELEVATION": "${{ inputs.elevation }}"}
    image_docker = (
        "steps.prepare.outputs.present == 'true' && steps.prepare.outputs.client == 'docker'"
    )
    # Each script's step id, environment and emitted records tie public aliases and internal
    # consumers to the producer, including names such as commit-oid versus commit_oid.
    interfaces: dict[str, dict[str, Any]] = {
        "plan": {
            "inputs": {},
            "outputs": {
                "lanes": ("plan", "lanes"),
                "host-lanes": ("plan", "host-lanes"),
                "max-parallel": ("plan", "max-parallel"),
            },
            "scripts": {
                "plan.sh": (
                    "plan",
                    {"ACTION_REF": "${{ github.action_ref }}"},
                    ("lanes", "host-lanes", "max-parallel"),
                )
            },
        },
        "lane": {
            # The engine's lane selection writes these outputs itself.
            "engine-outputs": {"select": ("selected", "record", "context", "hooks")},
            "inputs": {
                "entry": {"required": True},
                "root": {"default": "${{ github.workspace }}"},
                "elevation": {"required": False, "default": "never"},
            },
            "outputs": {},
            "scripts": {},
        },
        "provision-tools": {
            "inputs": {
                "capabilities": {"required": True},
                "elevation": {"required": False, "default": "never"},
            },
            "outputs": {},
            "scripts": {"install.sh": (None, provision_tools, ())},
        },
        "bake": {
            "inputs": {"targets": {"required": False, "default": ""}},
            "outputs": {"selected": ("bake", "selected"), "skipped": ("bake", "skipped")},
            "scripts": {
                "bake.sh": (
                    "bake",
                    {
                        "ACTION_REF": "${{ github.action_ref }}",
                        "TARGETS": "${{ inputs.targets }}",
                        "GITHUB_BASE_SHA": "${{ github.event.pull_request.base.sha }}",
                        "GITHUB_BEFORE_SHA": "${{ github.event.before }}",
                    },
                    ("selected", "skipped"),
                )
            },
        },
        "images": {
            "install-if": {"../provision-tools/install.sh": image_docker},
            "inputs": {
                "elevation": {"required": False, "default": "never"},
                "targets": {"required": False, "default": ""},
                "verify-reproducibility": {"required": False, "default": "false"},
            },
            "outputs": {
                "present": ("prepare", "present"),
                "changed": ("prepare", "changed"),
                "commit-oid": ("prepare", "commit_oid"),
                "receipt": ("build", "receipt"),
                "archive": ("build", "archive"),
                "archives": ("build", "archives"),
            },
            "scripts": {
                "prepare.sh": (
                    "prepare",
                    {
                        "ACTION_REF": "${{ github.action_ref }}",
                        "TARGETS": "${{ inputs.targets }}",
                        "GITHUB_BEFORE_SHA": "${{ github.event.before }}",
                    },
                    (
                        "present",
                        "changed",
                        "commit_oid",
                        "git_ref",
                        "client",
                        "repository",
                        "action_ref",
                        "targets",
                    ),
                ),
                "../provision-tools/install.sh": (None, image_tools, ()),
                "resolve-toolchain.sh": ("toolchain", {}, ("buildx",)),
                "build.sh": (
                    "build",
                    {
                        "KEROACK_IMAGE_ACTION_REF": "${{ steps.prepare.outputs.action_ref }}",
                        "CLIENT": "${{ steps.prepare.outputs.client }}",
                        "COMMIT_OID": "${{ steps.prepare.outputs.commit_oid }}",
                        "GIT_REF": "${{ steps.prepare.outputs.git_ref }}",
                        "LOCAL_REPOSITORY": "${{ steps.prepare.outputs.repository }}",
                        "TARGETS": "${{ steps.prepare.outputs.targets }}",
                        "KEROACK_VERIFY_REPRODUCIBILITY": "${{ inputs.verify-reproducibility }}",
                    },
                    ("receipt", "archive", "archives"),
                ),
            },
        },
    }
    actions = REPOSITORY_ROOT / ".github/actions"
    for retired in (
        "lane/sync.sh",
        "provision-tools/install.ps1",
        "provision-tools/cache-identity.sh",
        "cache-project-dependencies/identity.sh",
    ):
        assert not (actions / retired).exists()
    lane_steps = {
        step["name"]: step
        for step in yaml.safe_load((actions / "lane/action.yaml").read_text())["runs"]["steps"]
    }
    assert lane_steps["Provision the lane's tools"].get("env") == {
        "INFRA_CHECKOUT": "${{ steps.pin.outputs.infra }}",
        **lane_tools,
    }
    assert (
        lane_steps["Provision the lane's tools"]["run"]
        == 'bash "$INFRA_CHECKOUT/.github/actions/provision-tools/install.sh"'
    )
    assert {path.parent.name for path in actions.glob("*/action.yaml")} == interfaces.keys()
    for name, interface in interfaces.items():
        path = actions / name
        action = yaml.safe_load((path / "action.yaml").read_text())
        assert {
            key: {field: value for field, value in item.items() if field != "description"}
            for key, item in action.get("inputs", {}).items()
        } == interface["inputs"], name
        assert {key: item["value"] for key, item in action.get("outputs", {}).items()} == {
            key: "${{ steps." + step + ".outputs." + record + " }}"
            for key, (step, record) in interface["outputs"].items()
        }, name
        assert action["runs"]["using"] == "composite"
        steps = action["runs"]["steps"]
        assert all(step["shell"] == "bash" for step in steps if "run" in step), name
        script_steps = [
            step
            for step in steps
            if re.fullmatch(r'bash "\$GITHUB_ACTION_PATH/[^"]+"\n?', step.get("run", ""))
        ]
        scripts = {
            step["run"].removeprefix('bash "$GITHUB_ACTION_PATH/').removesuffix('"'): step
            for step in script_steps
        }
        assert len(scripts) == len(script_steps), name
        assert scripts.keys() == interface["scripts"].keys(), name
        producers = {}
        for script, (step_id, environment, records) in interface["scripts"].items():
            step = scripts[script]
            assert step.get("id") == step_id, (name, script)
            assert step.get("env", {}) == environment, (name, script)
            assert step["shell"] == "bash", (name, script)
            assert step["run"] == f'bash "$GITHUB_ACTION_PATH/{script}"', (name, script)
            if script.endswith("install.sh"):
                assert step.get("if") == interface.get("install-if", {}).get(script), (name, script)
            source = (path / script).read_text()
            for record in records:
                assert re.search(r"(?:^|\\n|[\"'])" + re.escape(record) + "=", source), (
                    name,
                    script,
                    record,
                )
            if records:
                assert "GITHUB_OUTPUT" in source, (name, script)
            if step_id:
                producers[step_id] = records
        # An inline step names its outputs as it writes them.
        for step in steps:
            if (
                step.get("id")
                and "GITHUB_OUTPUT" in step.get("run", "")
                and step not in script_steps
            ):
                producers[step["id"]] = [
                    *re.findall(r"echo ([\w-]+)=", step["run"]),
                    *interface.get("engine-outputs", {}).get(step["id"], ()),
                ]
        for step_id, record in interface["outputs"].values():
            assert record in producers[step_id], name
        for step in steps:
            for step_id, record in re.findall(r"steps\.([\w-]+)\.outputs\.([\w-]+)", str(step)):
                assert record in producers[step_id], (name, step_id, record)
        if "build.sh" in scripts:
            assert "$GITHUB_ACTION_PATH/../../../tools/" in (path / "build.sh").read_text()
    images = yaml.safe_load((actions / "images/action.yaml").read_text())
    setup = next(
        step
        for step in images["runs"]["steps"]
        if step["name"] == "Install the pinned Buildx client"
    )
    assert setup["uses"].startswith("docker/setup-buildx-action@")
    assert setup["if"] == image_docker
    assert setup["with"] == {
        "version": "${{ steps.toolchain.outputs.buildx }}",
        "driver": "docker",
        "use": False,
        "cleanup": False,
        "cache-binary": False,
    }


@pytest.mark.heavy
def test_lockfile_and_recommended_vscode_settings_are_publishable() -> None:
    publishable = publishable_files()
    assert "uv.lock" in publishable
    assert ".vscode/settings_recommended.json" in publishable
    assert ".vscode/settings.json" not in publishable
    assert ".vscode/settings.local.json" not in publishable

    settings = (REPOSITORY_ROOT / ".vscode" / "settings_recommended.json").read_text(
        encoding="utf-8"
    )
    assert "Scripts/python.exe" not in settings
    ignored = git(
        REPOSITORY_ROOT,
        "check-ignore",
        "--quiet",
        "--no-index",
        "--",
        ".vscode/settings.json",
        check=False,
    )
    assert ignored.returncode == 0


def test_python_toolchain_dependencies_are_declared() -> None:
    pyproject = tomllib.loads((REPOSITORY_ROOT / "pyproject.toml").read_text(encoding="utf-8"))
    assert pyproject["project"]["requires-python"] == ">=3.14"
    ruff = re.search(
        r"ruff-pre-commit\n\s+rev: [0-9a-f]{40}  # v(\S+)\n",
        (REPOSITORY_ROOT / "scaffold/pre-commit/python.yaml").read_text(encoding="utf-8"),
    )
    assert ruff is not None
    expected = f"""
    mypy>=2.3.0 pre-commit>=4.6.2 pytest>=9.0.0 pytest-rerunfailures>=16.7 pytest-xdist>=3.8.0
    pyyaml>=6.0.3 ruff=={ruff.group(1)} types-pyyaml>=6.0.12.20260724 vcrpy>=8.3.0
    """.split()
    groups = pyproject["dependency-groups"]
    assert set(groups) == {"dev"}
    assert set(groups["dev"]) == set(expected)


def test_dart_formatter_pins_the_repository_line_length() -> None:
    settings = yaml.safe_load(
        (REPOSITORY_ROOT / "analysis_options.yaml").read_text(encoding="utf-8")
    )
    assert settings == {"formatter": {"page_width": 100}}


def test_repository_root_is_the_declared_test_import_path(pytestconfig: pytest.Config) -> None:
    # uv leaves this project uninstalled, so the declared pythonpath is the only thing placing
    # the repository root on sys.path for test helpers such as catalog_json, beside the lane
    # plugin's directory.
    assert pytestconfig.getini("pythonpath") == [REPOSITORY_ROOT, REPOSITORY_ROOT / "tools/pytest"]
    import catalog_json

    assert Path(catalog_json.__file__ or "").parent == REPOSITORY_ROOT / "tests"
    assert not (REPOSITORY_ROOT / "provision" / "__init__.py").exists()


def validated_workflow(path: Path) -> tuple[str, list[str]]:
    workflow = path.read_text(encoding="utf-8")
    assert re.search(r"(?m)^permissions:\n  contents: read$", workflow)
    uses = re.findall(r"(?m)^\s*uses:\s*([^\s#]+)", workflow)
    assert uses
    external = (reference for reference in uses if not reference.startswith("./"))
    assert all(re.fullmatch(r"[0-9a-f]{40}", ref.rsplit("@", 1)[-1]) for ref in external)
    return workflow, uses


def test_every_pinned_action_is_the_catalogs() -> None:
    """Each workflow, action and template names a GitHub Action at a commit the catalog's actions
    table records, its release beside it; the table records only actions in use."""
    recorded = {
        (item["repository"], item["sha"]): item["version"] for item in load_catalog()["actions"]
    }
    used = set()
    files = sorted(
        path
        for pattern in (".github/**/*.yaml", "scaffold/**/*.yaml", "tools/**/*.yaml")
        for path in REPOSITORY_ROOT.glob(pattern)
    )
    for path in files:
        text = path.read_text(encoding="utf-8")
        external = re.findall(r"(?m)^[\s-]*uses:\s*([A-Za-z0-9-]+/[^\s@#]+)@", text)
        pinned = re.findall(
            r"(?m)^[\s-]*uses:\s*([A-Za-z0-9-]+/[A-Za-z0-9._-]+)(?:/[^\s@#]*)?@([0-9a-f]{40})\s+#\s*v(\S+)$",
            text,
        )
        # Infra's own actions take the gitlink's commit, which refresh renders for the token.
        gitlinked = re.findall(r"(?m)^[\s-]*uses:\s*keroack/infra/\S+@__INFRA_COMMIT__$", text)
        assert len(pinned) + len(gitlinked) == len(external), path
        for repository, sha, version in pinned:
            assert recorded.get((repository, sha)) == version, (path, repository, sha, version)
            used.add((repository, sha))
    assert used == set(recorded)


def test_ci_and_service_workflows_preserve_contracts() -> None:
    source, _ = validated_workflow(CI_WORKFLOW)
    jobs = yaml.safe_load(source)["jobs"]
    assert [job["name"] for job in jobs.values()] == [
        "Changed scopes",
        "Plan${{ vars.KEROACK_RUN }}",
        "${{ matrix.name }}${{ vars.KEROACK_RUN }}",
        "${{ matrix.name }}${{ vars.KEROACK_RUN }}",
        "Project checks${{ vars.KEROACK_RUN }}",
        "Integration (${{ matrix.os }})",
        "Catalog Provisioning (${{ matrix.os }})",
        "Service pipeline",
        "Dart template (${{ matrix.runner }})",
        "Flutter template quality",
        "Flutter template build (${{ matrix.target }})",
    ]
    assert jobs["integration"]["strategy"]["matrix"]["os"] == [
        "ubuntu-24.04",
        "macos-15",
        "windows-2025",
    ]
    integration_rows = jobs["integration"]["strategy"]["matrix"]["include"]
    assert {
        row["os"]: row["native-tools"] for row in integration_rows if "native-tools" in row
    } == {"ubuntu-24.04": "strace"}
    assert jobs["catalog-provision"]["strategy"]["matrix"]["os"] == ["ubuntu-24.04"]
    capability_lists = {
        "integration": "act bash direnv flutter git go jq kubectl node pwsh python uv yq "
        "${{ matrix.native-tools }}",
        "catalog-provision": "all",
        "service-pipeline": "act bash docker git jq",
        "dart-template": "bash dart git jq pwsh python uv",
        "flutter-template-quality": "bash chrome flutter git jq pwsh python uv",
        "flutter-template-build": "${{ matrix.capabilities }}",
    }
    for name, capabilities in capability_lists.items():
        steps = jobs[name]["steps"]
        provision = next(
            step for step in steps if step.get("uses") == "./.github/actions/provision-tools"
        )
        assert provision["with"] == {"capabilities": capabilities, "elevation": "allow"}
        # Both Docker jobs use the runner's engine.
        assert provision.get("env") == (
            {"KEROACK_PROVISION_HOST": "docker"}
            if name in ("catalog-provision", "service-pipeline")
            else None
        )
    for name, job in jobs.items():
        checkout = [
            step for step in job["steps"] if step.get("uses", "").startswith("actions/checkout@")
        ]
        assert [step["with"]["persist-credentials"] for step in checkout] == (
            [] if name == "quality" else [False]
        ), name
    # The repository audit, which scans the working tree and the history, is Infra's planned
    # quality-repository lane.
    marker = tomllib.loads((REPOSITORY_ROOT / ".keroack/project.toml").read_text())
    assert marker["components"]["repository"] == {"path": ".gitleaks.toml"}
    assert 'uv run --locked pytest "${pytest_arguments[@]}"' in source
    assert "go test ./provision/..." in source
    pipeline = "\n".join(step.get("run", "") for step in jobs["service-pipeline"]["steps"])
    assert "docker buildx bake" in pipeline
    assert "--metadata-file" in pipeline
    assert "docker buildx imagetools inspect --raw" in pipeline
    assert "tools/cmd/images/build.sh" in pipeline
    assert "check-progress" in pipeline
    assert "verify-dual" in pipeline
    assert "tools/cmd/qualification/" not in pipeline
    # Local CI runs the plan's lanes and the repository checks, and the catalog job when asked;
    # the rest runs hosted only.
    for name in ("changes", "integration"):
        assert jobs[name]["if"] == "${{ !vars.ACT }}", name
    assert "if" not in jobs["catalog-provision"]
    for name, scope in (
        ("dart-template", "dart"),
        ("flutter-template-quality", "flutter"),
        ("flutter-template-build", "flutter"),
        ("service-pipeline", "service_pipeline"),
    ):
        assert jobs[name]["needs"] == "changes"
        assert jobs[name]["if"] == f"needs.changes.outputs.{scope} != 'false'"


def test_integration_receives_locked_native_decoder_fixtures() -> None:
    source, _ = validated_workflow(CI_WORKFLOW)
    jobs = yaml.safe_load(source)["jobs"]
    integration = jobs["integration"]
    matrix = integration["strategy"]["matrix"]
    native = dict.fromkeys(matrix["os"], "")
    native.update(
        (row["os"], row["decoder"]) for row in matrix.get("include", ()) if "decoder" in row
    )
    assert native == {
        "ubuntu-24.04": "",
        "macos-15": "layer-cache-decoder-darwin-arm64",
        "windows-2025": "layer-cache-decoder-windows-amd64.exe",
    }
    assert integration["needs"] == "changes"
    producer, upload = jobs["changes"]["steps"][-2:]
    assert "bash tools/ci/build-layer-cache-decoder.sh" in producer["run"]
    assert 'if ! git cat-file -e "${producer}^{commit}"' in producer["run"]
    assert "catalog_ref=HEAD" in producer["run"]
    assert 'cmp "$work/expected.json" "$output/lock.json"' in producer["run"]
    assert upload["uses"].startswith("actions/upload-artifact@")
    assert upload["with"]["path"].splitlines() == [
        "${{ runner.temp }}/test-decoders/" + decoder for decoder in native.values() if decoder
    ]
    assert upload["with"]["if-no-files-found"] == "error"
    download, tests = integration["steps"][-2:]
    assert download["uses"].startswith("actions/download-artifact@")
    assert download["if"] == "matrix.decoder"
    assert download["with"] == {
        "name": upload["with"]["name"],
        "path": "${{ runner.temp }}/test-decoders",
    }
    assert tests["env"]["KEROACK_TEST_CACHE_DECODER"] == (
        "${{ matrix.decoder && format('{0}/test-decoders/{1}', "
        "runner.temp, matrix.decoder) || '' }}"
    )


def test_runner_witness_ci_declares_and_prepares_its_flutter_toolchain() -> None:
    project = read_toml(REPOSITORY_ROOT / ".keroack/project.toml")
    assert "flutter" in project["project"]["tools"]["sync"].split()
    assert project["hooks"]["post-sync"] == "flutter --version"
    steps = yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8"))["jobs"]["integration"]["steps"]
    preparation = next(
        step for step in steps if step["name"] == "Install locked development environment"
    )
    assert preparation["run"].splitlines() == ["uv sync --locked", "flutter --version"]
    provision = next(
        step for step in steps if step.get("uses") == "./.github/actions/provision-tools"
    )
    tests = next(step for step in steps if step["name"] == "Run integration tests")
    assert steps.index(provision) < steps.index(preparation) < steps.index(tests)


def test_provisioning_surface_invokes_no_python_interpreter() -> None:
    surface = [
        REPOSITORY_ROOT / relative
        for relative in (
            "setup.sh",
            "install.sh",
            "provision/packages.sh",
            ".github/workflows/ci.yaml",
        )
    ]
    surface.extend(sorted((REPOSITORY_ROOT / ".github" / "actions").glob("*/action.yaml")))
    forbidden = (
        "actions/setup-python",
        "setup-python@",
        "#!/usr/bin/env python",
        "#!/usr/bin/python",
        "python3 -m",
        "python -m",
        "pip install",
        "-m pip",
        "python - <<",
        "KEROACK_INSTALLER_PYTHON",
    )
    for path in surface:
        text = path.read_text(encoding="utf-8")
        for token in forbidden:
            assert token not in text, f"{path.relative_to(REPOSITORY_ROOT)} invokes Python: {token}"


def test_branch_protection_guidance_binds_capabilities_and_native_qualification() -> None:
    protection = (REPOSITORY_ROOT / "docs" / "branch-protection.md").read_text(encoding="utf-8")
    contexts = re.findall(r"(?m)^\d+\. `([^`]+)`$", protection)
    assert len(contexts) == 16
    assert len(set(contexts)) == 16
    assert contexts[0] == "Changed scopes"
    normalized = " ".join(protection.split())
    for contract in (
        "Jobs that provision tools name their capability lists",
        "runs on every hosted run. Its fail-open detector",
        "builds and verifies the pinned decoder fixtures",
        "macOS and Windows outputs in one same-run artifact",
        "All three Integration legs depend on its success independently of path selection",
        "A failed dependency skips its dependents",
        "installs `all` but the runner's Docker",
        "do not own tool versions or artifact identities",
        "do not qualify native macOS",
        "native macOS arm64 host or funded runner",
        "environment-blocked and unqualified",
        "remain in the sixteen-name ruleset contract",
        "does not create GitHub check history",
        "not part of the sixteen required names",
    ):
        assert contract in normalized


@pytest.mark.parametrize(
    ("guide", "statement"),
    [
        pytest.param(
            "cluster-architecture.md",
            "The lifecycle converges Cilium first, then the foundation's components and the"
            " products' prerequisites, so a recreated cluster converges without manual steps. The"
            " management cluster's shared Argo CD reconciles workloads on"
            " registered destinations.",
            id="lifecycle",
        ),
        pytest.param(
            "cluster-architecture.md",
            "only the hydrator authority for each product platform and branch pair holds its"
            " installation, with the shared management Argo CD for every environment's branch pair",
            id="shared-hydrator",
        ),
        pytest.param(
            "cluster-architecture.md",
            "the tenants' `AppProject`s, workload `Application`s and Promoter objects",
            id="foundation-ownership",
        ),
        pytest.param(
            "cluster-architecture.md",
            "Its CLI renders and applies the foundation's components, each cluster's overlays"
            " and the products' prerequisites.",
            id="native-prerequisites",
        ),
        pytest.param(
            "cluster-architecture.md",
            "Prerequisites stay in `deploy/overlays/<tier>`. The operator's checkout of"
            " `keroack/cluster` applies them.",
            id="operator-applies-prerequisites",
        ),
        pytest.param(
            "cluster-architecture.md",
            "The estate operator applies the rendered `AppProject`s, workload `Application`s"
            " and Promoter objects on the management cluster.",
            id="operator-applies-control",
        ),
        pytest.param(
            "cluster-architecture.md",
            "It renders one workload `Application` per product and tier from the estate lock.",
            id="foundation-renders-application",
        ),
        pytest.param(
            "cluster-architecture.md",
            "Service repositories build images and hold no deployment. The product platform's"
            " workload sources name the images each environment runs.",
            id="service-repository-boundary",
        ),
        pytest.param(
            "service-promotion.md",
            "Its product platform holds each tier's prerequisite and workload sources."
            " `keroack/cluster` validates the sources, applies the prerequisites and renders the"
            " tenant's `AppProject`, workload Applications and Promoter objects",
            id="promotion-ownership",
        ),
        pytest.param(
            "service-promotion.md",
            "`keroack/cluster` renders one workload `Application` per product and tier from the"
            " estate lock.",
            id="promotion-application",
        ),
        pytest.param(
            "service-promotion.md",
            "([cluster inventory](cluster-architecture.md#cluster-inventory))."
            " `keroack/cluster` renders each product's Promoter objects:",
            id="management-objects",
        ),
        pytest.param(
            "service-promotion.md",
            "- workload Applications and Promoter objects;",
            id="promotion-resources",
        ),
        pytest.param(
            "service-promotion.md",
            "For a tier's first proposal, the estate lists the active branch, proposal branch"
            " and Hydrator notes ref once. It refuses admission if any fetched ref differs from"
            " the listing."
            " It requires the active head to have the empty tree and no parent, the proposal to"
            " descend from that head, and the note on the exact proposal commit to name the"
            " locked Platform commit. The estate records the metadata file for audit only."
            " Admission binds the repository and the active, proposal and notes OIDs. The"
            " final write compares that tuple again.",
            id="first-proposal",
        ),
    ],
)
def test_promotion_guides_state_estate_render_and_handoff(guide: str, statement: str) -> None:
    source = (REPOSITORY_ROOT / "docs" / guide).read_text(encoding="utf-8")
    assert statement in " ".join(source.split()), statement


@pytest.mark.parametrize(
    "path", ["README.md", "docs/cluster-architecture.md", "docs/service-promotion.md"]
)
def test_promotion_guidance_refuses_retired_design(path: str) -> None:
    text = " ".join((REPOSITORY_ROOT / path).read_text(encoding="utf-8").split())
    for retired in (
        "run their own Argo CD",
        "DRY path on `main`",
        "`argocd-health`",
        "thin bootstrap",
        "control-plane bundle",
        "seed `main` commit",
        "deploy/control-plane",
    ):
        assert retired not in text, (path, retired)


def test_readme_describes_the_estate_promotion_model() -> None:
    readme = (REPOSITORY_ROOT / "README.md").read_text(encoding="utf-8")
    section = readme.split("\n## Service promotion\n", 1)[1].split("\n## ", 1)[0]
    assert (
        "Its product platform holds each tier's prerequisites in `deploy/overlays/<tier>` and"
        " workload sources in `deploy/workloads/<tier>`. `keroack/cluster` validates the sources,"
        " applies the prerequisites and renders the tenant's `AppProject`, one workload"
        " `Application` per product and tier, and the Promoter objects. The management cluster's"
        " shared Argo CD reconciles the workloads."
    ) in " ".join(section.split())


def test_cluster_guidance_states_the_foundation_s_ownership_and_initial_site_exceptions() -> None:
    """Check the foundation's ownership, current Talos topology and initial-site guidance."""
    docs = REPOSITORY_ROOT / "docs"
    text = {
        name: " ".join((docs / name).read_text(encoding="utf-8").split())
        for name in (
            "cluster-architecture.md",
            "service-promotion.md",
            "publication.md",
            "container-builds.md",
            "branch-protection.md",
        )
    }
    for statement in (
        "`keroack/cluster` owns concrete inventory, names, allocation and the network registry,"
        " including its schema",
        "consumes `keroack/cluster` as a Git submodule pinned at a release tag",
        "builds every kubeadm cluster as Incus VMs",
        "OpenTofu owns each host's infrastructure and each cluster's networks, forwards, VMs and"
        " volumes, through `keroack/cluster`'s modules under `deploy/modules/` (`incus-host` and"
        " `incus-cluster`)",
        "The operator runs `tofu` on the inputs `keroack/cluster` renders",
        "the foundation owns both the modules and the stacks",
        "Cluster API is not used on owned sites",
        "kubeadm upgrades in place on owned sites",
        "Self-managed Talos control plane and workers in the serving cloud region",
        "The local Incus composition needs no AWS configuration",
        "one control plane and one worker until its site has three machines",
        "The foundation generates each tenant's `AppProject`",
        "preserves 72-hour serving continuity during loss of management",
        "owned-site control plane and remote workers through per-cluster KubeSpan",
        "Service repositories build images and hold no deployment",
        "## Initial owned site",
    ):
        assert statement in text["cluster-architecture.md"], statement
    assert "runs in its product tenant's `AppProject`" in text["service-promotion.md"]
    assert (
        "A service repository builds its images and holds no deployment"
        in (text["service-promotion.md"])
    )
    assert "its own Argo CD" not in text["cluster-architecture.md"]
    for statement in (
        "Scope health status keys to the product and tier and ordering keys to the product.",
        "Without paid branch protection, an authorized writer verifies the proposal and its"
        " trusted health and ordering evidence before requesting Promoter's merge.",
        "Hydration reads `deploy/workloads/<tier>` at the locked Platform commit.",
        "Prerequisites stay in `deploy/overlays/<tier>`.",
        "the product's CI on every pull request to `main`",
    ):
        assert statement in text["cluster-architecture.md"], statement
    for statement in (
        "The prerequisite root is `deploy/overlays/<tier>`, and the DRY workload root is"
        " `deploy/workloads/<tier>`.",
        "Hydration reads the Platform commit recorded in the lock",
        "The management cluster provides shared Argo CD control for development and production.",
        "Promoter reads both environment Application health statuses on the management cluster.",
        "Scope health status keys to the product and tier and ordering keys to the product.",
        "Without paid branch protection, an authorized writer verifies the proposal and its"
        " trusted health and ordering evidence, then requests Promoter's merge.",
        "Run the product's CI, which validates and renders the declaration with `keroack/cluster`'s"
        " CLI, on every pull request to `main`.",
        "When branch protection is available, protect the product platform's `environment/*`"
        " and require that CI.",
    ):
        assert statement in text["service-promotion.md"], statement
    for name, normalized in text.items():
        for retired in (
            "Cluster API controllers",
            "operated exclusively through Cluster API",
            "Cluster API machine remediation",
            "never in place",
            "stable, three nodes",
            "three-node self-hosted management cluster",
            "independent three-node management cluster",
            "service scaffold's three-environment template",
            "A scaffold test enforces this",
            "digest-bot",
            "Verify deployment",
            "verify-deployment",
            "propose-images-pr",
            "the CLI drives it",
            "tofu/modules/",
            "Infra's modules",
            "a module's revision is the consumer's Infra gitlink",
        ):
            assert retired not in normalized, (name, retired)
    assert not (REPOSITORY_ROOT / "tofu").exists()


def test_flutter_browser_guidance_distinguishes_backend_from_device_selection() -> None:
    relatives = ("scaffold/templates/starter/flutter-app/README.md", "scaffold/agents/flutter.md")
    for relative in relatives:
        normalized = " ".join((REPOSITORY_ROOT / relative).read_text(encoding="utf-8").split())
        assert "`--platform chrome` backend" in normalized
        assert "`-d/--device-id chrome` selector" in normalized
        assert "documents the Windows Chrome-test hang" in normalized
        assert re.search(r"deprecated[^.]*`-d", normalized) is None


def test_gitleaks_allowlists_are_limited_to_catalog_digests_and_one_retired_record() -> None:
    document = tomllib.loads((REPOSITORY_ROOT / ".gitleaks.toml").read_text(encoding="utf-8"))
    assert document["extend"]["useDefault"] is True
    catalog, record = document["allowlists"]
    assert catalog["regexTarget"] == "line"
    assert catalog["regexes"] == [r'"key_sha256"\s*:\s*"[0-9a-f]{64}"']
    assert "paths" not in catalog
    assert set(record) == {"description", "commits"}
    assert record["commits"] == ["bd9c0c6f0893ae6f5cb1d1d9bea4dbbd4404aade"]


def test_act_runner_artifact_retains_its_pinned_linux_amd64_identity() -> None:
    catalog = load_catalog(PROVISION / "catalog.json")
    runner = artifact(catalog, "runner-image-linux-x64")

    assert runner["kind"] == "container-image"
    assert runner["platform"] == "linux-x64"
    assert runner["architecture"] == "x64"
    assert runner["url"] == f"oci://ghcr.io/catthehacker/ubuntu:act-24.04@sha256:{runner['sha256']}"
    assert re.fullmatch(r"[0-9a-f]{64}", runner["sha256"])
    assert "runner-image" not in identities(catalog)["package"]
    assert "runner-image" not in identities(catalog)["capability"]


def test_android_and_jdk_catalog_own_the_root_ci_identity() -> None:
    catalog = load_catalog(PROVISION / "catalog.json")
    android = package(catalog, "android")
    android_expected = probe_expected(android)
    assert set(android_expected) == {
        "build-tools",
        "command-line-tools",
        "command-line-tools-revision",
        "ndk",
        "platform-api",
        "platform-tools",
    }
    assert android["pin"] == android_expected["ndk"]
    revision = android_expected["command-line-tools-revision"]
    assert revision in artifact(catalog, "android-command-line-linux-x64")["url"]
    assert (
        artifact(catalog, "android-platform-tools-linux-x64")["version"]
        == (android_expected["platform-tools"])
    )

    jdk = package(catalog, "jdk")
    jdk_expected = probe_expected(jdk)
    assert jdk_expected == {
        "java-specification": jdk["pin"].split(".")[0],
        "jdk-version": jdk["pin"],
    }

    workflow = CI_WORKFLOW.read_text(encoding="utf-8")
    assert "actions/setup-java@" not in workflow
    assert jdk["pin"] not in workflow


def test_ci_flutter_android_build_owns_jdk_identity() -> None:
    workflow = yaml.safe_load(CI_WORKFLOW.read_text(encoding="utf-8"))
    build = workflow["jobs"]["flutter-template-build"]
    android = next(
        item for item in build["strategy"]["matrix"]["include"] if item["target"] == "Android"
    )
    assert {"android", "jdk"} <= set(android["capabilities"].split())
    assert not any(
        str(step.get("uses", "")).startswith("actions/setup-java@")
        for job in workflow["jobs"].values()
        for step in job.get("steps", [])
    )

    catalog = load_catalog(PROVISION / "catalog.json")
    jdk = package(catalog, "jdk")
    assert jdk["pin"] is not None
    assert jdk["pin"] not in CI_WORKFLOW.read_text(encoding="utf-8")
    specification = probe_expected(jdk)["java-specification"]
    assert all(
        f"adoptium/temurin{specification}-binaries" in artifact(catalog, artifact_id)["url"]
        for artifact_id in jdk["artifacts"]
    )


def test_secret_scanning_runs_in_the_repository_audit_lane() -> None:
    registry = tomllib.loads((TEMPLATE_ROOT / "registry.toml").read_text(encoding="utf-8"))
    quality = registry["project"]["quality"]
    assert "pre-commit run" in " ".join(quality["commands"])
    assert "gitleaks" not in quality["capabilities"]
    assert "gitleaks" in registry["toolchains"]["repository-audit"]["lane"]["capabilities"]


@pytest.mark.heavy
def test_repository_audit_scans_the_files_git_holds_not_those_it_ignores(tmp_path: Path) -> None:
    """The audit scans the working tree as Git holds it, untracked files included, but none Git
    ignores: under act a job binds the user's checkout, whose ignored caches, run records and
    .secret are no content of the repository's."""
    require_executable("gitleaks", "gitleaks is not installed")
    registry = read_toml(REPOSITORY_ROOT / "scaffold/templates/registry.toml")
    commands = registry["toolchains"]["repository-audit"]["lane"]["commands"]
    alphabet = string.ascii_letters + string.digits
    token = "ghp_" + "".join(alphabet[(index * 7) % len(alphabet)] for index in range(36))
    root = tmp_path / "audited"
    initialize_repository(root, {".gitignore": ".cache/\n", "README.md": "fixture\n"})
    (root / ".cache").mkdir()
    (root / ".cache/run.log").write_text(f"lane output {token}\n", encoding="utf-8")

    def audit() -> list[int]:
        return [
            run(["bash", "-euo", "pipefail", "-c", command], cwd=root, check=False).returncode
            for command in commands
        ]

    assert audit() == [0, 0]
    (root / "notes.txt").write_text(f"lane output {token}\n", encoding="utf-8")
    assert audit()[0] != 0


def test_tests_directory_is_not_a_package() -> None:
    assert not (REPOSITORY_ROOT / "tests" / "__init__.py").exists()


_ORACLE_HELPERS = frozenset({"raises", "fail", "warns"})
_ORACLE_PREFIXES = (
    "assert",
    "verify",
    "check",
    "reject",
    "fail",
    "validate",
    "_assert",
    "_verify",
    "_check",
    "_reject",
)


def _has_oracle(definition: ast.FunctionDef | ast.AsyncFunctionDef) -> bool:
    for node in ast.walk(definition):
        if isinstance(node, ast.Assert):
            return True
        if (
            isinstance(node, ast.Attribute)
            and node.attr in _ORACLE_HELPERS
            and isinstance(node.value, ast.Name)
            and node.value.id == "pytest"
        ):
            return True
        if isinstance(node, ast.Call):
            if isinstance(node.func, ast.Name) and (
                node.func.id.startswith(_ORACLE_PREFIXES) or node.func.id in _ORACLE_HELPERS
            ):
                return True
            if isinstance(node.func, ast.Attribute) and (
                node.func.attr.startswith(_ORACLE_PREFIXES)
                or node.func.attr in _ORACLE_HELPERS
                or node.func.attr in {"run_failure"}
            ):
                return True
    return False


def test_every_test_function_has_an_oracle() -> None:
    tests_root = REPOSITORY_ROOT / "tests"
    test_files = sorted(tests_root.glob("**/test_*.py"))
    assert test_files, "expected test files to be found"
    missing_oracles: list[str] = []
    for path in test_files:
        source = path.read_text(encoding="utf-8")
        tree = ast.parse(source, filename=os.fspath(path))
        for node in tree.body:
            if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef)) and node.name.startswith(
                "test_"
            ):
                if not _has_oracle(node):
                    relative = path.relative_to(REPOSITORY_ROOT).as_posix()
                    missing_oracles.append(f"{relative}::{node.name}")
    assert not missing_oracles, f"Test functions without oracles: {missing_oracles}"


@pytest.mark.heavy
@pytest.mark.parametrize("explicit", [False, True])
def test_command_fixture_isolates_uv_project_environment(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch, *, explicit: bool
) -> None:
    ambient = tmp_path / "coordinator environment"
    isolated = tmp_path / "fixture environment"
    monkeypatch.setenv("UV_PROJECT_ENVIRONMENT", str(ambient))
    environment = {"UV_PROJECT_ENVIRONMENT": str(isolated)} if explicit else None

    result = run(
        [sys.executable, "-c", "import os; print(os.environ.get('UV_PROJECT_ENVIRONMENT', ''))"],
        cwd=tmp_path,
        env=environment,
    )

    assert result.stdout.strip() == (str(isolated) if explicit else "")


@pytest.mark.heavy
def test_command_fixture_trusts_the_checkout_another_user_owns(tmp_path: Path) -> None:
    # Under act a job's root runs the tests over the user's checkout, which git refuses unless
    # trusted; GIT_TEST_ASSUME_DIFFERENT_OWNER makes this checkout seem another user's.
    result = run(
        ["git", "-C", REPOSITORY_ROOT, "rev-parse", "HEAD"],
        cwd=tmp_path,
        env={"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1"},
        check=False,
    )
    assert result.returncode == 0, result.stderr


@pytest.mark.heavy
def test_command_fixture_trusts_what_its_commands_reach_without_their_own_configuration(
    tmp_path: Path,
) -> None:
    # The engine drops a command's own Git configuration (git rev-parse --local-env-vars names
    # GIT_CONFIG_COUNT) and keeps the global; Flutter's tool runs Git in its SDK, a checkout
    # that under act another user owns too.
    require_executable("flutter", "Flutter is not installed")
    sdk = Path(shutil.which("flutter") or "").resolve().parents[1]
    for repository in (REPOSITORY_ROOT, sdk):
        result = run(
            ["git", "-C", repository, "rev-parse", "HEAD"],
            cwd=tmp_path,
            env={"GIT_TEST_ASSUME_DIFFERENT_OWNER": "1", "GIT_CONFIG_COUNT": "0"},
            check=False,
        )
        assert result.returncode == 0, result.stderr


def test_the_engine_builds_with_the_go_the_catalog_pins() -> None:
    """The trampoline builds the engine with the catalog's Go and GOTOOLCHAIN=local, so go.mod
    names the Go the catalog pins (its go line is a full version; Go drops a toolchain line
    equal to it)."""
    url = artifact(load_catalog(), "go-linux-x64")["url"]
    pinned = re.search(r"/go(\d+(?:\.\d+)+)\.linux-amd64\.tar\.gz$", url)
    assert pinned, url
    module = (REPOSITORY_ROOT / "go.mod").read_text(encoding="utf-8")
    assert re.findall(r"(?m)^go (\S+)$", module) == [pinned.group(1)]
    assert re.findall(r"(?m)^toolchain (\S+)$", module) in ([], [f"go{pinned.group(1)}"])


@pytest.mark.contract
@pytest.mark.parametrize("relative", ["provision/internal/cli/cli.go", "install.sh"])
def test_confinement_callers_and_help_expose_no_cpu_limit(relative: str) -> None:
    assert "--cpu" not in (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")


@pytest.mark.contract
@pytest.mark.parametrize(
    ("relative", "counters"),
    [
        ("provision/internal/cli/confine_linux.go", ["Getrusage"]),
        ("provision/internal/cli/confine_other.go", ["UserTime", "SystemTime"]),
    ],
)
def test_confinement_keeps_no_cpu_accounting(relative: str, counters: list[str]) -> None:
    source = (REPOSITORY_ROOT / relative).read_text(encoding="utf-8")
    assert not [counter for counter in counters if counter in source]
