package v1alpha1

import (
	"encoding/json"
	"strings"
	"testing"

	internal "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	rest "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestProjectClusterProjectsProxy(t *testing.T) {
	tests := []struct {
		name   string
		config *hypershiftv1beta1.ClusterConfiguration
		want   *rest.ClusterProxy
	}{
		{name: "no configuration"},
		{name: "no proxy", config: &hypershiftv1beta1.ClusterConfiguration{}},
		{
			name: "configured proxy",
			config: &hypershiftv1beta1.ClusterConfiguration{
				Proxy: &configv1.ProxySpec{
					HTTPProxy:  "http://proxy.example.com:8080",
					HTTPSProxy: "https://proxy.example.com:8443",
					NoProxy:    "localhost,127.0.0.1",
					TrustedCA:  configv1.ConfigMapNameReference{Name: "private-ca"},
				},
			},
			want: &rest.ClusterProxy{
				HTTPProxy:  "http://proxy.example.com:8080",
				HTTPSProxy: "https://proxy.example.com:8443",
				NoProxy:    "localhost,127.0.0.1",
			},
		},
		{
			name:   "empty proxy",
			config: &hypershiftv1beta1.ClusterConfiguration{Proxy: &configv1.ProxySpec{}},
			want:   &rest.ClusterProxy{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			crd := &internal.Cluster{}
			crd.Spec.HostedCluster.Configuration = tt.config

			got := ProjectCluster(crd)
			if got == nil {
				t.Fatal("ProjectCluster returned nil for a non-nil cluster")
			}
			if got.Proxy == nil && tt.want != nil {
				t.Fatal("expected projected proxy")
			}
			if got.Proxy != nil && tt.want == nil {
				t.Fatalf("expected no projected proxy, got %+v", got.Proxy)
			}
			if got.Proxy != nil && *got.Proxy != *tt.want {
				t.Errorf("projected proxy = %+v, want %+v", got.Proxy, tt.want)
			}
			if tt.config != nil && tt.config.Proxy != nil && tt.config.Proxy.TrustedCA.Name != "" {
				data, err := json.Marshal(got)
				if err != nil {
					t.Fatalf("marshal projected cluster: %v", err)
				}
				if strings.Contains(string(data), tt.config.Proxy.TrustedCA.Name) {
					t.Error("projected cluster unexpectedly exposed the trusted CA")
				}
			}
		})
	}
}

func TestProjectClusterNilInput(t *testing.T) {
	if got := ProjectCluster(nil); got != nil {
		t.Errorf("ProjectCluster(nil) = %+v, want nil", got)
	}
}

func TestProjectClusterIncludesPreflightStatus(t *testing.T) {
	crd := &internal.Cluster{
		Status: internal.ClusterStatus{
			Preflight: &internal.PreflightStatus{
				Condition: metav1.Condition{
					Type: "Preflight", Status: metav1.ConditionFalse,
					Reason: "ChecksFailed", Message: "Installer role assumption was denied",
				},
				InitialAdmissionGranted: true,
				Checks: []internal.PreflightCheckStatus{{
					Name: "AssumeInstallerRole", Result: metav1.ConditionFalse,
					Reason: "AssumeRoleDenied", Message: "Installer role assumption was denied",
				}},
			},
		},
	}

	got := ProjectCluster(crd)
	if got.Status.Preflight == nil {
		t.Fatal("Cluster.status.preflight was omitted from the REST projection")
	}
	if got.Status.Preflight.Condition.Type != "Preflight" ||
		got.Status.Preflight.Condition.Status != metav1.ConditionFalse ||
		!got.Status.Preflight.InitialAdmissionGranted ||
		len(got.Status.Preflight.Checks) != 1 ||
		got.Status.Preflight.Checks[0].Name != "AssumeInstallerRole" ||
		got.Status.Preflight.Checks[0].Result != metav1.ConditionFalse ||
		got.Status.Preflight.Checks[0].Reason != "AssumeRoleDenied" {
		t.Fatalf("unexpected projected preflight status: %+v", got.Status.Preflight)
	}
}

func TestUnprojectClusterPreservesProxyConfiguration(t *testing.T) {
	got := UnprojectCluster(&rest.ClusterSpec{
		HostedCluster: rest.HostedClusterSpecPassthrough{
			Configuration: &rest.ClusterConfiguration{
				Proxy: &rest.ProxyConfiguration{
					HTTPProxy:  "http://proxy.example.com:8080",
					HTTPSProxy: "https://proxy.example.com:8443",
					NoProxy:    "localhost,127.0.0.1",
				},
			},
		},
	}, nil)
	if got == nil || got.HostedCluster.Configuration == nil || got.HostedCluster.Configuration.Proxy == nil {
		t.Fatal("expected proxy configuration to be preserved in the CRD")
	}

	proxy := got.HostedCluster.Configuration.Proxy
	if proxy.HTTPProxy != "http://proxy.example.com:8080" ||
		proxy.HTTPSProxy != "https://proxy.example.com:8443" ||
		proxy.NoProxy != "localhost,127.0.0.1" {
		t.Errorf("proxy configuration was not preserved: %+v", proxy)
	}
}

// TestUnprojectClusterPreservesEtcdBackupKMSKey verifies the REST-to-CRD
// conversion carries the customer-supplied etcd backup KMS key into the CRD
// passthrough (which the seaplane-operator renders into the HostedCluster).
func TestUnprojectClusterPreservesEtcdBackupKMSKey(t *testing.T) {
	const kmsKey = "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab"

	got := UnprojectCluster(&rest.ClusterSpec{
		HostedCluster: rest.HostedClusterSpecPassthrough{
			Etcd: rest.EtcdSpec{
				Managed: &rest.ManagedEtcdSpec{
					Backup: &rest.HCPEtcdBackupConfig{
						Platform: "AWS",
						AWS:      rest.HCPEtcdBackupConfigAWS{KMSKeyARN: kmsKey},
					},
				},
			},
		},
	}, nil)
	if got == nil {
		t.Fatal("expected a CRD ClusterSpec")
	}

	backup := got.HostedCluster.Etcd.Managed.Backup
	if backup.AWS.KMSKeyARN != kmsKey {
		t.Errorf("etcd.managed.backup.aws.kmsKeyARN = %q, want %q", backup.AWS.KMSKeyARN, kmsKey)
	}
	if backup.Platform != "AWS" {
		t.Errorf("etcd.managed.backup.platform = %q, want %q", backup.Platform, "AWS")
	}
}

// TestProjectClusterReturnsEtcdBackupKMSKeyAndRedactsPlatformFields verifies
// the CRD-to-REST conversion returns the customer-visible backup KMS key while
// dropping platform-owned etcd fields (managementType, storage) that the
// reduced mirror does not expose.
func TestProjectClusterReturnsEtcdBackupKMSKeyAndRedactsPlatformFields(t *testing.T) {
	const kmsKey = "arn:aws:kms:us-east-1:123456789012:key/1234abcd-12ab-34cd-56ef-1234567890ab"

	crd := &internal.Cluster{}
	crd.Spec.HostedCluster.Etcd = hypershiftv1beta1.EtcdSpec{
		ManagementType: hypershiftv1beta1.Managed,
		Managed: &hypershiftv1beta1.ManagedEtcdSpec{
			Storage: hypershiftv1beta1.ManagedEtcdStorageSpec{
				Type: hypershiftv1beta1.PersistentVolumeEtcdStorage,
			},
			Scheduling: hypershiftv1beta1.EtcdShardSchedulingSpec{},
			Shards:     []hypershiftv1beta1.ManagedEtcdShardSpec{{}},
			Backup: hypershiftv1beta1.HCPEtcdBackupConfig{
				Platform: "AWS",
				AWS:      hypershiftv1beta1.HCPEtcdBackupConfigAWS{KMSKeyARN: kmsKey},
				Azure:    hypershiftv1beta1.HCPEtcdBackupConfigAzure{EncryptionKeyURL: "https://vault.vault.azure.net/keys/k/1"},
			},
		},
		Unmanaged: &hypershiftv1beta1.UnmanagedEtcdSpec{},
	}

	got := ProjectCluster(crd)
	if got == nil {
		t.Fatal("expected a REST cluster")
	}

	if got.Spec.HostedCluster.Etcd.Managed == nil || got.Spec.HostedCluster.Etcd.Managed.Backup == nil {
		t.Fatal("expected etcd.managed.backup to be present in the REST projection")
	}
	if got.Spec.HostedCluster.Etcd.Managed.Backup.AWS.KMSKeyARN != kmsKey {
		t.Errorf("etcd.managed.backup.aws.kmsKeyARN = %q, want %q",
			got.Spec.HostedCluster.Etcd.Managed.Backup.AWS.KMSKeyARN, kmsKey)
	}

	// Platform-owned etcd fields must not leak into the REST projection.
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("marshal projected cluster: %v", err)
	}
	for _, leaked := range []string{
		"managementType",
		"storage",
		"scheduling",
		"shards",
		"unmanaged",
		"azure",
	} {
		if strings.Contains(string(data), leaked) {
			t.Errorf("projected cluster unexpectedly exposed etcd field %q", leaked)
		}
	}
}
