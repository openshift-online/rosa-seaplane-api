package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"

	"github.com/gorilla/mux"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
)

func zeroEgressSpec(properties map[string]string) map[string]any {
	spec := map[string]any{}
	for k, v := range minSpec {
		spec[k] = v
	}
	if properties != nil {
		spec["properties"] = properties
	}
	return spec
}

func newZeroEgressTestHandler(t *testing.T, withServiceSources bool) *ClusterHandler {
	t.Helper()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	scheme := newTestScheme()
	db := seaplanedb.NewClientFrom(newClusterTestClientBuilder(scheme).Build(), logger)
	if withServiceSources {
		sources := []hypershiftv1beta1.ImageContentSource{{
			Source:  "quay.io/service/app",
			Mirrors: []string{"mirror.example.com/service"},
		}}
		return NewClusterHandler(db, "", 0, clusterAuthorizer(t, clusterReadPermit), logger, WithServiceImageContentSources(sources))
	}
	return NewClusterHandler(db, "", 0, clusterAuthorizer(t, clusterReadPermit), logger)
}

func TestDecodeClusterCreateZeroEgressRequiresPlatformMirrors(t *testing.T) {
	handler := newZeroEgressTestHandler(t, false)
	body := clusterBody("ze-cluster", zeroEgressSpec(map[string]string{"zero_egress": "true"}))
	if _, apiErr := handler.decodeClusterCreateRequest(testAccountID, body, validation.DefaultFeatureGateContext()); apiErr == nil {
		t.Fatal("decodeClusterCreateRequest() error = nil, want rejection when no platform mirrors are configured")
	} else if !strings.Contains(fmt.Sprint(apiErr.Errors), "platform-configured image mirrors") {
		t.Fatalf("errors = %v, want platform mirror rejection", apiErr.Errors)
	}
}

func TestDecodeClusterCreateZeroEgressAllowedWithPlatformMirrors(t *testing.T) {
	handler := newZeroEgressTestHandler(t, true)
	body := clusterBody("ze-cluster", zeroEgressSpec(map[string]string{"zero_egress": "TRUE"}))
	req, apiErr := handler.decodeClusterCreateRequest(testAccountID, body, validation.DefaultFeatureGateContext())
	if apiErr != nil {
		t.Fatalf("decodeClusterCreateRequest() error = %v, want success", apiErr)
	}
	if got := req.Spec.Properties["zero_egress"]; got != "true" {
		t.Fatalf("zero_egress canonicalized to %q, want %q", got, "true")
	}
}

func TestDecodeClusterCreateZeroEgressRejectsNonBoolean(t *testing.T) {
	handler := newZeroEgressTestHandler(t, true)
	body := clusterBody("ze-cluster", zeroEgressSpec(map[string]string{"zero_egress": "banana"}))
	if _, apiErr := handler.decodeClusterCreateRequest(testAccountID, body, validation.DefaultFeatureGateContext()); apiErr == nil {
		t.Fatal("decodeClusterCreateRequest() error = nil, want rejection for non-boolean zero_egress")
	}
}

func TestDecodeClusterCreateWithoutZeroEgressIsUnaffected(t *testing.T) {
	handler := newZeroEgressTestHandler(t, false)
	body := clusterBody("plain-cluster", zeroEgressSpec(map[string]string{"team": "x"}))
	if _, apiErr := handler.decodeClusterCreateRequest(testAccountID, body, validation.DefaultFeatureGateContext()); apiErr != nil {
		t.Fatalf("decodeClusterCreateRequest() error = %v, want success", apiErr)
	}
}

func TestDecodeClusterCreateZeroEgressFalseAllowedWithoutPlatformMirrors(t *testing.T) {
	handler := newZeroEgressTestHandler(t, false)
	body := clusterBody("ze-false", zeroEgressSpec(map[string]string{"zero_egress": "false"}))
	if _, apiErr := handler.decodeClusterCreateRequest(testAccountID, body, validation.DefaultFeatureGateContext()); apiErr != nil {
		t.Fatalf("decodeClusterCreateRequest() error = %v, want success", apiErr)
	}
}

func zeroEgressUpdateCR(t *testing.T, properties map[string]string) *seaplanev1alpha1.Cluster {
	t.Helper()
	cr := testClusterCR("cluster-123", "test-cluster", testAccountID)
	cr.Spec.Properties = properties
	return cr
}

func TestClusterHandler_Update_RejectsZeroEgressFlipOff(t *testing.T) {
	scheme := newTestScheme()
	cr := zeroEgressUpdateCR(t, map[string]string{"zero_egress": "true"})
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, clusterAdminPermit), logger)

	body, _ := json.Marshal(map[string]any{
		"spec": map[string]any{"properties": map[string]any{"zero_egress": "false"}},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v0/clusters/test-cluster", bytes.NewReader(body))
	req = req.WithContext(testContext(testAccountID))
	req = mux.SetURLVars(req, map[string]string{"id": "test-cluster"})

	w := httptest.NewRecorder()
	handler.Update(w, req)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", w.Code, w.Body.String())
	}
	if msg := decodeErrorMessage(t, w); !strings.Contains(msg, ErrClusterValidation.Code) {
		t.Errorf("expected message to contain %s, got %q", ErrClusterValidation.Code, msg)
	}
}

func TestClusterHandler_Update_RejectsZeroEgressFlipOn(t *testing.T) {
	scheme := newTestScheme()
	cr := zeroEgressUpdateCR(t, nil)
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, clusterAdminPermit), logger)

	body, _ := json.Marshal(map[string]any{
		"spec": map[string]any{"properties": map[string]any{"zero_egress": "true"}},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v0/clusters/test-cluster", bytes.NewReader(body))
	req = req.WithContext(testContext(testAccountID))
	req = mux.SetURLVars(req, map[string]string{"id": "test-cluster"})

	w := httptest.NewRecorder()
	handler.Update(w, req)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", w.Code, w.Body.String())
	}
}

func TestClusterHandler_Update_RejectsNonBooleanZeroEgress(t *testing.T) {
	scheme := newTestScheme()
	cr := zeroEgressUpdateCR(t, map[string]string{"zero_egress": "true"})
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, clusterAdminPermit), logger)

	body, _ := json.Marshal(map[string]any{
		"spec": map[string]any{"properties": map[string]any{"zero_egress": "banana"}},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v0/clusters/test-cluster", bytes.NewReader(body))
	req = req.WithContext(testContext(testAccountID))
	req = mux.SetURLVars(req, map[string]string{"id": "test-cluster"})

	w := httptest.NewRecorder()
	handler.Update(w, req)

	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422, got %d: %s", w.Code, w.Body.String())
	}
}

func TestClusterHandler_Update_AllowsUpdateWithZeroEgressUnchanged(t *testing.T) {
	scheme := newTestScheme()
	cr := zeroEgressUpdateCR(t, map[string]string{"zero_egress": "true"})
	fc := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cr).Build()
	logger := slog.New(slog.NewTextHandler(os.Stdout, nil))
	handler := NewClusterHandler(seaplanedb.NewClientFrom(fc, logger), "", 0, clusterAuthorizer(t, clusterAdminPermit), logger)

	body, _ := json.Marshal(map[string]any{
		"spec": map[string]any{"properties": map[string]any{"zero_egress": "true", "team": "core"}},
	})
	req := httptest.NewRequest(http.MethodPut, "/api/v0/clusters/test-cluster", bytes.NewReader(body))
	req = req.WithContext(testContext(testAccountID))
	req = mux.SetURLVars(req, map[string]string{"id": "test-cluster"})

	w := httptest.NewRecorder()
	handler.Update(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}
}
