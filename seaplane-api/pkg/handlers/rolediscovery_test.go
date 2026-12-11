package handlers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gorilla/mux"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/accountaccess"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/internal/authztest"
)

const testRoleDiscoveryPermit = `permit(principal, action == Seaplane::Action::"DescribeRoleDiscovery", resource);`

func TestRoleDiscovery_Get(t *testing.T) {
	cfg := roleDiscoveryTestConfig(t)
	h := NewRoleDiscoveryHandler(clusterAuthorizer(t, testRoleDiscoveryPermit), cfg, testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping/operator-roles", nil).WithContext(testContext("123456789012"))
	req = mux.SetURLVars(req, map[string]string{"name": "operator-roles"})
	w := httptest.NewRecorder()
	h.Get(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("Get status = %d: %s", w.Code, w.Body.String())
	}
	var got public.RoleDiscovery
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Name != roleDiscoveryName || got.Spec.Version != roleDiscoveryVersion || len(got.Spec.Roles) == 0 {
		t.Fatalf("unexpected response: %#v", got)
	}
	installerRole := installerRoleSpec(t, got.Spec.Roles)
	if installerRole.Kind != public.RoleKindInstaller ||
		installerRole.Name != accountaccess.InstallerRoleSuffix ||
		len(installerRole.ManagedPolicyArns) != 1 ||
		installerRole.ManagedPolicyArns[0] != cfg.InstallerManagedPolicyARN ||
		installerRole.InstallerRole == nil ||
		installerRole.InstallerRole.AccountID != "123456789012" ||
		installerRole.InstallerRole.ExternalID != "123456789012" ||
		installerRole.InstallerRole.JumpRoleARN != cfg.JumpRoleARN ||
		installerRole.InstallerRole.ConfigurationRevision != accountaccess.ConfigurationRevision(*cfg) ||
		len(installerRole.InstallerRole.TrustPolicy.Raw) == 0 ||
		installerRole.InstallerRole.RequiredTags["seaplane-access"] != "true" {
		t.Fatalf("installer-role setup was not merged into role discovery: %+v", installerRole)
	}
}

func TestRoleDiscovery_GetRejectsWrongName(t *testing.T) {
	h := NewRoleDiscoveryHandler(clusterAuthorizer(t, testRoleDiscoveryPermit), nil, testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping/wrong", nil).WithContext(testContext("123456789012"))
	req = mux.SetURLVars(req, map[string]string{"name": "wrong"})
	w := httptest.NewRecorder()
	h.Get(w, req)
	if w.Code != http.StatusNotFound {
		t.Fatalf("wrong name status = %d: %s", w.Code, w.Body.String())
	}
}

func TestRoleDiscovery_List(t *testing.T) {
	h := NewRoleDiscoveryHandler(clusterAuthorizer(t, testRoleDiscoveryPermit), roleDiscoveryTestConfig(t), testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping", nil).WithContext(testContext("123456789012"))
	w := httptest.NewRecorder()
	h.List(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("List status = %d: %s", w.Code, w.Body.String())
	}
	var got public.RoleDiscoveryList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Items) != 1 || got.Items[0].Name != roleDiscoveryName ||
		installerRoleSpec(t, got.Items[0].Spec.Roles).InstallerRole == nil {
		t.Fatalf("unexpected list: %#v", got)
	}
}

func TestRoleDiscovery_ListOffset(t *testing.T) {
	h := NewRoleDiscoveryHandler(clusterAuthorizer(t, testRoleDiscoveryPermit), nil, testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping?continue=1", nil).WithContext(testContext("123456789012"))
	w := httptest.NewRecorder()
	h.List(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("List offset status = %d: %s", w.Code, w.Body.String())
	}
	var got public.RoleDiscoveryList
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Items) != 0 {
		t.Fatalf("expected empty items for offset, got %d", len(got.Items))
	}
}

func TestRoleDiscovery_Unauthorized(t *testing.T) {
	h := NewRoleDiscoveryHandler(authztest.Management(t, "123456789012", "us-east-1"), nil, testLogger())
	req := httptest.NewRequest(http.MethodGet, "/api/v0/seaplane_discovery/role_policy_mapping/operator-roles", nil).WithContext(testContext("123456789012"))
	req = mux.SetURLVars(req, map[string]string{"name": "operator-roles"})
	w := httptest.NewRecorder()
	h.Get(w, req)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized, got %d: %s", w.Code, w.Body.String())
	}
}

func roleDiscoveryTestConfig(t *testing.T) *config.InstallerRoleConfig {
	t.Helper()
	cfg, err := config.LoadInstallerRoleConfig("../config/testdata/installer-role.yaml")
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func installerRoleSpec(t *testing.T, roles []public.RoleSpec) public.RoleSpec {
	t.Helper()
	for _, role := range roles {
		if role.Kind == public.RoleKindInstaller {
			return role
		}
	}
	t.Fatal("installer-role entry missing from role discovery")
	return public.RoleSpec{}
}
