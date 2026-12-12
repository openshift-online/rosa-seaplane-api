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
go test -race -count=1 -v ./test -ginkgo.focus 'Fleet simulation'
```

The suite starts local Postgres and DynamoDB containers. Edit [`fleet-simulation.json`](../test/testdata/fleet-simulation.json) to change simulated install and upgrade times, release snapshots, GitOps revisions, or pin events. Clusters cycle through the fixture profiles. An empty event list for a release simulates a stall.

Set `SEAPLANE_FLEET_SIM_BENCHMARK=1` to also measure 1,000 clusters.

## Configure a regional upgrade smoke test

Set these operator Helm values in the test region. Use the actual pullspec for the target payload. Both controllers run in the existing operator's first replica.

```yaml
upgradeChannels:
  - name: stable-4.20
    version: 4.20.14
    image: <target-payload-pullspec>
upgrades:
  maxConcurrent: 1
  minReadyDuration: 1m
  successfulTimeout: 1h
```

Install with `spec.channel: stable-4.20` through the Platform API. To exercise a Z upgrade, start on a lower Z and then update the seeded default. Check `status.version` and `UpgradeSuccessfulSoak` when the target completes. Channels and regional slots are stored in Postgres.

Use `upgradeReleaseCatalog` to calculate defaults from Cincinnati and Sippy. Set the discovery streams, per-channel `rules`, regional day offset, and `evidenceURL`. CI evidence binds each result to the tested image. The catalog records when it first sees a version in each channel for the day-offset.

Every install needs a selectable channel. Non-production API deployments can grant `RawInstallReleaseImage`, `ClusterUpgradeVersionPin`, `DisableAutomaticUpgrades`, and `PrivateUpgradeChannels` independently through the account's `AccountFeatureGate`. Set `spec.pinVersion` to select an exact known payload or clear it with an empty string. A pin can still move a cluster whose automatic upgrades are disabled.

Set `upgrades.unhealthyUpgradeWarnAfter` to control how long an unhealthy cluster can be blocked from automatic upgrades before SRE is warned. It defaults to `168h`.

## Build a CI release matrix

From `seaplane-api`, run `go run ./cmd/upgrade-matrix < input.json`.

1. Start a run with `runId`, `kind` (`nightly` or `candidate`), `at` (RFC 3339), `regions`, `inventory`, and `target` with `version` and `image`. Set `includePriorMinor` for a Y+1 candidate. Each regional inventory document contains `region`, `running`, and `pinned`. Keep the returned run so its matrix stays fixed.
2. Record pairing results with `run`, `at`, and `results`. Keep the updated `run` from the response. A failed nightly also returns an OCP `revertRequest` with the run ID for deduplication.
3. Supply the saved `runs` to produce the evidence document for `evidenceURL`. Only finished runs contribute evidence. The latest finished run for each payload replaces its previous result.
