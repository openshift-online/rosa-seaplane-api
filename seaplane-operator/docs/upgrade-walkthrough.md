# One cluster, one Z upgrade

For an incident involving a bad release, follow the [SRE containment and rollback procedure](upgrade-incident-sop.md).

Run the happy path from `seaplane-operator` with Podman running.

```bash
go -C test test -race -count=1 -v . -ginkgo.focus 'single-cluster upgrade walkthrough'
```

The `Walkthrough` report prints the inputs, the actual Postgres Channel row before and after the bump, the desired image, the running version, and the upgrade conditions. The test runs the real Platform API create handler and operator controllers against Postgres and DynamoDB Local. It serves Cincinnati from a fixture and simulates HostedCluster feedback with a test clock. [Fixture](../test/testdata/single-cluster-upgrade.json) · [Test](../test/single_cluster_upgrade_test.go)

## The run

1. **Load the inputs.** GitOps selects `stable-4.20` with a Z offset and day offset of zero. Cincinnati lists `4.20.13`. The CI fixture records passing results for both payloads.
2. **Read the Channel row.** The Channel controller publishes `4.20.13` as the default. The row below shows the `spec` and `status` columns with abbreviated pullspecs.

   ```yaml
   name: stable-4.20
   spec: {}
   status:
     default: { version: 4.20.13, image: ocp-release:4.20.13 }
     releases:
       - { version: 4.20.13, image: ocp-release:4.20.13 }
   ```

3. **Create the cluster.** The create request sets `spec.channel: stable-4.20` and leaves the image unset. The API reads the default and sets `spec.hostedCluster.release.image` to the `4.20.13` pullspec. The simulator completes the install and the controller reports `status.version: 4.20.13`.
4. **Publish a new Z.** Cincinnati adds `4.20.14`. GitOps stays the same. The same Channel row now has `4.20.14` in `status.default` and both entries in `status.releases`. The cluster is still on `4.20.13`.

   ```diff
   status:
   -  default: {version: 4.20.13, image: ocp-release:4.20.13}
   +  default: {version: 4.20.14, image: ocp-release:4.20.14}
      releases:
        - {version: 4.20.13, image: ocp-release:4.20.13}
   +    - {version: 4.20.14, image: ocp-release:4.20.14}
   ```

5. **Schedule the upgrade.** The Upgrade controller sees `4.20.13` behind the default, reserves a slot on the management cluster, and records `TargetedForUpgrade` for `4.20.14`.
6. **Send the new image.** The scheduler writes the new `spec.hostedCluster.release.image`. The Cluster controller sends it through DynamoDB. The newest HostedCluster `status.controlPlaneVersion.history` entry is `Partial` while the running version still shows `4.20.13`.
7. **Observe completion.** HyperShift reports the control plane `Completed` on `4.20.14`. The Cluster controller updates `status.version`. The scheduler records `UpgradeSuccessful` once the HostedCluster is available and healthy. The guest Cluster Version Operator can still be rolling out worker components.
8. **Finish the soak.** After one minute on the test clock, the scheduler records `UpgradeSuccessfulSoak`. The cluster is `Ready` on `4.20.14`, available, and healthy.

| Checkpoint          | Desired image | Running version | Upgrade conditions present         |
| ------------------- | ------------- | --------------- | ---------------------------------- |
| Installed           | `4.20.13`     | `4.20.13`       | None                               |
| Upgrade in progress | `4.20.14`     | `4.20.13`       | `TargetedForUpgrade`               |
| Completed           | `4.20.14`     | `4.20.14`       | Above plus `UpgradeSuccessful`     |
| Soaked              | `4.20.14`     | `4.20.14`       | Above plus `UpgradeSuccessfulSoak` |

## Upgrade slots per management cluster

The Helm value `upgrades.maxConcurrent` sets the number of simultaneous upgrades on each management cluster. At the default of one, a stalled upgrade on `mc01` blocks the next upgrade on `mc01` while `mc02` can still admit one. A pin can replace the target in the same slot.

The scheduler waits for placement before admission. Each pass reads the regional fleet to order the queue and find reservations whose cluster UID has disappeared. Each reservation records its management cluster so cleanup can release the correct slot after deletion.

If the scheduler cannot save the queue status for a pin or an EUS continuation, it pauses new admissions on that management cluster for the rest of the pass. It retries from fresh cluster data on the next pass. Existing upgrades and other management clusters continue.

If two enabled channels list different images for a pinned version, the active upgrade continues and the scheduler sets `seaplane_cluster_upgrade_pin_unknown` to 1. Once a new pin resolves to a single image, the scheduler can apply it without another request, reusing the slot if the upgrade is still active.

If the active attempt already holds that pin, a catalog change to a different digest for the same version leaves the in-flight target intact. After soak, the pin can trigger another attempt for the new digest. Escalate unexpected digest changes to the release owner and verify the approved image before relying on the version label.

## Accepted risks

### A history write failure can delay slot cleanup

The scheduler saves each upgrade start before releasing a deleted cluster's slot. If the history row is unreadable or cannot be written, the scheduler reports the error and retries. The claim can block new upgrades on that management cluster until storage recovers or the row is repaired. Releasing it first could lose the only record of the start and undercount upgrades.

### A node pool can appear after the worker version check

Before reserving a minor upgrade, the scheduler checks the versions of the cluster's current node pools. A pool created after that check can have an unknown or incompatible version when the control plane starts moving. The same gap exists if an interrupted delivery resumes from a stored reservation. Creating a pool and reserving an upgrade are independent writes.

Avoid adding pools during a minor move. If the operations overlap, check the new pool's actual worker version against the target minor before proceeding with another leg. Preventing the race requires coordinating pool creation with upgrade admission.

### An automatic upgrade can start after upgrades are disabled

The scheduler reserves a slot and records `TargetedForUpgrade` in separate writes. If a customer sets `spec.disableUpgrades` after the scheduler selects a cluster, the scheduler can still reserve a slot. The status write can then fail because the cluster changed. On the next pass, the scheduler can use the saved reservation to start that upgrade even though automatic upgrades are disabled.

When checking whether the disable took effect, inspect both the slot reservation and the desired release image. An absent `TargetedForUpgrade` condition alone does not rule out a pending upgrade. An upgrade already in progress continues, and explicit pins remain available.

### Returning to a prior version can start the soak early

The scheduler records target times to the second. Suppose a cluster completes `4.20.13`, targets `4.20.14`, and receives a pin back to `4.20.13` within the same second. The old completion and the new target can have identical timestamps. The scheduler can then count the earlier health report as success and start the soak before kube-applier confirms the new desired configuration. This can release the slot too early.

When investigating a rapid pin change, compare `status.completedRelease.appliedClusterGeneration` with `metadata.generation`. If the first value is missing or older, cluster status lacks confirmation that kube-applier applied the current configuration.

### A scheduler can deliver a superseded target

This race requires concurrent schedulers. The [operator manager](../cmd/manager/main.go) currently starts the regional scheduler only on replica zero.

The regional reservation and the Cluster image are separate writes. One scheduler can check its reservation for `4.20.14` just before another scheduler replaces it with a pin to `4.20.15`. Updating the reservation leaves the Cluster resource version unchanged, so the first scheduler can still write `4.20.14`. The control plane can begin that intermediate upgrade before the next reconciliation delivers the pin.

Compare the reservation, `status.upgrade.target` and `spec.hostedCluster.release.image` when investigating an unexpected intermediate release. Preventing this race requires a way for reservation replacement to invalidate an outstanding image write.

### A confirmed pin-back can still reuse old control-plane health

Even when the timestamps differ and kube-applier confirms the new HostedCluster generation, the underlying HostedControlPlane can still be applying `4.20.14`. A pin back to `4.20.13` can surface the previous healthy completion for `4.20.13` before the control plane reconciles the change. The scheduler may start the soak and free the slot early.

Returning to a previous patch during an upgrade requires the same [rollback approval and verification](upgrade-incident-sop.md#3-obtain-approval-before-changing-a-target) as returning after completion. Kube-applier confirms the HostedCluster write. Control-plane convergence can happen later.

### Replacing a HostedCluster can leave stale feedback

If a HostedCluster is recreated under the same Seaplane Cluster, the operator can keep reporting the previous control plane's version and health in two cases.

- The two HostedClusters have different UIDs but the same creation timestamp down to the second. The operator cannot tell which UID is newer.
- During rollout, the Cluster has no `status.hostedClusterObservation` yet. The replacement's generation can be lower than the generation recorded in the previous `Available` condition.

The operator marks the retained completion unhealthy when it cannot identify which control plane is current. This stops the scheduler from counting that evidence toward success or soak. A delayed report from an older generation of the same known UID leaves current health intact.

The operator still recognizes the last accepted UID. After a same-second replacement, another report from that UID at its recorded generation can restore the old health and let a soak finish. The ambiguity check alone cannot prove which control plane is live.

The apply acknowledgement also lacks a HostedCluster UID. A replacement can reuse the previous generation number, so an acknowledgement for the replacement can be paired with an older health report during pin-back.

Compare the live HostedCluster UID, creation time and generation with `status.hostedClusterObservation` and the Cluster's `Available` condition. If they disagree, verify the live control-plane release and health with the management cluster owner before relying on the reported soak or approving a rollback.

### A transient read failure can interrupt a healthy soak

During a pin-back soak, reading the HostedCluster can succeed while rereading the apply acknowledgement fails. Rebuilding the release status then clears `appliedClusterGeneration`. The scheduler can restart the soak and set `soakInterrupted` even though the control plane stayed healthy. A successful retry restores the acknowledgement, but the soak-stuck metric can remain raised until the attempt finishes.

Check for apply status read errors alongside the HostedCluster health history and the current apply revision before treating the interruption as a control-plane outage.

## Y+1 upgrade

Run the Y+1 walkthrough from `seaplane-operator`. [Test](../test/single_cluster_y_upgrade_test.go)

```bash
go -C test test -race -count=1 -v . -ginkgo.focus 'single-cluster Y\+1 upgrade walkthrough'
```

The cluster installs at `4.20.13`. The test publishes `stable-4.21` with default `4.21.7`, then sends the channel change through the Platform API update handler.

| Request or checkpoint                                                | Expected result                                                                                               |
| -------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------- |
| Caller has `UpdateCluster` only                                      | HTTP 403. The caller needs `UpdateClusterVersion`.                                                            |
| Required acknowledgment is missing                                   | HTTP 422.                                                                                                     |
| Cincinnati reports a platform risk for `4.21.7`                      | HTTP 422. The destination has no eligible default.                                                            |
| Test worker status reports `4.18.11`                                 | HTTP 422. Moving to `4.21` would put workers three minors behind.                                             |
| Both grants, acknowledgment, eligible default, and workers on `4.20` | HTTP 200. The Upgrade controller targets `4.21.7` and sends it through DynamoDB Local.                        |
| HostedCluster completes and soaks                                    | The cluster is `Ready` on `4.21.7` with `UpgradeSuccessfulSoak`, and the management cluster slot is released. |

## Non-happy paths

Run the variants from `seaplane-operator`. They reuse the same fixture, Postgres checkpoints, and test clock. [Tests](../test/single_cluster_failures_test.go)

```bash
go -C test test -race -count=1 -v . -ginkgo.focus 'Single-cluster non-happy paths'
```

| Change one input                                                   | Expected result                                                                                                                                                                                                             |
| ------------------------------------------------------------------ | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| CI evidence is missing or failed, or Cincinnati excludes the new Z | The normal candidate remains the default. An excluded hotfix floor pages SRE and keeps that candidate. When the offsets leave no candidate, the channel is blocked for new installs. Restoring eligibility resumes rollout. |
| HostedCluster stalls, sends stale feedback, then fails             | The target and slot survive a scheduler restart. The timeout gauge stays raised until valid completion, and the slot stays held through soak.                                                                               |
| HostedCluster loses health during soak                             | The soak gauge is raised and the slot stays held. Recovery starts a fresh full soak.                                                                                                                                        |
| A pin is unknown, then replaced by a valid pin                     | The unknown pin leaves the active target in place. The valid pin changes the target in the same slot. Unpinning resumes automatic rollout.                                                                                  |

The pin case replays the persisted label change from an approved action. ZOA approval is outside this fixture.

## Design examples

Run the Default Z table, lifecycle timelines, and randomized invariants without containers from `seaplane-operator`.

```bash
go test -race -count=1 -v ./internal/controller -run '^TestUpgradeDesign'
```

Tests use the checked-in [table snapshot](../internal/controller/testdata/cluster-upgrades-examples.md) by default. To run against a working design and compare its tables with the snapshot, set `SEAPLANE_UPGRADE_EXAMPLES` to the absolute path of `cluster-upgrades-examples.md`. Update the snapshot when the design tables change.

Each numbered Default Z row is a subtest. Each timeline checks every checkpoint against the live reconciler's persisted conditions, desired image, reservations, and metrics. The suite also checks the rules on seeded scenarios.

Run the M1–M21 channel change examples from `seaplane-api`.

```bash
go test -race -count=1 -v ./pkg/handlers -run '^TestUpgradeDesignChannelMoves$'
```

The operator suite also checks channel discovery, nightly and candidate defaults, slot ordering, and the EUS walk. The SRE override examples exercise the admission policy with acknowledgements skipped.

The same API module runs the install and pin examples (A1–A14) and the CI examples (X1–X4 and R1–R8).

```bash
go test -race -count=1 -v ./pkg/handlers ./pkg/upgrades ./cmd/upgrade-matrix -run '^TestUpgrade'
```
