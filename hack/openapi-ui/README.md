## Usage

Start the local development console from the [rosa-seaplane](https://github.com/openshift-online/rosa-seaplane) checkout. Keep `rosa-seaplane-api` and `rosa-seaplane-internal` alongside it. The default launcher needs Go, `jq`, `uv` and a valid Kerberos ticket when cached SAML credentials need refreshing.

```sh
make int-openapi-ui
```

Open [Console](http://127.0.0.1:8282/) or [API Explorer](http://127.0.0.1:8282/swagger). The default customer is `rrp-int-customer` in integration, `us-east-1`. The launcher reads the shared customer ID from the internal accounts file and handles credential refresh.

To select your own enrolled customer, use an authenticated local AWS profile and its expected 12-digit account ID. This mode skips the internal accounts file and SAML setup.

```sh
make int-openapi-ui CUSTOMER_PROFILE=my-customer CUSTOMER_ACCOUNT_ID=123456789012
```

If you only have the API checkout, run the underlying server from its root with your own profile.

```sh
AWS_PROFILE=my-customer EXPECTED_ACCOUNT_ID=123456789012 \
  AWS_REGION=us-east-1 API_URL=https://api.us-east-1.int0.rosa.devshift.org \
  make openapi-ui
```

The server checks the caller with STS, verifies the expected account, binds to loopback and signs requests with SigV4. Check the profile, account and region in the header. Expand the identity to see the endpoint and caller ARN. Stop with Ctrl+C and restart to switch accounts. Set `SWAGGER_UI_PORT` to change the port or `SEAPLANE_API_DIR` to point the launcher at another API checkout.

**Writes affect the selected account.** Use **Review request** to inspect the exact JSON, endpoint and changes before submitting. The console sends one write per confirmation. If the result is uncertain, check the resource before retrying. Provisioning requires existing AWS networking, an OIDC provider and IAM roles.

## Features

The tables describe the dedicated console controls. **Yes** means implemented. **Partial** identifies the specific limitation. **Gated** requires an explicit account grant and regional support. **No** means there is no dedicated console control. The API still validates every request and applies account permissions.

| Workflow                                                    | Available | Behavior                                                                                                                                                      |
| ----------------------------------------------------------- | --------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Cluster inventory                                           | Yes       | Search by name, filter by phase, refresh manually or every 15, 30 or 60 seconds.                                                                              |
| Cluster details                                             | Yes       | Overview, preflight checks, conditions, configuration, eligible channels, raw JSON and copy.                                                                  |
| Node pools                                                  | Yes       | Cluster-scoped table, individual overview, configuration, conditions, raw JSON and copy.                                                                      |
| Rendered HyperShift                                         | Yes       | Compare the saved spec and operator snapshot. Show differences or all fields, and copy either full JSON object. The snapshot shows desired state and can lag. |
| Create                                                      | Yes       | Cluster, node pool and managed or unmanaged OIDC config. Choose issuer URL, secret ARN and installer role ARN for unmanaged OIDC.                             |
| Edit                                                        | Yes       | Cluster and node pool PATCH with current values, changed fields, JSON preview and a fresh read before submission. The check is not an atomic lock.            |
| Drafts                                                      | Yes       | Search settings by name or field path. Generate JSON, paste or edit it directly, review, go back and correct API errors. Drafts are held in memory.           |
| Image mirrors                                               | Yes       | List digest mirrors. Create, replace destinations or delete an entry on a Ready cluster.                                                                      |
| API Explorer                                                | Yes       | Swagger UI for operations in the local OpenAPI document. Some console routes, including rendered snapshots, are absent from that document.                    |
| Target selection                                            | Yes       | Shared integration customer or your own enrolled AWS profile at startup.                                                                                      |
| Staging, ephemeral presets and in-browser account switching | No        | The integration launcher targets integration only.                                                                                                            |
| AWS resource provisioning                                   | No        | Supply existing resources. The console does not create networks, roles, queues or AWS OIDC providers.                                                         |
| Other lifecycle actions                                     | No        | No dedicated cluster, node pool or OIDC deletion, DNS reservation creation, access-control labels, token generation or account administration.                |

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
