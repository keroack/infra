<!-- prettier-ignore -->
# __PROJECT_NAME__

This is a Keroack Go module: its commands live under `cmd/`, its packages under
`internal/`, and each package's tests beside it in `_test.go` files. It is
source-visible proprietary software, not open source. See `LICENSE` for the
governing terms.

## Development

Install Git and Bash 5+ first; on Windows install full Git for Windows, with
real symlink support (Developer Mode or an elevated account, `core.symlinks=true`)
enabled before checkout. Initialize the immutable Infra checkout, then provision
and initialize the locked development environment:

```bash
git submodule update --init --recursive
bash setup.sh development --elevation ask
```

The catalog declares supported native hosts and capability gaps. Choose
`--elevation never` to reject required host escalation.
Setup uses one managed version per user: another consumer's Infra pin can
upgrade or downgrade that shared toolchain.

`third_party/keroack/infra/provision/packages.sh plan|verify --capability NAME`
shows what installing a tool would do, or checks it without installing;
`setup.sh install` provisions the plan's capabilities, or an explicit selection.
On Windows every task, first use and `development` included, runs through
`setup.ps1`: the bootstrap discovers full Git for Windows, installs it for this
user through WinGet when it is missing, or stops with the manual
<https://gitforwindows.org> prerequisite when WinGet is absent, then hands the
task to the adjacent `setup.sh` in that Git's Bash. These commands require the
exact unpatched Infra pin and never synchronize submodules implicitly. Help
works offline.
See [provisioning](third_party/keroack/infra/docs/provisioning.md) for platform,
root, privilege, and recovery contracts.

Open a new shell after the first install so its interactive direnv hook is active.
When provisioning creates the first direnv configuration, it intentionally trusts
every absolute POSIX path; an existing configuration remains authoritative. The
tracked `.envrc` watches `version.txt` and `.venv/pyvenv.cfg`, exports the exact
leading-`v` `PROJECT_VERSION`, and activates this checkout's `.venv` when present.
A missing or invalid version clears the export with a diagnostic while venv
activation continues. Noninteractive commands must use explicit `uv run` or
tool invocations.

`version.txt` is the project's only version: the root package embeds it, and a
`go build` binary's `--version` reports `MAJOR.MINOR.PATCH+<oid>[.dirty]` from Go's build
information. The tools pre-commit runs are installed from the tracked `uv.lock` file.

## Tests and local records

`act` runs the plan's lanes as CI does, and
`KEROACK_LANE=ID git act workflow_dispatch -W .github/workflows/quality.yaml`
runs one lane. The hooks include gofmt. The Go lane runs `go vet ./...` and runs its light tests
with `go test -count=1 -short -skip '^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)' ./...`.
`bash third_party/keroack/infra/provision/packages.sh project test --root . -- FILE...`
runs the given `_test.go` files' packages, failing fast.

`.agents/PLANS.md` and `.agents/TASKS.md` are ignored local execution records.
Commits and pushes preserve them. See `AGENTS.md` for the shared testing and
record-ownership policy.
