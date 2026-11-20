package controller

import (
	"context"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/render"
)

// An HCP slot claim is an Index named after the zero-padded slot number (e.g. "07") in hcp-slots-<mc>,
// labeled with the Cluster UID; the primary key admits one claim per slot.
const (
	hcpSlotNamespacePrefix = "hcp-slots-"
	// hcpSlotFinalizer on a Placement releases its slot claim on deletion.
	hcpSlotFinalizer = "seaplane.io/hcp-slot"
)

func hcpSlotNamespace(managementCluster string) string {
	return hcpSlotNamespacePrefix + managementCluster
}

// parseHCPSlotClaim is the inverse of hcpSlotNamespace and render.HCPSlotName.
// ok is false for an Index that isn't an HCP slot claim.
func parseHCPSlotClaim(claim *seaplanev1alpha1.Index) (hcpSlot, bool) {
	mc, isSlotClaim := strings.CutPrefix(claim.Namespace, hcpSlotNamespacePrefix)
	slot, validSlot := parseHCPSlot(claim.Name)
	return hcpSlot{MC: mc, Slot: slot}, isSlotClaim && validSlot
}

// hcpSlot is one HCP slot on one management cluster.
type hcpSlot struct {
	MC   string
	Slot int32
}

// claimSlot returns the slot the Cluster already holds on any management cluster,
// else claims one on the first management cluster with a free slot.
// ok is false when every management cluster is full.
func (r *PlacementReconciler) claimSlot(ctx context.Context, cluster *seaplanev1alpha1.Cluster) (hcpSlot, bool, error) {
	if held, ok, err := r.heldHCPSlot(ctx, cluster.UID); err != nil || ok {
		return held, ok, err
	}

	var list seaplanev1alpha1.ManagementClusterList
	if err := r.List(ctx, &list); err != nil {
		return hcpSlot{}, false, fmt.Errorf("list management clusters: %w", err)
	}
	found := false
	for i := range list.Items {
		mc := list.Items[i].Name
		// Skip fake MCs created by e2e tests.
		if strings.HasPrefix(mc, "test-mc") {
			continue
		}
		found = true
		slot, ok, err := r.claimHCPSlot(ctx, cluster, mc)
		if err != nil {
			return hcpSlot{}, false, err
		}
		if ok {
			return hcpSlot{MC: mc, Slot: slot}, true, nil
		}
	}
	if !found {
		return hcpSlot{}, false, fmt.Errorf("no management clusters configured")
	}
	return hcpSlot{}, false, nil
}

// heldHCPSlot returns a slot claim the Cluster already holds, e.g. from a placement
// interrupted before its Placement was written. ok is false when it holds none.
// Any held claim will do: if racing attempts pick different ones, the one that
// loses the Placement create releases its pick.
func (r *PlacementReconciler) heldHCPSlot(ctx context.Context, clusterUID types.UID) (hcpSlot, bool, error) {
	var claims seaplanev1alpha1.IndexList
	if err := r.List(ctx, &claims, client.MatchingLabels{ownerUIDLabel: string(clusterUID)}); err != nil {
		return hcpSlot{}, false, fmt.Errorf("list HCP slot claims of Cluster UID %s: %w", clusterUID, err)
	}
	for i := range claims.Items {
		if slot, ok := parseHCPSlotClaim(&claims.Items[i]); ok {
			return slot, true, nil
		}
	}
	return hcpSlot{}, false, nil
}

// hcpSlotScanOrder rotates the free slots to start at one picked by the Cluster UID.
// Concurrent placements then spread evenly over the free slots, however few are
// left or wherever they sit, instead of all racing for the same one.
func hcpSlotScanOrder(clusterUID types.UID, free []int32) []int32 {
	if len(free) == 0 {
		return nil
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(clusterUID))
	start := int(h.Sum32() % uint32(len(free)))
	return slices.Concat(free[start:], free[:start])
}

// claimHCPSlot claims a free slot on mc, trying them in hcpSlotScanOrder.
// ok is false when mc is full.
func (r *PlacementReconciler) claimHCPSlot(ctx context.Context, cluster *seaplanev1alpha1.Cluster, mc string) (int32, bool, error) {
	namespace := hcpSlotNamespace(mc)
	var claims seaplanev1alpha1.IndexList
	if err := r.List(ctx, &claims, client.InNamespace(namespace)); err != nil {
		return 0, false, fmt.Errorf("list HCP slot claims on %s: %w", mc, err)
	}
	taken := make(map[string]bool, len(claims.Items))
	for i := range claims.Items {
		claim := &claims.Items[i]
		// A racing attempt for this Cluster claimed here since heldHCPSlot ran.
		if claim.Labels[ownerUIDLabel] == string(cluster.UID) {
			if slot, ok := parseHCPSlot(claim.Name); ok {
				return slot, true, nil
			}
		}
		taken[claim.Name] = true
	}

	var free []int32
	for slot := int32(1); slot <= int32(r.HCPSlotCount); slot++ {
		if !taken[render.HCPSlotName(slot)] {
			free = append(free, slot)
		}
	}

	for _, slot := range hcpSlotScanOrder(cluster.UID, free) {
		name := render.HCPSlotName(slot)
		claim := &seaplanev1alpha1.Index{
			ObjectMeta: metav1.ObjectMeta{
				Name:      name,
				Namespace: namespace,
				Labels:    map[string]string{ownerUIDLabel: string(cluster.UID)},
			},
		}
		if err := r.Create(ctx, claim); err != nil {
			if !apierrors.IsAlreadyExists(err) {
				return 0, false, fmt.Errorf("claim HCP slot %s on %s: %w", name, mc, err)
			}
			// Taken since the list; keep it if a racing attempt for this Cluster took it.
			var existing seaplanev1alpha1.Index
			if err := r.Get(ctx, client.ObjectKeyFromObject(claim), &existing); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				return 0, false, fmt.Errorf("get HCP slot claim %s on %s: %w", name, mc, err)
			}
			if existing.Labels[ownerUIDLabel] == string(cluster.UID) {
				return slot, true, nil
			}
			continue
		}
		return slot, true, nil
	}
	return 0, false, nil
}

// releaseHCPSlot deletes the claim on (mc, slot) if ownerUID still holds it.
func (r *PlacementReconciler) releaseHCPSlot(ctx context.Context, mc string, slot int32, ownerUID types.UID) error {
	if mc == "" || slot < 1 || ownerUID == "" {
		return nil
	}
	var claim seaplanev1alpha1.Index
	key := types.NamespacedName{Namespace: hcpSlotNamespace(mc), Name: render.HCPSlotName(slot)}
	if err := r.Get(ctx, key, &claim); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get HCP slot claim %s: %w", key, err)
	}
	if claim.Labels[ownerUIDLabel] != string(ownerUID) {
		return nil
	}
	// Delete carries the read uid and resourceVersion, so a re-claimed slot gets Conflict.
	if err := r.Delete(ctx, &claim); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("release HCP slot claim %s: %w", key, err)
	}
	return nil
}

// parseHCPSlot parses a claim name like "07". ok is false for anything that isn't a
// two-digit slot number from 01 to 99.
func parseHCPSlot(name string) (int32, bool) {
	if len(name) != 2 || strings.TrimLeft(name, "0123456789") != "" {
		return 0, false
	}
	slot, err := strconv.ParseInt(name, 10, 32)
	if err != nil || slot < 1 {
		return 0, false
	}
	return int32(slot), true
}
