package authorizer

import (
	"github.com/aws/aws-lambda-go/events"
	"github.com/golang-jwt/jwt/v5"
)

// Allow builds an Allow policy for the method ARN with the given authorizer
// context. The context values are referenced by the API Gateway integration
// to set the forwarded X-Installer-Role-Arn / X-Org-Id / X-User-Id headers.
func Allow(methodArn string, context map[string]interface{}) events.APIGatewayCustomAuthorizerResponse {
	return events.APIGatewayCustomAuthorizerResponse{
		PrincipalID: "user",
		PolicyDocument: events.APIGatewayCustomAuthorizerPolicy{
			Version: "2012-10-17",
			Statement: []events.IAMPolicyStatement{
				{
					Action:   []string{"execute-api:Invoke"},
					Effect:   "Allow",
					Resource: []string{methodArn},
				},
			},
		},
		Context: context,
	}
}

// DenyAll builds a Deny policy for the method ARN. API Gateway turns this
// into a 403 for the caller.
func DenyAll(methodArn string) events.APIGatewayCustomAuthorizerResponse {
	return events.APIGatewayCustomAuthorizerResponse{
		PrincipalID: "user",
		PolicyDocument: events.APIGatewayCustomAuthorizerPolicy{
			Version: "2012-10-17",
			Statement: []events.IAMPolicyStatement{
				{
					Action:   []string{"execute-api:Invoke"},
					Effect:   "Deny",
					Resource: []string{methodArn},
				},
			},
		},
	}
}

// OrgID returns the org claim from the token claims. Only the configured
// claim name is read; alias claims are deliberately not consulted so the
// allowlist cannot be bypassed through unconfigured claims.
func OrgID(claims jwt.MapClaims, claim string) string {
	if v, ok := claims[claim].(string); ok && v != "" {
		return v
	}
	return ""
}

// Subject returns the token subject claim.
func Subject(claims jwt.MapClaims) string {
	s, _ := claims.GetSubject()
	return s
}
