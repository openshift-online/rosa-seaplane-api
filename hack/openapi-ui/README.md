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

Open [Clusters](http://127.0.0.1:8282/) and expand the account in the header to verify the API endpoint and caller ARN. To list OIDC configs, open [API Explorer](http://127.0.0.1:8282/swagger), find `GET /oidc_configs` and select **Try it out** followed by **Execute**.

**Getting `AUTHZ-DENIED-001`?** STS confirms your identity. Cedar checks permissions for each action, including `ListClusters` for the Clusters tab and `ListOIDCConfigs` for the request above. Ask whoever enrolled the account to verify the grant for your caller in the selected environment. An IAM user does not inherit a role’s grant in the same account.

Open [Features](http://127.0.0.1:8282/features) for the searchable list of console controls, instructions and known limits. The server listens on loopback. Set `SWAGGER_UI_PORT` to change the port. Stop with Ctrl+C and restart to switch accounts or environments.

**Writes affect the selected account.** In the console, use **Review request** to inspect the exact JSON, endpoint and changes before submitting. The console sends one write per confirmation. If the result is uncertain, check the resource before retrying. Provisioning requires existing AWS networking, an OIDC provider and IAM roles.
