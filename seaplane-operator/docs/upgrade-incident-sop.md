# SRE procedure for a bad OpenShift patch release

**First stop new installs and upgrades to the affected release. Then assess each exposed cluster.** Returning a cluster to an earlier patch requires explicit rollback approval, whether the upgrade has completed or is still in progress.

This procedure uses `4.20.14` as the affected release and `4.20.13` as an example recovery target. Use the actual versions and image digests from the incident.

## 1. Contain the release

1. Record the affected version, digest, channels and detection time in the incident. Request the Cincinnati graph exclusion through the approved Zero Operator Access (ZOA) Trusted Action. Coordinate the scope with the graph owner because other consumers can share the graph. An alert alone does not block a release.
2. Stop issuing pins or explicit install overrides to the affected image. Where the API still supports clusters without a channel, also block image-only creates and direct release image patches targeting the affected digest. Graph exclusions do not block these paths. Check outstanding requests and existing pins across regions. Escalate any pending override for immediate review through the approved action path.
3. Verify propagation **in every region and affected channel**. Check that the Channel has `CatalogReady=True`, `status.excludedVersions` includes the bad version and `status.default` selects a safe image or is absent. A source outage can leave the previous default in place.
4. Record the time each region stopped selecting the bad release. Recheck new installs, pins and reservations made during propagation. In regions that accepted requests without a channel at any point during the incident, include image-only creates and direct release image patches in this check. If the catalog is stale, a channel still offers the image, or new requests keep targeting it, escalate to the regional operator and release owners. Keep containment open for that region.

Use these [operator metrics](../internal/controller/upgrade_metrics.go) in each region to cross-check the Channel records. Missing telemetry leaves containment unverified.

| Prometheus query                                            | Expected result                 |
| ----------------------------------------------------------- | ------------------------------- |
| `seaplane_channel_excluded_version{version="4.20.14"} == 1` | Every affected channel appears. |
| `seaplane_channel_default_version{version="4.20.14"} == 1`  | No channel appears.             |
| `seaplane_channel_release_source_unreadable == 1`           | No affected channel appears.    |

## 2. Identify exposed clusters

Find clusters where the affected release appears in the pin, reservation, desired image, running version or recent control-plane history. Use approved fleet and control-plane observations. Check reservations even if `TargetedForUpgrade` is absent. Exclusion leaves existing reservations intact, and a lower default never automatically downgrades a cluster.

| Evidence                                                                      | Response                                                                                                                                            |
| ----------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------- |
| Only queued, with no reservation, install or image change                     | Verify the next selection uses a safe default. Investigate any pin still pointing at the bad image.                                                 |
| Reserved, upgrading or soaking on `4.20.14`                                   | Treat a return to `4.20.13` as a rollback **even if `status.version` still says `4.20.13`**. The control plane may already have changed components. |
| Already running `4.20.14`                                                     | Assess impact and whether a fixed forward release is available. Moving back requires the same rollback approval.                                    |
| Initial install with no previous healthy release, or conflicting observations | Escalate for a recovery plan. Do not assume a safe rollback target exists.                                                                          |

## 3. Obtain approval before changing a target

Confirm the proposed patch is safe for these clusters, belongs to the same minor release and resolves to one known image in each region. Escalate cross-minor recovery separately.

For clusters without a channel, escalate to the regional owner for an approved recovery plan. The pin workflow below requires channel enrollment. The same rollback approval applies.

**Approval to exclude a release does not authorize rollback.** The [SRE controls design](https://github.com/openshift-online/rosa-seaplane/blob/main/docs/design/cluster-upgrades.md#sre-controls) uses the ordinary pin Trusted Action for rollback. Until a dedicated action enforces additional approval, record the following in the incident before using the pin action.

- **Scope** — cluster UIDs, regions, management clusters, channels and existing pins
- **Transition** — running and desired images, upgrade stage and proposed recovery digest
- **Decision** — impact, alternatives, reason for rollback, stop conditions, approver, decision and time

If approval, the action or the required evidence is unavailable, stop and escalate.

## 4. Execute and verify the approved recovery

1. Recheck each cluster against the approved scope and target. Use the pin Trusted Action to set `seaplane.io/pin-version` for the approved clusters. Record the action ID. Do not edit the cluster, database or slot directly.
2. An in-flight rollback reuses the slot. A completed upgrade may need to wait for a new one. Once admitted, verify that the reservation, `status.upgrade.target` and `spec.hostedCluster.release.image` agree with the approved image. An unresolved pin leaves the original attempt active. Stop further changes and escalate on a mismatch.
3. Obtain a fresh HostedControlPlane observation after the action. Verify its desired image, that it has observed its own current generation, and that its latest release history and health confirm the approved image. A kube-applier acknowledgement, an old healthy completion or a freed slot alone cannot establish recovery. See [the pin-back risk](upgrade-walkthrough.md#a-confirmed-pin-back-can-still-reuse-old-control-plane-health).
4. Verify continuous health for the configured `upgrades.minReadyDuration` from confirmed convergence. Check `UpgradeSuccessfulSoak` for this attempt. If the scheduler started counting early, continue observing independently before proceeding to another cluster. This check cannot prevent automatic slot reuse. If health regresses or evidence goes stale, pause further rollback actions and escalate.

## 5. Restore automatic upgrades

Keep the bad release excluded while a safe replacement rolls out. Before removing a recovery pin through the approved action, verify the channel's current default and the cluster's next target are safe. Confirm the resulting selection and health. Track any remaining pins with an owner and review date.

Attach regional containment evidence, approvals, action IDs and per-cluster outcomes to the incident. Review lifting the exclusion separately with the release owner. Recovering a cluster does not establish that the excluded release is safe.
