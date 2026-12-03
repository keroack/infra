## Repository map

- `src/__PACKAGE_NAME__/`: the service; the image runs the console script `docker-bake.json`
  names as `ENTRYPOINT` (the Dockerfile is the project's own). Add an entry point, port, Service,
  ingress or probes only for a concrete application requirement.
- `docker-bake.json`, whose target building the root Dockerfile makes this a service, and
  `.keroack/images.example.json`, the image descriptor by example: committing
  `.keroack/images.json` declares the images and brings the image workflow. Read the pinned Infra's `docs/container-builds.md` before changing it or the image workflow. The
  service's product platform deploys the images through `keroack/cluster`
  (`docs/service-promotion.md`); secrets and credentials stay outside this repository.
- `tests/`: the tests; a bare `pytest` runs the light ones.
- `third_party/`: pinned submodules, Infra at `third_party/keroack/infra`.
