package validator

import (
	"encoding/json"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const (
	accountNamespacePrefix = "account-"
	labelAccountID         = "seaplane.io/account-id"
	labelClusterUID        = "seaplane.io/cluster-uid"
)

// ValidateOwnership checks namespace, account label, stored spec.accountId,
// owner references, and immutable ownership labels independently of schema/CEL.
// DNS and OIDC claim labels remain mutable.
func ValidateOwnership(
	gvk schema.GroupVersionKind,
	namespace string,
	newSpec json.RawMessage,
	newMeta json.RawMessage,
	oldSpec json.RawMessage,
	oldMeta json.RawMessage,
) []FieldViolation {
	var curMeta metav1.ObjectMeta
	if len(newMeta) > 0 {
		_ = json.Unmarshal(newMeta, &curMeta)
	}

	var prevMeta metav1.ObjectMeta
	hasOld := len(oldMeta) > 0
	if hasOld {
		_ = json.Unmarshal(oldMeta, &prevMeta)
	}

	var violations []FieldViolation

	// 1. Account consistency: namespace account-<id>, account label, and spec.accountId must agree.
	nsAccount := ""
	if strings.HasPrefix(namespace, accountNamespacePrefix) {
		nsAccount = strings.TrimPrefix(namespace, accountNamespacePrefix)
	}
	labelAccount := curMeta.Labels[labelAccountID]
	specAccount := extractStringField(newSpec, "accountId")

	if nsAccount != "" && labelAccount != "" && labelAccount != nsAccount {
		violations = append(violations, FieldViolation{
			Field:   "metadata.labels." + labelAccountID,
			Message: "account label must match account namespace",
		})
	}
	if nsAccount != "" && specAccount != "" && specAccount != nsAccount {
		violations = append(violations, FieldViolation{
			Field:   "spec.accountId",
			Message: "spec.accountId must match account namespace",
		})
	}
	if labelAccount != "" && specAccount != "" && labelAccount != specAccount {
		violations = append(violations, FieldViolation{
			Field:   "spec.accountId",
			Message: "spec.accountId must match account label",
		})
	}

	// 2. NodePool and Placement parent ownerReference must agree with Cluster UID label.
	if gvk.Kind == "NodePool" || gvk.Kind == "Placement" {
		clusterUIDLabel := curMeta.Labels[labelClusterUID]
		clusterOwnerUID := findOwnerRefUID(curMeta.OwnerReferences, "Cluster")
		if clusterUIDLabel != "" && clusterOwnerUID != "" && clusterUIDLabel != clusterOwnerUID {
			violations = append(violations, FieldViolation{
				Field:   "metadata.ownerReferences",
				Message: "Cluster ownerReference UID must match seaplane.io/cluster-uid label",
			})
		}
	}

	// 3. Immutable ownership labels, ownerReferences, and spec.accountId on update.
	if hasOld {
		for _, key := range []string{labelAccountID, labelClusterUID} {
			oldVal := prevMeta.Labels[key]
			newVal := curMeta.Labels[key]
			if oldVal != "" && newVal != oldVal {
				violations = append(violations, FieldViolation{
					Field:   "metadata.labels." + key,
					Message: "ownership label is immutable once set",
				})
			}
		}

		for _, oldRef := range prevMeta.OwnerReferences {
			if !hasMatchingOwnerRef(curMeta.OwnerReferences, oldRef) {
				violations = append(violations, FieldViolation{
					Field:   "metadata.ownerReferences",
					Message: "existing ownerReference cannot be removed or reassigned",
				})
				break
			}
		}

		oldAccount := extractStringField(oldSpec, "accountId")
		if oldAccount != "" && specAccount != oldAccount {
			violations = append(violations, FieldViolation{
				Field:   "spec.accountId",
				Message: "spec.accountId is immutable once set",
			})
		}
	}

	return violations
}

func extractStringField(raw json.RawMessage, field string) string {
	if len(raw) == 0 {
		return ""
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return ""
	}
	val, ok := m[field]
	if !ok {
		return ""
	}
	var s string
	if err := json.Unmarshal(val, &s); err != nil {
		return ""
	}
	return s
}

func findOwnerRefUID(refs []metav1.OwnerReference, kind string) string {
	for _, ref := range refs {
		if ref.Kind == kind && ref.UID != "" {
			return string(ref.UID)
		}
	}
	return ""
}

func hasMatchingOwnerRef(refs []metav1.OwnerReference, want metav1.OwnerReference) bool {
	for _, ref := range refs {
		if ref.UID == want.UID && ref.Kind == want.Kind && ref.APIVersion == want.APIVersion {
			return true
		}
	}
	return false
}
