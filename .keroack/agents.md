Dart 3.13 and Flutter 3.47 validate the application templates. Hosted Service pipeline
CI runs the pinned native image checks.

## Repository map

`keroack/infra` is the proprietary tooling and template baseline Keroack repositories pin at
`third_party/keroack/infra`; public visibility grants no open-source rights. Read the linked
topic before changing its surface: it owns the detailed contract.

- `ci/`: `ci/Dockerfile` runs Infra's own BuildKit Bake CI checks declared in `.keroack/ci.json`
  and `docker-bake.json`.
- `scaffold/`: `scaffold/templates/` holds static project content and the registry, which
  the engine's `project create` and `project refresh` render, and `scaffold/agents/` the
  instructions every AGENTS.md renders. Read `README.md` → Scaffold a project.
- `provision/`: the engine, its committed builds, and `provision/catalog.json`, which owns
  provisioning identities. Read `docs/provisioning.md` and `docs/naming-register.md` before
  changing them.
- `tools/`: `tools/cmd/images/build.sh` is the image batch interface and `.github/actions/images`
  its public adapter (`docs/container-builds.md`).
- `docs/`: the contracts. Read `docs/service-promotion.md`, `docs/cluster-architecture.md`, and
  `docs/branch-protection.md` before those surfaces; never add secrets or cluster bootstraps to
  templates.
- `tests/`: `tests/{contract,lifecycle,provision,scaffold,workflows}/` own the
  domain suites.
- `tofu/`: `tofu/modules/<module>/` holds the OpenTofu modules consumers call through the pin,
  each with its interface's descriptions and its `tests/`, which
  `TF_DATA_DIR=$PWD/.cache/tofu/<module> tofu -chdir=tofu/modules/<module> init -backend=false`
  then `tofu test` run against mock providers (`docs/cluster-architecture.md`).

`.agents/` owns neutral rules and skills; provider directories are thin discovery adapters with
provider-compatible projections. Read `README.md` → Agent configuration before adapter changes.
