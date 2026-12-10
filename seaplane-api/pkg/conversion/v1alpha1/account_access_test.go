package v1alpha1

import (
	"reflect"
	"testing"

	internal "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	public "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/conversion"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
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

func TestSeaplaneConfigProjectionAndUnprojection(t *testing.T) {
	crd := &internal.SeaplaneConfig{
		TypeMeta:   metav1.TypeMeta{APIVersion: internal.SchemeGroupVersion.String(), Kind: "SeaplaneConfig"},
		ObjectMeta: metav1.ObjectMeta{Name: internal.InstallerRoleConfigName, Namespace: "account-123456789012"},
		Spec: internal.SeaplaneConfigSpec{InstallerRole: internal.InstallerRoleConfiguration{
			AccountID: "123456789012", EnvironmentID: "ephemeral-test", ExternalID: "123456789012",
			JumpRoleARN:               "arn:aws:iam::123456789012:role/installer-jump",
			InstallerManagedPolicyARN: "arn:aws:iam::aws:policy/service-role/ROSAInstallerPolicy",
			TrustPolicy:               runtime.RawExtension{Raw: []byte(`{"Version":"2012-10-17"}`)},
			RequiredTags:              map[string]string{"seaplane-access": "true"},
			ConfigurationRevision:     "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		}},
	}
	projected := ProjectSeaplaneConfig(crd)
	if projected == nil || projected.Name != crd.Name ||
		projected.Spec.InstallerRole.AccountID != crd.Spec.InstallerRole.AccountID ||
		projected.Spec.InstallerRole.EnvironmentID != crd.Spec.InstallerRole.EnvironmentID ||
		!reflect.DeepEqual(projected.Spec.InstallerRole.TrustPolicy.Raw, crd.Spec.InstallerRole.TrustPolicy.Raw) ||
		!reflect.DeepEqual(projected.Spec.InstallerRole.RequiredTags, crd.Spec.InstallerRole.RequiredTags) {
		t.Fatalf("unexpected SeaplaneConfig projection: %+v", projected)
	}

	restSpec := public.SeaplaneConfigSpec{
		InstallerRole: public.InstallerRoleConfiguration{
			AccountID: "999999999999", EnvironmentID: "customer-value",
		},
	}
	enrichment := &conversion.ServiceSetFields{InstallerRole: internal.InstallerRoleConfiguration{
		AccountID: "123456789012", EnvironmentID: "ephemeral-test",
		ConfigurationRevision: crd.Spec.InstallerRole.ConfigurationRevision,
	}}
	unprojected := UnprojectSeaplaneConfig(&restSpec, enrichment)
	if unprojected == nil ||
		unprojected.InstallerRole.AccountID != enrichment.InstallerRole.AccountID ||
		unprojected.InstallerRole.EnvironmentID != enrichment.InstallerRole.EnvironmentID ||
		unprojected.InstallerRole.ConfigurationRevision != enrichment.InstallerRole.ConfigurationRevision {
		t.Fatalf("service-set installer-role fields were not applied: %+v", unprojected)
	}

	withoutEnrichment := UnprojectSeaplaneConfig(&restSpec, nil)
	if withoutEnrichment == nil || withoutEnrichment.InstallerRole.AccountID != restSpec.InstallerRole.AccountID {
		t.Fatalf("unproject without service-set fields = %+v", withoutEnrichment)
	}
}

func TestSeaplaneConfigConversionsHandleNil(t *testing.T) {
	if ProjectSeaplaneConfig(nil) != nil ||
		UnprojectSeaplaneConfig(nil, nil) != nil ||
		UnprojectSeaplaneConfig(nil, &conversion.ServiceSetFields{}) != nil {
		t.Fatal("nil SeaplaneConfig conversion should return nil")
	}
}
