package handlers

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/api/v1alpha1/public"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	rawInstallReleaseImage   = "RawInstallReleaseImage"
	clusterUpgradeVersionPin = "ClusterUpgradeVersionPin"
	disableAutomaticUpgrades = "DisableAutomaticUpgrades"
	privateUpgradeChannels   = "PrivateUpgradeChannels"
)

const (
	channelRequired                metav1.CauseType = "ChannelRequired"
	channelUnavailable             metav1.CauseType = "ChannelUnavailable"
	channelInstallsClosed          metav1.CauseType = "ChannelInstallsClosed"
	channelGrantRequired           metav1.CauseType = "ChannelGrantRequired"
	channelNoDefault               metav1.CauseType = "ChannelNoDefault"
	channelHopUnsupported          metav1.CauseType = "ChannelHopUnsupported"
	channelAcknowledgementRequired metav1.CauseType = "ChannelAcknowledgementRequired"
	channelWorkerSkew              metav1.CauseType = "ChannelWorkerSkew"
	intermediateChannelUnavailable metav1.CauseType = "IntermediateChannelUnavailable"
	upgradeControlGrantRequired    metav1.CauseType = "UpgradeControlGrantRequired"
	releaseInputsConflict          metav1.CauseType = "ReleaseInputsConflict"
	pinReleaseUnknown              metav1.CauseType = "PinReleaseUnknown"
)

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
		if channel.HasUsableDefault() && channelSelectable(channel, gates, h.upgradeTestControls, time.Now()) {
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

func channelSelectable(channel *v1.Channel, gates validation.FeatureGateContext, internal bool, now time.Time) bool {
	return channelSelectionCause(channel, gates, internal, now) == ""
}

func channelSelectionCause(channel *v1.Channel, gates validation.FeatureGateContext, internal bool, now time.Time) metav1.CauseType {
	if channel.Disabled() || !channel.DeletionTimestamp.IsZero() {
		return channelUnavailable
	}
	if channel.Spec.InstallsClosedDate != nil && !now.Before(channel.Spec.InstallsClosedDate.Time) {
		return channelInstallsClosed
	}
	group, _, _, _ := v1.ChannelMinor(channel.Name)
	private := group == "nightly" || group == "candidate" || strings.HasPrefix(channel.Name, "private-")
	if private && (!internal || !gates.IsGateGranted(privateUpgradeChannels)) {
		return channelGrantRequired
	}
	for _, gate := range channel.Spec.FeatureGates {
		if !gates.IsGateEnabled(gate) {
			return channelGrantRequired
		}
	}
	return ""
}

func channelInputError(field, message string, cause metav1.CauseType) *APIError {
	apiErr := ErrClusterValidation.WithErrors([]metav1.StatusCause{{Field: field, Type: cause, Message: message}})
	return &apiErr
}

func (h *ClusterHandler) selectableChannel(ctx context.Context, name string, gates validation.FeatureGateContext) (*v1.Channel, *APIError) {
	channel, err := h.db.GetChannel(ctx, name)
	if seaplanedb.IsNotFound(err) {
		return nil, channelInputError("spec.channel", "channel is unavailable", channelUnavailable)
	}
	if err != nil {
		h.logger.Error("get regional channel", "error", err)
		return nil, &ErrClusterUpdateFailed
	}
	if cause := channelSelectionCause(channel, gates, h.upgradeTestControls, time.Now()); cause != "" {
		return nil, channelInputError("spec.channel", "channel is unavailable", cause)
	}
	return channel, nil
}

func (h *ClusterHandler) internalUpgradeControl(gates validation.FeatureGateContext, gate string) bool {
	return h.upgradeTestControls && gates.IsGateGranted(gate)
}

func (h *ClusterHandler) resolveInstallRelease(ctx context.Context, cluster *v1.Cluster, gates validation.FeatureGateContext, imageProvided bool) *APIError {
	if cluster.Spec.Channel == "" {
		// Preserve the pre-channel API during rollout. Upgrade controls require enrollment.
		if !h.requireUpgradeChannel && cluster.Spec.PinVersion == "" &&
			!cluster.Spec.DisableUpgrades && len(cluster.Spec.UpgradeAcknowledgements) == 0 {
			return nil
		}
		return channelInputError("spec.channel", "select an upgrade channel", channelRequired)
	}
	channel, apiErr := h.selectableChannel(ctx, cluster.Spec.Channel, gates)
	if apiErr != nil {
		return apiErr
	}
	if !channel.HasUsableDefault() {
		return channelInputError("spec.channel", "channel has no installable default release", channelNoDefault)
	}
	if cluster.Spec.DisableUpgrades && !h.internalUpgradeControl(gates, disableAutomaticUpgrades) {
		return channelInputError("spec.disableUpgrades", "disabled automatic upgrades require a non-production account grant", upgradeControlGrantRequired)
	}
	if imageProvided {
		if cluster.Spec.PinVersion != "" {
			return channelInputError("spec.pinVersion", "a raw release image and a version pin are mutually exclusive", releaseInputsConflict)
		}
		if !h.internalUpgradeControl(gates, rawInstallReleaseImage) {
			return channelInputError("spec.hostedCluster.release.image", "a raw release image requires a non-production account grant", upgradeControlGrantRequired)
		}
		return nil
	}
	if cluster.Spec.PinVersion != "" {
		pinned, apiErr := h.resolveVersionPin(ctx, cluster.Spec.PinVersion, gates)
		if apiErr != nil {
			return apiErr
		}
		setVersionPin(cluster, pinned.Version)
		cluster.Spec.HostedCluster.Release.Image = pinned.Image
		return nil
	}
	cluster.Spec.HostedCluster.Release.Image = channel.Status.Default.Image
	return nil
}

func (h *ClusterHandler) resolveVersionPin(ctx context.Context, pin string, gates validation.FeatureGateContext) (v1.ChannelRelease, *APIError) {
	if !h.internalUpgradeControl(gates, clusterUpgradeVersionPin) {
		return v1.ChannelRelease{}, channelInputError("spec.pinVersion", "a version pin requires a non-production account grant", upgradeControlGrantRequired)
	}
	if pin == "" {
		return v1.ChannelRelease{}, nil
	}
	channels, err := h.db.ListChannels(ctx)
	if err != nil {
		h.logger.Error("read regional release inventory for a version pin", "error", err)
		return v1.ChannelRelease{}, &ErrClusterUpdateFailed
	}
	if release := v1.RegionalChannelReleases(channels)[pin]; release.Image != "" {
		return release, nil
	}
	return v1.ChannelRelease{}, channelInputError("spec.pinVersion", "pin does not resolve to a known release image", pinReleaseUnknown)
}

func setVersionPin(cluster *v1.Cluster, version string) {
	if version == "" {
		delete(cluster.Labels, v1.PinVersionLabel)
		return
	}
	if cluster.Labels == nil {
		cluster.Labels = make(map[string]string)
	}
	cluster.Labels[v1.PinVersionLabel] = version
}

func (h *ClusterHandler) validateChannelUpdate(ctx context.Context, old, updated *v1.Cluster, gates validation.FeatureGateContext) *APIError {
	if old.Spec.DisableUpgrades != updated.Spec.DisableUpgrades {
		if !h.internalUpgradeControl(gates, disableAutomaticUpgrades) {
			return channelInputError("spec.disableUpgrades", "disabled automatic upgrades require a non-production account grant", upgradeControlGrantRequired)
		}
		if updated.Spec.DisableUpgrades && updated.Spec.Channel == "" {
			return channelInputError("spec.channel", "select an upgrade channel", channelRequired)
		}
	}
	if (old.Spec.Channel != "" || updated.Spec.Channel != "") && old.Spec.HostedCluster.Release.Image != updated.Spec.HostedCluster.Release.Image {
		return channelInputError("spec.hostedCluster.release.image", "a raw release image can only be supplied at install", metav1.CauseTypeFieldValueInvalid)
	}
	if updated.Spec.PinVersion != old.Labels[v1.PinVersionLabel] {
		if updated.Spec.PinVersion != "" && updated.Spec.Channel == "" {
			return channelInputError("spec.channel", "select an upgrade channel", channelRequired)
		}
		pinned, apiErr := h.resolveVersionPin(ctx, updated.Spec.PinVersion, gates)
		if apiErr != nil {
			return apiErr
		}
		setVersionPin(updated, pinned.Version)
	}
	return h.validateChannelChange(ctx, old, updated.Spec.Channel, updated.Spec.UpgradeAcknowledgements, gates, false)
}

// The active upgrade finishes first. Keep validating the full path from
// the running version, including any intermediate acknowledgements.
func channelChangeHop(cluster *v1.Cluster, target string) (uint, string, error) {
	if active := cluster.Status.Upgrade; active != nil && active.SoakedAt == nil {
		if _, _, err := upgrades.ChannelHop(active.Target.Version, target); err != nil {
			return 0, "", fmt.Errorf("channel unreachable after upgrade to %s: %w", active.Target.Version, err)
		}
	}
	return upgrades.ChannelHop(cluster.Status.Version, target)
}

// Trusted override callers can skip acknowledgements only after authorization.
func (h *ClusterHandler) validateChannelChange(ctx context.Context, cluster *v1.Cluster, target string, acknowledgements []string, gates validation.FeatureGateContext, skipAcknowledgements bool) *APIError {
	if cluster.Spec.Channel == target {
		return nil
	}
	if target == "" {
		return channelInputError("spec.channel", "an enrolled cluster must select a channel", channelRequired)
	}
	final, apiErr := h.selectableChannel(ctx, target, gates)
	if apiErr != nil {
		return apiErr
	}
	if !final.HasUsableDefault() {
		return channelInputError("spec.channel", "channel has no eligible default release", channelNoDefault)
	}
	hops, intermediateName, err := channelChangeHop(cluster, target)
	if err != nil {
		return channelInputError("spec.channel", err.Error(), channelHopUnsupported)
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
		if err != nil && !seaplanedb.IsNotFound(err) {
			return &ErrClusterUpdateFailed
		}
		if err := upgrades.ValidateUpgradeLeg(intermediate, acknowledgements, pools.Items, skipAcknowledgements); err != nil {
			return upgradeLegInputError(err)
		}
	}
	if err := upgrades.ValidateUpgradeLeg(final, acknowledgements, pools.Items, skipAcknowledgements); err != nil {
		return upgradeLegInputError(err)
	}
	return nil
}

func upgradeLegInputError(err error) *APIError {
	cause := metav1.CauseTypeFieldValueInvalid
	switch {
	case errors.Is(err, upgrades.ErrUpgradeLegUnavailable), errors.Is(err, upgrades.ErrUpgradeLegNoDefault):
		cause = intermediateChannelUnavailable
	case errors.Is(err, upgrades.ErrUpgradeLegAcknowledgement):
		cause = channelAcknowledgementRequired
	case errors.Is(err, upgrades.ErrUpgradeLegWorkerSkew):
		cause = channelWorkerSkew
	}
	return channelInputError("spec.channel", err.Error(), cause)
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
	return eligibleChannelTargets(cluster, channels, gates, pools.Items, h.upgradeTestControls, time.Now())
}

func eligibleChannelTargets(cluster *v1.Cluster, channels []v1.Channel, gates validation.FeatureGateContext, pools []v1.NodePool, internal bool, now time.Time) map[string]string {
	listed := make(map[string]*v1.Channel, len(channels))
	for i := range channels {
		channel := &channels[i]
		listed[channel.Name] = channel
	}
	eligible := make(map[string]string)
	for name, channel := range listed {
		if name == cluster.Spec.Channel || !channel.HasUsableDefault() || !channelSelectable(channel, gates, internal, now) {
			continue
		}
		distance, intermediate, err := channelChangeHop(cluster, name)
		if err != nil || (distance > 0 && upgrades.ValidateUpgradeLeg(channel, cluster.Spec.UpgradeAcknowledgements, pools, false) != nil) ||
			(intermediate != "" && upgrades.ValidateUpgradeLeg(listed[intermediate], cluster.Spec.UpgradeAcknowledgements, pools, false) != nil) {
			continue
		}
		eligible[name] = channel.Status.Default.Version
	}
	return eligible
}
