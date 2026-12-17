package render

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/openshift-online/rosa-seaplane-api/api/iamauth"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clustertoken"
	configv1 "github.com/openshift/api/config/v1"
	authv1 "k8s.io/api/authentication/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// TestClusterTokenAcceptedByKubeAPIServer runs a real kube-apiserver with the
// authentication the operator renders for a cluster, trusting an issuer that
// serves the Platform API issuer's key, and presents it tokens the Platform
// API issuer mints. It proves what unit tests on either side cannot: that the
// server accepts our ES256 tokens and CEL creator mapping, and that the
// audience keeps a token minted for one cluster out of another, without
// provisioning a second hosted cluster.
func TestClusterTokenAcceptedByKubeAPIServer(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("KUBEBUILDER_ASSETS must be set in CI; run through make test-operator")
		}
		t.Skip("KUBEBUILDER_ASSETS is not set; run make test-operator to include the kube-apiserver tests")
	}
	ctx := t.Context()

	// The issuer: an in-memory P-256 key standing in for KMS, published as the
	// regional issuer publishes it.
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const keyID = "4610b27e-cf07-4a18-b1a1-7e8f52e95701"
	var issuerURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(t, w, map[string]any{
			"issuer":                                issuerURL,
			"jwks_uri":                              issuerURL + "/keys.json",
			"id_token_signing_alg_values_supported": []string{"ES256"},
			"response_types_supported":              []string{"id_token"},
			"subject_types_supported":               []string{"public"},
		})
	})
	mux.HandleFunc("/keys.json", func(w http.ResponseWriter, _ *http.Request) {
		coordinate := func(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
		public, err := key.PublicKey.Bytes() // uncompressed point: 0x04 || X || Y
		if err != nil {
			t.Error(err)
		}
		writeJSON(t, w, map[string]any{"keys": []map[string]string{{
			"kty": "EC", "use": "sig", "crv": "P-256", "alg": "ES256", "kid": keyID,
			"x": coordinate(public[1:33]), "y": coordinate(public[33:]),
		}}})
	})
	server := httptest.NewTLSServer(mux)
	t.Cleanup(server.Close)
	issuerURL = server.URL

	issuer, err := clustertoken.NewIssuer(issuerURL, "arn:aws:kms:us-east-1:123456789012:key/"+keyID, "us-east-1",
		signerFunc(func(_ context.Context, in *kms.SignInput, _ ...func(*kms.Options)) (*kms.SignOutput, error) {
			digest := sha256.Sum256(in.Message)
			signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
			return &kms.SignOutput{Signature: signature}, err
		}))
	if err != nil {
		t.Fatal(err)
	}

	// The cluster, as the operator renders it.
	cluster := loginCluster()
	rendered := renderWithLogin(t, cluster, issuerURL).Spec.Configuration.Authentication
	configPath := filepath.Join(t.TempDir(), "authentication.json")
	writeAuthenticationConfiguration(t, configPath, rendered, server)

	env := &envtest.Environment{}
	env.ControlPlane.GetAPIServer().Configure().Set("authentication-config", configPath)
	admin, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	// OpenShift binds system:cluster-admins to cluster-admin; a plain
	// kube-apiserver needs it bound to show what the creator mapping grants.
	adminClient := kubernetes.NewForConfigOrDie(admin)
	if _, err := adminClient.RbacV1().ClusterRoleBindings().Create(ctx, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster-admins"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "cluster-admin"},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: rbacv1.GroupKind, Name: "system:cluster-admins"}},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	clientFor := func(t *testing.T, subject, clusterUID string) kubernetes.Interface {
		t.Helper()
		token, err := issuer.Issue(ctx, subject, clusterUID)
		if err != nil {
			t.Fatal(err)
		}
		config := rest.AnonymousClientConfig(admin)
		config.BearerToken = token.Token
		return kubernetes.NewForConfigOrDie(config)
	}
	review := func(client kubernetes.Interface) (*authv1.SelfSubjectReview, error) {
		return client.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authv1.SelfSubjectReview{}, metav1.CreateOptions{})
	}

	// The subject the Platform API issues for the creator, which the rendered
	// expression compares against.
	creator, err := iamauth.Subject(cluster.Spec.CreatorARN, cluster.Spec.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	t.Run("authenticates the creator as a cluster admin", func(t *testing.T) {
		client := clientFor(t, creator, string(cluster.UID))
		// The server fetches discovery and JWKS asynchronously after start.
		var result *authv1.SelfSubjectReview
		deadline := time.Now().Add(time.Minute)
		for result, err = review(client); err != nil && time.Now().Before(deadline); result, err = review(client) {
			time.Sleep(time.Second)
		}
		if err != nil {
			t.Fatalf("the kube-apiserver did not accept the creator's token: %v", err)
		}
		if result.Status.UserInfo.Username != "aws:"+creator {
			t.Fatalf("username = %q, want aws:%s", result.Status.UserInfo.Username, creator)
		}
		if !slices.Contains(result.Status.UserInfo.Groups, "system:cluster-admins") {
			t.Fatalf("groups = %v, want system:cluster-admins from the creator mapping", result.Status.UserInfo.Groups)
		}
		if _, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 1}); err != nil {
			t.Fatalf("creator could not use admin rights: %v", err)
		}
	})

	t.Run("authenticates anyone else without privilege", func(t *testing.T) {
		client := clientFor(t, "arn:aws:iam::123456789012:role/Dev", string(cluster.UID))
		result, err := review(client)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status.UserInfo.Username != "aws:arn:aws:iam::123456789012:role/Dev" ||
			slices.Contains(result.Status.UserInfo.Groups, "system:cluster-admins") {
			t.Fatalf("unexpected identity %+v", result.Status.UserInfo)
		}
		if _, err := client.CoreV1().Namespaces().List(ctx, metav1.ListOptions{Limit: 1}); !apierrors.IsForbidden(err) {
			t.Fatalf("an unbound identity must be forbidden until RBAC grants it, got %v", err)
		}
	})

	t.Run("rejects a token minted for another cluster", func(t *testing.T) {
		// Same issuer, same key, same creator: only the audience differs.
		client := clientFor(t, creator, "another-cluster-uid")
		if _, err := review(client); !apierrors.IsUnauthorized(err) {
			t.Fatalf("a token for another cluster must be rejected, got %v", err)
		}
	})
}

type signerFunc func(context.Context, *kms.SignInput, ...func(*kms.Options)) (*kms.SignOutput, error)

func (f signerFunc) Sign(ctx context.Context, in *kms.SignInput, opts ...func(*kms.Options)) (*kms.SignOutput, error) {
	return f(ctx, in, opts...)
}

// writeAuthenticationConfiguration translates the rendered OIDC provider into
// the kube-apiserver's structured authentication configuration, as HyperShift
// does for a hosted control plane. It maps exactly the fields the renderer
// sets and fails if it starts setting others, so the translation cannot
// silently drop part of what a hosted cluster would enforce.
func writeAuthenticationConfiguration(t *testing.T, path string, auth *configv1.AuthenticationSpec, server *httptest.Server) {
	t.Helper()
	if auth == nil || auth.Type != configv1.AuthenticationTypeOIDC || len(auth.OIDCProviders) != 1 {
		t.Fatalf("unexpected rendered authentication: %+v", auth)
	}
	provider := auth.OIDCProviders[0]
	mappings := provider.ClaimMappings
	if len(provider.OIDCClients) != 0 || len(provider.ClaimValidationRules) != 0 || len(mappings.Extra) != 0 ||
		mappings.UID != nil || mappings.Groups.Claim != "" || mappings.Username.Expression != "" ||
		mappings.Username.PrefixPolicy != configv1.Prefix || mappings.Username.Prefix == nil {
		t.Fatalf("the renderer sets fields this translation does not cover: %+v", provider)
	}
	audiences := make([]string, 0, len(provider.Issuer.Audiences))
	for _, audience := range provider.Issuer.Audiences {
		audiences = append(audiences, string(audience))
	}
	data, err := json.Marshal(map[string]any{
		"apiVersion": "apiserver.config.k8s.io/v1",
		"kind":       "AuthenticationConfiguration",
		"jwt": []map[string]any{{
			"issuer": map[string]any{
				"url":                  provider.Issuer.URL,
				"audiences":            audiences,
				"certificateAuthority": string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})),
			},
			"claimMappings": map[string]any{
				"username": map[string]any{"claim": mappings.Username.Claim, "prefix": mappings.Username.Prefix.PrefixString},
				"groups":   map[string]any{"expression": mappings.Groups.Expression},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(value); err != nil {
		t.Error(err)
	}
}
