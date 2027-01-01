# CRD manifests (`api/crds`)

The generated OpenAPI/structural schemas for the `seaplane.io` custom resources
live in `api/crds/` (embedded via `api/crds/embed.go`).

## What they are used for

- **Shared validation and tests.** Both `seaplane-api` and `seaplane-operator`
  embed `api/crds` at build time for `seaplane-db` write validation, and
  `envtest`-backed controller tests load them via `CRDDirectoryPaths`
  (see `seaplane-operator/internal/controller/suite_test.go`).
- They are **generated**, never hand-edited. `make manifests` regenerates
  `api/crds/` from the Go types in `api/v1alpha1` (controller-gen + targeted
  lifecycle validation overrides). Edit the Go types, then run `make manifests`.

## What they are NOT

- **They are not applied at runtime.** The operator is **not** a Kubernetes
  controller against a kube-apiserver. It runs on `seaplane-db` (pgruntime), a
  controller-runtime implementation backed by **PostgreSQL**, and registers the
  API types through the Go scheme (`v1alpha1.AddToScheme`) — not from these
  YAMLs. There is no CRD registration step in production.
- **There is no Kubernetes RBAC.** Because the operator never calls the
  kube-apiserver, there are no Roles/ClusterRoles/bindings and no kustomize
  deploy scaffold. The deployment path is the Helm chart in
  `seaplane-operator/charts`. Do not re-add `config/rbac`, `config/default`,
  `config/manager`, `+kubebuilder:rbac` markers, or Helm `ClusterRole`/
  `ClusterRoleBinding` templates — `make verify` fails if they reappear. See
  the "No Kubernetes RBAC" note in the repo-root `CLAUDE.md`.

## Why this directory holds only this README

The kubebuilder kustomize scaffold (`config/{default,manager,rbac,…}`) was
removed because nothing consumes it — Helm is the deploy path and the operator
needs no k8s RBAC. The generated CRDs moved to `api/crds/` so both
`seaplane-api` and `seaplane-operator` can embed them.
