# rosa-custom-authorizer

Custom Lambda authorizer for the browser API Gateway in front of the
Platform API. Deployed as a container image (`package_type = "Image"`) and
referenced by the `custom-authorizer-gateway` Terraform module in
rosa-seaplane.

## What it does

Per request (REQUEST-type REST API authorizer):

1. Extracts the bearer JWT from `Authorization` and the installer role ARN
   from `X-Installer-Role-Arn`.
2. Validates the JWT against the configured OIDC issuer: JWKS fetch
   (cached, refreshed on unknown `kid`), signature, expiry, issuer match,
   and `alg=none` / HMAC rejection (asymmetric algorithms only).
3. Checks the token's org claim against the configured allowlist.
4. On success returns an Allow policy whose context carries the installer
   role ARN, org ID, and user ID — the API Gateway integration maps these
   to the `X-Installer-Role-Arn` / `X-Org-Id` / `X-User-Id` headers
   forwarded to the platform-api pods.

Any failure returns a Deny policy (gateway responds 403). A missing
`Authorization` header can additionally be rejected as 401 by configuring
it as the authorizer's identity source in API Gateway.

## Configuration (environment variables)

| Variable         | Required | Default                            | Meaning                              |
|------------------|----------|------------------------------------|--------------------------------------|
| `OIDC_ISSUER_URL`| yes      | —                                  | Expected token issuer (`iss`)        |
| `ORG_ALLOWLIST`  | yes      | —                                  | Comma-separated allowed org IDs      |
| `ORG_CLAIM`      | no       | `org_id`                           | Token claim holding the org ID       |
| `JWKS_URL`       | no       | `<issuer>/.well-known/jwks.json`   | JWKS endpoint override               |

## Build & test

From the repo root:

```bash
make test-authorizer          # unit tests
make image-authorizer         # build the multi-arch image (linux/amd64,linux/arm64;
                              #   override with PLATFORMS=...)
make image-push-authorizer    # push :latest and :$GIT_SHA manifest lists
```
