package validation

import (
	"testing"

	rest "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
)

func etcdKMSKeySpec(arn string) rest.ClusterSpec {
	return rest.ClusterSpec{
		HostedCluster: rest.HostedClusterSpecPassthrough{
			Etcd: rest.EtcdSpec{
				Managed: &rest.ManagedEtcdSpec{
					Backup: &rest.HCPEtcdBackupConfig{
						Platform: "AWS",
						AWS:      rest.HCPEtcdBackupConfigAWS{KMSKeyARN: arn},
					},
				},
			},
		},
	}
}

func TestValidateEtcdBackupKMSKeyARN(t *testing.T) {
	tests := []struct {
		name    string
		arn     string
		wantErr bool
	}{
		{"valid ARN", "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab", false},
		{"valid gov ARN", "arn:aws-us-gov:kms:us-gov-west-1:123456789012:key/abcd1234", false},
		{"valid china ARN", "arn:aws-cn:kms:cn-north-1:123456789012:key/abcd1234", false},
		{"empty ARN allowed", "", false},
		{"not an ARN", "not-an-arn", true},
		{"wrong service", "arn:aws:s3:us-east-1:123456789012:key/abcd", true},
		{"short account ID", "arn:aws:kms:us-east-1:12345:key/abcd", true},
		{"alias instead of key ID", "arn:aws:kms:us-east-1:123456789012:alias/my-key", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			errs := ValidateEtcdBackupKMSKeyARN(etcdKMSKeySpec(tc.arn))
			if tc.wantErr && len(errs) == 0 {
				t.Errorf("expected error for %q, got none", tc.arn)
			}
			if !tc.wantErr && len(errs) > 0 {
				t.Errorf("unexpected error for %q: %v", tc.arn, errs)
			}
		})
	}
}

func TestValidateEtcdBackupKMSKeyARN_AbsentBackup(t *testing.T) {
	if errs := ValidateEtcdBackupKMSKeyARN(rest.ClusterSpec{}); len(errs) > 0 {
		t.Errorf("unexpected error for spec without etcd config: %v", errs)
	}
	if errs := ValidateEtcdBackupKMSKeyARN(etcdKMSKeySpec("")); len(errs) > 0 {
		t.Errorf("unexpected error for empty ARN: %v", errs)
	}
}
