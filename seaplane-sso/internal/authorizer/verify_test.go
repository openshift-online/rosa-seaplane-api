package authorizer

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

func TestVerifiedClaims(t *testing.T) {
	f := setup(t)
	now := f.now().Unix()
	for _, tc := range []struct {
		name, claim string
		value       any
	}{
		{"expired", "exp", now - 1}, {"expiry boundary", "exp", now}, {"expiry absent", "exp", nil},
		{"string expiry", "exp", "2100000000"}, {"boolean expiry", "exp", true},
		{"future nbf", "nbf", now + 1}, {"future iat", "iat", now + 1}, {"bad nbf", "nbf", "1"},
		{"wrong realm", "iss", productionIssuer}, {"issuer suffix", "iss", stageIssuer + "/other"}, {"issuer absent", "iss", nil},
		{"audience absent", "aud", nil}, {"audience scalar", "aud", audience}, {"wrong audience", "aud", []string{"other"}},
		{"org absent", "org_id", nil}, {"numeric org", "org_id", 5432}, {"boolean org", "org_id", true},
		{"invalid org", "org_id", "5432x"}, {"invalid subject", "sub", 123}, {"invalid jti", "jti", 123},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkDecision(t, f.Authorizer, event(f.sign(f.key, "primary", map[string]any{tc.claim: tc.value})), "Deny")
		})
	}
	checkDecision(t, f.Authorizer, event(f.sign(newKey(t), "primary", nil)), "Deny")
	if f.reads != 0 {
		t.Error("unverified claims reached SSM")
	}
	checkDecision(t, f.Authorizer, event(f.sign(f.key, "primary", map[string]any{"nbf": nil})), "Allow")
}

func TestRejectBeforeJWKSRequest(t *testing.T) {
	f := setup(t)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.PS256, Key: f.key}, (&jose.SignerOptions{}).WithHeader("kid", "primary"))
	if err != nil {
		t.Fatal(err)
	}
	wrongAlgorithm, err := jwt.Signed(signer).Claims(map[string]any{"iss": f.issuer}).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{wrongAlgorithm, "not-a-jwt", "eyJhbGciOiJub25lIiwia2lkIjoicHJpbWFyeSJ9.e30.",
		f.sign(f.key, "", nil), f.sign(f.key, "invalid/kid", nil), f.sign(f.key, strings.Repeat("x", 257), nil)} {
		checkDecision(t, f.Authorizer, event(token), "Deny")
	}
	if f.fetches != 0 {
		t.Fatal("malformed input triggered a JWKS request")
	}
}

func TestRotationAndRefreshThrottle(t *testing.T) {
	f := setup(t)
	primary := event(f.sign(f.key, "primary", nil))
	checkDecision(t, f.Authorizer, primary, "Allow")
	checkDecision(t, f.Authorizer, primary, "Allow")
	if f.fetches != 1 || f.reads != 1 {
		t.Fatal("fresh cache was not reused")
	}

	rotated := newKey(t)
	f.jwks = keySet(t, rotated, "rotated")
	checkDecision(t, f.Authorizer, event(f.sign(rotated, "rotated", nil)), "Allow")
	checkDecision(t, f.Authorizer, primary, "Deny")
	if f.fetches != 2 {
		t.Fatal("rotation did not issue exactly one refresh")
	}
	f.clock = f.clock.Add(f.refreshInterval)
	checkDecision(t, f.Authorizer, primary, "Deny")
	if f.fetches != 3 {
		t.Fatal("expected refresh after throttle interval")
	}
}

func TestExpiredCachesFailClosedAndRecover(t *testing.T) {
	f := setup(t)
	req := event(f.sign(f.key, "primary", nil))
	checkDecision(t, f.Authorizer, req, "Allow")
	f.clock = f.clock.Add(f.keyTTL)
	f.status = http.StatusServiceUnavailable
	if _, err := f.Handle(t.Context(), req); !errors.Is(err, errKeys) {
		t.Error("expired keys reused")
	}
	f.status = http.StatusOK
	f.failure = context.DeadlineExceeded
	if _, err := f.Handle(t.Context(), req); !errors.Is(err, errAllowlist) {
		t.Error("expired allowlist reused")
	}
	f.failure = nil
	f.list = `["1234"]`
	checkDecision(t, f.Authorizer, req, "Deny")
	f.clock = f.clock.Add(f.allowlistTTL)
	f.list = `["5432"]`
	checkDecision(t, f.Authorizer, req, "Allow")
}

func TestBadKeySets(t *testing.T) {
	f := setup(t)
	var set struct {
		Keys []map[string]any `json:"keys"`
	}
	if err := json.Unmarshal([]byte(f.jwks), &set); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, value string }{
		{"use", "enc"}, {"use", ""}, {"alg", "RS512"}, {"kty", "EC"}, {"kid", "bad/kid"}, {"kid", ""}, {"n", "AQAB"},
	} {
		t.Run(tc.field+"="+tc.value, func(t *testing.T) {
			original := set.Keys[0][tc.field]
			set.Keys[0][tc.field] = tc.value
			body, err := json.Marshal(set)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = parseKeys(body); !errors.Is(err, errKeys) {
				t.Error("invalid signing key accepted")
			}
			set.Keys[0][tc.field] = original
		})
	}
	delete(set.Keys[0], "use") // An absent use is valid for an RS256 key.
	// A real realm may advertise encryption keys alongside signing keys.
	set.Keys = append(set.Keys, map[string]any{"use": "enc", "kty": "RSA", "alg": "RSA-OAEP"})
	body, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	if keys, err := parseKeys(body); err != nil || len(keys) != 1 || keys["primary"] == nil {
		t.Fatal("expected one signing key")
	}
}

func TestJWKSFailures(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{"redirect", 302, f.jwks}, {"forbidden", 403, f.jwks}, {"bad JSON", 200, "{"}, {"empty", 200, `{"keys":[]}`},
		{"duplicate kid", 200, keySet(t, f.key, "primary", "primary")},
		{"too large", 200, f.jwks + strings.Repeat(" ", maxJWKS)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.status, f.jwks = tc.status, tc.body
			count := f.fetches
			if _, err := f.fetchKeys(t.Context()); !errors.Is(err, errKeys) {
				t.Error("JWKS failure did not fail closed")
			}
			if f.fetches != count+1 {
				t.Error("followed a redirect")
			}
		})
	}
}

func TestInvalidAllowlists(t *testing.T) {
	f := setup(t)
	req := event(f.sign(f.key, "primary", nil))
	for _, list := range []string{"", "null", "[]", "{}", `[5432]`, `["5432", "invalid"]`, `["5432", null]`, `[""]`} {
		f.list = list
		if _, err := f.Handle(t.Context(), req); !errors.Is(err, errAllowlist) {
			t.Errorf("accepted invalid allowlist %s", list)
		}
	}
}

func TestConcurrentRequestsDoNotShareDecisions(t *testing.T) {
	f := setup(t)
	yes := event(f.sign(f.key, "primary", nil))
	no := event(f.sign(f.key, "primary", map[string]any{"org_id": "2222"}))
	var group sync.WaitGroup
	for i := range 16 {
		group.Go(func() {
			req, expected := yes, "Allow"
			if i%2 == 1 {
				req, expected = no, "Deny"
			}
			result, err := f.Handle(t.Context(), req)
			if err != nil || len(result.PolicyDocument.Statement) != 1 || result.PolicyDocument.Statement[0].Effect != expected {
				t.Errorf("wrong decision for request %d", i)
			}
		})
	}
	group.Wait()
	if f.fetches != 1 || f.reads != 1 {
		t.Error("expected a single fetch for each cache")
	}
}

func TestConfiguration(t *testing.T) {
	setTestEnv(t)
	for _, realm := range []struct{ name, issuer string }{{"stage", stageIssuer}, {"production", productionIssuer}} {
		t.Run(realm.name, func(t *testing.T) {
			t.Setenv("RH_SSO_ENVIRONMENT", realm.name)
			t.Setenv("ALLOWLIST_PARAMETER_NAME", "/custom/list")
			t.Setenv("JWKS_CACHE_TTL_SECONDS", "600")
			t.Setenv("ALLOWLIST_CACHE_TTL_SECONDS", "5")
			t.Setenv("UNKNOWN_KID_REFRESH_INTERVAL_SECONDS", "1")
			a, err := New(nil)
			if err != nil || a.issuer != realm.issuer || a.keyTTL != 10*time.Minute || a.allowlistTTL != 5*time.Second || a.refreshInterval != time.Second || a.parameter != "/custom/list" {
				t.Fatal("incorrect configuration")
			}
		})
	}
	for name, value := range map[string]string{
		"RH_SSO_ENVIRONMENT": "other", "RH_SSO_AUDIENCE": "other", "ALLOWLIST_PARAMETER_NAME": "",
		"JWKS_CACHE_TTL_SECONDS": "59", "ALLOWLIST_CACHE_TTL_SECONDS": "3601", "UNKNOWN_KID_REFRESH_INTERVAL_SECONDS": "bad",
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if _, err := New(nil); err == nil {
				t.Error("invalid configuration accepted")
			}
		})
	}
}
