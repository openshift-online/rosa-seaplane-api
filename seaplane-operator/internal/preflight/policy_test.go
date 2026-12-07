package preflight

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestDefaultPolicyBlocksOnBothInstallerRoleChecks(t *testing.T) {
	policy := DefaultPolicy()
	checks := policy.PendingChecks()
	if policy.BlockingChecksPassed(checks) {
		t.Fatal("pending blocking checks must hold provisioning")
	}

	checks[0].Status = metav1.ConditionTrue
	if policy.BlockingChecksPassed(checks) {
		t.Fatal("provisioning must wait for every blocking check")
	}
	checks[1].Status = metav1.ConditionTrue
	if !policy.BlockingChecksPassed(checks) {
		t.Fatal("provisioning should proceed after both blocking checks pass")
	}
}

func TestPolicyAllowsFailedNonBlockingChecks(t *testing.T) {
	policy := Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, Blocking: true},
		{Name: CheckAssumeInstallerRole, Blocking: false},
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
	policy := DefaultPolicy()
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
		{Name: CheckInstallerRoleAssociation, Blocking: true},
		{Name: CheckInstallerRoleAssociation, Blocking: false},
	}}
	if err := policy.Validate(); err == nil {
		t.Fatal("expected duplicate check policy to be rejected")
	}
}
