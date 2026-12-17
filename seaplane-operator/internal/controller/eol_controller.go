package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type EOLNotification struct {
	Key, ClusterUID, Account, CurrentChannel, NextChannel string
	ScheduledAt, Deadline                                 time.Time
}

// Notify must deduplicate repeated delivery of the same key. The reconciler
// saves the receipt after delivery, so an optimistic update can require a retry.
type EOLNotifier interface {
	Notify(context.Context, EOLNotification) error
}

const eolMigrationBlocked = "EOLMigrationBlocked"

type EOLReconciler struct {
	Client          client.Client
	Notifier        EOLNotifier
	Clock           func() time.Time
	Interval        time.Duration
	NoticeLead      time.Duration
	MigrationWindow time.Duration
	CanUseChannel   func(context.Context, string, *api.Channel) (bool, error)
}

func (r *EOLReconciler) Start(ctx context.Context) error {
	runUpgradeReconciler(ctx, "eol", r.Interval, r.Reconcile)
	return nil
}

func (r *EOLReconciler) Reconcile(ctx context.Context) error {
	if r.Notifier == nil || r.NoticeLead <= 0 || r.MigrationWindow <= 0 {
		return fmt.Errorf("EOL requires a notifier, notice lead time, and migration window")
	}
	var regional api.ChannelList
	if err := r.Client.List(ctx, &regional, client.InNamespace(api.ChannelNamespace)); err != nil {
		return err
	}
	channels := make(map[string]*api.Channel, len(regional.Items))
	for i := range regional.Items {
		channel := &regional.Items[i]
		if channel.DeletionTimestamp.IsZero() {
			channels[channel.Name] = channel
		}
	}
	var fleet api.ClusterList
	if err := r.Client.List(ctx, &fleet); err != nil {
		return err
	}
	now := time.Now().UTC()
	if r.Clock != nil {
		now = r.Clock()
	}
	var reconcileErr error
	for i := range fleet.Items {
		cluster := &fleet.Items[i]
		if channel := channels[cluster.Spec.Channel]; channel != nil && channel.Spec.EOLDate != nil && cluster.DeletionTimestamp.IsZero() {
			if err := r.migrate(ctx, cluster, channel, channels, now); err != nil && !apierrors.IsConflict(err) {
				reconcileErr = errors.Join(reconcileErr, fmt.Errorf("EOL migration %s: %w", client.ObjectKeyFromObject(cluster), err))
			}
		}
	}
	return reconcileErr
}

func (r *EOLReconciler) migrate(ctx context.Context, cluster *api.Cluster, current *api.Channel, channels map[string]*api.Channel, now time.Time) error {
	group, major, minor, ok := api.ChannelMinor(current.Name)
	if !ok || cluster.UID == "" {
		return nil
	}
	if group == "eus" {
		minor++
	}
	destination := fmt.Sprintf("%s-%d.%d", group, major, minor+1)
	deadline := current.Spec.EOLDate.Time.UTC().Truncate(time.Second)
	scheduled := deadline.Add(-r.MigrationWindow)
	if now.Before(scheduled.Add(-r.NoticeLead)) {
		return nil
	}
	before := cluster.Status.DeepCopy()
	key := fmt.Sprintf("%s/%s/%s/%s", cluster.UID, current.Name, destination, deadline.Format(time.RFC3339))
	if cluster.Status.EOLNotice == nil || cluster.Status.EOLNotice.Key != key {
		cluster.Status.EOLNotice = &api.EOLNotice{Key: key}
	}
	notice := cluster.Status.EOLNotice
	var notifyErr error
	if !notice.Delivered {
		flip := scheduled
		delivery := now.Truncate(time.Second)
		if delivery.Before(now) {
			delivery = delivery.Add(time.Second)
		}
		if earliest := delivery.Add(r.NoticeLead); earliest.After(flip) {
			flip = earliest
		}
		notifyErr = r.Notifier.Notify(ctx, EOLNotification{
			Key: key, ClusterUID: string(cluster.UID), Account: cluster.Spec.AccountID, CurrentChannel: current.Name,
			NextChannel: destination, Deadline: deadline, ScheduledAt: flip,
		})
		if notifyErr == nil {
			notice.ScheduledAt = metav1.NewTime(flip)
			notice.Delivered = true
		}
	}
	reason := ""
	var moveErr error
	switch {
	case !notice.Delivered:
		if !now.Before(deadline.Add(-r.NoticeLead)) {
			reason = "NoticeUndelivered"
		}
	case now.Before(notice.ScheduledAt.Time):
		if notice.ScheduledAt.After(deadline) {
			reason = "NoticeDeliveredLate"
		}
	default:
		var eligible bool
		eligible, reason, moveErr = r.canFlip(ctx, cluster, current, channels, destination, now)
		if moveErr == nil && eligible {
			cluster.Spec.Channel = destination
			return r.Client.Update(ctx, cluster)
		}
	}
	if !now.Before(deadline) {
		reason = "DeadlinePassed"
	}
	condition := metav1.Condition{Type: eolMigrationBlocked, Status: metav1.ConditionTrue, Reason: reason, Message: current.Name}
	if reason == "" {
		condition.Status, condition.Reason = metav1.ConditionFalse, "OnSchedule"
	}
	meta.SetStatusCondition(&cluster.Status.Conditions, condition)
	if !reflect.DeepEqual(before, &cluster.Status) {
		return errors.Join(notifyErr, moveErr, r.Client.Status().Update(ctx, cluster))
	}
	return errors.Join(notifyErr, moveErr)
}

func (r *EOLReconciler) canFlip(ctx context.Context, cluster *api.Cluster, current *api.Channel, channels map[string]*api.Channel, destination string, now time.Time) (bool, string, error) {
	if cluster.Labels[api.PinVersionLabel] != "" {
		return false, "Pinned", nil
	}
	if cluster.Status.Upgrade != nil && cluster.Status.Upgrade.SoakedAt == nil {
		return false, "", nil
	}
	if !current.HasUsableDefault() {
		return false, "NoDefault", nil
	}
	running, err := version.ParseSemantic(cluster.Status.Version)
	defaultVersion, _ := version.ParseSemantic(current.Status.Default.Version)
	if err != nil {
		return false, "TargetUnavailable", nil
	}
	if running.LessThan(defaultVersion) {
		return false, "", nil
	}
	target := channels[destination]
	if !target.HasUsableDefault() || (target.Spec.InstallsClosedDate != nil && !now.Before(target.Spec.InstallsClosedDate.Time)) {
		return false, "TargetUnavailable", nil
	}
	if len(target.Spec.FeatureGates) != 0 || strings.HasPrefix(target.Name, "private-") {
		if r.CanUseChannel == nil {
			return false, "TargetUnavailable", nil
		}
		allowed, err := r.CanUseChannel(ctx, cluster.Spec.AccountID, target)
		if err != nil || !allowed {
			return false, "TargetUnavailable", err
		}
	}
	hops, intermediate, err := upgrades.ChannelHop(cluster.Status.Version, target.Name)
	if err != nil {
		return false, "TargetUnavailable", nil
	}
	if hops == 0 {
		return true, "", nil
	}
	var pools api.NodePoolList
	if err := r.Client.List(ctx, &pools, client.InNamespace(cluster.Namespace), client.MatchingLabels{api.ClusterUIDLabel: string(cluster.UID)}); err != nil {
		return false, "TargetUnavailable", err
	}
	if intermediate != "" {
		if err := upgrades.ValidateUpgradeLeg(channels[intermediate], nil, pools.Items, true); err != nil {
			return false, "TargetUnavailable", nil
		}
	}
	if err := upgrades.ValidateUpgradeLeg(target, nil, pools.Items, true); err != nil {
		return false, "TargetUnavailable", nil
	}
	return true, "", nil
}
