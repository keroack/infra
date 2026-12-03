# syntax=docker/dockerfile:1.28.0@sha256:bb22d9815c728170f72750f4e5b0d672e06176142e1d602c7e66c050100b7e5b
# project create renders this recipe once; from then on it is the project's own, and
# `bash setup.sh refresh` leaves it alone. The project's docker-bake.json names what the image runs: the ENTRYPOINT
# argument, one of its console scripts. The image holds the locked dependencies and the
# project's own packages, its path dependencies included, built as wheels, run as non-root.
ARG PYTHON_IMAGE=docker.io/library/python:3.14.9-slim-trixie@sha256:35caba83af2fe6da9a5d922f9b0156f21d1246a48278c58a08bd253303ba42e8
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.5@sha256:32a7bb39b496babbd997b0a39a4d66c126bdaf5661b302bf6f06abda8deca6ff

FROM ${UV_IMAGE} AS uv

FROM ${PYTHON_IMAGE} AS build
COPY --link --from=uv /uv /usr/local/bin/uv
# Built again without its cache, an image must not differ: uv compiles nothing and writes no
# installer metadata here, since compiled files and uv_cache.json record times of this build.
ENV UV_LINK_MODE=copy UV_NO_INSTALLER_METADATA=1 UV_PYTHON_DOWNLOADS=never \
    UV_PYTHON=/usr/local/bin/python3 UV_PROJECT_ENVIRONMENT=/opt/runtime
WORKDIR /src
# The locked third-party dependencies come from the lockfile alone, so they rebuild only when
# it moves (--frozen: the path dependencies the lock names are not here yet); what uv
# downloads stays in Infra's uv cache. The next step checks the lock against every source.
RUN --mount=type=cache,id=keroack-uv,target=/root/.cache/uv \
    --mount=type=bind,source=pyproject.toml,target=pyproject.toml \
    --mount=type=bind,source=uv.lock,target=uv.lock \
    uv sync --frozen --no-dev --no-install-project --no-install-workspace --no-install-local
ARG ENTRYPOINT
# The project's version (version.py) names the commit its sources come from, which the images
# pipeline passes, the last to change the image's build paths: the context holds no Git metadata.
ARG PROJECT_GIT_OID
RUN --mount=type=cache,id=keroack-uv,target=/root/.cache/uv \
    --mount=type=bind,target=/src,rw \
    uv sync --locked --no-dev --no-editable \
    && test -x "/opt/runtime/bin/${ENTRYPOINT:?docker-bake.json names no ENTRYPOINT}" \
    && ln -s "bin/${ENTRYPOINT}" /opt/runtime/entrypoint

FROM ${PYTHON_IMAGE}
COPY --link --from=build /opt/runtime /opt/runtime
ENV PATH=/opt/runtime/bin:$PATH PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 HOME=/tmp TMPDIR=/tmp
USER 10001:10001
ENTRYPOINT ["/opt/runtime/entrypoint"]
