package authorizer

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/golang-jwt/jwt/v5"
)

const (
	testIssuer = "https://sso.example.test/realms/seaplane"
	methodArn  = "arn:aws:execute-api:us-east-1:123456789012:abcdef/prod/GET/clusters"
)

func newTestHandler(t *testing.T, allowlist []string) (*Handler, *rsa.PrivateKey) {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	server := jwksServer(t, key)
	t.Cleanup(server.Close)

	cfg := &Config{
		IssuerURL:    testIssuer,
		OrgAllowlist: toSet(allowlist),
		OrgClaim:     DefaultOrgClaim,
		AllowedAlgs:  DefaultAllowedAlgs,
		jwksURL:      server.URL,
	}
	return NewHandler(cfg), key
}

func bigIntBytes(n int) []byte {
	b := []byte{byte(n >> 24), byte(n >> 16), byte(n >> 8), byte(n)}
	// Trim leading zeros to match big.Int.Bytes().
	i := 0
	for i < len(b)-1 && b[i] == 0 {
		i++
	}
	return b[i:]
}

func jwksServer(t *testing.T, key *rsa.PrivateKey) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJWKS(w, key, "test-key")
	}))
}

func writeJWKS(w http.ResponseWriter, key *rsa.PrivateKey, kid string) {
	pub := key.Public().(*rsa.PublicKey)
	doc := map[string]interface{}{
		"keys": []map[string]string{{
			"kty": "RSA",
			"kid": kid,
			"use": "sig",
			"alg": "RS256",
			"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e":   base64.RawURLEncoding.EncodeToString(bigIntBytes(pub.E)),
		}},
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(doc); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

func signToken(t *testing.T, key *rsa.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = "test-key"
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHandle_Allow(t *testing.T) {
	h, key := newTestHandler(t, []string{"org-1"})
	token := signToken(t, key, jwt.MapClaims{
		"iss":    testIssuer,
		"sub":    "user-123",
		"org_id": "org-1",
		"exp":    time.Now().Add(time.Hour).Unix(),
	})

	resp, err := h.Handle(context.Background(), request(token, "arn:aws:iam::1:role/installer"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eff := effect(resp); eff != "Allow" {
		t.Fatalf("expected Allow, got %s (%+v)", eff, resp)
	}
	if resp.Context[ContextOrgID] != "org-1" ||
		resp.Context[ContextUserID] != "user-123" ||
		resp.Context[ContextInstallerRoleArn] != "arn:aws:iam::1:role/installer" {
		t.Fatalf("unexpected context: %+v", resp.Context)
	}
}

func TestHandle_Denials(t *testing.T) {
	h, key := newTestHandler(t, []string{"org-1"})
	validClaims := jwt.MapClaims{
		"iss": testIssuer, "sub": "user-123", "org_id": "org-1",
		"exp": time.Now().Add(time.Hour).Unix(),
	}

	cases := []struct {
		name    string
		headers map[string]string
		claims  jwt.MapClaims
		key     *rsa.PrivateKey
	}{
		{name: "missing token", headers: map[string]string{"X-Installer-Role-Arn": "arn"}},
		{
			name:    "missing installer role",
			headers: map[string]string{"Authorization": "Bearer " + signToken(t, key, validClaims)},
		},
		{
			name:    "org not allowlisted",
			headers: map[string]string{"Authorization": "Bearer " + signToken(t, key, claimsWith(validClaims, "org_id", "org-2")), "X-Installer-Role-Arn": "arn"},
		},
		{
			name:    "org claim missing",
			headers: map[string]string{"Authorization": "Bearer " + signToken(t, key, claimsWith(validClaims, "org_id", nil)), "X-Installer-Role-Arn": "arn"},
		},
		{
			name:    "expired token",
			headers: map[string]string{"Authorization": "Bearer " + signToken(t, key, claimsWith(validClaims, "exp", time.Now().Add(-time.Hour).Unix())), "X-Installer-Role-Arn": "arn"},
		},
		{
			name:    "wrong issuer",
			headers: map[string]string{"Authorization": "Bearer " + signToken(t, key, claimsWith(validClaims, "iss", "https://evil.test")), "X-Installer-Role-Arn": "arn"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := h.Handle(context.Background(), events.APIGatewayCustomAuthorizerRequestTypeRequest{
				MethodArn: methodArn,
				Headers:   tc.headers,
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if eff := effect(resp); eff != "Deny" {
				t.Fatalf("expected Deny, got %s", eff)
			}
		})
	}
}

func TestHandle_AlgNoneRejected(t *testing.T) {
	h, key := newTestHandler(t, []string{"org-1"})
	_ = key

	// Unsigned (alg=none) token with valid-looking claims.
	tok := jwt.NewWithClaims(jwt.SigningMethodNone, jwt.MapClaims{
		"iss": testIssuer, "sub": "user-123", "org_id": "org-1",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = "test-key"
	unsigned, err := tok.SignedString(jwt.UnsafeAllowNoneSignatureType)
	if err != nil {
		t.Fatal(err)
	}

	resp, err := h.Handle(context.Background(), request(unsigned, "arn"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eff := effect(resp); eff != "Deny" {
		t.Fatalf("expected Deny for alg=none token, got %s", eff)
	}
}

func TestHandle_TamperedSignature(t *testing.T) {
	h, key := newTestHandler(t, []string{"org-1"})
	token := signToken(t, key, jwt.MapClaims{
		"iss": testIssuer, "sub": "user-123", "org_id": "org-1",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	// Tamper with the signature segment (flip its first character).
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("unexpected token shape: %d parts", len(parts))
	}
	sig := []byte(parts[2])
	if sig[0] == 'A' {
		sig[0] = 'B'
	} else {
		sig[0] = 'A'
	}
	tampered := parts[0] + "." + parts[1] + "." + string(sig)

	resp, err := h.Handle(context.Background(), request(tampered, "arn"))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if eff := effect(resp); eff != "Deny" {
		t.Fatalf("expected Deny for tampered token, got %s", eff)
	}
}

func TestConfigFromEnv(t *testing.T) {
	t.Setenv("OIDC_ISSUER_URL", testIssuer)
	t.Setenv("ORG_ALLOWLIST", "org-1, org-2,org-1")

	cfg, err := ConfigFromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.JWKSURL() != testIssuer+"/.well-known/jwks.json" {
		t.Fatalf("unexpected JWKS URL: %s", cfg.JWKSURL())
	}
	if !cfg.OrgAllowed("org-1") || !cfg.OrgAllowed("org-2") || cfg.OrgAllowed("org-3") {
		t.Fatalf("unexpected allowlist: %v", cfg.OrgAllowlist)
	}
	if cfg.OrgClaim != DefaultOrgClaim {
		t.Fatalf("expected default org claim %q, got %q", DefaultOrgClaim, cfg.OrgClaim)
	}

	t.Run("missing issuer", func(t *testing.T) {
		t.Setenv("OIDC_ISSUER_URL", "")
		if _, err := ConfigFromEnv(); err == nil {
			t.Fatal("expected error for missing issuer")
		}
	})
	t.Run("missing allowlist", func(t *testing.T) {
		t.Setenv("ORG_ALLOWLIST", "  ")
		if _, err := ConfigFromEnv(); err == nil {
			t.Fatal("expected error for missing allowlist")
		}
	})
}

// ── helpers ─────────────────────────────────────────────────────────────

func request(token, roleArn string) events.APIGatewayCustomAuthorizerRequestTypeRequest {
	headers := map[string]string{"x-installer-role-arn": roleArn}
	if token != "" {
		headers["authorization"] = "Bearer " + token
	}
	return events.APIGatewayCustomAuthorizerRequestTypeRequest{MethodArn: methodArn, Headers: headers}
}

func effect(resp events.APIGatewayCustomAuthorizerResponse) string {
	for _, s := range resp.PolicyDocument.Statement {
		return s.Effect
	}
	return ""
}

func toSet(items []string) map[string]struct{} {
	m := make(map[string]struct{}, len(items))
	for _, i := range items {
		m[i] = struct{}{}
	}
	return m
}

func claimsWith(base jwt.MapClaims, key string, value interface{}) jwt.MapClaims {
	c := jwt.MapClaims{}
	for k, v := range base {
		c[k] = v
	}
	if value == nil {
		delete(c, key)
	} else {
		c[key] = value
	}
	return c
}
