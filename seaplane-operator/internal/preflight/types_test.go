package preflight

import (
	"encoding/json"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestPreflightResourceStatusKeepsExecutionStateInternal(t *testing.T) {
	checkedAt := metav1.Now()
	status := PreflightResourceStatus{
		Phase: PhaseFailed,
		Checks: []CheckStatus{{
			Name:          CheckAssumeInstallerRole,
			Status:        "False",
			Reason:        "AssumeRoleDenied",
			LastCheckTime: checkedAt,
		}},
		LastRunTime:      &checkedAt,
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
	if string(record["phase"]) != `"Failed"` || len(record["checks"]) == 0 {
		t.Fatalf("internal execution fields missing from status JSON: %s", data)
	}
	if _, ok := record["lastRunTime"]; !ok {
		t.Fatalf("internal LastRunTime missing from status JSON: %s", data)
	}
	var checks []map[string]json.RawMessage
	if err := json.Unmarshal(record["checks"], &checks); err != nil {
		t.Fatal(err)
	}
	if _, ok := checks[0]["lastCheckTime"]; !ok {
		t.Fatalf("internal LastCheckTime missing from check status JSON: %s", data)
	}
	if string(record["inputFingerprint"]) != `"internal-only-fingerprint"` {
		t.Fatalf("internal status field missing from JSON: %s", data)
	}
}
