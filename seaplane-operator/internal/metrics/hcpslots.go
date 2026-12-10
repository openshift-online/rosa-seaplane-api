package metrics

import (
	"context"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"sigs.k8s.io/controller-runtime/pkg/client"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

// hcpSlotNamespacePrefix mirrors the placement controller's claim namespace.
const hcpSlotNamespacePrefix = "hcp-slots-"

// collectTimeout bounds the database work a single scrape can do.
const collectTimeout = 10 * time.Second

// HCPSlotCollector reports HCP slot capacity per management cluster. Slot
// claims live in seaplane-db rather than any Kubernetes API, so capacity can
// only come from the allocator.
type HCPSlotCollector struct {
	client client.Client
	// slotCount is the number of slots on every management cluster.
	slotCount int

	total   *prometheus.Desc
	claimed *prometheus.Desc
}

// NewHCPSlotCollector registers a collector reporting slot capacity per
// management cluster.
func NewHCPSlotCollector(reg prometheus.Registerer, c client.Client, slotCount int) *HCPSlotCollector {
	col := &HCPSlotCollector{
		client:    c,
		slotCount: slotCount,
		total: prometheus.NewDesc(
			"seaplane_hcp_slots_total",
			"Number of HCP slots configured on a management cluster.",
			[]string{"management_cluster"}, nil,
		),
		claimed: prometheus.NewDesc(
			"seaplane_hcp_slots_claimed",
			"Number of HCP slots currently claimed on a management cluster.",
			[]string{"management_cluster"}, nil,
		),
	}
	reg.MustRegister(col)
	return col
}

func (c *HCPSlotCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.total
	ch <- c.claimed
}

func (c *HCPSlotCollector) Collect(ch chan<- prometheus.Metric) {
	ctx, cancel := context.WithTimeout(context.Background(), collectTimeout)
	defer cancel()

	counts, err := c.claimedPerManagementCluster(ctx)
	if err != nil {
		ch <- prometheus.NewInvalidMetric(c.claimed, err)
		return
	}

	for mc, claimed := range counts {
		ch <- prometheus.MustNewConstMetric(c.total, prometheus.GaugeValue, float64(c.slotCount), mc)
		ch <- prometheus.MustNewConstMetric(c.claimed, prometheus.GaugeValue, float64(claimed), mc)
	}
}

// claimedPerManagementCluster counts slot claims in each management cluster's
// claim namespace, including management clusters with none.
func (c *HCPSlotCollector) claimedPerManagementCluster(ctx context.Context) (map[string]int, error) {
	var mcs seaplanev1alpha1.ManagementClusterList
	if err := c.client.List(ctx, &mcs); err != nil {
		return nil, fmt.Errorf("list management clusters: %w", err)
	}

	counts := make(map[string]int, len(mcs.Items))
	for i := range mcs.Items {
		mc := mcs.Items[i].Name
		// Scoped per namespace: Index also holds DNS and OIDC claims.
		var claims seaplanev1alpha1.IndexList
		if err := c.client.List(ctx, &claims, client.InNamespace(hcpSlotNamespacePrefix+mc)); err != nil {
			return nil, fmt.Errorf("list HCP slot claims on %s: %w", mc, err)
		}
		counts[mc] = len(claims.Items)
	}
	return counts, nil
}
