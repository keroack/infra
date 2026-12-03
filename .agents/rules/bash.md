---
description: Apply Bash conventions to changed shell scripts.
trigger: glob
globs: "**/*.sh"
paths:
  - "**/*.sh"
---

# Bash conventions

Apply to changed shell only. Do not restyle unrelated scripts.

- Declare functions as `function name() { ... }`. Use `local` inside functions.
- Assign command substitutions before `readonly` so status is not masked.
  Declare mutable globals once near the top.
- Use `main "$@"` and `case` only for multi-action CLIs, not sourced
  libraries, helpers, or action scripts.
- Represent lists with arrays. Never encode a command or list in a scalar
  or use `eval`.
- Install traps immediately after allocating temps. Clean only created
  paths; preserve original exit status; disarm after successful handoff.
