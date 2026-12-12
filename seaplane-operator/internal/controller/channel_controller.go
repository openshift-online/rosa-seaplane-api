package controller

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
)

// ChannelReconciler publishes the release streams for this regional database.
type ChannelReconciler struct {
	Client   client.Client
	Interval time.Duration
	Channels []api.Channel
	Catalog  *ReleaseCatalog
	Clock    func() time.Time
}

func (r *ChannelReconciler) Start(ctx context.Context) error {
	runUpgradeReconciler(ctx, "channel", r.Interval, r.Reconcile)
	return nil
}

func (r *ChannelReconciler) Reconcile(ctx context.Context) error {
	now := time.Now()
	if r.Clock != nil {
		now = r.Clock()
	}
	desiredByName := make(map[string]*api.Channel, len(r.Channels))
	for i := range r.Channels {
		desiredByName[r.Channels[i].Name] = &r.Channels[i]
	}
	var sourceErr error
	if r.Catalog != nil {
		var published api.ChannelList
		if err := r.Client.List(ctx, &published, client.InNamespace(api.ChannelNamespace)); err != nil {
			return err
		}
		discovered, err := r.Catalog.Channels(ctx, now, published.Items)
		sourceErr = err
		for i := range discovered {
			desiredByName[discovered[i].Name] = &discovered[i]
		}
		for i := range published.Items {
			channel := &published.Items[i]
			if desiredByName[channel.Name] == nil && channel.Labels[channelCatalogLabel] == "true" {
				// Withhold the default until GitOps permits the stream again.
				if err == nil {
					channel.Status.Default = nil
				}
				desiredByName[channel.Name] = channel
			}
		}
		if err != nil {
			for _, name := range r.Catalog.config.DiscoveryChannels {
				if desiredByName[name] == nil {
					if rule := r.Catalog.rule(name); rule != nil {
						desiredByName[name] = &api.Channel{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{channelCatalogLabel: "true"}}, Spec: rule.ChannelSpec}
					}
				}
			}
		}
	}
	reconcileErr := sourceErr
	for _, desired := range desiredByName {
		if err := r.publish(ctx, desired, sourceErr != nil, now); err != nil {
			reconcileErr = errors.Join(reconcileErr, fmt.Errorf("publish channel %s: %w", desired.Name, err))
		}
	}
	return reconcileErr
}

func (r *ChannelReconciler) publish(ctx context.Context, desired *api.Channel, sourceUnavailable bool, now time.Time) error {
	return retry.OnError(retry.DefaultRetry, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		key := api.ChannelKey(desired.Name)
		var current api.Channel
		if err := r.Client.Get(ctx, key, &current); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			current = api.Channel{ObjectMeta: metav1.ObjectMeta{Namespace: key.Namespace, Name: key.Name, Labels: desired.Labels}, Spec: desired.Spec}
			if err := r.Client.Create(ctx, &current); err != nil {
				return err
			}
		}
		if !current.DeletionTimestamp.IsZero() {
			return nil
		}
		if !reflect.DeepEqual(current.Spec, desired.Spec) || current.Labels[channelCatalogLabel] != desired.Labels[channelCatalogLabel] {
			current.Spec = desired.Spec
			if desired.Labels[channelCatalogLabel] == "" {
				delete(current.Labels, channelCatalogLabel)
			} else {
				if current.Labels == nil {
					current.Labels = make(map[string]string)
				}
				current.Labels[channelCatalogLabel] = desired.Labels[channelCatalogLabel]
			}
			if err := r.Client.Update(ctx, &current); err != nil {
				return err
			}
		}
		status := *desired.Status.DeepCopy()
		if sourceUnavailable && desired.Labels[channelCatalogLabel] == "true" {
			status = *current.Status.DeepCopy()
		}
		status.Conditions = append([]metav1.Condition(nil), current.Status.Conditions...)
		if desired.Labels[channelCatalogLabel] == "true" {
			catalogReady := metav1.Condition{Type: api.ChannelCatalogReady, Status: metav1.ConditionTrue, Reason: "SourcesReadable"}
			if sourceUnavailable {
				catalogReady.Status, catalogReady.Reason = metav1.ConditionFalse, "SourceUnreadable"
			}
			meta.SetStatusCondition(&status.Conditions, catalogReady)
		}
		selectable := metav1.Condition{Type: api.ChannelSelectable, Status: metav1.ConditionTrue, Reason: "DefaultAvailable"}
		if status.Default == nil {
			selectable.Status, selectable.Reason = metav1.ConditionFalse, "NoDefault"
		} else if current.Spec.InstallsClosedDate != nil && !now.Before(current.Spec.InstallsClosedDate.Time) {
			selectable.Status, selectable.Reason = metav1.ConditionFalse, "InstallsClosed"
		}
		meta.SetStatusCondition(&status.Conditions, selectable)
		if reflect.DeepEqual(current.Status, status) {
			return nil
		}
		current.Status = status
		return r.Client.Status().Update(ctx, &current)
	})
}

func runUpgradeReconciler(ctx context.Context, controller string, interval time.Duration, reconcile func(context.Context) error) {
	if interval <= 0 {
		interval = 10 * time.Minute
	}
	log := logf.FromContext(ctx).WithName(controller)
	wait.UntilWithContext(ctx, func(ctx context.Context) {
		if err := reconcile(ctx); err != nil && ctx.Err() == nil {
			log.Error(err, "regional reconcile failed")
		}
	}, interval)
}
