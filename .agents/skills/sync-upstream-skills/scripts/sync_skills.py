#!/usr/bin/env python3
# Native gap: Git does not normalize upstream skill metadata or create provider projections.
"""Synchronize external agent skills from an upstream repository into keroack/infra."""

import argparse
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

import yaml

KNOWN_SOURCES: dict[str, str] = {
    "cloudflare": "https://github.com/cloudflare/skills.git",
    "flutter": "https://github.com/flutter/agent-plugins.git",
    "microsoft": "https://github.com/microsoft/skills.git",
    "playwright": "https://github.com/microsoft/playwright-cli.git",
    "playwright-cli": "https://github.com/microsoft/playwright-cli.git",
    "stripe": "https://github.com/stripe/ai.git",
    "tailscale": "https://github.com/tailscale/tailscale-skill.git",
}
DEFAULT_UPSTREAM_URL = KNOWN_SOURCES["flutter"]
DEFAULT_UPSTREAM_REF = "main"

REPO_ROOT = Path(__file__).resolve().parents[4]
SKILLS_ROOT = REPO_ROOT / ".agents" / "skills"
CLAUDE_SKILLS_ROOT = REPO_ROOT / ".claude" / "skills"


def temporary_root() -> Path:
    """Infra's per-user temporary root, `<system temp>/infra`, created private on first use. Its
    fixed name is shared by every user of the host, so a link, another user's directory, or one
    others can write is refused."""
    root = Path(tempfile.gettempdir()).resolve() / "infra"
    try:
        root.mkdir(mode=0o700)
    except FileExistsError:
        pass
    metadata = root.lstat()
    if (
        not stat.S_ISDIR(metadata.st_mode)
        or getattr(metadata, "st_reparse_tag", 0) & 0x20000000
        or (os.name != "nt" and (metadata.st_uid != os.geteuid() or metadata.st_mode & 0o022))
    ):
        raise RuntimeError(f"temporary root is not a private directory: {root}")
    return root


def resolve_source(source_arg: str, default_ref: str) -> tuple[str, str, str | None]:
    """Resolve source input to (clone_url_or_dir, git_ref, target_skill_hint)."""
    if source_arg in KNOWN_SOURCES:
        return KNOWN_SOURCES[source_arg], default_ref, None

    # GitHub tree URL: https://github.com/<org>/<repo>/tree/<ref>/<subpath>
    tree_match = re.match(
        r"^https?://github\.com/([^/]+)/([^/]+)/tree/([^/]+)(?:/(.+))?/?$", source_arg
    )
    if tree_match:
        owner, repo, branch, subpath = tree_match.groups()
        repo_clean = repo.removesuffix(".git")
        git_url = f"https://github.com/{owner}/{repo_clean}.git"
        skill_hint = subpath.rstrip("/").split("/")[-1] if subpath else None
        return git_url, branch, skill_hint

    # GitHub repository URL: https://github.com/<org>/<repo>[.git]
    repo_match = re.match(r"^https?://github\.com/([^/]+)/([^/]+?)(?:\.git)?/?$", source_arg)
    if repo_match:
        owner, repo = repo_match.groups()
        return f"https://github.com/{owner}/{repo}.git", default_ref, None

    return source_arg, default_ref, None


def parse_frontmatter(content: str) -> tuple[dict[str, object], str]:
    match = re.match(r"\A---\n(.*?)\n---\n", content, flags=re.DOTALL)
    if not match:
        return {}, content
    try:
        data = yaml.safe_load(match.group(1))
    except Exception:
        return {}, content
    if not isinstance(data, dict):
        return {}, content
    return data, content[match.end() :]


def sanitize_frontmatter(content: str) -> str:
    fm_raw, body = parse_frontmatter(content)
    if not fm_raw:
        return content

    clean_dict: dict[str, object] = {}
    if "name" in fm_raw:
        clean_dict["name"] = fm_raw["name"]
    if "description" in fm_raw:
        clean_dict["description"] = fm_raw["description"]
    if fm_raw.get("disable-model-invocation") is True:
        clean_dict["disable-model-invocation"] = True

    clean_yaml = yaml.safe_dump(
        clean_dict, sort_keys=False, width=1000, allow_unicode=True
    ).strip()
    return f"---\n{clean_yaml}\n---\n{body}"


def ensure_claude_symlink(skill_name: str) -> None:
    CLAUDE_SKILLS_ROOT.mkdir(parents=True, exist_ok=True)
    symlink_path = CLAUDE_SKILLS_ROOT / skill_name
    target_rel = f"../../.agents/skills/{skill_name}"
    if symlink_path.is_symlink():
        if os.readlink(symlink_path) == target_rel:
            return
        symlink_path.unlink()
    elif symlink_path.exists():
        if symlink_path.is_dir():
            shutil.rmtree(symlink_path)
        else:
            symlink_path.unlink()
    os.symlink(target_rel, symlink_path)
    print(f"  [symlink] Created .claude/skills/{skill_name} -> {target_rel}")


def ensure_openai_metadata(skill_path: Path, skill_name: str, description: str) -> None:
    agents_dir = skill_path / "agents"
    agents_dir.mkdir(parents=True, exist_ok=True)
    openai_yaml = agents_dir / "openai.yaml"
    if not openai_yaml.exists():
        display_name = " ".join(word.capitalize() for word in skill_name.split("-"))
        normalized = " ".join(description.split())
        short_desc = (
            re.split(r"\.(?:\s|$)", normalized, maxsplit=1)[0].strip() if normalized else skill_name
        )
        if len(short_desc) > 80:
            trimmed = short_desc[:77]
            if " " in trimmed:
                trimmed = trimmed.rsplit(" ", 1)[0]
            short_desc = trimmed.rstrip(",;:-—") + "..."
        content = (
            "interface:\n"
            f"  display_name: {json.dumps(display_name, ensure_ascii=False)}\n"
            f"  short_description: {json.dumps(short_desc, ensure_ascii=False)}\n"
            "  default_prompt: >-\n"
            f"    Use ${skill_name} to perform {skill_name} tasks.\n\n"
            "policy:\n"
            "  allow_implicit_invocation: true\n"
        )
        openai_yaml.write_text(content, encoding="utf-8")
        print(f"  [metadata] Created {openai_yaml.relative_to(REPO_ROOT)}")


def discover_skills(source_dir: Path) -> dict[str, Path]:
    discovered: dict[str, Path] = {}
    skill_files = sorted(
        source_dir.rglob("SKILL.md"),
        key=lambda p: (len(p.relative_to(source_dir).parts), p.relative_to(source_dir).parts),
    )
    for skill_file in skill_files:
        parts = skill_file.relative_to(source_dir).parts
        if any(part == ".git" for part in parts):
            continue
        skill_dir = skill_file.parent
        discovered.setdefault(skill_dir.name, skill_dir)
    return discovered


def sync_skill(source_dir: Path, skill_name: str, dry_run: bool) -> bool:
    source_skill_md = source_dir / "SKILL.md"
    if not source_skill_md.is_file():
        print(f"  [skip] {skill_name}: missing SKILL.md in upstream")
        return False

    dest_skill_dir = SKILLS_ROOT / skill_name
    print(f"\nProcessing skill: {skill_name}")

    if dry_run:
        print(f"  [dry-run] Would sync {source_dir} -> {dest_skill_dir.relative_to(REPO_ROOT)}")
        return True

    dest_skill_dir.mkdir(parents=True, exist_ok=True)

    # Sync files
    for item in source_dir.iterdir():
        dest_item = dest_skill_dir / item.name
        if item.is_dir():
            if dest_item.exists():
                shutil.rmtree(dest_item)
            shutil.copytree(item, dest_item)
        else:
            shutil.copy2(item, dest_item)

    # Sanitize frontmatter
    dest_skill_md = dest_skill_dir / "SKILL.md"
    content = dest_skill_md.read_text(encoding="utf-8")
    sanitized = sanitize_frontmatter(content)
    dest_skill_md.write_text(sanitized, encoding="utf-8")

    fm, _ = parse_frontmatter(sanitized)
    desc = str(fm.get("description", ""))

    # Ensure provider projection and metadata
    ensure_claude_symlink(skill_name)
    ensure_openai_metadata(dest_skill_dir, skill_name, desc)

    print(f"  [synced] Successfully updated .agents/skills/{skill_name}")
    return True


def main() -> int:
    parser = argparse.ArgumentParser(
        description="Synchronize skills from an upstream source into keroack/infra."
    )
    parser.add_argument(
        "--source",
        default="flutter",
        help=(
            "Upstream Git repository URL, local path, or preset name "
            f"({', '.join(KNOWN_SOURCES.keys())}; default: flutter)"
        ),
    )
    parser.add_argument(
        "--ref",
        default=DEFAULT_UPSTREAM_REF,
        help=f"Target Git ref/branch/tag (default: {DEFAULT_UPSTREAM_REF})",
    )
    parser.add_argument(
        "--skill",
        action="append",
        dest="skills",
        help="Specific skill name to sync (repeatable; default: only existing local skills)",
    )
    parser.add_argument(
        "--all",
        action="store_true",
        help="Sync all discovered upstream skills (including new ones not in .agents/skills/)",
    )
    parser.add_argument(
        "--dry-run", action="store_true", help="Inspect changes without writing to disk"
    )

    args = parser.parse_args()

    resolved_source, inferred_ref, skill_hint = resolve_source(args.source, DEFAULT_UPSTREAM_REF)
    target_ref = args.ref if args.ref != DEFAULT_UPSTREAM_REF else inferred_ref
    source_path = Path(resolved_source)

    if source_path.is_dir():
        skills_source = source_path
        cleanup_temp = False
        temp_dir = None
    else:
        temp_dir = tempfile.mkdtemp(prefix="skills-sync.", dir=temporary_root())
        cleanup_temp = True
        print(f"Cloning {resolved_source} (ref: {target_ref}) into temporary workspace...")
        try:
            subprocess.run(
                ["git", "clone", "--depth", "1", "--branch", target_ref, resolved_source, temp_dir],
                check=True,
                capture_output=True,
                text=True,
            )
        except subprocess.CalledProcessError as err:
            print(f"Error cloning repository: {err.stderr}", file=sys.stderr)
            shutil.rmtree(temp_dir, ignore_errors=True)
            return 1

        skills_source = Path(temp_dir)

    try:
        available_skills = discover_skills(skills_source)

        if not available_skills:
            print(f"No valid skills found in {skills_source}")
            return 1

        if args.skills:
            target_skills = args.skills
        elif args.all:
            target_skills = list(available_skills.keys())
        elif skill_hint and skill_hint in available_skills:
            target_skills = [skill_hint]
            print(f"Syncing skill specified by source path: {skill_hint}")
        else:
            local_skills = {
                p.name for p in SKILLS_ROOT.iterdir() if p.is_dir() and (p / "SKILL.md").is_file()
            }
            target_skills = sorted(list(local_skills.intersection(available_skills.keys())))
            if not target_skills:
                print(
                    "No matching existing local skills found in upstream source.\n"
                    "Use '--skill <name>' to vendor a new skill or '--all' to import everything."
                )
                return 0
            print(
                f"Syncing {len(target_skills)} existing local skill(s) found in upstream source: "
                f"{', '.join(target_skills)}"
            )
        synced_count = 0

        for skill_name in sorted(target_skills):
            skill_src = available_skills.get(skill_name)
            if not skill_src or not skill_src.is_dir():
                print(f"Warning: requested skill '{skill_name}' not found in source.")
                continue
            if sync_skill(skill_src, skill_name, args.dry_run):
                synced_count += 1

        print(f"\nSummary: {synced_count} skill(s) processed.")
        if not args.dry_run:
            print("Next steps:")
            print(
                "1. Update provision/internal/contract/repository_contract_agents_test.go"
                " (repoConSkills)."
            )
            print("2. If scaffolded, name it in scaffold/templates/registry.toml's link sets.")
            print("3. Run: go test -count=1 ./provision/internal/contract")

    finally:
        if cleanup_temp and temp_dir and os.path.exists(temp_dir):
            shutil.rmtree(temp_dir, ignore_errors=True)

    return 0


if __name__ == "__main__":
    sys.exit(main())
