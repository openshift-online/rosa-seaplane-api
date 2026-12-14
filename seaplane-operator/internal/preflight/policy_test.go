package preflight

import (
	"encoding/json"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultPolicyObservesBothInstallerRoleChecks(t *testing.T) {
	policy := DefaultPolicy()
	if policy.HasBlockingChecks() {
		t.Fatal("default installer-role checks must be informative only")
	}
	checks := policy.PendingChecks()
	if !policy.BlockingChecksPassed(checks) {
		t.Fatal("pending Observe checks must not hold provisioning")
	}

	checks[0].Status = metav1.ConditionFalse
	if !policy.BlockingChecksPassed(checks) {
		t.Fatal("failed Observe checks must not hold provisioning")
	}
}

func TestPolicyReportsBlockingChecks(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, GateMode: GateModeBlock},
		{Name: CheckAssumeInstallerRole, GateMode: GateModeObserve},
	}}
	if !policy.HasBlockingChecks() {
		t.Fatal("Block policy should report a blocking check")
	}
}

func TestPolicyAllowsFailedNonBlockingChecks(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, GateMode: GateModeBlock},
		{Name: CheckAssumeInstallerRole, GateMode: GateModeObserve},
	}}
	checks := []CheckStatus{
		{Name: CheckInstallerRoleAssociation, Status: metav1.ConditionTrue},
		{Name: CheckAssumeInstallerRole, Status: metav1.ConditionFalse},
	}
	if !policy.BlockingChecksPassed(checks) {
		t.Fatal("failed non-blocking checks must not hold provisioning")
	}
}

func TestPolicyFailsClosedForMissingOrUnconfiguredChecks(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, GateMode: GateModeBlock},
		{Name: CheckAssumeInstallerRole, GateMode: GateModeBlock},
	}}
	if policy.BlockingChecksPassed(nil) {
		t.Fatal("missing blocking checks must hold provisioning")
	}

	now := metav1.NewTime(time.Now().UTC())
	checks := []CheckStatus{
		{Name: CheckInstallerRoleAssociation, Status: metav1.ConditionTrue, LastCheckTime: now},
		{Name: "UnexpectedCheck", Status: metav1.ConditionTrue, LastCheckTime: now},
	}
	if policy.BlockingChecksPassed(checks) {
		t.Fatal("checks without a configured policy must not be treated as passed")
	}

	applied := policy.Apply([]CheckStatus{
		{Name: CheckInstallerRoleAssociation, Status: metav1.ConditionTrue, LastCheckTime: now},
		{Name: "UnexpectedCheck", Status: metav1.ConditionTrue, LastCheckTime: now},
	})
	if len(applied) != 3 || applied[1].Name != CheckAssumeInstallerRole ||
		applied[1].Status != metav1.ConditionUnknown || applied[2].Reason != "MissingCheckPolicy" {
		t.Fatalf("policy should add missing checks and reject unconfigured ones: %+v", applied)
	}
}

func TestPolicyValidateRejectsDuplicateCheckNames(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, GateMode: GateModeBlock},
		{Name: CheckInstallerRoleAssociation, GateMode: GateModeObserve},
	}}
	if err := policy.Validate(); err == nil {
		t.Fatal("expected duplicate check policy to be rejected")
	}
}

func TestPolicyDefaultsMissingGateModeToObserve(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{{Name: CheckInstallerRoleAssociation}}}
	if err := policy.Validate(); err != nil {
		t.Fatalf("Validate(): %v", err)
	}
	if policy.HasBlockingChecks() {
		t.Fatal("missing gate mode must default to Observe")
	}
}

func TestPolicyReadsLegacyBlockingFieldAsObserve(t *testing.T) {
	var policy Policy
	if err := json.Unmarshal([]byte(`{"checks":[{"name":"InstallerRoleAssociation","blocking":true}]}`), &policy); err != nil {
		t.Fatal(err)
	}
	if err := policy.Validate(); err != nil {
		t.Fatalf("legacy policy should remain readable: %v", err)
	}
	if policy.HasBlockingChecks() {
		t.Fatal("legacy boolean policy should default to Observe during migration")
	}
}

func TestPolicyValidateRejectsUnknownGateMode(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{{
		Name: CheckInstallerRoleAssociation, GateMode: "ReportOnlyMaybe",
	}}}
	if err := policy.Validate(); err == nil {
		t.Fatal("expected unknown gate mode to be rejected")
	}
}
