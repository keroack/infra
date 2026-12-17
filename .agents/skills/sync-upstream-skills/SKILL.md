---
name: sync-upstream-skills
description: Synchronize external agent skills from upstream repositories into keroack/infra, verify provider projections, and validate repository contracts. Use only when explicitly invoked by the user.
disable-model-invocation: true
---

# Sync Upstream Skills

Synchronize external agent skills from upstream sources (such as `cloudflare/skills`, `flutter/agent-plugins`, `microsoft/skills`, `microsoft/playwright-cli`, `stripe/ai`, or `tailscale/tailscale-skill`) into `keroack/infra`.
This skill is strictly user-invoked (`disable-model-invocation: true`). Never execute it autonomously.

## Workflow

### 1. Preflight and Source Resolution
- Known source presets:
  - `cloudflare`: `https://github.com/cloudflare/skills.git`
  - `flutter`: `https://github.com/flutter/agent-plugins.git` (default)
  - `microsoft`: `https://github.com/microsoft/skills.git`
  - `playwright`: `https://github.com/microsoft/playwright-cli.git` (also aliased as `playwright-cli`)
  - `stripe`: `https://github.com/stripe/ai.git`
  - `tailscale`: `https://github.com/tailscale/tailscale-skill.git`
- Arbitrary Git repository URLs, GitHub tree URLs (such as `https://github.com/microsoft/playwright-cli/tree/main/skills/playwright-cli`), or local directory paths are supported.
- When a GitHub tree URL is provided, the script automatically parses the repository clone URL, branch ref, and targets the specific skill path.
- Verify working tree status before changes. Preserve unrelated unstaged edits.

### 2. Synchronization Execution
Run the sync helper script through locked `uv`:
```bash
uv run --locked python .agents/skills/sync-upstream-skills/scripts/sync_skills.py [OPTIONS]
```

Options:
- `--source <preset_url_or_path>`: Source preset (`cloudflare`, `flutter`, `microsoft`, `playwright`, `playwright-cli`, `stripe`, `tailscale`), git URL, GitHub tree URL, or directory path (default: `flutter`).
- `--ref <git_ref>`: Target git branch, tag, or commit SHA (default: `main`).
- `--skill <name>`: Sync one specific skill by name (repeatable).
- `--all`: Sync all discovered upstream skills, including new skills not yet in the repository.
- `--dry-run`: Inspect upstream additions and diffs without mutating local files.

When `--skill` and `--all` are omitted, the script safely defaults to only updating skills that already exist locally in `.agents/skills/`.

The script automatically discovers skills anywhere in the upstream repository, sanitizes frontmatters to conform to the strict repository contract schema (`name`, `description`, optional `disable-model-invocation`), generates `.claude/skills/` relative symlinks, and creates `agents/openai.yaml` metadata.

### 3. Contract Registration and Projection
For each new or updated skill:
- Canonical body resides in `.agents/skills/<name>/`.
- Ensure `SKILL.md` frontmatter contains valid `name` and `description`.
- Verify the sync helper created `.claude/skills/<name>` as a relative Git
  symlink to `../../.agents/skills/<name>`.
- Ensure `.agents/skills/<name>/agents/openai.yaml` exists with matching interface and policy definitions.
- Register `<name>: true` (or `false` if human-only) in `repoConSkills` within `provision/internal/contract/repository_contract_agents_test.go`.
- Name the skill in the link sets of `scaffold/templates/registry.toml` whose projects link it.

### 4. Validation
Run repository contract tests to ensure zero broken symlinks or schema regressions:
```bash
go test -count=1 ./provision/internal/contract
```
Report the exact synced, updated, and skipped skills to the user with evidence.
