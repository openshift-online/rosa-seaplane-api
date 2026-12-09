# Plan: IDMS for Zero-Egress Deployments (ROSAENG-65148)

## Context

ROSA HyperFleet V2 needs to support IDMS (ImageDigestMirrorSet) mirroring for
**zero-egress** deployments: customers mirror operator/container images from an
in-VPC ECR registry so no external (e.g. Quay) traffic leaves their VPC, for
regulated environments. The mechanism is `HostedCluster.spec.imageContentSources`
(same as the ECR mirror work already on `main`), but the platform must
**orchestrate operator-image mirror sets**, enforce **zero-egress-specific
protected registries**, and **coordinate with the zero-egress cluster
configuration**.

v1 (`uhc-clusters-service pkg/osd/image_mirror_service.go`) implements
zero-egress operator mirrors behind the `RosaHcpZeroEgressOperatorMirrors`
toggle with `RosaHcpZeroEgressProtectedRegistries`. In v1 the cluster opts in
with a cluster property set at create time: `--properties zero_egress:true`.

User journey (per feature owner): potentially *create a cluster*.

## What this delivery contains

This change builds on ROSAENG-65153 (Day 2 image mirrors), which is **not**
included in this delivery; it is delivered by #731 and must merge first or
co-merge. Without it this branch does not build or test green. The following
are provided by #731, not by this change:

1. **Day 2 image mirrors** (ROSAENG-65153, delivered by #731):
   - Customer Day 2 `image_mirrors` API: create/list/get/patch/delete at
     `/api/v0/clusters/{cluster_id}/image_mirrors[...]`, Ready clusters only,
     immutable id/source, 409 on duplicates.
   - Service-owned image content sources via `SERVICE_IMAGE_CONTENT_SOURCES`
     (operator) and `SERVICE_IMAGE_CONTENT_SOURCES` + `ECR_MIRROR_*`
     (seaplane-api admission collision checks).
   - Operator merges service-owned + customer entries into
     `HostedCluster.spec.imageContentSources` (deterministic, collision-rejecting,
     size-budgeted); platform entries are never persisted on the customer spec.
   - Protected-namespace enforcement for customer mirror entries.

2. **Zero-egress cluster configuration (new in this change)**:
   - Well-known property `spec.properties.zero_egress` (v1 parity with
     `--properties zero_egress:true`), create-only and immutable after create.
   - **Create-time gate (seaplane-api)**: when `zero_egress=true`, the region
     must have platform-configured mirrors (`SERVICE_IMAGE_CONTENT_SOURCES` /
     `ECR_MIRROR_*`); otherwise cluster creation is rejected with a validation
     error (fail closed). Value must parse as a boolean and is canonicalized
     to `true`/`false` on create.
   - **Update-time enforcement (seaplane-api)**: any effective change to the
     `zero_egress` property is rejected, and a non-boolean value is rejected.
     Properties merge key-wise on update, so a stored value cannot be dropped
     by omission; an explicit flip is rejected. All other properties remain
     mutable.
   - **Render-time gate (operator)**: when `zero_egress=true` and no
     platform-owned image content sources are configured, rendering fails
     closed instead of producing a cluster that can never pull images.
   - **Protected-registry enforcement**: registry references in customer
     mirror entries are validated as canonical references, protected namespaces
     are rejected for source references (mirror targets may reference them),
     and customer entries colliding with a platform-managed
     source (service-owned sources and ECR mirror sources) are rejected. The
     customer passthrough `spec.hostedCluster.imageContentSources` is
     service-set and hidden on the public API, so it needs no customer-facing
     validation; platform entries are validated at operator startup
     (`buildServiceImageContentSources`) and at render time
     (`PlatformImageContentSources`).

## Explicitly out of scope / non-goals

- No connectivity or mirror-availability checks.
- No pull-secret / private-registry auth handling (SSM/ESO flow as today).
- No new first-class `zeroEgress` spec field: the v1-compatible property is
  reused deliberately so v1 CLI/Terraform flows keep working. If the product
  team prefers a typed field, this is a follow-up with full codegen.
- No per-cluster toggling of the ECR mirror: platform mirrors remain a
  regional (SSM/ArgoCD) configuration, as deployed in `rosa-seaplane`.
- The v1 E2E [id:84761] `test_rosacli_image_mirror.go` exercises the Day 2
  `image_mirrors` API; its v2 run is out of scope for this change and remains
  marked TBD in the ticket.

## Deployment guide findings (zero-egress cluster runbook)

Reviewed the Google Doc "Deploying a ROSA HCP Cluster Using
rosa-hcp-zero-egress-terraform and rosa CLI". It confirms the v1 flow and maps
onto this implementation as follows:

- v1 zero-egress opt-in is exactly `--properties zero_egress:true` on
  `rosa create cluster` — the same well-known property this change honors,
  which is why the v1-compatible property approach was chosen over a new typed
  field.
- The guide also sets `--properties provision_shard_id:<id>` (e.g.
  88d699d7-... for stage:us-west-2, dc9b9be7-... for production:ap-southeast-1).
  `provision_shard_id` is an OCM provision-shard selector; HyperFleet V2 has
  no customer-facing shard concept (placement goes through Placement /
  ManagementCluster), so it has **no v2 equivalent and is intentionally not
  implemented**. A zero-egress region is identified by its operator
  configuration (`ECR_MIRROR_*` / `SERVICE_IMAGE_CONTENT_SOURCES`), not by a
  cluster property. The v2 API accepts `provision_shard_id` as an inert
  property key since properties are arbitrary strings.
- Prerequisites are infrastructure, not API: VPC with private subnets and
  PrivateLink endpoints, no IGW/NAT, `AmazonEC2ContainerRegistryReadOnly`
  attached to the HCP worker role, private cluster, subnets covering the
  machine/service/pod CIDRs. All are provisioned outside this repo
  (`rosa-hcp-zero-egress-terraform` — a third-party runbook referenced by the
  doc, not an officially maintained manifest set).
- The cluster must be `--private` with STS and a valid subscription; OIDC and
  operator roles are created with the regular `rosa create` flows. Nothing in
  this change affects those paths.
- v1 E2E [id:84761] exercises `rosa image mirror` create/list/edit/delete,
  which maps to the Day 2 `image_mirrors` API delivered by
  ROSAENG-65153 (#731); no zero-egress-specific e2e is wired up here.

## Dependencies (ticket listed TBD)

- Upstream OCP/HyperShift: none beyond existing `imageContentSources` support.
- Cross-feature: ROSAENG-65153 (#731, Day 2 image mirrors) must merge first or
  co-merge; zero-egress ECR mirror
  (`ECR_MIRROR_*`) on `main`.
- AWS/External: zero-egress ECR registry and `ecr-creds-sync` are provisioned
  by `rosa-seaplane-internal`/`rosa-seaplane`; this change does not alter them.
