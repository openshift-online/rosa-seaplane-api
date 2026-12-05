package authorizer

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
)

// TestJWKSProvider_RotatesOnUnknownKid verifies that a token signed with a
// key published only after the initial JWKS fetch still validates: an
// unknown kid triggers a refresh instead of a permanent denial.
func TestJWKSProvider_RotatesOnUnknownKid(t *testing.T) {
	oldKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	newKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	var rotated atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		key := oldKey
		kid := "key-1"
		if rotated.Load() {
			key = newKey
			kid = "key-2"
		}
		writeJWKS(w, key, kid)
	}))
	t.Cleanup(server.Close)

	p := NewJWKSProvider(server.URL)
	keyfunc := p.Keyfunc(context.Background(), "RS256")

	signWith := func(kid string, key *rsa.PrivateKey) string {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{
			"iss": testIssuer, "sub": "user", "exp": time.Now().Add(time.Hour).Unix(),
		})
		tok.Header["kid"] = kid
		s, err := tok.SignedString(key)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Prime the cache with key-1.
	if _, err := jwt.Parse(signWith("key-1", oldKey), keyfunc); err != nil {
		t.Fatalf("expected key-1 to validate: %v", err)
	}

	// Simulate the minimum refresh interval having elapsed since the prime.
	p.mu.Lock()
	p.lastAttempt = time.Now().Add(-p.minRefresh)
	p.mu.Unlock()

	// Rotate: key-2 is unknown to the cache, forcing a refresh.
	rotated.Store(true)
	if _, err := jwt.Parse(signWith("key-2", newKey), keyfunc); err != nil {
		t.Fatalf("expected key-2 to validate after rotation: %v", err)
	}

	// key-1 was rotated out and must no longer validate.
	if _, err := jwt.Parse(signWith("key-1", oldKey), keyfunc); err == nil {
		t.Fatal("expected key-1 to fail after rotation")
	}
}

func TestJWKSProvider_ThrottlesUnknownKidRefreshes(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}

	var fetches atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		writeJWKS(w, key, "key-1")
	}))
	t.Cleanup(server.Close)

	p := NewJWKSProvider(server.URL)
	keyfunc := p.Keyfunc(context.Background(), "RS256")

	throwaway, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	unknownKidToken := func() string {
		tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": testIssuer})
		tok.Header["kid"] = "bogus-kid"
		s, err := tok.SignedString(throwaway)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	// Prime the cache (1 fetch).
	if _, err := jwt.Parse(unknownKidToken(), keyfunc); err == nil {
		t.Fatal("expected error for unknown kid")
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("expected 1 fetch after prime, got %d", got)
	}

	// A burst of unknown-kid tokens must not trigger additional fetches.
	for i := 0; i < 20; i++ {
		if _, err := jwt.Parse(unknownKidToken(), keyfunc); err == nil {
			t.Fatal("expected error for unknown kid")
		}
	}
	if got := fetches.Load(); got != 1 {
		t.Fatalf("expected refresh throttling to keep fetches at 1, got %d", got)
	}
}

func TestJWKSProvider_Unreachable(t *testing.T) {
	p := NewJWKSProvider("http://127.0.0.1:0/jwks")
	keyfunc := p.Keyfunc(context.Background(), "RS256")

	throwaway, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, jwt.MapClaims{"iss": testIssuer})
	tok.Header["kid"] = "any"
	s, err := tok.SignedString(throwaway)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := jwt.Parse(s, keyfunc); err == nil {
		t.Fatal("expected error for unreachable JWKS")
	}
}
