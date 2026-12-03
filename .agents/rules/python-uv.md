---
description: Apply uv conventions to pyproject.toml and uv.lock.
trigger: glob
globs: "**/pyproject.toml, **/uv.lock"
paths:
  - "**/pyproject.toml"
  - "**/uv.lock"
---

# uv conventions

Apply to `pyproject.toml` and `uv.lock`.

- Run selected commands through `uv run --locked` from the project root. A
  PATH console script can run another checkout's env against this source.
- Treat `pyproject.toml` as source; `uv.lock` is generated. Do not hand-edit.
- `--no-sync` on an unbuilt checkout creates an empty env and lets tools fall
  through PATH. Build once first. Do not pass `--active`; it uses inherited
  `VIRTUAL_ENV`.
