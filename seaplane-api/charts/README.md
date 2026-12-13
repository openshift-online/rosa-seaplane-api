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

## API Gateway mutual TLS

Enable `apiTLS.enabled` in the regional deployment and set
`app.args.apiPort` and `service.ports.api` to the NLB target port. Only the
application port changes to TLS. The health and metrics listeners keep their
existing ports and protocol.

`apiTLS.secretName` selects the server Secret with `tls.crt` and `tls.key`.
Set `apiTLS.serverCAKey` if the Secret stores an additional CA chain in a
separate key. The server reloads the Secret's certificate and key on rotation.
`apiTLS.clientCAConfigMap` selects the gateway CA under the key `ca.crt`.
Set `apiTLS.clientCASHA256` to the SHA-256 of those exact PEM bytes and
`apiTLS.clientAllowedNames` to the gateway client certificate names.

### Upgrading an existing TargetGroupBinding

The Seaplane mTLS cutover changes `targetGroup.arn` to the new NLB target
group. The chart gives that group its own binding so the controller can
register it as the old binding is pruned.

If you enable or disable `apiTLS.enabled` while keeping the same target
group ARN, schedule a maintenance window. Pause automatic reconciliation if
it is enabled, delete the existing TargetGroupBinding, and wait for deletion
to finish before applying the new values. The AWS Load Balancer Controller
rejects concurrent bindings to one target group in this chart's
single-cluster mode. Resume reconciliation with the new values after the
old binding has been removed.

## Installation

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

| Parameter                          | Description                          | Default                            |
| ---------------------------------- | ------------------------------------ | ---------------------------------- |
| `namespace`            | Namespace to deploy into             | `platform-api`                     |
| `app.name`             | Application name                     | `platform-api`                     |
| `app.image.registry`   | Explicit registry override; empty uses shared ECR | `""`              |
| `app.image.repository` | Repository path without registry    | `rosa-seaplane-api`                |
| `app.image.tag`        | Container image tag or digest ref   | Set by release                     |
| `app.args.logLevel`    | Log level (debug, info, warn, error) | `info`                             |
| `deployment.replicas`  | Number of replicas                   | `1`                                |

### Target Group Configuration

| Parameter                            | Description                  | Default         |
| ------------------------------------ | ---------------------------- | --------------- |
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
