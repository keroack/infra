#!/bin/bash
# Native gap: Docker, nerdctl and a remote BuildKit daemon expose different client, Buildx and daemon-state interfaces to the pipeline.

set -euo pipefail

IMAGE_CONTAINER_CLIENT="${IMAGE_CONTAINER_CLIENT:-docker}"
IMAGE_CONTAINERD_ADDRESS="${IMAGE_CONTAINERD_ADDRESS:-}"
IMAGE_CONTAINERD_NAMESPACE="${IMAGE_CONTAINERD_NAMESPACE:-}"
IMAGE_NERDCTL_SNAPSHOTTER="${IMAGE_NERDCTL_SNAPSHOTTER:-overlayfs}"
IMAGE_BUILDER_STATE_ROOT="${IMAGE_BUILDER_STATE_ROOT:-}"
IMAGE_BUILDX_BINARY="${IMAGE_BUILDX_BINARY:-buildx}"
IMAGE_BUILDKIT_HOST="${IMAGE_BUILDKIT_HOST:-}"

function image_backend_die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

function image_backend_path() {
  local path="$1" resolved
  [[ "$path" == /* && "$path" != *[[:cntrl:]]* && "$path" != *[?#%]* ]] ||
    image_backend_die "Backend paths must be absolute local paths without control or URI characters."
  resolved="$(realpath -m -- "$path")" || image_backend_die "Cannot resolve backend path."
  [[ "$resolved" == "$path" && "$(realpath -ms -- "$path")" == "$resolved" ]] ||
    image_backend_die "Backend paths must be canonical and must not traverse symlinks."
}

function image_backend_validate() {
  local scope="${1:-client}"
  [[ "$IMAGE_CONTAINER_CLIENT" =~ ^(docker|nerdctl|remote)$ ]] ||
    image_backend_die "--container-client must be docker, nerdctl or remote."
  case "$IMAGE_CONTAINER_CLIENT" in
    docker) ;;
    remote)
      [[ "$IMAGE_BUILDX_BINARY" != -* && "$IMAGE_BUILDX_BINARY" != *[[:cntrl:]]* && -n "$IMAGE_BUILDX_BINARY" ]] ||
        image_backend_die "Invalid standalone Buildx executable."
      [[ "$scope" == client ]] || command -v "$IMAGE_BUILDX_BINARY" > /dev/null ||
        image_backend_die "Standalone Buildx executable is required."
      ;;
    nerdctl)
      [[ "$IMAGE_BUILDX_BINARY" != -* && "$IMAGE_BUILDX_BINARY" != *[[:cntrl:]]* && -n "$IMAGE_BUILDX_BINARY" ]] ||
        image_backend_die "Invalid standalone Buildx executable."
      image_backend_path "$IMAGE_BUILDER_STATE_ROOT"
      image_backend_path "$IMAGE_BUILDER_STATE_ROOT/nerdctl"
      [[ -d "$IMAGE_BUILDER_STATE_ROOT" && -O "$IMAGE_BUILDER_STATE_ROOT" && -w "$IMAGE_BUILDER_STATE_ROOT" ]] ||
        image_backend_die "--builder-state-root must be an existing writable directory owned by the caller."
      [[ "$(stat -c '%a' -- "$IMAGE_BUILDER_STATE_ROOT")" =~ ^[0-7]*00$ ]] ||
        image_backend_die "--builder-state-root must deny group and other access."
      if [[ -e "$IMAGE_BUILDER_STATE_ROOT/nerdctl" ]]; then
        [[ -d "$IMAGE_BUILDER_STATE_ROOT/nerdctl" && -O "$IMAGE_BUILDER_STATE_ROOT/nerdctl" ]] ||
          image_backend_die "The nerdctl metadata directory must be owned by the caller."
      fi
      if [[ "$scope" != client ]]; then
        command -v "$IMAGE_BUILDX_BINARY" > /dev/null || image_backend_die "Standalone Buildx executable is required."
      fi
      if [[ "$scope" != frontend ]]; then
        image_backend_path "$IMAGE_CONTAINERD_ADDRESS"
        [[ "$IMAGE_CONTAINERD_NAMESPACE" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] ||
          image_backend_die "--containerd-namespace must be explicit and contain only letters, digits, dot, dash or underscore."
        [[ "$IMAGE_NERDCTL_SNAPSHOTTER" =~ ^[A-Za-z0-9][A-Za-z0-9_.-]*$ ]] ||
          image_backend_die "Invalid nerdctl snapshotter."
      fi
      ;;
  esac
  export IMAGE_CONTAINER_CLIENT IMAGE_CONTAINERD_ADDRESS IMAGE_CONTAINERD_NAMESPACE
  export IMAGE_NERDCTL_SNAPSHOTTER IMAGE_BUILDER_STATE_ROOT IMAGE_BUILDX_BINARY IMAGE_BUILDKIT_HOST
}

function image_backend_temp() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker | remote) infra_mktemp -d image-build ;;
    nerdctl) mktemp -d "$IMAGE_BUILDER_STATE_ROOT/.keroack-image.XXXXXXXX" ;;
  esac
}

function image_backend_frontend_setup() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker) ;;
    nerdctl | remote)
      IMAGE_FRONTEND_STATE="$1/buildx"
      mkdir -- "$IMAGE_FRONTEND_STATE" || image_backend_die "Cannot create isolated Buildx state."
      export IMAGE_FRONTEND_STATE
      ;;
  esac
}

function image_buildx() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker) docker buildx "$@" ;;
    nerdctl | remote)
      : "${IMAGE_FRONTEND_STATE:?Standalone Buildx requires isolated frontend state.}"
      env -u DOCKER_HOST -u DOCKER_CONTEXT -u DOCKER_TLS -u DOCKER_TLS_VERIFY \
        -u DOCKER_CERT_PATH -u BUILDX_BUILDER -u BUILDKIT_HOST \
        BUILDX_CONFIG="$IMAGE_FRONTEND_STATE" "$IMAGE_BUILDX_BINARY" "$@"
      ;;
  esac
}

function image_backend_version() {
  local tools="$1" actual expected
  actual="$(image_buildx version)" || image_backend_die "Cannot read Buildx version."
  actual="$(awk '{print $2}' <<< "$actual")"
  expected="$(jq -ejs 'select(length == 1) | .[0].buildx | strings | select(test("[[:cntrl:]]") | not)' \
    "$tools/toolchain.json")" || image_backend_die "Cannot read pinned Buildx version."
  [[ "$actual" == "v$expected" ]] || image_backend_die "Buildx $expected is required; found $actual."
}

function image_client() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker) docker "$@" ;;
    nerdctl)
      [[ -d "$IMAGE_BUILDER_STATE_ROOT/nerdctl" && -O "$IMAGE_BUILDER_STATE_ROOT/nerdctl" && ! -L "$IMAGE_BUILDER_STATE_ROOT/nerdctl" ]] ||
        image_backend_die "The preprovisioned nerdctl metadata directory is required."
      nerdctl --data-root "$IMAGE_BUILDER_STATE_ROOT/nerdctl" \
        --address "$IMAGE_CONTAINERD_ADDRESS" --namespace "$IMAGE_CONTAINERD_NAMESPACE" \
        --snapshotter "$IMAGE_NERDCTL_SNAPSHOTTER" "$@"
      ;;
    remote) image_backend_die "The remote client has no container client." ;;
  esac
}

function image_backend_client_version() {
  local tools="$1" actual expected
  case "$IMAGE_CONTAINER_CLIENT" in
    docker) command -v docker > /dev/null || image_backend_die "The selected container client is required." ;;
    nerdctl)
      command -v nerdctl > /dev/null || image_backend_die "The selected container client is required."
      [[ -S "$IMAGE_CONTAINERD_ADDRESS" ]] || image_backend_die "The containerd address must identify an existing Unix socket."
      actual="$(nerdctl --version)" || image_backend_die "Cannot read nerdctl version."
      expected="$(jq -br .nerdctl "$tools/toolchain.json")" || image_backend_die "Cannot read pinned nerdctl version."
      [[ "$actual" == "nerdctl version $expected" ]] || image_backend_die "nerdctl $expected is required."
      ;;
    # Buildx is the remote client's only executable, and image_backend_version checks it.
    remote) ;;
  esac
}

function image_pull() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker | remote) image_client pull "$1" ;;
    nerdctl) image_client pull --platform linux/amd64 "$1" ;;
  esac
}

function image_push() {
  case "$IMAGE_CONTAINER_CLIENT" in
    docker | remote) image_client push "$1" ;;
    nerdctl) image_client push --platform linux/amd64 "$1" ;;
  esac
}

function image_backend_owner() {
  printf '%s\0' "$1" "$2" "$IMAGE_BUILDER_STATE_ROOT" "$IMAGE_CONTAINERD_ADDRESS" \
    "$IMAGE_CONTAINERD_NAMESPACE" "$IMAGE_NERDCTL_SNAPSHOTTER" "$3" | sha256sum | awk '{print $1}'
}
