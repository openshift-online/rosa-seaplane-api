# ROSA Seaplane API

ROSA HCP regional cluster management — platform API, operator, and backing database library.

| Directory            | Description                                                                                                                                        |
| -------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------- |
| `api/`               | CRD types and API definitions (v1alpha1)                                                                                                           |
| `seaplane-api/`      | REST gateway (SigV4 callers, Cedar authz)                                                                                                          |
| `seaplane-operator/` | Kubernetes operator (cluster lifecycle controller for Cluster, NodePool, DNSReservation, OidcConfig, Placement, ManagementCluster, and other CRDs) |
| `seaplane-db/`       | PostgreSQL-backed controller-runtime library                                                                                                       |
| `clientset/`         | Generated typed Kubernetes client for Seaplane CRDs                                                                                                |
| `hack/`              | Code generation tools and dev tooling                                                                                                              |
| `test/`              | E2E tests (API, CLI, monitoring)                                                                                                                   |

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
seaplane-operator/go.mod       ← requires: seaplane-db, api
seaplane-api/go.mod              ← requires: seaplane-db, api
```

## Docs

- [Local API console and AWS account selection](hack/openapi-ui/README.md)
- [OpenAPI spec](api/v1alpha1/public/openapi.yaml)
- [SRE procedure for a bad OpenShift patch release](seaplane-operator/docs/upgrade-incident-sop.md)
- [Image content sources](docs/api/image-content-sources.md)
- [Authorization](docs/authz/README.md)
- [Konflux / Quay image tags](docs/konflux/quay-image-tags.md)
