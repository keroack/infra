#!/bin/bash
# Native gap: Public setup tasks need this checkout's root passed to Infra's shared dispatcher.
# Infra's own setup: the shared project setup, which knows Infra's checkout as its own, run on
# this root. `bash setup.sh help` lists the tasks.

set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)"
readonly ROOT

(($#)) || set -- help
exec bash -- "$ROOT/tools/cmd/project/setup.sh" "$ROOT" "$@"
