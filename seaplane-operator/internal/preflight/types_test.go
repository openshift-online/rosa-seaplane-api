package preflight

import (
	"encoding/json"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

func TestPreflightResourceStatusEmbedsSharedPreflightStatus(t *testing.T) {
	status := PreflightResourceStatus{
		PreflightStatus: seaplanev1alpha1.PreflightStatus{
			Phase: seaplanev1alpha1.PreflightPhaseFailed,
			Checks: []CheckStatus{{
				Name:   CheckAssumeInstallerRole,
				Status: "False",
				Reason: "AssumeRoleDenied",
			}},
		},
		InputFingerprint: "internal-only-fingerprint",
	}
	data, err := json.Marshal(status)
	if err != nil {
		t.Fatal(err)
	}

	var record map[string]json.RawMessage
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatal(err)
	}
	if _, ok := record["PreflightStatus"]; ok {
		t.Fatalf("shared status was nested instead of flattened: %s", data)
	}
	if string(record["phase"]) != `"Failed"` || len(record["checks"]) == 0 {
		t.Fatalf("shared preflight fields missing from internal status JSON: %s", data)
	}
	if string(record["inputFingerprint"]) != `"internal-only-fingerprint"` {
		t.Fatalf("internal status field missing from JSON: %s", data)
	}
}
