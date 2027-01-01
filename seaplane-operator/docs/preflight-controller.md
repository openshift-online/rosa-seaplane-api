# Preflight Controller

## Scope

The initial preflight validates two things for a Cluster:

1. An installer-role association exists for the Cluster's AWS account and
   environment, and its role ARN and configuration revision are valid.
2. The operator can assume that installer role through the regional jump role,
   using the Cluster account ID as the customer-role `ExternalId`.

The association and role-assumption results are reported independently. Both
checks are `Observe` by default, so this POC reports results without gating
Cluster creation. This implementation does not add a condition to
`Cluster.status.conditions`; it reports one aggregate condition and the
per-check result list in `Cluster.status.preflight`.

## Resource ownership and lifecycle

`ClusterReconciler` creates one internal `PreflightResource` after the Cluster
has a UID and its hosted-cluster name is initialized. Its controller owner
reference and target reference bind it to the exact Cluster UID, namespace,
name, and generation. It is named after its Cluster and labeled with the
Cluster UID. The resource spec records the account ID, owner-resolved
installer-role association snapshot, policy, and configuration fingerprint.
Per-check results and internal execution timestamps are stored in its status.

`PreflightResourceReconciler` watches these resources independently from the
Cluster reconciliation flow. The Cluster owner watches result changes on its
owned PreflightResource; timestamp-only status updates do not requeue the
Cluster. During finalizer cleanup, the Cluster controller deletes all
PreflightResources labeled with that Cluster UID, including legacy-named POC
children.

The type is registered with the operator's SeaplaneDB-backed manager under
`operator.seaplane.io/v1alpha1`. It is not an API-group CRD, customer REST
resource, public OpenAPI type, or generated SDK resource.

## Asynchronous execution

The reconciler persists `Running` status and starts the runner in a separate
goroutine. The goroutine uses the manager lifetime context and a bounded run
timeout. It uses only the target and account-access inputs in the child spec;
it does not reread the Cluster or DynamoDB association. Completion writes status
only if the PreflightResource UID, generation, input fingerprint, and stored
attempt still match. During shard handoff, two pods can start checks for the
same resource, but a superseded worker cannot overwrite its successor's result.

Spec-generation updates trigger child reconciliation; status-only updates are
filtered so the controller does not rerun from its own status writes. The
current POC runs both checks together and retries an unsuccessful run after the
configured fixed retry interval; per-check retry and health intervals are not
implemented yet. The Cluster's five-minute requeue is a fallback for owner-side input refresh;
PreflightResource result changes wake the Cluster through its owned-resource
watch. A successful result remains reusable across operator restarts while its
input fingerprint and observed generations still match. Successful periodic
health-check scheduling is not implemented yet.

Before the first ApplyDesire, every blocking check must pass for the same
in-memory Cluster and resolved inputs used to render. The controller persists
`status.preflight.initialAdmissionGranted` before submitting ApplyDesires. That
marker is one-time: later input changes or failed checks update status but do
not block subsequent updates. Existing Clusters already in `Provisioning` or
`Ready`, or with an existing `Synced` condition, are initialized as already
admitted.

There is no concurrency throttle in this initial implementation. Different
Clusters can start preflight goroutines concurrently; `max-concurrent-reconciles`
limits reconcile calls, not the lifetime of the goroutines they start. Add a
shared admission limiter before enabling checks with significant AWS cost or
write side effects.

## Checks and status

Each public entry in `Cluster.status.preflight.checks` contains only `name`,
`result`, `reason`, and sanitized `message`. The public block also contains one
aggregate `condition` of type `Preflight` and the initial-admission marker.
Run/check timestamps and execution phase remain on the internal
PreflightResource, not the Cluster.

| Check                      | Successful result                                                                                              | Failure examples                                             |
| -------------------------- | -------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------ |
| `InstallerRoleAssociation` | A current association matches the account, environment, derived role ARN, and approved configuration revision. | Missing, corrupt, stale, or unreadable association.          |
| `AssumeInstallerRole`      | The operator completes both STS role assumptions.                                                              | Jump/customer-role access denied or a transient STS failure. |

The internal `PreflightResource.status.phase` is `Succeeded` when all checks
pass, `Failed` when a check reports an actionable false result, and `Retrying`
when a check is indeterminate. If the association is invalid, the
role-assumption check is `Unknown` with `AssociationUnavailable`; it is not
attempted.

The policy is configuration, not a check result: each `spec.policy.checks`
entry names a check and sets `gateMode` to `Observe` or `Block`. `Observe`
keeps the result visible but does not hold initial admission; `Block` requires a
passing result for initial admission. The current code-defined check set
defaults to `Observe`. TODO: externalize the check catalog and per-check
`gateMode` settings to operator configuration; future checks may independently
be `Block`. Blocking checks fail closed when their result is missing, stale,
false, or unknown.

## Shared configuration and AWS access

The operator chart requires `installerRole.environmentId`, `installerRole.jumpRoleArn`,
`installerRole.accountAccess.tableArn`, and `installerRole.accountAccess.tableRegion`
at render time. The operator mounts the same installer-role YAML configuration shape
used by the platform API through `INSTALLER_ROLE_CONFIG_FILE`. Both components
consume the `seaplane-common` module for strict configuration validation,
association validation/revision calculation, and the two-hop STS role-assumption
flow. The Cluster owner reads and snapshots the DynamoDB association; the
preflight worker uses only that persisted snapshot. The operator does not depend
on the platform API module.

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
