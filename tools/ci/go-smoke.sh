#!/bin/bash
# Native gap: go version does not prove the provisioned toolchain can build and test outside this checkout.
# The provisioned Go builds and tests a standard-library module outside the repository, with
# the ambient Go configuration cleared, as a consumer's first build would.

set -euo pipefail

go_module="$RUNNER_TEMP/go-smoke-module"
go_environment=(
  env -u GOROOT -u GOOS -u GOARCH -u GOFLAGS
  GOTOOLCHAIN=local GOENV=off GOWORK=off
)
if [[ "$RUNNER_OS" == "Windows" ]]; then
  go_module="$(cygpath -am -- "$go_module")"
fi
mkdir -p -- "$go_module"
printf '%s\n' \
  'package smoke' \
  '' \
  'import "strings"' \
  '' \
  'func Upper(value string) string {' \
  '  return strings.ToUpper(value)' \
  '}' > "$go_module/smoke.go"
printf '%s\n' \
  'package smoke' \
  '' \
  'import "testing"' \
  '' \
  'func TestStandardLibrary(t *testing.T) {' \
  '  if Upper("go") != "GO" {' \
  '    t.Fatal("unexpected strings result")' \
  '  }' \
  '}' > "$go_module/smoke_test.go"
cd "$go_module"
"${go_environment[@]}" go mod init example.com/keroack/go-smoke
"${go_environment[@]}" go build ./...
"${go_environment[@]}" go test ./...
