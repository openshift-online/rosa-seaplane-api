package controller

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

const DefaultUnhealthyUpgradeWarnAfter = 7 * 24 * time.Hour

// UpgradeReconciler schedules the regional fleet. Cluster reconciliation
// delivers the chosen image and reports HostedCluster completion.
type UpgradeReconciler struct {
	Client             client.Client
	Interval           time.Duration
	MaxConcurrent      int // In-flight upgrades per management cluster, including soak.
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
	// Each pass needs the full region for queue ordering and orphan cleanup.
	// A shard-local list would retire claims held by clusters on other shards.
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
		warnAfter := r.UnhealthyWarnAfter
		if warnAfter <= 0 {
			warnAfter = DefaultUnhealthyUpgradeWarnAfter
		}
		r.Metrics.setUpgradeQueue(fleet.Items, now, warnAfter)
		r.Metrics.setFleet(fleet.Items, channels.Items, targets, releases, now, r.SuccessfulTimeout)
		var history api.IndexList
		if err := r.Client.List(ctx, &history, client.InNamespace(upgradeStartsNamespace)); err != nil {
			return errors.Join(reconcileErr, err)
		}
		return errors.Join(reconcileErr, r.Metrics.setStartCounts(history.Items))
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
	blocked := make(map[string]bool)
	for i := range fleet {
		cluster := &fleet[i]
		if !cluster.DeletionTimestamp.IsZero() {
			continue
		}
		uid := string(cluster.UID)
		if intent, held := reserved[uid]; held {
			delete(reserved, uid)
			queueNextLeg, err := r.advanceReservation(ctx, cluster, intent, releases, now)
			if err != nil {
				reconcileErr = errors.Join(reconcileErr, err)
			}
			if !queueNextLeg {
				continue
			}
		}
		candidate, wait := nextUpgrade(cluster, targets, releases, now)
		if err := r.updateQueue(ctx, cluster, wait); err != nil {
			// A failed queue write must not let an ordinary upgrade jump a pin or EUS continuation.
			if candidate != nil && candidate.priority > 0 {
				blocked[cluster.Status.PlacementRef.ManagementCluster] = true
			}
			if !apierrors.IsConflict(err) {
				reconcileErr = errors.Join(reconcileErr, err)
			}
			continue
		}
		if candidate != nil {
			candidates = append(candidates, *candidate)
		}
	}
	// Only deleted or deleting clusters still have reservations in the map.
	for uid, intent := range reserved {
		reconcileErr = errors.Join(reconcileErr, r.retireReservation(ctx, uid, intent))
	}
	return errors.Join(reconcileErr, r.admitCandidates(ctx, candidates, blocked, limit, now))
}

func (r *UpgradeReconciler) advanceReservation(ctx context.Context, cluster *api.Cluster, intent api.ClusterUpgrade, releases map[string]api.ChannelRelease, now time.Time) (bool, error) {
	uid := string(cluster.UID)
	// Legacy clusters can carry pin labels written outside the API. Retire
	// undelivered claims, but finish observing any already delivered image.
	if cluster.Spec.Channel == "" && cluster.Spec.HostedCluster.Release.Image != intent.Target.Image {
		return false, r.retireReservation(ctx, uid, intent)
	}
	pin := cluster.Labels[api.PinVersionLabel]
	// Conflicting channel images leave the version in the catalog with an empty image.
	if pinned := releases[pin]; cluster.Spec.Channel != "" && pin != "" && pinned.Image != "" && pin != intent.PinVersion && pinned != intent.Target {
		// Record the original admission even if delivery was interrupted.
		if err := r.persistUpgradeStart(ctx, uid, intent); err != nil {
			return false, err
		}
		actual, err := r.replaceReservation(ctx, uid, intent, newUpgradeIntent(cluster, pinned, pin, now))
		if err != nil || actual == nil {
			return false, err
		}
		intent = *actual
	}
	if err := r.processReservation(ctx, cluster, intent, now); err != nil {
		if apierrors.IsConflict(err) {
			return false, nil
		}
		return false, fmt.Errorf("advance upgrade for %s: %w", client.ObjectKeyFromObject(cluster), err)
	}
	// A soaked EUS leg releases its reservation and joins the same priority
	// queue as already-waiting continuations and pins.
	return completedEUSIntermediate(cluster), nil
}

func (r *UpgradeReconciler) updateQueue(ctx context.Context, cluster *api.Cluster, wait *api.UpgradeQueue) error {
	if reflect.DeepEqual(cluster.Status.UpgradeQueue, wait) {
		return nil
	}
	next := cluster.Status.DeepCopy()
	next.UpgradeQueue = wait
	return r.saveUpgradeStatus(ctx, cluster, next)
}

// Metrics use the scheduler's fleet snapshot. Publish a change to that
// snapshot only after the status write succeeds.
func (r *UpgradeReconciler) saveUpgradeStatus(ctx context.Context, cluster *api.Cluster, status *api.ClusterStatus) error {
	next := *cluster
	next.Status = *status
	if err := r.Client.Status().Update(ctx, &next); err != nil {
		return err
	}
	*cluster = next
	return nil
}

func (r *UpgradeReconciler) admitCandidates(ctx context.Context, candidates []upgradeCandidate, blocked map[string]bool, limit int, now time.Time) error {
	slices.SortFunc(candidates, func(a, b upgradeCandidate) int {
		if order := cmp.Compare(b.priority, a.priority); order != 0 {
			return order
		}
		if waited := a.cluster.Status.UpgradeQueue.WaitingSince.Compare(b.cluster.Status.UpgradeQueue.WaitingSince.Time); waited != 0 {
			return waited
		}
		return cmp.Compare(string(a.cluster.UID), string(b.cluster.UID))
	})
	var reconcileErr error
	for _, candidate := range candidates {
		mc := candidate.cluster.Status.PlacementRef.ManagementCluster
		if blocked[mc] {
			continue
		}
		if err := r.checkCandidateSkew(ctx, candidate); err != nil {
			if errors.Is(err, upgrades.ErrUpgradeLegWorkerSkew) {
				logf.FromContext(ctx).V(1).Info("Minor upgrade waiting for compatible node pools", "cluster", client.ObjectKeyFromObject(candidate.cluster), "reason", err.Error())
			} else {
				reconcileErr = errors.Join(reconcileErr, err)
			}
			continue
		}
		intent := newUpgradeIntent(candidate.cluster, candidate.target, candidate.pin, now)
		actual, admitted, err := r.reserve(ctx, string(candidate.cluster.UID), intent, limit)
		if err != nil {
			return errors.Join(reconcileErr, err)
		}
		if !admitted {
			blocked[mc] = true
			continue
		}
		if err := r.processReservation(ctx, candidate.cluster, actual, now); err != nil && !apierrors.IsConflict(err) {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("target %s: %w", client.ObjectKeyFromObject(candidate.cluster), err))
		}
	}
	return reconcileErr
}

func (r *UpgradeReconciler) checkCandidateSkew(ctx context.Context, candidate upgradeCandidate) error {
	if candidate.pin != "" {
		return nil
	}
	cluster := candidate.cluster
	hops, intermediate, err := upgrades.ChannelHop(cluster.Status.Version, cluster.Spec.Channel)
	if err != nil || hops == 0 {
		return err
	}
	leg := cmp.Or(intermediate, cluster.Spec.Channel)
	var pools api.NodePoolList
	if err := r.Client.List(ctx, &pools, client.InNamespace(cluster.Namespace), client.MatchingLabels{api.ClusterUIDLabel: string(cluster.UID)}); err != nil {
		return fmt.Errorf("list node pools before targeting %s: %w", client.ObjectKeyFromObject(cluster), err)
	}
	return upgrades.ValidateUpgradeSkew(leg, pools.Items)
}

func newUpgradeIntent(cluster *api.Cluster, target api.ChannelRelease, pin string, now time.Time) api.ClusterUpgrade {
	intent := api.ClusterUpgrade{
		Target: target, Channel: cluster.Spec.Channel, PinVersion: pin,
		TargetedAt: metav1.NewTime(now.Truncate(time.Second)),
	}
	if placement := cluster.Status.PlacementRef; placement != nil {
		intent.ManagementCluster = placement.ManagementCluster
	}
	return intent
}

func immediateChannelTarget(cluster *api.Cluster, targets map[string]*api.ChannelRelease) *api.ChannelRelease {
	if targets[cluster.Spec.Channel] == nil {
		return nil
	}
	_, intermediate, err := upgrades.ChannelHop(cluster.Status.Version, cluster.Spec.Channel)
	if err != nil {
		return nil
	}
	return targets[cmp.Or(intermediate, cluster.Spec.Channel)]
}

func pinSatisfied(cluster *api.Cluster, pin api.ChannelRelease) bool {
	// During a manual rollout even the last completion can still match
	// the pin while the desired image is moving away from it.
	if cluster.Spec.HostedCluster.Release.Image != pin.Image {
		return false
	}
	if cluster.Status.Version == "" {
		return true
	}
	completed := cluster.Status.CompletedRelease
	return cluster.Status.Version == pin.Version && (completed == nil || completed.Image == pin.Image)
}

func nextUpgrade(cluster *api.Cluster, targets map[string]*api.ChannelRelease, releases map[string]api.ChannelRelease, now time.Time) (*upgradeCandidate, *api.UpgradeQueue) {
	if placement := cluster.Status.PlacementRef; cluster.Spec.Channel == "" || placement == nil || placement.ManagementCluster == "" {
		return nil, nil
	}
	pin := cluster.Labels[api.PinVersionLabel]
	target := immediateChannelTarget(cluster, targets)
	priority := 0
	if pin != "" {
		release := releases[pin]
		if release.Image == "" || pinSatisfied(cluster, release) {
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
	return valid && group == "eus" && err == nil && running.Minor()+1 == uint(destination)
}

func (r *UpgradeReconciler) processReservation(ctx context.Context, cluster *api.Cluster, intent api.ClusterUpgrade, now time.Time) error {
	uid := string(cluster.UID)
	// Recheck after reading the Cluster. A concurrent scheduler may have
	// replaced the claim before we took the Cluster's resource version.
	_, claims, err := r.readCapacity(ctx)
	if err != nil {
		return err
	}
	if active, present := claims[uid]; !present || !sameUpgrade(active, intent) {
		return apierrors.NewConflict(api.GroupVersion.WithResource("clusters").GroupResource(), cluster.Name, fmt.Errorf("upgrade reservation changed"))
	}
	if err := r.persistUpgradeStart(ctx, uid, intent); err != nil {
		return err
	}
	upgrade := cluster.Status.Upgrade
	if upgrade == nil || !sameUpgrade(*upgrade, intent) {
		next := cluster.Status.DeepCopy()
		next.Upgrade = &intent
		next.UpgradeQueue = nil
		setReleaseCondition(next, api.TargetedForUpgrade, "ReleaseTargeted", intent.Target.Version, intent.TargetedAt)
		if err := r.saveUpgradeStatus(ctx, cluster, next); err != nil {
			return err
		}
		upgrade = cluster.Status.Upgrade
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
	next := cluster.Status.DeepCopy()
	if observeUpgrade(next, cluster.Generation, now, r.MinReady) {
		if err := r.saveUpgradeStatus(ctx, cluster, next); err != nil {
			return err
		}
	}
	if cluster.Status.Upgrade.SoakedAt != nil {
		return r.release(ctx, uid, intent)
	}
	return nil
}

func observeUpgrade(status *api.ClusterStatus, clusterGeneration int64, now time.Time, minReady time.Duration) bool {
	upgrade := status.Upgrade
	observed := status.CompletedRelease
	// A pin may return to a release that never stopped running. Reuse its
	// completion only after kube-applier confirms the new desired spec.
	reconfirmed := upgrade.PinVersion != "" && status.Version == upgrade.Target.Version && observed != nil &&
		clusterGeneration > 0 && observed.AppliedClusterGeneration == clusterGeneration
	if observed == nil || observed.ChannelRelease != upgrade.Target || !observed.Healthy || observed.CompletedAt == nil || observed.HealthySince == nil ||
		(observed.CompletedAt.Before(&upgrade.TargetedAt) && !reconfirmed) {
		if upgrade.HealthySince == nil {
			return false
		}
		upgrade.HealthySince = nil
		upgrade.SoakInterrupted = true
		return true
	}
	healthyAt := observed.HealthySince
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
