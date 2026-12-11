package render

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"

	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/openshift/hypershift/api/util/ipnet"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/oidc"
)

// ClusterResources generates the Kubernetes resources for a cluster on the MC.
// baseDomain is the fully assembled DNS base domain from the DNSReservation
// (e.g. "f7a3.0.openshiftapps.com"). hcpSlot is the Placement's HCP slot the
// control plane runs on.
func ClusterResources(cluster *seaplanev1alpha1.Cluster, oidcSigningKeyExternal bool,
	baseDomain, controlPlaneOperatorImage string, ecrMirror ECRMirrorConfig, hcpSlot int32,
	serviceImageContentSources []hypershiftv1beta1.ImageContentSource, protectedPrefixes ...[]string) ([]Resource, error) {
	prefixes := protectedPrefixesFrom(protectedPrefixes)
	clusterID, ns, err := managementClusterIdentity(cluster)
	if err != nil {
		return nil, err
	}
	clusterName := cluster.Name // customer-facing identity
	hostedClusterName := HostedClusterName(cluster)
	if hostedClusterName == "" {
		return nil, fmt.Errorf("cluster %s/%s has no valid HostedCluster name", cluster.Namespace, cluster.Name)
	}

	hc, err := hostedCluster(cluster, clusterID, ns, hostedClusterName, oidcSigningKeyExternal, baseDomain, controlPlaneOperatorImage, ecrMirror, hcpSlot, serviceImageContentSources, prefixes)
	if err != nil {
		return nil, err
	}

	// When ECR mirror is active, ESO writes the SSM pull secret to BaseSecretName
	// so that ecr-creds-sync can read and merge it into "pull-secret" without
	// conflicting with ESO. When BaseSecretName is empty, ESO writes directly
	// to "pull-secret" (non-zero-egress default).
	esoTargetName := "pull-secret"
	if ecrMirror.Enabled() && ecrMirror.BaseSecretName != "" {
		esoTargetName = ecrMirror.BaseSecretName
	}

	resources := []Resource{
		namespace(clusterID, ns),
		clusterConfig(clusterID, clusterName, ns),
		pullSecret(clusterID, ns, esoTargetName),
		apiServingCert(clusterID, hostedClusterName, baseDomain, ns),
		ingressServingCert(clusterID, hostedClusterName, baseDomain, ns),
		hc,
		sshKey(clusterID, ns),
	}
	if cluster.Spec.AdditionalTrustBundle != nil {
		resources = append(resources, additionalTrustBundle(clusterID, ns, *cluster.Spec.AdditionalTrustBundle))
	}

	// Create ConfigMap for registry additional trusted CA certificates if specified
	if len(cluster.Spec.RegistryAdditionalTrustedCA) > 0 {
		resources = append(resources,
			registryAdditionalCA(clusterID, ns, cluster.Spec.RegistryAdditionalTrustedCA))
	}

	if oidcSigningKeyExternal {
		resources = append(resources, oidcSigningKeySecret(cluster.Spec.AccountID, cluster.Spec.OidcConfigID, clusterID, ns))
	}

	return resources, nil
}

// oidcSigningKeyName names the ESO-materialized Secret and ExternalSecret;
// HostedCluster.Spec.ServiceAccountSigningKey references this same name.
const oidcSigningKeyName = "oidc-signing-key"

// oidcSigningKeySecretStorePath is the AWS Secrets Manager path the OidcConfig
// controller writes the signing key to and the ExternalSecret reads from.
func oidcSigningKeySecretStorePath(accountID, oidcConfigID string) string {
	return oidc.SecretName(accountID, oidcConfigID)
}

// oidcSigningKeySecret renders the ExternalSecret pulling the cluster's OIDC
// signing key from the RC's Secrets Manager into a Secret on the MC.
func oidcSigningKeySecret(accountID, oidcConfigID, clusterID, ns string) Resource {
	return Resource{
		Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets",
		Name: oidcSigningKeyName, Namespace: ns,
		Object: &ExternalSecret{
			TypeMeta: metav1.TypeMeta{APIVersion: "external-secrets.io/v1", Kind: "ExternalSecret"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      oidcSigningKeyName,
				Namespace: ns,
				Labels:    clusterResourceLabels(clusterID, "oidc-signing-key"),
			},
			Spec: ExternalSecretSpec{
				RefreshInterval: "1h",
				SecretStoreRef: SecretStoreRef{
					Name: "rc-secrets-manager",
					Kind: "ClusterSecretStore",
				},
				Target: ExternalSecretTarget{
					Name:           oidcSigningKeyName,
					CreationPolicy: "Owner",
				},
				Data: []ExternalSecretDataEntry{
					{
						SecretKey: "key",
						RemoteRef: ExternalRemoteRef{Key: oidcSigningKeySecretStorePath(accountID, oidcConfigID)},
					},
				},
			},
		},
	}
}

func namespace(clusterID, ns string) Resource {
	labels := clusterResourceLabels(clusterID, "namespace")
	labels[managedByLabel] = managedByOperator
	return Resource{
		Group: "", Version: "v1", Resource: "namespaces",
		Name: ns, Namespace: "",
		Object: &corev1.Namespace{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Namespace"},
			ObjectMeta: metav1.ObjectMeta{
				Name:   ns,
				Labels: labels,
			},
		},
	}
}

func clusterConfig(clusterID, clusterName, ns string) Resource {
	return Resource{
		Group: "", Version: "v1", Resource: "configmaps",
		Name: "cluster-config", Namespace: ns,
		Object: &corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-config",
				Namespace: ns,
				Labels:    clusterLabels(clusterID),
			},
			Data: map[string]string{
				"cluster_id":   clusterID,
				"cluster_name": clusterName,
			},
		},
	}
}

const additionalTrustBundleName = "additional-trust-bundle"

func additionalTrustBundle(clusterID, ns, bundle string) Resource {
	return Resource{
		Group: "", Version: "v1", Resource: "configmaps",
		Name: additionalTrustBundleName, Namespace: ns,
		Object: &corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      additionalTrustBundleName,
				Namespace: ns,
				Labels: map[string]string{
					clusterIDLabel:    clusterID,
					resourceTypeLabel: "additional-trust-bundle",
				},
			},
			Data: map[string]string{"ca-bundle.crt": bundle},
		},
	}
}

const registryAdditionalCAName = "registry-additional-ca"

func registryAdditionalCA(clusterID, ns string, caCerts map[string]string) Resource {
	// Normalize registry hostnames to valid ConfigMap keys by encoding colons as ".." (OpenShift convention).
	normalizedData := make(map[string]string, len(caCerts))
	for hostname, cert := range caCerts {
		normalizedData[strings.ReplaceAll(hostname, ":", "..")] = cert
	}

	return Resource{
		Group: "", Version: "v1", Resource: "configmaps",
		Name: registryAdditionalCAName, Namespace: ns,
		Object: &corev1.ConfigMap{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      registryAdditionalCAName,
				Namespace: ns,
				Labels: map[string]string{
					"seaplane.io/cluster-id":    clusterID,
					"seaplane.io/resource-type": "registry-additional-ca",
				},
			},
			Data: normalizedData,
		},
	}
}

// pullSecret renders the ExternalSecret that syncs /infra/pull-secret from SSM.
// targetSecretName is the name of the Secret ESO creates/updates: "pull-secret"
// in non-zero-egress environments, or a different name (e.g. "base-pull-secret")
// when ecr-creds-sync is active so that ESO and ecr-creds-sync write to separate
// Secrets and avoid overwriting each other.
func pullSecret(clusterID, ns, targetSecretName string) Resource {
	return Resource{
		Group: "external-secrets.io", Version: "v1", Resource: "externalsecrets",
		Name: "pull-secret", Namespace: ns,
		Object: &ExternalSecret{
			TypeMeta: metav1.TypeMeta{APIVersion: "external-secrets.io/v1", Kind: "ExternalSecret"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "pull-secret",
				Namespace: ns,
				Labels:    clusterResourceLabels(clusterID, "pull-secret"),
			},
			Spec: ExternalSecretSpec{
				RefreshInterval: "1h",
				SecretStoreRef: SecretStoreRef{
					Name: "aws-parameter-store",
					Kind: "ClusterSecretStore",
				},
				Target: ExternalSecretTarget{
					Name:           targetSecretName,
					CreationPolicy: "Orphan",
					Template: ExternalSecretTargetTemplate{
						Type: "kubernetes.io/dockerconfigjson",
					},
				},
				Data: []ExternalSecretDataEntry{
					{
						SecretKey: ".dockerconfigjson",
						RemoteRef: ExternalRemoteRef{Key: "/infra/pull-secret"},
					},
				},
			},
		},
	}
}

func apiServingCert(clusterID, hostedClusterName, baseDomain, ns string) Resource {
	return Resource{
		Group: "cert-manager.io", Version: "v1", Resource: "certificates",
		Name: "api-serving-cert", Namespace: ns,
		Object: &Certificate{
			TypeMeta: metav1.TypeMeta{APIVersion: "cert-manager.io/v1", Kind: "Certificate"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "api-serving-cert",
				Namespace: ns,
				Labels:    clusterLabels(clusterID),
			},
			Spec: CertificateSpec{
				SecretName: "api-serving-cert",
				IssuerRef: CertificateIssuerRef{
					Name: "letsencrypt-dns01",
					Kind: "ClusterIssuer",
				},
				DNSNames: []string{
					fmt.Sprintf("*.%s.%s", hostedClusterName, baseDomain),
				},
			},
		},
	}
}

func ingressServingCert(clusterID, hostedClusterName, baseDomain, ns string) Resource {
	return Resource{
		Group: "cert-manager.io", Version: "v1", Resource: "certificates",
		Name: "ingress-serving-cert", Namespace: ns,
		Object: &Certificate{
			TypeMeta: metav1.TypeMeta{APIVersion: "cert-manager.io/v1", Kind: "Certificate"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ingress-serving-cert",
				Namespace: ns,
				Labels: map[string]string{
					"hyperfleet.io/cluster-id": clusterID,
				},
			},
			Spec: CertificateSpec{
				SecretName: "ingress-serving-cert",
				IssuerRef: CertificateIssuerRef{
					Name: "letsencrypt-dns01",
					Kind: "ClusterIssuer",
				},
				DNSNames: []string{
					fmt.Sprintf("*.apps.in.%s.%s", hostedClusterName, baseDomain),
				},
			},
		},
	}
}

// protectedPrefixesFrom normalizes the variadic protected-prefix override;
// empty or missing falls back to the built-in default list.
func protectedPrefixesFrom(overrides [][]string) []string {
	for _, override := range overrides {
		if len(override) > 0 {
			return override
		}
	}
	return nil
}

// resolveImageContentSources computes the effective imageContentSources for
// the HostedCluster: the pass-through service-set entries widened by any
// platform-managed ECR mirror / service sources, merged with the customer's
// mirrored entries. A cluster marked zero-egress without platform sources
// fails closed instead of rendering a cluster that can never pull its images.
func resolveImageContentSources(cluster *seaplanev1alpha1.Cluster, ns, clusterName string, hcSpec *hypershiftv1beta1.HostedClusterSpec, ecrMirror ECRMirrorConfig, serviceImageContentSources []hypershiftv1beta1.ImageContentSource, protectedPrefixes []string) error {
	// imageContentSources is service-owned: the optional ECR mirror for
	// zero-egress environments plus any configured service entries. Widen the
	// effective list only when service entries exist; otherwise keep whatever
	// the service-set field already carries untouched.
	customerEntries, err := customerImageContentSources(cluster.Spec.ImageMirrors)
	if err != nil {
		return fmt.Errorf("converting image mirrors for cluster %s/%s: %w", ns, clusterName, err)
	}
	serviceEntries, err := PlatformImageContentSources(ecrMirror, serviceImageContentSources)
	if err != nil {
		return fmt.Errorf("resolving platform image content sources for cluster %s/%s: %w", ns, clusterName, err)
	}
	if ZeroEgressRequested(cluster) && len(serviceEntries) == 0 {
		// Fail closed: a zero-egress cluster without platform mirrors can never
		// pull its images. Block rendering instead of creating a dead cluster.
		return fmt.Errorf("cluster %s/%s sets spec.properties.zero_egress=true but no platform image content sources are configured (set ECR_MIRROR_* or SERVICE_IMAGE_CONTENT_SOURCES)", ns, clusterName)
	}
	if len(serviceEntries) > 0 || len(customerEntries) > 0 {
		combinedService := append(cloneImageContentSources(hcSpec.ImageContentSources), serviceEntries...)
		ics, mergeErr := mergeImageContentSources(combinedService, customerEntries, protectedPrefixes)
		if mergeErr != nil {
			return fmt.Errorf("merging image content sources for cluster %s/%s: %w", ns, clusterName, mergeErr)
		}
		hcSpec.ImageContentSources = ics
		return nil
	}
	// Pass-through entries from the service-set field still land in the
	// DynamoDB HostedCluster item; keep the same size budget.
	if sizeErr := imagecontent.ValidateSerializedSize(hcSpec.ImageContentSources); sizeErr != nil {
		return fmt.Errorf("validating image content sources for cluster %s/%s: %w", ns, clusterName, sizeErr)
	}
	return nil
}

func hostedCluster(cluster *seaplanev1alpha1.Cluster, clusterID, ns, hostedClusterName string, oidcSigningKeyExternal bool,
	baseDomain, controlPlaneOperatorImage string, ecrMirror ECRMirrorConfig, hcpSlot int32,
	serviceImageContentSources []hypershiftv1beta1.ImageContentSource, protectedPrefixes []string) (Resource, error) {
	clusterName := cluster.Name // customer-facing identity
	apiHost := fmt.Sprintf("api.%s.%s", hostedClusterName, baseDomain)

	hcSpec, err := toHostedClusterSpec(&cluster.Spec.HostedCluster)
	if err != nil {
		return Resource{}, fmt.Errorf("converting HostedClusterSpec for cluster %s/%s: %w", ns, clusterName, err)
	}

	// --- Platform-managed overrides (always set by the operator) ---
	hcSpec.InfraID = clusterID
	if cluster.Spec.OidcConfigID != "" && !oidcSigningKeyExternal {
		// Managed OIDC: InfraID must equal issuerURL's trailing path segment, since that's the S3 key HyperShift uploads discovery docs to.
		hcSpec.InfraID = path.Base(hcSpec.IssuerURL)
	}
	// Keep the customer-provided base-domain prefix while setting the reserved
	// domain used for cluster ingress. Clear any stale zone IDs: they are
	// platform-managed and must not be accepted from the Cluster CR.
	hcSpec.DNS.BaseDomain = baseDomain
	hcSpec.DNS.PublicZoneID = ""
	hcSpec.DNS.PrivateZoneID = ""
	hcSpec.PullSecret = corev1.LocalObjectReference{Name: "pull-secret"}
	hcSpec.SSHKey = corev1.LocalObjectReference{Name: "ssh-key"}
	hcSpec.KubeAPIServerDNSName = apiHost
	hcSpec.Services = servicePublishingStrategies(hostedClusterName, baseDomain)
	if hcSpec.Configuration == nil {
		hcSpec.Configuration = apiServerConfiguration()
	} else {
		hcSpec.Configuration.APIServer = apiServerConfiguration().APIServer
	}
	if cluster.Spec.AdditionalTrustBundle != nil {
		if *cluster.Spec.AdditionalTrustBundle == "" {
			hcSpec.AdditionalTrustBundle = nil
		} else {
			hcSpec.AdditionalTrustBundle = &corev1.LocalObjectReference{Name: additionalTrustBundleName}
		}
	}

	ingressDomain := fmt.Sprintf("apps.in.%s.%s", hostedClusterName, baseDomain)
	if hcSpec.Configuration.Ingress == nil {
		hcSpec.Configuration.Ingress = &configv1.IngressSpec{}
	}
	hcSpec.Configuration.Ingress.Domain = ingressDomain

	if hcSpec.OperatorConfiguration == nil {
		hcSpec.OperatorConfiguration = &hypershiftv1beta1.OperatorConfiguration{}
	}
	if hcSpec.OperatorConfiguration.IngressOperator == nil {
		hcSpec.OperatorConfiguration.IngressOperator = &hypershiftv1beta1.IngressOperatorSpec{}
	}
	hcSpec.OperatorConfiguration.IngressOperator.DefaultCertificate = hypershiftv1beta1.IngressDefaultCertificateReference{
		Name: "ingress-serving-cert",
	}

	// AdditionalTrustedCA mapping (requires ConfigMap to be created)
	if len(cluster.Spec.RegistryAdditionalTrustedCA) > 0 {
		if hcSpec.Configuration == nil {
			hcSpec.Configuration = &hypershiftv1beta1.ClusterConfiguration{}
		}
		if hcSpec.Configuration.Image == nil {
			hcSpec.Configuration.Image = &configv1.ImageSpec{}
		}
		hcSpec.Configuration.Image.AdditionalTrustedCA = configv1.ConfigMapNameReference{
			Name: registryAdditionalCAName,
		}
	}

	// Pin the control plane to its HCP slot's nodes. The hcp-slots NodePools label
	// nodes with their slot; Karpenter sets the HCP namespace label on launch.
	hcpNamespace := hostedControlPlaneNamespace(ns, hostedClusterName)
	hcSpec.NodeSelector = map[string]string{
		controlPlaneNodeLabel:                "true",
		hypershiftv1beta1.HostedClusterLabel: hcpNamespace,
		hcpSlotNodeLabel:                     HCPSlotName(hcpSlot),
	}

	// --- Defaults (only set if customer didn't specify) ---
	if hcSpec.Etcd.ManagementType == "" {
		defaulted := defaultEtcdSpec()
		// Preserve customer-supplied backup encryption config (KMS key for
		// etcd backup artifacts); everything else in the etcd spec is
		// platform-defaulted.
		if hcSpec.Etcd.Managed != nil {
			defaulted.Managed.Backup = hcSpec.Etcd.Managed.Backup
		}
		hcSpec.Etcd = defaulted
	}
	if hcSpec.Networking.NetworkType == "" {
		hcSpec.Networking.NetworkType = hypershiftv1beta1.OVNKubernetes
	}
	if hcSpec.InfrastructureAvailabilityPolicy == "" {
		hcSpec.InfrastructureAvailabilityPolicy = hypershiftv1beta1.HighlyAvailable
	}
	if hcSpec.ControllerAvailabilityPolicy == "" {
		hcSpec.ControllerAvailabilityPolicy = hypershiftv1beta1.HighlyAvailable
	}
	if len(hcSpec.Networking.ClusterNetwork) == 0 {
		hcSpec.Networking.ClusterNetwork = []hypershiftv1beta1.ClusterNetworkEntry{
			{CIDR: mustParseCIDR("10.132.0.0/14")},
		}
	}
	if len(hcSpec.Networking.ServiceNetwork) == 0 {
		hcSpec.Networking.ServiceNetwork = []hypershiftv1beta1.ServiceNetworkEntry{
			{CIDR: mustParseCIDR("172.31.0.0/16")},
		}
	}
	if len(hcSpec.Networking.MachineNetwork) == 0 {
		hcSpec.Networking.MachineNetwork = []hypershiftv1beta1.MachineNetworkEntry{
			{CIDR: mustParseCIDR("10.0.0.0/16")},
		}
	}

	// --- Platform overrides ---
	if hcSpec.Platform.AWS != nil {
		hcSpec.Platform.AWS.EndpointAccess = hypershiftv1beta1.PublicAndPrivate
		hcSpec.Platform.AWS.ResourceTags = appendSystemTags(clusterID, cluster.Spec.Tags,
			func(key, value string) hypershiftv1beta1.AWSClusterResourceTag {
				return hypershiftv1beta1.AWSClusterResourceTag{Key: key, Value: value}
			})
		hcSpec.Platform.AWS.ManagedDNS = hypershiftv1beta1.AWSManagedDNSSpec{
			IngressDomainPrefix: "in",
			Delegation: hypershiftv1beta1.AWSManagedDNSDelegationSpec{
				NSDelegationMode: hypershiftv1beta1.NSDelegationExternalDNS,
			},
		}
	}

	// References the Secret materialized by oidcSigningKeySecret's ExternalSecret.
	if oidcSigningKeyExternal {
		hcSpec.ServiceAccountSigningKey = &corev1.LocalObjectReference{Name: oidcSigningKeyName}
	} else {
		hcSpec.ServiceAccountSigningKey = nil
	}

	if err := resolveImageContentSources(cluster, ns, clusterName, hcSpec, ecrMirror, serviceImageContentSources, protectedPrefixes); err != nil {
		return Resource{}, err
	}

	annotations := map[string]string{
		hypershiftv1beta1.PodSecurityAdmissionLabelOverrideAnnotation: "privileged",
		hypershiftv1beta1.CleanupCloudResourcesAnnotation:             "true",
		// The router NLB registers only this HCP's nodes.
		hypershiftv1beta1.AWSLoadBalancerTargetNodesAnnotation: hypershiftv1beta1.HostedClusterLabel + "=" + hcpNamespace,
	}
	// Development override: pin the control-plane-operator image so hosted
	// clusters run a chosen CPO build (e.g. from an openshift/hypershift PR).
	if controlPlaneOperatorImage != "" {
		annotations[hypershiftv1beta1.ControlPlaneOperatorImageAnnotation] = controlPlaneOperatorImage
	}

	return Resource{
		Group: "hypershift.openshift.io", Version: "v1beta1", Resource: "hostedclusters",
		Name: hostedClusterName, Namespace: ns,
		Object: &hypershiftv1beta1.HostedCluster{
			TypeMeta: metav1.TypeMeta{
				APIVersion: "hypershift.openshift.io/v1beta1",
				Kind:       "HostedCluster",
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:        hostedClusterName,
				Namespace:   ns,
				Labels:      clusterLabels(clusterID),
				Annotations: annotations,
			},
			Spec: *hcSpec,
		},
	}, nil
}

func servicePublishingStrategies(hostedClusterName, baseDomain string) []hypershiftv1beta1.ServicePublishingStrategyMapping {
	apiHost := fmt.Sprintf("api.%s.%s", hostedClusterName, baseDomain)
	return []hypershiftv1beta1.ServicePublishingStrategyMapping{
		{
			Service: hypershiftv1beta1.APIServer,
			ServicePublishingStrategy: hypershiftv1beta1.ServicePublishingStrategy{
				Type:  hypershiftv1beta1.Route,
				Route: &hypershiftv1beta1.RoutePublishingStrategy{Hostname: apiHost},
			},
		},
		{
			Service: hypershiftv1beta1.OAuthServer,
			ServicePublishingStrategy: hypershiftv1beta1.ServicePublishingStrategy{
				Type:  hypershiftv1beta1.Route,
				Route: &hypershiftv1beta1.RoutePublishingStrategy{Hostname: fmt.Sprintf("oauth.%s.%s", hostedClusterName, baseDomain)},
			},
		},
		{
			Service: hypershiftv1beta1.Konnectivity,
			ServicePublishingStrategy: hypershiftv1beta1.ServicePublishingStrategy{
				Type: hypershiftv1beta1.Route,
			},
		},
		{
			Service: hypershiftv1beta1.Ignition,
			ServicePublishingStrategy: hypershiftv1beta1.ServicePublishingStrategy{
				Type: hypershiftv1beta1.Route,
			},
		},
	}
}

func apiServerConfiguration() *hypershiftv1beta1.ClusterConfiguration {
	return &hypershiftv1beta1.ClusterConfiguration{
		APIServer: &configv1.APIServerSpec{
			ServingCerts: configv1.APIServerServingCerts{
				NamedCertificates: []configv1.APIServerNamedServingCert{
					{
						ServingCertificate: configv1.SecretNameReference{
							Name: "api-serving-cert",
						},
					},
				},
			},
		},
	}
}

func defaultEtcdSpec() hypershiftv1beta1.EtcdSpec {
	return hypershiftv1beta1.EtcdSpec{
		ManagementType: hypershiftv1beta1.Managed,
		Managed: &hypershiftv1beta1.ManagedEtcdSpec{
			Storage: hypershiftv1beta1.ManagedEtcdStorageSpec{
				Type: hypershiftv1beta1.PersistentVolumeEtcdStorage,
				PersistentVolume: &hypershiftv1beta1.PersistentVolumeEtcdStorageSpec{
					Size:             ptr.To(resource.MustParse("32Gi")),
					StorageClassName: ptr.To("gp3"),
				},
			},
		},
	}
}

// appendSystemTags emits reserved system tags followed by non-conflicting
// customer tags. Customer tags are sorted so repeated renders produce an
// identical spec and do not cause spurious updates.
// Upstream splits AWS resource tags into distinct cluster and node-pool types,
// so the shared ordering/dedup logic yields key/value pairs that each caller
// maps onto its own tag type via mk.
func appendSystemTags[T any](clusterID string, customerTags map[string]string, mk func(key, value string) T) []T {
	pairs := [][2]string{
		{"red-hat-managed", "true"},
	}
	if clusterID != "" {
		pairs = append(pairs, [2]string{fmt.Sprintf("kubernetes.io/cluster/%s", clusterID), "owned"})
	}
	seen := make(map[string]struct{}, len(pairs))
	for _, p := range pairs {
		seen[p[0]] = struct{}{}
	}
	for _, key := range slices.Sorted(maps.Keys(customerTags)) {
		if _, taken := seen[key]; taken {
			continue
		}
		pairs = append(pairs, [2]string{key, customerTags[key]})
	}
	tags := make([]T, len(pairs))
	for i, p := range pairs {
		tags[i] = mk(p[0], p[1])
	}
	return tags
}

func mustParseCIDR(s string) ipnet.IPNet {
	parsed, err := ipnet.ParseCIDR(s)
	if err != nil {
		panic(fmt.Sprintf("invalid CIDR %q: %v", s, err))
	}
	return *parsed
}

func sshKey(clusterID, ns string) Resource {
	return Resource{
		Group: "", Version: "v1", Resource: "secrets",
		Name: "ssh-key", Namespace: ns,
		Object: &corev1.Secret{
			TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
			ObjectMeta: metav1.ObjectMeta{
				Name:      "ssh-key",
				Namespace: ns,
				Labels:    clusterLabels(clusterID),
			},
			Type: corev1.SecretTypeOpaque,
			Data: map[string][]byte{
				"id_rsa.pub": {},
			},
		},
	}
}
