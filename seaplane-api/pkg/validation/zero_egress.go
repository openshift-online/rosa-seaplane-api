package validation

import (
	"fmt"
	"strconv"
	"strings"
)

// ZeroEgressPropertyKey is the well-known spec.properties key that marks a
// cluster as running in a zero-egress VPC. It mirrors v1's
// `rosa create cluster --properties zero_egress:true`. The key is create-only:
// the platform rejects any effective change to it after creation because
// toggling it would strand the cluster's image pulls.
const ZeroEgressPropertyKey = "zero_egress"

// IsZeroEgressCluster reports whether the cluster is marked as zero-egress.
// An absent or unparsable value reads as false (the operator applies the same
// rule); admission validation rejects unparsable values on writes.
func IsZeroEgressCluster(properties map[string]string) bool {
	raw, present := properties[ZeroEgressPropertyKey]
	if !present {
		return false
	}
	value, err := strconv.ParseBool(strings.TrimSpace(raw))
	return err == nil && value
}

// CanonicalZeroEgressProperty normalizes a parseable zero_egress value to
// "true"/"false". It returns ok=false for values that do not parse.
func CanonicalZeroEgressProperty(value string) (string, bool) {
	parsed, err := strconv.ParseBool(strings.TrimSpace(value))
	if err != nil {
		return "", false
	}
	return strconv.FormatBool(parsed), true
}

// ValidateZeroEgressPropertyCreate validates the zero_egress property on
// cluster create: the value must parse as a boolean, and a true value requires
// platform-configured image mirrors in this region (fail closed).
func ValidateZeroEgressPropertyCreate(properties map[string]string, field string, platformMirrorsConfigured bool) ValidationErrors {
	raw, present := properties[ZeroEgressPropertyKey]
	if !present {
		return nil
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return ValidationErrors{&ValidationError{
			Field:  field,
			Reason: fmt.Sprintf("must be a boolean (\"true\" or \"false\"), got %q", raw),
		}}
	}
	if parsed && !platformMirrorsConfigured {
		return ValidationErrors{&ValidationError{
			Field:  field,
			Reason: "zero-egress clusters require platform-configured image mirrors in this region (ECR mirror or SERVICE_IMAGE_CONTENT_SOURCES)",
		}}
	}
	return nil
}

// ValidateZeroEgressPropertyUpdate validates the zero_egress property on
// cluster update. The stored value is compared semantically with the incoming
// (already-merged) value: absent reads as false, so adding the key to a
// non-zero-egress cluster or flipping it is rejected. All other properties
// remain mutable.
func ValidateZeroEgressPropertyUpdate(before, after map[string]string, field string) ValidationErrors {
	if raw, present := after[ZeroEgressPropertyKey]; present {
		if _, err := strconv.ParseBool(strings.TrimSpace(raw)); err != nil {
			return ValidationErrors{&ValidationError{
				Field:  field,
				Reason: fmt.Sprintf("must be a boolean (\"true\" or \"false\"), got %q", raw),
			}}
		}
	}
	if IsZeroEgressCluster(before) != IsZeroEgressCluster(after) {
		return ValidationErrors{&ValidationError{
			Field:  field,
			Reason: "zero_egress is immutable after cluster creation",
		}}
	}
	return nil
}
