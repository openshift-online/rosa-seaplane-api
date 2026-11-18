package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	cedar "github.com/cedar-policy/cedar-go"
	"github.com/gorilla/mux"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestManagementMalformedHTTP rejects injected fields, trailing JSON, and invalid preconditions before service calls.
func TestManagementMalformedHTTP(t *testing.T) {
	h := NewManagementHandler(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, tc := range []struct {
		name, method, path, body, match string
		call                            http.HandlerFunc
	}{
		{"unknown owner", "POST", "/", `{"id":"x","content":"x","ownerAccountId":"other"}`, "", h.CreatePolicy},
		{"trailing", "POST", "/", `{"id":"x","content":"x"} {}`, "", h.CreatePolicy},
		{"null", "POST", "/", `null`, "", h.CreatePolicy},
		{"attachment region", "POST", "/", `{"policy":{"id":"x","type":"custom"},"principalArn":"x","region":"us-west-2"}`, "", h.CreateAttachment},
		{"nested injection", "POST", "/", `{"policy":{"id":"x","type":"custom","ownerAccountId":"x"},"principalArn":"x"}`, "", h.CreateAttachment},
		{"missing revision", "PUT", "/", `{"content":"x"}`, "", h.UpdatePolicy},
		{"unquoted revision", "PUT", "/", `{"content":"x"}`, "550e8400-e29b-41d4-a716-446655440000", h.UpdatePolicy},
		{"weak revision", "DELETE", "/", "", `W/"550e8400-e29b-41d4-a716-446655440000"`, h.DeletePolicy},
		{"revision list", "DELETE", "/", "", `"550e8400-e29b-41d4-a716-446655440000", "550e8400-e29b-41d4-a716-446655440000"`, h.DeletePolicy},
		{"bad kind", "GET", "/?type=other", "", "", h.GetPolicy},
		{"bad scope", "GET", "/?scope=other", "", "", h.ListAttachments},
		{"missing delete scope", "DELETE", "/", "", `"550e8400-e29b-41d4-a716-446655440000"`, h.DeleteAttachment},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			r.Header.Set("If-Match", tc.match)
			r = mux.SetURLVars(r, map[string]string{"id": "x"})
			w := httptest.NewRecorder()
			tc.call(w, r)
			var status metav1.Status
			if w.Code != 400 || json.Unmarshal(w.Body.Bytes(), &status) != nil || status.Kind != "Status" {
				t.Fatalf("got %d %s", w.Code, w.Body)
			}
		})
	}
}

// TestManagementErrorPrivacy keeps submitted policy content out of responses and logs.
func TestManagementErrorPrivacy(t *testing.T) {
	var logs bytes.Buffer
	h := NewManagementHandler(nil, slog.New(slog.NewTextHandler(&logs, nil)))
	content := "sensitive-policy-source"
	// Stored policy text can appear in either a cause or a Cedar diagnostic.
	for _, err := range []error{
		fmt.Errorf("%w: %s", authz.ErrValidation, content),
		&authz.Failure{Err: fmt.Errorf("bad token %s", content)},
		&authz.Failure{Diagnostics: []cedar.DiagnosticError{{Message: content}}},
	} {
		logs.Reset()
		w := httptest.NewRecorder()
		h.writeError(w, httptest.NewRequest("GET", "/", nil), err)
		if strings.Contains(logs.String(), content) || strings.Contains(w.Body.String(), content) {
			t.Errorf("policy content leaked: logs=%s response=%s", &logs, w.Body)
		}
	}
}

// TestManagementErrors preserves typed service failures as structured Status responses.
func TestManagementErrors(t *testing.T) {
	h := NewManagementHandler(nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	for _, tc := range []struct {
		err  error
		code int
	}{
		{authz.ErrValidation, 422}, {authz.ErrManagementDenied, 403}, {authz.ErrManagedPolicy, 403},
		{authz.ErrNotFound, 404}, {authz.ErrConflict, 409}, {authz.ErrUnavailable, 503},
		{&authz.Failure{}, 500},
		{&authz.Failure{Err: authz.ErrUnavailable, Stage: authz.StageResolution, Action: authz.ListPolicies}, 503},
		{&authz.Failure{Err: authz.ErrNotFound}, 500},
		{&authz.Failure{Err: authz.ErrValidation}, 500},
		{&authz.Failure{Err: authz.ErrConflict}, 500},
		{&authz.Denial{}, 403},
	} {
		w := httptest.NewRecorder()
		h.writeError(w, httptest.NewRequest("GET", "/", nil), tc.err)
		if w.Code != tc.code {
			t.Fatalf("%v: %d %s", tc.err, w.Code, w.Body)
		}
	}
}

// TestManagementAuthzLogs explains denials and failures with grant provenance, as resource requests do.
func TestManagementAuthzLogs(t *testing.T) {
	var logs bytes.Buffer
	h := NewManagementHandler(nil, slog.New(slog.NewTextHandler(&logs, nil)))
	source := []authz.Provenance{{PolicyID: "policy-1", PolicyRevision: "rev-1", AttachmentID: "attachment-1", AttachmentRevision: "rev-2"}}
	for _, tc := range []struct {
		err  error
		want []string
	}{
		{&authz.Denial{Action: authz.ListPolicies, Provenance: source}, []string{"level=INFO", `msg="request authorization denied"`, "action=ListPolicies"}},
		{&authz.Failure{Stage: authz.StageBinding, Action: authz.ListPolicies, Provenance: source}, []string{"level=ERROR", `msg="request authorization failed"`, "action=ListPolicies", "stage=binding"}},
	} {
		logs.Reset()
		h.writeError(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil), tc.err)
		for _, want := range append(tc.want, "caller_arn=", "policy-1", "rev-1", "attachment-1", "rev-2") {
			if !strings.Contains(logs.String(), want) {
				t.Errorf("%T log missing %q: %s", tc.err, want, &logs)
			}
		}
	}
}
