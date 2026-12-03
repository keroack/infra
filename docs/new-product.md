# New product

From an Infra checkout at the commit to pin, one command starts the product's workspace:

```bash
bash tools/cmd/project/workspace.sh --parent .. --name NAME --mission "What it works toward" \
  --coordinator "coordinator-server --config ../coordinator/.agents/coordinator.toml" \
  python-service:NAME-api flutter-app:NAME-app:web,linux
```

1. Each `STARTER:REPOSITORY[:PLATFORMS]` is created beside the others by the engine's
   `project create --root DIR --starter STARTER`, from a starter in `scaffold/templates/registry.toml`.
   The workspace command resolves the engine once through
   `sh install.sh --checkout CHECKOUT engine-path` and supplies this checkout as `--infra`.
   Dart and Flutter applications name their platforms, or `all`, forwarded as `--platforms`.
   In each repository the verb runs
   `bash setup.sh development`, makes the first commit (`feat: scaffold REPOSITORY`)
   and runs its local CI through act.
2. The workspace and its repositories are registered with the coordinator, which writes them to
   its tracked workspace files: `workspace add NAME --mission TEXT`, then `repo add` for each.
   Without `--coordinator` the verb prints those commands instead.
3. In each repository, write the project's own instructions in `.keroack/agents.md`, then run
   `bash setup.sh refresh`.
4. On the maintainer's go, from the repository:
   `bash third_party/keroack/infra/tools/cmd/project/create-github-repository.sh OWNER/NAME`
   previews the private repository and its disabled `main` ruleset, and `--apply` creates them;
   then push `main`.

The [consumer contract](consumer-contract.md) says what Infra owns in each repository and how it
updates.
