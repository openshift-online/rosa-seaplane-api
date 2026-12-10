package middleware

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAuditWriterAndAmbiguousHeaders(t *testing.T) {
	var logs bytes.Buffer
	inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Error("audit wrapper removed the recorder's Flusher")
		}
		if _, ok := w.(http.Hijacker); ok {
			t.Error("audit wrapper added unsupported Hijacker")
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusAccepted)
		w.WriteHeader(http.StatusInternalServerError)
		if _, err := w.Write([]byte(`{"ok":true}`)); err != nil {
			t.Fatal(err)
		}
	})
	const invalidHeader = "not a raw log string"
	req := httptest.NewRequest(http.MethodGet, "/ignore", nil)
	req.Header.Set(HeaderGatewayRequestID, invalidHeader)
	req.Header.Add(HeaderGatewayExtendedRequestID, "first")
	req.Header.Add(HeaderGatewayExtendedRequestID, "second")
	w := httptest.NewRecorder()
	AuditRequests(slog.New(slog.NewJSONHandler(&logs, nil)), inner).ServeHTTP(w, req)
	if w.Code != http.StatusAccepted || w.Body.String() != `{"ok":true}` || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("response changed: status %d, body %s, headers %v", w.Code, w.Body, w.Header())
	}
	var record map[string]any
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatal(err)
	}
	if record["status"] != float64(http.StatusAccepted) || record["gateway_request_id"] != "" || record["gateway_extended_request_id"] != "" {
		t.Fatalf("wrong status or ambiguous correlation accepted: %v", record)
	}
}
