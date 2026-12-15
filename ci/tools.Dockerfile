# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
ARG GO_IMAGE=docker.io/library/golang:1.27.5-trixie@sha256:0927a69e8e51ee2a7c8a9eebd81faf0dc9b363f3192a7e84f8c9b41635565f3c

# golangci-lint and jq release assets use the Linux pins in provision/catalog.json.
FROM scratch AS golangci-lint-amd64
ADD --checksum=sha256:9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758 \
    https://github.com/golangci/golangci-lint/releases/download/v2.16.0/golangci-lint-2.16.0-linux-amd64.tar.gz \
    /golangci-lint.tar.gz

FROM scratch AS golangci-lint-arm64
ADD --checksum=sha256:528fd13315d32c624407cbd1f8e0193cbb469c3911ff5c998fbc5a40091e1066 \
    https://github.com/golangci/golangci-lint/releases/download/v2.16.0/golangci-lint-2.16.0-linux-arm64.tar.gz \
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
