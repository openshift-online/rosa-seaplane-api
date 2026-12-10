package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestAPIRequestAudit(t *testing.T) {
	_, db, authorization := resourceServerWithManagement(t, []string{
		actionPermit("ListClusters"), actionPermit("DeleteCluster"),
	}, interceptor.Funcs{}, resourceFixtures()...)
	var logs bytes.Buffer
	auditLogger := slog.New(slog.NewJSONHandler(&logs, nil))
	logger := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: slog.LevelWarn}))
	cfg := config.NewConfig()
	cfg.Regional.AWSRegion = "us-east-1"
	srv, err := NewWithAuditLogger(cfg, seaplanedb.NewClientFrom(db, logger), authorization, logger, auditLogger)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, method, path, user, operation, requested, resource, decision string
		status                                                             int
		ids                                                                bool
	}{
		{
			name: "allowed collection", method: http.MethodGet, path: "/api/v0/clusters", user: "test",
			operation: "/api/v0/clusters", decision: "allow", status: http.StatusOK, ids: true,
		},
		{
			name: "Cedar denial", method: http.MethodDelete, path: "/api/v0/clusters/parent", user: "ungranted",
			operation: "/api/v0/clusters/{id}", requested: "parent", resource: resourceTestClusterID,
			decision: "deny", status: http.StatusForbidden, ids: true,
		},
		{
			name: "accepted deletion keeps immutable UID", method: http.MethodDelete, path: "/api/v0/clusters/parent", user: "test",
			operation: "/api/v0/clusters/{id}", requested: "parent", resource: resourceTestClusterID,
			decision: "allow", status: http.StatusAccepted, ids: true,
		},
		{
			name: "missing deleted object did not reach Cedar", method: http.MethodDelete, path: "/api/v0/clusters/parent", user: "test",
			operation: "/api/v0/clusters/{id}", requested: "parent", decision: "unknown", status: http.StatusNotFound, ids: true,
		},
		{
			name: "identity rejection", method: http.MethodGet, path: "/api/v0/clusters",
			operation: "/api/v0/clusters", decision: "deny", status: http.StatusForbidden, ids: true,
		},
		{
			name: "public route without gateway IDs", method: http.MethodGet, path: "/api/v0/live",
			operation: "/api/v0/live", decision: "unknown", status: http.StatusOK,
		},
		{
			name: "unmatched route", method: http.MethodGet, path: "/api/v0/never-register-this", user: "test",
			decision: "unknown", status: http.StatusNotFound, ids: true,
		},
		{
			name: "management action allowed", method: http.MethodGet, path: "/api/v0/authz/policies/seed-admin", user: "admin",
			operation: "/api/v0/authz/policies/{id}", requested: "seed-admin", resource: "seed-admin",
			decision: "allow", status: http.StatusOK, ids: true,
		},
		{
			name: "management action denied", method: http.MethodGet, path: "/api/v0/authz/policies/seed-admin", user: "test",
			operation: "/api/v0/authz/policies/{id}", requested: "seed-admin",
			decision: "deny", status: http.StatusForbidden, ids: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			req := httptest.NewRequest(tc.method, tc.path+"?token=omit-this-query-value", strings.NewReader("omit-this-body"))
			req.Header.Set("Authorization", "omit-this-auth-header")
			req.Header.Set(middleware.HeaderRequestID, "omit-this-untrusted-id")
			callerARN := ""
			if tc.user != "" {
				callerARN = "arn:aws:iam::" + resourceTestAccount + ":user/" + tc.user
				if tc.user == "admin" {
					callerARN = "arn:aws:sts::" + resourceTestAccount + ":assumed-role/admin/session"
				}
				req.Header.Set(middleware.HeaderAccountID, resourceTestAccount)
				req.Header.Set(middleware.HeaderCallerARN, callerARN)
			}
			gatewayID, extendedID := "", ""
			if tc.ids {
				gatewayID, extendedID = "f81d4fae-7dec-11d0-a765-00a0c91e6bf6", "aBc+DeFgIJkLM="
				req.Header.Set(middleware.HeaderGatewayRequestID, gatewayID)
				req.Header.Set(middleware.HeaderGatewayExtendedRequestID, extendedID)
			}
			w := httptest.NewRecorder()
			srv.apiServer.Handler.ServeHTTP(w, req)
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d, body = %s", w.Code, tc.status, w.Body)
			}

			event := oneAPIRequestEvent(t, logs.String())
			for key, want := range map[string]string{
				"gateway_request_id": gatewayID, "gateway_extended_request_id": extendedID,
				"caller_arn": callerARN, "method": tc.method, "operation": tc.operation,
				"requested_resource": tc.requested, "resource_id": tc.resource, "authorization_decision": tc.decision,
			} {
				if event[key] != want {
					t.Errorf("%s = %v, want %q", key, event[key], want)
				}
			}
			if event["status"] != float64(w.Code) {
				t.Errorf("log status = %v, actual status = %d", event["status"], w.Code)
			}
			encoded, err := json.Marshal(event)
			if err != nil {
				t.Fatal(err)
			}
			if bytes.Contains(encoded, []byte("omit-this")) || bytes.Contains(encoded, []byte("never-register-this")) {
				t.Errorf("unexpected raw request data in event: %s", encoded)
			}
		})
	}
}

func oneAPIRequestEvent(t *testing.T, logs string) map[string]any {
	t.Helper()
	var event map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs), "\n") {
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatal(err)
		}
		if record["event"] == "api_request_completed" {
			if event != nil {
				t.Fatal("duplicate API request completion event")
			}
			event = record
		}
	}
	if event == nil {
		t.Fatal("no API request completion event")
	}
	return event
}
