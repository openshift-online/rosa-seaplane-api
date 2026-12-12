package controller

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const upgradeReservationsAnnotation = "seaplane.io/upgrade-reservations"
const upgradeStartsNamespace = "seaplane-upgrade-starts"
const upgradeStartsAnnotation = "seaplane.io/upgrade-starts"

var upgradeCapacityKey = client.ObjectKey{Namespace: "seaplane-upgrades", Name: "regional-capacity"}

// UpgradeReconciler schedules the regional fleet. Cluster reconciliation
// delivers the chosen image and reports HostedCluster completion.
type UpgradeReconciler struct {
	Client             client.Client
	Interval           time.Duration
	MaxConcurrent      int
	MinReady           time.Duration
	SuccessfulTimeout  time.Duration
	UnhealthyWarnAfter time.Duration
	Clock              func() time.Time
	Metrics            *UpgradeMetrics
}

func (r *UpgradeReconciler) Start(ctx context.Context) error {
	runUpgradeReconciler(ctx, "upgrade", r.Interval, r.Reconcile)
	return nil
}

func (r *UpgradeReconciler) Reconcile(ctx context.Context) error {
	var channels api.ChannelList
	if err := r.Client.List(ctx, &channels, client.InNamespace(api.ChannelNamespace)); err != nil {
		return fmt.Errorf("list channels: %w", err)
	}
	targets := make(map[string]*api.ChannelRelease, len(channels.Items))
	releases := api.RegionalChannelReleases(channels.Items)
	for _, channel := range channels.Items {
		if channel.HasUsableDefault() {
			targets[channel.Name] = channel.Status.Default
		}
	}
	_, reserved, err := r.readCapacity(ctx)
	if err != nil {
		return err
	}
	var fleet api.ClusterList
	if err := r.Client.List(ctx, &fleet); err != nil {
		return fmt.Errorf("list regional clusters: %w", err)
	}
	now := time.Now().UTC()
	if r.Clock != nil {
		now = r.Clock()
	}
	limit := max(r.MaxConcurrent, 1)
	reconcileErr := r.schedule(ctx, fleet.Items, targets, releases, reserved, limit, now)
	if r.Metrics != nil {
		var history api.IndexList
		if err := r.Client.List(ctx, &history, client.InNamespace(upgradeStartsNamespace)); err != nil {
			return errors.Join(reconcileErr, err)
		}
		archived := make(map[string]bool, len(history.Items))
		for _, row := range history.Items {
			archived[row.Name] = true
		}
		// Backfill starts written by older versions before their Cluster row
		// is deleted. The metric also reads the live snapshot on this pass.
		for _, cluster := range fleet.Items {
			uid := string(cluster.UID)
			if !archived[uid] && len(cluster.Status.UpgradeStarts) > 0 {
				reconcileErr = errors.Join(reconcileErr, r.persistUpgradeStarts(ctx, uid, cluster.Status.UpgradeStarts))
			}
		}
		warnAfter := r.UnhealthyWarnAfter
		if warnAfter <= 0 {
			warnAfter = 7 * 24 * time.Hour
		}
		r.Metrics.setUpgradeQueue(fleet.Items, now, warnAfter)
		if err := r.Metrics.setFleet(fleet.Items, channels.Items, targets, releases, history.Items, now, r.SuccessfulTimeout); err != nil {
			return errors.Join(reconcileErr, err)
		}
	}
	return reconcileErr
}

type upgradeCandidate struct {
	cluster  *api.Cluster
	target   api.ChannelRelease
	priority int
	pin      string
}

func (r *UpgradeReconciler) schedule(ctx context.Context, fleet []api.Cluster, targets map[string]*api.ChannelRelease, releases map[string]api.ChannelRelease, reserved map[string]api.ClusterUpgrade, limit int, now time.Time) error {
	var candidates []upgradeCandidate
	var reconcileErr error
	eusCompleted := 0
	for i := range fleet {
		cluster := &fleet[i]
		uid := string(cluster.UID)
		if intent, ok := reserved[uid]; ok {
			// Surviving reservations are handled before admitting new work.
			delete(reserved, uid)
			pin := cluster.Labels[api.PinVersionLabel]
			if pinned, ok := releases[pin]; ok && pin != "" && pin != intent.PinVersion && pinned != intent.Target {
				replacement := newUpgradeIntent(cluster, pinned, pin, now)
				actual, err := r.replaceReservation(ctx, uid, intent, replacement)
				if err != nil {
					reconcileErr = errors.Join(reconcileErr, err)
					continue
				}
				if actual == nil {
					continue
				}
				intent = *actual
			}
			if err := r.processReservation(ctx, cluster, intent, now); err != nil {
				if !apierrors.IsConflict(err) {
					reconcileErr = errors.Join(reconcileErr, fmt.Errorf("advance upgrade for %s: %w", client.ObjectKeyFromObject(cluster), err))
				}
				continue
			}
			// Give an EUS continuation first claim on its next pass.
			if !cluster.Spec.DisableUpgrades && cluster.Labels[api.PinVersionLabel] == "" &&
				completedEUSIntermediate(cluster) && automaticTargetIsNewer(cluster, immediateChannelTarget(cluster, targets)) &&
				healthyOnRunningRelease(cluster) {
				eusCompleted++
			}
			continue
		}
		if !cluster.DeletionTimestamp.IsZero() {
			continue
		}
		candidate, wait := nextUpgrade(cluster, targets, releases, now)
		if !reflect.DeepEqual(cluster.Status.UpgradeQueue, wait) {
			cluster.Status.UpgradeQueue = wait
			if err := r.Client.Status().Update(ctx, cluster); err != nil {
				if !apierrors.IsConflict(err) {
					reconcileErr = errors.Join(reconcileErr, err)
				}
				continue
			}
		}
		if candidate != nil {
			candidates = append(candidates, *candidate)
		}
	}
	for uid, intent := range reserved {
		start := api.UpgradeStart{Channel: intent.Channel, Version: intent.Target.Version}
		if err := r.persistUpgradeStarts(ctx, uid, []api.UpgradeStart{start}); err != nil {
			reconcileErr = errors.Join(reconcileErr, err)
			continue
		}
		if err := r.release(ctx, uid, intent); err != nil {
			reconcileErr = errors.Join(reconcileErr, err)
		}
	}
	slices.SortFunc(candidates, func(a, b upgradeCandidate) int {
		if order := cmp.Compare(b.priority, a.priority); order != 0 {
			return order
		}
		if waited := a.cluster.Status.UpgradeQueue.WaitingSince.Time.Compare(b.cluster.Status.UpgradeQueue.WaitingSince.Time); waited != 0 {
			return waited
		}
		return cmp.Compare(string(a.cluster.UID), string(b.cluster.UID))
	})
	for _, candidate := range candidates {
		capacity := limit
		if candidate.pin == "" {
			capacity -= eusCompleted
		}
		intent := newUpgradeIntent(candidate.cluster, candidate.target, candidate.pin, now)
		uid := string(candidate.cluster.UID)
		actual, admitted, err := r.reserve(ctx, uid, intent, capacity)
		if err != nil {
			return errors.Join(reconcileErr, err)
		}
		if !admitted {
			break
		}
		if err := r.processReservation(ctx, candidate.cluster, actual, now); err != nil && !apierrors.IsConflict(err) {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("target %s: %w", client.ObjectKeyFromObject(candidate.cluster), err))
		}
	}
	return reconcileErr
}

func newUpgradeIntent(cluster *api.Cluster, target api.ChannelRelease, pin string, now time.Time) api.ClusterUpgrade {
	return api.ClusterUpgrade{
		Target: target, Channel: cluster.Spec.Channel, PinVersion: pin,
		TargetedAt: metav1.NewTime(now.Truncate(time.Second)),
	}
}

func immediateChannelTarget(cluster *api.Cluster, targets map[string]*api.ChannelRelease) *api.ChannelRelease {
	_, intermediate, err := api.ChannelHop(cluster.Status.Version, cluster.Spec.Channel)
	if err != nil {
		return nil
	}
	if intermediate != "" {
		return targets[intermediate]
	}
	return targets[cluster.Spec.Channel]
}

func nextUpgrade(cluster *api.Cluster, targets map[string]*api.ChannelRelease, releases map[string]api.ChannelRelease, now time.Time) (*upgradeCandidate, *api.UpgradeQueue) {
	pin := cluster.Labels[api.PinVersionLabel]
	target := immediateChannelTarget(cluster, targets)
	priority := 0
	if pin != "" {
		release := releases[pin]
		if release.Image == "" || (cluster.Status.Version == "" && release.Image == cluster.Spec.HostedCluster.Release.Image) ||
			(cluster.Status.Version == release.Version && (cluster.Status.CompletedRelease == nil || cluster.Status.CompletedRelease.Image == release.Image)) {
			return nil, nil
		}
		target = &release
		priority = 2
	} else if cluster.Spec.DisableUpgrades || !automaticTargetIsNewer(cluster, target) {
		return nil, nil
	} else if completedEUSIntermediate(cluster) {
		priority = 1
	}

	wait := cluster.Status.UpgradeQueue.DeepCopy()
	if wait == nil || wait.Channel != cluster.Spec.Channel || wait.PinVersion != pin {
		wait = &api.UpgradeQueue{Channel: cluster.Spec.Channel, PinVersion: pin}
	}
	at := metav1.NewTime(now.Truncate(time.Second))
	if pin == "" && !healthyOnRunningRelease(cluster) {
		if wait.UnhealthySince == nil {
			wait.UnhealthySince = &at
		}
		wait.WaitingSince = nil
		return nil, wait
	}
	wait.UnhealthySince = nil
	if wait.WaitingSince == nil {
		wait.WaitingSince = &at
	}
	return &upgradeCandidate{cluster: cluster, target: *target, priority: priority, pin: pin}, wait
}

func automaticTargetIsNewer(cluster *api.Cluster, target *api.ChannelRelease) bool {
	if target == nil || target.Image == "" || cluster.Spec.HostedCluster.Release.Image == target.Image {
		return false
	}
	current, err := version.ParseSemantic(cluster.Status.Version)
	if err != nil {
		return false
	}
	next, err := version.ParseSemantic(target.Version)
	return err == nil && current.Major() == next.Major() && next.Minor() <= current.Minor()+1 && current.LessThan(next)
}

func healthyOnRunningRelease(cluster *api.Cluster) bool {
	completed := cluster.Status.CompletedRelease
	return completed != nil && completed.Image == cluster.Spec.HostedCluster.Release.Image &&
		completed.Version == cluster.Status.Version && completed.Healthy &&
		meta.IsStatusConditionTrue(cluster.Status.Conditions, "Available") &&
		!meta.IsStatusConditionTrue(cluster.Status.Conditions, "Degraded")
}

func completedEUSIntermediate(cluster *api.Cluster) bool {
	previous := cluster.Status.Upgrade
	if previous == nil || previous.SoakedAt == nil || previous.Channel != cluster.Spec.Channel || previous.Target.Version != cluster.Status.Version {
		return false
	}
	group, _, destination, valid := api.ChannelMinor(cluster.Spec.Channel)
	running, err := version.ParseSemantic(cluster.Status.Version)
	return valid && group == "eus" && err == nil && running.Minor() < uint(destination)
}

func (r *UpgradeReconciler) processReservation(ctx context.Context, cluster *api.Cluster, intent api.ClusterUpgrade, now time.Time) error {
	uid := string(cluster.UID)
	if !cluster.DeletionTimestamp.IsZero() {
		if err := r.persistUpgradeStarts(ctx, uid, cluster.Status.UpgradeStarts); err != nil {
			return err
		}
		return r.release(ctx, uid, intent)
	}
	upgrade := cluster.Status.Upgrade
	if upgrade == nil || !sameUpgrade(*upgrade, intent) {
		cluster.Status.Upgrade = &intent
		cluster.Status.UpgradeQueue = nil
		start := api.UpgradeStart{Channel: intent.Channel, Version: intent.Target.Version}
		if !slices.Contains(cluster.Status.UpgradeStarts, start) {
			cluster.Status.UpgradeStarts = append(cluster.Status.UpgradeStarts, start)
		}
		setReleaseCondition(&cluster.Status, api.TargetedForUpgrade, "ReleaseTargeted", intent.Target.Version, intent.TargetedAt)
		if err := r.Client.Status().Update(ctx, cluster); err != nil {
			return err
		}
		upgrade = cluster.Status.Upgrade
	}
	if err := r.persistUpgradeStarts(ctx, uid, cluster.Status.UpgradeStarts); err != nil {
		return err
	}
	if upgrade.SoakedAt != nil {
		return r.release(ctx, uid, intent)
	}
	if cluster.Spec.HostedCluster.Release.Image != upgrade.Target.Image {
		// A persisted reservation is sufficient to retry a delivery that
		// failed after the status write or an operator restart.
		cluster.Spec.HostedCluster.Release.Image = upgrade.Target.Image
		if err := r.Client.Update(ctx, cluster); err != nil {
			return err
		}
	}
	if observeUpgrade(&cluster.Status, now, r.MinReady) {
		if err := r.Client.Status().Update(ctx, cluster); err != nil {
			return err
		}
	}
	if cluster.Status.Upgrade.SoakedAt != nil {
		return r.release(ctx, uid, intent)
	}
	return nil
}

func observeUpgrade(status *api.ClusterStatus, now time.Time, minReady time.Duration) bool {
	upgrade := status.Upgrade
	observed := status.CompletedRelease
	// A pin may return to the exact payload the cluster never left. Its
	// current health is valid for the new attempt starting at TargetedAt.
	stillRunning := upgrade.PinVersion != "" && status.Version == upgrade.Target.Version
	if observed == nil || observed.ChannelRelease != upgrade.Target || !observed.Healthy || observed.CompletedAt == nil ||
		(observed.CompletedAt.Before(&upgrade.TargetedAt) && !stillRunning) {
		if upgrade.HealthySince == nil {
			return false
		}
		upgrade.HealthySince = nil
		upgrade.SoakInterrupted = true
		return true
	}
	healthyAt := observed.CompletedAt
	if observed.HealthySince != nil {
		healthyAt = observed.HealthySince
	}
	if healthyAt.Before(&upgrade.TargetedAt) {
		healthyAt = &upgrade.TargetedAt
	}
	changed := false
	if upgrade.SuccessfulAt == nil {
		upgrade.SuccessfulAt = healthyAt.DeepCopy()
		setReleaseCondition(status, api.UpgradeSuccessful, "ReleaseHealthy", upgrade.Target.Version, *upgrade.SuccessfulAt)
		changed = true
	}
	if upgrade.HealthySince == nil {
		// If a legacy report lacks a health transition after a loss,
		// count recovery from when it was observed.
		if upgrade.SoakInterrupted && observed.HealthySince == nil {
			healthyAt = &metav1.Time{Time: now}
		}
		upgrade.HealthySince = healthyAt.DeepCopy()
		changed = true
	} else if healthyAt.After(upgrade.HealthySince.Time) {
		upgrade.SoakInterrupted = true
		upgrade.HealthySince = healthyAt.DeepCopy()
		changed = true
	}
	if now.Sub(upgrade.HealthySince.Time) >= minReady {
		upgrade.SoakedAt = &metav1.Time{Time: upgrade.HealthySince.Add(minReady)}
		setReleaseCondition(status, api.UpgradeSuccessfulSoak, "ReleaseSoaked", upgrade.Target.Version, *upgrade.SoakedAt)
		changed = true
	}
	return changed
}

func setReleaseCondition(status *api.ClusterStatus, condition, reason, release string, at metav1.Time) {
	next := metav1.Condition{
		Type: condition, Status: metav1.ConditionTrue, Reason: reason, Message: release, LastTransitionTime: at,
	}
	if previous := meta.FindStatusCondition(status.Conditions, condition); previous != nil {
		*previous = next
	} else {
		status.Conditions = append(status.Conditions, next)
	}
}

// Keep one durable history per cluster UID, independently of the Cluster row.
func (r *UpgradeReconciler) persistUpgradeStarts(ctx context.Context, uid string, starts []api.UpgradeStart) error {
	if len(starts) == 0 {
		return nil
	}
	key := client.ObjectKey{Namespace: upgradeStartsNamespace, Name: uid}
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsAlreadyExists(err) || apierrors.IsConflict(err)
	}, func() error {
		var history api.Index
		err := r.Client.Get(ctx, key, &history)
		if err != nil && !apierrors.IsNotFound(err) {
			return err
		}
		if apierrors.IsNotFound(err) {
			data, err := json.Marshal(starts)
			if err != nil {
				return err
			}
			history.ObjectMeta = metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Annotations: map[string]string{upgradeStartsAnnotation: string(data)}}
			return r.Client.Create(ctx, &history)
		}
		var recorded []api.UpgradeStart
		if err := json.Unmarshal([]byte(history.Annotations[upgradeStartsAnnotation]), &recorded); err != nil {
			return err
		}
		size := len(recorded)
		for _, start := range starts {
			if !slices.Contains(recorded, start) {
				recorded = append(recorded, start)
			}
		}
		if len(recorded) == size {
			return nil
		}
		data, err := json.Marshal(recorded)
		if err != nil {
			return err
		}
		history.Annotations[upgradeStartsAnnotation] = string(data)
		return r.Client.Update(ctx, &history)
	})
}

func sameUpgrade(a, b api.ClusterUpgrade) bool {
	return a.Target == b.Target && a.Channel == b.Channel && a.PinVersion == b.PinVersion && a.TargetedAt.Equal(&b.TargetedAt)
}

func (r *UpgradeReconciler) replaceReservation(ctx context.Context, uid string, old, replacement api.ClusterUpgrade) (*api.ClusterUpgrade, error) {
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
		if len(claims) >= limit {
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
