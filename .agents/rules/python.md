---
description: Apply Python conventions to changed Python code.
trigger: glob
globs: "**/*.py"
paths:
  - "**/*.py"
---

# Python conventions

Apply to changed Python. Do not restyle unrelated modules.

- Do not add `from __future__ import annotations` to new 3.14-only modules
  unless a verified runtime contract requires stringized annotations. Do not
  remove an existing import mechanically; it keeps stringized semantics.
- `__annotations__`, `annotationlib` formats, `ForwardRef`, and
  `typing.get_type_hints()` may execute code. Introspect only trusted data.
- Python 3.14 accepts multiple exception types without parentheses when the
  clause has no `as` target (`except OSError, ValueError:`, PEP 758); `as`
  still requires them. Do not report the unparenthesized form as a syntax error
  or rewrite it as a fix.
