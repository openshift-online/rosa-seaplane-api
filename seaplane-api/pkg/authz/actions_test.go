package authz

import "testing"

func TestAccountFeatureGateActions(t *testing.T) {
	actions := []Action{ManageAccountFeatureGate}
	for _, action := range actions {
		if actionResourceKind(action) != AccountFeatureGate {
			t.Errorf("actionResourceKind(%q) = %q, want %q", action, actionResourceKind(action), AccountFeatureGate)
		}
	}
	if collectionName(AccountFeatureGate) != "account_feature_gates" {
		t.Errorf("collectionName(AccountFeatureGate) = %q", collectionName(AccountFeatureGate))
	}
}

func TestRoleDiscoveryAuthzIdentifiers(t *testing.T) {
	if DescribeRoleDiscovery != Action("DescribeRoleDiscovery") {
		t.Fatalf("DescribeRoleDiscovery wire identifier = %q", DescribeRoleDiscovery)
	}
	if actionResourceKind(DescribeRoleDiscovery) != RoleDiscovery {
		t.Fatalf("actionResourceKind(DescribeRoleDiscovery) = %q", actionResourceKind(DescribeRoleDiscovery))
	}
	if collectionName(RoleDiscovery) != "role_discovery" {
		t.Fatalf("collectionName(RoleDiscovery) = %q", collectionName(RoleDiscovery))
	}
}
