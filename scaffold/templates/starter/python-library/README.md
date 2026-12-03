<!-- prettier-ignore -->
# __PROJECT_NAME__

This is a buildable Keroack Python library using a `src/` layout and Hatchling. It is
source-visible proprietary software, not open source. See `LICENSE` for the terms.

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

Build the library package with `uv build`.

The source archive includes this package under `src/`, its tests, README and
required build metadata. Extend its explicit Hatchling selection when adding
other build inputs; repository tooling and submodules are not package content.

`version.txt` is the project's only version: Hatchling builds the wheel's
`MAJOR.MINOR.PATCH+<oid>[.dirty]` from it through `version.py`. Consumers should pin this
repository as a full-OID submodule and declare an explicit, non-editable uv path dependency.

## Tests and local records

When tests exist, `uv run --locked pytest` runs the light ones. Mark a test's other mode: `contract`
(it reads committed fixtures), `heavy` (files, subprocesses, local containers), `e2e` (the whole
system), `billable` (paid or quota-consuming) or `quarantine` (unreliable, until it is fixed);
`-m heavy` runs the heavy ones, and the lanes run each mode's at its triggers (the pinned Infra's
README, Test modes). Billable ones run only with `KEROACK_BILLABLE_TESTS=1`, which requires explicit
user authorization, or within the budget a release run gives them, and fail before their
setup without either; each names the most one run of it may spend,
`@pytest.mark.billable(usd=0.05)`. A billable test marked `cassette` also runs in the contract lane,
replaying the responses a billable run recorded into `cassettes/` beside its module; it needs vcrpy
in the `dev` group.

The `dev` group locks Ruff at the version its pre-commit hooks run. When those
check-only hooks fail, `uv run --locked ruff check --fix` and
`uv run --locked ruff format` apply the fixes they report.

`.agents/PLANS.md` and `.agents/TASKS.md` are ignored local execution records.
Commits and pushes preserve them. See `AGENTS.md` for the shared testing and
record-ownership policy.
