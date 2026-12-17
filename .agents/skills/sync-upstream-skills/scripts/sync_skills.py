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
from pathlib import Path, PurePosixPath

import yaml

KNOWN_SOURCES: dict[str, str] = {
    "android": "https://github.com/android/skills.git",
    "buf": "https://github.com/bufbuild/claude-plugins.git",
    "chrome-devtools": "https://github.com/ChromeDevTools/chrome-devtools-mcp.git",
    "cloudflare": "https://github.com/cloudflare/skills.git",
    "docker": "https://github.com/docker/skills.git",
    "flutter": "https://github.com/flutter/agent-plugins.git",
    "microsoft": "https://github.com/microsoft/skills.git",
    "modern-web": "https://github.com/GoogleChrome/modern-web-guidance.git",
    "playwright": "https://github.com/microsoft/playwright-cli.git",
    "stripe": "https://github.com/stripe/ai.git",
    "tailscale": "https://github.com/tailscale/tailscale-skill.git",
    "terraform": "https://github.com/hashicorp/agent-skills.git",
}
PRESET_ALIASES: dict[str, str] = {
    "playwright-cli": "playwright",
}

REPO_ROOT = Path(__file__).resolve().parents[4]
SKILLS_ROOT = REPO_ROOT / "scaffold" / "skills"

SKILL_NAME_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")
SKIP_NAMES = frozenset({".git", ".DS_Store", "skill.yaml"})
# Upstream subtrees bundled only for a skill's external CLI package and never read by SKILL.md.
SKILL_EXCLUDE_DIRS: dict[str, frozenset[str]] = {
    "modern-web-guidance": frozenset({"guides"}),
}

PREAMBLE_RE = re.compile(
    r"\A"
    r"(?:#![^\r\n]+\r?\n)?"
    r"(?:#[^\r\n]*coding[:=][ \t]*[-\w.]+[^\r\n]*\r?\n)?"
    r"(?:(?i:#requires)[ \t]+\S[^\r\n]*\r?\n)*"
)
NATIVE_GAP_LINE_RE = re.compile(r"^(?:#|// #|(?i:@?rem) #) Native gap:[ \t]+\S[^\r\n]*$")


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


def validate_skill_name(name: str) -> str:
    if not name or name in {".", ".."} or not SKILL_NAME_RE.match(name):
        raise ValueError(f"invalid skill name: {name!r}")
    return name


def canonical_presets() -> list[tuple[str, str]]:
    """Return unique (preset_name, url) pairs in sorted preset order."""
    return [(preset, KNOWN_SOURCES[preset]) for preset in sorted(KNOWN_SOURCES)]


def resolve_preset_category(source_arg: str, resolved_url: str) -> str | None:
    """Return the canonical preset category for a preset name, alias, or matching preset URL."""
    canonical = PRESET_ALIASES.get(source_arg, source_arg)
    if canonical in KNOWN_SOURCES:
        return canonical
    for preset, url in KNOWN_SOURCES.items():
        if resolved_url == url:
            return preset
    return None


def local_skill_categories(category: str | None) -> dict[str, str]:
    """Map local skill name -> category under scaffold/skills/<category>/<skill>."""
    found: dict[str, str] = {}
    if not SKILLS_ROOT.is_dir():
        return found
    if category is not None:
        cat_dir = SKILLS_ROOT / category
        if cat_dir.is_dir():
            for p in sorted(cat_dir.iterdir()):
                if p.is_dir() and (p / "SKILL.md").is_file():
                    found[p.name] = category
        return found
    for cat_dir in sorted(SKILLS_ROOT.iterdir()):
        if not cat_dir.is_dir() or cat_dir.name == "keroack":
            continue
        for p in sorted(cat_dir.iterdir()):
            if p.is_dir() and (p / "SKILL.md").is_file():
                found[p.name] = cat_dir.name
    return found


def resolve_source(
    source_arg: str, default_ref: str | None = None
) -> tuple[str, str | None, str | None]:
    """Resolve source input to (clone_url_or_dir, inferred_ref, subpath)."""
    canonical = PRESET_ALIASES.get(source_arg, source_arg)
    if canonical in KNOWN_SOURCES:
        return KNOWN_SOURCES[canonical], default_ref, None

    cleaned = source_arg
    if cleaned.startswith(("http://", "https://")):
        cleaned = cleaned.split("?", 1)[0].split("#", 1)[0]

    # GitHub tree URL: https://github.com/<org>/<repo>/tree/<ref>[/<subpath>]
    tree_match = re.match(
        r"^https?://github\.com/([^/]+)/([^/]+)/tree/([^/]+)(?:/(.+))?/?$", cleaned
    )
    if tree_match:
        owner, repo, branch, raw_subpath = tree_match.groups()
        repo_clean = repo.removesuffix(".git")
        git_url = f"https://github.com/{owner}/{repo_clean}.git"
        subpath: str | None = None
        if raw_subpath:
            parts = [p for p in PurePosixPath(raw_subpath.strip("/")).parts if p not in ("", ".")]
            if any(p == ".." for p in parts):
                raise ValueError(f"unsafe subpath in source URL: {raw_subpath!r}")
            subpath = "/".join(parts) if parts else None
        return git_url, branch, subpath

    # GitHub repository URL: https://github.com/<org>/<repo>[.git]
    repo_match = re.match(r"^https?://github\.com/([^/]+)/([^/]+?)(?:\.git)?/?$", cleaned)
    if repo_match:
        owner, repo = repo_match.groups()
        return f"https://github.com/{owner}/{repo}.git", default_ref, None

    return source_arg, default_ref, None


def clone_source(url: str, ref: str | None, dest_dir: str) -> None:
    if ref is None:
        subprocess.run(
            ["git", "clone", "--depth", "1", url, dest_dir],
            check=True,
            capture_output=True,
            text=True,
        )
        return

    subprocess.run(["git", "init", "-q", dest_dir], check=True, capture_output=True, text=True)
    subprocess.run(
        ["git", "-C", dest_dir, "remote", "add", "origin", url],
        check=True,
        capture_output=True,
        text=True,
    )
    shallow = subprocess.run(
        ["git", "-C", dest_dir, "fetch", "--depth", "1", "origin", ref],
        capture_output=True,
        text=True,
    )
    if shallow.returncode == 0:
        subprocess.run(
            ["git", "-C", dest_dir, "checkout", "-q", "FETCH_HEAD"],
            check=True,
            capture_output=True,
            text=True,
        )
        return

    # Fallback for unadvertised commit SHAs or remotes that reject shallow object fetches.
    subprocess.run(
        ["git", "-C", dest_dir, "fetch", "origin"],
        check=True,
        capture_output=True,
        text=True,
    )
    subprocess.run(
        ["git", "-C", dest_dir, "checkout", "-q", ref],
        check=True,
        capture_output=True,
        text=True,
    )


def normalize_newlines(content: str) -> str:
    return content.lstrip("\ufeff").replace("\r\n", "\n").replace("\r", "\n")


def normalize_markdown(content: str) -> str:
    normalized = normalize_newlines(content)
    lines = [line.rstrip(" \t") for line in normalized.split("\n")]
    return "\n".join(lines).rstrip("\n") + "\n"


def parse_frontmatter(content: str) -> tuple[dict[str, object], str]:
    normalized = normalize_newlines(content)
    match = re.match(r"\A---[ \t]*\n(.*?)\n---[ \t]*(?:\n|\Z)", normalized, flags=re.DOTALL)
    if not match:
        return {}, normalized
    try:
        data = yaml.safe_load(match.group(1))
    except Exception:
        return {}, normalized
    if not isinstance(data, dict):
        return {}, normalized
    return data, normalized[match.end() :]


class _FrontmatterDumper(yaml.SafeDumper):
    """Preserve readable literal blocks for multiline strings and double quotes for apostrophes."""


def _represent_frontmatter_str(dumper: yaml.SafeDumper, value: str) -> yaml.ScalarNode:
    if "\n" in value:
        return dumper.represent_scalar("tag:yaml.org,2002:str", value, style="|")
    if "'" in value and '"' not in value:
        return dumper.represent_scalar("tag:yaml.org,2002:str", value, style='"')
    return dumper.represent_scalar("tag:yaml.org,2002:str", value)


_FrontmatterDumper.add_representer(str, _represent_frontmatter_str)


def sanitize_frontmatter(content: str, skill_name: str | None = None) -> str:
    fm_raw, body = parse_frontmatter(content)
    if not fm_raw:
        return normalize_markdown(content)

    clean_dict: dict[str, object] = {}
    resolved_name = skill_name if skill_name is not None else fm_raw.get("name")
    if resolved_name is not None:
        clean_dict["name"] = resolved_name
    if "description" in fm_raw:
        clean_dict["description"] = fm_raw["description"]
    if fm_raw.get("disable-model-invocation") is True:
        clean_dict["disable-model-invocation"] = True

    clean_yaml = yaml.dump(
        clean_dict,
        Dumper=_FrontmatterDumper,
        sort_keys=False,
        width=1000,
        allow_unicode=True,
    ).strip()
    body_lines = [line.rstrip(" \t") for line in body.split("\n")]
    clean_body = "\n".join(body_lines).rstrip("\n")
    if clean_body:
        return f"---\n{clean_yaml}\n---\n{clean_body}\n"
    return f"---\n{clean_yaml}\n---\n"


def extract_native_gap_line(content: str) -> str | None:
    preamble = PREAMBLE_RE.match(content)
    pos = preamble.end() if preamble else 0
    rest = content[pos:]
    first_line = rest.splitlines()[0] if rest else ""
    if NATIVE_GAP_LINE_RE.match(first_line):
        return first_line
    return None


def insert_native_gap_line(content: str, gap_line: str) -> str:
    if extract_native_gap_line(content) is not None:
        return content
    preamble = PREAMBLE_RE.match(content)
    pos = preamble.end() if preamble else 0
    newline = "\r\n" if "\r\n" in content[: pos or len(content)] else "\n"
    return f"{content[:pos]}{gap_line}{newline}{content[pos:]}"


def snapshot_native_gaps(skill_dir: Path) -> dict[Path, str]:
    gaps: dict[Path, str] = {}
    if not skill_dir.is_dir():
        return gaps
    for path in skill_dir.rglob("*"):
        if not path.is_file() or path.is_symlink():
            continue
        try:
            text = path.read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError):
            continue
        gap = extract_native_gap_line(text)
        if gap is not None:
            gaps[path.relative_to(skill_dir)] = gap
    return gaps


def _remove_path(path: Path) -> None:
    if path.is_symlink() or not path.is_dir():
        path.unlink()
    else:
        shutil.rmtree(path)


def _copy_entry(src: Path, dst: Path, source_root: Path) -> None:
    if dst.exists() or dst.is_symlink():
        _remove_path(dst)
    if src.is_symlink():
        resolved = src.resolve()
        if not resolved.exists() or not resolved.is_relative_to(source_root):
            print(f"  [skip] Ignored unsafe or broken symlink: {src.relative_to(source_root)}")
            return
        if resolved.is_dir():
            shutil.copytree(resolved, dst)
        else:
            shutil.copy2(resolved, dst)
    elif src.is_dir():
        dst.mkdir(parents=True, exist_ok=True)
        for child in sorted(src.iterdir()):
            if child.name in SKIP_NAMES:
                continue
            _copy_entry(child, dst / child.name, source_root)
    else:
        shutil.copy2(src, dst)


class _OpenAIYamlDumper(yaml.SafeDumper):
    """Indent sequences and wrap long strings so openai.yaml passes yamllint --strict."""

    def increase_indent(self, flow: bool = False, indentless: bool = False) -> None:
        super().increase_indent(flow, False)


def _represent_openai_str(dumper: yaml.SafeDumper, value: str) -> yaml.ScalarNode:
    if "\n" in value:
        return dumper.represent_scalar("tag:yaml.org,2002:str", value, style="|")
    if len(value) > 85:
        return dumper.represent_scalar("tag:yaml.org,2002:str", value, style=">")
    return dumper.represent_scalar("tag:yaml.org,2002:str", value)


_OpenAIYamlDumper.add_representer(str, _represent_openai_str)


def ensure_openai_metadata(
    skill_path: Path, skill_name: str, description: str, allow_implicit: bool = True
) -> None:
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
        implicit_str = "true" if allow_implicit else "false"
        content = (
            "interface:\n"
            f"  display_name: {json.dumps(display_name, ensure_ascii=False)}\n"
            f"  short_description: {json.dumps(short_desc, ensure_ascii=False)}\n"
            "  default_prompt: >-\n"
            f"    Use ${skill_name} to perform {skill_name} tasks.\n\n"
            "policy:\n"
            f"  allow_implicit_invocation: {implicit_str}\n"
        )
        openai_yaml.write_text(content, encoding="utf-8")
        print(f"  [metadata] Created {openai_yaml.relative_to(REPO_ROOT)}")
        return

    raw = yaml.safe_load(openai_yaml.read_text(encoding="utf-8"))
    if not isinstance(raw, dict):
        return
    changed = False
    iface = raw.get("interface")
    if not isinstance(iface, dict):
        iface = {}
        raw["interface"] = iface
        changed = True
    token = f"${skill_name}"
    prompt = iface.get("default_prompt")
    if not isinstance(prompt, str) or not prompt.strip():
        iface["default_prompt"] = f"Use {token} to perform {skill_name} tasks."
        changed = True
    elif token not in prompt:
        if re.match(r"(?i)^use this skill\b", prompt):
            iface["default_prompt"] = re.sub(r"(?i)^use this skill\b", f"Use {token}", prompt, count=1)
        else:
            iface["default_prompt"] = f"Use {token}: {prompt}"
        changed = True
    policy = raw.get("policy")
    if not isinstance(policy, dict):
        policy = {}
        raw["policy"] = policy
        changed = True
    if policy.get("allow_implicit_invocation") is not allow_implicit:
        policy["allow_implicit_invocation"] = allow_implicit
        changed = True
    if changed:
        dumped = yaml.dump(
            raw,
            Dumper=_OpenAIYamlDumper,
            sort_keys=False,
            width=100,
            allow_unicode=True,
        )
        openai_yaml.write_text(normalize_markdown(dumped), encoding="utf-8")
        print(f"  [metadata] Normalized {openai_yaml.relative_to(REPO_ROOT)}")


def _is_descendant(candidate: Path, ancestors: list[Path]) -> bool:
    return any(candidate != parent and candidate.is_relative_to(parent) for parent in ancestors)


def discover_skills(source_dir: Path, subpath: str | None = None) -> dict[str, Path]:
    resolved_root = source_dir.resolve()
    search_root = resolved_root
    if subpath:
        search_root = (resolved_root / subpath).resolve()
        if not search_root.is_relative_to(resolved_root) or not search_root.is_dir():
            raise FileNotFoundError(f"source subpath not found: {subpath}")

    discovered: dict[str, Path] = {}
    discovered_dirs: list[Path] = []
    skill_files = sorted(
        search_root.rglob("SKILL.md"),
        key=lambda p: (len(p.relative_to(search_root).parts), p.relative_to(search_root).parts),
    )
    for skill_file in skill_files:
        parts = skill_file.relative_to(search_root).parts
        if any(part == ".git" for part in parts):
            continue
        skill_dir = skill_file.parent.resolve()
        if _is_descendant(skill_dir, discovered_dirs):
            continue

        if skill_dir == resolved_root:
            fm, _ = parse_frontmatter(skill_file.read_text(encoding="utf-8"))
            raw_name = str(fm.get("name", "")).strip()
            if not raw_name:
                continue
            skill_name = validate_skill_name(raw_name)
        else:
            skill_name = validate_skill_name(skill_dir.name)

        if skill_name not in discovered:
            discovered[skill_name] = skill_dir
            discovered_dirs.append(skill_dir)
    return discovered


def sync_skill(source_dir: Path, category: str, skill_name: str, dry_run: bool) -> bool:
    validate_skill_name(category)
    validate_skill_name(skill_name)
    source_skill_md = source_dir / "SKILL.md"
    if not source_skill_md.is_file():
        print(f"  [skip] {category}/{skill_name}: missing SKILL.md in upstream")
        return False

    dest_skill_dir = SKILLS_ROOT / category / skill_name
    print(f"\nProcessing skill: {category}/{skill_name}")

    if dry_run:
        print(f"  [dry-run] Would sync {source_dir} -> {dest_skill_dir.relative_to(REPO_ROOT)}")
        return True

    preserved_gaps = snapshot_native_gaps(dest_skill_dir)
    upstream_has_agents = (source_dir / "agents").exists()

    dest_skill_dir.mkdir(parents=True, exist_ok=True)
    source_root = source_dir.resolve()
    excluded_top = SKIP_NAMES | SKILL_EXCLUDE_DIRS.get(skill_name, frozenset())
    upstream_names = {item.name for item in source_dir.iterdir() if item.name not in excluded_top}

    # Prune stale entries removed upstream, while preserving locally-generated agents/ metadata.
    for existing in sorted(dest_skill_dir.iterdir()):
        if existing.name == "agents" and not upstream_has_agents:
            continue
        if existing.name not in upstream_names:
            _remove_path(existing)

    # Sync files cleanly across type swaps (file <-> dir) without copying .git metadata.
    for item in sorted(source_dir.iterdir()):
        if item.name in excluded_top:
            continue
        _copy_entry(item, dest_skill_dir / item.name, source_root)

    # Normalize markdown line endings / trailing whitespace so synced docs stay hook-clean.
    for md_file in dest_skill_dir.rglob("*.md"):
        if md_file.is_file() and not md_file.is_symlink() and md_file.name != "SKILL.md":
            md_file.write_text(
                normalize_markdown(md_file.read_text(encoding="utf-8")), encoding="utf-8"
            )

    # Restore preserved Native gap headers on scripts overwritten by upstream sync.
    for rel_path, gap_line in preserved_gaps.items():
        target = dest_skill_dir / rel_path
        if target.is_file() and not target.is_symlink():
            try:
                updated = insert_native_gap_line(target.read_text(encoding="utf-8"), gap_line)
                target.write_text(updated, encoding="utf-8")
            except (OSError, UnicodeDecodeError):
                pass

    # Sanitize frontmatter and enforce canonical skill name.
    dest_skill_md = dest_skill_dir / "SKILL.md"
    content = dest_skill_md.read_text(encoding="utf-8")
    sanitized = sanitize_frontmatter(content, skill_name=skill_name)
    dest_skill_md.write_text(sanitized, encoding="utf-8")

    fm, _ = parse_frontmatter(sanitized)
    desc = str(fm.get("description", ""))
    allow_implicit = not (fm.get("disable-model-invocation") is True)

    # Ensure OpenAI metadata
    ensure_openai_metadata(dest_skill_dir, skill_name, desc, allow_implicit=allow_implicit)

    print(f"  [synced] Successfully updated scaffold/skills/{category}/{skill_name}")
    return True


def sync_from_source(
    source_arg: str,
    explicit_ref: str | None,
    explicit_category: str | None,
    requested_skills: list[str] | None,
    sync_all: bool,
    dry_run: bool,
) -> tuple[int, int]:
    """Sync from one source. Returns (exit_code, synced_count)."""
    try:
        resolved_source, inferred_ref, subpath = resolve_source(source_arg)
        if explicit_category is not None:
            category: str | None = validate_skill_name(explicit_category)
        else:
            category = resolve_preset_category(source_arg, resolved_source)
    except ValueError as err:
        print(f"Error: {err}", file=sys.stderr)
        return 1, 0

    target_ref = explicit_ref if explicit_ref is not None else inferred_ref
    source_path = Path(resolved_source)

    if source_path.is_dir():
        skills_source = source_path
        cleanup_temp = False
        temp_dir = None
    else:
        temp_dir = tempfile.mkdtemp(prefix="skills-sync.", dir=temporary_root())
        cleanup_temp = True
        ref_label = target_ref or "default branch"
        print(f"Cloning {resolved_source} (ref: {ref_label}) into temporary workspace...")
        try:
            clone_source(resolved_source, target_ref, temp_dir)
        except subprocess.CalledProcessError as err:
            print(f"Error cloning repository: {err.stderr}", file=sys.stderr)
            shutil.rmtree(temp_dir, ignore_errors=True)
            return 1, 0
        skills_source = Path(temp_dir)

    try:
        try:
            available_skills = discover_skills(skills_source, subpath=subpath)
        except (FileNotFoundError, ValueError) as err:
            print(f"Error discovering skills: {err}", file=sys.stderr)
            return 1, 0

        if not available_skills:
            print(f"No valid skills found in {skills_source}")
            return 1, 0

        existing_map = local_skill_categories(category)
        if requested_skills:
            try:
                target_skills = sorted({validate_skill_name(name) for name in requested_skills})
            except ValueError as err:
                print(f"Error: {err}", file=sys.stderr)
                return 1, 0
            missing = [name for name in target_skills if name not in available_skills]
            if missing:
                print(
                    f"Error: requested skill(s) not found in source: {', '.join(missing)}",
                    file=sys.stderr,
                )
                return 1, 0
        elif sync_all:
            target_skills = sorted(available_skills.keys())
        elif subpath and len(available_skills) == 1:
            target_skills = list(available_skills.keys())
            print(f"Syncing skill specified by source path: {target_skills[0]}")
        else:
            target_skills = sorted(set(existing_map).intersection(available_skills.keys()))
            if not target_skills:
                print(
                    "No matching existing local skills found in upstream source.\n"
                    "Use '--skill <name>' to vendor a new skill or '--all' to import everything."
                )
                return 0, 0
            print(
                f"Syncing {len(target_skills)} existing local skill(s) found in upstream source: "
                f"{', '.join(target_skills)}"
            )

        synced_count = 0
        for skill_name in target_skills:
            dest_category = category or existing_map.get(skill_name)
            if not dest_category:
                print(
                    f"Error: --category is required when importing new skill '{skill_name}' "
                    "from a non-preset source.",
                    file=sys.stderr,
                )
                return 1, synced_count
            skill_src = available_skills[skill_name]
            if sync_skill(skill_src, dest_category, skill_name, dry_run):
                synced_count += 1
        return 0, synced_count
    finally:
        if cleanup_temp and temp_dir and os.path.exists(temp_dir):
            shutil.rmtree(temp_dir, ignore_errors=True)


def main() -> int:
    all_presets = sorted({*KNOWN_SOURCES.keys(), *PRESET_ALIASES.keys()})
    parser = argparse.ArgumentParser(
        description="Synchronize skills from an upstream source into keroack/infra."
    )
    parser.add_argument(
        "--source",
        default="flutter",
        help=(
            "Upstream Git repository URL, local path, 'all', or preset name "
            f"({', '.join(all_presets)}; default: flutter)"
        ),
    )
    parser.add_argument(
        "--ref",
        default=None,
        help="Target Git branch, tag, or commit SHA (default: repository default branch)",
    )
    parser.add_argument(
        "--category",
        default=None,
        help="Target category directory under scaffold/skills/ (default: preset name)",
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
        help="Sync all discovered upstream skills (including new ones not in scaffold/skills/)",
    )
    parser.add_argument(
        "--dry-run", action="store_true", help="Inspect changes without writing to disk"
    )

    args = parser.parse_args()

    if args.source == "all":
        if args.ref is not None or args.category is not None or args.all or args.skills:
            print(
                "Error: --source all updates existing local skills across all presets "
                "and cannot be combined with --ref, --category, --all, or --skill.",
                file=sys.stderr,
            )
            return 2
        total_synced = 0
        for preset, _url in canonical_presets():
            print(f"\n=== Preset: {preset} ===")
            code, count = sync_from_source(preset, None, preset, None, False, args.dry_run)
            if code != 0:
                return code
            total_synced += count
        print(f"\nSummary: {total_synced} skill(s) processed across all presets.")
    else:
        code, total_synced = sync_from_source(
            args.source, args.ref, args.category, args.skills, args.all, args.dry_run
        )
        if code != 0:
            return code
        print(f"\nSummary: {total_synced} skill(s) processed.")

    if not args.dry_run and total_synced > 0:
        print("Next steps:")
        print(
            "1. Update provision/internal/contract/repository_contract_agents_test.go"
            " (repoConSkills)."
        )
        print("2. If scaffolded, name it in scaffold/templates/registry.toml's link sets.")
        print("3. Run: go test -count=1 ./provision/internal/contract")

    return 0


if __name__ == "__main__":
    sys.exit(main())
