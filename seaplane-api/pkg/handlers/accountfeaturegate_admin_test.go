package handlers

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
)

const manageAccountFeatureGatePermit = `permit(principal, action == Seaplane::Action::"ManageAccountFeatureGate", resource);`

func TestAccountFeatureGateAdminHandlerCRUD(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	db := seaplanedb.NewClientFrom(fake.NewClientBuilder().WithScheme(scheme).Build(), testLogger())
	h := NewAccountFeatureGateAdminHandler(db, testAccountID, clusterAuthorizer(t, manageAccountFeatureGatePermit), testLogger())
	targetAccount := "999999999999"
	request := func(method, body string) *http.Request {
		r := httptest.NewRequest(method, "/api/v0/account_feature_gates/"+targetAccount, bytes.NewBufferString(body)).WithContext(testContext(testAccountID))
		return mux.SetURLVars(r, map[string]string{"accountID": targetAccount})
	}
	body := `{"metadata":{"name":"features"},"spec":{"featureGates":{"ExampleGate":true}}}`

	w := httptest.NewRecorder()
	h.Create(w, request(http.MethodPost, body))
	if w.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.Get(w, request(http.MethodGet, ""))
	if w.Code != http.StatusOK {
		t.Fatalf("get status = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.Update(w, request(http.MethodPut, `{"metadata":{"name":"features"},"spec":{"featureSet":"TechPreviewNoUpgrade","featureGates":{"ExampleGate":false}}}`))
	if w.Code != http.StatusOK {
		t.Fatalf("update status = %d: %s", w.Code, w.Body.String())
	}

	w = httptest.NewRecorder()
	h.Delete(w, request(http.MethodDelete, ""))
	if w.Code != http.StatusNoContent {
		t.Fatalf("delete status = %d: %s", w.Code, w.Body.String())
	}
}

func TestAccountFeatureGateAdminHandlerRejectsCustomerWithAllActions(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}
	h := NewAccountFeatureGateAdminHandler(
		seaplanedb.NewClientFrom(fake.NewClientBuilder().WithScheme(scheme).Build(), testLogger()),
		testAccountID,
		clusterAuthorizer(t, lifecyclePermit),
		testLogger(),
	)
	r := httptest.NewRequest(http.MethodPost, "/api/v0/account_feature_gates/999999999999", bytes.NewBufferString(`{"metadata":{"name":"features"}}`)).WithContext(testContext("999999999999"))
	r = mux.SetURLVars(r, map[string]string{"accountID": "999999999999"})
	w := httptest.NewRecorder()
	h.Create(w, r)
	if w.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d: %s", w.Code, http.StatusForbidden, w.Body.String())
	}
}
