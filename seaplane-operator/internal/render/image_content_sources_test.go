package render

import (
	"fmt"
	"strings"
	"testing"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
)

func TestMergeImageContentSourcesPreservesCustomerOrderWithoutServiceEntries(t *testing.T) {
	customer := []hypershiftv1beta1.ImageContentSource{
		{Source: "quay.io/example/z", Mirrors: []string{"mirror.example.com/z"}},
		{Source: "quay.io/example/a", Mirrors: []string{"mirror.example.com/a"}},
	}

	got, err := mergeImageContentSources(nil, customer, nil)
	if err != nil {
		t.Fatalf("mergeImageContentSources() error = %v", err)
	}
	if len(got) != 2 || got[0].Source != customer[0].Source || got[1].Source != customer[1].Source {
		t.Fatalf("mergeImageContentSources() = %#v, want customer order preserved", got)
	}
	got[0].Source = "quay.io/example/changed"
	if customer[0].Source != "quay.io/example/z" {
		t.Fatal("mergeImageContentSources() returned a customer slice backed by the input")
	}
}

func TestMergeImageContentSourcesDeterministicOrder(t *testing.T) {
	service := []hypershiftv1beta1.ImageContentSource{
		{Source: "quay.io/service/z", Mirrors: []string{"mirror.example.com/service-z"}},
		{Source: "quay.io/service/a", Mirrors: []string{"mirror.example.com/service-a"}},
	}
	customer := []hypershiftv1beta1.ImageContentSource{
		{Source: "quay.io/customer/m", Mirrors: []string{"mirror.example.com/customer-m"}},
	}

	got, err := mergeImageContentSources(service, customer, nil)
	if err != nil {
		t.Fatalf("mergeImageContentSources() error = %v", err)
	}
	want := []string{"quay.io/customer/m", "quay.io/service/a", "quay.io/service/z"}
	if len(got) != len(want) {
		t.Fatalf("mergeImageContentSources() length = %d, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i].Source != want[i] {
			t.Errorf("merged[%d].Source = %q, want %q", i, got[i].Source, want[i])
		}
	}
}

func TestMergeImageContentSourcesKeepsServiceEntriesWhenCustomerListIsCleared(t *testing.T) {
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/application",
		Mirrors: []string{"mirror.example.com/service-application"},
	}}

	got, err := mergeImageContentSources(service, []hypershiftv1beta1.ImageContentSource{}, nil)
	if err != nil {
		t.Fatalf("mergeImageContentSources() error = %v", err)
	}
	if len(got) != 1 || got[0].Source != service[0].Source {
		t.Fatalf("mergeImageContentSources() = %#v, want the service-owned entry", got)
	}
}

func TestMergeImageContentSourcesRejectsCustomerCollision(t *testing.T) {
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/service"},
	}}
	customer := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/customer"},
	}}

	if _, err := mergeImageContentSources(service, customer, nil); err == nil || !strings.Contains(err.Error(), "conflicts with a service-owned source") {
		t.Fatalf("mergeImageContentSources() error = %v, want service collision", err)
	}
}

func TestMergeImageContentSourcesRejectsProtectedCustomerSources(t *testing.T) {
	customer := hypershiftv1beta1.ImageContentSource{
		Source:  "quay.io/app-sre/image",
		Mirrors: []string{"mirror.example.com/image"},
	}
	if _, err := mergeImageContentSources(nil, []hypershiftv1beta1.ImageContentSource{customer}, nil); err == nil || !strings.Contains(err.Error(), "protected registry namespace") {
		t.Fatalf("mergeImageContentSources() error = %v, want protected namespace error", err)
	}
}

// Protected prefixes are enforced on the mirror source only; a mirror pointing
// at a protected registry is allowed (the DDR validates sources, not mirrors).
func TestMergeImageContentSourcesAllowsProtectedMirrorTargets(t *testing.T) {
	customer := hypershiftv1beta1.ImageContentSource{
		Source:  "quay.io/example/image",
		Mirrors: []string{"registry.redhat.io/openshift4/ose-cli"},
	}
	if _, err := mergeImageContentSources(nil, []hypershiftv1beta1.ImageContentSource{customer}, nil); err != nil {
		t.Fatalf("mergeImageContentSources() error = %v, want protected mirror allowed", err)
	}
}

func TestMergeImageContentSourcesRejectsInvalidServiceConfiguration(t *testing.T) {
	service := []hypershiftv1beta1.ImageContentSource{{Source: "quay.io/service/app"}}
	if _, err := mergeImageContentSources(service, nil, nil); err == nil || !strings.Contains(err.Error(), "invalid service-owned") {
		t.Fatalf("mergeImageContentSources() error = %v, want invalid service configuration", err)
	}
}

func TestMergeImageContentSourcesRejectsOversizedEffectiveList(t *testing.T) {
	service := make([]hypershiftv1beta1.ImageContentSource, imagecontent.MaxEntries)
	for i := range service {
		service[i] = hypershiftv1beta1.ImageContentSource{
			Source:  fmt.Sprintf("quay.io/service/application-%03d", i),
			Mirrors: []string{fmt.Sprintf("mirror.example.com/service-%03d", i)},
		}
	}
	customer := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/customer/app",
		Mirrors: []string{"mirror.example.com/customer"},
	}}
	if _, err := mergeImageContentSources(service, customer, nil); err == nil || !strings.Contains(err.Error(), "maximum") {
		t.Fatalf("mergeImageContentSources() error = %v, want maximum-size error", err)
	}
}

func TestClusterResourcesImageContentSources(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.HostedCluster.ImageContentSources = []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/customer/app",
		Mirrors: []string{"mirror.example.com/customer"},
	}}
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/service"},
	}}

	resources, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, service)
	if err != nil {
		t.Fatalf("ClusterResources() error = %v", err)
	}
	hostedCluster := hostedClusterFrom(t, resources)
	if len(hostedCluster.Spec.ImageContentSources) != 2 {
		t.Fatalf("rendered imageContentSources = %#v", hostedCluster.Spec.ImageContentSources)
	}
	if hostedCluster.Spec.ImageContentSources[0].Source != "quay.io/customer/app" ||
		hostedCluster.Spec.ImageContentSources[1].Source != "quay.io/service/app" {
		t.Errorf("rendered imageContentSources = %#v", hostedCluster.Spec.ImageContentSources)
	}
	if len(cluster.Spec.HostedCluster.ImageContentSources) != 1 || cluster.Spec.HostedCluster.ImageContentSources[0].Source != "quay.io/customer/app" {
		t.Errorf("Cluster customer spec was modified: %#v", cluster.Spec.HostedCluster.ImageContentSources)
	}
}

func TestClusterResourcesPreservesCustomerImageContentSourcesWithoutServiceEntries(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.HostedCluster.ImageContentSources = []hypershiftv1beta1.ImageContentSource{
		{Source: "quay.io/customer/z", Mirrors: []string{"mirror.example.com/z"}},
		{Source: "quay.io/customer/a", Mirrors: []string{"mirror.example.com/a"}},
	}
	hostedCluster := renderHostedCluster(t, cluster)
	if len(hostedCluster.Spec.ImageContentSources) != 2 ||
		hostedCluster.Spec.ImageContentSources[0].Source != "quay.io/customer/z" ||
		hostedCluster.Spec.ImageContentSources[1].Source != "quay.io/customer/a" {
		t.Errorf("rendered imageContentSources = %#v, want unchanged customer order", hostedCluster.Spec.ImageContentSources)
	}
}

func TestClusterResourcesFailsOnImageContentSourceCollision(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.HostedCluster.ImageContentSources = []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/customer"},
	}}
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/service"},
	}}
	if _, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, service); err == nil || !strings.Contains(err.Error(), "merging image content sources") {
		t.Fatalf("ClusterResources() error = %v, want merge failure", err)
	}
}

func TestToHostedClusterSpecPreservesImageContentSources(t *testing.T) {
	want := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/example/application",
		Mirrors: []string{"123456789012.dkr.ecr.us-east-1.amazonaws.com/example/application"},
	}}
	got, err := toHostedClusterSpec(&seaplanev1alpha1.HostedClusterSpecPassthrough{ImageContentSources: want})
	if err != nil {
		t.Fatalf("toHostedClusterSpec() error = %v", err)
	}
	if len(got.ImageContentSources) != 1 || got.ImageContentSources[0].Source != want[0].Source || got.ImageContentSources[0].Mirrors[0] != want[0].Mirrors[0] {
		t.Fatalf("ImageContentSources = %#v, want %#v", got.ImageContentSources, want)
	}
}

func TestClusterResourcesMergesCustomerImageMirrors(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.ImageMirrors = []seaplanev1alpha1.ImageMirror{{
		ID:      "corp-registry",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "registry.example.com/team",
		Mirrors: []string{"mirror.corp.com/team"},
	}}
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/service"},
	}}

	resources, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, service)
	if err != nil {
		t.Fatalf("ClusterResources() error = %v", err)
	}
	hostedCluster := hostedClusterFrom(t, resources)
	if len(hostedCluster.Spec.ImageContentSources) != 2 {
		t.Fatalf("rendered imageContentSources = %#v", hostedCluster.Spec.ImageContentSources)
	}
	if hostedCluster.Spec.ImageContentSources[0].Source != "quay.io/service/app" ||
		hostedCluster.Spec.ImageContentSources[1].Source != "registry.example.com/team" {
		t.Errorf("rendered imageContentSources = %#v, want deterministic sorted merge", hostedCluster.Spec.ImageContentSources)
	}
}

func TestClusterResourcesRejectsUnsupportedImageMirrorType(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.ImageMirrors = []seaplanev1alpha1.ImageMirror{{
		ID:      "bad-type",
		Type:    "tag",
		Source:  "registry.example.com/team",
		Mirrors: []string{"mirror.corp.com/team"},
	}}
	if _, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, nil); err == nil ||
		!strings.Contains(err.Error(), `only "digest" is supported`) {
		t.Fatalf("ClusterResources() error = %v, want unsupported type error", err)
	}
}

func TestClusterResourcesRejectsProtectedImageMirrorSource(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.ImageMirrors = []seaplanev1alpha1.ImageMirror{{
		ID:      "protected",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "quay.io/app-sre/team",
		Mirrors: []string{"mirror.corp.com/team"},
	}}
	if _, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, nil); err == nil ||
		!strings.Contains(err.Error(), "protected registry namespace") {
		t.Fatalf("ClusterResources() error = %v, want protected source error", err)
	}
}

func TestMergeImageContentSourcesRejectsOversizedList(t *testing.T) {
	long := "m.example.com/" + strings.Repeat("a", 200)
	customer := make([]hypershiftv1beta1.ImageContentSource, 0, 40)
	for i := 0; i < 40; i++ {
		entry := hypershiftv1beta1.ImageContentSource{Source: fmt.Sprintf("registry.example.com/team%d", i)}
		for j := 0; j < 50; j++ {
			entry.Mirrors = append(entry.Mirrors, fmt.Sprintf("%s-%02d", long, j))
		}
		customer = append(customer, entry)
	}
	if _, err := mergeImageContentSources(nil, customer, nil); err == nil || !strings.Contains(err.Error(), "serialized image content sources") {
		t.Fatalf("mergeImageContentSources() error = %v, want serialized-size rejection", err)
	}
}

func TestPlatformImageContentSourcesRejectsDuplicateECRAndServiceSources(t *testing.T) {
	ecr := ECRMirrorConfig{
		RegistryAccount: "123456789012",
		RegistryRegion:  "us-east-1",
		Repository:      "ocp-mirror",
		Sources:         []string{"quay.io/app-sre"},
	}
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/app-sre",
		Mirrors: []string{"mirror.example.com/app-sre"},
	}}
	if _, err := PlatformImageContentSources(ecr, service); err == nil || !strings.Contains(err.Error(), "ECR_MIRROR_SOURCES") {
		t.Fatalf("PlatformImageContentSources() error = %v, want duplicate rejection", err)
	}
}

func TestClusterResourcesCustomProtectedRepositoryPrefixes(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.ImageMirrors = []seaplanev1alpha1.ImageMirror{{
		ID:      "custom",
		Type:    seaplanev1alpha1.ImageMirrorTypeDigest,
		Source:  "mirror.corp.com/protected/team",
		Mirrors: []string{"mirror.corp.com/other"},
	}}
	// The custom list rejects a namespace the built-in list allows.
	if _, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, nil,
		[]string{"mirror.corp.com/protected"}); err == nil ||
		!strings.Contains(err.Error(), "protected registry namespace") {
		t.Fatalf("ClusterResources() error = %v, want protected source error", err)
	}
	// The override replaces the built-in list, so a built-in protected
	// namespace renders successfully.
	cluster.Spec.ImageMirrors[0].Source = "quay.io/app-sre/team"
	if _, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 0, nil,
		[]string{"mirror.corp.com/protected"}); err != nil {
		t.Fatalf("ClusterResources() error = %v, want success with custom prefix list", err)
	}
}

func TestZeroEgressRequested(t *testing.T) {
	cluster := testCluster()
	if ZeroEgressRequested(cluster) {
		t.Fatal("ZeroEgressRequested() = true for absent property, want false")
	}
	cluster.Spec.Properties = map[string]string{"zero_egress": "true"}
	if !ZeroEgressRequested(cluster) {
		t.Fatal("ZeroEgressRequested() = false for zero_egress=true, want true")
	}
	cluster.Spec.Properties = map[string]string{"zero_egress": "banana"}
	if ZeroEgressRequested(cluster) {
		t.Fatal("ZeroEgressRequested() = true for unparsable value, want false")
	}
}

func TestClusterResourcesFailsClosedForZeroEgressWithoutPlatformSources(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.Properties = map[string]string{"zero_egress": "true"}
	if _, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 1, nil); err == nil {
		t.Fatal("ClusterResources() error = nil, want fail-closed error for zero-egress without platform sources")
	} else if !strings.Contains(err.Error(), "zero_egress") {
		t.Fatalf("ClusterResources() error = %v, want mention of zero_egress", err)
	}
}

func TestClusterResourcesZeroEgressWithPlatformSources(t *testing.T) {
	cluster := testCluster()
	cluster.Spec.Properties = map[string]string{"zero_egress": "true"}
	service := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/service/app",
		Mirrors: []string{"mirror.example.com/service"},
	}}
	resources, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 1, service)
	if err != nil {
		t.Fatalf("ClusterResources() error = %v", err)
	}
	hostedCluster := hostedClusterFrom(t, resources)
	if len(hostedCluster.Spec.ImageContentSources) != 1 || hostedCluster.Spec.ImageContentSources[0].Source != "quay.io/service/app" {
		t.Fatalf("rendered imageContentSources = %#v", hostedCluster.Spec.ImageContentSources)
	}
}
