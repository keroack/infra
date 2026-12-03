# syntax=docker/dockerfile:1.28.0@sha256:bb22d9815c728170f72750f4e5b0d672e06176142e1d602c7e66c050100b7e5b
FROM ghcr.io/catthehacker/ubuntu:act-24.04@sha256:dff4ec57d90046a7283aafc314298380be82bfeccb9ad0f1b36c4ebe74aabe78 AS system-amd64
ADD --checksum=sha256:e25d5cd675092bb5d1d03632fdc46cdf3fede7b514dc5f023a105e00d3ce5ad4 --chmod=755 https://github.com/docker/buildx/releases/download/v0.38.1/buildx-v0.38.1.linux-amd64 /usr/local/lib/docker/cli-plugins/docker-buildx
FROM ghcr.io/catthehacker/ubuntu:act-24.04@sha256:627c758ee483d3b3fda657ecb779bbee4b52c4f82ae140a2f1365686ac9aac79 AS system-arm64
ADD --checksum=sha256:3b83b3731916ba433feccaaa689fe5bcdc81c641d92c8e6c2ea865dfa141c97a --chmod=755 https://github.com/docker/buildx/releases/download/v0.38.1/buildx-v0.38.1.linux-arm64 /usr/local/lib/docker/cli-plugins/docker-buildx
FROM system-${TARGETARCH} AS system
RUN --mount=type=bind,source=tools/cmd/images/job/install.sh,target=/tmp/keroack-prerequisites.sh \
    bash /tmp/keroack-prerequisites.sh

FROM system AS job
ENV HOME=/var/tmp/keroack-job-image/home \
    XDG_DATA_HOME=/var/tmp/keroack-job-image/data \
    XDG_STATE_HOME=/var/tmp/keroack-job-image/state \
    KEROACK_CACHE_ROOT=/var/tmp/keroack-job-image/cache
ENV XDG_CACHE_HOME=${KEROACK_CACHE_ROOT} \
    KEROACK_JOB_IMAGE_CATALOG=489073158ffbd3f04f815cf82d4ff26b62fe0212b71e05f122088887d19a5e68 \
    KEROACK_JOB_IMAGE_HOOK_LOCK_SHA256=a7b904086f9ffa9bd3353c47afbcd68dcf95e28fbe8c8a736efa9fe9bf29c8b0 \
    KEROACK_JOB_IMAGE_HOOK_HOME=${KEROACK_CACHE_ROOT}/pre-commit
ENV PRE_COMMIT_HOME=${KEROACK_JOB_IMAGE_HOOK_HOME}

USER root
RUN install -d -o 1002 -g 1002 "$HOME" "$XDG_DATA_HOME" "$XDG_STATE_HOME" "$KEROACK_CACHE_ROOT" "$PRE_COMMIT_HOME"
COPY --chown=1002:1002 tools/cmd/images/job/warming/ /var/tmp/keroack-job-image/warming/
USER 1002:1002

RUN --mount=type=bind,source=.,target=/mnt/keroack-infra <<'WARM'
#!/bin/bash
# Native gap: Warming requires the native provisioner and locked pre-commit in their final paths.
set -euo pipefail
cd /var/tmp/keroack-job-image/warming
sha256sum --check --strict <<'INPUTS'
93ba2022e65a72e05cc2d3b285b346869c0135b5c1f90666bd9e6f0656db68ab  .pre-commit-config.yaml
724bd00df79f4465e5764830f90988f977171818f22e5918bb9470dca6e3ffa5  pyproject.toml
a7b904086f9ffa9bd3353c47afbcd68dcf95e28fbe8c8a736efa9fe9bf29c8b0  uv.lock
7434993e2e9cda99fac0ab8d2cc3d1ef18084b6075ecd560520314749a5ca64a  inputs.json
489073158ffbd3f04f815cf82d4ff26b62fe0212b71e05f122088887d19a5e68  /mnt/keroack-infra/provision/catalog.json
INPUTS
git init -q

publication="$(mktemp -d "$KEROACK_CACHE_ROOT/publication.XXXXXX")"
trap 'rm -rf -- "$publication"' EXIT
: > "$publication/env"
: > "$publication/path"
GITHUB_ACTIONS=true GITHUB_ENV="$publication/env" GITHUB_PATH="$publication/path" \
  bash /mnt/keroack-infra/provision/packages.sh install --package-execution ci --elevation never --capability bash --capability git --capability go --capability golangci-lint --capability jq --capability kubectl --capability node --capability pwsh --capability python --capability uv --capability yq
bash /mnt/keroack-infra/provision/packages.sh engine-info > "$XDG_STATE_HOME/provision-engine.info"

while IFS= read -r directory; do
  export PATH="$directory:$PATH"
done < "$publication/path"
unset UV_PYTHON UV_PYTHON_INSTALL_DIR
while IFS='=' read -r name value; do
  case "$name" in
    UV_PYTHON|UV_PYTHON_INSTALL_DIR) export "$name=$value" ;;
  esac
done < "$publication/env"
: "${UV_PYTHON:?}" "${UV_PYTHON_INSTALL_DIR:?}"
export UV_PROJECT_ENVIRONMENT="$PWD/.venv"
uv sync --locked
uv run --locked pre-commit install-hooks
WARM
