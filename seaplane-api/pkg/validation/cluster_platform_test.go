package validation

import (
	"slices"
	"testing"

	"github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

func TestValidateClusterPlatformCreate(t *testing.T) {
	const path = "spec.hostedCluster.platform."
	const arn = "arn:aws:iam::123456789012:role/"
	roles := hypershiftv1beta1.AWSRolesRef{
		ControlPlaneOperatorARN: arn + "control-plane-operator",
		ImageRegistryARN:        arn + "image-registry",
		IngressARN:              arn + "ingress",
		KubeCloudControllerARN:  arn + "kube-cloud-controller",
		NetworkARN:              arn + "network",
		NodePoolManagementARN:   arn + "node-pool-management",
		StorageARN:              arn + "storage",
	}
	aws := func(region string, refs hypershiftv1beta1.AWSRolesRef) public.PlatformSpec {
		return public.PlatformSpec{
			Type: hypershiftv1beta1.AWSPlatform,
			AWS:  &public.AWSPlatformSpec{Region: region, RolesRef: refs},
		}
	}

	for _, tc := range []struct {
		name     string
		platform public.PlatformSpec
		want     []string
	}{
		{"valid AWS platform", aws("us-east-1", roles), nil},
		{"missing type", public.PlatformSpec{}, []string{path + "type"}},
		{"unsupported type", public.PlatformSpec{Type: "Azure"}, []string{path + "type"}},
		{"missing AWS configuration", public.PlatformSpec{Type: "AWS"}, []string{path + "aws"}},
		{"blank region", aws("  ", roles), []string{path + "aws.region"}},
		{"missing roles", aws("us-east-1", hypershiftv1beta1.AWSRolesRef{}), []string{path + "aws.rolesRef"}},
		{"empty AWS configuration", aws("", hypershiftv1beta1.AWSRolesRef{}), []string{path + "aws.region", path + "aws.rolesRef"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateClusterPlatformCreate(tc.platform)
			var fields []string
			for _, err := range errs {
				fields = append(fields, err.Field)
			}
			if !slices.Equal(fields, tc.want) {
				t.Fatalf("want errors on %v, got %v", tc.want, errs)
			}
		})
	}

	for _, tc := range []struct {
		field string
		clear func(*hypershiftv1beta1.AWSRolesRef)
	}{
		{"controlPlaneOperatorARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.ControlPlaneOperatorARN = "" }},
		{"imageRegistryARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.ImageRegistryARN = "" }},
		{"ingressARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.IngressARN = "" }},
		{"kubeCloudControllerARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.KubeCloudControllerARN = "" }},
		{"networkARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.NetworkARN = "" }},
		{"nodePoolManagementARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.NodePoolManagementARN = "" }},
		{"storageARN", func(r *hypershiftv1beta1.AWSRolesRef) { r.StorageARN = "  " }},
	} {
		t.Run(tc.field, func(t *testing.T) {
			partial := roles
			tc.clear(&partial)
			errs := ValidateClusterPlatformCreate(aws("us-east-1", partial))
			want := path + "aws.rolesRef." + tc.field
			if len(errs) != 1 || errs[0].Field != want {
				t.Fatalf("want one error on %s, got %v", want, errs)
			}
		})
	}
}
