package preflight

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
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

func TestPreflightTypesRegisterWithScheme(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("AddToScheme(): %v", err)
	}
	for _, kind := range []string{"PreflightResource", "PreflightResourceList"} {
		gvk := SchemeGroupVersion.WithKind(kind)
		if _, err := scheme.New(gvk); err != nil {
			t.Errorf("scheme.New(%s): %v", gvk, err)
		}
	}
	firstRunID := CurrentRunID()
	secondRunID := CurrentRunID()
	if firstRunID == "" || firstRunID != secondRunID {
		t.Fatal("CurrentRunID() should be a stable non-empty process identifier")
	}
}

func TestPreflightResourceDeepCopy(t *testing.T) {
	checkedAt := metav1.NewTime(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC))
	lastRun := checkedAt
	original := &PreflightResource{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster-a",
			Labels: map[string]string{
				"owner": "test",
			},
		},
		Spec: PreflightResourceSpec{
			Policy: Policy{Checks: []CheckPolicy{{
				Name: CheckAssumeInstallerRole, GateMode: GateModeBlock,
			}}},
		},
		Status: PreflightResourceStatus{
			Checks: []CheckStatus{{
				Name: CheckAssumeInstallerRole, LastCheckTime: checkedAt,
			}},
			LastRunTime: &lastRun,
		},
	}

	copy := original.DeepCopy()
	if !reflect.DeepEqual(copy, original) {
		t.Fatalf("DeepCopy() = %+v, want %+v", copy, original)
	}
	copy.Labels["owner"] = "changed"
	copy.Spec.Policy.Checks[0].GateMode = GateModeObserve
	copy.Status.Checks[0].Name = "changed"
	copy.Status.Checks[0].LastCheckTime.Time = checkedAt.Add(time.Minute)
	copy.Status.LastRunTime.Time = checkedAt.Add(2 * time.Minute)
	if original.Labels["owner"] != "test" ||
		original.Spec.Policy.Checks[0].GateMode != GateModeBlock ||
		original.Status.Checks[0].Name != CheckAssumeInstallerRole ||
		!original.Status.Checks[0].LastCheckTime.Equal(&checkedAt) ||
		!original.Status.LastRunTime.Equal(&checkedAt) {
		t.Fatal("DeepCopy() shares mutable metadata, policy, or status with the original")
	}

	object := original.DeepCopyObject()
	if _, ok := object.(*PreflightResource); !ok {
		t.Fatalf("DeepCopyObject() type = %T, want *PreflightResource", object)
	}

	emptyCopy := (&PreflightResource{}).DeepCopy()
	if emptyCopy.Spec.Policy.Checks != nil || emptyCopy.Status.Checks != nil || emptyCopy.Status.LastRunTime != nil {
		t.Fatalf("DeepCopy() of empty resource populated optional fields: %+v", emptyCopy)
	}
}

func TestPreflightResourceListDeepCopy(t *testing.T) {
	original := &PreflightResourceList{
		ListMeta: metav1.ListMeta{Continue: "next-page"},
		Items: []PreflightResource{{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"owner": "test"}},
			Spec: PreflightResourceSpec{
				Target: TargetReference{UID: types.UID("cluster-uid")},
				Policy: Policy{Checks: []CheckPolicy{{Name: CheckInstallerRoleAssociation}}},
			},
		}},
	}
	copy := original.DeepCopy()
	if !reflect.DeepEqual(copy, original) {
		t.Fatalf("DeepCopy() = %+v, want %+v", copy, original)
	}
	copy.Items[0].Labels["owner"] = "changed"
	copy.Items[0].Spec.Policy.Checks[0].Name = "changed"
	if original.Items[0].Labels["owner"] != "test" ||
		original.Items[0].Spec.Policy.Checks[0].Name != CheckInstallerRoleAssociation {
		t.Fatal("list DeepCopy() shares mutable item fields with the original")
	}

	object := original.DeepCopyObject()
	if _, ok := object.(*PreflightResourceList); !ok {
		t.Fatalf("DeepCopyObject() type = %T, want *PreflightResourceList", object)
	}

	emptyCopy := (&PreflightResourceList{}).DeepCopy()
	if emptyCopy.Items != nil {
		t.Fatalf("DeepCopy() of empty list populated items: %+v", emptyCopy.Items)
	}
}

func TestPreflightDeepCopyNilReceivers(t *testing.T) {
	var resource *PreflightResource
	if resource.DeepCopy() != nil {
		t.Fatal("nil PreflightResource copy should be nil")
	}
	if object := resource.DeepCopyObject(); object != nil {
		if copy, ok := object.(*PreflightResource); !ok || copy != nil {
			t.Fatalf("nil PreflightResource DeepCopyObject() = %#v, want nil", object)
		}
	}
	var list *PreflightResourceList
	if list.DeepCopy() != nil {
		t.Fatal("nil PreflightResourceList copy should be nil")
	}
	if object := list.DeepCopyObject(); object != nil {
		if copy, ok := object.(*PreflightResourceList); !ok || copy != nil {
			t.Fatalf("nil PreflightResourceList DeepCopyObject() = %#v, want nil", object)
		}
	}
}
