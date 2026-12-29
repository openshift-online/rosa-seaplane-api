package main

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestLocalCedar(t *testing.T) {
	// No target or signer. Validation must work without API connectivity.
	s := session{Host: "127.0.0.1:8282", Token: "local"}
	h := s.handler("", nil)
	call := func(method, path, text, token string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+s.Host+"/local/cedar/"+path, strings.NewReader(text))
		req.Header.Set("X-OpenAPI-Token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s got %d, want %d: %s", path, w.Code, want, w.Body)
		}
		return w.Body.String()
	}
	call("GET", "actions", "", "", 403)
	call("POST", "validate", "", "stale", 403)
	call("GET", "validate", "", s.Token, 405)
	var actions map[string]cedarAction
	if err := json.Unmarshal([]byte(call("GET", "actions", "", s.Token, 200)), &actions); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(actions["ScaleNodePool"].Parents, "NodePoolAdmin") ||
		!slices.Contains(actions["ListClusters"].Resources, "Collection") ||
		!slices.Contains(actions["LabelResource"].Resources, "Cluster") ||
		len(actions["ReadOnly"].Resources) != 0 || len(actions) < 48 {
		t.Fatalf("incomplete action catalog: %v", actions)
	}
	const valid = `permit(principal, action in Seaplane::Action::"ReadOnly", resource);`
	for _, text := range []string{valid, `@description("example") permit(principal in ?principal, action == Seaplane::Action::"ListClusters", resource);`,
		`forbid(principal, action == Seaplane::Action::"DeleteCluster", resource) when { resource.hasTag("Environment") && resource.getTag("Environment") == "production" };`,
		valid + strings.Repeat(" ", 65536-len(valid))} {
		call("POST", "validate", text, s.Token, 204)
	}
	for _, text := range []string{"", valid + valid, "permit(", `permit(principal == ?resource, action, resource);`,
		`permit(principal, action == Seaplane::Action::"Missing", resource);`,
		`permit(principal, action == Seaplane::Action::"ListClusters", resource is Seaplane::Cluster);`,
		`permit(principal, action == Seaplane::Action::"DescribeCluster", resource) when {resource.getTag("key") == "team"};`} {
		if call("POST", "validate", text, s.Token, 422) == "" {
			t.Error("expected a diagnostic")
		}
	}
	call("POST", "validate", string([]byte{0xff}), s.Token, 400)
	call("POST", "validate", strings.Repeat("é", 32769), s.Token, 413)
}
