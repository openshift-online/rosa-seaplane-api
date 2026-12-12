package handlers

import (
	"context"
	"net/http"
	"strings"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
)

const clusterUpgradeTestControls = "ClusterUpgradeTestControls"

func (h *ClusterHandler) ListChannels(w http.ResponseWriter, r *http.Request) {
	r, finish := withAuthzOutcome(r)
	defer finish()
	ctx := r.Context()
	account := middleware.GetAccountID(ctx)
	prepared, outcome := authorizeCollection(w, r, h.authorizer, h.logger, authz.ListClusters, authz.Resource{
		Kind: authz.Collection, CollectionKind: authz.Cluster, AccountID: account,
	})
	if prepared == nil {
		return
	}
	gates, err := h.gateResolver.Resolve(ctx, account)
	if err != nil {
		h.logger.Error("resolve channel entitlements", "error", err)
		outcome.Finish(authz.OutcomeError, authz.StageResourceLoading)
		writeAPIError(w, ErrClusterList, h.logger)
		return
	}
	channels, err := h.db.ListChannels(ctx)
	if err != nil {
		h.logger.Error("list regional channels", "error", err)
		outcome.Finish(authz.OutcomeError, authz.StageResourceLoading)
		writeAPIError(w, ErrClusterList, h.logger)
		return
	}
	items := make([]public.ChannelSummary, 0, len(channels))
	for i := range channels {
		channel := &channels[i]
		if channel.HasUsableDefault() && channelSelectable(channel, gates, time.Now()) {
			items = append(items, public.ChannelSummary{
				Name:    channel.Name,
				Default: &public.ChannelRelease{Version: channel.Status.Default.Version, Image: channel.Status.Default.Image},
			})
		}
	}
	if err := api.Write(w, http.StatusOK, public.ChannelListing{Items: items}); err != nil {
		h.logger.Error("write channels response", "error", err)
	}
	outcome.Finish(authz.OutcomeAllow, authz.StageNone)
}

func channelSelectable(channel *v1.Channel, gates validation.FeatureGateContext, now time.Time) bool {
	if !channel.DeletionTimestamp.IsZero() || (channel.Spec.InstallsClosedDate != nil && !now.Before(channel.Spec.InstallsClosedDate.Time)) {
		return false
	}
	if strings.HasPrefix(channel.Name, "private-") && !gates.IsGateEnabled("PrivateUpgradeChannels") {
		return false
	}
	for _, gate := range channel.Spec.FeatureGates {
		if !gates.IsGateEnabled(gate) {
			return false
		}
	}
	return true
}

func channelInputError(field, reason string) *APIError {
	apiErr := ErrClusterValidation.WithErrors(validation.ValidationErrors{&validation.ValidationError{Field: field, Reason: reason}})
	return &apiErr
}

func (h *ClusterHandler) selectableChannel(ctx context.Context, name string, gates validation.FeatureGateContext) (*v1.Channel, *APIError) {
	channel, err := h.db.GetChannel(ctx, name)
	if seaplanedb.IsNotFound(err) || (err == nil && !channelSelectable(channel, gates, time.Now())) {
		return nil, channelInputError("spec.channel", "channel is unavailable")
	}
	if err != nil {
		h.logger.Error("get regional channel", "error", err)
		return nil, &ErrClusterUpdateFailed
	}
	return channel, nil
}

func (h *ClusterHandler) resolveInstallRelease(ctx context.Context, cluster *v1.Cluster, gates validation.FeatureGateContext, imageProvided bool) *APIError {
	internal := h.upgradeTestControls && gates.IsGateEnabled(clusterUpgradeTestControls)
	if (cluster.Spec.DisableUpgrades || cluster.Spec.InstallPinVersion != "") && !internal {
		return channelInputError("spec.channel", "upgrade test controls require a non-production entitlement")
	}
	if cluster.Spec.Channel == "" {
		if cluster.Spec.InstallPinVersion != "" {
			return channelInputError("spec.installPinVersion", "select a channel to install with a pin")
		}
		return nil
	}
	channel, apiErr := h.selectableChannel(ctx, cluster.Spec.Channel, gates)
	if apiErr != nil {
		return apiErr
	}
	if imageProvided && !internal {
		return channelInputError("spec.hostedCluster.release.image", "a managed release image is selected from the channel")
	}
	if pin := cluster.Spec.InstallPinVersion; pin != "" {
		if !imageProvided {
			cluster.Spec.HostedCluster.Release.Image = ""
			channels, err := h.db.ListChannels(ctx)
			if err != nil {
				return &ErrClusterCreateFailed
			}
			for i := range channels {
				candidate := &channels[i]
				if !channelSelectable(candidate, gates, time.Now()) {
					continue
				}
				for _, release := range candidate.Status.Releases {
					if release.Version == pin && release.Image != "" {
						cluster.Spec.HostedCluster.Release.Image = release.Image
					}
				}
				if release := candidate.Status.Default; release != nil && release.Version == pin {
					cluster.Spec.HostedCluster.Release.Image = release.Image
				}
			}
		}
		if cluster.Spec.HostedCluster.Release.Image == "" {
			return channelInputError("spec.installPinVersion", "pin does not resolve to a release image")
		}
		if cluster.Labels == nil {
			cluster.Labels = make(map[string]string)
		}
		cluster.Labels[v1.PinVersionLabel] = pin
		return nil
	}
	if imageProvided {
		return nil
	}
	if !channel.HasUsableDefault() {
		return channelInputError("spec.channel", "channel has no installable default release")
	}
	cluster.Spec.HostedCluster.Release.Image = channel.Status.Default.Image
	return nil
}

func (h *ClusterHandler) validateChannelUpdate(ctx context.Context, old, updated *v1.Cluster, gates validation.FeatureGateContext) *APIError {
	internal := h.upgradeTestControls && gates.IsGateEnabled(clusterUpgradeTestControls)
	if old.Spec.DisableUpgrades != updated.Spec.DisableUpgrades && !internal {
		return channelInputError("spec.disableUpgrades", "upgrade test controls require a non-production entitlement")
	}
	if updated.Spec.Channel != "" && old.Spec.HostedCluster.Release.Image != updated.Spec.HostedCluster.Release.Image && !internal {
		return channelInputError("spec.hostedCluster.release.image", "a managed release image is selected from the channel")
	}
	return h.validateChannelChange(ctx, old, updated.Spec.Channel, updated.Spec.UpgradeAcknowledgements, gates, false)
}

// Trusted override callers can skip acknowledgements only after authorization.
func (h *ClusterHandler) validateChannelChange(ctx context.Context, cluster *v1.Cluster, target string, acknowledgements []string, gates validation.FeatureGateContext, skipAcknowledgements bool) *APIError {
	if cluster.Spec.Channel == target {
		return nil
	}
	if target == "" {
		return channelInputError("spec.channel", "an enrolled cluster must select a channel")
	}
	final, apiErr := h.selectableChannel(ctx, target, gates)
	if apiErr != nil {
		return apiErr
	}
	if !final.HasUsableDefault() {
		return channelInputError("spec.channel", "channel has no eligible default release")
	}
	hops, intermediateName, err := v1.ChannelHop(cluster.Status.Version, target)
	if err != nil {
		return channelInputError("spec.channel", err.Error())
	}
	if hops == 0 {
		return nil
	}
	pools, err := h.db.ListNodePools(ctx, string(cluster.UID))
	if err != nil {
		h.logger.Error("get node pools for channel skew check", "error", err)
		return &ErrClusterUpdateFailed
	}
	if intermediateName != "" {
		intermediate, err := h.db.GetChannel(ctx, intermediateName)
		if seaplanedb.IsNotFound(err) {
			return channelInputError("spec.channel", "intermediate channel is unavailable")
		}
		if err != nil {
			return &ErrClusterUpdateFailed
		}
		if err := v1.ValidateUpgradeLeg(intermediate, acknowledgements, pools.Items, skipAcknowledgements); err != nil {
			return channelInputError("spec.channel", err.Error())
		}
	}
	if err := v1.ValidateUpgradeLeg(final, acknowledgements, pools.Items, skipAcknowledgements); err != nil {
		return channelInputError("spec.channel", err.Error())
	}
	return nil
}

func (h *ClusterHandler) eligibleChannels(ctx context.Context, cluster *v1.Cluster) map[string]string {
	gates, err := h.gateResolver.Resolve(ctx, middleware.GetAccountID(ctx))
	if err != nil {
		h.logger.Error("resolve eligible channel entitlements", "error", err)
		return nil
	}
	channels, err := h.db.ListChannels(ctx)
	if err != nil {
		h.logger.Error("list eligible channels", "error", err)
		return nil
	}
	pools, err := h.db.ListNodePools(ctx, string(cluster.UID))
	if err != nil {
		h.logger.Error("get node pools for eligible channels", "error", err)
		return nil
	}
	return eligibleChannelTargets(cluster, channels, gates, pools.Items, time.Now())
}

func eligibleChannelTargets(cluster *v1.Cluster, channels []v1.Channel, gates validation.FeatureGateContext, pools []v1.NodePool, now time.Time) map[string]string {
	listed := make(map[string]*v1.Channel, len(channels))
	for i := range channels {
		channel := &channels[i]
		listed[channel.Name] = channel
	}
	eligible := make(map[string]string)
	for name, channel := range listed {
		if name == cluster.Spec.Channel || !channel.HasUsableDefault() || !channelSelectable(channel, gates, now) {
			continue
		}
		distance, intermediate, err := v1.ChannelHop(cluster.Status.Version, name)
		if err != nil || (distance > 0 && v1.ValidateUpgradeLeg(channel, cluster.Spec.UpgradeAcknowledgements, pools, false) != nil) ||
			(intermediate != "" && v1.ValidateUpgradeLeg(listed[intermediate], cluster.Spec.UpgradeAcknowledgements, pools, false) != nil) {
			continue
		}
		eligible[name] = channel.Status.Default.Version
	}
	return eligible
}
