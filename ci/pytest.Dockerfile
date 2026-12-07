# syntax=docker/dockerfile:1.28.0@sha256:bb22d9815c728170f72750f4e5b0d672e06176142e1d602c7e66c050100b7e5b
ARG PYTHON_IMAGE=docker.io/library/python:3.14.9-slim-trixie@sha256:35caba83af2fe6da9a5d922f9b0156f21d1246a48278c58a08bd253303ba42e8
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.5@sha256:32a7bb39b496babbd997b0a39a4d66c126bdaf5661b302bf6f06abda8deca6ff

FROM ${UV_IMAGE} AS uv

FROM ${PYTHON_IMAGE} AS base
COPY --link --from=uv /uv /usr/local/bin/uv
ENV PATH=/opt/venv/bin:$PATH \
    UV_LINK_MODE=copy \
    UV_NO_INSTALLER_METADATA=1 \
    UV_PYTHON_DOWNLOADS=never \
    UV_PYTHON=/usr/local/bin/python3 \
    UV_PROJECT_ENVIRONMENT=/opt/venv
WORKDIR /src/tools/pytest

FROM base AS deps
RUN --mount=type=cache,id=keroack-uv,target=/root/.cache/uv \
    --mount=type=bind,source=tools/pytest/pyproject.toml,target=pyproject.toml \
    --mount=type=bind,source=tools/pytest/uv.lock,target=uv.lock \
    uv sync --locked --no-install-project

FROM deps AS ci
COPY --link . /src
RUN --network=none <<'CI'
#!/bin/sh
# Native gap: Python format, lint, typecheck, and light pytest run inside one offline BuildKit CI stage against the pre-synced virtual environment.
set -eu
uv run --offline --no-sync ruff format --check
uv run --offline --no-sync ruff check .
uv run --offline --no-sync mypy
uv run --offline --no-sync pytest -n 1 -p no:cacheprovider -q
CI
