# Two-environment service promotion

A service repository builds its images and holds no deployment. Its product platform
holds each tier's prerequisite and workload sources. `keroack/cluster` validates the
sources, applies the prerequisites and renders the tenant's `AppProject`, workload
Applications and Promoter objects
([Platform repository](cluster-architecture.md#platform-repository)). Each named
artifact is built once, and every environment runs the same image set.
[`container-builds.md`](container-builds.md) describes how CI builds that artifact and
hands it to the estate's publisher. [`cluster-architecture.md`](cluster-architecture.md) describes the
target cluster topology this contract runs on.

## Product-owned desired state

`keroack/cluster`'s contract gives each tier separate prerequisite and workload roots.
The prerequisite root is `deploy/overlays/<tier>`, and the DRY workload root is
`deploy/workloads/<tier>`. The workload sources name the services' published images
each environment runs. They add environment identity and configuration and never
select, transform or rebuild an image. Promotion carries one DRY revision, and so
one image set, from development to production.

The management cluster provides shared Argo CD control for development and
production. Today's active path reconciles `development` directly through shared
Argo CD (with Source Hydrator where qualified); full multi-tier GitOps Promoter
rollout and promotion across environment branch pairs remains deferred until
cloud production activation or future re-introduction of a staging tier. Once
activated, Argo CD manages hydration for each environment's branch pair.
The ephemeral development cluster runs no Argo CD and holds no repository credential.
The branches belong to the product platform.

| Environment | DRY path at the locked commit  | Proposed branch                | Active branch             | Sync path         |
| ----------- | ------------------------------ | ------------------------------ | ------------------------- | ----------------- |
| Development | `deploy/workloads/development` | `environment/development-next` | `environment/development` | `deploy/hydrated` |
| Production  | `deploy/workloads/production`  | `environment/production-next`  | `environment/production`  | `deploy/hydrated` |

Hydration reads the Platform commit recorded in the lock and writes only `deploy/hydrated`. Keep
`service.cilium.io/*` annotations only in production-family overlays: the shared
namespace and Service names would otherwise combine development and production
endpoints across a cluster mesh.

`keroack/cluster` renders one workload `Application` per product and tier from the
estate lock. It runs in its product tenant's `AppProject`, which `keroack/cluster`
generates from the product's declaration. The development Application targets
the development cluster's secret, under the name the tenant's destinations give
it, instead of the in-cluster destination.
`keroack/cluster` creates each namespace before its Application, including every
physical recreation of development. Applications do not create namespaces, and the
tenants' AppProjects grant no cluster-scoped resource permissions.

## Management plane

A separate self-hosted management cluster runs Argo CD and GitOps Promoter, highly
available once its site has three machines for three control planes, and on one
control plane and one worker until then
([cluster inventory](cluster-architecture.md#cluster-inventory)).
`keroack/cluster` renders each product's Promoter objects:

- one `GitRepository` describing the canonical product platform repository;
- one ordered `PromotionStrategy`; and
- an `ArgoCDCommitStatus` for each tier's Application and a
  `DependentsSuccessfulCommitStatus` ordering gate.

Scope health status keys to the product and tier and ordering keys to the product.
The ordering gate references the strategy in the same namespace. Promoter (0.39 on)
uses the strategy's `orderCommitStatusRef` to inject the gate's key into each environment's
proposed checks. The strategy lists each tier's health key in its `activeCommitStatuses`.
With no environment declaring `dependsOn`, the order is the strategy's environment list.

Promoter reads both environment Application health statuses on the management cluster.
For Application status, its identity is restricted to `get`, `list`, and `watch`
on the resources it needs. A missing or unreachable cluster must block
promotion. Development teardown removes only the development cluster's secret, never
the development `Application`; while the cluster is absent the Application reports
`Unknown`, its health check cannot succeed, and promotion stalls. That stall window is
the intended fail-closed behavior.
Destination resolution also blocks development hydration while the Secret is
absent; reconnection must precede waiting for a new development revision.

Promotion order and approval are fixed:

1. Development merges automatically, then its Application applies the revision;
   that revision's health gates production.
2. Production advances only after development is healthy for that source revision
   and a human approves merging its proposed-branch pull request.

Each environment hydrates the locked source independently. Promoter can open its proposed
pull request before the preceding environment is healthy. The current proposal must pass
its health and ordering gates before any merge. Use required status checks where available.
Without paid branch protection, an authorized writer verifies the proposal and its
trusted health and ordering evidence, then requests Promoter's merge. Restrict writes
of `spec.state: merged` on the Promoter `PullRequest` to that identity.
Promoter 0.45.3 separates
[proposal creation from merge gating](https://github.com/argoproj-labs/gitops-promoter/blob/da1897e42967bdd890b3cc3490c7288f92951c97/internal/controller/changetransferpolicy_controller.go).

Promoter advances the latest DRY commit; it does not promise to queue every
intermediate commit. The public Promoter webhook is disabled initially. Polling is
the trigger until signature verification is implemented and separately reviewed.

## Cluster-owned resources and secrets

The following are `keroack/cluster`'s, outside every product platform and service
repository:

- workload Applications and Promoter objects;
- the product tenants' `AppProject`s;
- namespaces, provisioned before their Applications;
- GitHub App material, registry credentials, and repository pull/write secrets;
- `ClusterScmProvider` resources;
- remote kubeconfigs; and
- installation/configuration of management-plane Argo CD and GitOps Promoter.

References to the platform-owned SCM provider are allowed; provider resources
remain platform-owned. No secret value is committed. Do not add `manifest-generate-paths`. Pin every
Kustomize remote input and use one textually identical canonical repository URL in
all controllers and resources.

Prohibit direct human writes to `environment/*`, retain all `*-next` branches, and
authorize only the correct Argo CD or Promoter identity for each branch pair.
Run the product's CI, which validates and renders the declaration with `keroack/cluster`'s
CLI, on every pull request to `main`. When branch protection is available, protect the
product platform's `environment/*` and require that CI.

Each active environment branch must have a distinct commit OID, including during
initialization and recovery. Hydrator initializes each active branch with an
orphan commit and writes the proposed branches. Promoter matches health statuses
by key and hydrated commit OID. Pointing multiple active branches at one OID
makes those statuses ambiguous. The environments still share the same DRY source
revision and image set.

For a tier's first proposal, the estate lists the active branch, proposal branch
and Hydrator notes ref once. It refuses admission if any fetched ref differs from
the listing. It requires the active head to have the empty tree and no parent,
the proposal to descend from that head, and the note on the exact proposal
commit to name the locked Platform commit. The estate records the metadata file
for audit only. Admission binds the repository and the active, proposal and
notes OIDs. The final write compares that tuple again.

## Rollout gate

`keroack/cluster`'s lock pins the [Argo CD](https://github.com/argoproj/argo-cd/releases)
and [GitOps Promoter](https://github.com/argoproj-labs/gitops-promoter/releases) releases the
estate runs. Source Hydrator is Beta in Argo CD 3.5; explicitly enable
the feature and restart affected controllers as required by the
[Hydrator configuration](https://argo-cd.readthedocs.io/en/stable/user-guide/source-hydrator/).
Promoter remains experimental. Pin upgrades do not qualify existing external
clusters; rollout remains fail-closed, reversible, and gated on actual evidence.
Follow the
[upstream upgrade contract](https://gitops-promoter.readthedocs.io/en/latest/upgrading/)
and qualify on disposable clusters first.

Before production use, run a pilot against the management cluster and disposable
development and production clusters. Exercise:

- hydration and the one-image-set invariant;
- automatic development merge;
- health gating and manual production approval;
- controller replacement and platform-fenced management-node recovery;
- missing-cluster fail-closed behavior;
- rollback to a previously hydrated revision; and
- controller credential rotation.

Record the versions, commits, observed Application status, and recovery time for
each case. Disable the controllers and return branch protection to its prior state if
any invariant fails.

## Audited break glass

Break glass may only merge an **existing** proposed pull request for an artifact that
CI already built and identified by immutable digest. It must never rebuild, retag,
substitute, or edit an artifact.

1. Declare the incident and record the product, service, environment, immutable
   digest, DRY commit, proposed branch, active branch, pull request, reason, operator,
   and approver.
2. Confirm the pull request is the controller-created `*-next` to active-environment
   proposal, targets the intended environment, contains only expected hydrated
   output, and references the already-built digest.
3. Confirm the preceding environment's last known health evidence. If the proposal
   does not exist or its digest cannot be verified, stop; break glass cannot create a
   substitute promotion.
4. Use the approved break-glass identity to manually merge that existing pull
   request. Do not push directly to either branch and do not disable force-push or
   deletion protections.
5. Observe Argo CD synchronization and verify the running image digest is byte-for-
   byte identical to the recorded digest. If synchronization or health fails, use the
   documented immutable rollback; do not rebuild.
6. Restore normal identity access, attach merge and deployment evidence to the
   incident, and review every bypass after recovery.

This procedure accelerates approval of an artifact already in the promotion path; it
does not bypass build provenance or the build-once contract.
