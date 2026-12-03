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

Lifecycle follows the substrate and is owned by `keroack/cluster`; no cluster uses
an ad hoc, unmanaged bootstrap.

### Talos module contracts

The consumer uses the modules from its pinned Infra checkout. Each cluster and
tier has its own encrypted, independently scoped OpenTofu state. The consumer
owns the backend and lock, exact provider and image pins, and admission of
networks, projects, profiles, storage and node roles.

- `tofu/modules/talos-cluster` creates one machine-secrets resource for that
  state. It renders raw v1.14 machine configurations by stable hostname,
  using explicit roles, cluster and discovery endpoints, both Pod and Service
  address families, and KubeSpan.
  `kubespan_endpoint_filters` optionally restricts KubeSpan endpoint announcements
  on every node to the supplied IPv4 CIDRs and defaults to an empty list.
  `kubespan_endpoint_filter_patch` returns a `KubeSpanConfig` YAML patch
  (`null` for an empty list) that callers apply only after confirming
  `filters.endpoints` is absent in the live configuration, since Talos merges
  it into the existing document by appending endpoints (a second application
  duplicates the entries, and the caller handles narrowing or removal separately).
  A node may take declared static addresses,
  routes (emitted with metric `512` to avoid colliding with kernel IPv6 RA
  default routes) and optional `nameservers` (which emit a node-wide `v1alpha1`
  `ResolverConfig` document) on a MAC-matched link. Omit the destination for a default route. Static links
  populate `KubeNodeConfig.nodeIP.validSubnets` with exact `/32` and `/128`
  host CIDRs so kubelet binds the planned static dual-stack addresses even when
  a bridge offers dynamic addresses; DHCP or cloud nodes may pass explicit
  `node_ip_subnets`. Nodes may declare additional Talos API TLS SANs via
  `cert_sans` (`machine.certSANs`), such as a forwarded host endpoint IP (kept
  on `nodes` rather than `bootstrap` so machine configuration delivery stays
  cycle-free with the readiness edge). Set a node's `directory_volumes` to declare
  Talos directories under `/var/mnt`, and a worker's or schedulable control
  plane's `disk_volumes` to mount a dedicated block disk under `/var/mnt/<name>`
  (such as `/var/mnt/longhorn`, ext4 by default) via native `UserVolumeConfig`.
  Disk matching uses typed, strictly validated identity fields (`symlink_suffix`,
  `serial`, `wwid` or `model`) from which the module structurally generates a
  `!system_disk && ...` CEL predicate so a disk volume cannot match the boot disk
  or inject arbitrary CEL. Non-schedulable control planes refuse `disk_volumes`,
  and all control planes refuse explicit `taints` (control-plane scheduling uses
  `cluster.schedulable_control_plane`); nodes may declare `labels` and workers
  may declare `taints`. Names must be unique
  per node and contain 1 to 34 ASCII letters, digits or hyphens. Nodes and
  shared `worker_pools` may also declare `sysctls` (such as
  `user.max_user_namespaces`), JSON `seccomp_profiles` (written by Talos under
  `/var/lib/kubelet/seccomp/profiles/<name>`, referenced in pods as
  `profiles/<name>`), and ordered distinct `kernel_modules`
  (`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$`, merged into `machine.kernel.modules` for
  extensions such as NVIDIA GPU drivers; Talos `v1.14.6` enables containerd CDI
  natively in `/etc/cri/conf.d/cri.toml`). Declare shared autoscaled or Spot
  pools under `worker_pools` to render `worker_pool_machine_configurations` with
  native `KubeNodeConfig` labels/taints and automatic per-instance hostnames (no
  static `HostnameConfig`). Qualify mount readiness, workload writes and
  shared disk capacity before binding claims.
  Both roles configure KubePrism for Cilium’s local API path at `localhost:7445`.
  Control planes disable Talos's built-in Flannel, `kube-proxy`, and CoreDNS so
  Cilium and the Helm CoreDNS release own the datapath and cluster DNS Service,
  and can be declared schedulable. Optional low-memory tuning on `var.cluster`
  (all `null` by default) renders native Talos `v1.14.6` patches:
  - Control-plane only: `cluster.api_server` (`gomemlimit` `1..1048576MiB` or
    `1..1024GiB`, integer `gogc` `10..500`, integer `max_requests_inflight` /
    `max_mutating_requests_inflight` `1..100000`, positive `h`/`m`/`s`
    `event_ttl`, and a Kubernetes `Mi`/`Gi` `memory_request` `1..1048576Mi` or
    `1..1024Gi` → `KubeAPIServerConfig`, rendered as `resources.requests.memory`
    and never as a limit, because with a memory limit Talos `v1.14.6` appends
    its own `GOMEMLIMIT` of 95% of the limit after `env`),
    `cluster.controller_manager` and
    `cluster.scheduler` (`gomemlimit`, `gogc` → `env`, and
    `leader_elect_lease_duration`, `leader_elect_renew_deadline`,
    `leader_elect_retry_period`, set together in whole seconds with lease >
    renew deadline > 1.2 × retry period → `leader-elect-*` `extraArgs`, of
    `KubeControllerManagerConfig`, `KubeSchedulerConfig`), and `cluster.etcd`
    (`auto_compaction_mode` in `periodic` / `revision` paired with
    `auto_compaction_retention`, and integer
    `quota_backend_bytes` in `134217728..8589934592` → `v1alpha1` strategic
    `cluster.etcd.extraArgs` patch, because Talos `v1.14.6` does not register a
    standalone `EtcdConfig` document).
  - All nodes (`var.nodes` and `var.worker_pools`): `cluster.oom` (positive
    `m`/`s`/`ms` `sample_interval`, single-line CEL `trigger_expression` and
    `cgroup_ranking_expression` returning `double` → `OOMConfig`) and
    `cluster.kubelet` (Kubernetes `Mi`/`Gi` `system_reserved_memory`,
    `kube_reserved_memory`, `eviction_hard_memory`, paired integer
    `0 < image_gc_low_percent < image_gc_high_percent <= 100`, and
    `crash_loop_backoff_max` in whole seconds `1s..300s` (the restart back-off
    cap, `crashLoopBackOff.maxContainerRestartPeriod`) →
    `KubeletConfig`, because Talos `v1.14.6` does not register
    `WorkloadResourceConfig`). Named nodes (`var.nodes[*].kubelet`) may
    optionally override `system_reserved_memory`, `kube_reserved_memory` and
    `eviction_hard_memory`, merging into the node's single `KubeletConfig`
    without dropping cluster-wide settings.
  - Low-RAM guest sysctls compatible with Incus host zram (`vm.vfs_cache_pressure`,
    `vm.dirty_ratio`, `vm.dirty_background_ratio`) pass through `nodes[*].sysctls`
    or `worker_pools[*].sysctls` so swapless Talos guests reclaim page/slab cache
    promptly and bound dirty writeback without depending on guest swap.
    Machine configuration, Talos client credentials and the post-bootstrap
    kubeconfig are sensitive.
- `tofu/modules/incus-talos-pool` takes the caller's Incus provider and
  explicit default `target` (`remote`, `project`, dedicated `profile`, managed
  `bridge` and `pool`), with optional per-node `target` overrides validated
  under the same dedicated-project/profile rules so one cluster stack can span
  multiple Incus hosts cleanly. The
  caller verifies that these are the admitted resources and the profile has no
  inherited devices. Each VM disables Secure Boot (`security.secureboot=false`)
  for Talos NoCloud boot and takes an exact local image fingerprint, a stable
  MAC, CPU, memory and a root disk, plus optional static `eth0` `ipv4`/`ipv6`
  addresses, declarative TCP NAT `proxies` (sharing host listen IPs across
  multiple managed bridges on disjoint ports), and optional physical VFIO
  `gpu_devices` (`gputype = "physical"`, canonical lowercase PCI BDF) and
  companion `pci_devices` (canonical lowercase PCI BDF) with non-colliding
  non-reserved device names and per-remote PCI BDF uniqueness. Incus 7.6 NAT proxies
  (`nat = "true"`) require a dedicated project with `features.networks=false`
  on a managed bridge where the guest configures the matching static address.
  An admitted data consumer gets a separate
  block volume (in `target.pool` or an explicit `data_disk.pool`). The local
  NoCloud candidate uses the Incus `cloud-init:config` disk and raw Talos user
  data. Include the Incus database, backups and seed copies in
  machine-configuration custody. Native NoCloud intake and the effective QEMU
  device and network boundaries need separate qualification.

The pool consumes `module.cluster.machine_configurations` and returns the
Incus VM names. Start with `bootstrap.commissioned = false`. Inspect the
stopped VMs before starting the admitted control plane. Authenticate Talos
against the core's client configuration at the declared bootstrap IP (or an
explicit forwarded `bootstrap.endpoint` IP when reaching a remote host's
control plane), then set `commissioned = true` and supply the selected VM
name, observed IP, and forwarded `endpoint` (required when `bootstrap.endpoint`
differs from `bootstrap.address`) as `bootstrap.ready`. Keep
that readiness edge on the bootstrap input. A module
wide dependency would cycle through machine configuration delivery. The core
gets kubeconfig after bootstrap. OpenTofu protects the recorded bootstrap
instance against removal or replacement in ordinary plans. Preserve that
instance when restoring the same cluster’s state. An authorized retirement
can detach the exact instance through a separate state operation after
verifying the state backup. Reconcile actual etcd initialization after an
interrupted bootstrap before any retry.

Keep the commissioned inputs stable while changing only the pool's `running`
intent. Same-state stop and return retain the VMs, disks and
cluster identities. Target the pool module, save the plan, and have it
independently reviewed before each stop or return. Apply only a plan whose
actions are the intended in-place VM power changes and whose other planned
values match the admitted state. Rehearse this workflow with Talos kubeconfig
renewal due and verify that the stopped period and return preserve identities,
storage and the requested power. Renew the kubeconfig with a reachable control
plane. Existing VMs retain their birth image and upgrade in place.

### AWS Talos modules

`tofu/modules/aws-vpc` takes an isolated scope, region, IPv4 CIDR, declarations
by availability zone and explicit peer CIDRs. It assigns an IPv6 /64 per
subnet from AWS's /56 and routes both families through an internet gateway.
Pass its `network` output to each pool. It depends on the routes, associations
and rules and carries the VPC, subnet and security group IDs. The default
security group has no rules. The transport group admits KubeSpan UDP 51820
and only declared DNS, NTP, HTTPS and KubeSpan egress. Opted-in fixed gateways
get UDP 41641 from declared peers. Opted-in serving pools get scoped TCP/UDP
7844 for Cloudflare Tunnel. Public subnet addresses are underlay addresses.
Keep SSH, Kubernetes and Talos API ports off the public security groups.
Apply the Talos underlay policy as well and qualify the effective first-boot
boundary before enabling real pools.

Both compute modules take `pool` with `name`, `scope`, `region`,
`architecture` (`amd64` or `arm64`) and `role` (`controlplane` or `worker`).
The optional `require_ca_qc` requires `ca-central-1`. Pass the exact regional
AMI `id` and `owner_id` with its AWS platform, architecture, Talos release,
schematic and profile. The native lookup checks the AMI identity and
architecture against the selected EC2 types. All nodes use IMDSv2 with hop
limit one and encrypted gp3 roots.

- `tofu/modules/aws-talos-ondemand-pool` accepts fixed names with zones, one
  EC2 type and sensitive raw MachineConfigs. Existing nodes keep their
  birth AMI, config and architecture and take in-place Talos upgrades.
  For an approved architecture transition, S2 explicitly plans replacement
  of each affected `terraform_data.birth[hostname]` instance. Review the plan
  for the corresponding VM replacements, attachment handoff and retention
  of same-zone EBS volumes. Every worker in a Longhorn pool needs a separate encrypted EBS
  disk declared by stable name. The module returns instances, underlay
  addresses and disk IDs by hostname. A fixed gateway uses the
  control-plane/gateway image profile.
- `tofu/modules/aws-talos-spot-pool` accepts one worker architecture and an
  ordered list of matching EC2 types. The launch template records the
  base64 MachineConfig, and the ASG binds its numeric version. All capacity is
  Spot with price-capacity-optimized allocation and capacity rebalance.
  Declare desired capacity within the fixed bounds or delegate it to an
  autoscaler. Autoscaled alternatives must share the same CPU, memory and
  accelerator shape. Match the MachineConfig's explicit labels and taints
  (via Talos v1.14 `KubeNodeConfig` or legacy `machine.nodeLabels`/`nodeTaints`)
  exactly to the scheduling input, including the Spot capacity label and
  `NoSchedule` taint. Consume `talos-cluster`'s
  `worker_pool_machine_configurations` (or an equivalent shared worker config)
  to preserve each instance's provider-assigned hostname. Omit singleton
  hostnames and leave automatic hostname assignment enabled. Spot pools carry
  stateless workers with disposable roots.

Cluster owns conditional controller composition and permission grants. Run
termination handling on Spot workers and place the optional autoscaler on
stable capacity. Limit its mutations to the selected region and ASGs
bearing both its enablement and exact cluster ownership tags. Autoscaled
ASGs publish the corresponding scheduling labels and taints for
scale-from-zero. Serving pools run at least two cloudflared replicas
targeting the Cilium Gateway Service and pull directly from GHCR and
upstream registries. The modules use no NAT gateway or cloud load balancer.
The local Incus composition needs no AWS configuration. Live AWS
activation requires separate boot, isolation, storage, interruption,
scale-from-zero and serving evidence. Q3 verifies distinct Kubernetes
identities for two simultaneously joined Spot workers.

### OVHcloud, Hetzner Cloud and Contabo Talos modules

Pass a scoped provider configuration, stable pool and node names, an exact
Talos artifact and raw sensitive MachineConfigs keyed by hostname. Existing
nodes retain their birth image and configuration during routine plans.
OVHcloud and Contabo record each node's birth catalog key in
`terraform_data.birth_image`. Plans refuse omission of the key while its
node remains. Restore the omitted entry to recover a routine plan. For
approved retirement, first retire the last consumer while retaining its
image, then review the separate image-deletion plan. Cluster confirms
ownership and consumers across roots before authorizing deletion. Each
Longhorn node on OVHcloud or Hetzner needs a separately
named whole block volume in the node's admitted placement.

- `tofu/modules/ovh-talos-pool` uses OpenStack in `BHS5` for the admitted
  AMD64 flavors. ARM64 awaits regional qualification. Stage the verified
  Talos OpenStack raw image and key its private Glance registration by the
  raw file's SHA-256. Each Nova VM gets raw user data through its config
  drive and uses a Neutron port on the declared network and subnets. The
  port comes with exactly the scoped security group after its rules are
  ready. Cinder volumes follow stable disk names, with each volume in the
  node's declared availability zone.
- `tofu/modules/hcloud-talos-pool` uses a separate Hetzner project scope
  for each admitted cluster. Its native snapshot lookup filters both
  32-character schematic halves, Talos release, architecture and available
  status. Exactly one result must match the pinned snapshot ID. Verify the
  server type's architecture and availability at the selected location,
  attach the firewall at creation
  and attach each dedicated same-location volume without automount. An
  approved architecture change explicitly replaces each affected
  `terraform_data.birth[hostname]` instance and retains its disk.
- `tofu/modules/contabo-talos-pool` admits AMD64 non-PII workers through
  the estate-operator account. Keep its account-wide OAuth credentials
  outside product CI and sibling-tier automation. Register verified
  NoCloud QCOW2 artifacts by SHA-256 through matching content-addressed
  HTTPS URLs. The provider has no independent disk attachment contract.
  Existing VPSs retain their image and user data to avoid reinstalling
  them. Use a new node identity for an approved replacement.

OVHcloud and Hetzner admit KubeSpan UDP 51820 from the declared peers and
use explicit DNS, NTP, HTTPS and KubeSpan egress. OVHcloud can admit a
declared fixed gateway's UDP 41641 listener. Admitted serving pools can use
scoped TCP/UDP 7844 for Cloudflare Tunnel. Contabo supplies the explicit
KubeSpan ingress rule and has no provider egress rules. Keep public SSH,
Kubernetes API and Talos API ports closed in all three. Qualify Talos
underlay policy, both IP families, guarded routes and private access before
live adoption.

Contabo's firewall attaches after VPS creation. Before activation, Phase 4
must verify the Custom Images account add-on, a guard already in effect
before first boot and one configuration path. Qualify actual Talos
NoCloud user-data readback or a separately approved private or
source-restricted Talos maintenance path. With a qualified maintenance
path, S2 applies the config through that path and the VPS receives no
NoCloud data. Contabo's firewall rules never open the maintenance API.
Set `target.account_id` to the provider account identity and
`target.delivery_mode` to `nocloud` or `private-maintenance`. The custom-image
receipt carries its account ID. The first-boot and configuration receipts
each carry the SHA-256 subject published as `activation.subject_sha256`.
The subject binds the pool scope, region, target and selected image.
Cluster authenticates the receipt IDs and checks their actual subjects
before rendering them. Missing evidence reports a held pool with zero
provider resources before commissioning. Stale subjects refuse planning,
and a change to an applied subject or receipt requires explicitly
replacing `terraform_data.qualification` in a reviewed plan. Use new node
identities for a reviewed placement or delivery-mode change.

Cluster owns provider credential binding, approved placement and Phase 4
activation. Local Incus roots remain independent of cloud providers and
credentials.

### Incumbent lifecycle

- **Owned sites.** `keroack/cluster` builds every kubeadm cluster as Incus VMs
  and every development cluster with kind. OpenTofu owns each host's
  infrastructure and each cluster's networks, forwards, VMs and volumes, through
  Infra's modules `tofu/modules/incus-host` and `tofu/modules/incus-cluster`,
  which name nothing of an estate: the consumer's own stack sets the backend, the
  encryption, the pools, the labels and the server settings. A consumer calls a
  module by its path in the pinned Infra, so a module's revision is the consumer's
  Infra gitlink. The operator runs `tofu` on the inputs `keroack/cluster` renders
  from its registry, and a destroy-time provisioner drains a node before OpenTofu
  deletes its VM. Each machine's and each cluster's state is its own, versioned,
  encrypted client-side and kept outside every cluster. The VMs boot a node image
  the CLI builds. Cluster API is not used on owned sites.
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
its schema, allocation, lifecycle (its CLI and its OpenTofu stacks), the node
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
