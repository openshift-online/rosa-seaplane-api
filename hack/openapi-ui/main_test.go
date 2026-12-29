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

func testURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestSignedRequest(t *testing.T) {
	for _, tc := range []struct{ method, path, body string }{
		{"GET", "/api/v0/clusters/dev", ""},
		{"GET", "/api/v0/nodepools?clusterId=parent&limit=100&offset=0", ""},
		{"GET", "/api/v0/nodepools/dev.workers", ""},
		{"PUT", "/api/v0/authz/policies/abc?type=custom", `{"name":"example"}`},
		{"DELETE", "/api/v0/clusters/dev", ""},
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
		if _, err := io.WriteString(w, "conflict"); err != nil {
			t.Errorf("write upstream conflict response: %v", err)
		}
	}))
	defer upstream.Close()

	target := testURL(t, upstream.URL+"/prod")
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
		"/features": "Search features", "/access": "policy-editor", "/access.js": "authz/policies", "/resources.js": "labelPatch",
		"/seaplane.svg": "#ff4343", "/aws.js": "suggestAWS", "/roles.json": "controlPlaneOperatorARN",
		"/infrastructure": "Prepare infrastructure", "/infrastructure.js": "Verify", "/inventory.js": "reviewDraft", "/guided.js": "guided/check", "/configurations.js": "configurationStore", "/guided.css": "#steps",
		"/builder.js": "policyBuilder", "/cedar.js": "fromStatement",
		"/account": "workspace", "/account.js": "oidc_configs", "/manage.js": "function mount",
		"/ui.js": "X-OpenAPI-Token", "/console.js": "renderList", "/shell.js": "/local/shell", "/create.js": "setupCreate", "/changes.js": "requestedSpec", "/fields.js": "settings", "/console.css": ".masthead",
		"/assets/swagger-ui-bundle.js": "SwaggerUIBundle", "/assets/swagger-ui.css": ".swagger-ui",
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "http://"+s.Host+path, nil))
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), want) {
			t.Errorf("GET %s returned %d, expected content %q", path, w.Code, want)
		}
		if path == "/" || path == "/infrastructure" || path == "/account" || path == "/access" || path == "/swagger" || path == "/features" {
			if !strings.Contains(w.Body.String(), `href="/features"`) || !strings.Contains(w.Body.String(), `href="`+path+`" aria-current="page"`) {
				t.Errorf("%s is missing navigation or the active tab", path)
			}
			if !strings.Contains(w.Body.String(), `rel="icon" type="image/svg+xml" href="/seaplane.svg"`) {
				t.Errorf("%s is missing the console favicon", path)
			}
			if !strings.Contains(w.Body.String(), s.Profile) {
				t.Errorf("%s is missing the AWS profile", path)
			}
			policy := w.Header().Get("Content-Security-Policy")
			if !strings.Contains(policy, "style-src 'self'") || strings.Contains(policy, "'unsafe-inline'") {
				t.Errorf("%s should allow only local stylesheets", path)
			}
			if !strings.Contains(policy, "frame-ancestors 'none'") {
				t.Errorf("%s is missing the page security policy", path)
			}
		}
		if path == "/" && !strings.Contains(w.Body.String(), `data-token="local"`) {
			t.Error("console is missing the session token")
		}
		if path == "/" {
			for _, text := range []string{"Temporary workaround", `href="/features#aws-suggestions"`, `href="/features#aws-provisioning"`} {
				if !strings.Contains(w.Body.String(), text) {
					t.Errorf("AWS form is missing %q", text)
				}
			}
		}
	}
	for _, tc := range []struct{ method, host, origin, token string }{
		{"GET", s.Host, "", ""},
		{"POST", s.Host, "", ""},
		{"POST", s.Host, "", "stale"},
		{"GET", s.Host, "", "locax"},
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

func TestFeatureGuide(t *testing.T) {
	s := session{Host: "127.0.0.1:8282", Token: "test-session-token"}
	w := httptest.NewRecorder()
	s.handler("", nil).ServeHTTP(w, httptest.NewRequest("GET", "http://"+s.Host+"/features", nil))
	body := w.Body.String()
	policy := w.Header().Get("Content-Security-Policy")
	if !strings.Contains(policy, "connect-src 'none'") || strings.Contains(policy+body, s.Token) || strings.Contains(body, "/console.js") {
		t.Fatal("the guide must work locally without the API session or cluster requests")
	}
	for _, group := range featureGroups {
		for _, f := range group.Features {
			if f.ID == "" || f.Details == "" || strings.Count(body, `href="#`+f.ID+`"`) != 1 || strings.Count(body, `<article id="`+f.ID+`"`) != 1 {
				t.Errorf("%q needs one index link and one unique reference entry", f.Title)
			}
			if f.Operation != "" && !strings.Contains(body, `href="/swagger#/`+f.Operation+`"`) {
				t.Errorf("%q has a broken API Explorer link", f.Title)
			}
		}
	}
}
