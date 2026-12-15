# syntax=docker/dockerfile:1.29.0@sha256:572cebbc2b15e6f84c077742952674889cb63cd5e9b80abdffcbe587b6f19183
ARG PYTHON_IMAGE=docker.io/library/python:3.14.11-slim-trixie@sha256:03d49e06b761277805c529646a538515c22d7b1e2240fc62b704b0e027a2ae2e
ARG UV_IMAGE=ghcr.io/astral-sh/uv:0.13.15@sha256:9e1afff0fa28872489c48436636abdb8b81f1a7cb4ad2052e73cb28b834f0027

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
