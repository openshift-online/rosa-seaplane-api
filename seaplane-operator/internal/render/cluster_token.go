package render

import (
	"fmt"

	"github.com/openshift-online/rosa-seaplane-api/api/iamauth"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

// ApplyAWSIAMLogin configures AWS IAM login on the rendered HostedCluster when
// the region has a login issuer. Authentication is platform-managed, so this
// replaces any configuration the cluster carries. The issuer comes from the
// operator's configuration, so changing it reconciles onto every cluster; an
// empty issuer renders no login configuration at all.
func ApplyAWSIAMLogin(resources []Resource, cluster *seaplanev1alpha1.Cluster, issuerURL string) error {
	if issuerURL == "" {
		return nil
	}
	for _, resource := range resources {
		hostedCluster, ok := resource.Object.(*hypershiftv1beta1.HostedCluster)
		if !ok {
			continue
		}
		authentication, err := clusterTokenAuthentication(cluster, issuerURL)
		if err != nil {
			return err
		}
		if hostedCluster.Spec.Configuration == nil {
			hostedCluster.Spec.Configuration = &hypershiftv1beta1.ClusterConfiguration{}
		}
		hostedCluster.Spec.Configuration.Authentication = authentication
		return nil
	}
	return fmt.Errorf("no HostedCluster to configure AWS IAM login on")
}

func clusterTokenAuthentication(cluster *seaplanev1alpha1.Cluster, issuerURL string) (*configv1.AuthenticationSpec, error) {
	creator, err := iamauth.Subject(cluster.Spec.CreatorARN, cluster.Spec.AccountID)
	if err != nil {
		return nil, fmt.Errorf("invalid AWS IAM creator: %w", err)
	}
	if cluster.UID == "" {
		return nil, fmt.Errorf("cluster UID is required for the AWS IAM audience")
	}

	return &configv1.AuthenticationSpec{
		Type: configv1.AuthenticationTypeOIDC,
		OIDCProviders: []configv1.OIDCProvider{{
			Name: "aws-iam",
			Issuer: configv1.TokenIssuer{
				URL: issuerURL,
				Audiences: []configv1.TokenAudience{
					configv1.TokenAudience(iamauth.ClusterAudience(string(cluster.UID))),
				},
			},
			OIDCClients: []configv1.OIDCClientConfig{},
			ClaimMappings: configv1.TokenClaimMappings{
				Username: configv1.UsernameClaimMapping{
					Claim:        "sub",
					PrefixPolicy: "Prefix",
					Prefix:       &configv1.UsernamePrefix{PrefixString: "aws:"},
				},
				Groups: configv1.PrefixedClaimMapping{
					TokenClaimMapping: configv1.TokenClaimMapping{
						Expression: fmt.Sprintf("claims.sub == %q ? ['system:cluster-admins'] : []", creator),
					},
				},
			},
		}},
	}, nil
}
