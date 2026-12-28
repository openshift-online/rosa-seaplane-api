# ROSA Seaplane API

ROSA HCP regional cluster management — platform API, SSO authorizer, operator, and backing database library.

| Directory                                 | Description                                                                                                                                        |
| ----------------------------------------- | -------------------------------------------------------------------------------------------------------------------------------------------------- |
| `api/`                                    | CRD types and API definitions (v1alpha1)                                                                                                           |
| `seaplane-api/`                           | REST gateway (SigV4 callers, Cedar authz)                                                                                                          |
| [`seaplane-sso/`](seaplane-sso/README.md) | Red Hat SSO Lambda authorizer for API Gateway                                                                                                      |
| `seaplane-operator/`                      | Kubernetes operator (cluster lifecycle controller for Cluster, NodePool, DNSReservation, OidcConfig, Placement, ManagementCluster, and other CRDs) |
| `seaplane-db/`                            | PostgreSQL-backed controller-runtime library                                                                                                       |
| `clientset/`                              | Generated typed Kubernetes client for Seaplane CRDs                                                                                                |
| `hack/`                                   | Code generation tools and dev tooling                                                                                                              |
| `test/`                                   | E2E tests (API, CLI, monitoring)                                                                                                                   |

## Quick Start

```bash
make build      # all components → bin/
make test-unit  # all unit tests
make lint       # golangci-lint
make help       # full target list
```

## Module Layout

```
seaplane-sso/go.mod            ← standalone (Lambda authorizer)
seaplane-db/go.mod             ← standalone
api/go.mod                       ← standalone (CRD types)
seaplane-operator/go.mod       ← requires: seaplane-db, api
seaplane-api/go.mod              ← requires: seaplane-db, api
```

## Docs

- [OpenAPI spec](api/v1alpha1/public/openapi.yaml)
- [SRE procedure for a bad OpenShift patch release](seaplane-operator/docs/upgrade-incident-sop.md)
- [Image content sources](docs/api/image-content-sources.md)
- [Image content sources](docs/api/image-content-sources.md)
- [Authorization](docs/authz/README.md)
- [Konflux / Quay image tags](docs/konflux/quay-image-tags.md)
