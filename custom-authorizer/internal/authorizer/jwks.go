package authorizer

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/sync/singleflight"
)

// JWKSProvider fetches and caches the issuer's JWKS. Keys are cached by key
// ID; an unknown kid triggers a refresh so key rotation is picked up without
// waiting for cache expiry. Refresh attempts are throttled to at most one per
// minRefreshInterval and coalesced via singleflight, so unauthenticated
// callers spamming random kids cannot drive one outbound request per call.
type JWKSProvider struct {
	url string

	mu          sync.RWMutex
	keys        map[string]cryptoKey
	fetched     time.Time
	lastAttempt time.Time
	cacheTTL    time.Duration
	minRefresh  time.Duration
	sf          singleflight.Group
	client      *http.Client
}

type cryptoKey struct {
	alg string
	key interface{} // *rsa.PublicKey or *ecdsa.PublicKey
}

type jwksDoc struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kid string `json:"kid"`
	Kty string `json:"kty"`
	Alg string `json:"alg,omitempty"`
	Use string `json:"use,omitempty"`
	N   string `json:"n,omitempty"`
	E   string `json:"e,omitempty"`
	Crv string `json:"crv,omitempty"`
	X   string `json:"x,omitempty"`
	Y   string `json:"y,omitempty"`
}

// NewJWKSProvider returns a provider for the given JWKS endpoint.
func NewJWKSProvider(url string) *JWKSProvider {
	return &JWKSProvider{
		url:        url,
		keys:       map[string]cryptoKey{},
		cacheTTL:   10 * time.Minute,
		minRefresh: 30 * time.Second,
		client:     &http.Client{Timeout: 5 * time.Second},
	}
}

// Keyfunc returns a jwt.Keyfunc bound to the provider and restricted to the
// allowed algorithms (in their JWT names, e.g. "RS256").
func (p *JWKSProvider) Keyfunc(ctx context.Context, allowedAlgs ...string) jwt.Keyfunc {
	allowed := map[string]struct{}{}
	for _, a := range allowedAlgs {
		allowed[a] = struct{}{}
	}
	return func(t *jwt.Token) (interface{}, error) {
		alg := t.Method.Alg()
		if _, ok := allowed[alg]; !ok {
			return nil, fmt.Errorf("signing method %q not allowed", alg)
		}
		kid, _ := t.Header["kid"].(string)
		if kid == "" {
			return nil, errors.New("token has no kid header")
		}
		return p.publicKey(ctx, alg, kid)
	}
}

// publicKey returns the cached key for kid, refreshing the JWKS when the kid
// is unknown or the cache has expired.
func (p *JWKSProvider) publicKey(ctx context.Context, alg, kid string) (interface{}, error) {
	// Fresh cache hit: key and timestamp are read under one lock (freshKey)
	// so a concurrent refresh cannot pair an old key with a new timestamp.
	if key, fresh := p.freshKey(kid); fresh {
		if key.alg == alg {
			return key.key, nil
		}
		return nil, fmt.Errorf("kid %q has algorithm %q, token uses %q", kid, key.alg, alg)
	}

	// Throttle refreshes: an unknown kid (e.g. a token with a random kid from
	// an unauthenticated caller) must not trigger an outbound fetch per
	// request. A skipped refresh fails closed: an expired cache is not served
	// during a JWKS outage, so retired keys stop authorizing immediately.
	if time.Since(p.lastAttemptAt()) < p.minRefresh {
		return nil, fmt.Errorf("no usable JWK for kid %q (refresh throttled)", kid)
	}

	if err := p.refresh(ctx); err != nil {
		return nil, err
	}

	key, ok := p.lookup(kid)
	if !ok {
		return nil, fmt.Errorf("no JWK found for kid %q", kid)
	}
	if key.alg != alg {
		return nil, fmt.Errorf("kid %q has algorithm %q, token uses %q", kid, key.alg, alg)
	}
	return key.key, nil
}

func (p *JWKSProvider) lookup(kid string) (cryptoKey, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	key, ok := p.keys[kid]
	return key, ok
}

// freshKey returns the cached key for kid only when the cache is within its
// TTL. Key and fetch timestamp are read under a single read lock so a
// refresh completing between the two reads cannot pair a key from the
// previous JWKS generation with the new timestamp.
func (p *JWKSProvider) freshKey(kid string) (cryptoKey, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if time.Since(p.fetched) >= p.cacheTTL {
		return cryptoKey{}, false
	}
	key, ok := p.keys[kid]
	return key, ok
}

func (p *JWKSProvider) lastAttemptAt() time.Time {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.lastAttempt
}

func (p *JWKSProvider) refresh(ctx context.Context) error {
	// Coalesce concurrent refreshes within this instance: callers racing on
	// an unknown kid share one outbound fetch. Waiters can still abort on
	// their own context cancellation; the shared fetch stays alive for
	// callers that still need it.
	ch := p.sf.DoChan("refresh", func() (interface{}, error) {
		return nil, p.fetch(ctx)
	})
	select {
	case res := <-ch:
		return res.Err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p *JWKSProvider) fetch(ctx context.Context) error {
	p.mu.Lock()
	p.lastAttempt = time.Now()
	p.mu.Unlock()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return err
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return fmt.Errorf("fetching JWKS %s: %w", p.url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fetching JWKS %s: unexpected status %d", p.url, resp.StatusCode)
	}

	var doc jwksDoc
	if err := json.NewDecoder(resp.Body).Decode(&doc); err != nil {
		return fmt.Errorf("decoding JWKS from %s: %w", p.url, err)
	}

	keys := make(map[string]cryptoKey, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		pub, alg, err := k.publicKey()
		if err != nil {
			// Skip unusable keys rather than failing the whole document.
			continue
		}
		if k.Kid == "" || alg == "" {
			continue
		}
		keys[k.Kid] = cryptoKey{alg: alg, key: pub}
	}
	if len(keys) == 0 {
		return fmt.Errorf("JWKS from %s contains no usable signing keys", p.url)
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	p.keys = keys
	p.fetched = time.Now()
	return nil
}

// publicKey converts the JWK to a crypto public key, returning the JWT
// algorithm name the key supports.
func (k jwk) publicKey() (interface{}, string, error) {
	switch k.Kty {
	case "RSA":
		if k.N == "" || k.E == "" {
			return nil, "", errors.New("RSA JWK missing n/e")
		}
		n, err := decodeBase64URLBigInt(k.N)
		if err != nil {
			return nil, "", fmt.Errorf("decoding RSA modulus: %w", err)
		}
		e, err := decodeBase64URLBigInt(k.E)
		if err != nil {
			return nil, "", fmt.Errorf("decoding RSA exponent: %w", err)
		}
		if !e.IsInt64() || e.Int64() <= 0 || e.Int64() > 1<<31 {
			return nil, "", errors.New("RSA exponent out of range")
		}
		key := &rsa.PublicKey{N: n, E: int(e.Int64())}
		alg := k.Alg
		if alg == "" {
			alg = "RS256"
		}
		return key, alg, nil
	case "EC":
		crv, err := curveFor(k.Crv)
		if err != nil {
			return nil, "", err
		}
		x, err := decodeBase64URLBigInt(k.X)
		if err != nil {
			return nil, "", fmt.Errorf("decoding EC x: %w", err)
		}
		y, err := decodeBase64URLBigInt(k.Y)
		if err != nil {
			return nil, "", fmt.Errorf("decoding EC y: %w", err)
		}
		//nolint:staticcheck // SA1019: X/Y field construction is deprecated but still required to hand golang-jwt an *ecdsa.PublicKey.
		key := &ecdsa.PublicKey{Curve: crv, X: x, Y: y}
		alg := k.Alg
		if alg == "" {
			alg = map[string]string{
				"P-256": "ES256",
				"P-384": "ES384",
				"P-521": "ES512",
			}[k.Crv]
		}
		return key, alg, nil
	default:
		return nil, "", fmt.Errorf("unsupported JWK key type %q", k.Kty)
	}
}

func curveFor(crv string) (elliptic.Curve, error) {
	switch crv {
	case "P-256":
		return elliptic.P256(), nil
	case "P-384":
		return elliptic.P384(), nil
	case "P-521":
		return elliptic.P521(), nil
	default:
		return nil, fmt.Errorf("unsupported EC curve %q", crv)
	}
}

func decodeBase64URLBigInt(s string) (*big.Int, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return nil, err
	}
	return new(big.Int).SetBytes(b), nil
}
