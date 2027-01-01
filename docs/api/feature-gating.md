# Feature Gating: Implementation and Usage

**Status**: Current implementation guide
**Related Jira**: [ROSAENG-61391](https://redhat.atlassian.net/browse/ROSAENG-61391)
**Related design**: [feature-gating-design.md](feature-gating-design.md)

## Summary

Seaplane feature gates control whether a customer may submit fields that are marked
with a feature gate. The implementation has four parts:

1. A single Go registry defines the known gates and their stages.
2. An `AccountFeatureGate` resource stores the baseline feature set and optional
   per-account gate overrides.
3. A resolver can convert the account configuration into a request-scoped
   `FeatureGateContext`.
4. Request validation can evaluate gated fields using that context whenever a
   request writes a field protected by a feature gate.

The AccountFeatureGate resource, resolver, and validation-context support are
implemented, but the current Cluster and NodePool create/update handlers still
pass `featuregate.Default` directly to validation. Consequently, account-level
feature sets and overrides do not yet change validation results in those flows.
Additional resource handlers can use the same resolver and validation context as
they begin accepting gated fields.

The canonical registry is `featuregate/registry.go`. The feature-set hierarchy is:

| Feature set            | Enables                               |
| ---------------------- | ------------------------------------- |
| `Default`              | GA gates                              |
| `TechPreviewNoUpgrade` | GA and TechPreview gates              |
| `DevPreviewNoUpgrade`  | GA, TechPreview, and DevPreview gates |

Unknown gates fail closed. An account override can enable or disable a known gate,
but cannot make an unknown gate valid.

The current implementation does not yet evaluate OCP version or an external
entitlement service. `FeatureGateContext.OCPVersion` is reserved for that future
work.

### Account configuration

There is one canonical `AccountFeatureGate` object per account. Its name is
`features`, and it is stored internally in the account namespace
`account-<account-id>`.

```yaml
apiVersion: seaplane.io/v1alpha1
kind: AccountFeatureGate
metadata:
  name: features
spec:
  featureSet: Default
  featureGates:
    SeaplaneAutoScaling: true
```

If the object does not exist, the resolver uses the implicit configuration
`featureSet: Default`; it does not create a database object.

### API surfaces

Customer access is read-only and uses the authenticated account identity:

```text
GET /api/v0/feature_gate
```

Platform administration targets an explicit account:

```text
POST   /api/v0/account_feature_gates/{account_id}
GET    /api/v0/account_feature_gates/{account_id}
PUT    /api/v0/account_feature_gates/{account_id}
DELETE /api/v0/account_feature_gates/{account_id}
```

The administrative routes require both:

- the caller to belong to the configured platform account; and
- the Cedar `ManageAccountFeatureGate` action.

The administrative routes are not included in the customer `AllActions` grant.

## Using feature gates

The examples below assume that `awscurl` is running with valid AWS credentials
and region settings. `awscurl` uses those credentials to sign the API request;
the caller's AWS account and IAM role are then evaluated by Seaplane
authentication and authorization. Set `API_URL` to the Seaplane API URL.

### Customer requests

#### Read the current account configuration

Customers can read the effective stored configuration, or the synthesized Default
configuration when no object exists:

```bash
awscurl --service execute-api \
  "$API_URL/api/v0/feature_gate" | jq
```

The response is account-scoped; the account ID is not supplied in the URL.

### Platform-admin requests

The following operations target an explicitly selected account and require the
caller to use the configured platform account and have the Cedar
`ManageAccountFeatureGate` permission.

#### Ephemeral-environment authorization setup

In an ephemeral environment, use the Seaplane shell to issue requests as the
platform account. Run these commands from the `rosa-seaplane` repository on the
host:

```bash
make ephemeral-post-account-shell \
  ID=<ephemeral-id> \
  ACCOUNT_ID=<platform-account-id>

make ephemeral-seed-authz-shell \
  ID=<ephemeral-id> \
  ACCOUNT_ID=<platform-account-id>

make ephemeral-shell ID=<ephemeral-id>
```

The first command registers the platform account with the ephemeral RC API. The
second seeds the account's initial authorization-management grants. The third
opens a shell with AWS credentials for the platform account and sets `API_URL`.

The seed grants include policy-management access, but the feature-gate management
action is intentionally not part of the broad customer `AllActions` grant. From
the resulting shell, create and attach a dedicated policy:

```bash
awscurl --service execute-api \
  -X POST \
  -H 'Content-Type: application/json' \
  -d '{
    "id": "platform-account-feature-gate-admin",
    "content": "permit(principal, action == Seaplane::Action::\"ManageAccountFeatureGate\", resource);"
  }' \
  "$API_URL/api/v0/authz/policies" | jq

awscurl --service execute-api \
  -X POST \
  -H 'Content-Type: application/json' \
  -d '{
    "policy": {
      "id": "platform-account-feature-gate-admin",
      "type": "custom"
    },
    "principalArn": "arn:aws:iam::<platform-account-id>:role/rosa-seaplane-account-admin",
    "scope": "global"
  }' \
  "$API_URL/api/v0/authz/attachments" | jq
```

In a non-ephemeral environment, use the environment's normal authorization
provisioning workflow instead of the development seeding commands.

#### Create a TechPreview account configuration

This enables all gates registered at GA or TechPreview stage for the target account:

```bash
awscurl --service execute-api \
  -X POST \
  -H 'Content-Type: application/json' \
  -d '{
    "metadata": {"name": "features"},
    "spec": {
      "featureSet": "TechPreviewNoUpgrade",
      "featureGates": {}
    }
  }' \
  "$API_URL/api/v0/account_feature_gates/<account-id>" | jq
```

The accepted feature-set values are:

```text
Default
TechPreviewNoUpgrade
DevPreviewNoUpgrade
```

#### Use a narrow per-gate override

Overrides are useful when an account should remain on `Default` but needs one
explicitly enabled gate:

Use `POST` first if the account does not already have an `AccountFeatureGate`
object. `PUT` only updates an existing object and returns `404` when the account
still has only the implicit Default configuration.

```bash
awscurl --service execute-api \
  -X PUT \
  -H 'Content-Type: application/json' \
  -d '{
    "metadata": {"name": "features"},
    "spec": {
      "featureSet": "Default",
      "featureGates": {
        "SeaplaneAutoScaling": true
      }
    }
  }' \
  "$API_URL/api/v0/account_feature_gates/<account-id>" | jq
```

An explicit `false` override disables a known gate that would otherwise be enabled
by the selected feature set:

```yaml
spec:
  featureSet: TechPreviewNoUpgrade
  featureGates:
    SeaplaneAutoScaling: false
```

The override map takes precedence over the feature-set baseline. Omitting a gate
from the map leaves the baseline value unchanged.

#### Update the configuration

`PUT` uses replacement semantics. Send the complete desired `spec`, rather than a
partial object:

```bash
awscurl --service execute-api \
  -X PUT \
  -H 'Content-Type: application/json' \
  -d '{
    "metadata": {"name": "features"},
    "spec": {
      "featureSet": "Default",
      "featureGates": {
        "SeaplaneAutoScaling": true
      }
    }
  }' \
  "$API_URL/api/v0/account_feature_gates/<account-id>" | jq
```

The returned `resourceVersion` can be supplied for compare-and-swap updates when
the client uses the supported update format.

`PATCH` is intentionally rejected until patch semantics are implemented. Use
`PUT` for now.

#### Delete the stored configuration

Deleting the object restores the implicit Default behavior without creating a new
object:

```bash
awscurl --service execute-api \
  -X DELETE \
  "$API_URL/api/v0/account_feature_gates/<account-id>"
```

### Verification scenario

The AccountFeatureGate CRUD behavior can be verified independently using the
examples above. Account-level settings are not yet consumed by Cluster or
NodePool validation, so the following gated-field scenario is not effective yet:

1. Configure the account with `Default` and no override.
2. Submit a request containing the gated field; current validation rejects it.
3. Enable the gate through `TechPreviewNoUpgrade` or an explicit `true` override.
4. Submit the same request; current validation still uses `Default` and rejects it.
5. Set an explicit `false` override and verify that validation rejects it again.

After resolver wiring is added to the request handlers, the same scenario should
verify that the enabled request passes and the disabled request fails. A missing
account configuration is equivalent to `Default`. Storage or resolver failures
should fail closed and return an API error rather than silently using an elevated
feature set.

## Remaining work

The current implementation provides account feature-set and override resolution,
but the full design in [feature-gating-design.md](feature-gating-design.md) includes
additional work:

### OCP-version-aware resolution

Populate `FeatureGateContext.OCPVersion` and evaluate gates using the account
configuration together with the requested HostedCluster release on create and the
running cluster version on update. A gate must not be enabled by entitlement when
the hosted OCP version does not support it.

### Account and entitlement services

Replace the local account configuration as the only source of customer entitlement
with the agreed account/entitlement service integration. The effective decision
should combine:

```text
feature set baseline
  + per-account override
  + entitlement result
  + supported OCP version
```

Unknown gates and unsupported versions must continue to fail closed.

### Resolver caching

Gate configuration changes infrequently compared with cluster and NodePool writes.
A small TTL or revision-aware cache keyed by account ID should be evaluated before
the resolver becomes a hot-path database read on every create, update, and CAS
retry. Cache invalidation must preserve safe behavior after an administrative
change.

### Registry and generated artifacts

The registry is currently compiled Go data. Updating it requires rebuilding and
deploying the API. One option is to replace the compiled registry with a
versioned Kubernetes ConfigMap mounted by the API. This would allow registry
data to vary by deployment and region without rebuilding the image, provided
the API validates the ConfigMap before accepting it and reloads changes through
a controlled watch or restart-safe reload path. A malformed, missing, or
unavailable registry must fail closed rather than enable gates implicitly.

The ConfigMap approach would also need an ownership and rollout policy,
schema/version validation, observability for the active registry revision, and
reviewable change history. It should preserve the same generated audit artifacts
and deterministic gate resolution as the Go implementation.

The design also calls for generated audit artifacts, such as a reviewable matrix of
gates by feature set and OCP-version range. CRD variants and generated OpenAPI
artifacts should be integrated into the verification pipeline if the schema-level
feature-set model is adopted.

### Product-field adoption and E2E coverage

The core product work is to associate an actual customer-facing field with an
active gate and verify the complete request path. The cluster autoscaling
configuration discussed in the design doc is a good candidate. The
OCPSTRAT-3600 use case can guide the field selection. The candidate should be
selected only after confirming that the field is supported by the current
Seaplane API, ROSA CLI, and HyperShift/operator flow.

E2E coverage can be added later to exercise real product use cases with the
selected gated field. Gate-aware write-mode behavior is an independent extension
and is not required for the initial product-field feature-gate flow.
