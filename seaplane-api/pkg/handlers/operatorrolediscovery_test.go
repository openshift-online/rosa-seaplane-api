package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/internal/authztest"
)

const testOperatorRoleDiscoveryPermit = `permit(principal, action == Seaplane::Action::"DescribeOperatorRoleDiscovery", resource);`

func TestOperatorRoleDiscovery_Get(t *testing.T) {
	h := NewOperatorRoleDiscoveryHandler(clusterAuthorizer(t, testOperatorRoleDiscoveryPermit), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping/operator-roles", nil).WithContext(testContext("123456789012"))
	req = mux.SetURLVars(req, map[string]string{"name": "operator-roles"})
	w := httptest.NewRecorder()
	h.Get(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("Get status = %d: %s", w.Code, w.Body.String())
	}
	var got public.OperatorRoleDiscovery
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Name != operatorRoleDiscoveryName || got.Spec.Version != operatorRoleDiscoveryVersion || len(got.Spec.Roles) == 0 {
		t.Fatalf("unexpected response: %#v", got)
	}
}

func TestOperatorRoleDiscovery_GetRejectsWrongName(t *testing.T) {
	h := NewOperatorRoleDiscoveryHandler(clusterAuthorizer(t, testOperatorRoleDiscoveryPermit), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping/wrong", nil).WithContext(testContext("123456789012"))
	req = mux.SetURLVars(req, map[string]string{"name": "wrong"})
	w := httptest.NewRecorder()
	h.Get(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("wrong name status = %d: %s", w.Code, w.Body.String())
	}
}

func TestOperatorRoleDiscovery_List(t *testing.T) {
	h := NewOperatorRoleDiscoveryHandler(clusterAuthorizer(t, testOperatorRoleDiscoveryPermit), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping", nil).WithContext(testContext("123456789012"))
	w := httptest.NewRecorder()
	h.List(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("List status = %d: %s", w.Code, w.Body.String())
	}
	var got public.OperatorRoleDiscoveryList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].Name != operatorRoleDiscoveryName {
		t.Fatalf("unexpected list: %#v", got)
	}
}

func TestOperatorRoleDiscovery_ListOffset(t *testing.T) {
	h := NewOperatorRoleDiscoveryHandler(clusterAuthorizer(t, testOperatorRoleDiscoveryPermit), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping?continue=1", nil).WithContext(testContext("123456789012"))
	w := httptest.NewRecorder()
	h.List(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("List offset status = %d: %s", w.Code, w.Body.String())
	}
	var got public.OperatorRoleDiscoveryList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Items) != 0 {
		t.Fatalf("expected empty items for offset, got %d", len(got.Items))
	}
}

func TestOperatorRoleDiscovery_ListOffsetQueryParam(t *testing.T) {
	h := NewOperatorRoleDiscoveryHandler(clusterAuthorizer(t, testOperatorRoleDiscoveryPermit), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping?offset=1", nil).WithContext(testContext("123456789012"))
	w := httptest.NewRecorder()
	h.List(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("List offset status = %d: %s", w.Code, w.Body.String())
	}
	var got public.OperatorRoleDiscoveryList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Items) != 0 {
		t.Fatalf("expected empty items for offset query param, got %d", len(got.Items))
	}
}

func TestOperatorRoleDiscovery_Unauthorized(t *testing.T) {
	h := NewOperatorRoleDiscoveryHandler(authztest.Management(t, "123456789012", "us-east-1"), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping/operator-roles", nil).WithContext(testContext("123456789012"))
	req = mux.SetURLVars(req, map[string]string{"name": "operator-roles"})
	w := httptest.NewRecorder()
	h.Get(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized, got %d: %s", w.Code, w.Body.String())
	}
}
