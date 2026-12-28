package authorizer

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-lambda-go/events"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
	"github.com/aws/aws-sdk-go-v2/service/ssm/types"
	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
)

const (
	userARN   = "arn:aws:iam::123456789012:user/team/alice"
	roleARN   = "arn:aws:sts::123456789012:assumed-role/reader/alice"
	methodARN = "arn:aws:execute-api:us-east-1:123456789012:example/prod/GET/sso/api/v0/live"
	marker    = "synthetic-private-claim"
)

type fixture struct {
	*Authorizer
	clock                  time.Time
	key                    *rsa.PrivateKey
	jwks                   string
	status, fetches, reads int
	list                   string
	failure, keyFailure    error
	closeFailure           error
	t                      *testing.T
}

func newKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func keySet(t *testing.T, key *rsa.PrivateKey, kids ...string) string {
	t.Helper()
	var set jose.JSONWebKeySet
	for _, kid := range kids {
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: &key.PublicKey, KeyID: kid, Algorithm: "RS256", Use: "sig"})
	}
	encoded, err := json.Marshal(set)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func setTestEnv(t *testing.T) {
	t.Helper()
	t.Setenv("RH_SSO_AUDIENCE", audience)
	t.Setenv("JWKS_CACHE_TTL_SECONDS", "3600")
	t.Setenv("ALLOWLIST_CACHE_TTL_SECONDS", "60")
	t.Setenv("UNKNOWN_KID_REFRESH_INTERVAL_SECONDS", "30")
	t.Setenv("RH_SSO_ENVIRONMENT", "stage")
	t.Setenv("ALLOWLIST_PARAMETER_NAME", defaultParameter)
}

func setup(t *testing.T) *fixture {
	t.Helper()
	setTestEnv(t)
	f := &fixture{clock: time.Unix(1800000000, 0), key: newKey(t), list: `["5432"]`, status: 200, t: t}
	a, err := New(f)
	if err != nil {
		t.Fatal(err)
	}
	f.Authorizer = a
	f.now = func() time.Time { return f.clock }
	f.client.Transport = f
	f.jwks = keySet(t, f.key, "primary")
	return f
}

type keyResponseBody struct {
	io.Reader
	closeErr error
}

func (b keyResponseBody) Close() error { return b.closeErr }

// Mock the transport, keeping request construction, redirects and response
// parsing in the real client. No credential may leave with a key request.
func (f *fixture) RoundTrip(req *http.Request) (*http.Response, error) {
	f.fetches++
	if req.URL.String() != f.issuer+"/protocol/openid-connect/certs" ||
		req.Method != http.MethodGet || req.Body != nil || !reflect.DeepEqual(req.Header, http.Header{"Accept": {"application/json"}}) {
		f.t.Error("unexpected JWKS request")
	}
	if f.keyFailure != nil {
		return nil, f.keyFailure
	}
	header := http.Header{}
	if f.status == http.StatusFound {
		header.Set("Location", "https://example.invalid/keys")
	}
	body := keyResponseBody{Reader: strings.NewReader(f.jwks), closeErr: f.closeFailure}
	return &http.Response{StatusCode: f.status, Header: header, Body: body, Request: req}, nil
}

func (f *fixture) GetParameter(_ context.Context, in *ssm.GetParameterInput, _ ...func(*ssm.Options)) (*ssm.GetParameterOutput, error) {
	f.reads++
	if aws.ToString(in.Name) != defaultParameter || aws.ToBool(in.WithDecryption) {
		f.t.Error("unexpected allowlist request")
	}
	if f.failure != nil {
		return nil, f.failure
	}
	return &ssm.GetParameterOutput{Parameter: &types.Parameter{Value: aws.String(f.list)}}, nil
}

func (f *fixture) sign(key *rsa.PrivateKey, kid string, overrides map[string]any) string {
	f.t.Helper()
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", kid))
	if err != nil {
		f.t.Fatal(err)
	}
	claims := map[string]any{
		"iss": f.issuer, "aud": []string{"other", audience}, "org_id": "5432",
		"exp": f.now().Add(2 * time.Hour).Unix(), "nbf": f.now().Unix(), "sub": marker,
	}
	for k, v := range overrides {
		if v == nil {
			delete(claims, k)
		} else {
			claims[k] = v
		}
	}
	token, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		f.t.Fatal(err)
	}
	return token
}

func event(token string) request {
	return request{
		MethodArn:      methodARN,
		RequestContext: events.APIGatewayCustomAuthorizerRequestTypeRequestContext{RequestID: "request-1"},
		Headers:        map[string]string{"X-Amz-Caller-Arn": userARN, "Cookie": "session=opaque; cs_jwt=" + token},
	}
}

func checkDecision(t *testing.T, a *Authorizer, req request, effect string) {
	t.Helper()
	got, err := a.Handle(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.PolicyDocument.Statement) != 1 || got.PolicyDocument.Statement[0] != (statement{Action: "execute-api:Invoke", Effect: effect, Resource: methodARN}) || got.PolicyDocument.Version != "2012-10-17" {
		t.Fatalf("unexpected policy: %+v", got.PolicyDocument)
	}
	if effect == "Deny" && (got.PrincipalID != "unauthenticated" || got.Context != nil) {
		t.Error("denial contains an identity")
	}
}

func TestGatewayResponse(t *testing.T) {
	f := setup(t)
	valid := f.sign(f.key, "primary", nil)
	for _, caller := range []string{userARN, roleARN} {
		req := event(valid)
		req.Headers["X-Amz-Caller-Arn"] = caller
		got, err := f.Handle(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(got)
		if err != nil {
			t.Fatal(err)
		}
		expected := `{
            "principalId": "5432",
            "policyDocument": {
                "Version": "2012-10-17",
                "Statement": [{"Action": "execute-api:Invoke", "Effect": "Allow", "Resource": "` + methodARN + `"}]
            },
            "context": {"orgId": "5432", "callerArn": "` + caller + `", "accountId": "123456789012"}
        }`
		var response, want any
		if json.Unmarshal(raw, &response) != nil || json.Unmarshal([]byte(expected), &want) != nil || !reflect.DeepEqual(response, want) {
			t.Errorf("wrong gateway JSON: %s", raw)
		}
	}
	if _, err := f.Handle(t.Context(), request{}); err == nil {
		t.Fatal("missing method ARN accepted")
	}
}

func TestCredentialSelection(t *testing.T) {
	f := setup(t)
	valid := f.sign(f.key, "primary", nil)
	cookie := "cs_jwt=" + valid
	bearer := "Bearer " + valid
	for _, tc := range []struct{ name, auth, cookie, want string }{
		{"cookie", "", "other=value; " + cookie, "Allow"},
		{"browser cookies", "", "session=abc%2F123; preferences=lang%3Den; " + cookie + "; locale=en-US", "Allow"},
		{"quoted token", "", "cs_jwt=\"" + valid + "\"", "Allow"},
		{"bearer", "bEaReR " + valid, "", "Allow"},
		{"bearer wins", bearer, "cs_jwt=invalid", "Allow"},
		{"invalid bearer wins", "Bearer bad", cookie, "Deny"},
		{"malformed header", "Bearer", cookie, "Deny"},
		{"wrong scheme", "Basic bad", cookie, "Deny"},
		{"malformed token", "", "cs_jwt=invalid", "Deny"},
		{"missing", "", "other=value", "Unauthorized"},
		{"empty", "", "cs_jwt=", "Unauthorized"},
		{"duplicate", "", "cs_jwt=first; " + cookie, "Unauthorized"},
		{"duplicate empty", "", "cs_jwt=; " + cookie, "Unauthorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := event("")
			req.Headers["Cookie"] = tc.cookie
			if tc.auth != "" {
				req.Headers["aUtHoRiZaTiOn"] = tc.auth
			}
			if tc.want == "Unauthorized" {
				if _, err := f.Handle(t.Context(), req); err == nil || err.Error() != "Unauthorized" {
					t.Errorf("want gateway 401, got %v", err)
				}
				return
			}
			checkDecision(t, f.Authorizer, req, tc.want)
		})
	}
	req := event(valid)
	req.Headers["Authorization"] = ""
	checkDecision(t, f.Authorizer, req, "Deny")
	req.Headers["Authorization"] = bearer
	req.MultiValueHeaders = map[string][]string{"authorization": {bearer}}
	checkDecision(t, f.Authorizer, req, "Allow")
	req.MultiValueHeaders["authorization"] = []string{bearer, "Bearer other"}
	checkDecision(t, f.Authorizer, req, "Deny")
	req = event(valid)
	req.MultiValueHeaders = map[string][]string{"Cookie": {cookie, "cs_jwt=other"}}
	if _, err := f.Handle(t.Context(), req); !errors.Is(err, errUnauthorized) {
		t.Error("ambiguous multi-value cookie accepted")
	}
	req.MultiValueHeaders = map[string][]string{"X-Amz-Caller-Arn": {roleARN}}
	checkDecision(t, f.Authorizer, req, "Deny")
	req.MultiValueHeaders = nil
	req.Headers["x-amz-caller-arn"] = roleARN
	checkDecision(t, f.Authorizer, req, "Deny")
}

func TestInvalidARNsRejectedBeforeLookup(t *testing.T) {
	f := setup(t)
	req := event(f.sign(f.key, "primary", nil))
	for _, raw := range []string{"", "arn:aws:iam::123456789012:role/reader", "arn:aws:iam::123456789012:root",
		"arn:aws-us-gov:iam::123456789012:user/alice", "arn:aws:iam:us-east-1:123456789012:user/alice",
		"arn:aws:iam::1234:user/alice", "arn:aws:iam::123456789012:user/../bob",
		"arn:aws:iam::123456789012:user/", "arn:aws:iam::123456789012:user/" + strings.Repeat("x", 65),
		"arn:aws:sts::123456789012:assumed-role/path/reader/alice", "arn:aws:sts::123456789012:assumed-role/reader"} {
		t.Run(raw, func(t *testing.T) {
			req.Headers["X-Amz-Caller-Arn"] = raw
			checkDecision(t, f.Authorizer, req, "Deny")
		})
	}
	if f.fetches+f.reads != 0 {
		t.Error("invalid selector reached dependencies")
	}
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &logs
}

func TestAllowLogOmitsCallerIdentity(t *testing.T) {
	f := setup(t)
	logs := captureLogs(t)
	const org = "9876543210"
	const session = "alice@example.com"
	const caller = "arn:aws:sts::123456789012:assumed-role/reader/" + session
	f.list = `["` + org + `"]`
	req := event(f.sign(f.key, "primary", map[string]any{"org_id": org}))
	for _, arn := range []string{userARN, caller} {
		req.Headers["X-Amz-Caller-Arn"] = arn
		checkDecision(t, f.Authorizer, req, "Allow")
	}
	for _, value := range []string{org, "123456789012", userARN, caller, session, "org_id", "caller_arn"} {
		if strings.Contains(logs.String(), value) {
			t.Error("identity in authorization logs")
		}
	}
	if !strings.Contains(logs.String(), "SSO authorizer allowed") || !strings.Contains(logs.String(), "request-1") {
		t.Error("missing allow decision or request ID")
	}
}

func TestKeyResponseCloseFailure(t *testing.T) {
	f := setup(t)
	logs := captureLogs(t)
	f.closeFailure = errors.New("upstream detail " + marker)
	checkDecision(t, f.Authorizer, event(f.sign(f.key, "primary", nil)), "Allow")
	if !strings.Contains(logs.String(), "failed to close SSO signing key response") || strings.Contains(logs.String(), marker) {
		t.Error("expected a sanitized close warning")
	}
}

func TestNoCredentialDisclosure(t *testing.T) {
	f := setup(t)
	logs := captureLogs(t)
	token := f.sign(f.key, "primary", nil)
	req := event(token)
	req.Headers["Authorization"] = "Bearer " + token
	checkDecision(t, f.Authorizer, req, "Allow")
	f.clock = f.clock.Add(f.allowlistTTL)
	f.list = `["9999"]`
	checkDecision(t, f.Authorizer, req, "Deny")
	f.clock = f.clock.Add(f.allowlistTTL)
	f.failure = errors.New("upstream error " + token)
	out, err := f.Handle(t.Context(), req)
	if !errors.Is(err, errAllowlist) || out.Context != nil {
		t.Fatal("expected sanitized dependency failure")
	}
	f.clock = f.clock.Add(f.keyTTL)
	f.keyFailure = errors.New("key retrieval failed " + token)
	_, keyErr := f.Handle(t.Context(), req)
	if !errors.Is(keyErr, errKeys) {
		t.Fatal("expected sanitized JWKS failure")
	}
	raw, marshalErr := json.Marshal(out)
	if marshalErr != nil {
		t.Fatal(marshalErr)
	}
	for _, secret := range []string{token, marker, "session=opaque", "Bearer ", "cs_jwt=", strings.Split(token, ".")[1]} {
		if strings.Contains(logs.String()+string(raw)+err.Error()+keyErr.Error(), secret) {
			t.Error("credential data in logs or response")
		}
	}
	if !strings.Contains(logs.String(), "request-1") || !strings.Contains(logs.String(), "organization_not_allowlisted") {
		t.Error("missing safe decision diagnostics")
	}
}
