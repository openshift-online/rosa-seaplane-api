# platform-api Helm Chart

Helm chart for the ROSA Seaplane API.

## Overview

This chart deploys:

- Platform API application with API Gateway IAM authentication, Cedar authorization, and rate limiting
- Service exposing ports 8000 (API), 8081 (health), and 9090 (metrics)
- TargetGroupBinding for AWS Application Load Balancer integration

## Prerequisites

- Kubernetes cluster (EKS recommended)
- AWS Load Balancer Controller installed
- Target Group ARN for the Application Load Balancer

## Configuration

See [values.yaml](values.yaml) for all configuration options. Key settings:

```yaml
namespace: platform-api

app:
  name: platform-api
  image:
    registry: "" # Empty selects the shared ECR registry using global.image_registry_account_id.
    repository: rosa-seaplane-api
    tag: "<tag-or-digest>"

targetGroup:
  arn: "PLACEHOLDER" # AWS Target Group ARN
  targetType: ip
```

For compatibility, a full registry/path in `repository` (the existing
`IMAGE_REPO` pre-merge input) is split by the chart when `registry` is empty.
The `tag` value may be a tag, a digest, or a tag followed by a digest.

## Installation

### Installer-role PoC configuration

The API chart owns the installer-role ConfigMap, read-only mount, environment
variables, and pod checksum that rolls pods when configuration changes. This PoC
branch always enables installer-role setup and discovery. There is no per-environment
toggle; every deployment must supply the installer-role configuration.

The rosa-seaplane deployment configuration must supply these values from its
environment identity and Terraform outputs:

```yaml
global:
  aws_region: us-east-1 # API/discovery region; independent of the table region
installerRole:
  environmentId: ephemeral-example-123
  jumpRoleArn: arn:aws:iam::123456789012:role/ephemeral-example-123-jump
  accountAccess:
    tableArn: arn:aws:dynamodb:us-west-2:123456789012:table/example-account-access
    tableRegion: us-west-2
```

All regional APIs in one environment must share the environment ID, jump-role ARN,
and table location. The environment-owned jump role must trust each participating
regional workload role, and each workload role must be allowed to assume it.
Separate ephemeral deployments need distinct environment IDs. The table
may reside in another account; workload IAM and any table resource policy must
permit access to its ARN. The chart does not create the table, workload identity,
or jump role.

The chart defaults `formatVersion` to `1`, `trustTemplateVersion` to `"1"`, and
`installerManagedPolicyArn` to
`arn:aws:iam::aws:policy/service-role/ROSAInstallerPolicy`. These are the only
supported versions and policy for this PoC; jump-role and table ARNs must use the
commercial `aws` partition. Environment IDs use 1–128 letters, digits, underscores,
or hyphens and start with a letter or digit.

When `INSTALLER_ROLE_CONFIG_FILE=/etc/platform-api/installer-role/config.yaml`
or `--installer-role-config-file` is supplied, the API loads the approved
installer-role configuration; an explicit flag overrides the environment value.
An absent file disables installer-role account-access setup but does not prevent
the API from starting. A supplied but invalid file still fails startup. The
dedicated DynamoDB client uses workload credentials and the table region; STS and
customer EC2 clients retain the API region.

Installer-role setup is available to gateway-authenticated AWS callers without
prior account enrollment, Cedar permissions, Red Hat login, or organization
mapping. Role discovery requires the enrolled account's `DescribeRoleDiscovery`
Cedar permission.

| Method | Route                                                | Behavior                                                                                                                                                                                                                                                          |
| ------ | ---------------------------------------------------- | ----------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| GET    | `/api/v0/seaplane_discovery/role_policy_mapping`     | List the role mapping. Select the `InstallerRole` entry in `spec.roles`; no database or customer AWS calls.                                                                                                                                                       |
| POST   | `/api/v0/cloud_discovery/aws-probe-role-association` | Create an `AWSAccountAssociation` after client-side AWS setup succeeds, supplying `metadata.name: installer` and `spec.prefix`, `spec.path`, and `spec.configurationRevision`; 201 created, 200 same selection, 409 conflicting selection or stale configuration. |
| GET    | `/api/v0/cloud_discovery/vpcs`                       | Resolve the registered assignment and list customer VPCs in the API region through both role hops.                                                                                                                                                                |

ROSA first lists the role mapping and selects the entry with
`spec.roles[].kind: InstallerRole`. The entry's `name` is the fixed installer-role
suffix and `managedPolicyArns` contains the approved installer policy. Its
`installerRole` pointer contains the owning account/environment, jump-role ARN,
trust policy, required tags, account-derived ExternalId, and configuration
revision. ROSA creates or updates the role at the selected IAM path using customer
credentials, then posts an `AWSAccountAssociation` with name `installer` and the
prefix/path and configuration revision in `spec`. The API derives the role ARN
from the verified account and checks that the revision still matches its approved
startup snapshot.

The association response uses `metadata.uid` for the stored assignment ID and
`metadata.resourceVersion` for its concurrency token. New records also have a stable
`metadata.creationTimestamp`; older records without a stored timestamp leave it unset.
The verified account, environment, and derived installer-role ARN are returned in
`status`. These are ownership details, without a provisioning state. Both resource
responses use the account namespace `account-<accountID>`. POST accepts an omitted
namespace or the caller's account namespace and rejects client-supplied server metadata
and status. The generated SDK exposes `AWSAccountAssociations().Create` and
`RoleDiscoveries().List` through the existing client and platform wrappers.

There is no PUT endpoint, provisioning state, or separate AWS validation step.
An association means the role has been registered, not that the API has independently
verified the client's AWS setup. Discovery attempts the role chain when called and
returns AWS errors without changing the association. Configuration revisions protect
registration against stale setup settings; they do not gate discovery or establish
role readiness.

Requests cannot override the customer account, environment, role ARN, ExternalId,
or region, and no query parameters are accepted. ExternalId is always the verified
owning AWS account ID. Existing resource authorization remains in place. These
handlers rely on the private backend's gateway-only ingress and the gateway's
SigV4 verification and identity-header replacement; headers alone do not authenticate
an otherwise public backend.

The shared DynamoDB table stores assignments under
`pk=ENV#<environment>#ACCOUNT#<account>`, `sk=INSTALLER`. Creation is conditional,
and reads are strongly consistent. Same-selection retries preserve the assignment
ID and resource version. Re-registering after successful AWS setup with new approved
configuration conditionally updates the recorded revision and replaces the opaque
`resourceVersion`, preserving the account/role binding. Concurrent changes return
409 and can be retried. Existing PoC assignments retain their binding and acquire
registration provenance on the next POST; old validation metadata is no longer used.
Assignments contain no credentials or placeholder organization ownership.

If AWS setup succeeds but POST fails, retry setup using the existing compatible role.
Competing prefixes may leave an unassociated role in AWS when registration conflicts;
the API never changes the winning role selection or deletes the other role.

Run the unit, fake AWS, HTTP workflow, and chart tests from `seaplane-api` with
`GOWORK=off go test -race ./...`. DynamoDB Local persistence/concurrency tests run
with `GOWORK=off go test -race -tags integration ./pkg/accountaccess`. They use
`ACCOUNT_ACCESS_DYNAMODB_ENDPOINT` if set, otherwise start a disposable local Podman
container. No real AWS credentials are used by these tests.

After these changes are committed and the API image is built, rosa-seaplane must
pin the chart revision and API image containing them.

### Basic Installation

```bash
helm install platform-api ./seaplane-api/charts
```

### Production Installation with Custom Values

```bash
helm install platform-api ./seaplane-api/charts \
  --set targetGroup.arn="arn:aws:elasticloadbalancing:us-east-1:123456789012:targetgroup/platform-api/abc123def456"
```

### Using a Custom Values File

Create a `custom-values.yaml`:

```yaml
app:
  image:
    tag: "v1.2.3"
  args:
    logLevel: debug
  resources:
    requests:
      cpu: 200m
      memory: 256Mi
    limits:
      cpu: 1000m
      memory: 1Gi

targetGroup:
  arn: "arn:aws:elasticloadbalancing:us-east-1:123456789012:targetgroup/platform-api/abc123def456"

deployment:
  replicas: 3
```

Install with custom values:

```bash
helm install platform-api ./seaplane-api/charts \
  -f custom-values.yaml
```

## Upgrading

```bash
helm upgrade platform-api ./seaplane-api/charts \
  --set targetGroup.arn="arn:aws:elasticloadbalancing:us-east-1:123456789012:targetgroup/platform-api/abc123def456"
```

## Uninstallation

```bash
helm uninstall platform-api
```

To also delete the namespace:

```bash
kubectl delete namespace platform-api
```

## Parameters

### Application Configuration

| Parameter              | Description                                       | Default             |
| ---------------------- | ------------------------------------------------- | ------------------- |
| `namespace`            | Namespace to deploy into                          | `platform-api`      |
| `app.name`             | Application name                                  | `platform-api`      |
| `app.image.registry`   | Explicit registry override; empty uses shared ECR | `""`                |
| `app.image.repository` | Repository path without registry                  | `rosa-seaplane-api` |
| `app.image.tag`        | Container image tag or digest ref                 | Set by release      |
| `app.args.logLevel`    | Log level (debug, info, warn, error)              | `info`              |
| `deployment.replicas`  | Number of replicas                                | `1`                 |

### Target Group Configuration

| Parameter                | Description                  | Default         |
| ------------------------ | ---------------------------- | --------------- |
| `targetGroup.arn`        | AWS Target Group ARN         | `"PLACEHOLDER"` |
| `targetGroup.targetType` | Target type (ip or instance) | `ip`            |

## Architecture

```
┌─────────────────────────────────────────┐
│   Application Load Balancer (ALB)      │
└────────────────┬────────────────────────┘
                 │ :8000
                 │
┌────────────────▼────────────────────────┐
│           Platform API :8000            │
└────────────────┬────────────────────────┘
                 │
     ┌───────────┼───────────┐
     │           │           │
     ▼           ▼           ▼
   :8000       :8081       :9090
    API       Health      Metrics
```

## Health Checks

The application exposes health endpoints on port 8081:

- `/healthz` - Liveness probe
- `/readyz` - Readiness probe

Kubernetes probes check these endpoints directly.

## API Endpoints

All API endpoints require the `X-Amz-Account-Id` header with an allowed AWS account ID:

```bash
curl -s http://localhost:8000/api/v0/management_clusters \
  -H "X-Amz-Account-Id: 123456789012"
```

## Troubleshooting

### Check pod status

```bash
kubectl get pods -n platform-api
kubectl describe pod -n platform-api <pod-name>
```

### View logs

```bash
# Application logs
kubectl logs -n platform-api <pod-name> -c platform-api

```

### Check TargetGroupBinding

```bash
kubectl get targetgroupbinding -n platform-api
kubectl describe targetgroupbinding -n platform-api platform-api
```

### Test health endpoints

```bash
# Port-forward to test locally
kubectl port-forward -n platform-api svc/platform-api 8000:8000

curl http://localhost:8000/api/v0/live
```
