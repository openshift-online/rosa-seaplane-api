# Changes

## 0.1.34 Dec 23 2026

- Expose HyperShift configuration and support checks in cluster status
- Require AWS platform configuration on cluster creation
- Fix unresolved error responses and cluster references in the OpenAPI spec


## 0.1.33 Dec 17 2026

- ROSAENG-67411 | feat(api): issue AWS IAM cluster tokens
- Address CodeRabbit findings on etcd overrides, YAML safety, and verify
- ROSA-1141: Order feedback by HostedCluster generation
- ROSA-1141: Limit in-flight upgrades per management cluster
- ROSA-1141: Address cluster upgrade review feedback
- Simplify cluster upgrade scheduling and catalog configuration
- Tighten coverage of cluster upgrade rules
- Implement non-EOL cluster upgrade rules
- Implement and test regional cluster upgrades
- Move generated CRDs into api/crds with go:embed


## 0.1.32 Dec 14 2026

- ROSAENG-65209 | feat: expose list role policy mapping
- ROSAENG-65209 | feat: move role association to probe-role-association endpoint
- ROSAENG-65209 | feat: unify installer role config to role_policy_mapping endpoint
- ROSAENG-65209 | feat: adhering to feedback
- ROSAENG-65209 | feat: polishing
- ROSAENG-65209 | feat: preflight cluster status mirror
- follow k8s resource pattern
- remove PUT endpoint to validate role creation
- nest installer_role_config under /seaplane_config path
- add openapi generation
- steps 4-7 save
- save step 1
- Update module golang.org/x/net to v0.64.0 [SECURITY] (#773)


## 0.1.31 Dec 10 2026

- ROSAENG-75447: feat(api): add operator role discovery endpoint
- ROSAENG-65153 | feat: Day 2 image mirrors (IDMS) for ROSA HCP clusters
- ROSAENG-76030: feat: add featuregate resource support Signed-off-by: marcolan018 <llan@redhat.com>
- exposing the etcd backup KMS keys setting as a passthrough parameter
- feat(seaplane-operator): place each HostedCluster on an HCP slot (ROSAENG-75066)


## 0.1.30 Dec 02 2026

- Update module golang.org/x/net to v0.62.0 [SECURITY]
- ROSAENG-65207 | feat: support registry management in v2
- ROSAENG-67498 Resolve authz grants from DynamoDB
- feat: manage default ingress DNS and serving cert for hosted clusters
- chore: bump to k8s 0.37 and pin released openshift/hypershift deps


## 0.1.29 Nov 12 2026

- Remove Manifest API/controller and dead k8s RBAC scaffold
- added more testing of ECR env variables, fixed write-mode of ImageContainerSources


## 0.1.28 Nov 03 2026

- ROSAENG-67911 | refactor: keep namespace sharding, document why
- ROSAENG-67911 | feat: drop name label and rely on UID instead
- ROSAENG-67911 | feat: include namespace+label sharding


## 0.1.27 Nov 02 2026

- Remove incorrect kubelet association from ClusterConfiguration


## 0.1.26 Oct 29 2026

- feat(api): support HCP custom DNS domains
- ROSAENG-67495: Authorize customer label operations
- ROSAENG-67492: Simplify authorization
- ROSAENG-67492: Authorize resource operations
- Reapply "ROSAENG-67489: Remove legacy authz service"


## 0.1.25 Oct 23 2026

- ROSAENG-68195 | refactor: mirror awsplatform spec to curate fields
- ROSAENG-68185 | feat: aws tags cluster/np day2
- ROSAENG-68185 | feat: allow day2 aws tag changes


## 0.1.24 Oct 22 2026

- ROSAENG-65107 | chore: Enable node drain grace period for v2


## 0.1.23 Oct 21 2026

- Rename platform-api to seaplane-api
- Rename ROSA HyperFleet to ROSA Seaplane


## 0.1.22 Oct 16 2026

- feat: add resettable pathbind updates
- ROSAENG-68177: feat: expose capabilities via mirror type


## 0.1.21 Oct 16 2026

- ROSAENG-68200 | feat: mark ipv4 subnet as immutable to match hypershift
- ROSAENG-68169 | feat: include imds knob support for nps
- [ROSAENG-68125] | feat(api): add Spot node pools with optional interruption queue
- ROSAENG-65211 | chore: Enable windowsLI for v2


## 0.1.20 Oct 15 2026

- ROSAENG-67909 | feat: identity-flip - client-supplied name + account namespace


## 0.1.19 Oct 13 2026

- ROSAENG-68182 | fix: align custom root volumes with V1
- ROSAENG-65129 | chore: Enable maxUnavailable for v2


## 0.1.18 Oct 12 2026

- Expose OIDC providers in cluster auth
- ROSAENG-74297: chore: seed CHANGES.md


## 0.1.17 Oct 08 2026

- Allow node pool node labels and taints to be updated through the API.
