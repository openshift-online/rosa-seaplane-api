package render

import (
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

const testLoginIssuer = "https://regional.cloudfront.net"

// renderWithLogin renders cluster as the controller does, with AWS IAM login
// from issuerURL applied, and returns its HostedCluster.
func renderWithLogin(t *testing.T, cluster *seaplanev1alpha1.Cluster, issuerURL string) *hypershiftv1beta1.HostedCluster {
	t.Helper()
	resources, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 1, nil)
	if err != nil {
		t.Fatalf("ClusterResources: %v", err)
	}
	if err := ApplyAWSIAMLogin(resources, cluster, issuerURL); err != nil {
		t.Fatalf("ApplyAWSIAMLogin: %v", err)
	}
	return hostedClusterFrom(t, resources)
}

func loginCluster() *seaplanev1alpha1.Cluster {
	cluster := testCluster()
	cluster.Spec.AccountID = "123456789012"
	return cluster
}

func TestApplyAWSIAMLogin(t *testing.T) {
	t.Run("trusts the regional issuer for this cluster's audience", func(t *testing.T) {
		auth := renderWithLogin(t, loginCluster(), testLoginIssuer).Spec.Configuration.Authentication
		if auth == nil || auth.Type != configv1.AuthenticationTypeOIDC || len(auth.OIDCProviders) != 1 {
			t.Fatalf("unexpected hosted authentication: %+v", auth)
		}
		provider := auth.OIDCProviders[0]
		if provider.Issuer.URL != testLoginIssuer || len(provider.Issuer.Audiences) != 1 || provider.Issuer.Audiences[0] != "rosa:cluster:abc12345" {
			t.Fatalf("unexpected issuer configuration: %+v", provider.Issuer)
		}
		username := provider.ClaimMappings.Username
		if username.Claim != "sub" || username.Prefix == nil || username.Prefix.PrefixString != "aws:" {
			t.Fatalf("unexpected username mapping: %+v", username)
		}
		if got := provider.ClaimMappings.Groups.Expression; got != `claims.sub == "arn:aws:iam::123456789012:user/admin" ? ['system:cluster-admins'] : []` {
			t.Fatalf("unexpected creator mapping: %s", got)
		}
	})

	t.Run("follows the configured issuer, so a change reconciles onto the cluster", func(t *testing.T) {
		cluster := loginCluster()
		renderWithLogin(t, cluster, testLoginIssuer)
		const moved = "https://moved.cloudfront.net"
		if got := renderWithLogin(t, cluster, moved).Spec.Configuration.Authentication.OIDCProviders[0].Issuer.URL; got != moved {
			t.Fatalf("issuer = %q, want the newly configured %q", got, moved)
		}
	})

	t.Run("maps an assumed-role creator to its pathless role", func(t *testing.T) {
		cluster := loginCluster()
		cluster.Spec.CreatorARN = "arn:aws:sts::123456789012:assumed-role/PlatformAdmins/alice"
		// This must match the sub the Platform API issues for any session of
		// the role, or the creator silently loses admin.
		want := `claims.sub == "arn:aws:iam::123456789012:role/PlatformAdmins" ? ['system:cluster-admins'] : []`
		if got := renderWithLogin(t, cluster, testLoginIssuer).Spec.Configuration.Authentication.OIDCProviders[0].ClaimMappings.Groups.Expression; got != want {
			t.Fatalf("creator mapping = %s, want %s", got, want)
		}
	})

	t.Run("renders nothing when the region has no issuer", func(t *testing.T) {
		if auth := renderWithLogin(t, loginCluster(), "").Spec.Configuration.Authentication; auth != nil {
			t.Fatalf("expected no authentication, got %+v", auth)
		}
	})

	t.Run("replaces any authentication the cluster carries", func(t *testing.T) {
		cluster := loginCluster()
		cluster.Spec.HostedCluster.Configuration.Authentication = &configv1.AuthenticationSpec{
			Type:          configv1.AuthenticationTypeOIDC,
			OIDCProviders: []configv1.OIDCProvider{{Name: "other-idp", Issuer: configv1.TokenIssuer{URL: "https://other.example"}}},
		}
		providers := renderWithLogin(t, cluster, testLoginIssuer).Spec.Configuration.Authentication.OIDCProviders
		if len(providers) != 1 || providers[0].Name != "aws-iam" || providers[0].Issuer.URL != testLoginIssuer {
			t.Fatalf("expected only the AWS IAM provider, got %+v", providers)
		}
	})

	t.Run("fails rather than render a cluster without a valid creator", func(t *testing.T) {
		// Creation only admits callers that map to a subject, so this is a
		// broken record, and it must surface rather than render no admin.
		cluster := loginCluster()
		cluster.Spec.CreatorARN = ""
		resources, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 1, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := ApplyAWSIAMLogin(resources, cluster, testLoginIssuer); err == nil {
			t.Fatal("expected an error for a cluster without a valid creator")
		}
	})
}
