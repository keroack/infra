#!/bin/bash
# Native gap: Provision commands need a checkout-aware bootstrap before the engine binary is available.

set -euo pipefail

ROOT="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)"
readonly ROOT

exec sh "$ROOT/install.sh" --checkout "$ROOT" "$@"
