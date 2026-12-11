package v1alpha1

import (
	"reflect"
	"testing"

	internal "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/conversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestAWSAccountAssociationProjectionAndUnprojection(t *testing.T) {
	crd := &internal.AWSAccountAssociation{
		TypeMeta:   metav1.TypeMeta{APIVersion: internal.SchemeGroupVersion.String(), Kind: "AWSAccountAssociation"},
		ObjectMeta: metav1.ObjectMeta{Name: "installer", Namespace: "account-123456789012", UID: types.UID("assignment-id")},
		Spec: internal.AWSAccountAssociationSpec{
			Prefix: "Example", Path: "/custom/", ConfigurationRevision: "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		},
		Status: internal.AWSAccountAssociationStatus{
			AccountID: "123456789012", EnvironmentID: "ephemeral-test",
			InstallerRoleARN: "arn:aws:iam::123456789012:role/custom/Example-HCP-ROSA-Installer-Role",
		},
	}
	projected := ProjectAWSAccountAssociation(crd)
	if projected == nil || projected.UID != crd.UID || projected.Name != crd.Name ||
		projected.Spec != (public.AWSAccountAssociationSpec(crd.Spec)) ||
		projected.Status != (public.AWSAccountAssociationStatus(crd.Status)) {
		t.Fatalf("unexpected AWSAccountAssociation projection: %+v", projected)
	}

	for _, enrichment := range []*conversion.ServiceSetFields{
		nil,
		{AccountID: "123456789012"},
	} {
		unprojected := UnprojectAWSAccountAssociation(&projected.Spec, enrichment)
		if unprojected == nil || !reflect.DeepEqual(*unprojected, crd.Spec) {
			t.Fatalf("UnprojectAWSAccountAssociation() = %+v, want %+v", unprojected, crd.Spec)
		}
	}
}

func TestAWSAccountAssociationConversionsHandleNil(t *testing.T) {
	if ProjectAWSAccountAssociation(nil) != nil ||
		UnprojectAWSAccountAssociation(nil, nil) != nil ||
		UnprojectAWSAccountAssociation(nil, &conversion.ServiceSetFields{}) != nil {
		t.Fatal("nil association conversion should return nil")
	}
}
