## Repository map

- `src/__PACKAGE_NAME__/`: the library, importable code only, its public API typed; packaging
  metadata lives in `pyproject.toml`.
- `tests/`: the tests; a bare `pytest` runs the light ones.
- `third_party/`: pinned submodules, Infra at `third_party/keroack/infra`.
