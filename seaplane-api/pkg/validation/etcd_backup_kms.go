package validation

import (
	"regexp"

	rest "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
)

// etcdBackupKMSKeyARNPattern matches the CEL rule on the CRD field
// (api/v1alpha1/etcd.go HCPEtcdBackupConfigAWS.KMSKeyARN) so malformed ARNs
// are rejected at the API layer instead of failing late at the management
// cluster's CRD admission.
var etcdBackupKMSKeyARNPattern = regexp.MustCompile(`^arn:(aws|aws-cn|aws-us-gov):kms:[a-z0-9-]+:[0-9]{12}:key/[a-zA-Z0-9-]+$`)

const etcdBackupKMSKeyARNField = "spec.hostedCluster.etcd.managed.backup.aws.kmsKeyARN"

// ValidateEtcdBackupKMSKeyARN rejects a malformed etcd backup KMS key ARN on
// the create path. The field is immutable, so create is the only path where a
// value enters; updates that change it are already rejected by the field
// validator.
func ValidateEtcdBackupKMSKeyARN(spec rest.ClusterSpec) ValidationErrors {
	managed := spec.HostedCluster.Etcd.Managed
	if managed == nil || managed.Backup == nil {
		return nil
	}
	arn := managed.Backup.AWS.KMSKeyARN
	if arn == "" {
		return nil
	}
	if !etcdBackupKMSKeyARNPattern.MatchString(arn) {
		return ValidationErrors{&ValidationError{
			Field:  etcdBackupKMSKeyARNField,
			Reason: "must be a valid AWS KMS key ARN (arn:<partition>:kms:<region>:<account-id>:key/<key-id>)",
		}}
	}
	return nil
}
