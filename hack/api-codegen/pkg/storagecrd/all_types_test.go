package storagecrd

import (
	"context"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/openshift/hypershift/api/util/ipnet"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestGenerateAllSevenSeaplaneStorageCRDs(t *testing.T) {
	crds, err := Generate(context.Background(), Options{
		APIDir: v1alpha1Dir(t),
	})
	if err != nil {
		t.Fatalf("Generate(all) failed: %v", err)
	}

	byKind := make(map[string]*apiextensionsv1.CustomResourceDefinition, len(crds))
	for i := range crds {
		byKind[crds[i].Spec.Names.Kind] = &crds[i]
	}

	wantKinds := []string{
		"Cluster",
		"DNSReservation",
		"Index",
		"ManagementCluster",
		"NodePool",
		"OidcConfig",
		"Placement",
	}
	for _, kind := range wantKinds {
		if _, ok := byKind[kind]; !ok {
			t.Fatalf("missing generated storage CRD for kind %s", kind)
		}
	}

	t.Run("Cluster acceptance cases", func(t *testing.T) {
		crd := byKind["Cluster"]
		baseCluster := func() *seaplanev1alpha1.Cluster {
			return &seaplanev1alpha1.Cluster{
				TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "Cluster"},
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "account-123"},
				Spec: seaplanev1alpha1.ClusterSpec{
					HostedCluster: seaplanev1alpha1.HostedClusterSpecPassthrough{
						Release:  hypershiftv1beta1.Release{Image: ""},
						Services: nil, // serializes as JSON null when none supplied
					},
				},
			}
		}

		// Empty release image, missing networks, empty etcd mode, and null services accepted.
		if errs := validateObjectAgainstCRD(t, crd, baseCluster(), nil); len(errs) > 0 {
			t.Fatalf("expected minimal Cluster valid, got %v", errs)
		}

		// Autoscaling with scaleDown: omitted scaling or explicit ScaleUpAndScaleDown accepted; ScaleUpOnly rejected.
		delay := int32(60)
		cOmitted := baseCluster()
		cOmitted.Spec.HostedCluster.Autoscaling = hypershiftv1beta1.ClusterAutoscaling{
			ScaleDown: &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay},
		}
		if errs := validateObjectAgainstCRD(t, crd, cOmitted, nil); len(errs) > 0 {
			t.Fatalf("expected omitted scaling with scaleDown allowed, got %v", errs)
		}

		cBoth := baseCluster()
		cBoth.Spec.HostedCluster.Autoscaling = hypershiftv1beta1.ClusterAutoscaling{
			Scaling:   hypershiftv1beta1.ScaleUpAndScaleDown,
			ScaleDown: &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay},
		}
		if errs := validateObjectAgainstCRD(t, crd, cBoth, nil); len(errs) > 0 {
			t.Fatalf("expected ScaleUpAndScaleDown with scaleDown allowed, got %v", errs)
		}

		cUpOnly := baseCluster()
		cUpOnly.Spec.HostedCluster.Autoscaling = hypershiftv1beta1.ClusterAutoscaling{
			Scaling:   hypershiftv1beta1.ScaleUpOnly,
			ScaleDown: &hypershiftv1beta1.ScaleDownConfig{DelayAfterAddSeconds: &delay},
		}
		if errs := validateObjectAgainstCRD(t, crd, cUpOnly, nil); len(errs) == 0 {
			t.Fatalf("expected ScaleUpOnly with scaleDown rejected")
		}

		// Bound networks and populated etcd managementType cannot change or clear.
		bound := baseCluster()
		bound.Spec.HostedCluster.Etcd.ManagementType = hypershiftv1beta1.Managed
		bound.Spec.HostedCluster.Networking.ClusterNetwork = []hypershiftv1beta1.ClusterNetworkEntry{
			{CIDR: *ipnet.MustParseCIDR("10.128.0.0/14")},
		}
		if errs := validateObjectAgainstCRD(t, crd, bound, baseCluster()); len(errs) > 0 {
			t.Fatalf("expected initial binding of networks and etcd allowed, got %v", errs)
		}
		clearedEtcd := bound.DeepCopy()
		clearedEtcd.Spec.HostedCluster.Etcd.ManagementType = ""
		if errs := validateObjectAgainstCRD(t, crd, clearedEtcd, bound); len(errs) == 0 {
			t.Fatalf("expected clearing etcd managementType rejected")
		}
		clearedNet := bound.DeepCopy()
		clearedNet.Spec.HostedCluster.Networking.ClusterNetwork = nil
		if errs := validateObjectAgainstCRD(t, crd, clearedNet, bound); len(errs) == 0 {
			t.Fatalf("expected clearing bound clusterNetwork rejected")
		}

		// Stored bindings: accountId, dnsReservationId, hostedClusterName set-once; oidcConfigId fixed even from empty.
		unbound := baseCluster()
		unbound.Spec.HostedClusterName = seaplanev1alpha1.HostedClusterNamePending
		filled := unbound.DeepCopy()
		filled.Spec.AccountID = "123"
		filled.Spec.DNSReservationID = "dns-1"
		filled.Spec.HostedClusterName = "hc-abc123"
		if errs := validateObjectAgainstCRD(t, crd, filled, unbound); len(errs) > 0 {
			t.Fatalf("expected filling unbound bindings allowed, got %v", errs)
		}

		reassignedDNS := filled.DeepCopy()
		reassignedDNS.Spec.DNSReservationID = "dns-2"
		if errs := validateObjectAgainstCRD(t, crd, reassignedDNS, filled); len(errs) == 0 {
			t.Fatalf("expected reassigning dnsReservationId rejected")
		}

		changedOIDCFromEmpty := unbound.DeepCopy()
		changedOIDCFromEmpty.Spec.OidcConfigID = "oidc-1"
		if errs := validateObjectAgainstCRD(t, crd, changedOIDCFromEmpty, unbound); len(errs) == 0 {
			t.Fatalf("expected changing oidcConfigId even from empty rejected")
		}
	})

	t.Run("OidcConfig acceptance cases", func(t *testing.T) {
		crd := byKind["OidcConfig"]

		managed := &seaplanev1alpha1.OidcConfig{
			TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "OidcConfig"},
			ObjectMeta: metav1.ObjectMeta{Name: "oc-1", Namespace: "account-123"},
			Spec: seaplanev1alpha1.OidcConfigSpec{
				Type:      seaplanev1alpha1.OidcConfigTypeManaged,
				IssuerUrl: "https://oidc.example.com/123",
			},
		}
		if errs := validateObjectAgainstCRD(t, crd, managed, nil); len(errs) > 0 {
			t.Fatalf("expected managed OidcConfig valid, got %v", errs)
		}

		badManaged := managed.DeepCopy()
		badManaged.Spec.SecretArn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:key"
		if errs := validateObjectAgainstCRD(t, crd, badManaged, nil); len(errs) == 0 {
			t.Fatalf("expected managed OidcConfig with secretArn rejected")
		}

		badUnmanaged := managed.DeepCopy()
		badUnmanaged.Spec.Type = seaplanev1alpha1.OidcConfigTypeUnmanaged
		if errs := validateObjectAgainstCRD(t, crd, badUnmanaged, nil); len(errs) == 0 {
			t.Fatalf("expected unmanaged OidcConfig with empty credentials rejected")
		}

		goodUnmanaged := badUnmanaged.DeepCopy()
		goodUnmanaged.Spec.SecretArn = "arn:aws:secretsmanager:us-east-1:123456789012:secret:key"
		goodUnmanaged.Spec.InstallerRoleArn = "arn:aws:iam::123456789012:role/installer"
		if errs := validateObjectAgainstCRD(t, crd, goodUnmanaged, nil); len(errs) > 0 {
			t.Fatalf("expected valid unmanaged OidcConfig allowed, got %v", errs)
		}
	})

	t.Run("Placement, ManagementCluster, DNSReservation, Index smoke", func(t *testing.T) {
		p := &seaplanev1alpha1.Placement{
			TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "Placement"},
			ObjectMeta: metav1.ObjectMeta{Name: "p1", Namespace: "account-123"},
			Spec:       seaplanev1alpha1.PlacementSpec{ClusterName: "demo", ManagementCluster: "mc01", HCPSlot: 1},
		}
		if errs := validateObjectAgainstCRD(t, byKind["Placement"], p, nil); len(errs) > 0 {
			t.Fatalf("expected valid Placement, got %v", errs)
		}

		mc := &seaplanev1alpha1.ManagementCluster{
			TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "ManagementCluster"},
			ObjectMeta: metav1.ObjectMeta{Name: "mc01"},
			Spec:       seaplanev1alpha1.ManagementClusterSpec{Region: "us-east-1", AccountID: "123456789012"},
		}
		if errs := validateObjectAgainstCRD(t, byKind["ManagementCluster"], mc, nil); len(errs) > 0 {
			t.Fatalf("expected valid ManagementCluster, got %v", errs)
		}

		dns := &seaplanev1alpha1.DNSReservation{
			TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "DNSReservation"},
			ObjectMeta: metav1.ObjectMeta{Name: "d1", Namespace: "account-123"},
			Spec:       seaplanev1alpha1.DNSReservationSpec{ClusterDeletionPolicy: seaplanev1alpha1.DNSReservationClusterDeletionPolicyRetain},
		}
		if errs := validateObjectAgainstCRD(t, byKind["DNSReservation"], dns, nil); len(errs) > 0 {
			t.Fatalf("expected valid DNSReservation, got %v", errs)
		}

		idx := &seaplanev1alpha1.Index{
			TypeMeta:   metav1.TypeMeta{APIVersion: "seaplane.io/v1alpha1", Kind: "Index"},
			ObjectMeta: metav1.ObjectMeta{Name: "k1", Namespace: "oidc-issuer-reservations"},
		}
		if errs := validateObjectAgainstCRD(t, byKind["Index"], idx, nil); len(errs) > 0 {
			t.Fatalf("expected valid Index, got %v", errs)
		}
	})

	t.Run("rejects omitting required containers and locked ancestors", func(t *testing.T) {
		// Root spec is required for ManagementCluster, Placement, OidcConfig, AccountFeatureGate, Cluster, NodePool.
		for _, kind := range []string{"ManagementCluster", "Placement", "OidcConfig", "AccountFeatureGate", "Cluster", "NodePool"} {
			noSpec := map[string]any{
				"apiVersion": "seaplane.io/v1alpha1",
				"kind":       kind,
				"metadata":   map[string]any{"name": "demo", "namespace": "account-123"},
			}
			if errs := validateObjectAgainstCRD(t, byKind[kind], noSpec, nil); len(errs) == 0 {
				t.Fatalf("expected %s without spec to be rejected", kind)
			}
		}

		// Cluster: removing hostedCluster.etcd or hostedCluster.networking after binding is rejected.
		oldCluster := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": "demo", "namespace": "account-123"},
			"spec": map[string]any{
				"hostedCluster": map[string]any{
					"etcd":       map[string]any{"managementType": "Managed"},
					"networking": map[string]any{"clusterNetwork": []any{map[string]any{"cidr": "10.128.0.0/14"}}},
				},
			},
		}
		droppedNetworking := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": "demo", "namespace": "account-123"},
			"spec": map[string]any{
				"hostedCluster": map[string]any{
					"etcd": map[string]any{"managementType": "Managed"},
				},
			},
		}
		if errs := validateObjectAgainstCRD(t, byKind["Cluster"], droppedNetworking, oldCluster); len(errs) == 0 {
			t.Fatalf("expected dropping hostedCluster.networking after binding to be rejected")
		}
		droppedEtcd := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "Cluster",
			"metadata":   map[string]any{"name": "demo", "namespace": "account-123"},
			"spec": map[string]any{
				"hostedCluster": map[string]any{
					"networking": map[string]any{"clusterNetwork": []any{map[string]any{"cidr": "10.128.0.0/14"}}},
				},
			},
		}
		if errs := validateObjectAgainstCRD(t, byKind["Cluster"], droppedEtcd, oldCluster); len(errs) == 0 {
			t.Fatalf("expected dropping hostedCluster.etcd after binding to be rejected")
		}

		// DNSReservation: absent status allowed before allocation, rejected if removed after allocation.
		dnsNoStatus := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "DNSReservation",
			"metadata":   map[string]any{"name": "d1", "namespace": "account-123"},
		}
		if errs := validateObjectAgainstCRD(t, byKind["DNSReservation"], dnsNoStatus, nil); len(errs) > 0 {
			t.Fatalf("expected DNSReservation without status allowed on create, got %v", errs)
		}
		dnsAllocated := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "DNSReservation",
			"metadata":   map[string]any{"name": "d1", "namespace": "account-123"},
			"status":     map[string]any{"internalHostedClusterName": "hc-abc123"},
		}
		if errs := validateObjectAgainstCRD(t, byKind["DNSReservation"], dnsNoStatus, dnsAllocated); len(errs) == 0 {
			t.Fatalf("expected removing DNSReservation status after allocation to be rejected")
		}

		// NodePool: omitting nodePool.management is rejected so upgradeType lock cannot be bypassed.
		npNoMgmt := map[string]any{
			"apiVersion": "seaplane.io/v1alpha1",
			"kind":       "NodePool",
			"metadata":   map[string]any{"name": "demo.workers", "namespace": "account-123"},
			"spec":       map[string]any{"nodePool": map[string]any{}},
		}
		if errs := validateObjectAgainstCRD(t, byKind["NodePool"], npNoMgmt, nil); len(errs) == 0 {
			t.Fatalf("expected NodePool without nodePool.management to be rejected")
		}
	})
}
