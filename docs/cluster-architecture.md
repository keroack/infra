# Target cluster architecture

This document owns the common topology and platform policy for the clusters that
run the two-environment contract in
[`service-promotion.md`](service-promotion.md). That document owns the promotion
contract a product's services follow from its product platform. `keroack/cluster`
owns the concrete inventory and lifecycle
([Platform repository](#platform-repository)), and [Initial owned site](#initial-owned-site) states
where the first owned site departs from this target. Roadmap items are labeled as
such and activate only when their entry criteria are met.

Contracts are numbered `C1`–`C8` so instructions and tests can reference them.

## Environment semantics

- **C1.** A cluster that serves real production traffic is production. Development
  never serves production traffic and never joins the production mesh; it remains
  an isolated verification environment with development data and development
  credentials only.
- **C2.** Each product's production family is `production` today. Two roadmap
  members join it later: `prod-canary`, a small cluster added as a third
  `PromotionStrategy` environment ordered between development and production, and
  `prod-b`, a blue-green peer that shares the `production` environment. GitOps
  Promoter supports ordered environments; adding `prod-canary` is a deliberate
  change to the product's promotion strategy, deferred until the cluster exists.
- **C3.** Identical service namespaces and Service names across environments are
  intentional — they keep overlays minimal and make promotion diffs trivial. The
  same property is exactly what Cilium global services key on, so mesh scope must
  be policy-bounded (`C5`, `C6`) rather than assumed safe.

## Cluster inventory

Workload clusters are partitioned by region × product × tier, with one cluster per
current tuple. Management belongs to no product and to no service environment,
and serves the whole estate. The active service environments are `development`
and `production`; production-family roadmap slots follow `C2` and `C7`.

`keroack/cluster` owns concrete inventory, names, allocation and the network
registry, including its schema and each tier's lifecycle plan. Infra owns common
policy, not a second inventory or registry schema. A product declares its clusters
as data; the foundation derives their names, addresses and ports, and checks every
budget estate-wide.

| Cluster               | Lifecycle                                                                                                              | Substrate                                                                | Runs                                                                                                                                                               |
| --------------------- | ---------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------ | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| management            | Stable, with one control plane and one worker until its site has three machines, then three control planes across them | Talos VMs on the owned site, with optional remote workers                | Shared Argo CD for management and every product tier, highly available with three control planes. GitOps Promoter, secrets, observability, registry and CI runners |
| development           | Re-creatable single node                                                                                               | Talos VM on an owned machine, with optional remote workers               | Workloads without Argo CD or repository credentials                                                                                                                |
| production            | Stable                                                                                                                 | Self-managed Talos control plane and workers in the serving cloud region | Production workloads                                                                                                                                               |
| prod-canary (roadmap) | Stable, small                                                                                                          | Serving cloud region                                                     | Canary slice of production traffic                                                                                                                                 |
| prod-b (roadmap)      | Stable during blue-green                                                                                               | Serving cloud region                                                     | Plain-source Application syncing the production branch (`C7`)                                                                                                      |

The management cluster is outside the serving path. When it is unreachable,
development and production keep serving from their applied state, and a cloud cell
keeps scaling. Argo CD reconciliation, hydration and promotion stall. Management
recovery is a rebuild through `keroack/cluster`: everything it runs is declarative,
and its data restores from backups kept outside it.

## Zones, regions, and failure domains

- **C4.** Live production keeps its self-managed control plane and serving
  workers in the same cloud region and preserves 72-hour serving continuity
  during loss of management. Management and development may use an
  owned-site control plane and remote workers through per-cluster KubeSpan.
  Zones are failure domains inside a site or cloud region.
- A stable cluster runs three control-plane nodes spread across failure domains,
  with `topology.kubernetes.io/zone` labels on every node, once its site or region
  has three. Until then it runs one and tolerates no machine loss. Each node pool
  sits on one machine until clusters span machines.
- Workloads that matter declare `topologySpreadConstraints` on the zone label in
  their product's overlays.

A production-tier cluster that shares a machine with management, development,
or another workload cluster is a proof only: it serves no real production
traffic and proves neither production HA nor readiness.

## Networking

Cilium is the CNI everywhere, with kube-proxy replacement enabled, pinned and
rolled out through `keroack/cluster`.

- **Day-0 registry.** Before creating clusters, `keroack/cluster` records names,
  Cilium IDs, Pod/Service CIDRs and their intended network domains. Across
  verified isolated product domains, IDs and address ranges may repeat within
  matching tiers, including matching production slots. A product label alone
  does not prove isolation. Before routing or meshing domains, validate unique
  cluster names and IDs, non-overlapping Pod CIDRs and node connectivity,
  following [Cilium's mesh setup](https://docs.cilium.io/en/stable/network/clustermesh/setup/index.html).
  Service ranges actually routed between those domains must not conflict; this
  does not require globally unique Service CIDRs. Bridge networks and published
  ports must also be unique within a shared host. Revalidate these boundaries
  before connecting previously isolated domains; the registry must precede any
  allocation that would require a rebuild.
- **C5.** Each product has its own production-family mesh and network.
  Development is never meshed and never joins production or another product's
  mesh.
- **C6.** `service.cilium.io/*` annotations (`global`, `shared`, `affinity`)
  appear only in production-family overlays — never in `base` and never in the
  development overlay. `keroack/cluster`'s render enforces this. With
  `C3`'s shared names, one stray `service.cilium.io/global: "true"` in `base`
  would silently merge development and production endpoints.
- Each Talos cluster has its own KubeSpan WireGuard identity. Treat provider
  NICs as untrusted underlays with default-deny ingress, allowing KubeSpan
  UDP 51820 and declared role-specific listeners. Keep Kubernetes and Talos
  API access on private KubeSpan or Tailscale paths.
- North-south traffic uses Cilium's Gateway API implementation. On-prem VIPs are
  announced with Cilium BGP to the top-of-rack (or L2 announcements at small
  scale). Cross-cluster traffic shifting happens at the edge (VIP or DNS
  weights) and east-west through global-service affinity.

## Progressive delivery

One artifact, one digest, at every phase. No phase changes the image an overlay
deploys; the phases only change how traffic reaches it.

- **P0 — canary inside production (current).** Argo Rollouts runs in the
  production cluster. The production overlay adds a `Rollout` with a
  `workloadRef` to the base `Deployment` plus the Gateway API resources for
  weighted and header-based routing through the Argo Rollouts Gateway API
  traffic-router plugin against Cilium. The base `Deployment` stays canonical
  and untouched, so the one-digest invariant holds, and Argo CD aggregates
  Rollout health into Application health for the tier's promotion health check.
- **P1 — prod-canary cell (roadmap; entry: a second production-capable cluster
  and the day-0 registry).** `prod-canary` becomes a third `PromotionStrategy`
  environment between development and production with its own
  `environment/prod-canary[-next]` branch pair and hydrator identity. It joins
  the production mesh and receives a weighted slice of live traffic at the edge.
  Promotion to `production` remains a manual PR gated on canary health.
- **P2 — whole-cluster blue-green (roadmap; entry: a production cluster to
  replace rather than upgrade in place, such as a move to another substrate).**
  Provision `prod-b`, install the same add-ons, join the production mesh, shift
  traffic with global-service affinity and edge weights, soak, then retire the
  old cluster.
- **C7.** At most one hydrator identity exists per branch pair. Additional
  production-family members (`prod-b`) run plain-source Applications that sync
  `deploy/hydrated` on the active `environment/production` branch — no hydrator,
  no repository write credential. The `ArgoCDCommitStatus` label selector
  aggregates every family member, so all of them must be healthy before the next
  promotion — which is the desired gate. This authority is global per product
  platform and branch pair across regions, not per cluster: additional regional
  destinations consume the active rendered branch through plain-source
  Applications. Keep one strategy per product platform and the active environment
  names; a distinct regional branch pair requires a separately designed contract.

## Cluster lifecycle by substrate

Lifecycle follows the substrate and is owned by `keroack/cluster`: the foundation owns both the
modules and the stacks (under `deploy/modules/` and `deploy/stacks/`), and no cluster uses an ad
hoc, unmanaged bootstrap. Each cluster and tier has its own encrypted, independently scoped
OpenTofu state kept outside every cluster; `keroack/cluster` owns provider and image pins,
credential binding, admission of networks, projects, profiles, storage and node roles, and
substrate qualification (`docs/architecture.md` in `keroack/cluster` owns the module-specific
contracts). The local Incus composition needs no AWS configuration and remains independent of cloud
providers and credentials.

### Incumbent lifecycle

- **Owned sites.** `keroack/cluster` builds every kubeadm cluster as Incus VMs
  and every development cluster with kind. OpenTofu owns each host's
  infrastructure and each cluster's networks, forwards, VMs and volumes, through
  `keroack/cluster`'s modules under `deploy/modules/` (`incus-host` and
  `incus-cluster`), which name nothing of an estate: each stack sets the backend,
  the encryption, the pools, the labels and the server settings. The operator runs
  `tofu` on the inputs `keroack/cluster` renders from its registry, and a
  destroy-time provisioner drains a node before OpenTofu deletes its VM. Each
  machine's and each cluster's state is its own, versioned, encrypted client-side
  and kept outside every cluster. The VMs boot a node image the CLI builds.
  Cluster API is not used on owned sites.
- **kubeadm upgrades in place on owned sites**, as kubeadm documents it: one minor
  at a time, the control plane first, then each worker, drained. A kind
  development cluster takes a new Kubernetes only by a rebuild.
- The lifecycle converges Cilium first, then the foundation's components and the
  products' prerequisites, so a recreated cluster converges without manual steps. The
  management cluster's shared Argo CD reconciles workloads on registered
  destinations.
- **C8.** Provisioning writes and rotates the development cluster's secret on
  the management cluster's Argo CD, under the name its product's `AppProject`
  destinations give it. Teardown removes only that cluster secret — never the
  development `Application`. While development is absent, the Application reports
  `Unknown`, its health check cannot succeed, and promotion stalls; the stall window
  is intended fail-closed behavior, so recreation must be fast and fully
  automated.

## Identity and secrets

- External Secrets Operator runs in every cluster. Clusters on owned sites pull
  from an OpenBao instance on the management cluster; cloud clusters may pull
  from their provider's secret manager. No secret value is ever committed
  (unchanged posture). A product declares the secrets it reads by path and key;
  their values reach OpenBao from the operator's variables.
- GitHub App inventory, each least-privilege and separately rotated:
  - the hydrator-write App — only the hydrator authority for each product platform
    and branch pair holds its installation, with the shared management Argo CD for
    every environment's branch pair;
  - the Promoter App — creates and merges promotion pull requests;
  - the cluster-management App — registers the CI runner scale sets on the
    management cluster.
- Promoter reads Application health on the management cluster with read-only
  `get`, `list`, and `watch` access to the Applications it observes.
  Without paid branch protection, an authorized writer verifies the proposal and its
  trusted health and ordering evidence before requesting Promoter's merge.

## Storage

Longhorn and SeaweedFS are required complementary storage layers. Longhorn owns
Kubernetes persistent block volumes; SeaweedFS owns file/object storage.
`keroack/cluster` owns their pinned releases, storage classes, capacity,
placement, encryption and recovery policy. Use newest mutually supported stable
releases, with exact artifacts and tested host prerequisites; the latest release
alone does not qualify a data engine or optional experimental feature.

Replication and snapshots are not independent backups. Do not create a circular
recovery dependency by keeping the only Longhorn backup target on SeaweedFS
volumes that require those same backups to recover. Application-owned recovery
journals must retain their stricter independent metadata/media/bootstrap boundary.
Single-host kind tests establish no host-loss tolerance or production storage HA.
This repository does not pin a development-host disk, mount path, or filesystem
UUID. Consumers own host placement for daemons, images, and cluster state.

## Observability

Prometheus and Grafana are required across the entire Kubernetes architecture,
not only application workloads. Every cluster contributes metrics for nodes,
control-plane components, Cilium, storage, operators, GitOps controllers, shared
dependencies and applications. Cilium Hubble integration is required for flow
visibility and network diagnostics, with scoped Prometheus metrics and Grafana
dashboards. Hubble flow inspection is operator-only; bound flow retention and
cardinality and do not enable personal-payload capture through L7 observability.
`keroack/cluster` owns collection, bounded retention and cardinality, environment
labels, recording/alert rules, and cluster/platform/application dashboards.
Metrics endpoints stay private; Grafana requires authenticated, role-bounded
operator access. Do not export personal payloads or credentials.

OpenTelemetry is required for workload instrumentation and telemetry collection.
Owned services export internally with OTLP/gRPC over authenticated TLS; native
Prometheus scrape interfaces retain their supported metrics protocol.
Propagate trace context across synchronous and asynchronous service boundaries
without using telemetry context as authorization. The platform owns Collector
pipelines, redaction, sampling, queue/export limits and tenant/environment
separation. Prometheus remains the metrics backend and Grafana the visualization
layer; neither Collector nor Grafana is a durable trace/log store. Select and
qualify any trace/log storage backend explicitly before claiming those signals
are retained. Telemetry failures must not authorize or duplicate business effects.

The management observability hub provides estate-wide views without making its
availability a serving dependency. Preserve cluster/environment isolation and
qualify collection gaps, capacity, access boundaries and monitoring recovery.
Pin newest mutually supported stable Prometheus/Grafana releases and their
selected operators/exporters; an installed dashboard is not coverage evidence.

Scope health status keys to the product and tier and ordering keys to the product.
Application health supplies the promotion health check. Metric-backed gates arrive later
as Argo Rollouts `AnalysisTemplate`s inside P0 canaries — they refine rollout
aborts first, not the Promoter gate.

## Version and adoption posture

- `keroack/cluster`'s lock pins the releases the estate runs, Argo CD and GitOps
  Promoter among them. Source Hydrator is Beta in Argo CD 3.5; the Promoter remains
  experimental. See the primary release/configuration links and rollout gate in
  [`service-promotion.md`](service-promotion.md).
- Enable the Hydrator feature explicitly and perform the required controller
  restart. Qualify a release on disposable clusters before the estate's pins move;
  upgrade development, then production.
- The platform owns confirmed-node fencing and recovery for Argo's
  application-controller StatefulSet: a node takes Kubernetes' out-of-service taint
  only once it is verified stopped. Production machine fencing and remediation
  require their own platform evidence.
- Expect breaking changes between Promoter minors; upgrade deliberately. The
  public Promoter webhook stays disabled until signature verification ships
  (unchanged contract).
- Kargo is the documented fallback promotion layer if the Promoter stalls before
  1.0; it is not adopted.

## Platform repository

`keroack/cluster` — not Infra, a product platform or any service repository — is
the foundation. It owns concrete cluster inventory, the day-0 network registry and
its schema, allocation, lifecycle (its CLI, its OpenTofu modules under
`deploy/modules/`, and its OpenTofu stacks), the node
image, the components and their versions, the tenants' `AppProject`s, workload
`Application`s and Promoter objects, cluster secrets, remote kubeconfigs, the
`ClusterScmProvider`, and every GitHub App key. Its CLI renders and applies the
foundation's components, each cluster's overlays and the products' prerequisites.

A product platform consumes `keroack/cluster` as a Git submodule pinned at a
release tag, `third_party/keroack/cluster`, and declares data: its clusters by
region and tier with their node pools, the components each uses, its tenant
(source repositories and namespace prefix), its DNS zones and public hosts,
secrets by path and key, its image project, and per-tier overlays of the kinds the
foundation allows. It allocates no address or port and carries no lifecycle code.
The foundation's CLI validates and renders the declaration in the product's CI
on every pull request to `main`. Branch protection requires that CI where available.
The foundation's contract defines the declaration, the schema versions its CLI
reads and their migration notes. Hydration reads `deploy/workloads/<tier>` at the
locked Platform commit.
Prerequisites stay in `deploy/overlays/<tier>`. The operator's checkout of
`keroack/cluster` applies them.

The foundation generates each tenant's `AppProject` from that declaration: its
source repositories, destinations limited to the product's own clusters, and the
foundation's resource whitelist. It renders one workload `Application` per
product and tier from the estate lock. The estate operator applies the rendered
`AppProject`s, workload `Application`s and Promoter objects on the management
cluster. Service repositories build images and hold no deployment. The product
platform's workload sources name the images each environment runs.

## Initial owned site

The initial owned site has two machines in one zone. Where that cannot meet
the target above, it departs deliberately, and `keroack/cluster` records each
cluster's placement:

- Every kubeadm cluster runs one control plane on one machine, so none tolerates
  that machine's loss; management runs one control plane and one worker, with
  Argo CD's non-HA install.
- Production-tier clusters run only for proofs: they serve no production traffic
  and share their machine with the other workload clusters.
- The hosts' Incus resources and management's network, forwards, VMs and volume
  predate OpenTofu: each stack's first plan imports them.
- No cluster is meshed: no product has a second production region. Every product
  shares its tier's Cilium ID and ranges, isolated by its cluster's own bridge and
  the host's firewall, which forwards between clusters only to their published
  ports.
- No VIP is announced: each cluster publishes its API and ingress ports on its
  machine's addresses through Incus network forwards (or Docker, for kind), and
  public hosts reach it through Cloudflare tunnels.

## Roadmap order and non-goals

Order: P0 (now) → P1 (second production-capable cluster) → P2 (first
cluster-replacement need). P0 is exercised in development where applicable;
mesh-dependent phases (`P1` and `P2`) require dedicated production-qualification
rehearsal rather than unmeshed development (`C5`).

Non-goals include a second service mesh beyond Cilium, Cluster API on owned
sites and enabling the Promoter webhook before signature verification exists.
