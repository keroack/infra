import json
import os
import re
import shlex
import shutil
import sys
import tarfile
import tomllib
from pathlib import Path

import pytest
import yaml
from pre_commit.clientlib import load_config  # type: ignore[import-untyped]

from conftest import (
    HOST_ENGINE,
    REPOSITORY_ROOT,
    TOOLCHAIN_FILES,
    commit_all,
    git,
    initialize_repository,
    read_yaml,
    rendered_pre_commit,
    run,
    started_files,
)

PRECOMMIT_CONFIG = REPOSITORY_ROOT / ".pre-commit-config.yaml"
TOOLCHAINS = sorted(TOOLCHAIN_FILES)

WHITESPACE_HOOKS = ("end-of-file-fixer", "mixed-line-ending", "trailing-whitespace")
VERBATIM_FILES = ("fixtures/kept original+(1)[x]{2}$^.txt", "fixtures/#tag.txt")
NEAR_MISSES = (
    "fixtures/keptoriginal+(1)[x]{2}$^.txt",
    "fixtures/kept original(1)[x]{2}$^.txt",
    "fixtures/tag.txt",
    *(path + ".orig" for path in VERBATIM_FILES),
    *("nested/" + path for path in VERBATIM_FILES),
    *(path.upper() for path in VERBATIM_FILES),
    "ordinary.txt",
    "patches/context.diff",
)


def verbatim_project(tmp_path: Path) -> tuple[Path, dict, dict]:
    root = tmp_path / "verbatim project"
    marker = '[project]\nschema = 1\nname = "verbatim"\n'
    initialize_repository(
        root,
        {
            ".keroack/project.toml": marker,
            **started_files("python-library"),
            **dict.fromkeys((*VERBATIM_FILES, *NEAR_MISSES), "original  \n"),
        },
    )
    config_path = root / ".pre-commit-config.yaml"
    command = [HOST_ENGINE, "project", "pre-commit", "--root", str(root)]
    config_path.write_text(run(command, cwd=root).stdout, encoding="utf-8")
    ordinary = load_config(str(config_path))
    (root / ".keroack/project.toml").write_text(
        marker + "verbatim = " + json.dumps(VERBATIM_FILES) + "\n", encoding="utf-8"
    )
    rendered = run(command, cwd=root, check=False)
    assert rendered.returncode == 0, rendered.stderr
    config_path.write_text(rendered.stdout, encoding="utf-8")
    return root, ordinary, load_config(str(config_path))


@pytest.mark.heavy
def test_verbatim_exclusions_are_literal_and_only_change_whitespace_hooks(tmp_path: Path) -> None:
    root, ordinary, declared = verbatim_project(tmp_path)
    before = {hook["id"]: hook for repo in ordinary["repos"] for hook in repo["hooks"]}
    after = {hook["id"]: hook for repo in declared["repos"] for hook in repo["hooks"]}
    assert before.keys() == after.keys()
    for hook_id, hook in after.items():
        if hook_id in WHITESPACE_HOOKS:
            exclude = re.compile(hook["exclude"])
            for path in (
                *VERBATIM_FILES,
                ".claude/CLAUDE.md",
                ".agents/rules/python.md",
                ".agents/worktrees",
            ):
                assert exclude.search(path), (hook_id, path)
            for path in (*NEAR_MISSES, ".agents/worktrees-extra", ".agents/skills/tool/SKILL.md"):
                assert not exclude.search(path), (hook_id, path)
            assert {**hook, "exclude": before[hook_id]["exclude"]} == before[hook_id]
        else:
            assert hook == before[hook_id], hook_id
            for path in VERBATIM_FILES:
                assert not re.search(hook.get("exclude", "^$"), path), (hook_id, path)
    assert {**declared, "repos": ordinary["repos"]} == ordinary
    assert len({after[hook_id]["exclude"] for hook_id in WHITESPACE_HOOKS}) == 1
    rendered = (root / ".pre-commit-config.yaml").read_text(encoding="utf-8")
    limit = read_yaml(REPOSITORY_ROOT / ".yamllint.yaml")["rules"]["line-length"]["max"]
    assert all(len(line) <= limit for line in rendered.splitlines())
    assert "{verbatim}" not in rendered


@pytest.mark.heavy
def test_verbatim_paths_route_through_offline_local_hooks(tmp_path: Path) -> None:
    root, _, configuration = verbatim_project(tmp_path)
    hooks = {hook["id"]: hook for repo in configuration["repos"] for hook in repo["hooks"]}
    probes = []
    for hook_id in (*WHITESPACE_HOOKS, "detect-private-key"):
        hook = hooks[hook_id]
        probes.append(
            {
                "id": hook_id,
                "name": hook_id,
                "entry": shlex.join([sys.executable, "-I", "probe.py", hook_id]),
                "language": "system",
                "require_serial": True,
                "exclude": hook.get("exclude", "^$"),
                "exclude_types": hook.get("exclude_types", []),
            }
        )
    configuration["repos"] = [{"repo": "local", "hooks": probes}]
    (root / ".pre-commit-config.yaml").write_text(json.dumps(configuration), encoding="utf-8")
    (root / "probe.py").write_text(
        "import json, sys\nfrom pathlib import Path\n"
        "Path(sys.argv[1] + '.json').write_text(json.dumps(sys.argv[2:]), encoding='utf-8')\n",
        encoding="utf-8",
    )
    run(
        [sys.executable, "-m", "pre_commit", "run", "--files", *VERBATIM_FILES, *NEAR_MISSES],
        cwd=root,
    )
    for hook_id in (*WHITESPACE_HOOKS, "detect-private-key"):
        observed = json.loads((root / (hook_id + ".json")).read_text(encoding="utf-8"))
        expected = set(NEAR_MISSES)
        if hook_id == "trailing-whitespace":
            expected.remove("patches/context.diff")
        if hook_id == "detect-private-key":
            expected.update(VERBATIM_FILES)
        assert set(observed) == expected, hook_id
    for path in VERBATIM_FILES:
        assert (root / path).read_bytes() == b"original  \n"


@pytest.mark.parametrize(
    "config_path",
    [PRECOMMIT_CONFIG, *(rendered_pre_commit(name) for name in TOOLCHAINS)],
    ids=["infra", *TOOLCHAINS],
)
def test_pre_commit_revisions_are_immutable(config_path: Path) -> None:
    config = config_path.read_text(encoding="utf-8")
    revisions = re.findall(r"(?m)^\s+rev:\s+([^\s#]+)", config)
    assert revisions
    assert all(re.fullmatch(r"[0-9a-f]{40}", revision) for revision in revisions)


@pytest.mark.parametrize(
    "config_path",
    [
        REPOSITORY_ROOT / "scaffold/pre-commit/base.yaml",
        PRECOMMIT_CONFIG,
        *(rendered_pre_commit(name) for name in TOOLCHAINS),
    ],
    ids=["base", "infra", *TOOLCHAINS],
)
def test_pre_commit_configurations_have_no_yaml_anchors_or_aliases(config_path: Path) -> None:
    anchors = [
        token
        for token in yaml.scan(config_path.read_text(encoding="utf-8"))
        if isinstance(token, yaml.tokens.AnchorToken | yaml.tokens.AliasToken)
    ]
    assert anchors == []


@pytest.mark.heavy
@pytest.mark.parametrize(
    "config_path",
    [PRECOMMIT_CONFIG, *(rendered_pre_commit(name) for name in TOOLCHAINS)],
    ids=["infra", *TOOLCHAINS],
)
def test_pre_commit_excludes_cache_even_when_explicitly_tracked(
    tmp_path: Path, config_path: Path
) -> None:
    configuration = read_yaml(config_path)
    configuration["repos"] = [
        {
            "repo": "local",
            "hooks": [
                {
                    "id": "observe-files",
                    "name": "observe files",
                    "entry": shlex.join([sys.executable, "-I", "probe.py"]),
                    "language": "system",
                    "require_serial": True,
                }
            ],
        }
    ]
    cached = (
        ".cache/note.py",
        "nested directory/.cache/note.py",
        "nested directory/.cache/broken.yaml",
        "nested directory/.cache/note.dart",
    )
    ordinary = (
        ".cache-like/note.py",
        "cache/note.py",
        ".cache.py",
        ".agents/history/note.py",
        ".agents/guidance/note.md",
    )
    root = tmp_path / "pre-commit project"
    initialize_repository(
        root,
        {
            ".gitignore": ".cache/\n",
            ".pre-commit-config.yaml": json.dumps(configuration),
            "probe.py": (
                "import json, sys\nfrom pathlib import Path\n"
                "Path('invocation.json').write_text(json.dumps(sys.argv[1:]), encoding='utf-8')\n"
            ),
            **dict.fromkeys((*cached, *ordinary), "value = 1\n"),
        },
    )
    git(root, "add", "--force", "--", *cached)
    assert set(git(root, "ls-files", "--", *cached).stdout.splitlines()) == set(cached)
    command = [sys.executable, "-m", "pre_commit", "run", "--files"]
    run([*command, *cached], cwd=root, env={"PRE_COMMIT_HOME": str(tmp_path / "hook cache")})
    log = root / "invocation.json"
    assert not log.exists()
    run(
        [*command, *cached, *ordinary],
        cwd=root,
        env={"PRE_COMMIT_HOME": str(tmp_path / "hook cache")},
    )
    assert set(json.loads(log.read_text(encoding="utf-8"))) == set(ordinary)


@pytest.mark.parametrize(
    "config_path",
    [PRECOMMIT_CONFIG, *(rendered_pre_commit(name) for name in TOOLCHAINS)],
    ids=["infra", *TOOLCHAINS],
)
def test_rendered_configurations_meet_their_own_yamllint_line_length(config_path: Path) -> None:
    # A consumer's rendering spells {infra}/ out, so its lines run longer than Infra's.
    limit = read_yaml(REPOSITORY_ROOT / ".yamllint.yaml")["rules"]["line-length"]["max"]
    long = [line for line in config_path.read_text().splitlines() if len(line) > limit]
    assert long == []


def test_pre_commit_mypy_covers_production_code_and_tests() -> None:
    config = read_yaml(PRECOMMIT_CONFIG)
    mypy = next(
        hook
        for repository in config["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "mypy"
    )
    # The hook checks what the project's [tool.mypy] names, whatever a commit touches.
    assert mypy["pass_filenames"] is False
    files = tomllib.loads((REPOSITORY_ROOT / "pyproject.toml").read_text())["tool"]["mypy"]["files"]
    assert {"tools", "tests"} <= set(files)


@pytest.mark.heavy
def test_actionlint_lints_every_workflow_the_scaffold_renders() -> None:
    """The stubs every consumer receives are workflows too: actionlint must see each tracked
    workflow, Infra's own and every template layer's."""
    hooks = [
        hook
        for repository in read_yaml(PRECOMMIT_CONFIG)["repos"]
        for hook in repository.get("hooks", [])
        if hook["id"] == "actionlint"
    ]
    assert len(hooks) == 1
    pattern = re.compile(hooks[0]["files"])
    workflows = [
        path
        for path in git(REPOSITORY_ROOT, "ls-files").stdout.splitlines()
        if re.search(r"(^|/)\.github/workflows/[^/]+\.ya?ml$", path)
    ]
    assert any(path.startswith("scaffold/templates/base/") for path in workflows)
    assert [path for path in workflows if not pattern.search(path)] == []


@pytest.mark.parametrize(
    ("message", "accepted"),
    [
        ("feat: add a thing\n", True),
        ("fix(scaffold)!: break it\n\nBody.\n", True),
        ('Revert "feat: x"\n\nThis reverts commit abc.\n', True),
        ("Merge branch 'side'\n", True),
        ("fixup! feat: x\n", True),
        ("feat: still accepts optional [skip ci]\n", True),
        ("Keep this exact message\n", False),
        ("feat: \n\nBody.\n", False),
        ("feature: x\n", False),
        ("feat:x\n", False),
    ],
)
def test_commit_messages_are_conventional(message: str, accepted: bool) -> None:
    # pygrep's --multiline matches the whole message with re.MULTILINE and re.DOTALL, and
    # --negate fails a message the pattern does not match.
    hook = next(
        hook
        for repository in read_yaml(rendered_pre_commit("python"))["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "conventional-commit"
    )
    assert hook["name"] == "Conventional Commits"
    assert (hook["language"], hook["args"], hook["stages"]) == (
        "pygrep",
        ["--multiline", "--negate"],
        ["commit-msg"],
    )
    pattern = re.compile(hook["entry"].encode(), re.MULTILINE | re.DOTALL)
    assert bool(pattern.search(message.encode())) == accepted


@pytest.mark.parametrize(
    ("line", "refused"),
    [
        ("export KEROACK_BILLABLE_TESTS=1", True),
        ("KEROACK_BILLABLE_TESTS: '1'", True),
        ("KEROACK_BILLABLE_BUDGET_USD=1", True),
        ('  KEROACK_BILLABLE_BUDGET_USD: "0.5"', True),
        ("export KEROACK_BILLABLE_BUDGET_USD=.25", True),
        ("# KEROACK_BILLABLE_TESTS=1 runs them, as KEROACK_BILLABLE_BUDGET_USD=1 does", False),
        ("KEROACK_BILLABLE_TESTS=0", False),
        ("KEROACK_BILLABLE_BUDGET_USD: ${{ inputs.budget }}", False),
        ('extra+=(--env "KEROACK_BILLABLE_BUDGET_USD=$KEROACK_BILLABLE_BUDGET_USD")', False),
    ],
)
def test_no_tracked_file_grants_billable_tests_or_a_budget(line: str, refused: bool) -> None:
    """The user grants billable tests to a run, and its caller gives their budget, so a tracked
    line outside a comment that sets either fails."""
    hook = next(
        hook
        for repository in read_yaml(rendered_pre_commit("python"))["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "billable-opt-in"
    )
    assert hook["language"] == "pygrep"
    assert bool(re.search(hook["entry"], line)) == refused


def native_gap_hook(config_path: Path) -> dict:
    hooks = [
        hook
        for repository in read_yaml(config_path)["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "native-gap"
    ]
    assert len(hooks) == 1, [
        hook["id"] for repo in read_yaml(config_path)["repos"] for hook in repo["hooks"]
    ]
    return hooks[0]


@pytest.mark.parametrize(
    "config_path",
    [PRECOMMIT_CONFIG, *(rendered_pre_commit(name) for name in TOOLCHAINS)],
    ids=["infra", *TOOLCHAINS],
)
def test_native_gap_is_the_base_layers_offline_local_pygrep_hook_everywhere(
    config_path: Path,
) -> None:
    """AGENTS.md's Native first rule is one gate: the base layer holds it, and the root and
    every toolchain's rendering hold it byte for byte, since it spells no {infra} path."""
    hook = native_gap_hook(config_path)
    layer = native_gap_hook(REPOSITORY_ROOT / "scaffold/pre-commit/base.yaml")
    assert hook == layer
    assert hook["language"] == "pygrep"
    # --multiline reads each file whole (re.MULTILINE | re.DOTALL), \A still anchors the
    # opening, and --negate fails a selected file the pattern misses.
    assert hook["args"] == ["--multiline", "--negate"]
    assert hook["entry"].startswith("(?x)\\A")
    # Native selection: a regular text file, never a symlink, a submodule or binary content.
    assert hook["types"] == ["file", "text"]
    # No exclude: exists, so nothing can mask a project's declared verbatim originals,
    # which only the whitespace fixers skip.
    assert "exclude" not in hook


NATIVE_GAP_OPENINGS = [
    pytest.param("# Native gap: Bash has no native bootstrap.\n", True, id="plain"),
    pytest.param("# Native gap: Bash has no native bootstrap.\r\n", True, id="crlf"),
    pytest.param("# Native gap: Bash has no native bootstrap.", True, id="no final newline"),
    pytest.param("#!/bin/sh\n# Native gap: Reason text.\n", True, id="shebang"),
    pytest.param("#!/bin/sh\r\n# Native gap: Reason text.\r\n", True, id="shebang crlf"),
    pytest.param(
        "#!/usr/bin/env python3\n# -*- coding: utf-8 -*-\n# Native gap: Reason text.\n",
        True,
        id="pep 263 after shebang",
    ),
    pytest.param("# coding: utf-8\n# Native gap: Reason text.\n", True, id="pep 263 opening"),
    pytest.param("#Requires -Version 7.6\n# Native gap: Reason text.\n", True, id="requires"),
    pytest.param(
        "#Requires -Version 5.1\r\n#requires -Modules Pester\r\n# Native gap: Reason text.\r\n",
        True,
        id="repeated requires",
    ),
    pytest.param("// # Native gap: Node has no built-in comparison.\n", True, id="node"),
    pytest.param(
        "@rem # Native gap: Windows needs Python discovery.\r\n@echo off\r\n", True, id="batch"
    ),
    pytest.param("rem # Native gap: Batch accepts lowercase rem.\n", True, id="lowercase rem"),
    pytest.param(
        '# Native gap: Reason text.\n"""Module docstring."""\n', True, id="before docstring"
    ),
    pytest.param("# Native gap: Reason text.\nset -eu\n", True, id="before code"),
    pytest.param("#!/bin/sh\nset -eu\n", False, id="absent"),
    pytest.param("#!/bin/sh\nset -eu\n# Native gap: At the end.\n", False, id="footer"),
    pytest.param("set -eu\n# Native gap: Reason text.\n", False, id="post code"),
    pytest.param('"""Doc."""\n# Native gap: Reason text.\n', False, id="post docstring"),
    pytest.param("# Native gap:\n", False, id="empty"),
    pytest.param("# Native gap:   \n", False, id="spaces only"),
    pytest.param("# Native gap:\t\n", False, id="tab only"),
    pytest.param("#!/bin/sh\n\n# Native gap: Reason text.\n", False, id="after blank line"),
    pytest.param("# A summary.\n# Native gap: Reason text.\n", False, id="after a comment"),
    pytest.param(
        "#!/bin/sh\n# shellcheck disable=SC2086\n# Native gap: Reason text.\n",
        False,
        id="after a directive",
    ),
    pytest.param("@echo off\r\n@rem # Native gap: Reason text.\r\n", False, id="batch post code"),
    pytest.param("#Native gap: Reason text.\n", False, id="no space after hash"),
    pytest.param("# native gap: Reason text.\n", False, id="lowercase marker"),
    pytest.param("# Native Gap: Reason text.\n", False, id="capitalized gap"),
    pytest.param("# Native gap reason text.\n", False, id="missing colon"),
    pytest.param("# Native gap : Reason text.\n", False, id="space before colon"),
    pytest.param("## Native gap: Reason text.\n", False, id="doubled hash"),
    pytest.param("// Native gap: Reason text.\n", False, id="node without the marker"),
    pytest.param("", False, id="empty file"),
]


@pytest.mark.parametrize(("content", "accepted"), NATIVE_GAP_OPENINGS)
def test_native_gap_opening_contract(content: str, accepted: bool) -> None:
    # The gate anchors on \A over the whole file, permits only the interpreter's own
    # preambles, and requires the exact marker with same-line non-whitespace reason text.
    hook = native_gap_hook(PRECOMMIT_CONFIG)
    pattern = re.compile(hook["entry"].encode(), re.MULTILINE | re.DOTALL)
    assert bool(pattern.search(content.encode())) == accepted


def test_native_gap_selects_command_entrypoints_and_leaves_test_trees_out() -> None:
    hook = native_gap_hook(PRECOMMIT_CONFIG)
    # The selector is one positively anchored expression: its lookaheads keep the test,
    # fixture and testdata trees and the imported pytest plugin out of the gate.
    include = re.compile(hook["files"])

    def selected(path: str) -> bool:
        return bool(include.search(path))

    # Every retained production surface: scripts and sourced shell whatever their suffix,
    # .envrc stubs, extensionless bin/binx commands, and the Python and Node files of a
    # command bundle, executable or not, wherever the bundle lives.
    for path in (
        "setup.sh",
        ".envrc",
        "scaffold/templates/base/.envrc",
        ".agents/hooks/pre-commit.sh",
        "tools/internal/lib/lib.sh",
        ".agents/skills/screenshot/binx/agent-shot",
        "bin/tool",
        "tools/cmd/project/install-git-hooks.py",
        ".agents/skills/draft-goal/scripts/validate_goal.py",
        ".agents/skills/screenshot/lib/agentshot/__main__.py",
        ".agents/skills/screenshot/lib/agentshot/helpers/mutter_capture.py",
        ".agents/skills/memory-leak-debugging/references/compare_snapshots.js",
        "generate.py",
        "provision/packages.ps1",
        "selftest.sh",
        "third_party/submodules.sh",
    ):
        assert selected(path), path
    # Assets, generated protocol libraries and a bin file with an extension are not
    # standalone commands; test trees, fixtures and the imported pytest plugin are data.
    for path in (
        ".agents/skills/fastapi-router-py/assets/template.py",
        "scaffold/templates/toolchain/python-package/version.py",
        "scaffold/templates/starter/dart-tui/bin/__PACKAGE_NAME__.dart",
        "scaffold/templates/toolchain/python/tests/conftest.py",
        "tests/fixtures/fake-runtime.sh",
        "provision/internal/project/testdata/python-service/tools/prepare-python-dependencies.sh",
        "test/support/pty_driver.py",
        "fixtures/run.sh",
        "tools/pytest/keroack_pytest_modes.py",
        "third_party/keroack/infra/tools/pytest/keroack_pytest_modes.py",
    ):
        assert not selected(path), path


@pytest.mark.heavy
def test_native_gap_runs_through_pre_commit_and_pins_native_selection(tmp_path: Path) -> None:
    """The offline local hook itself selects and filters: pre-commit resolves its tags, so a
    symlink — to a valid or an invalid target — a submodule gitlink that the selector itself
    matches, and binary content stay out, only the files that miss the opening reason fail,
    and every selected command fails once its reason is gone."""
    hook = native_gap_hook(rendered_pre_commit("python"))
    root = tmp_path / "native gap project"
    passing = {
        "run.sh": "#!/bin/sh\n# Native gap: No native facility yet.\n",
        ".envrc": "# Native gap: direnv needs a sourceable bridge.\n",
        "binx/tool": "# Native gap: An extensionless launcher discovers Python.\n",
        "bin/tool": "#!/bin/sh\n# Native gap: A bin launcher does too.\n",
        "tools/install.py": "# Native gap: No native installer guards hook ownership.\n",
        "scripts/validate.py": "# Native gap: No native validator answers.\n",
        "helpers/capture.py": "# Native gap: Capture stays in one process.\n",
        "references/compare.js": "// # Native gap: Node has no built-in comparison.\n",
        "lib/agentshot/__main__.py": "# Native gap: The module runner needs this entry.\n",
        "generate.py": "# Native gap: No native generator writes this.\n",
        "selftest.sh": "#!/bin/bash\n# Native gap: Shipped diagnostics are commands.\n",
        "third_party/submodules.sh": "#!/bin/sh\n# Native gap: Submodule sync needs a script.\n",
    }
    failing = {"broken.sh": "#!/bin/sh\n", "empty-reason.ps1": "# Native gap:\n"}
    outside = {
        "tests/fake-runtime.sh": "#!/bin/sh\n",
        "provision/internal/project/testdata/prep.sh": "#!/bin/sh\n",
        "fixtures/run.sh": "#!/bin/sh\n",
        "tools/pytest/keroack_pytest_modes.py": "",
    }
    initialize_repository(
        root,
        {
            ".pre-commit-config.yaml": json.dumps({"repos": [{"repo": "local", "hooks": [hook]}]}),
            **passing,
            **failing,
            **outside,
        },
    )
    # Binary content, a symlink to a valid and one to an invalid target, and a submodule
    # gitlink the selector itself matches (its directory tag, not the selector, excludes
    # it): none is a selected text file.
    (root / "binx").mkdir(exist_ok=True)
    (root / "binx/blob").write_bytes(b"\x00\x01\x02 native gap payload")
    (root / "link.sh").symlink_to("run.sh")
    (root / "missing.sh").symlink_to("no such target.sh")
    (root / "submod.sh").mkdir()
    commit = git(root, "rev-parse", "HEAD").stdout.strip()
    git(root, "update-index", "--add", "--cacheinfo", f"160000,{commit},submod.sh")
    commit_all(root, "fixture 2")
    command = [sys.executable, "-m", "pre_commit", "run", "native-gap", "--all-files"]
    known = (
        set(passing)
        | set(failing)
        | set(outside)
        | {"binx/blob", "link.sh", "missing.sh", "submod.sh"}
    )
    broken = run(command, cwd=root, check=False)
    assert broken.returncode == 1, broken.stdout + broken.stderr
    assert {line for line in broken.stdout.splitlines() if line in known} == set(failing)
    (root / "broken.sh").write_text("#!/bin/sh\n# Native gap: Repaired reason.\n", encoding="utf-8")
    (root / "empty-reason.ps1").write_text("# Native gap: Repaired reason.\n", encoding="utf-8")
    repaired = run(command, cwd=root, check=False)
    assert repaired.returncode == 0, repaired.stdout + repaired.stderr
    # Every selected command fails without its reason, whatever kind of entrypoint it is.
    reason = re.compile(r"(?m)^(@rem |rem |// )?# Native gap:.*(?:\r?\n|$)")
    for path in passing:
        (root / path).write_text(
            reason.sub("", (root / path).read_text(encoding="utf-8"), count=1), encoding="utf-8"
        )
    stripped = run(command, cwd=root, check=False)
    assert stripped.returncode == 1, stripped.stdout + stripped.stderr
    assert {line for line in stripped.stdout.splitlines() if line in known} == set(passing)


@pytest.mark.heavy
@pytest.mark.skipif(shutil.which("rustfmt") is None, reason="rustfmt is not installed")
def test_the_rust_layer_formats_by_the_rust_toolchains_shared_rustfmt_toml(tmp_path: Path) -> None:
    # Edition 2024's let chains parse, and a 123-column chain stays on one line.
    hook = next(
        repository
        for repository in read_yaml(rendered_pre_commit("rust"))["repos"]
        if any(hook["id"] == "rustfmt" for hook in repository["hooks"])
    )
    registry = tomllib.loads((REPOSITORY_ROOT / "scaffold/templates/registry.toml").read_text())
    template = registry["toolchains"]["rust"]["shared"]["rustfmt.toml"]
    source = (
        "pub fn first_even(values: &[i64], limit: i64) -> Option<i64> {\n"
        "    if let Some(first) = values.first()\n"
        "        && first % 2 == 0\n"
        "    {\n"
        "        return Some(*first);\n"
        "    }\n"
        "    values.iter().copied().filter(|value| value % 2 == 0 && *value < limit)"
        ".map(|value| value * 2).find(|value| *value > 0)\n"
        "}\n"
    )
    root = tmp_path / "rust project"
    initialize_repository(
        root,
        {
            ".pre-commit-config.yaml": json.dumps({"repos": [hook]}),
            "rustfmt.toml": (REPOSITORY_ROOT / "scaffold/templates" / template).read_text(),
            "src/lib.rs": source,
        },
    )
    result = run(
        [sys.executable, "-m", "pre_commit", "run", "--all-files"],
        cwd=root,
        # A supplied environment keeps the rustup locations the harness drops.
        env={**os.environ, "PRE_COMMIT_HOME": str(tmp_path / "hook cache")},
        check=False,
    )
    assert result.returncode == 0, result.stdout + result.stderr
    assert (root / "src/lib.rs").read_text() == source


@pytest.mark.heavy
@pytest.mark.parametrize(
    "config_path",
    [PRECOMMIT_CONFIG, *(rendered_pre_commit(name) for name in TOOLCHAINS)],
    ids=["infra", *TOOLCHAINS],
)
def test_no_symbolic_link_enters_a_repository_archive(tmp_path: Path, config_path: Path) -> None:
    """A job that names an action of a repository receives GitHub's archive of the commit,
    which holds no submodule, and the runner copies it following every link: one whose target
    the archive lacks fails the job before its first step. The base layer's .gitattributes
    keeps the agent directories out of every archive, a nested one elsewhere staying, and its
    archive-links hook fails while a tracked link's own path is not export-ignore."""
    hooks = [
        hook
        for repository in read_yaml(config_path)["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "archive-links"
    ]
    assert len(hooks) == 1
    root = tmp_path / "archive project"
    attributes = REPOSITORY_ROOT / "scaffold/templates/base/.gitattributes"
    initialize_repository(
        root,
        {
            ".pre-commit-config.yaml": json.dumps({"repos": [{"repo": "local", "hooks": hooks}]}),
            ".gitattributes": attributes.read_text(encoding="utf-8"),
            "AGENTS.md": "instructions\n",
            "nested/.agents/kept.md": "kept\n",
        },
    )
    infra = "../../third_party/keroack/infra"
    links = {
        ".claude/CLAUDE.md": "../AGENTS.md",
        ".agents/rules/python.md": f"{infra}/.agents/rules/python.md",
        ".claude/rules/python.md": f"{infra}/.claude/rules/python.md",
        ".qwen/rules/python.md": f"{infra}/.qwen/rules/python.md",
        ".agents/skills/grilling": f"{infra}/.agents/skills/grilling",
        ".claude/skills/grilling": f"{infra}/.agents/skills/grilling",
        ".agents/worktrees": "../.claude/worktrees",
    }
    for link, target in links.items():
        (root / link).parent.mkdir(parents=True, exist_ok=True)
        (root / link).symlink_to(target)
    commit_all(root, "links")
    git(root, "archive", "--format=tar", "--output", str(tmp_path / "archive.tar"), "HEAD")
    with tarfile.open(tmp_path / "archive.tar") as archive:
        members = archive.getmembers()
    assert [member.name for member in members if member.issym() or member.islnk()] == []
    assert {"AGENTS.md", "nested/.agents/kept.md"} <= {member.name for member in members}
    command = [sys.executable, "-m", "pre_commit", "run", "archive-links", "--all-files"]
    hook_cache = {"PRE_COMMIT_HOME": str(tmp_path / "hook cache")}
    kept_out = run(command, cwd=root, env=hook_cache, check=False)
    assert kept_out.returncode == 0, kept_out.stdout + kept_out.stderr
    (root / "docs").mkdir()
    (root / "docs/agents.md").symlink_to("../AGENTS.md")
    git(root, "add", "docs/agents.md")
    stray = run(command, cwd=root, env=hook_cache, check=False)
    assert stray.returncode == 1, stray.stdout + stray.stderr
    assert "\tdocs/agents.md" in stray.stdout


@pytest.mark.parametrize(
    "config_path",
    [PRECOMMIT_CONFIG, *(rendered_pre_commit(name) for name in TOOLCHAINS)],
    ids=["infra", *TOOLCHAINS],
)
def test_semver_versions_hook_is_present_everywhere(config_path: Path) -> None:
    hooks = [
        hook
        for repository in read_yaml(config_path)["repos"]
        for hook in repository["hooks"]
        if hook["id"] == "semver-versions"
    ]
    assert len(hooks) == 1
    hook = hooks[0]
    assert hook["language"] == "system"
    assert hook["pass_filenames"] is False
    assert hook["always_run"] is True
    assert hook["entry"].endswith("provision/packages.sh project check-versions --root .")
