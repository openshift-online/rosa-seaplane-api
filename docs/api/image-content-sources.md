# Image content sources and Day 2 image mirrors

## Service-owned image content sources

The operator merges service-owned image content sources (IDMS-style
`source` + `mirrors` entries) into every HostedCluster it renders. This is how
platform-managed mirrors, such as the zero-egress ECR redirect, are delivered
to the guest cluster's `spec.imageContentSources`.

### Configuration

| Variable | Default | Description |
| --- | --- | --- |
| `SERVICE_IMAGE_CONTENT_SOURCES` | empty | JSON array of `{source, mirrors}` entries merged into every HostedCluster. |
| `ECR_MIRROR_*` | disabled | Platform ECR mirror entries; see [operator configuration](../operator/configuration.md). |
| `PROTECTED_REPOSITORY_PREFIXES` | built-in list | Comma-separated registry namespaces that customer mirrors must not reference; read by both the API server and the operator. Empty keeps the built-in defaults. |

Example:

```json
[
  {
    "source": "quay.io/openshift-release-dev/ocp-release",
    "mirrors": [
      "123456789012.dkr.ecr.us-east-1.amazonaws.com/ocp-release"
    ]
  }
]
```

### Semantics

- Entries are validated when the operator starts: canonical registry/repository
  references only (wildcard hosts allowed as a leading "*." label; no tags, digests, URLs, or uppercase), at most 255
  entries, at most 255 mirrors per source, and no duplicate sources.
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

| Method | Path | Description |
| --- | --- | --- |
| `POST` | `/api/v0/clusters/{cluster_id}/image_mirrors` | Create a mirror entry (cluster must be `Ready`). |
| `GET` | `/api/v0/clusters/{cluster_id}/image_mirrors` | List mirror entries (sorted by `id`). |
| `GET` | `/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}` | Get one entry. |
| `PATCH` | `/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}` | Replace the entry's `mirrors` list. |
| `DELETE` | `/api/v0/clusters/{cluster_id}/image_mirrors/{mirror_id}` | Delete the entry. |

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
- `mirrors` must contain at least one registry repository; PATCH replaces the
  list wholesale.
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
