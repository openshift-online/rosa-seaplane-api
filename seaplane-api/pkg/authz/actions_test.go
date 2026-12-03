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
