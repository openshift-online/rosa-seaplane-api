# Usage

The local console requires Go and Make. It signs requests with AWS SigV4. Creating infrastructure with ROSA and connecting from your terminal also require the Seaplane CLI. No `rosa login` is required.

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

## Prepare infrastructure

From the root of `rosa-seaplane-api`, run `make openapi-ui-rosa` once. It uses Git to fetch a pinned revision of [ROSA seaplane-v2](https://github.com/openshift/rosa/tree/seaplane-v2) and builds `bin/rosa-seaplane-v2`. To test another compatible build, set `ROSA_CLI_BIN` to its absolute path when starting the console. Use only a trusted binary. The server gives it the selected customer’s AWS credentials and an isolated configuration for each command.

Start the console as above. Open **[Infrastructure](http://127.0.0.1:8282/infrastructure) → Prepare infrastructure** or use **Prepare infrastructure** on the Clusters page. If you have already started a cluster, choose **Prepare new infrastructure** in the form. It stays open with your edits while you work.

1. Check your AWS caller and choose a configuration name. This suggests names for the resources and cluster.
2. Create or reuse an unclaimed managed OIDC config. If its AWS provider is missing, you can create just the provider.
3. Create or reuse the operator roles, worker role and instance profile. Preparation supports roles at the root IAM path. Choose a fresh prefix if the existing set is incomplete.
4. Create an HCP network or choose an existing VPC and private subnet. A new stack’s private zone uses the configuration name. Match it to the cluster name or, for a DNS reservation, its **Internal name**. The reservation must appear in the form’s list so it can check the internal name. For reused networks, check private DNS and egress yourself.
5. Review the summary. **Create cluster** opens the standard form. **Use in cluster form** returns to the form you started with.

**Review each CLI command before running it.** A NAT gateway and other AWS resources can incur charges. A failed command can leave resources behind. Refresh the step to check what exists before retrying.

The browser saves named configurations and resource history for this endpoint, region, account and profile. It imports the previous Guided Create draft once. On **Infrastructure**, select a name to inspect its resources, **Verify** to recheck them, or **Resume setup** to continue. Verification stops if the issuer is claimed and marks the configuration **In use**. **Forget** removes the local record and history. Copy the list first if you need it for cleanup. AWS resources can outlive a cluster.

You need Seaplane permissions to list, read and create the selected resources and read the role policy mapping. The pinned CLI looks up existing OIDC configs on the first list page when creating roles or a provider. The walkthrough also checks AWS directly with `iam:GetOpenIDConnectProvider`, `iam:GetRole`, `iam:ListAttachedRolePolicies`, `iam:GetInstanceProfile`, `cloudformation:DescribeStacks`, `ec2:DescribeSubnets` and `ec2:DescribeRouteTables`. Creating resources requires additional AWS permissions.

## Check your connection

Open [Account](http://127.0.0.1:8282/account) to list OIDC configs. Expand the account in the header to verify the API endpoint and caller ARN. You can open Account and Access directly, even without permission to list clusters.

**Getting `AUTHZ-DENIED-001`?** STS confirms your identity. Cedar checks each action separately, including `ListOIDCConfigs` and `ListClusters`. If you can list attachments, open [Access → Attachments](http://127.0.0.1:8282/access#attachments) and select **My caller**. Check both global and regional grants. A matching attachment alone does not establish effective permissions.

If you cannot inspect the grants or the action is still denied, ask whoever enrolled the account to check the caller ARN and the requested action in that environment. An IAM user does not inherit a role’s grant in the same account.

Open [Features](http://127.0.0.1:8282/features) for the searchable list of console controls, instructions and known limits. Keep the signing server on your own machine and avoid forwarding its loopback port. Set `SWAGGER_UI_PORT` to change the port. Stop with Ctrl+C and restart to switch accounts or environments.

As a temporary workaround, [AWS resource suggestions](http://127.0.0.1:8282/features#aws-suggestions) in creation forms use your selected profile directly. The forms automatically request suggestions with `ec2:DescribeVpcs`, `ec2:DescribeSubnets` and `iam:ListRoles`. If a lookup fails or you lack permission, type your own values. Account → VPCs still uses Platform API discovery and requires a registered installer role.

**Writes affect the selected account.** Review the target and request before confirming. Access changes can revoke your own permissions. In [API Explorer](http://127.0.0.1:8282/swagger), **Execute** sends the request immediately. If the result is uncertain, check the resource before retrying.

## Create a cluster

Open **Clusters → Create cluster**. Select a saved infrastructure configuration or enter the prerequisites yourself. The form checks saved resources before filling the OIDC and AWS fields. It keeps an existing name, channel, DNS reservation and advanced settings. A custom role override still takes precedence. Review the generated JSON and confirm the request to create the cluster. If you cannot list OIDC configs, **Edit JSON** lets you supply a known UID in `spec.oidcConfigId`.

Choose **Create node pool** after submission to review worker settings in the existing form. You can also add workers later from **Node pools**. Check **Conditions** on the cluster for provisioning progress.

## Query the hosted cluster

Open **Clusters → your cluster → Shell** and try `whoami`, `version`, `get nodes` or `get pods -A`. Type `help` for the supported read-only commands. You can use the `oc` or `kubectl` prefix without installing either CLI. The browser shell uses the current AWS profile and keeps the short-lived cluster token in the local server’s memory. No kubeconfig is needed.

Select **Describe** in a results table or run `describe pod/NAME -n NAMESPACE`. The console summarizes supported objects and shows up to 50 related events per object. Use `describe pods -A -l app=web` to inspect up to 10 matches. Add `--show-events=false` to skip event lookups.

Your machine must be able to reach the cluster API over HTTPS. The region needs an IAM login issuer. The console uses `ListClusters` to show the cluster, `DescribeCluster` to check its identity and endpoint before each query, and `ClusterAuthenticate` to obtain a login token. Your IAM user or role needs the corresponding Cedar grants. If `whoami` succeeds but a query is forbidden, check Kubernetes RBAC for the reported identity.

The browser tab remembers successful commands and your namespace per cluster. `clear` removes the displayed output. Avoid entering credentials or sharing sensitive object data and logs.

### Connect from your terminal

For the full CLI, install `oc` or `kubectl` and build the Seaplane CLI with `make openapi-ui-rosa` in `rosa-seaplane-api`. In **Shell**, choose **Terminal access → Copy command** or type `connect`. Paste the command into bash or zsh. It runs `rosa create kubeconfig` for the selected cluster and profile and starts a shell with a temporary kubeconfig. Try `oc get nodes` or `kubectl get nodes`. Your full cluster permissions apply, including writes if authorized.

Keep the console running for shared AWS profiles. Its launcher owns the temporary AWS configuration. Type `exit` to close the shell and remove the temporary kubeconfig. Your original shell and kubeconfig stay unchanged.

## Test the console

From the root of `rosa-seaplane-api`, run `make test-openapi-ui` for the Go tests and `make test-openapi-ui-js` for the JavaScript tests. Both run locally without AWS credentials. CI uses Node.js 24 for the JavaScript tests. Running the console itself requires no Node.js installation.
