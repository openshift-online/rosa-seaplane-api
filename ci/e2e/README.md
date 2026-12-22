# E2E suites (`ci/e2e/`)

Each subdirectory is one **e2e suite** with an executable `run` entry point. The
generic `rosa-seaplane-e2e-run` step (part of the `rosa-seaplane-ephemeral-e2e-v2`
workflow in [openshift/release](https://github.com/openshift/release/tree/master/ci-operator/config/openshift-online/rosa-seaplane-api))
discovers every `ci/e2e/<suite>/run` across the checked-out repos and runs the
ones named in `E2E_SUITES`, in parallel. Suites are independent - no shared
state, no ordering - except that `E2E_SUITE_ENV` applies the same values to
every suite in a run: don't set `CLUSTER_NAME` there when selecting more than
one `rosa-cli-*` profile suite together, or they'll collide on one cluster
name instead of each generating their own.

Two jobs in this repo consume this directory:

| Job                                                                                                                                                                         | Schedule                                      | Default `E2E_SUITES`                                                               |
| --------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------- | ---------------------------------------------------------------------------------- |
| [`on-demand-e2e-v2`](https://prow.ci.openshift.org/job-history/gs/test-platform-results/pr-logs/directory/pull-ci-openshift-online-rosa-seaplane-api-main-on-demand-e2e-v2) | Pre-submit (manual, `/test on-demand-e2e-v2`) | `api zoa rosa-cli monitoring lifecycle`                                            |
| [`weekly-rosacli-basic`](https://prow.ci.openshift.org/job-history/gs/test-platform-results/logs/periodic-ci-openshift-online-rosa-seaplane-api-main-weekly-rosacli-basic)  | Fridays at 20:00 UTC (3PM EST)                | `rosa-cli-basic rosa-cli-basic-2 rosa-cli-fips rosa-cli-advanced rosa-cli-private` |

(`zoa` is discovered from `rosa-seaplane-zoa`'s own `ci/e2e/zoa/run`, not this repo.)

## Entry-point contract

Every `run` script resolves the repo root via `git`, reads inputs from the
environment (`e2e.env` / `E2E_SUITE_ENV`), runs the suite's underlying `make`
target, and exits non-zero on failure with JUnit + logs in `$ARTIFACT_DIR`
(`TEST_OUTPUT_DIR` honors `ARTIFACT_DIR`). It must be executable (`100755`) -
discovery silently skips files without the bit - and isolated, cleaning up
anything it creates.

Most suites follow a 1:1 `<suite>` → `test-e2e-<suite>` naming convention, but
the five `rosa-cli-*` profile suites (below) all call the same
`make test-e2e-rosa-cli` target - each `run` script just hardcodes a different
`TEST_PROFILE` (and, for `rosa-cli-basic`/`rosa-cli-basic-2`, a different
`E2E_SEAPLANE_PHASES`) before dispatching to it. This lets several profile
suites be selected together in one `E2E_SUITES` list and run concurrently
without colliding: `TEST_PROFILE` must stay hardcoded per suite rather than
read from the environment, since `E2E_SUITE_ENV` applies the same values to
every suite selected in a run.

The hardcoded `TEST_PROFILE`/`E2E_SEAPLANE_PHASES` only take effect when
`ROSA_LABEL_FILTER` and `ROSA_SKIP` are both unset. If a caller sets either
(via `E2E_SUITE_ENV`), `test-e2e-rosa-cli` takes rosa's legacy direct-ginkgo
path instead of the phased, profile-driven one - the suite still runs, but
not against the profile or phases this README documents.

## Suites

| Suite                 | Make target                    | Cluster | Required env                       | Area                                                                                                                                                                                                                                                                                                                               |
| --------------------- | ------------------------------ | ------- | ---------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| **api**               | `test-e2e-api`                 | No      | `BASE_URL`                         | Platform API over HTTP: OIDC config lifecycle, rate limiting, authorization, rendered resources.                                                                                                                                                                                                                                   |
| **monitoring**        | `test-e2e-platform-monitoring` | No      | `BASE_URL`, `RHOBS_API_URL`        | Observability + alerting via RHOBS/Thanos.                                                                                                                                                                                                                                                                                         |
| **rosa-cli**          | `test-e2e-rosa-cli`            | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE` | Builds the rosa CLI and runs rosa's own seaplane e2e (CLI surface), profile/label-driven. Legacy single-profile suite; unaffected by the `rosa-cli-*` profile suites below.                                                                                                                                                        |
| **rosa-cli-basic**    | `test-e2e-rosa-cli`            | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE` | `rosa-seaplane-basic` profile, day1 phases only (`day1 day1-readiness day1-post day1-supplemental day1-negative`; ~50min) - no `destroy` phase in this list, so its cluster is torn down by rosa's own exit-time safety net (see "AWS Account Cleanup"), not an explicit phase. The day2/destroy half lives in `rosa-cli-basic-2`. |
| **rosa-cli-basic-2**  | `test-e2e-rosa-cli`            | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE` | `rosa-seaplane-basic` profile, day2/destroy phases by default (`day1 day1-readiness day2 destroy destroy-post`; ~57min) - provisions its own cluster independently of `rosa-cli-basic`. If `E2E_SKIP_CLEANUP` is set without a custom `ROSA_LABEL_FILTER`, `destroy`/`destroy-post` don't run and the cluster is retained instead. |
| **rosa-cli-fips**     | `test-e2e-rosa-cli`            | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE` | `rosa-seaplane-fips` profile, full phased lifecycle.                                                                                                                                                                                                                                                                               |
| **rosa-cli-advanced** | `test-e2e-rosa-cli`            | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE` | `rosa-seaplane-advanced` profile, full phased lifecycle. May require `OCP_IMAGE`/`SEAPLANE_VERSION` depending on the profile's configured release version.                                                                                                                                                                         |
| **rosa-cli-private**  | `test-e2e-rosa-cli`            | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE` | `rosa-seaplane-private` profile, full phased lifecycle. May require `OCP_IMAGE`/`SEAPLANE_VERSION` depending on the profile's configured release version.                                                                                                                                                                          |
| **lifecycle**         | `test-e2e-lifecycle`           | Yes     | `BASE_URL`, `CUSTOMER_AWS_PROFILE`, `E2E_MC_KUBECONFIG` | Core acceptance suite: provisions its own HCP via the clientset (rosa CLI for VPC/IAM/OIDC); asserts DNS reservation, managed ingress DNS + DNS01 cert, KAS DNS/TLS, alert silencing, the `hcp:hostedcluster_available` metric, nodepool scaling, and teardown.                                                                    |

The lifecycle job runs once with managed OIDC and once with unmanaged OIDC. The unmanaged run checks the placed management cluster's ExternalSecret and verifies a guest service-account token against the customer issuer. Supply a kubeconfig for the target MC, or a multi-cluster kubeconfig with contexts named for the placement IDs. JUnit reports are under `managed/` and `unmanaged/`.

Before either suite runs, prepare the dedicated customer account with the matched Seaplane CLI's `rosa create account-roles` command. Use the account's configured prefix and IAM path. The role belongs to the account and survives per-config cleanup. The API OIDC lifecycle requires distinct `CUSTOMER_AWS_PROFILE` and `RC_AWS_PROFILE` identities for source provisioning and regional copy verification. The lifecycle job's CLI pin must support role-free unmanaged creation and cleanup.

## Cluster naming

| Suite(s)                                                       | Default `CLUSTER_NAME` pattern                 | Override           |
| -------------------------------------------------------------- | ---------------------------------------------- | ------------------ |
| `rosa-cli-basic`, `-basic-2`, `-fips`, `-advanced`, `-private` | `<CLUSTER_PREFIX>fvt-<4 hex chars>`            | `CLUSTER_NAME`     |
| `rosa-cli` (legacy)                                            | `<CLUSTER_PREFIX>hf-<4 hex chars>`             | `CLUSTER_NAME`     |
| `lifecycle`                                                    | `<CLUSTER_PREFIX>lifecycle-long-<8 hex chars>` | `HCP_CLUSTER_NAME` |

`fvt-` distinguishes the profile suites' clusters from other e2e jobs'
`hf-`-named ones when triaging leaks (see "AWS Account Cleanup"). Both
patterns truncate `CLUSTER_PREFIX` to fit the rosa sanity spec's 18-character
limit (e.g. `eph-4f37fc-` → `eph-4f37fcfvt-a1b2`). `lifecycle`'s name is
deliberately long to exercise the DNSReservation path.

## Upgrade channels

The API, CLI and lifecycle suites default to `candidate-5.1`. Managed ingress DNS and DNS01 require OpenShift `5.1.0-ec.2` or newer. The API suite uses the regional account. The CLI and lifecycle suites use the customer account.

To use a private channel such as `candidate-5.1`, set `app.clusterUpgradeTestControls` to `true` in the platform API Helm chart **only in non-production**. The platform account must also grant `PrivateUpgradeChannels` explicitly to both test accounts. The ephemeral CI setup initializes unconfigured test accounts and preserves existing policies.

Before running against a standing environment, call `GET /api/v0/channels` as each test identity. Verify that both can see the requested channel and that it has an installable default.

To exercise another supported channel, set `SEAPLANE_API_E2E_CHANNEL` (API), `SEAPLANE_CHANNEL` (CLI) or `SEAPLANE_E2E_CHANNEL` (lifecycle).

## Notes

- A suite in `E2E_SUITES` but absent from the checked-out source fails the job
  (`unknown suite '<name>'`) **before any suite starts** - so one typo or a lagging
  deployment pin can take down an otherwise-working suite in the same run, not just
  the unrecognized one. That source is the **deployed** component pin, so a new
  suite only runs once the provisioned pin advances past the commit adding its
  `run` script.
- Each selected suite gets its own `E2E_SUITE_TIMEOUT` (default `1h`, set per-job
  in the `openshift/release` config) applied independently via `timeout(1)` -
  sizing it covers one suite's own full lifecycle, not the sum of suites run in
  parallel.
- Specs needing an optional endpoint (`E2E_ALERTMANAGER_URL`, `E2E_RHOBS_API_URL`)
  skip when it is unset rather than failing. In CI the rosa-seaplane pre-suite
  exports `E2E_ALERTMANAGER_URL` (Alertmanager tunnel); to run the `lifecycle`
  silence specs locally, `source ci/alertmanager-forward.sh && start_alertmanager_forward`
  from a rosa-seaplane checkout first.

## AWS Account Cleanup

Failed or interrupted suites can leak the HCP clusters and VPCs they create.

On the phased path (`ROSA_LABEL_FILTER` and `ROSA_SKIP` both unset), cleanup
for the `rosa-cli-*` suites isn't tied to whether `destroy` is one of the
selected phases: rosa's `hack/e2e-seaplane-day1-day2.sh` sets an exit-time
trap that destroys the cluster if no explicit `destroy` phase already did -
so even `rosa-cli-basic` (which never selects `destroy`) gets torn down,
_unless_ `E2E_SEAPLANE_KEEP_CLUSTER` is set (which `E2E_SKIP_CLEANUP` sets
when no custom `ROSA_LABEL_FILTER` is given - see `rosa-cli-basic-2` above),
in which case the trap deliberately skips destroying too. Setting either
`ROSA_LABEL_FILTER` or `ROSA_SKIP` takes the direct-ginkgo path instead, which
never runs that script - teardown there depends entirely on whichever ginkgo
specs were selected. Either way, the trap, the explicit `destroy` phase, and
the filtered path's own specs can all still fail or leave resources behind.
See
[rosa-seaplane's `ci/janitor/README.md`](https://github.com/openshift-online/rosa-seaplane/blob/main/ci/janitor/README.md)
for the aws-nuke-based safety net that cleans up anything left behind.
