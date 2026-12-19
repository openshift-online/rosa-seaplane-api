package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/openshift-online/rosa-seaplane-api/clientset/transport"
)

func TestSignedRequest(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"PUT", "/api/v0/authz/policies/abc?type=custom", `{"name":"example"}`},
		{"POST", "/api/v0/clusters", `{"metadata":{"name":"dev"},"spec":{"channel":"stable"}}`},
		{"PATCH", "/api/v0/nodepools/dev.workers", `{"spec":{"nodePool":{"replicas":0}}}`},
	} {
		t.Run(tc.method, func(t *testing.T) {
			testSignedRequest(t, tc.method, tc.path, tc.body)
		})
	}
}

func testSignedRequest(t *testing.T, method, path, payload string) {
	t.Helper()
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != payload || r.Method != method || r.RequestURI != "/prod"+path {
			t.Errorf("unexpected request %s %s %q (%v)", r.Method, r.RequestURI, body, err)
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 Credential=test/") || !strings.Contains(auth, "/us-east-1/execute-api/aws4_request") {
			t.Error("missing execute-api signature")
		}
		if r.Header.Get("Content-Type") != "application/json" || r.Header.Get("If-Match") != `"rev"` || r.Header.Get("X-Amz-Security-Token") != "session" {
			t.Error("missing API or signing headers")
		}
		for _, name := range []string{"Cookie", "X-Amz-Caller-Arn", "X-Amz-Account-Id", "X-OpenAPI-Token"} {
			if r.Header.Get(name) != "" {
				t.Errorf("forwarded %s", name)
			}
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = io.WriteString(w, "conflict")
	}))
	defer upstream.Close()

	target, _ := url.Parse(upstream.URL + "/prod")
	s := session{Target: target, Host: "127.0.0.1:8282", Region: "us-east-1", Token: "local"}
	cfg := aws.Config{Credentials: credentials.NewStaticCredentialsProvider("test", "secret", "session")}
	signer := transport.New(upstream.Client().Transport, cfg, s.Region, "", "")
	req := httptest.NewRequest(method, "http://"+s.Host+path, strings.NewReader(payload))
	req.Header.Set("Origin", "http://"+s.Host)
	req.Header.Set("X-OpenAPI-Token", s.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("If-Match", `"rev"`)
	for _, name := range []string{"Cookie", "Authorization", "X-Amz-Caller-Arn", "X-Amz-Account-Id", "X-Amz-Security-Token"} {
		req.Header.Set(name, "untrusted")
	}
	w := httptest.NewRecorder()
	s.handler("", signer).ServeHTTP(w, req)
	if w.Code != http.StatusConflict || w.Body.String() != "conflict" {
		t.Fatalf("got %d %q", w.Code, w.Body)
	}
}

func TestLocalUI(t *testing.T) {
	s := session{Host: "127.0.0.1:8282", Profile: "rrp-int-customer", Token: "local"}
	h := s.handler("../../api/v1alpha1/public/openapi.yaml", nil)
	for path, want := range map[string]string{
		"/": "Search clusters", "/swagger": "SwaggerUIBundle({", "/openapi.yaml": "url: /api/v0",
		"/console.js": "X-OpenAPI-Token", "/create.js": "setupCreate", "/changes.js": "requestedSpec", "/fields.js": "settings", "/console.css": ".masthead",
		"/assets/swagger-ui-bundle.js": "SwaggerUIBundle", "/assets/swagger-ui.css": ".swagger-ui",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+s.Host+path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s returned %d, expected content %q", path, w.Code, want)
		}
		if path == "/" || path == "/swagger" {
			if !strings.Contains(w.Body.String(), s.Profile) {
				t.Errorf("%s is missing the AWS profile", path)
			}
			if !strings.Contains(w.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
				t.Errorf("%s is missing the page security policy", path)
			}
		}
		if path == "/" && !strings.Contains(w.Body.String(), `data-token="local"`) {
			t.Error("console is missing the session token")
		}
	}
	for _, tc := range []struct{ method, host, origin, token string }{
		{"GET", s.Host, "", ""},
		{"POST", s.Host, "", ""},
		{"POST", s.Host, "", "stale"},
		{"POST", s.Host, "https://other.example", s.Token},
		{"POST", "other.example", "", s.Token},
	} {
		req := httptest.NewRequest(tc.method, "http://"+tc.host+"/api/v0/clusters", nil)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("X-OpenAPI-Token", tc.token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("%+v: got %d", tc, w.Code)
		}
	}
}
