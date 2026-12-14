package handlers

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/service/kms"
	"github.com/gorilla/mux"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clustertoken"
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Authentication is platform-managed: customers can neither supply it on
// create nor change it later, and a configuration a cluster already carries
// survives updates.
func TestClusterAuthenticationIsPlatformManaged(t *testing.T) {
	store := newClusterTestClientBuilder(newTestScheme()).Build()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(store, logger), "", 0,
		clusterAuthorizer(t, lifecyclePermit), logger)
	ctx := testContext(testAccountID)

	create := func(spec map[string]any) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v0/clusters", bytes.NewReader(clusterBody("my-cluster", spec))).WithContext(ctx)
		response := httptest.NewRecorder()
		handler.Create(response, req)
		return response
	}

	withAuthentication := maps.Clone(minSpec)
	hosted := maps.Clone(withAuthentication["hostedCluster"].(map[string]any))
	hosted["configuration"] = map[string]any{"authentication": map[string]any{"type": "OIDC"}}
	withAuthentication["hostedCluster"] = hosted
	if response := create(withAuthentication); response.Code != http.StatusUnprocessableEntity ||
		!strings.Contains(response.Body.String(), "spec.hostedCluster.configuration.authentication") {
		t.Fatalf("expected a validation error for customer authentication, got %d: %s", response.Code, response.Body)
	}

	if response := create(maps.Clone(minSpec)); response.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", response.Code, response.Body)
	}
	key := client.ObjectKey{Namespace: "account-" + testAccountID, Name: "my-cluster"}
	var stored seaplanev1alpha1.Cluster
	if err := store.Get(ctx, key, &stored); err != nil {
		t.Fatal(err)
	}
	// Simulate a configuration from before the platform owned authentication.
	stored.Spec.HostedCluster.Configuration = &hypershiftv1beta1.ClusterConfiguration{
		Authentication: &configv1.AuthenticationSpec{
			Type:          configv1.AuthenticationTypeOIDC,
			OIDCProviders: []configv1.OIDCProvider{{Name: "existing-idp"}},
		},
	}
	if err := store.Update(ctx, &stored); err != nil {
		t.Fatal(err)
	}

	const path = "/api/v0/clusters/my-cluster"
	vars := map[string]string{"id": "my-cluster"}
	assertHandlerStatus(t, http.StatusUnprocessableEntity, http.MethodPatch, path,
		`{"spec":{"hostedCluster":{"configuration":{"authentication":{"type":"IntegratedOAuth"}}}}}`,
		vars, testAccountID, handler.Update)
	assertHandlerStatus(t, http.StatusOK, http.MethodPatch, path,
		`{"spec":{"deleteProtection":true,"hostedCluster":{"configuration":null}}}`,
		vars, testAccountID, handler.Update)
	var updated seaplanev1alpha1.Cluster
	if err := store.Get(ctx, key, &updated); err != nil {
		t.Fatal(err)
	}
	if providers := updated.Spec.HostedCluster.Configuration.Authentication.OIDCProviders; len(providers) != 1 || providers[0].Name != "existing-idp" {
		t.Fatalf("existing authentication was lost on update: %+v", providers)
	}
}

type tokenSignerFunc func(context.Context, *kms.SignInput, ...func(*kms.Options)) (*kms.SignOutput, error)

func (f tokenSignerFunc) Sign(ctx context.Context, in *kms.SignInput, opts ...func(*kms.Options)) (*kms.SignOutput, error) {
	return f(ctx, in, opts...)
}

func TestClusterToken(t *testing.T) {
	const (
		issuerURL = "https://regional.cloudfront.net"
		keyARN    = "arn:aws:kms:us-east-1:123456789012:key/4610b27e-cf07-4a18-b1a1-7e8f52e95701"
		clusterID = "8f14e45f-ceea-467a-9575-4a5f2b1c3d4e"
	)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		policy     string
		noIssuer   bool
		prepare    func(*seaplanev1alpha1.Cluster)
		missing    bool
		signErr    error
		wantStatus int
		wantCode   string
	}{
		{name: "issues a token for an authorized caller", wantStatus: http.StatusOK},
		{name: "denies a principal without ClusterAuthenticate", policy: clusterReadPermit, wantStatus: http.StatusForbidden},
		{name: "reports a missing cluster", missing: true, wantStatus: http.StatusNotFound, wantCode: "CLUSTERS-MGMT-GET"},
		{name: "unavailable when the region has no issuer", noIssuer: true, wantStatus: http.StatusNotFound, wantCode: "CLUSTER-TOKEN-001"},
		{
			name: "unavailable for a cluster being deleted",
			prepare: func(cluster *seaplanev1alpha1.Cluster) {
				now := metav1.Now()
				cluster.DeletionTimestamp = &now
				cluster.Finalizers = []string{clusterCleanupFinalizer}
			},
			wantStatus: http.StatusNotFound, wantCode: "CLUSTER-TOKEN-001",
		},
		{name: "reports a signing failure as unavailable", signErr: errors.New("KMS throttled"), wantStatus: http.StatusServiceUnavailable, wantCode: "CLUSTER-TOKEN-003"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			signed := false
			signer := tokenSignerFunc(func(_ context.Context, in *kms.SignInput, _ ...func(*kms.Options)) (*kms.SignOutput, error) {
				signed = true
				if tc.signErr != nil {
					return nil, tc.signErr
				}
				digest := sha256.Sum256(in.Message)
				signature, err := ecdsa.SignASN1(rand.Reader, key, digest[:])
				return &kms.SignOutput{Signature: signature}, err
			})
			var opts []ClusterHandlerOption
			if !tc.noIssuer {
				issuer, err := clustertoken.NewIssuer(issuerURL, keyARN, "us-east-1", signer)
				if err != nil {
					t.Fatal(err)
				}
				opts = append(opts, WithLoginIssuer(issuer))
			}

			cluster := testClusterCR(clusterID, "my-cluster", testAccountID)
			if tc.prepare != nil {
				tc.prepare(cluster)
			}
			builder := newClusterTestClientBuilder(newTestScheme())
			if !tc.missing {
				builder = builder.WithObjects(cluster)
			}
			policy := tc.policy
			if policy == "" {
				policy = lifecyclePermit
			}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			handler := NewClusterHandler(seaplanedb.NewClientFrom(builder.Build(), logger), "", 0,
				clusterAuthorizer(t, policy), logger, opts...)
			testAuthzMetrics(t)

			// The authorization fixture grants only the testContext caller, an IAM
			// user, so identity normalisation is covered by iamauth's tests.
			req := httptest.NewRequest(http.MethodPost, "/api/v0/clusters/my-cluster/token", nil).WithContext(testContext(testAccountID))
			req = mux.SetURLVars(req, map[string]string{"id": "my-cluster"})
			response := httptest.NewRecorder()
			handler.Token(response, req)

			if response.Code != tc.wantStatus || !strings.Contains(response.Body.String(), tc.wantCode) {
				t.Fatalf("got %d %s, want %d %s", response.Code, response.Body, tc.wantStatus, tc.wantCode)
			}
			if got := response.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store on every response", got)
			}
			if tc.wantStatus != http.StatusOK {
				if signed && tc.signErr == nil {
					t.Error("a refused request must not reach KMS")
				}
				return
			}

			var token clustertoken.Token
			if err := json.Unmarshal(response.Body.Bytes(), &token); err != nil {
				t.Fatal(err)
			}
			parts := strings.Split(token.Token, ".")
			if len(parts) != 3 {
				t.Fatalf("expected a compact JWS, got %q", token.Token)
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				t.Fatal(err)
			}
			var claims struct{ Iss, Sub, Aud string }
			if err := json.Unmarshal(payload, &claims); err != nil {
				t.Fatal(err)
			}
			// The subject is the caller, not the creator, and the audience is
			// exactly what the operator renders for this cluster.
			want := struct{ Iss, Sub, Aud string }{issuerURL, "arn:aws:iam::" + testAccountID + ":user/test", "rosa:cluster:" + clusterID}
			if claims != want {
				t.Fatalf("claims = %+v, want %+v", claims, want)
			}
		})
	}
}
