package render

import (
	"maps"
	"testing"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

func TestHostedClusterRunsOnItsHCPSlot(t *testing.T) {
	cluster := testCluster()
	// A passthrough node selector must not survive: the operator owns the field.
	cluster.Spec.HostedCluster.NodeSelector = map[string]string{"customer": "value"}
	resources, err := ClusterResources(cluster, false, "f7a3.0.example.com", "", ECRMirrorConfig{}, 7, nil)
	if err != nil {
		t.Fatalf("ClusterResources: %v", err)
	}
	hc := hostedClusterFrom(t, resources)

	hcpNamespace := "cluster-abc12345-my-cluster"
	wantSelector := map[string]string{
		"hypershift.openshift.io/control-plane": "true",
		"hypershift.openshift.io/cluster":       hcpNamespace,
		"seaplane.io/hcp-slot":                  "07",
	}
	if !maps.Equal(hc.Spec.NodeSelector, wantSelector) {
		t.Errorf("nodeSelector = %v, want %v", hc.Spec.NodeSelector, wantSelector)
	}
	if got, want := hc.Annotations[hypershiftv1beta1.AWSLoadBalancerTargetNodesAnnotation], "hypershift.openshift.io/cluster="+hcpNamespace; got != want {
		t.Errorf("annotation %s = %q, want %q", hypershiftv1beta1.AWSLoadBalancerTargetNodesAnnotation, got, want)
	}
	if _, ok := hc.Annotations[hypershiftv1beta1.TopologyAnnotation]; ok {
		t.Errorf("annotation %s must never be set", hypershiftv1beta1.TopologyAnnotation)
	}
}

func TestHCPSlotName(t *testing.T) {
	for slot, want := range map[int32]string{1: "01", 7: "07", 42: "42", 99: "99"} {
		if got := HCPSlotName(slot); got != want {
			t.Errorf("HCPSlotName(%d) = %q, want %q", slot, got, want)
		}
	}
}

func TestHostedControlPlaneNamespace(t *testing.T) {
	if got, want := hostedControlPlaneNamespace("cluster-abc", "my.cluster"), "cluster-abc-my-cluster"; got != want {
		t.Errorf("hostedControlPlaneNamespace = %q, want %q", got, want)
	}
}
