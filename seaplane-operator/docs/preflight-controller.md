# Preflight Controller

## Scope

The initial preflight validates two things for a Cluster:

1. An installer-role association exists for the Cluster's AWS account and
   environment, and its role ARN and configuration revision are valid.
2. The operator can assume that installer role through the regional jump role,
   using the Cluster account ID as the customer-role `ExternalId`.

The association and role-assumption results are reported independently. Both
checks block HyperShift resource rendering in the initial policy. This
implementation does not run network checks or write preflight conditions to
`Cluster.status.conditions`. It mirrors the current phase and check results to
the `Cluster.status.preflight` summary block.

## Resource ownership and lifecycle

`ClusterReconciler` creates one internal `PreflightResource` after the Cluster
has a UID and its hosted-cluster name is initialized. Its controller owner
reference and target reference bind it to the exact Cluster UID, namespace,
name, and generation. The resource also records the account ID. The deterministic
resource name is derived from the Cluster UID. The desired per-check blocking
policy is stored in `spec.policy`; the check results and their observed resource
and Cluster generations, plus the configuration fingerprint actually used, are
stored in `status`.

`PreflightResourceReconciler` watches these resources independently from the
Cluster reconciliation flow. On Cluster deletion, `ClusterReconciler` removes
the associated preflight resource before continuing its normal cleanup.

The type is registered with the operator's SeaplaneDB-backed manager under
`operator.seaplane.io/v1alpha1`. It is not an API-group CRD, customer REST
resource, public OpenAPI type, or generated SDK resource.

## Asynchronous execution

The reconciler persists `Running` status and starts the runner in a separate
goroutine. The goroutine uses the manager lifetime context and a bounded run
timeout. Completion writes status only if the PreflightResource and its target
Cluster still match the run's inputs and the stored `Running` status still names
that attempt. During shard handoff, two pods can start checks for the same
resource, but a superseded worker cannot overwrite its successor's result.

Status-only updates are filtered from the preflight controller's watch, avoiding
an immediate rerun from its own status write. A retry is scheduled after the
configured retry interval for failed or indeterminate results. While waiting,
Cluster reconciliation rechecks the owned resource every five seconds and does
not render HyperShift resources until every blocking check passes for the
current resource and target generations. A successful result is reused for the
same target, policy, and configuration fingerprint within one operator process.
After a restart, previous results are shown as `Pending` and cannot satisfy
the gate until the current process rechecks the resource.

There is no concurrency throttle in this initial implementation. Different
Clusters can start preflight goroutines concurrently; `max-concurrent-reconciles`
limits reconcile calls, not the lifetime of the goroutines they start. Add a
shared admission limiter before enabling checks with significant AWS cost or
write side effects.

## Checks and status

Each entry in `status.checks` contains a check name, condition status, reason,
sanitized message, and last-check time:

| Check | Successful result | Failure examples |
| --- | --- | --- |
| `InstallerRoleAssociation` | A current association matches the account, environment, derived role ARN, and approved configuration revision. | Missing, corrupt, stale, or unreadable association. |
| `AssumeInstallerRole` | The operator completes both STS role assumptions. | Jump/customer-role access denied or a transient STS failure. |

`status.phase` is `Succeeded` when all checks pass, `Failed` when a check
reports an actionable false result, and `Retrying` when a check is indeterminate.
If the association is invalid, the role-assumption check is `Unknown` with
`AssociationUnavailable`; it is not attempted.

The policy is configuration, not a check result: each `spec.policy.checks`
entry names a check and sets `blocking`. The default policy marks both initial
checks blocking. Cluster reconciliation evaluates the policy against status and
fails closed when a blocking result is missing, stale, false, or unknown.
Future checks can be explicitly configured as non-blocking; they remain
observable in status but do not hold provisioning.
`status.phase` summarizes the entire check run; the Cluster provisioning gate
uses the per-check policy and outcomes, not the overall phase.

## Shared configuration and AWS access

The operator chart requires `installerRole.environmentId`, `installerRole.jumpRoleArn`,
`installerRole.accountAccess.tableArn`, and `installerRole.accountAccess.tableRegion`
at render time. The operator mounts the same installer-role YAML configuration shape
used by the platform API through `INSTALLER_ROLE_CONFIG_FILE`. Both components consume the
`seaplane-common` module for strict configuration validation, association
validation/revision calculation, DynamoDB association reads, and the two-hop
STS role-assumption flow. The operator does not depend on the platform API
module.

The operator workload role needs `dynamodb:GetItem` on the configured
association table and `sts:AssumeRole` on the regional installer jump role. The
jump role trusts both the platform API workload role and the operator workload
role. Its existing policy permits the second hop to customer installer roles;
that hop uses the owning account ID as `ExternalId`. When the table is in a
different account, its resource policy must also allow the operator role.

## Related implementation

- `internal/preflight`: internal PreflightResource, shared configuration, and
  association/assumption runner.
- `internal/controller/preflight_controller.go`: asynchronous status reconciler.
- `internal/controller/cluster_controller.go`: creates and deletes the
  Cluster-owned PreflightResource.
- `../docs/cluster-controller.md`: Cluster lifecycle and preflight timing.
