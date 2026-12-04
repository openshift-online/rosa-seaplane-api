package authorizer

import (
	"fmt"
	"os"
	"strings"
)

// Default claim names used when not overridden by configuration.
const (
	DefaultOrgClaim  = "org_id"
	DefaultUserClaim = "sub"
	DefaultJWKSPath  = "/.well-known/jwks.json"
)

// DefaultAllowedAlgs restricts the token signing algorithms to asymmetric
// ones; "none" and HMAC (which would let the public JWKS act as an HMAC
// secret) are always rejected.
var DefaultAllowedAlgs = []string{"RS256", "RS384", "RS512", "ES256", "ES384", "ES512", "PS256", "PS384", "PS512"}

// Config is the authorizer configuration. It is sourced from environment
// variables set by the Lambda's Terraform module.
type Config struct {
	// IssuerURL is the expected OIDC issuer ("iss") of the token.
	IssuerURL string
	// OrgAllowlist is the set of org IDs allowed through the gateway.
	OrgAllowlist map[string]struct{}
	// OrgClaim is the token claim holding the org ID (default "org_id").
	OrgClaim string
	// AllowedAlgs restricts accepted signing algorithms.
	AllowedAlgs []string

	// jwksURL overrides the JWKS endpoint (tests only); defaults to
	// <issuer>/.well-known/jwks.json.
	jwksURL string
}

// ConfigFromEnv reads the Lambda configuration:
//
//	OIDC_ISSUER_URL  (required)  expected token issuer
//	ORG_ALLOWLIST    (required)  comma-separated org IDs
//	ORG_CLAIM        (optional)  org claim name, default "org_id"
//	JWKS_URL         (optional)  override JWKS endpoint
func ConfigFromEnv() (*Config, error) {
	cfg := &Config{
		OrgClaim:     envOr("ORG_CLAIM", DefaultOrgClaim),
		jwksURL:      os.Getenv("JWKS_URL"),
		AllowedAlgs:  DefaultAllowedAlgs,
		OrgAllowlist: map[string]struct{}{},
	}

	cfg.IssuerURL = strings.TrimSpace(os.Getenv("OIDC_ISSUER_URL"))
	if cfg.IssuerURL == "" {
		return nil, fmt.Errorf("OIDC_ISSUER_URL is not set")
	}

	for _, org := range strings.Split(os.Getenv("ORG_ALLOWLIST"), ",") {
		if org = strings.TrimSpace(org); org != "" {
			cfg.OrgAllowlist[org] = struct{}{}
		}
	}
	if len(cfg.OrgAllowlist) == 0 {
		return nil, fmt.Errorf("ORG_ALLOWLIST is not set or empty")
	}

	return cfg, nil
}

// JWKSURL returns the JWKS endpoint for the configured issuer.
func (c *Config) JWKSURL() string {
	if c.jwksURL != "" {
		return c.jwksURL
	}
	return strings.TrimRight(c.IssuerURL, "/") + DefaultJWKSPath
}

// OrgAllowed reports whether org is allowlisted.
func (c *Config) OrgAllowed(org string) bool {
	_, ok := c.OrgAllowlist[org]
	return ok
}

func envOr(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}
