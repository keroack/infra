# Tools

Inner-source CLIs for Keroack repositories. Consumers invoke regular files under
`third_party/keroack/infra/tools/…`. Do not symlink these paths.

| Directory   | Audience                                                   |
| ----------- | ---------------------------------------------------------- |
| `cmd/`      | Golden-path entrypoints (`project`, `images`, `lifecycle`) |
| `internal/` | Implementation. Not a consumer API.                        |
| `ci/`       | Hosted CI helpers (caches, changed-scope detection)        |

The root `install.sh` trampoline builds the provision engine on first use. On
Windows the generated `setup.ps1` bootstrap only installs or discovers full Git
for Windows and hands every task to the adjacent `setup.sh` in its Bash, which
reaches the same engine through `provision/packages.sh`.
