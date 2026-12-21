// Package authorizer implements the API Gateway REST REQUEST authorizer for /sso.
package authorizer

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strings"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws/arn"
)

type request = events.APIGatewayCustomAuthorizerRequestTypeRequest

// Response preserves the existing gateway contract, including scalar actions
// and resources and no identity context on a denial.
type Response struct {
	PrincipalID    string `json:"principalId"`
	PolicyDocument struct {
		Version   string
		Statement []statement
	} `json:"policyDocument"`
	Context map[string]string `json:"context,omitempty"`
}

type statement struct {
	Action   string
	Effect   string
	Resource string
}

func policy(method, effect, principal string) Response {
	result := Response{PrincipalID: principal}
	result.PolicyDocument.Version = "2012-10-17"
	result.PolicyDocument.Statement = []statement{{Action: "execute-api:Invoke", Effect: effect, Resource: method}}
	return result
}

var (
	errUnauthorized = errors.New("Unauthorized") // Exact message selects API Gateway's 401 response.
	errInvalidToken = errors.New("invalid SSO token")
	errKeys         = errors.New("trusted SSO signing keys unavailable")
	errAllowlist    = errors.New("SSO organization allowlist unavailable")
)

// Handle returns a policy for this method only. Dependency errors never become an allow.
func (a *Authorizer) Handle(ctx context.Context, event request) (Response, error) {
	if event.MethodArn == "" {
		return Response{}, errors.New("missing gateway method ARN")
	}
	log := slog.With("request_id", event.RequestContext.RequestID)
	deny := func(reason string) (Response, error) {
		log.Info("SSO authorizer denied", "reason", reason)
		return policy(event.MethodArn, "Deny", "unauthenticated"), nil
	}
	token, err := credential(event)
	if errors.Is(err, errUnauthorized) {
		log.Info("SSO authorizer denied", "reason", "missing_or_ambiguous_token")
		return Response{}, errUnauthorized
	}
	if err != nil {
		return deny("malformed_authorization_header")
	}
	caller, _, unique := header(event, "X-Amz-Caller-Arn")
	account, ok := callerAccount(caller)
	if !unique || !ok {
		return deny("unsupported_caller_arn")
	}
	org, err := a.verify(ctx, token)
	if errors.Is(err, errInvalidToken) {
		return deny("token_invalid")
	}
	if err != nil {
		return Response{}, err
	}
	allowed, err := a.allowed(ctx, org)
	if err != nil {
		return Response{}, err
	}
	if !allowed {
		return deny("organization_not_allowlisted")
	}
	log.Info("SSO authorizer allowed", "org_id", org, "caller_arn", caller)
	result := policy(event.MethodArn, "Allow", org)
	result.Context = map[string]string{"orgId": org, "callerArn": caller, "accountId": account}
	return result, nil
}

// Gateway can supply the same header in both maps. Never choose between
// conflicting values based on map iteration order.
func header(event request, name string) (value string, present, unique bool) {
	for k, v := range event.Headers {
		if strings.EqualFold(k, name) {
			if present {
				return "", true, false
			}
			value, present = v, true
		}
	}
	seen := false
	for k, values := range event.MultiValueHeaders {
		if strings.EqualFold(k, name) {
			if seen || len(values) != 1 || (present && values[0] != value) {
				return "", true, false
			}
			value, present, seen = values[0], true, true
		}
	}
	return value, present, true
}

func credential(event request) (string, error) {
	if auth, present, unique := header(event, "Authorization"); present {
		parts := strings.Fields(auth)
		if !unique || len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
			return "", errInvalidToken
		}
		return parts[1], nil
	}
	raw, _, unique := header(event, "Cookie")
	if !unique {
		return "", errUnauthorized
	}
	cookies, err := http.ParseCookie(raw)
	if err != nil {
		return "", errUnauthorized
	}
	var token string
	found := false
	for _, cookie := range cookies {
		if cookie.Name == "cs_jwt" {
			if found {
				return "", errUnauthorized
			}
			token, found = cookie.Value, true
		}
	}
	if token == "" {
		return "", errUnauthorized
	}
	return strings.TrimSpace(token), nil
}

var (
	accountID = regexp.MustCompile(`^[0-9]{12}$`)
	iamName   = regexp.MustCompile(`^[A-Za-z0-9+=,.@_-]{1,64}$`)
)

// This selector is only format-checked. The current allowlist does not bind
// a Red Hat organization to the selected AWS identity.
func callerAccount(raw string) (string, bool) {
	id, err := arn.Parse(raw)
	if err != nil || id.Partition != "aws" || id.Region != "" || !accountID.MatchString(id.AccountID) {
		return "", false
	}
	parts := strings.Split(id.Resource, "/")
	user := id.Service == "iam" && parts[0] == "user" && len(parts) >= 2 && len(id.Resource) <= 512
	session := id.Service == "sts" && parts[0] == "assumed-role" && len(parts) == 3
	if !user && !session {
		return "", false
	}
	for _, part := range parts[1:] {
		if part == "." || part == ".." || !iamName.MatchString(part) {
			return "", false
		}
	}
	return id.AccountID, true
}
