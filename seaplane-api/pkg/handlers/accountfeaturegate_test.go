package handlers

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestAccountFeatureGateHandlerGetCurrentDefaultsWhenMissing(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	db := seaplanedb.NewClientFrom(fake.NewClientBuilder().WithScheme(scheme).Build(), testLogger())
	h := NewAccountFeatureGateHandler(db, testLogger())
	r := httptest.NewRequest(http.MethodGet, "/api/v0/feature_gate", nil).WithContext(testContext("123456789012"))
	w := httptest.NewRecorder()

	h.GetCurrent(w, r)

	if w.Code != http.StatusOK {
		t.Fatalf("get current status = %d: %s", w.Code, w.Body.String())
	}
	var got public.AccountFeatureGate
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode get current response: %v", err)
	}
	if got.Name != accountFeatureGateName || got.Namespace != "account-123456789012" || got.Spec.FeatureSet != public.AccountFeatureSetDefault {
		t.Fatalf("unexpected default response: %#v", got)
	}
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
