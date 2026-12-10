package metrics

import (
	"fmt"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

func managementCluster(name string) *seaplanev1alpha1.ManagementCluster {
	return &seaplanev1alpha1.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: name}}
}

func slotClaim(mc, slot string) *seaplanev1alpha1.Index {
	return &seaplanev1alpha1.Index{
		ObjectMeta: metav1.ObjectMeta{Name: slot, Namespace: hcpSlotNamespacePrefix + mc},
	}
}

// gaugesByMC gathers one metric family and returns its values keyed by the
// management_cluster label.
func gaugesByMC(t *testing.T, reg *prometheus.Registry, name string) map[string]float64 {
	t.Helper()

	families, err := reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	got := map[string]float64{}
	for _, f := range families {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			for _, l := range m.GetLabel() {
				if l.GetName() == "management_cluster" {
					got[l.GetValue()] = m.GetGauge().GetValue()
				}
			}
		}
	}
	return got
}

func TestHCPSlotCollector(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		objects     []client.Object
		wantClaimed map[string]float64
		wantTotal   map[string]float64
	}{
		{
			// A management cluster with no claims must still report, otherwise
			// a completely free MC disappears from capacity queries.
			name:        "management cluster with no claims reports zero",
			objects:     []client.Object{managementCluster("mc-01")},
			wantClaimed: map[string]float64{"mc-01": 0},
			wantTotal:   map[string]float64{"mc-01": 3},
		},
		{
			name: "claims are counted per management cluster",
			objects: []client.Object{
				managementCluster("mc-01"),
				managementCluster("mc-02"),
				slotClaim("mc-01", "01"),
				slotClaim("mc-01", "02"),
				slotClaim("mc-02", "01"),
			},
			wantClaimed: map[string]float64{"mc-01": 2, "mc-02": 1},
			wantTotal:   map[string]float64{"mc-01": 3, "mc-02": 3},
		},
		{
			// Index also backs DNS reservation and OIDC config claims; only the
			// hcp-slots-<mc> namespaces count toward slot capacity.
			name: "indexes outside the slot namespaces are ignored",
			objects: []client.Object{
				managementCluster("mc-01"),
				slotClaim("mc-01", "01"),
				&seaplanev1alpha1.Index{
					ObjectMeta: metav1.ObjectMeta{Name: "some-prefix", Namespace: "account-123"},
				},
			},
			wantClaimed: map[string]float64{"mc-01": 1},
			wantTotal:   map[string]float64{"mc-01": 3},
		},
		{
			name:        "no management clusters reports nothing",
			objects:     nil,
			wantClaimed: map[string]float64{},
			wantTotal:   map[string]float64{},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			scheme := runtime.NewScheme()
			if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
				t.Fatalf("add to scheme: %v", err)
			}
			c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objects...).Build()

			reg := prometheus.NewRegistry()
			NewHCPSlotCollector(reg, c, 3)

			for metric, want := range map[string]map[string]float64{
				"seaplane_hcp_slots_claimed": tc.wantClaimed,
				"seaplane_hcp_slots_total":   tc.wantTotal,
			} {
				got := gaugesByMC(t, reg, metric)
				if fmt.Sprint(got) != fmt.Sprint(want) {
					t.Errorf("%s = %v, want %v", metric, got, want)
				}
			}
		})
	}
}
