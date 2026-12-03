# Python service image fixture

On a Linux amd64 runner with the repository's normal prerequisites, a local Docker
socket, the containerd image store and the pinned Buildx plugin, prepare the
offline lane by running the retained test once with network available.

```bash
uv run --locked pytest -n 0 -m heavy tests/contract/test_service_dockerfile.py
```

A cold run reads the six locked wheels from PyPI by their artifact URLs and the
three Dockerfile inputs from Docker Hub and GHCR by digest. The cache payload
for this pin is **77,422,629 bytes** (320,177 bytes of wheels and 77,102,452 bytes
of OCI manifests, configs and compressed layers). It uses Infra's downloads
family, mounted by the ordinary act job at `KEROACK_DOWNLOAD_CACHE`, with the
family's configured retention (30 days unused by default). Run the preparation
again after expiry or a pin change. Keep the pinned BuildKit and Distribution
images in the runner's native Docker image store until the offline run
finishes. Their pins come from the pipeline toolchain and provisioning catalog.
The ordinary test acquires them if they are absent.

Use the same runner cache and Docker store with `KEROACK_OFFLINE=1` for a
direct network-off run, or select the Python heavy lane in offline act, which
exports it. Missing prerequisites fail the test. Each run stages the verified
Linux amd64 objects into its own read-only Distribution fixture and uses two
fresh BuildKit stores and locally loaded outputs, all removed by the test.
