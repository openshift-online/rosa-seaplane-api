# ROSA Seaplane API

ROSA HCP regional cluster management — platform API, operator, and backing database library.

| Directory              | Description                                             |
| ---------------------- | ------------------------------------------------------- |
| `api/`                 | CRD types and API definitions (v1alpha1)                |
| `seaplane-api/`        | REST gateway (SigV4 callers, Cedar authz)               |
| `seaplane-operator/` | Kubernetes operator (cluster lifecycle controller for Cluster, NodePool, DNSReservation, OidcConfig, Placement, ManagementCluster, and other CRDs) |
| `seaplane-db/`       | PostgreSQL-backed controller-runtime library            |
| `clientset/`           | Generated typed Kubernetes client for Seaplane CRDs   |
| `featuregate/`         | Standalone feature gate registry module                  |
| `hack/`                | Code generation tools and dev tooling                   |
| `test/`                | E2E tests (API, CLI, monitoring)                        |

## Quick Start

```bash
make build   # all components → bin/
make test    # all unit tests
make lint    # golangci-lint
make help    # full target list
```

## Module Layout

```
seaplane-db/go.mod             ← standalone
api/go.mod                       ← standalone (CRD types)
clientset/go.mod                 ← generated typed K8s client for Seaplane CRDs
featuregate/go.mod               ← standalone feature gate registry
seaplane-operator/go.mod       ← requires: seaplane-db, api, seaplane-api
seaplane-api/go.mod              ← requires: seaplane-db, api, featuregate
test/go.mod                      ← integration and e2e tests
```

## Docs

- [OpenAPI spec](api/v1alpha1/public/openapi.yaml)
- [Image content sources](docs/api/image-content-sources.md)
- [Authorization](docs/authz/README.md)
- [Konflux / Quay image tags](docs/konflux/quay-image-tags.md)
