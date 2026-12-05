// Package authorizer implements the browser API Gateway custom Lambda
// authorizer for the Platform API.
//
// Per request it:
//   - validates the bearer JWT against the configured OIDC issuer (JWKS
//     fetch, signature, expiry, issuer, alg=none rejection)
//   - checks the token's org claim against the configured allowlist
//   - extracts the installer role ARN from the X-Installer-Role-Arn header
//
// On success it returns an Allow policy whose context carries the installer
// role ARN, org ID, and user ID, which the API Gateway integration maps to
// the X-Installer-Role-Arn / X-Org-Id / X-User-Id request headers forwarded
// to the platform-api pods.
package authorizer

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/golang-jwt/jwt/v5"
)

const (
	// AuthorizationHeader carries the bearer token: "Authorization: Bearer <jwt>".
	AuthorizationHeader = "Authorization"
	// InstallerRoleHeader carries the installer role ARN set by the console.
	InstallerRoleHeader = "X-Installer-Role-Arn"

	// Context keys exposed on the authorizer context; the API Gateway
	// integration maps them to forwarded request headers.
	ContextInstallerRoleArn = "installerRoleArn"
	ContextOrgID            = "orgId"
	ContextUserID           = "userId"

	bearerPrefix = "Bearer "
)

// Handler is the Lambda authorizer entry point.
type Handler struct {
	cfg  *Config
	jwks *JWKSProvider
}

// NewHandler builds a Handler from cfg. The JWKS endpoint defaults to
// <issuer>/.well-known/jwks.json.
func NewHandler(cfg *Config) *Handler {
	return &Handler{
		cfg:  cfg,
		jwks: NewJWKSProvider(cfg.JWKSURL()),
	}
}

// Handle implements the REQUEST-type custom authorizer contract for REST
// APIs. Every failure — including internal ones such as an unreachable JWKS
// endpoint — returns a Deny policy with a nil error, so infrastructure
// failures surface as 403 denials (distinguishable from invalid tokens only
// via logs) rather than as authorizer errors.
func (h *Handler) Handle(ctx context.Context, event events.APIGatewayCustomAuthorizerRequestTypeRequest) (events.APIGatewayCustomAuthorizerResponse, error) {
	token := bearerToken(event.Headers)
	if token == "" {
		log.Printf("deny: missing bearer token, methodArn=%s", event.MethodArn)
		return DenyAll(event.MethodArn), nil
	}

	installerRoleArn, _ := headerValue(event.Headers, InstallerRoleHeader)
	if installerRoleArn == "" {
		log.Printf("deny: missing %s header, methodArn=%s", InstallerRoleHeader, event.MethodArn)
		return DenyAll(event.MethodArn), nil
	}

	claims, err := h.validateToken(ctx, token)
	if err != nil {
		log.Printf("deny: invalid token: %v, methodArn=%s", err, event.MethodArn)
		return DenyAll(event.MethodArn), nil
	}

	orgID := OrgID(claims, h.cfg.OrgClaim)
	if orgID == "" {
		log.Printf("deny: token has no %q claim, sub=%s", h.cfg.OrgClaim, Subject(claims))
		return DenyAll(event.MethodArn), nil
	}
	if !h.cfg.OrgAllowed(orgID) {
		log.Printf("deny: org %q not in allowlist, sub=%s", orgID, Subject(claims))
		return DenyAll(event.MethodArn), nil
	}

	userID := Subject(claims)
	log.Printf("allow: org=%s user=%s methodArn=%s", orgID, userID, event.MethodArn)
	return Allow(event.MethodArn, map[string]interface{}{
		ContextInstallerRoleArn: installerRoleArn,
		ContextOrgID:            orgID,
		ContextUserID:           userID,
	}), nil
}

// validateToken parses and verifies the JWT. Signature verification uses the
// issuer's JWKS; jwt.Parse enforces exp/nbf and the registered issuer claim.
// alg=none (and any unexpected algorithm) is rejected by restricting the
// parser to the signing methods the JWKS keys can produce.
func (h *Handler) validateToken(ctx context.Context, token string) (jwt.MapClaims, error) {
	parsed, err := jwt.Parse(token, h.jwks.Keyfunc(ctx, h.cfg.AllowedAlgs...),
		jwt.WithValidMethods(h.cfg.AllowedAlgs),
		jwt.WithIssuer(h.cfg.IssuerURL),
		jwt.WithExpirationRequired(),
	)
	if err != nil {
		return nil, err
	}
	claims, ok := parsed.Claims.(jwt.MapClaims)
	if !ok || !parsed.Valid {
		return nil, errors.New("invalid token claims")
	}
	return claims, nil
}

// bearerToken extracts the raw JWT from an "Authorization: Bearer <token>"
// header. Header lookup is case-insensitive (API Gateway lowercases header
// names in event.Headers).
func bearerToken(headers map[string]string) string {
	if value, ok := headerValue(headers, AuthorizationHeader); ok {
		if len(value) > len(bearerPrefix) && strings.EqualFold(value[:len(bearerPrefix)], bearerPrefix) {
			return strings.TrimSpace(value[len(bearerPrefix):])
		}
	}
	return ""
}

// headerValue returns the trimmed value of the named header using a
// case-insensitive lookup.
func headerValue(headers map[string]string, name string) (string, bool) {
	for n, v := range headers {
		if strings.EqualFold(n, name) {
			return strings.TrimSpace(v), true
		}
	}
	return "", false
}
