# syntax=docker/dockerfile:1.28.0@sha256:bb22d9815c728170f72750f4e5b0d672e06176142e1d602c7e66c050100b7e5b
ARG PYTHON_IMAGE=docker.io/library/python:3.14.9-slim-trixie@sha256:35caba83af2fe6da9a5d922f9b0156f21d1246a48278c58a08bd253303ba42e8
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.5@sha256:32a7bb39b496babbd997b0a39a4d66c126bdaf5661b302bf6f06abda8deca6ff

FROM ${UV_IMAGE} AS uv

FROM ${PYTHON_IMAGE} AS tools-amd64
ADD --checksum=sha256:65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40 \
    https://go.dev/dl/go1.27.3.linux-amd64.tar.gz \
    /opt/keroack-downloads/go-linux-x64-65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40
ADD --checksum=sha256:b1c22172dd303f3be49e935aa56aa48a8b7a46e0bc838b4997d3bb451495870f --chmod=755 \
    https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-linux-amd64 /usr/local/bin/jq
RUN tar -C /usr/local -xzf \
    /opt/keroack-downloads/go-linux-x64-65efbc80fdc1fa2cd2631cad5b481777a68e8725f34e89f50fc6ac714e379b40

FROM ${PYTHON_IMAGE} AS tools-arm64
ADD --checksum=sha256:a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49 \
    https://go.dev/dl/go1.27.3.linux-arm64.tar.gz \
    /opt/keroack-downloads/go-linux-arm64-a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49
ADD --checksum=sha256:8b85c817833814ddca00a144c33705546355afccf0cf39b188f3cdb48b852309 --chmod=755 \
    https://github.com/jqlang/jq/releases/download/jq-1.8.2/jq-linux-arm64 /usr/local/bin/jq
RUN tar -C /usr/local -xzf \
    /opt/keroack-downloads/go-linux-arm64-a06e99309dbcbdca1a8ccd2282c3ee146e55930886e26b4f1193269587165f49

FROM tools-${TARGETARCH} AS tools

FROM ${PYTHON_IMAGE} AS base
ARG TARGETARCH
RUN --mount=type=cache,id=keroack-apt-infra-${TARGETARCH},target=/var/cache/apt,sharing=locked \
    --mount=type=cache,id=keroack-apt-lists-infra-${TARGETARCH},target=/var/lib/apt/lists,sharing=locked \
    rm -f /etc/apt/apt.conf.d/docker-clean \
    && apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates git
COPY --link --from=uv /uv /usr/local/bin/uv
COPY --link --from=tools /usr/local/go /usr/local/go
COPY --link --from=tools /usr/local/bin/jq /usr/local/bin/jq
COPY --link --from=tools /opt/keroack-downloads /opt/keroack-downloads
ENV PATH=/usr/local/go/bin:/opt/venv/bin:$PATH \
    UV_LINK_MODE=copy \
    UV_NO_INSTALLER_METADATA=1 \
    UV_PYTHON_DOWNLOADS=never \
    UV_PYTHON=/usr/local/bin/python3 \
    UV_PROJECT_ENVIRONMENT=/opt/venv \
    GOMODCACHE=/opt/go-mod \
    GOCACHE=/root/.cache/go-build \
    KEROACK_DOWNLOAD_CACHE=/opt/keroack-downloads \
    KEROACK_ENGINE_CACHE=/opt/keroack-engine \
    CGO_ENABLED=0
WORKDIR /src

FROM base AS deps
RUN --mount=type=cache,id=keroack-uv,target=/root/.cache/uv \
    --mount=type=bind,source=pyproject.toml,target=pyproject.toml \
    --mount=type=bind,source=uv.lock,target=uv.lock \
    uv sync --locked --no-install-project
RUN --mount=type=bind,source=go.mod,target=go.mod \
    --mount=type=bind,source=go.sum,target=go.sum \
    go mod download

FROM deps AS ci
ARG TARGETARCH
COPY . /src
RUN --network=none \
    --mount=type=cache,id=keroack-go-build-ci-${TARGETARCH},target=/root/.cache/go-build \
    git init -q -b main \
    && git add -A \
    && git -c user.name=CI -c user.email=ci@example.invalid commit -q --no-verify -m "ci: snapshot" \
    && go vet ./provision/... \
    && go test -p 2 -short -skip '^Test(Contract|Heavy|Host|E2E|Billable|Quarantine)' ./provision/... \
    && uv run --offline --no-sync ruff check . \
    && uv run --offline --no-sync mypy \
    && uv run --offline --no-sync pytest -n 1 -p no:cacheprovider -q
