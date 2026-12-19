# Usage

The local console requires Go and Make. It signs requests with AWS SigV4. Only Guided Create needs the ROSA CLI. No `rosa login` is required.

## Shared development accounts

Check out [rosa-seaplane](https://github.com/openshift-online/rosa-seaplane), `rosa-seaplane-api` and `rosa-seaplane-internal` side by side. Install `jq` and `uv`, then choose a command from the root of `rosa-seaplane`.

| Environment | Command                             | Shared AWS profile       |
| ----------- | ----------------------------------- | ------------------------ |
| Integration | `make int-openapi-ui`               | `rrp-int-customer`       |
| Staging     | `make stage-openapi-ui`             | `rrp-stage-customer`     |
| Ephemeral   | `make ephemeral-openapi-ui ID=1234` | `rrp-ephemeral-customer` |

Replace `1234` with a ready environment ID from `make ephemeral-list`. Omitting `ID` requires `fzf`, even with one ready environment. The launcher signs requests for the recorded region and Platform API Gateway URL. Staging and integration use `us-east-1`.

The launcher reads the shared account ID from the internal checkout and refreshes cached SAML credentials using your Kerberos ticket. Ephemeral environments share the `eph-dev` customer across regions. With `RRP_AWS_PROFILES_PRESET`, use the personal profile options below. Set `SEAPLANE_API_DIR` if your API checkout is elsewhere.

## Your own AWS account on staging or integration

You only need one checkout, [rosa-seaplane-api](https://github.com/openshift-online/rosa-seaplane-api). From its root, check your identity with the AWS CLI. Replace `default` throughout with the AWS profile you use for Seaplane.

```sh
aws sts get-caller-identity --profile default --region us-east-1
```

Check both `Account` and `Arn`. To manage Seaplane resources such as clusters and OIDC configs, the account must be enrolled in the target environment and the IAM user or role must have the relevant Cedar grants. See [staging enrollment and authorization](https://github.com/openshift-online/rosa-seaplane/blob/main/docs/staging-hosted-cluster.md#allowlisting) if you need access.

Where AWS discovery is enabled, [Account → VPCs](http://127.0.0.1:8282/account#vpcs) uses IAM authentication without enrollment or Cedar grants. Listing VPCs requires a registered installer role.

To start on **staging**, replace `123456789012` with the 12-digit account ID you expect to use. The server checks the profile against that ID at startup.

```sh
AWS_PROFILE=default EXPECTED_ACCOUNT_ID=123456789012 \
  AWS_REGION=us-east-1 API_URL=https://api.us-east-1.stg0.rosa.devshift.org \
  make openapi-ui
```

For **integration**, use the same command with `API_URL=https://api.us-east-1.int0.rosa.devshift.org`.

## Your own AWS account with the environment shortcuts

If you also have `rosa-seaplane`, all three shortcuts above accept your profile and account ID. Providing both skips the internal checkout and shared SAML setup. For example, run one of these from `rosa-seaplane` after replacing the sample values.

```sh
make int-openapi-ui CUSTOMER_PROFILE=default CUSTOMER_ACCOUNT_ID=123456789012
make stage-openapi-ui CUSTOMER_PROFILE=default CUSTOMER_ACCOUNT_ID=123456789012
make ephemeral-openapi-ui ID=1234 CUSTOMER_PROFILE=default CUSTOMER_ACCOUNT_ID=123456789012
```

## Guided Create

From the root of `rosa-seaplane-api`, run `make openapi-ui-rosa` once. It uses Git to fetch a pinned revision of [ROSA seaplane-v2](https://github.com/openshift/rosa/tree/seaplane-v2) and builds `bin/rosa-seaplane-v2`. To test another compatible build, set `ROSA_CLI_BIN` to its absolute path when starting the console. Use only a trusted binary. The server gives it the selected customer’s AWS credentials and an isolated configuration for each command.

Start the console as above and open **Clusters → [Guided Create](http://127.0.0.1:8282/guided)**.

1. Verify the AWS caller and endpoint. Choose a cluster name and a channel available to this account.
2. Create or reuse an unclaimed managed OIDC config. If the AWS provider is missing, you can create just the provider.
3. Check or create the operator roles, worker role and instance profile. Choose a fresh prefix if the existing set is incomplete. Guided Create only supports roles at the root IAM path.
4. Create an HCP network or choose an existing VPC and private subnet. For an existing network, verify DNS and egress yourself.
5. Create the cluster and its machine pool separately. Check the cluster conditions and copy the kubeconfig command when the control plane is ready. Run it locally with the same AWS identity and `ClusterAuthenticate` permission. The command uses the selected CLI binary, profile and region. It writes a private kubeconfig and runs `oc get nodes`. Keep the CLI binary in place for token refresh. Shared profiles use temporary AWS configuration files, so leave the console running and use the same file paths for subsequent `oc` commands.

**Review each command before running it.** Continue and Refresh only check resources. Each creation button runs one ROSA command. AWS charges can apply, including for the NAT gateway and workers. A failed command can leave resources behind. Refresh to check what exists before retrying.

The browser saves your selections and resource history for this endpoint, region, account and profile. Reopen Guided Create in the same browser to resume. **Start over** keeps the history. Use **Resource history → Copy list** to track cleanup. Deleting a cluster can leave AWS resources behind.

You need Seaplane permissions to list, read and create the selected resources and read the role policy mapping. The pinned CLI looks up OIDC configs and clusters on the first list page. The walkthrough also checks AWS directly with `iam:GetOpenIDConnectProvider`, `iam:GetRole`, `iam:ListAttachedRolePolicies`, `iam:GetInstanceProfile`, `cloudformation:DescribeStacks`, `ec2:DescribeSubnets` and `ec2:DescribeRouteTables`. Creating resources requires additional AWS permissions.

## Check your connection

Open [Account](http://127.0.0.1:8282/account) to list OIDC configs. Expand the account in the header to verify the API endpoint and caller ARN. You can open Account and Access directly, even without permission to list clusters.

**Getting `AUTHZ-DENIED-001`?** STS confirms your identity. Cedar checks each action separately, including `ListOIDCConfigs` and `ListClusters`. If you can list attachments, open [Access → Attachments](http://127.0.0.1:8282/access#attachments) and select **My caller**. Check both global and regional grants. A matching attachment alone does not establish effective permissions.

If you cannot inspect the grants or the action is still denied, ask whoever enrolled the account to check the caller ARN and the requested action in that environment. An IAM user does not inherit a role’s grant in the same account.

Open [Features](http://127.0.0.1:8282/features) for the searchable list of console controls, instructions and known limits. Keep the signing server on your own machine and avoid forwarding its loopback port. Set `SWAGGER_UI_PORT` to change the port. Stop with Ctrl+C and restart to switch accounts or environments.

As a temporary workaround, [AWS resource suggestions](http://127.0.0.1:8282/features#aws-suggestions) in creation forms use your selected profile directly. The forms automatically request suggestions with `ec2:DescribeVpcs`, `ec2:DescribeSubnets` and `iam:ListRoles`. If a lookup fails or you lack permission, type your own values. Account → VPCs still uses Platform API discovery and requires a registered installer role.

**Writes affect the selected account.** Review the target and request before confirming. Access changes can revoke your own permissions. In [API Explorer](http://127.0.0.1:8282/swagger), **Execute** sends the request immediately. If the result is uncertain, check the resource before retrying.

For **Create cluster** (the advanced API form), prepare the VPC, subnet, AWS IAM OIDC provider and operator roles in the target account. Select the matching unclaimed Seaplane OIDC config by name. If you cannot list configs, use **Edit JSON** to enter a known UID in `spec.oidcConfigId`.

## Query the hosted cluster

Open **Clusters → your cluster → Shell** and try `whoami`, `get nodes` or `get pods -A`. Type `help` for the supported read-only commands. You can use the `oc` or `kubectl` prefix without installing either CLI. The shell uses the current AWS profile and keeps the short-lived cluster token in the local server’s memory. No kubeconfig is needed.

Your machine must be able to reach the cluster API over HTTPS. The region needs an IAM login issuer. The console uses `ListClusters` to show the cluster, `DescribeCluster` to check its identity and endpoint before each query, and `ClusterAuthenticate` to obtain a login token. Your IAM user or role needs the corresponding Cedar grants. If `whoami` succeeds but a query is forbidden, check Kubernetes RBAC for the reported identity.

The browser tab remembers successful commands and your namespace per cluster. `clear` removes the displayed output. Avoid entering credentials or sharing sensitive object data and logs.

## Test the console

From the root of `rosa-seaplane-api`, run `make test-openapi-ui` for the Go tests and `make test-openapi-ui-js` for the JavaScript tests. Both run locally without AWS credentials. CI uses Node.js 24 for the JavaScript tests. Running the console itself requires no Node.js installation.
