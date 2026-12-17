# Quickstart

Deploy the seaplane-operator and connect it to PostgreSQL and DynamoDB.

## Prerequisites

- A PostgreSQL database (14+)
- DynamoDB tables for each management cluster
- An IAM role for the operator with DynamoDB permissions described below

## 1. PostgreSQL

The operator stores all Custom Resources in PostgreSQL via pgruntime. Create a database and provide the connection string via the `POSTGRES_DSN` environment variable:

```
postgres://user:password@host:5432/seaplane?sslmode=require
```

pgruntime runs schema migrations automatically on startup.

## 2. IAM Role

Create an IAM role that the operator's ServiceAccount will assume via [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html) or IRSA.

### DynamoDB

Per management cluster, there are 6 tables. The operator writes to specs tables and reads from status tables:

| Action                      | Tables                                                                                                        |
| --------------------------- | ------------------------------------------------------------------------------------------------------------- |
| `dynamodb:PutItem`          | `{mc}-specs-applydesires`, `{mc}-specs-deletedesires`, `{mc}-specs-readdesires`                               |
| `dynamodb:DeleteItem`       | `{mc}-specs-applydesires`, `{mc}-specs-deletedesires`, `{mc}-specs-readdesires`                               |
| `dynamodb:GetItem`          | `{mc}-specs-applydesires`, `{mc}-status-applydesires`, `{mc}-status-deletedesires`, `{mc}-status-readdesires` |
| `dynamodb:DescribeTable`    | `{mc}-status-applydesires`, `{mc}-status-readdesires`                                                         |
| `dynamodb:DescribeStream`   | `{mc}-status-applydesires`, `{mc}-status-readdesires` (stream ARN)                                            |
| `dynamodb:GetShardIterator` | `{mc}-status-applydesires`, `{mc}-status-readdesires` (stream ARN)                                            |
| `dynamodb:GetRecords`       | `{mc}-status-applydesires`, `{mc}-status-readdesires` (stream ARN)                                            |

The operator also needs `GetItem` on its own specs tables (for the write-through cache hash check). The role should **not** have write access to status tables — that is kube-applier-aws's domain.

## 3. DynamoDB Tables

Create 6 DynamoDB tables per management cluster, each with a single string partition key `documentID`:

```
{mc}-specs-applydesires
{mc}-specs-deletedesires
{mc}-specs-readdesires
{mc}-status-applydesires
{mc}-status-deletedesires
{mc}-status-readdesires
```

Use on-demand billing (`PAY_PER_REQUEST`).

The operator uses GSI two-speed polling on the status tables to detect updates from kube-applier-aws. No DynamoDB Streams configuration is required.

## 4. Install the Helm Chart

```bash
helm install seaplane-operator charts/seaplane-operator \
  --namespace seaplane-operator --create-namespace \
  --set awsRegion=us-east-1 \
  --set baseDomain=example.com
```

### Required Values

| Value        | Description                  |
| ------------ | ---------------------------- |
| `awsRegion`  | AWS region for DynamoDB      |
| `baseDomain` | DNS base domain for clusters |

### Optional Values

| Value                        | Default                                        | Description                        |
| ---------------------------- | ---------------------------------------------- | ---------------------------------- |
| `image.repository`           | `quay.io/cbusse_openshift/seaplane-operator` | Container image                    |
| `image.tag`                  | `latest`                                       | Image tag                          |
| `serviceAccount.annotations` | `{}`                                           | SA annotations (set IAM role ARN)  |
| `replicaCount`               | `1`                                            | Number of replicas (= shard count) |

## 5. Create a ManagementCluster

Register management clusters by creating ManagementCluster CRs (the operator reads these from PostgreSQL):

```yaml
apiVersion: seaplane.io/v1alpha1
kind: ManagementCluster
metadata:
  name: mc01
spec:
  region: us-east-1
  accountId: "123456789012"
```

## Verify

Check the operator logs:

```bash
kubectl logs -n seaplane-operator sts/seaplane-operator -f
```

Create a test Cluster CR (namespace = AWS account ID) and verify the operator creates a Placement and writes ApplyDesires to DynamoDB.

## Run the fleet simulation locally

Start with the [single-cluster upgrade walkthrough](upgrade-walkthrough.md) to see how a Cincinnati change reaches one cluster.

With Podman running, start the simulation from the `seaplane-operator` directory.

```bash
go -C test test -race -count=1 -v . -ginkgo.focus 'Fleet simulation'
```

The suite starts local Postgres and DynamoDB containers. Edit [`fleet-simulation.json`](../test/testdata/fleet-simulation.json) to change simulated install and upgrade times, release snapshots, GitOps revisions, or pin events. Clusters cycle through the fixture profiles. An empty event list for a release simulates a stall.

Set `SEAPLANE_FLEET_SIM_BENCHMARK=1` to also measure 1,000 clusters.

## Interactive upgrade lab

Start Podman or Docker, then run this from the repository root.

```bash
make upgrade-lab
```

Open [Upgrade Lab](http://127.0.0.1:8086). The binary starts disposable local
Postgres, DynamoDB, and Prometheus containers, the Platform API handlers, and
the real regional reconcilers. The simulator reports HostedCluster status
through DynamoDB. Stop the binary with Ctrl+C to remove its containers.
Choose a different port with `make upgrade-lab UPGRADE_LAB_PORT=8087`.

On Linux, Prometheus uses host networking to scrape metrics on the host's
loopback address. Enable host networking in your container engine if needed.
If you script lab requests, read the `X-Lab-CSRF-Token` header from
`GET /lab/state` and send it on each JSON POST. The token survives a run reset
and changes when you restart the lab process.

1. In **Fleet**, provision 20 clusters on `stable-4.20` and wait for them to install.
2. Select a cluster and arm a failure on its next upgrade.
3. In **Cincinnati & CI**, open **Add a release** and click **Add & publish**.
   All available tiers for that minor are checked by default. Clear any tier
   you want to publish to later. The form prefills the next patch across the
   checked tiers. The seed uses Cincinnati's amd64 graphs and simulated CI
   results. A pending retest preserves the last finished result.
4. Watch the distribution by Z and the five upgrade slots. Open
   **Observability** to see a stuck or soak-stuck alert. Open its cluster and
   select **Recover now**. Prometheus evaluates the resulting metric change,
   and the alert stays in the run's history as resolved.
5. In **GitOps**, use **Tier rollout policy** to set the Z-offset for all
   channels in each tier. Stable and EUS start at 1, and Fast starts at 0.
   Set the regional day-offset there too. Use **Channel policy** for a minimum
   version, allowlisting, closed installs, feature gates, or acknowledgements.
   Both forms apply a revision to the running Channel reconciler.

The lab uses one simulated management cluster with up to 99 HCP slots. **Timing &
limits** controls installation, upgrade and soak seconds, the stuck timeout,
the upgrade limit per management cluster, and the default provision count (10). **Pause** and
**Step 1s** control the simulated clock. Use **Advance date** in the header to
age releases by days for the regional day-offset. Install, upgrade and soak
timers continue at their configured pace. **Cincinnati & CI** shows when a
release was listed and when its day-offset clears. The seeded releases use
promotion times from the [upstream channel history](../../hack/upgrade-lab/internal/upgradelab/cincinnati-listing-history.json).
A simulated release starts aging when the lab catalog first observes it.
**Fleet distribution** shows the remaining wait for each Latest Z.

**Observability** also shows searchable metric samples, links to the local
Prometheus query UI, and serves raw metrics at `/metrics`. Prometheus scrapes
and evaluates once per second using the [rendered regional upgrade rules](../../hack/upgrade-lab/internal/upgradelab/hcp-upgrade-rules.yaml).
The rules use real-time hold periods. Local alerts stay in the lab.

**Export run** saves inputs and action timing as JSON. **Reset run** starts a
fresh fleet and restores the seed and default settings. Use **Replay run** to
restore the recorded actions from the export.
Existing per-channel Z-offset edits replay as tier settings. A former
stable or EUS edit sets both tier offsets, matching the old paired control.
Exports from the previous lab seed require the earlier simulator build.

## Configure a regional upgrade smoke test

Set the catalog inputs in the operator Helm values for the test region. Both controllers run in the operator's first replica.

```yaml
upgradeReleaseCatalog:
  cincinnatiURL: https://api.openshift.com
  minimumReleaseVersion: 5.1.0-ec.2
  discoveryChannels: [candidate-5.1]
  allowMissingCIEvidence: true
  regionalDayOffset: 0
  rules:
    - match: 'candidate-5\.1'
      zOffset: 0
upgrades:
  maxConcurrent: 1
  minReadyDuration: 1m
  successfulTimeout: 1h
```

Managed ingress DNS and DNS01 certificates require `5.1.0-ec.2` or newer. The catalog excludes older payloads from defaults and the version pin inventory, even when the source is unavailable. If no supported release qualifies, the channel has no default. The separate per-channel `minVersion` setting can advance a hotfix past the offsets and permits fallback if it is unavailable.

Enable `app.clusterUpgradeTestControls` on the non-production API and grant `PrivateUpgradeChannels` to the test account. Verify that `GET /api/v0/channels` includes `candidate-5.1` with a supported default. Install through the Platform API with `spec.channel: candidate-5.1`. When a newer eligible release is published, check `status.version` and `UpgradeSuccessfulSoak`. With `maxConcurrent: 1`, each management cluster can run one upgrade at a time, including soak. Postgres stores channels and slot reservations.

With a catalog enabled, the scheduler rejects negative durations. Setting `upgrades.minReadyDuration` to `0s` releases the slot on the first healthy completion. Setting `upgrades.successfulTimeout` to `0s` reports an upgrade as stuck immediately if it has no healthy result. The defaults are `15m` and `1h`, respectively.

For a test region without CI evidence, set `upgradeReleaseCatalog.allowMissingCIEvidence: true` and omit `evidenceURL`. The selector still rejects an exact payload with a failed CI result and applies the configured offsets and exclusions.

Set `app.requireUpgradeChannel: true` in the API Helm values once the regional catalog is ready and callers can supply a channel. Until then, a create with no channel or upgrade controls follows the existing install path. Non-production API deployments can grant `RawInstallReleaseImage`, `ClusterUpgradeVersionPin`, `DisableAutomaticUpgrades`, and `PrivateUpgradeChannels` independently through the account's `AccountFeatureGate`. Set `spec.pinVersion` to select an exact known payload or clear it with an empty string. A pin can still move a cluster whose automatic upgrades are disabled.

Set `upgrades.unhealthyUpgradeWarnAfter` to control how long an unhealthy cluster can be blocked from automatic upgrades before SRE is warned. It defaults to `168h`.

## Build a CI release matrix

From `seaplane-api`, run `go run ./cmd/upgrade-matrix < input.json`.

Each planned pair and worker result must include a `region`. If you have older run artifacts without regions, regenerate the matrix and rerun those tests to establish regional coverage.

1. Start a run with `runId`, `kind` (`nightly` or `candidate`), `at` (RFC 3339), `regions`, `inventory`, and `target` with `version` and `image`. Set `includePriorMinor` for a Y+1 candidate. Each regional inventory document contains `region`, `running`, and `pinned`. Keep the returned run so its matrix stays fixed.
2. Run a direct install and the listed upgrades in each region. If two regions run the same source version, each needs its own result. Repeated running and pinned versions within a region share a single test.
3. Record results with `run`, `at`, and `results`. Copy each planned pair, including `region` and the exact target image, and add `passed`. Keep the updated `run` from the response. A failure in any region fails the run immediately. A failed nightly also returns an OCP `revertRequest` with the run ID for deduplication.
4. Supply the saved `runs` to produce the evidence document for `evidenceURL`. A run can pass only after every region passes all its pairs. Only finished runs contribute evidence. The latest finished run for each payload replaces its previous result.
