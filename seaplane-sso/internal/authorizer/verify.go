package authorizer

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

var (
	signingID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,256}$`)
	orgID     = regexp.MustCompile(`^[0-9]+$`)
)

func (a *Authorizer) verify(ctx context.Context, raw string) (string, error) {
	token, err := jwt.ParseSigned(raw, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil || len(token.Headers) != 1 || !signingID.MatchString(token.Headers[0].KeyID) {
		return "", errInvalidToken
	}
	key, err := a.publicKey(ctx, token.Headers[0].KeyID)
	if err != nil {
		return "", err
	}

	// jwt.Audience accepts strings too. The Red Hat contract requires an array.
	var claims struct {
		Issuer    string          `json:"iss"`
		Audience  []string        `json:"aud"`
		Org       string          `json:"org_id"`
		Expiry    jwt.NumericDate `json:"exp"`
		NotBefore jwt.NumericDate `json:"nbf"`
		IssuedAt  jwt.NumericDate `json:"iat"`
		Subject   string          `json:"sub"`
		ID        string          `json:"jti"`
	}
	if err := token.Claims(key, &claims); err != nil {
		return "", errInvalidToken
	}
	if claims.Issuer != a.issuer || !slices.Contains(claims.Audience, audience) || !orgID.MatchString(claims.Org) {
		return "", errInvalidToken
	}
	now := a.now()
	if !now.Before(claims.Expiry.Time()) || now.Before(claims.NotBefore.Time()) || now.Before(claims.IssuedAt.Time()) {
		return "", errInvalidToken
	}
	return claims.Org, nil
}

const maxJWKS = 256 * 1024

func (a *Authorizer) fetchKeys(ctx context.Context) (map[string]*rsa.PublicKey, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.issuer+"/protocol/openid-connect/certs", nil)
	if err != nil {
		return nil, errKeys
	}
	req.Header.Set("Accept", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return nil, errKeys
	}
	defer func() {
		if err := resp.Body.Close(); err != nil {
			slog.Warn("failed to close SSO signing key response")
		}
	}()
	if resp.StatusCode != http.StatusOK {
		return nil, errKeys
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxJWKS+1))
	if err != nil || len(data) > maxJWKS {
		return nil, errKeys
	}
	return parseKeys(data)
}

func parseKeys(data []byte) (map[string]*rsa.PublicKey, error) {
	var set struct {
		Keys []json.RawMessage `json:"keys"`
	}
	if err := json.Unmarshal(data, &set); err != nil {
		return nil, errKeys
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, raw := range set.Keys {
		var meta struct {
			Type      string  `json:"kty"`
			Algorithm string  `json:"alg"`
			Use       *string `json:"use"`
		}
		if json.Unmarshal(raw, &meta) != nil || meta.Type != "RSA" || meta.Algorithm != "RS256" || (meta.Use != nil && *meta.Use != "sig") {
			continue
		}
		var jwk jose.JSONWebKey
		if json.Unmarshal(raw, &jwk) != nil || !signingID.MatchString(jwk.KeyID) || keys[jwk.KeyID] != nil {
			return nil, errKeys
		}
		key, ok := jwk.Key.(*rsa.PublicKey)
		if !ok || !jwk.Valid() || key.N.BitLen() < 2048 {
			return nil, errKeys
		}
		keys[jwk.KeyID] = key
	}
	if len(keys) == 0 {
		return nil, errKeys
	}
	return keys, nil
}
