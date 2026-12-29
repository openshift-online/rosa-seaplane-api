package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func testCommand(t *testing.T, line string) command {
	t.Helper()
	cmd, err := parseCommand(line, "default")
	if err != nil {
		t.Fatalf("parse %q: %v", line, err)
	}
	return cmd
}

func TestCommand(t *testing.T) {
	for _, line := range []string{"", "oc", "exec pod bash", "delete pods", "whoami --raw",
		"get --raw=/api", "get pods/exec/more", "get pods .", "get pod/a b", "get pods/../",
		"get pods -n ../test", "get pods -n foo -A", "get pods -o jsonpath", "get pods --watch",
		"oc logs pod/", "logs ../../pod", "logs p -c ../x", "logs p --tail=9999", "logs p -A", "get pods | sh",
		"describe", "describe pod/../x", "describe pod/foo -A", "describe pods --show-events=maybe",
		"describe nodes -o json", "describe pods --server=attacker", "get pods --show-events=false", "connect dev", "version --raw",
	} {
		if _, err := parseCommand(line, "default"); err == nil {
			t.Errorf("accepted %q", line)
		}
	}
	for _, tc := range []struct {
		line, resource, name, ns, output, selector string
		all                                        bool
	}{
		{"oc get deploy/foo --namespace=apps -o yaml", "deploy", "foo", "apps", "yaml", "", false},
		{"kubectl get pods -A --selector=app=router -o wide", "pods", "", "local", "wide", "app=router", true},
		{"get po router --output json", "po", "router", "local", "json", "", false},
		{"oc describe po/router -n apps", "po", "router", "apps", "", "", false},
		{"kubectl describe pods -A -l app=web", "pods", "", "local", "", "app=web", true},
	} {
		got, err := parseCommand(tc.line, "local")
		if err != nil || got.resource != tc.resource || got.name != tc.name || got.namespace != tc.ns || got.all != tc.all || got.selector != tc.selector || got.output != tc.output {
			t.Errorf("%s: %+v %v", tc.line, got, err)
		}
	}
}

type shellTransport func(*http.Request) *http.Response

func (rt shellTransport) RoundTrip(r *http.Request) (*http.Response, error) { return rt(r), nil }
func reply(code int, body string) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}
}

const coreDiscovery = `{"kind":"APIGroupDiscoveryList","items":[{"metadata":{},"versions":[{"version":"v1","resources":[
{"resource":"pods","singularResource":"pod","shortNames":["po"],"scope":"Namespaced","verbs":["get","list"]},
{"resource":"pods/exec","scope":"Namespaced","verbs":["get"]},
{"resource":"secrets","shortNames":["secret"],"scope":"Namespaced","verbs":["list"]}]}]}]}`
const namedDiscovery = `{"kind":"APIGroupDiscoveryList","items":[{"metadata":{"name":"config.openshift.io"},"versions":[
{"version":"v1","resources":[{"resource":"clusteroperators","shortNames":["co"],"scope":"Cluster","verbs":["get","list"]}]}]},
{"metadata":{"name":"demo.test"},"versions":[{"version":"v1","resources":[{"resource":"widgets","scope":"Cluster","verbs":["list"]}]}]}]}`
const testTable = `{"kind":"Table","columnDefinitions":[{"name":"Name"},{"name":"Node","priority":1}],"rows":[{"cells":["router","worker"],"object":{"metadata":{"name":"router","namespace":"apps","annotations":{"last-applied":"private-data"}},"spec":{"key":"private-data"}}}]}`

func TestServerVersion(t *testing.T) {
	k := guestClient{ctx: t.Context(), origin: "https://api.demo.example.org", login: &login{}, transport: shellTransport(func(req *http.Request) *http.Response {
		if req.Method != "GET" || req.URL.Path != "/version" {
			t.Fatal(req.Method, req.URL)
		}
		return reply(200, `{"gitVersion":"v1.35.0","platform":"linux/amd64"}`)
	})}
	cmd := testCommand(t, "kubectl version")
	if got, err := k.execute(cmd); err != nil || got.Text != "Server version: v1.35.0  linux/amd64" {
		t.Fatal(got.Text, err)
	}
}

func TestGuestQueries(t *testing.T) {
	var last *http.Request
	k := guestClient{ctx: t.Context(), origin: "https://api.demo.example.org", login: &login{Token: "test"}, transport: shellTransport(func(req *http.Request) *http.Response {
		last = req
		if req.Method != "GET" && req.URL.Path != "/apis/authentication.k8s.io/v1/selfsubjectreviews" {
			t.Errorf("unexpected write to %s", req.URL.Path)
		}
		switch req.URL.Path {
		case "/api":
			return reply(200, coreDiscovery)
		case "/apis":
			return reply(200, namedDiscovery)
		case "/apis/authentication.k8s.io/v1/selfsubjectreviews":
			if req.Method != "POST" {
				t.Error("expected identity review")
			}
			return reply(201, `{"status":{"userInfo":{"username":"aws:caller"}}}`)
		case "/api/v1/namespaces/apps/pods/router/log":
			return reply(200, "log line")
		}
		if req.Header.Get("Accept") == tableAccept {
			return reply(200, testTable)
		}
		return reply(200, `{"kind":"Pod","metadata":{"name":"router"}}`)
	})}
	run := func(line string) result {
		t.Helper()
		res, err := k.execute(testCommand(t, line))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if got := run("api-resources"); len(got.Resources) != 3 {
		t.Fatalf("catalog: %v", got.Resources)
	}
	got := run("get po -A -l app=router -o wide")
	if last.URL.Path != "/api/v1/pods" || last.URL.Query().Get("labelSelector") != "app=router" || !got.All || !got.Wide || got.Table.Rows[0].Object.Metadata.Namespace != "apps" {
		t.Fatalf("table: %s %+v", last.URL, got)
	}
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-data") {
		t.Fatal("table leaked row contents")
	}
	run("get co network")
	if last.URL.Path != "/apis/config.openshift.io/v1/clusteroperators/network" {
		t.Fatal(last.URL)
	}
	run("get widgets.demo.test")
	if last.URL.Query().Get("includeObject") != "None" {
		t.Fatal("requested unnecessary object metadata")
	}
	if got := run("oc get pod/router -o yaml -n apps"); !strings.Contains(got.Text, "kind: Pod") || last.URL.Path != "/api/v1/namespaces/apps/pods/router" {
		t.Fatal(got.Text, last.URL)
	}
	if got := run("get pod/router -o json"); !json.Valid([]byte(got.Text)) {
		t.Fatal(got.Text)
	}
	if got := run("logs router -n apps -c proxy --tail=12"); got.Text != "log line" || last.URL.Query().Get("tailLines") != "12" || last.URL.Query().Get("container") != "proxy" {
		t.Fatal(got.Text, last.URL)
	}
	if got := run("whoami"); got.Text != "aws:caller" {
		t.Fatal(got.Text)
	}
	before := last
	for _, line := range []string{"get secrets", "get secret", "get widgets -o yaml", "get widgets foo", "get unknown", "describe secrets", "describe widgets.demo.test"} {
		cmd := testCommand(t, line)
		if _, err := k.execute(cmd); err == nil || last != before {
			t.Errorf("%q reached cluster", line)
		}
	}
}

func TestShellLogin(t *testing.T) {
	target := testURL(t, "https://seaplane.example/prod")
	s := clusterShell{platform: target}
	count, reads := 0, 0
	tokenStatus, guestStatus := 200, 200
	s.signer = shellTransport(func(r *http.Request) *http.Response {
		if r.Header.Get("Authorization") != "" || r.URL.Host != "seaplane.example" {
			t.Fatal("unexpected signed request")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /prod/api/v0/clusters/dev":
			return reply(200, `{"metadata":{"uid":"u1"},"status":{"baseDomain":"example.org","controlPlaneEndpoint":{"host":"api.assigned.example.org","port":443}}}`)
		case "POST /prod/api/v0/clusters/dev/token":
			count++
			return reply(tokenStatus, fmt.Sprintf(`{"token":"private-%d","expirationTimestamp":%q}`, count, time.Now().Add(15*time.Minute).Format(time.RFC3339)))
		default:
			t.Fatal(r.URL)
			return nil
		}
	})
	s.guest = shellTransport(func(r *http.Request) *http.Response {
		reads++
		if r.URL.Host != "api.assigned.example.org:443" || r.URL.Scheme != "https" || r.Header.Get("Authorization") != fmt.Sprintf("Bearer private-%d", count) || r.Header.Get("X-OpenAPI-Token") != "" {
			t.Fatal("unexpected guest destination or auth")
		}
		if reads == 1 {
			return reply(401, "")
		}
		return reply(guestStatus, "log")
	})
	query := func(uid string, want int, part string) {
		t.Helper()
		w := httptest.NewRecorder()
		body := fmt.Sprintf(`{"command":"logs router","cluster":"dev","uid":%q,"host":"untrusted.invalid"}`, uid)
		s.serve(w, httptest.NewRequest("POST", "/local/shell", strings.NewReader(body)))
		if w.Code != want || !strings.Contains(w.Body.String(), part) || strings.Contains(w.Body.String(), "private-") {
			t.Fatalf("%d: %s", w.Code, w.Body.String())
		}
	}
	query("stale", 502, "cluster changed")
	if count != 0 {
		t.Fatal("requested a token for the wrong cluster")
	}
	query("u1", 200, "log")
	query("u1", 200, "log")
	if count != 2 || reads != 3 {
		t.Fatalf("tokens %d, reads %d", count, reads)
	}
	guestStatus = 403
	query("u1", 502, "Kubernetes RBAC: HTTP 403")
	if count != 2 {
		t.Fatal("retried a forbidden request")
	}
	s.session("u1", "https://api.assigned.example.org:443").ExpirationTimestamp = time.Now()
	tokenStatus = 403
	query("u1", 502, "ClusterAuthenticate")
	if count != 3 || reads != 4 {
		t.Fatal("unexpected refresh behavior")
	}
}

func TestShellBoundary(t *testing.T) {
	for _, tc := range []struct{ host, domain string }{
		{"api.dev.example.org", ""}, {"api.dev.example.org", "other.org"}, {"api.dev.example.org@evil.test", "example.org"}, {"localhost", "example.org"}, {"api../foo.example.org", "example.org"},
	} {
		if _, err := (endpoint{Host: tc.host}).origin(tc.domain); err == nil {
			t.Errorf("accepted host %q for %q", tc.host, tc.domain)
		}
	}
	s := session{Host: "127.0.0.1:8282", Token: "local"}
	w := httptest.NewRecorder()
	s.handler("", nil).ServeHTTP(w, httptest.NewRequest("POST", "http://"+s.Host+"/local/shell", nil))
	if w.Code != 403 {
		t.Fatal(w.Code)
	}
}

func TestShellTerminal(t *testing.T) {
	t.Setenv("ROSA_CLI_BIN", "/missing/rosa")
	t.Setenv("AWS_CONFIG_FILE", "/tmp/team profile")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "never-export-this")
	target := testURL(t, "https://seaplane.example/prod")
	s := clusterShell{platform: target, region: "us-east-1", profile: "dev's $(id)"}
	s.signer = shellTransport(func(r *http.Request) *http.Response {
		if r.Method != "GET" || r.URL.Path != "/prod/api/v0/clusters/dev" {
			t.Fatal("terminal instructions must not request credentials", r.URL)
		}
		return reply(200, `{"metadata":{"uid":"u1"},"status":{"baseDomain":"example.org","controlPlaneEndpoint":{"host":"api.assigned.example.org"}}}`)
	})
	input := shellRequest{Cluster: "dev", UID: "u1"}
	cmd := testCommand(t, "connect")
	got, err := s.run(t.Context(), input, cmd)
	if err != nil || len(s.sessions) != 0 || !strings.Contains(got.Notice, "make openapi-ui-rosa") || strings.Contains(got.Text, "never-export-this") {
		t.Fatal(got, err)
	}
	for _, part := range []string{"export AWS_CONFIG_FILE='/tmp/team profile'", "KUBECONFIG=$(mktemp)", `trap 'rm -f -- "$KUBECONFIG"' EXIT`,
		`create kubeconfig --cluster dev --seaplane-url https://seaplane.example/prod --region us-east-1 --profile 'dev'\''s $(id)'`} {
		if !strings.Contains(got.Text, part) {
			t.Fatalf("missing %q in %s", part, got.Text)
		}
	}
	input.UID = "other"
	if _, err := s.run(t.Context(), input, cmd); err == nil {
		t.Fatal("generated instructions for replaced cluster")
	}
	t.Setenv("AWS_CONFIG_FILE", "")
	t.Setenv("ROSA_CLI_BIN", "/bin/sh")
	s.profile = "personal"
	if got, err := s.terminal("dev"); err != nil || got.Notice != "" || strings.Contains(got.Text, "export AWS_") || !strings.Contains(got.Text, "--profile personal") {
		t.Fatal(got, err)
	}
}

func TestResolveResource(t *testing.T) {
	resources := []resource{
		{Resource: "pods", Group: "metrics.k8s.io"},
		{Resource: "gadgets", Group: "test.io", Short: []string{"pods", "deployments"}},
		{Resource: "pods", Short: []string{"po"}},
		{Resource: "deployments", Group: "apps"},
	}
	for name, want := range map[string]string{"pods": "pods", "po": "pods", "pods.metrics.k8s.io": "pods.metrics.k8s.io", "deployments": "deployments.apps"} {
		r, err := resolve(resources, name)
		if err != nil || r.qualified() != want {
			t.Errorf("%s resolved to %s (%v)", name, r.qualified(), err)
		}
	}
}
