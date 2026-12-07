# syntax=docker/dockerfile:1.28.0@sha256:bb22d9815c728170f72750f4e5b0d672e06176142e1d602c7e66c050100b7e5b
ARG GO_IMAGE=docker.io/library/golang:1.27.3-trixie@sha256:af1bfc2614ebb1dbd31af514b78740fd678850e76498762b425ecee4c5c6ea80

# golangci-lint and jq release assets use the Linux pins in provision/catalog.json.
FROM scratch AS golangci-lint-amd64
ADD --checksum=sha256:9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea \
    https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-amd64.tar.gz \
    /golangci-lint.tar.gz

FROM scratch AS golangci-lint-arm64
ADD --checksum=sha256:b4d8f17068b35ee6060cc2f69a16fb48740d706fbba81661c318649c114a6998 \
    https://github.com/golangci/golangci-lint/releases/download/v2.15.0/golangci-lint-2.15.0-linux-arm64.tar.gz \
    /golangci-lint.tar.gz

FROM golangci-lint-${TARGETARCH} AS golangci-lint

FROM scratch AS jq-amd64
ADD --checksum=sha256:b1c22172dd303f3be49e935aa56aa48a8b7a46e0bc838b4997d3bb451495870f --chmod=0555 \
    https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-linux-amd64 \
    /jq

FROM scratch AS jq-arm64
ADD --checksum=sha256:8b85c817833814ddca00a144c33705546355afccf0cf39b188f3cdb48b852309 --chmod=0555 \
    https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-linux-arm64 \
    /jq

FROM jq-${TARGETARCH} AS jq

# Identical to ci/provision.Dockerfile base and deps so BuildKit shares both layers verbatim.
FROM ${GO_IMAGE} AS base
COPY --link --from=jq /jq /usr/local/bin/jq
RUN --network=none --mount=type=bind,from=golangci-lint,source=/golangci-lint.tar.gz,target=/tmp/golangci-lint.tar.gz <<'GOLANGCI_LINT'
#!/bin/sh
# Native gap: BuildKit ADD unpacks local archives only, not checksum-verified HTTPS tarballs.
set -eu
tar -xzf /tmp/golangci-lint.tar.gz -C /usr/local/bin --strip-components=1 --wildcards '*/golangci-lint'
test -x /usr/local/bin/golangci-lint
GOLANGCI_LINT
ENV GOMODCACHE=/opt/go-mod \
    GOCACHE=/root/.cache/go-build \
    GOLANGCI_LINT_CACHE=/root/.cache/golangci-lint \
    GOTOOLCHAIN=local \
    CGO_ENABLED=0
WORKDIR /src

FROM base AS deps
RUN --mount=type=cache,id=keroack-go-mod,target=/tmp/keroack-go-mod,sharing=locked \
    --mount=type=bind,source=go.mod,target=go.mod \
    --mount=type=bind,source=go.sum,target=go.sum <<'GOMOD'
#!/bin/sh
# Native gap: Materialize locked Go modules into /opt/go-mod for offline CI while keeping keroack-go-mod warm across go.mod changes.
set -eu
mkdir -p /opt/go-mod /tmp/keroack-go-mod
GOFLAGS=-modcacherw GOMODCACHE=/tmp/keroack-go-mod go mod download
cp -a /tmp/keroack-go-mod/. /opt/go-mod/
GOMOD

FROM deps AS ci
ARG TARGETARCH
COPY --link . /src
RUN --network=none \
    --mount=type=cache,id=keroack-go-build-ci-${TARGETARCH},target=/root/.cache/go-build \
    --mount=type=cache,id=keroack-golangci-lint-tools-${TARGETARCH},target=/root/.cache/golangci-lint,sharing=locked <<'CI'
#!/bin/bash
# Native gap: Tool/action syntax checks and Go tool/workflow/scaffold light checks run inside one offline BuildKit CI stage.
set -euo pipefail
export GOPROXY=off GOSUMDB=off
find tools .github/actions -type f -name '*.sh' -print0 | xargs -0 -r -n 1 bash -n
jq -cse 'select(length == 1) | .[0]' .keroack/ci.json | jq -ce -f .github/actions/bake/descriptor.jq > /dev/null
go_packages="$(go list ./tools/...)"
if [[ -n "$go_packages" ]]; then
    git init -q -b main
    git add -A
    git -c user.name=CI -c user.email=ci@example.invalid commit -q --no-verify -m "ci: snapshot"
    go vet ./tools/...
    golangci-lint run --allow-serial-runners --default=none --enable=exhaustive \
        --max-issues-per-linter=0 --max-same-issues=0 ./tools/...
    go test -p 2 -short -skip '^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)' ./tools/...
fi
CI
