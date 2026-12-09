# Temporary hosted-cluster kubeconfig

This path is temporary. Remove it when a cluster creator can authenticate to the hosted API with their own AWS identity.

`GET /api/v0/clusters/{id}/kubeconfig` returns a kubeconfig for the hosted API. The caller must belong to the AWS account that owns the cluster, and Cedar must allow `GetClusterKubeconfig`. That action is in `AllActions` and is not in `ReadOnly`, so a describe-only grant cannot fetch cluster-admin credentials. The account id comes from the SigV4 identity, not from a caller-supplied ARN.

The file contains the hosted API address, its CA, and a one-hour token for the `cluster-creator` service account in `openshift-cluster-creator`. That account is bound to `cluster-admin`. The token is not stored by the platform. Deleting the service account is the emergency brake; an already issued token cannot be revoked on its own, and `kubectl` will not refresh a token embedded in the file.

HyperShift's admin kubeconfig stays in the management-cluster secret `{hostedClusterName}-admin-kubeconfig` in namespace `cluster-{uid}`. Clusters with no internal HostedCluster name use the customer-facing name. The platform uses that client certificate only to ask the hosted API to sign the one-hour token. The certificate is not returned and is not written to logs.

Minting runs on the management cluster that hosts the control plane:

- The management-cluster API accepts `POST /api/v0/kubeconfig-mint` only from identities in `KUBECONFIG_MINT_CALLERS`. An empty list denies every caller. An IAM role ARN also matches an assumed-role session of that role. The target must be a management cluster, the namespace must start with `cluster-`, and the secret name must end with `-admin-kubeconfig`.
- The platform API calls that route with SigV4 when `KUBECONFIG_MINTERS` lists `management-cluster-id=https://function-url` pairs. If the variable is unset the endpoint returns 503. If the cluster has no placement it returns 409.

Audit and request logs record the account, caller ARN, cluster, and allow or deny. They do not record the token or the kubeconfig, and the minted file is not written to action output.
