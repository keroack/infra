Dart 3.14 and Flutter 3.50 validate the application templates.

## Repository map

`keroack/infra` is the proprietary tooling and template baseline Keroack repositories pin at
`third_party/keroack/infra`; public visibility grants no open-source rights. Read the linked
topic before changing its surface: it owns the detailed contract.

- `ci/`: `ci/*.Dockerfile` runs Infra's path-scoped BuildKit Bake CI checks declared in
  `.keroack/ci.json` and `docker-bake.json`.
- `internal/`: `internal/infratest/` holds the shared Go test harness imported by test suites
  under `provision/` and `tools/`.
- `scaffold/`: `scaffold/templates/` holds static project content and the registry, which
  the engine's `project create` and `project refresh` render, `scaffold/skills/` the
  consumer-scaffolded agent skills, and `scaffold/agents/` the instructions every
  AGENTS.md renders. Read `README.md` → Scaffold a project.
- `provision/`: the engine and `provision/catalog.json`, which owns provisioning identities.
  Read `docs/provisioning.md` and `docs/naming-register.md` before changing them.
- `tools/`: `tools/cmd/images/build.sh` is the image batch interface and `.github/actions/images`
  its public adapter (`docs/container-builds.md`); `tools/pytest/` owns the pytest test-mode
  plugin and its self-contained Python test suite.
- `docs/`: the contracts. Read `docs/service-promotion.md`, `docs/cluster-architecture.md`, and
  `docs/branch-protection.md` before those surfaces; never add secrets or cluster bootstraps to
  templates.

`.agents/` owns neutral rules and skills; provider directories are thin discovery adapters with
provider-compatible projections. Read `README.md` → Agent configuration before adapter changes.
