# Image content sources and Day 2 image mirrors

## Service-owned image content sources

The operator merges service-owned image content sources (IDMS-style
`source` + `mirrors` entries) into every HostedCluster it renders. This is how
platform-managed mirrors, such as the zero-egress ECR redirect, are delivered
to the guest cluster's `spec.imageContentSources`.

### Configuration

| Variable                        | Default       | Description                                                                                                                                                    |
| ------------------------------- | ------------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| `SERVICE_IMAGE_CONTENT_SOURCES` | empty         | JSON array of `{source, mirrors}` entries merged into every HostedCluster.                                                                                     |
| `ECR_MIRROR_*`                  | disabled      | Platform ECR mirror entries; see [operator configuration](../operator/configuration.md).                                                                       |
| `PROTECTED_REPOSITORY_PREFIXES` | built-in list | Comma-separated registry namespaces that customer mirrors must not reference; read by both the API server and the operator. Empty keeps the built-in defaults. |

Example:

```json
[
  {
    "source": "quay.io/openshift-release-dev/ocp-release",
    "mirrors": ["123456789012.dkr.ecr.us-east-1.amazonaws.com/ocp-release"]
  }
]
```

### Semantics

- Entries are validated when the operator starts: canonical registry/repository
  references only (a leading "*." wildcard host is allowed in sources only;
  mirrors must be concrete repositories with no wildcards; no tags, digests,
  URLs, or uppercase), at most 255 entries, at most 255 mirrors per source,
  and no duplicate sources.
- ECR mirror entries and `SERVICE_IMAGE_CONTENT_SOURCES` are combined,
  de-duplicated by source (duplicates are an error), and sorted by `source`
  before being written to `HostedCluster.spec.imageContentSources`.
- Service entries are never persisted in the customer-controlled Cluster spec,
  so a customer update cannot remove them.

## Day 2 image mirrors (IDMS)

ROSA HCP clusters can redirect image pulls by digest using ImageDigestMirrorSet
(IDMS) entries. HyperFleet exposes this as a Day 2 resource scoped to a cluster:

```
/api/v0/clusters/{cluster_id}/image_mirrors
/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}
```

### Endpoints

| Method   | Path                                                      | Description                                      |
| -------- | --------------------------------------------------------- | ------------------------------------------------ |
| `POST`   | `/api/v0/clusters/{cluster_id}/image_mirrors`             | Create a mirror entry (cluster must be `Ready`). |
| `GET`    | `/api/v0/clusters/{cluster_id}/image_mirrors`             | List mirror entries (sorted by `id`).            |
| `GET`    | `/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}` | Get one entry.                                   |
| `PATCH`  | `/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}` | Replace the entry's `mirrors` list.              |
| `DELETE` | `/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}` | Delete the entry.                                |

### Payload

```json
{
  "id": "corp-registry",
  "type": "digest",
  "source": "registry.example.com/team",
  "mirrors": ["mirror.corp.com/team", "backup.corp.com/team"]
}
```

### Semantics

- Day 2 only: create/update/delete require the cluster to be in `Ready`.
- `id` must be unique per cluster, lowercase alphanumeric/hyphens, max 63
  characters, and is immutable.
- `source` must be unique per cluster, is immutable, and is validated as a
  registry repository reference (wildcard hosts such as `*.example.com` are
  accepted; tags, digests, URLs, uppercase, and whitespace are rejected).
- `type` currently only supports `digest` (default).
- `mirrors` must contain at least one registry repository (wildcard hosts are
  not allowed in mirrors; the leading `*.` wildcard is valid only in the
  source); PATCH replaces the list wholesale.
- Sources matching protected namespaces are rejected to protect entitled
  builds and zero-egress entries. The built-in list is
  `quay.io/openshift-release-dev/ocp-v4.0-art-dev`,
  `quay.io/openshift-release-dev/ocp-release`, `quay.io/app-sre`,
  `registry.redhat.io`, and `registry.access.redhat.com`; it can be overridden
  with `PROTECTED_REPOSITORY_PREFIXES` on both the API server and the operator
  (an override replaces the whole list).
- Every effective change rewrites `HostedCluster.spec.imageContentSources` and
  triggers a rollout of all NodePools in the cluster.
- Entries are persisted on the Cluster as service-set state and merged by the
  operator with the platform ECR mirror and `SERVICE_IMAGE_CONTENT_SOURCES`
  entries; customers cannot remove service-owned entries.

### Operational note

Adding or growing `SERVICE_IMAGE_CONTENT_SOURCES` or ECR mirror sources changes
the effective list for every cluster. Each cluster must still fit within
`MaxSerializedBytes` (200 KiB); the operator fails closed per cluster if it does
not, so service-entry changes should be capacity-checked before platform-wide
rollout.

### Non-goals

- No connectivity or mirror-availability checks.
- No validation against cluster allowed/blocked registry policy; OpenShift
  enforces that at pull time.
- No pull-secret or private-registry authentication handling.

## Zero-egress clusters (ROSAENG-65148)

A cluster is marked as running in a zero-egress VPC with the well-known
`zero_egress` property on the cluster spec:

```json
{
  "spec": {
    "properties": {
      "zero_egress": "true"
    }
  }
}
```

This mirrors v1's `rosa create cluster --properties zero_egress:true`. The
property is **create-only**: the platform rejects any effective change to it
after creation, because toggling it would strand the cluster's image pulls.
The value must parse as a boolean and is canonicalized to `true`/`false` on
create. All other properties remain mutable.

### Create-time gate (seaplane-api)

When `zero_egress` is `true`, the region must have platform-configured image
mirrors (`SERVICE_IMAGE_CONTENT_SOURCES` and/or `ECR_MIRROR_*`). If it does
not, cluster creation is rejected with a validation error — the platform fails
closed rather than create a cluster that can never pull its images.

### Enforcement on writes

- **Update**: any effective change to `zero_egress` (including a flipped value)
  is rejected with `422` (`spec.properties.zero_egress`). Other properties
  remain mutable.
- **Customer mirror entries** (the Day 2 `image_mirrors` API) are validated as
  canonical registry/repository references (a leading `*.` wildcard host is
  allowed in sources only; mirrors must be concrete repositories with no
  wildcards; no tags, digests, URLs, uppercase, or whitespace), protected
  namespaces rejected for source references (protected namespaces may be mirror
  targets), collisions with platform-managed sources rejected, and mirrors
  must differ from source. The customer passthrough
  `spec.hostedCluster.imageContentSources` is service-set and not part of the
  public API, so customers cannot write it directly.

### Render-time gate (seaplane-operator)

When the stored cluster sets `zero_egress=true` and no platform-owned image
content sources are configured (`ECR_MIRROR_*` disabled and
`SERVICE_IMAGE_CONTENT_SOURCES` empty), the operator fails rendering for that
cluster with an explicit error instead of producing an unpullable
`HostedCluster`. The deletion path ignores the zero-egress marker and platform
mirror configuration so cleanup can never be blocked by this gate.

### Deploying a zero-egress cluster

The following command is the v1 CLI flow — it does not target the V2 API. The
`--seaplane` selector that routes `rosa` to the V2 API is not wired yet (see
`docs/api/v2-sdk-rosa-integration.md`), so create V2 zero-egress clusters
through the V2 API with the `zero_egress` property shown earlier in this
section:

```bash
rosa create cluster --cluster-name=<name> \
  --sts --mode auto --oidc-config-id=<oidc-id> \
  --hosted-cp --private \
  --properties zero_egress:true ...
```

Prerequisites are infrastructure, not API surface: a VPC with private subnets
and PrivateLink endpoints (no IGW/NAT), `AmazonEC2ContainerRegistryReadOnly`
attached to the HCP worker role, and a regional operator configured with the
zero-egress ECR mirror (`ECR_MIRROR_*` / `SERVICE_IMAGE_CONTENT_SOURCES`).
The regional API needs the same mirror sources in its own chart values:
`app.serviceImageContentSources`, or `app.ecrMirror` with `enabled: true` and
its `ECR_MIRROR_*` fields. Without them, the API rejects zero-egress cluster
creation.
Regions without platform mirrors configured reject zero-egress cluster creation.

Note: `provision_shard_id` (used in the v1 runbook) is an OCM provision-shard
selector with no HyperFleet V2 equivalent — V2 routes clusters through the
placement controller, and the zero-egress capability comes from the region's
operator configuration. The key is accepted by the API as inert metadata.

### Non-goals

- No per-cluster opt-out of platform mirrors: platform mirrors remain a
  regional configuration (SSM/ArgoCD), not a cluster spec field.
- No new first-class `zeroEgress` spec field; the v1-compatible property is
  reused deliberately.
- No `provision_shard_id` handling; see above.
