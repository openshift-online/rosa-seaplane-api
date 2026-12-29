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

## Discover and prepare infrastructure

Open [Infrastructure](http://127.0.0.1:8282/infrastructure) or click **Refresh** to read the current Seaplane and AWS inventory. No saved setup or ROSA CLI is needed to browse. Select a configuration name to inspect its resources. **In use** identifies a visible cluster or a claimed OIDC issuer. Visible clusters have a **View cluster** link. A missing permission leaves other results visible and can make a status **Unknown**.

Under **Individual resources**, inspect OIDC configurations, AWS providers, operator roles, worker profiles, VPCs, subnets and HCP stacks. For eligible issuers, role sets and networks, **Use in setup** opens the walkthrough with your selection. Providers and worker profiles are available for inspection. IAM is account-wide. Networks and stacks are regional. A resource without a visible cluster reference may still be in use.

After cluster deletion, the console can suggest an unclaimed managed issuer and a role prefix when all seven operator roles trust the same provider. A matching private DNS name can suggest a network. Choose **Review suggestion** to confirm each selection. Discovery never runs a creation command or approves a step.

AWS discovery temporarily uses your current profile directly. Listing resources uses `iam:ListOpenIDConnectProviders`, `iam:ListRoles`, `iam:ListInstanceProfiles`, `ec2:DescribeVpcs`, `ec2:DescribeSubnets` and `cloudformation:DescribeStacks`. Seaplane discovery uses `ListClusters` and `ListOIDCConfigs`.

### Prepare infrastructure

Only infrastructure creation and terminal access need the [seaplane-v2 ROSA CLI](https://github.com/openshift/rosa/tree/seaplane-v2). If you already have a compatible build, export its absolute path as `ROSA_CLI_BIN` before starting the console. To build it from a fresh checkout, run the following in a directory of your choice.

```sh
git clone --branch seaplane-v2 --single-branch https://github.com/openshift/rosa.git
make -C rosa rosa
export ROSA_CLI_BIN="$PWD/rosa/rosa"
```

If `ROSA_CLI_BIN` is unset, the console looks for `bin/rosa-seaplane-v2` in the API checkout. Use a trusted build. The console passes the selected customer's AWS credentials to the CLI and isolates its configuration for each command.

Start the console as above. Open **[Infrastructure](http://127.0.0.1:8282/infrastructure) → Prepare infrastructure** or use **Prepare infrastructure** on the Clusters page. If you have already started a cluster, choose **Prepare new infrastructure** in the form. It stays open with your edits while you work.

1. Check your AWS caller and choose a configuration name. This suggests names for the resources and cluster.
2. Create or reuse an unclaimed managed OIDC config. If its AWS provider is missing, you can create just the provider.
3. Create or reuse the operator roles, worker role and instance profile. Preparation supports roles at the root IAM path. Choose a fresh prefix if the existing set is incomplete.
4. Create an HCP network, select an existing HCP stack or choose a VPC and private subnet. For a stack, the console checks its ID, private zone and first private subnet. Match the configuration name to the cluster name or, for a DNS reservation, its **Internal name**. The reservation must appear in the form’s list so it can check the internal name. For manually selected networks, check private DNS and egress yourself.
5. Review the summary. **Create cluster** opens the standard form. **Use in cluster form** returns to the form you started with.

**Review each CLI command before running it.** A NAT gateway and other AWS resources can incur charges. A failed command can leave resources behind. Refresh the step to check what exists before retrying.

The browser saves your selections, verification results and resource history for this endpoint, region, account and profile. It imports the previous Guided Create draft once. Matching cluster references and saved setups share a row. **Verify** rechecks completed saved setups without a known owner. It stops if the issuer is claimed. **Resume setup** continues a draft. **Forget saved setup** removes only the local record and history. Live resources remain visible. Copy the history first if you need it for cleanup.

You need Seaplane permissions to list, read and create the selected resources and read the role policy mapping. Before creating roles or a provider, the console checks that the OIDC config appears on the first page of results. The walkthrough also checks AWS directly with `iam:GetOpenIDConnectProvider`, `iam:GetRole`, `iam:ListAttachedRolePolicies`, `iam:GetInstanceProfile`, `cloudformation:DescribeStacks`, `ec2:DescribeSubnets` and `ec2:DescribeRouteTables`. Creating resources requires additional AWS permissions.

## Check your connection

Open [Account](http://127.0.0.1:8282/account) to list OIDC configs. Expand the account in the header to verify the API endpoint and caller ARN. You can open Account and Access directly, even without permission to list clusters.

**Getting `AUTHZ-DENIED-001`?** STS confirms your identity. Cedar checks list and detail requests separately. For example, the cluster table uses `ListClusters`, while a cluster link uses `DescribeCluster`. Opening a node pool requires `DescribeCluster` and `DescribeNodePool` so the console can verify its parent. If you can list attachments, open [Access → Attachments](http://127.0.0.1:8282/access#attachments) and select **My caller**. Check both global and regional grants. A matching attachment alone does not establish effective permissions.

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

Your machine must be able to reach the cluster API over HTTPS. The region needs an IAM login issuer. The shell uses `DescribeCluster` to check the cluster identity and endpoint before each query and `ClusterAuthenticate` to obtain a login token. You only need `ListClusters` to browse the inventory. If `whoami` succeeds but a query is forbidden, check Kubernetes RBAC for the reported identity.

The browser tab remembers successful commands and your namespace per cluster. `clear` removes the displayed output. Avoid entering credentials or sharing sensitive object data and logs.

### Connect from your terminal

Install `oc` or `kubectl` and [configure the Seaplane CLI](#prepare-infrastructure). In **Shell**, choose **Terminal access → Copy command** or type `connect`. Paste the command into bash or zsh. It runs `rosa create kubeconfig` for the selected cluster and profile and starts a shell with a temporary kubeconfig. Try `oc get nodes` or `kubectl get nodes`. Your full cluster permissions apply, including writes if authorized.

Keep the console running for shared AWS profiles. Its launcher owns the temporary AWS configuration. Type `exit` to close the shell and remove the temporary kubeconfig. Your original shell and kubeconfig stay unchanged.

## Test the console

From the root of `rosa-seaplane-api`, run `make test-openapi-ui` for the Go tests and `make test-openapi-ui-js` for the JavaScript tests. Both run locally without AWS credentials. CI uses Node.js 24 for the JavaScript tests. Running the console itself requires no Node.js installation.
