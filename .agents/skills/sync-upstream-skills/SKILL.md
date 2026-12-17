---
name: sync-upstream-skills
description: Synchronize external agent skills from upstream repositories into keroack/infra, verify provider projections, and validate repository contracts. Use only when explicitly invoked by the user.
disable-model-invocation: true
---

# Sync Upstream Skills

Synchronize external agent skills from upstream sources (such as `android/skills`, `bufbuild/claude-plugins`, `ChromeDevTools/chrome-devtools-mcp`, `cloudflare/skills`, `docker/skills`, `flutter/agent-plugins`, `GoogleChrome/modern-web-guidance`, `hashicorp/agent-skills`, `microsoft/skills`, `microsoft/playwright-cli`, `stripe/ai`, or `tailscale/tailscale-skill`) into `keroack/infra`.
This skill is strictly user-invoked (`disable-model-invocation: true`). Never execute it autonomously.

## Workflow

### 1. Preflight and Source Resolution
- Known source presets:
  - `android`: `https://github.com/android/skills.git`
  - `buf`: `https://github.com/bufbuild/claude-plugins.git`
  - `chrome-devtools`: `https://github.com/ChromeDevTools/chrome-devtools-mcp.git`
  - `cloudflare`: `https://github.com/cloudflare/skills.git`
  - `docker`: `https://github.com/docker/skills.git`
  - `flutter`: `https://github.com/flutter/agent-plugins.git` (default)
  - `microsoft`: `https://github.com/microsoft/skills.git`
  - `modern-web`: `https://github.com/GoogleChrome/modern-web-guidance.git`
  - `playwright`: `https://github.com/microsoft/playwright-cli.git` (also aliased as `playwright-cli`)
  - `stripe`: `https://github.com/stripe/ai.git`
  - `tailscale`: `https://github.com/tailscale/tailscale-skill.git`
  - `terraform`: `https://github.com/hashicorp/agent-skills.git`
  - `all`: refresh all existing local skills across every known preset
- Arbitrary Git repository URLs, GitHub tree URLs (such as `https://github.com/microsoft/playwright-cli/tree/main/skills/playwright-cli`), or local directory paths are supported.
- When a GitHub tree URL is provided, the script automatically parses the repository clone URL, branch ref, and targets the specific skill path.
- Verify working tree status before changes. Preserve unrelated unstaged edits.

### 2. Synchronization Execution
Run the sync helper script through locked `uv`:
```bash
uv run --locked python .agents/skills/sync-upstream-skills/scripts/sync_skills.py [OPTIONS]
```

Options:
- `--source <preset_url_or_path>`: Source preset (`all`, `android`, `buf`, `chrome-devtools`, `cloudflare`, `docker`, `flutter`, `microsoft`, `modern-web`, `playwright`, `playwright-cli`, `stripe`, `tailscale`, `terraform`), git URL, GitHub tree URL, or directory path (default: `flutter`).
- `--ref <git_ref>`: Target git branch, tag, or commit SHA (default: upstream default branch).
- `--category <name>`: Target category folder under `scaffold/skills/<category>/` (defaults to the canonical preset name; required when importing a new skill from a non-preset source).
- `--skill <name>`: Sync one specific skill by name (repeatable).
- `--all`: Sync all discovered upstream skills, including new skills not yet in the repository.
- `--dry-run`: Inspect upstream additions and diffs without mutating local files.

When `--skill` and `--all` are omitted, the script safely defaults to only updating skills that already exist locally in `scaffold/skills/<preset>/`.

The script automatically discovers skills anywhere in the upstream repository, sanitizes frontmatters to conform to the strict repository contract schema (`name`, `description`, optional `disable-model-invocation`), and creates `agents/openai.yaml` metadata.

### 3. Contract Registration and Projection
For each new or updated skill:
- Canonical body resides in `scaffold/skills/<category>/<name>/` (grouped by upstream preset, with Keroack-authored skills under `scaffold/skills/keroack/`; Infra itself only loads `sync-upstream-skills` plus symlinks to Infra workflow skills under `.agents/skills/` and `.claude/skills/`, and consumers receive skills via `setup.sh refresh`).
- Ensure `SKILL.md` frontmatter contains valid `name` and `description`.
- Ensure `scaffold/skills/<category>/<name>/agents/openai.yaml` exists with matching interface and policy definitions.
- Register `<name>: true` (or `false` if human-only) in `repoConSkills` within `provision/internal/contract/repository_contract_agents_test.go`.
- Name the skill in the link sets of `scaffold/templates/registry.toml` whose projects link it.

### 4. Validation
Run repository contract tests to ensure zero broken symlinks or schema regressions:
```bash
go test -count=1 ./provision/internal/contract
```
Report the exact synced, updated, and skipped skills to the user with evidence.
