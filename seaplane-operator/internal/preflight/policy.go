package preflight

import (
	"fmt"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GateMode determines whether a check blocks initial Cluster admission.
type GateMode string

const (
	GateModeObserve GateMode = "Observe"
	GateModeBlock   GateMode = "Block"
)

// CheckPolicy determines how a check participates in Cluster admission.
type CheckPolicy struct {
	Name string `json:"name"`
	// GateMode is Observe to report the result without gating, or Block to
	// require a passing result for initial admission.
	// +kubebuilder:validation:Enum=Observe;Block
	GateMode GateMode `json:"gateMode"`
}

// Policy is the configured gating behavior for a PreflightResource.
type Policy struct {
	Checks []CheckPolicy `json:"checks"`
}

// DefaultPolicy is the current code-defined preflight check set. Its checks
// default to Observe and publish results without gating Cluster admission.
//
// TODO: Externalize the check catalog and per-check GateMode settings to
// operator configuration so future checks can independently choose Observe or
// Block.
func DefaultPolicy() Policy {
	return Policy{Checks: []CheckPolicy{
		{Name: CheckInstallerRoleAssociation, GateMode: GateModeObserve},
		{Name: CheckAssumeInstallerRole, GateMode: GateModeObserve},
	}}
}

func (p Policy) effective() Policy {
	if len(p.Checks) == 0 {
		return DefaultPolicy()
	}
	result := p
	result.Checks = append([]CheckPolicy(nil), p.Checks...)
	for i := range result.Checks {
		if result.Checks[i].GateMode == "" {
			// A missing mode in a previously persisted POC policy is Observe.
			result.Checks[i].GateMode = GateModeObserve
		}
	}
	return result
}

// Validate ensures policy entries have unique, non-empty check names.
func (p Policy) Validate() error {
	seen := make(map[string]struct{}, len(p.Checks))
	for _, check := range p.Checks {
		if check.Name == "" {
			return fmt.Errorf("preflight policy check name is required")
		}
		if check.GateMode != "" && check.GateMode != GateModeObserve && check.GateMode != GateModeBlock {
			return fmt.Errorf("unsupported preflight gate mode %q for check %q", check.GateMode, check.Name)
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
		check.Message = "No gate mode is configured for this preflight check"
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
		if policy.GateMode == GateModeBlock {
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
		if policy.GateMode == GateModeBlock && check.Status != metav1.ConditionTrue {
			return false
		}
	}

	for _, policy := range p.Checks {
		if policy.GateMode != GateModeBlock {
			continue
		}
		status, exists := statusByName[policy.Name]
		if !exists || status != metav1.ConditionTrue {
			return false
		}
	}
	return true
}
