package v1alpha1

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	crdv1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/conversion"
)

func TestAccountFeatureGateProjectionAndUnprojection(t *testing.T) {
	cr := &crdv1alpha1.AccountFeatureGate{
		ObjectMeta: metav1.ObjectMeta{Name: "features", UID: types.UID("uid-1")},
		Spec: crdv1alpha1.AccountFeatureGateSpec{
			FeatureSet:   crdv1alpha1.AccountFeatureSetDefault,
			FeatureGates: map[string]bool{"ExampleGate": false},
			AccountID:    "123456789012",
		},
		Status: crdv1alpha1.AccountFeatureGateStatus{ObservedGeneration: 4},
	}
	projected := ProjectAccountFeatureGate(cr)
	if projected == nil || projected.UID != cr.UID || projected.Spec.FeatureSet != public.AccountFeatureSetDefault {
		t.Fatalf("unexpected projection: %#v", projected)
	}
	if value, present := projected.Spec.FeatureGates["ExampleGate"]; !present || value {
		t.Fatalf("projected override = (%v, %v), want (false, true)", value, present)
	}

	unprojected := UnprojectAccountFeatureGate(&projected.Spec, &conversion.ServiceSetFields{AccountID: "123456789012"})
	if unprojected.AccountID != "123456789012" || unprojected.FeatureSet != crdv1alpha1.AccountFeatureSetDefault {
		t.Fatalf("unexpected unprojection: %#v", unprojected)
	}
	if value, present := unprojected.FeatureGates["ExampleGate"]; !present || value {
		t.Fatalf("unprojected override = (%v, %v), want (false, true)", value, present)
	}
}

func TestAccountFeatureGateProjectionNil(t *testing.T) {
	if ProjectAccountFeatureGate(nil) != nil || UnprojectAccountFeatureGate(nil, nil) != nil {
		t.Fatal("nil conversion should return nil")
	}
}
