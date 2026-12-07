package preflight

import (
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CheckPolicy determines whether a check must pass before Cluster resources
// can be rendered. Non-blocking checks remain visible in status but do not
// hold provisioning.
type CheckPolicy struct {
	Name     string `json:"name"`
	Blocking bool   `json:"blocking"`
}

// Policy is the configured gating behavior for a PreflightResource.
type Policy struct {
	Checks []CheckPolicy `json:"checks"`
}

// DefaultPolicy requires both installer-role checks to pass before Cluster
// provisioning proceeds.
func DefaultPolicy() Policy {
	return Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, Blocking: true},
		{Name: CheckAssumeInstallerRole, Blocking: true},
	}}
}

func (p Policy) effective() Policy {
	if len(p.Checks) == 0 {
		return DefaultPolicy()
	}
	return p
}

// Validate ensures policy entries have unique, non-empty check names.
func (p Policy) Validate() error {
	seen := make(map[string]struct{}, len(p.Checks))
	for _, check := range p.Checks {
		if check.Name == "" {
			return fmt.Errorf("preflight policy check name is required")
		}
		if _, exists := seen[check.Name]; exists {
			return fmt.Errorf("duplicate preflight policy for check %q", check.Name)
		}
		seen[check.Name] = struct{}{}
	}
	return nil
}

// Apply fills in missing configured checks and makes unconfigured runner
// results indeterminate. This fails closed if a new check is added without an
// explicit policy decision.
func (p Policy) Apply(checks []CheckStatus) []CheckStatus {
	p = p.effective()
	byName := make(map[string]CheckStatus, len(checks))
	for _, check := range checks {
		byName[check.Name] = check
	}

	result := make([]CheckStatus, 0, len(p.Checks)+len(checks))
	for _, policy := range p.Checks {
		check, ok := byName[policy.Name]
		if !ok {
			check = CheckStatus{
				Name: policy.Name, Status: metav1.ConditionUnknown,
				Reason: "CheckNotRun", Message: "The configured preflight check did not run",
				LastCheckTime: metav1.NewTime(time.Now().UTC()),
			}
		}
		result = append(result, check)
		delete(byName, policy.Name)
	}

	for _, check := range checks {
		if _, configured := byName[check.Name]; !configured {
			continue
		}
		check.Status = metav1.ConditionUnknown
		check.Reason = "MissingCheckPolicy"
		check.Message = "No blocking policy is configured for this preflight check"
		if check.LastCheckTime.IsZero() {
			check.LastCheckTime = metav1.NewTime(time.Now().UTC())
		}
		result = append(result, check)
		delete(byName, check.Name)
	}
	return result
}

// PendingChecks returns Unknown status entries for every configured check.
func (p Policy) PendingChecks() []CheckStatus {
	p = p.effective()
	now := metav1.NewTime(time.Now().UTC())
	checks := make([]CheckStatus, 0, len(p.Checks))
	for _, policy := range p.Checks {
		checks = append(checks, CheckStatus{
			Name: policy.Name, Status: metav1.ConditionUnknown,
			Reason: "PreflightRunning", Message: "The preflight check is running",
			LastCheckTime: now,
		})
	}
	return checks
}

func (p Policy) HasBlockingChecks() bool {
	for _, policy := range p.effective().Checks {
		if policy.Blocking {
			return true
		}
	}
	return false
}

// BlockingChecksPassed reports whether every blocking check configured in the
// spec has a corresponding successful result. Results without a policy are
// never treated as successful.
func (p Policy) BlockingChecksPassed(checks []CheckStatus) bool {
	p = p.effective()
	policyByName := make(map[string]CheckPolicy, len(p.Checks))
	for _, policy := range p.Checks {
		policyByName[policy.Name] = policy
	}

	statusByName := make(map[string]metav1.ConditionStatus, len(checks))
	for _, check := range checks {
		policy, configured := policyByName[check.Name]
		if !configured {
			return false
		}
		statusByName[check.Name] = check.Status
		if policy.Blocking && check.Status != metav1.ConditionTrue {
			return false
		}
	}

	for _, policy := range p.Checks {
		if !policy.Blocking {
			continue
		}
		status, exists := statusByName[policy.Name]
		if !exists || status != metav1.ConditionTrue {
			return false
		}
	}
	return true
}
