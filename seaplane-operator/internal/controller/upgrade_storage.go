package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Upgrade state uses two private namespaces on the regional Index store.
// Competing schedulers check each management cluster's capacity and reserve
// its slots in a single compare-and-swap document keyed by Cluster UID.
// Start history is a regional rollout ledger keyed by cluster UID. Its rows
// deliberately outlive Cluster deletion to preserve the SLO denominator (I7).
const upgradeReservationsAnnotation = "seaplane.io/upgrade-reservations"
const upgradeStartsNamespace = "seaplane-upgrade-starts"
const upgradeStartsAnnotation = "seaplane.io/upgrade-starts"

var upgradeCapacityKey = client.ObjectKey{Namespace: "seaplane-upgrades", Name: "regional-capacity"}

type upgradeStart struct {
	Channel string `json:"channel"`
	Version string `json:"version"`
}

func (r *UpgradeReconciler) retireReservation(ctx context.Context, uid string, intent api.ClusterUpgrade) error {
	if err := r.persistUpgradeStart(ctx, uid, intent); err != nil {
		return err
	}
	return r.release(ctx, uid, intent)
}

func (r *UpgradeReconciler) persistUpgradeStart(ctx context.Context, uid string, intent api.ClusterUpgrade) error {
	start := upgradeStart{Channel: intent.Channel, Version: intent.Target.Version}
	key := client.ObjectKey{Namespace: upgradeStartsNamespace, Name: uid}
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err)
	}, func() error {
		var history api.Index
		err := r.Client.Get(ctx, key, &history)
		if apierrors.IsNotFound(err) {
			history.ObjectMeta = metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name}
			if err := encodeUpgradeStarts(&history, []upgradeStart{start}); err != nil {
				return err
			}
			return r.Client.Create(ctx, &history)
		}
		if err != nil {
			return err
		}
		recorded, err := decodeUpgradeStarts(history)
		if err != nil || slices.Contains(recorded, start) {
			return err
		}
		if err := encodeUpgradeStarts(&history, append(recorded, start)); err != nil {
			return err
		}
		return r.Client.Update(ctx, &history)
	})
}

func decodeUpgradeStarts(row api.Index) ([]upgradeStart, error) {
	var entries []upgradeStart
	if err := json.Unmarshal([]byte(row.Annotations[upgradeStartsAnnotation]), &entries); err != nil {
		return nil, fmt.Errorf("decode upgrade starts for %s: %w", row.Name, err)
	}
	return entries, nil
}

func encodeUpgradeStarts(row *api.Index, entries []upgradeStart) error {
	data, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if row.Annotations == nil {
		row.Annotations = make(map[string]string)
	}
	row.Annotations[upgradeStartsAnnotation] = string(data)
	return nil
}

func sameUpgrade(a, b api.ClusterUpgrade) bool {
	return a.ManagementCluster == b.ManagementCluster && a.Target == b.Target &&
		a.Channel == b.Channel && a.PinVersion == b.PinVersion && a.TargetedAt.Equal(&b.TargetedAt)
}

func (r *UpgradeReconciler) replaceReservation(ctx context.Context, uid string, old, replacement api.ClusterUpgrade) (*api.ClusterUpgrade, error) {
	// A pin replaces the target in its original slot.
	replacement.ManagementCluster = old.ManagementCluster
	var result *api.ClusterUpgrade
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		index, claims, err := r.readCapacity(ctx)
		if err != nil {
			return err
		}
		if prior, ok := claims[uid]; !ok || !sameUpgrade(prior, old) {
			return nil
		}
		claims[uid] = replacement
		if err := r.writeCapacity(ctx, index, claims); err != nil {
			return err
		}
		result = &replacement
		return nil
	})
	return result, err
}

func (r *UpgradeReconciler) readCapacity(ctx context.Context) (*api.Index, map[string]api.ClusterUpgrade, error) {
	var index api.Index
	claims := make(map[string]api.ClusterUpgrade)
	if err := r.Client.Get(ctx, upgradeCapacityKey, &index); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, claims, nil
		}
		return nil, nil, fmt.Errorf("get regional upgrade capacity: %w", err)
	}
	if encoded := index.Annotations[upgradeReservationsAnnotation]; encoded != "" {
		if err := json.Unmarshal([]byte(encoded), &claims); err != nil {
			return nil, nil, fmt.Errorf("decode regional upgrade reservations: %w", err)
		}
		if claims == nil {
			return nil, nil, fmt.Errorf("decode regional upgrade reservations: expected an object, got null")
		}
	}
	return &index, claims, nil
}

func (r *UpgradeReconciler) reserve(ctx context.Context, uid string, intent api.ClusterUpgrade, limit int) (actual api.ClusterUpgrade, admitted bool, err error) {
	err = retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		index, claims, err := r.readCapacity(ctx)
		if err != nil {
			return err
		}
		if existing, ok := claims[uid]; ok {
			actual, admitted = existing, true
			return nil
		}
		used := 0
		for _, claim := range claims {
			if claim.ManagementCluster == intent.ManagementCluster {
				used++
			}
		}
		if used >= limit {
			return nil
		}
		claims[uid] = intent
		if err := r.writeCapacity(ctx, index, claims); err != nil {
			return err
		}
		actual, admitted = intent, true
		return nil
	})
	return actual, admitted, err
}

func (r *UpgradeReconciler) release(ctx context.Context, uid string, intent api.ClusterUpgrade) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		index, claims, err := r.readCapacity(ctx)
		if err != nil {
			return err
		}
		if existing, ok := claims[uid]; !ok || !sameUpgrade(existing, intent) {
			return nil
		}
		delete(claims, uid)
		return r.writeCapacity(ctx, index, claims)
	})
}

func (r *UpgradeReconciler) writeCapacity(ctx context.Context, index *api.Index, claims map[string]api.ClusterUpgrade) error {
	payload, err := json.Marshal(claims)
	if err != nil {
		return err
	}
	if index == nil {
		return r.Client.Create(ctx, &api.Index{ObjectMeta: metav1.ObjectMeta{
			Name: upgradeCapacityKey.Name, Namespace: upgradeCapacityKey.Namespace,
			Annotations: map[string]string{upgradeReservationsAnnotation: string(payload)},
		}})
	}
	if index.Annotations == nil {
		index.Annotations = make(map[string]string)
	}
	index.Annotations[upgradeReservationsAnnotation] = string(payload)
	return r.Client.Update(ctx, index)
}

// Reservations returns the persisted regional slot holders and their targets.
func (r *UpgradeReconciler) Reservations(ctx context.Context) (map[string]api.ClusterUpgrade, error) {
	_, claims, err := r.readCapacity(ctx)
	return claims, err
}
