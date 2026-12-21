# Seaplane SSO authorizer

This Go Lambda handles API Gateway REST `REQUEST` events for the Seaplane `/sso` route. It implements the [Python authorizer's contract](https://github.com/openshift-online/rosa-seaplane/blob/db582cd2fa11f8d50a70edc82e12d0f9bd8c6463/terraform/modules/api-gateway/sso_authorizer/authorizer.py). Building this image leaves the deployed Lambda and SSO environment unchanged.

## Request and policy

1. Read the bearer token from `Authorization`, falling back to a single `cs_jwt` cookie only when that header is absent. A malformed header prevents fallback. Missing credentials and ambiguous cookies return the exact Lambda error `Unauthorized` for API Gateway's 401 response.
2. Check that `X-Amz-Caller-Arn` is an AWS IAM user or STS assumed-role session ARN. Verify the RS256 signature using the configured realm's public keys. Check issuer, expiry, optional time constraints, the audience array and the numeric string `org_id`.
3. Check the organization against an SSM Parameter Store allowlist. An allow policy applies only to the requested method ARN. Its principal is the organization ID and its context contains `orgId`, `callerArn` and `accountId`. Invalid credentials, invalid ARNs and unlisted organizations receive a deny policy without identity context.

**Authorization boundary** — The selected ARN is caller supplied. The organization allowlist does not establish ownership of an AWS account or permission to act as the selected principal.

The authorizer rejects conflicting header values, malformed cookie headers and dot-only ARN path segments. It refuses JWKS redirects. If public keys or the allowlist cannot be loaded, the invocation fails without using expired data. Only public keys and organization IDs are cached. Logs contain a request ID and a decision reason or the allowed organization ID and ARN. The token stays out of logs, policy context and outbound requests.

## Configuration

Set `RH_SSO_ENVIRONMENT=stage` explicitly when testing with stage SSO. The default matches the Python authorizer. The execution role needs `ssm:GetParameter` on the configured parameter.

| Variable                               | Default                  | Accepted values                                                             |
| -------------------------------------- | ------------------------ | --------------------------------------------------------------------------- |
| `RH_SSO_ENVIRONMENT`                   | `production`             | `stage` or `production`                                                     |
| `RH_SSO_AUDIENCE`                      | `cloud-services`         | `cloud-services`                                                            |
| `ALLOWLIST_PARAMETER_NAME`             | `/infra/allowed_org_ids` | Parameter holding a nonempty JSON array of digit strings such as `["1234"]` |
| `JWKS_CACHE_TTL_SECONDS`               | 3600                     | 60–86400                                                                    |
| `UNKNOWN_KID_REFRESH_INTERVAL_SECONDS` | 30                       | 1–300                                                                       |
| `ALLOWLIST_CACHE_TTL_SECONDS`          | 60                       | 1–3600                                                                      |

## Build and test

Run from the repository root. Tests use synthetic tokens, generated keys, a fake clock and local substitutes for JWKS and SSM. No AWS credentials or SSO tokens are needed.

```sh
make build-sso
make test-sso COVERAGE=1
make test-image-sso
```

`make test-sso` runs under the race detector and is part of `make test-unit`. It covers policy JSON, token selection and validation, key rotation, concurrent requests, stale caches, dependency failures and credential disclosure.

`make test-image-sso` runs `make image-sso` and starts a local mock Lambda Runtime API inside the resulting read-only container with external networking disabled. It invokes the packaged authorizer, checks the error and deny responses and inspects process logs for a synthetic token. It requires Podman or Docker with Linux amd64 support. The default local tag is `localhost/rosa-seaplane-sso:<short-git-sha>`.

## Release

The [pull request](../.tekton/rosa-seaplane-sso-pull-request.yaml) and [push](../.tekton/rosa-seaplane-sso-push.yaml) pipelines prefetch this module's dependencies for a hermetic build. The target is a single Linux x86_64 image for Lambda. Both base images are pinned by digest.

Follow the [Konflux onboarding guide](https://github.com/openshift-online/rosa-seaplane/blob/main/docs/konflux-onboarding.md) to register the `rosa-seaplane-sso` component and ImageRepository under `rosa-seaplane`, configure the path-scoped PR check and arrange release to ECR. Verify the PR build before merging. Before switching API Gateway in `rosa-seaplane`, check the merged image's provenance, scan results and single-platform manifest, and pin the released image digest in the Lambda region's ECR repository.
