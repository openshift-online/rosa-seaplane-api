package validation

import (
	"strings"

	"github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

// ValidateClusterPlatformCreate checks the AWS inputs required by HyperShift
// before the API reserves resources for a new cluster.
func ValidateClusterPlatformCreate(platform public.PlatformSpec) ValidationErrors {
	const path = "spec.hostedCluster.platform"
	if platform.Type != hypershiftv1beta1.AWSPlatform {
		return ValidationErrors{&ValidationError{Field: path + ".type", Reason: "must be AWS"}}
	}
	aws := platform.AWS
	if aws == nil {
		return ValidationErrors{&ValidationError{Field: path + ".aws", Reason: "AWS configuration is required to provision a cluster"}}
	}

	var errs ValidationErrors
	if strings.TrimSpace(aws.Region) == "" {
		errs = append(errs, &ValidationError{Field: path + ".aws.region", Reason: "AWS region is required"})
	}
	roles := aws.RolesRef
	if roles == (hypershiftv1beta1.AWSRolesRef{}) {
		return append(errs, &ValidationError{Field: path + ".aws.rolesRef", Reason: "AWS IAM role references are required"})
	}
	for _, role := range []struct{ field, arn string }{
		{"controlPlaneOperatorARN", roles.ControlPlaneOperatorARN},
		{"imageRegistryARN", roles.ImageRegistryARN},
		{"ingressARN", roles.IngressARN},
		{"kubeCloudControllerARN", roles.KubeCloudControllerARN},
		{"networkARN", roles.NetworkARN},
		{"nodePoolManagementARN", roles.NodePoolManagementARN},
		{"storageARN", roles.StorageARN},
	} {
		if strings.TrimSpace(role.arn) == "" {
			errs = append(errs, &ValidationError{Field: path + ".aws.rolesRef." + role.field, Reason: "IAM role ARN is required"})
		}
	}
	return errs
}
