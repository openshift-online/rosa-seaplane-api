## Usage

The local console requires Go and Make. It signs requests with AWS SigV4. You can use it without the ROSA CLI or `rosa login`.

**Shared development account on integration**

Check out [rosa-seaplane](https://github.com/openshift-online/rosa-seaplane), `rosa-seaplane-api` and `rosa-seaplane-internal` side by side. Install `jq` and `uv`, then run this command from the root of `rosa-seaplane`.

```sh
make int-openapi-ui
```

The launcher selects `rrp-int-customer` in `us-east-1` and reads its account ID from the internal checkout. It refreshes cached SAML credentials using your Kerberos ticket. Set `SEAPLANE_API_DIR` if your API checkout is elsewhere.

**Your own AWS account on staging or integration**

You only need one checkout, [rosa-seaplane-api](https://github.com/openshift-online/rosa-seaplane-api). From its root, check your identity with the AWS CLI. Replace `default` throughout with the AWS profile you use for Seaplane.

```sh
aws sts get-caller-identity --profile default --region us-east-1
```

Check both `Account` and `Arn`. The account must be enrolled in the target environment, and the IAM user or role must have a Cedar grant for the requested action. See [staging enrollment and authorization](https://github.com/openshift-online/rosa-seaplane/blob/main/docs/staging-hosted-cluster.md#allowlisting) if you need access.

To start on **staging**, replace `123456789012` with the 12-digit account ID you expect to use. The server checks the profile against that ID at startup.

```sh
AWS_PROFILE=default EXPECTED_ACCOUNT_ID=123456789012 \
  AWS_REGION=us-east-1 API_URL=https://api.us-east-1.stg0.rosa.devshift.org \
  make openapi-ui
```

For **integration**, use the same command with `API_URL=https://api.us-east-1.int0.rosa.devshift.org`. Alternatively, run this shortcut from the root of `rosa-seaplane` with your profile and account ID. It skips the internal checkout and SAML setup.

```sh
make int-openapi-ui CUSTOMER_PROFILE=default CUSTOMER_ACCOUNT_ID=123456789012
```

**Check your connection**

Open the [Console](http://127.0.0.1:8282/) and expand the account in the header to verify the API endpoint and caller ARN. To list OIDC configs, open [API Explorer](http://127.0.0.1:8282/swagger), find `GET /oidc_configs` and select **Try it out** followed by **Execute**.

**Getting `AUTHZ-DENIED-001`?** STS confirms your identity. Cedar checks permissions for each action, including `ListClusters` for the console home page and `ListOIDCConfigs` for the request above. Ask whoever enrolled the account to verify the grant for your caller in the selected environment. An IAM user does not inherit a role’s grant in the same account.

The server listens on loopback. Set `SWAGGER_UI_PORT` to change the port. Stop with Ctrl+C and restart to switch accounts or environments.

**Writes affect the selected account.** In the console, use **Review request** to inspect the exact JSON, endpoint and changes before submitting. The console sends one write per confirmation. If the result is uncertain, check the resource before retrying. Provisioning requires existing AWS networking, an OIDC provider and IAM roles.

## Features

The tables describe the dedicated console controls. **Yes** means implemented. **Partial** identifies the specific limitation. **Gated** requires an explicit account grant and regional support. **No** means there is no dedicated console control. The API still validates every request and applies account permissions.

| Workflow                        | Available | Behavior                                                                                                                                                      |
| ------------------------------- | --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Cluster inventory               | Yes       | Search by name, filter by phase, refresh manually or every 15, 30 or 60 seconds.                                                                              |
| Cluster details                 | Yes       | Overview, preflight checks, conditions, configuration, eligible channels, raw JSON and copy.                                                                  |
| Node pools                      | Yes       | Cluster-scoped table, individual overview, configuration, conditions, raw JSON and copy.                                                                      |
| Rendered HyperShift             | Yes       | Compare the saved spec and operator snapshot. Show differences or all fields, and copy either full JSON object. The snapshot shows desired state and can lag. |
| Create                          | Yes       | Cluster, node pool and managed or unmanaged OIDC config. Choose issuer URL, secret ARN and installer role ARN for unmanaged OIDC.                             |
| OIDC config inventory           | Partial   | List OIDC configs with `GET /oidc_configs` in API Explorer. The cluster form suggests eligible configs.                                                       |
| Edit                            | Yes       | Cluster and node pool PATCH with current values, changed fields, JSON preview and a fresh read before submission. The check is not an atomic lock.            |
| Drafts                          | Yes       | Search settings by name or field path. Generate JSON, paste or edit it directly, review, go back and correct API errors. Drafts are held in memory.           |
| Image mirrors                   | Yes       | List digest mirrors. Create, replace destinations or delete an entry on a Ready cluster.                                                                      |
| API Explorer                    | Yes       | Swagger UI for operations in the local OpenAPI document. Some console routes, including rendered snapshots, are absent from that document.                    |
| Target selection                | Yes       | Use the shared integration customer or your own AWS profile. Set `API_URL` with `make openapi-ui` to choose staging or integration.                           |
| Staging and ephemeral shortcuts | No        | `make int-openapi-ui` always selects integration. Use an explicit API URL for other environments.                                                             |
| In-browser account switching    | No        | Stop the server and restart with the new profile and account ID.                                                                                              |
| AWS resource provisioning       | No        | Supply existing resources. The console does not create networks, roles, queues or AWS OIDC providers.                                                         |
| Other lifecycle actions         | No        | No dedicated cluster, node pool or OIDC deletion, DNS reservation creation, access-control labels, token generation or account administration.                |

**Cluster settings**

| Feature                                  | Available | Controls and limits                                                                                                                                                                                      |
| ---------------------------------------- | --------- | -------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Release selection                        | Yes       | Install channel, eligible channel suggestions on edit and upgrade acknowledgements. Seaplane resolves the install image.                                                                                 |
| Test release controls                    | Gated     | Exact version pin, suspend automatic upgrades and raw install image. Configuration shows the account feature set and explicit overrides.                                                                 |
| Identity and DNS                         | Yes       | OIDC and DNS reservation UID suggestions or manual UIDs, automatic allocation and base domain prefix at creation.                                                                                        |
| AWS infrastructure                       | Yes       | Region from the target, VPC, zone, subnet, ROSA role prefix and role ARN overrides.                                                                                                                      |
| Advanced AWS                             | Yes       | Multi-architecture flag, shared VPC and service endpoint overrides. Complex settings accept JSON.                                                                                                        |
| PrivateLink and Spot                     | Yes       | Additional allowed principals and optional regional SQS interruption queue URL.                                                                                                                          |
| Installation networks                    | Yes       | Network type, machine, pod and service CIDRs, host prefix, node CIDR allocation, API server allowed CIDRs, advertise address and port.                                                                   |
| Install capabilities and etcd backups    | Yes       | Enabled and disabled capabilities and AWS KMS key ARN for backup artifacts.                                                                                                                              |
| Cluster autoscaler                       | Yes       | Scaling mode, total nodes, provision time, pod grace period, priority threshold, ignored labels, expanders, free capacity difference, client burst and QPS, scale-down delays, duration and utilization. |
| Automatic node provisioning              | Yes       | Karpenter AWS role ARN. Requires a compatible environment.                                                                                                                                               |
| Scheduler and ingress                    | Yes       | Scheduler profile and console or downloads component routes with optional certificate Secret references.                                                                                                 |
| Proxy and trust                          | Yes       | HTTP, HTTPS, no-proxy and PEM trust bundle. Omit a redacted bundle to keep it. Use CLEAR to remove it.                                                                                                   |
| Registries                               | Yes       | Import rules, allowed, blocked and insecure registries, plus a registry-to-PEM JSON map.                                                                                                                 |
| Zero egress                              | Yes       | Install-only property. Requires service mirrors in the region.                                                                                                                                           |
| AWS tags and properties                  | Yes       | Tags replace the full map. Properties merge by key.                                                                                                                                                      |
| Expiration                               | Yes       | UTC expiration and clearing the timestamp. Expiration triggers deletion.                                                                                                                                 |
| Delete protection                        | Partial   | Can request the API setting. Enforcement has not been verified.                                                                                                                                          |
| Scheduled control plane upgrade policies | No        | The console uses channel changes.                                                                                                                                                                        |
| Kernel argument allowlist                | No        | The service has not activated SeaplaneMachineConfig.                                                                                                                                                     |
| Platform-managed fields                  | No        | Includes endpoint access forced to PublicAndPrivate, FIPS, DNS zone IDs, service-owned image sources, pull secrets and SSH keys.                                                                         |

**Node pool settings**

| Feature                          | Available | Controls and limits                                                                                                                   |
| -------------------------------- | --------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| Parent and release               | Yes       | The selected cluster is the parent. AWS setup copies its current image. Omit the image to inherit at render time, or set an override. |
| Scaling                          | Yes       | Fixed count including zero, or minimum and maximum autoscaling. Switching modes clears the previous mode.                             |
| AWS compute                      | Yes       | Instance type, instance profile, subnet and additional security group IDs. Worker architecture follows the instance type.             |
| Placement                        | Yes       | On-Demand, Spot with optional maximum price, capacity blocks, reservation ID and preference, tenancy.                                 |
| OS and storage                   | Yes       | Linux or Windows and root volume size at creation, plus custom AMI override.                                                          |
| EC2 metadata                     | Yes       | Require or allow optional IMDS tokens at creation.                                                                                    |
| Node labels, taints and AWS tags | Yes       | Replace or clear each collection. Labels use spec.labels. Pool tags override matching inherited cluster tags.                         |
| Repair and upgrades              | Yes       | Auto-repair, max unavailable and max surge as numbers or percentages, drain timeout and volume detach timeout.                        |
| Configuration and tuning         | Yes       | Existing ConfigMap names for node configuration and tuning.                                                                           |
| Platform-managed fields          | No        | No direct architecture, management strategy, root disk type, IOPS or encryption overrides.                                            |
