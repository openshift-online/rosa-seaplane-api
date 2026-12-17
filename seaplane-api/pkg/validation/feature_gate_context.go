package validation

import "github.com/openshift-online/rosa-seaplane-api/featuregate"

// FeatureGateContext contains the request-scoped inputs used by field
// validation. OCPVersion is reserved for version-aware gate evaluation and is
// intentionally empty until that capability is implemented.
type FeatureGateContext struct {
	FeatureSet featuregate.FeatureSet
	OCPVersion string

	// gateOverrides is populated from the account configuration. It remains
	// private so callers cannot bypass registry validation by constructing an
	// arbitrary gate name.
	gateOverrides map[string]bool
}

func NewFeatureGateContext(featureSet featuregate.FeatureSet, overrides map[string]bool) FeatureGateContext {
	if featureSet == "" {
		featureSet = featuregate.Default
	}
	copyOverrides := make(map[string]bool, len(overrides))
	for gate, enabled := range overrides {
		copyOverrides[gate] = enabled
	}
	return FeatureGateContext{FeatureSet: featureSet, gateOverrides: copyOverrides}
}

func DefaultFeatureGateContext() FeatureGateContext {
	return NewFeatureGateContext(featuregate.Default, nil)
}

// IsGateEnabled evaluates a known gate using the account override first and
// the feature-set baseline otherwise. Unknown gates fail closed.
func (c FeatureGateContext) IsGateEnabled(gate string) bool {
	if _, known := featuregate.SeaplaneFeatureGates[gate]; !known {
		return false
	}
	if enabled, overridden := c.gateOverrides[gate]; overridden {
		return enabled
	}
	return featuregate.IsGateEnabled(gate, c.FeatureSet)
}

// IsGateGranted checks the explicit account grant independently of the
// feature-set baseline. Internal release controls require an account grant.
func (c FeatureGateContext) IsGateGranted(gate string) bool {
	_, known := featuregate.SeaplaneFeatureGates[gate]
	return known && c.gateOverrides[gate]
}
