package controller

import (
	"strings"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
)

type UpgradeMetrics struct {
	started, stuck, soakStuck, versions, defaults, unresolved, pinned, pinActive *prometheus.GaugeVec
	excluded, floor, floorBelow, floorUnavailable, eolScheduled                  *prometheus.GaugeVec
	defaultUnavailable, sourceUnreadable, pinUnknown, eolBlocked                 *prometheus.GaugeVec
	unhealthyUpgradeBlocked, lag, selectable                                     *prometheus.GaugeVec
}

func NewUpgradeMetrics(reg prometheus.Registerer) *UpgradeMetrics {
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		vector := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "seaplane_" + name, Help: help}, labels)
		reg.MustRegister(vector)
		return vector
	}
	return &UpgradeMetrics{
		started:                 gauge("channel_upgrades_started", "Clusters targeted for a release.", "channel", "version"),
		stuck:                   gauge("channel_upgrades_stuck", "Clusters that missed the upgrade success timeout.", "channel", "version", "uuid"),
		soakStuck:               gauge("channel_upgrades_soak_stuck", "Clusters that lost health during upgrade soak.", "channel", "version", "uuid"),
		versions:                gauge("cluster_version", "Running OpenShift versions in the region.", "channel", "version"),
		defaults:                gauge("channel_default_version", "Current default release for a regional channel.", "channel", "version"),
		unresolved:              gauge("cluster_upgrade_target_unresolved", "Clusters whose upgrade target cannot be resolved.", "channel", "uuid"),
		pinned:                  gauge("cluster_pinned", "Release versions named by active pins.", "version"),
		pinActive:               gauge("cluster_pin_active", "Clusters with a version pin.", "uuid", "channel"),
		excluded:                gauge("channel_excluded_version", "Releases excluded from automatic selection.", "channel", "version"),
		floor:                   gauge("channel_min_version", "Configured minimum release for a regional channel.", "channel", "version"),
		floorBelow:              gauge("channel_hotfix_floor_below", "Clusters running below a channel's hotfix floor.", "channel", "version"),
		floorUnavailable:        gauge("channel_hotfix_floor_unavailable", "Channels without an eligible hotfix floor release.", "channel", "version"),
		defaultUnavailable:      gauge("channel_default_unavailable", "Channels without a selectable default.", "channel", "severity"),
		sourceUnreadable:        gauge("channel_release_source_unreadable", "Channels whose release inputs could not be read.", "channel"),
		pinUnknown:              gauge("cluster_upgrade_pin_unknown", "Clusters pinned to a release which the region does not list.", "channel", "uuid"),
		unhealthyUpgradeBlocked: gauge("cluster_upgrade_unhealthy", "Clusters blocked from automatic upgrades by prolonged unhealthy status.", "channel", "uuid"),
		lag:                     gauge("cluster_upgrade_lag", "Clusters by running version and upgrade lag reason.", "channel", "version", "reason"),
		selectable:              gauge("channel_selectable", "Whether a regional channel has a selectable default before account gates.", "channel"),
		eolScheduled:            gauge("channel_eol_scheduled", "Channels with an install closure or end-of-life date.", "channel"),
		eolBlocked:              gauge("cluster_eol_migration_blocked", "Clusters that require intervention to leave an end-of-life channel.", "channel", "uuid"),
	}
}

func (m *UpgradeMetrics) setUpgradeQueue(fleet []api.Cluster, now time.Time, warnAfter time.Duration) {
	m.unhealthyUpgradeBlocked.Reset()
	for _, cluster := range fleet {
		queue := cluster.Status.UpgradeQueue
		if cluster.DeletionTimestamp.IsZero() && queue != nil && queue.UnhealthySince != nil && now.Sub(queue.UnhealthySince.Time) > warnAfter {
			m.unhealthyUpgradeBlocked.WithLabelValues(cluster.Spec.Channel, string(cluster.UID)).Set(1)
		}
	}
}

// Keep the previous counts until the entire history is readable.
func (m *UpgradeMetrics) setStartCounts(history []api.Index) error {
	counts := make(map[upgradeStart]int)
	for _, row := range history {
		entries, err := decodeUpgradeStarts(row)
		if err != nil {
			return err
		}
		for _, start := range entries {
			counts[start]++
		}
	}
	m.started.Reset()
	for start, count := range counts {
		m.started.WithLabelValues(start.Channel, start.Version).Set(float64(count))
	}
	return nil
}

func (m *UpgradeMetrics) setFleet(clusters []api.Cluster, channels []api.Channel, defaults map[string]*api.ChannelRelease, releases map[string]api.ChannelRelease, now time.Time, timeout time.Duration) {
	for _, vector := range []*prometheus.GaugeVec{m.stuck, m.soakStuck, m.versions, m.defaults, m.unresolved, m.pinned, m.pinActive, m.excluded, m.floor, m.floorBelow, m.floorUnavailable, m.eolScheduled, m.defaultUnavailable, m.sourceUnreadable, m.pinUnknown, m.eolBlocked, m.lag, m.selectable} {
		vector.Reset()
	}
	inUse := fleetChannelsInUse(clusters)
	floors := make(map[string]*version.Version)
	disabled := make(map[string]bool)
	for _, channel := range channels {
		if channel.DeletionTimestamp.IsZero() {
			floors[channel.Name] = m.setChannelMetrics(&channel, inUse[channel.Name])
			disabled[channel.Name] = channel.Disabled()
		}
	}
	for channel, release := range defaults {
		if release != nil {
			m.defaults.WithLabelValues(channel, release.Version).Set(1)
		}
	}
	for _, cluster := range clusters {
		if cluster.DeletionTimestamp.IsZero() {
			_, intermediate, _ := upgrades.ChannelHop(cluster.Status.Version, cluster.Spec.Channel)
			target := immediateChannelTarget(&cluster, defaults)
			m.setClusterReleaseMetrics(&cluster, target, floors[cluster.Spec.Channel], disabled[cluster.Spec.Channel] || disabled[intermediate], now, timeout)
			m.setClusterPinMetrics(&cluster, target, releases)
			m.setAttemptMetrics(&cluster, now, timeout)
		}
	}
}

func fleetChannelsInUse(clusters []api.Cluster) map[string]bool {
	inUse := make(map[string]bool)
	for _, cluster := range clusters {
		if !cluster.DeletionTimestamp.IsZero() {
			continue
		}
		inUse[cluster.Spec.Channel] = true
		if _, intermediate, err := upgrades.ChannelHop(cluster.Status.Version, cluster.Spec.Channel); err == nil && intermediate != "" {
			inUse[intermediate] = true
		}
	}
	return inUse
}

func (m *UpgradeMetrics) setChannelMetrics(channel *api.Channel, inUse bool) *version.Version {
	selectable := 0.0
	if channel.HasUsableDefault() && !meta.IsStatusConditionPresentAndEqual(channel.Status.Conditions, api.ChannelSelectable, metav1.ConditionFalse) {
		selectable = 1
	}
	m.selectable.WithLabelValues(channel.Name).Set(selectable)
	for _, excluded := range channel.Status.ExcludedVersions {
		m.excluded.WithLabelValues(channel.Name, excluded).Set(1)
	}
	floor, err := version.ParseSemantic(channel.Spec.MinVersion)
	if err == nil {
		m.floor.WithLabelValues(channel.Name, channel.Spec.MinVersion).Set(1)
	}
	if channel.Spec.InstallsClosedDate != nil || channel.Spec.EOLDate != nil {
		m.eolScheduled.WithLabelValues(channel.Name).Set(1)
	}
	m.setChannelAlerts(channel, inUse)
	return floor
}

// D1 and D8: a source outage has its own signal. A missing default on
// an in-use public channel pages SRE, and other missing defaults warn.
func (m *UpgradeMetrics) setChannelAlerts(channel *api.Channel, inUse bool) {
	if meta.IsStatusConditionPresentAndEqual(channel.Status.Conditions, api.ChannelCatalogReady, metav1.ConditionFalse) {
		m.sourceUnreadable.WithLabelValues(channel.Name).Set(1)
		return
	}
	if channel.Status.FloorUnavailable {
		m.floorUnavailable.WithLabelValues(channel.Name, channel.Spec.MinVersion).Set(1)
	}
	condition := meta.FindStatusCondition(channel.Status.Conditions, api.ChannelSelectable)
	if condition == nil || (condition.Reason != "NoDefault" && condition.Reason != "Disabled") {
		return
	}
	severity := "warning"
	group, _, _, _ := api.ChannelMinor(channel.Name)
	private := group == "nightly" || group == "candidate" || strings.HasPrefix(channel.Name, "private-")
	if inUse && !private && len(channel.Spec.FeatureGates) == 0 {
		severity = "critical"
	}
	m.defaultUnavailable.WithLabelValues(channel.Name, severity).Set(1)
}

func (m *UpgradeMetrics) setClusterReleaseMetrics(cluster *api.Cluster, target *api.ChannelRelease, floor *version.Version, disabled bool, now time.Time, timeout time.Duration) {
	channel := cluster.Spec.Channel
	if condition := meta.FindStatusCondition(cluster.Status.Conditions, eolMigrationBlocked); condition != nil &&
		condition.Status == metav1.ConditionTrue && condition.Message == channel {
		m.eolBlocked.WithLabelValues(channel, string(cluster.UID)).Set(1)
	}
	if cluster.Status.Version != "" {
		m.versions.WithLabelValues(channel, cluster.Status.Version).Inc()
		reason := upgradeLagReason(cluster, target, disabled, now, timeout)
		m.lag.WithLabelValues(channel, cluster.Status.Version, reason).Inc()
	}
	if floor != nil {
		if running, err := version.ParseSemantic(cluster.Status.Version); err == nil && running.LessThan(floor) {
			m.floorBelow.WithLabelValues(channel, floor.String()).Inc()
		}
	}
}

func (m *UpgradeMetrics) setClusterPinMetrics(cluster *api.Cluster, target *api.ChannelRelease, releases map[string]api.ChannelRelease) {
	channel, uid := cluster.Spec.Channel, string(cluster.UID)
	pin := cluster.Labels[api.PinVersionLabel]
	unknownPin := pin != "" && releases[pin].Image == ""
	if pin != "" {
		m.pinActive.WithLabelValues(uid, channel).Set(1)
		m.pinned.WithLabelValues(pin).Set(1)
	}
	if unknownPin {
		m.pinUnknown.WithLabelValues(channel, uid).Set(1)
	}
	if cluster.Status.Phase == api.ClusterPhaseReady && !cluster.Spec.DisableUpgrades &&
		((unknownPin && pin != cluster.Status.Version) || (pin == "" && channel != "" && target == nil)) {
		m.unresolved.WithLabelValues(channel, uid).Set(1)
	}
}

func (m *UpgradeMetrics) setAttemptMetrics(cluster *api.Cluster, now time.Time, timeout time.Duration) {
	upgrade := cluster.Status.Upgrade
	if upgrade == nil || upgrade.SoakedAt != nil {
		return
	}
	uid := string(cluster.UID)
	switch upgradeLagReason(cluster, nil, false, now, timeout) {
	case "stuck":
		m.stuck.WithLabelValues(upgrade.Channel, upgrade.Target.Version, uid).Set(1)
	case "soak-stuck":
		m.soakStuck.WithLabelValues(upgrade.Channel, upgrade.Target.Version, uid).Set(1)
	}
}

func upgradeLagReason(cluster *api.Cluster, target *api.ChannelRelease, disabled bool, now time.Time, timeout time.Duration) string {
	switch upgrade := cluster.Status.Upgrade; {
	case upgrade != nil && upgrade.SoakedAt == nil:
		switch {
		case upgrade.SuccessfulAt == nil && now.Sub(upgrade.TargetedAt.Time) >= timeout:
			return "stuck"
		case upgrade.SuccessfulAt != nil && (upgrade.SoakInterrupted || upgrade.HealthySince == nil):
			return "soak-stuck"
		default:
			return "in-progress"
		}
	case cluster.Labels[api.PinVersionLabel] != "":
		return "pinned"
	case disabled:
		return "channel-disabled"
	case target == nil:
		return "no-default"
	case cluster.Spec.DisableUpgrades:
		return "automatic-upgrades-disabled"
	case cluster.Status.UpgradeQueue != nil && cluster.Status.UpgradeQueue.UnhealthySince != nil:
		return "unhealthy"
	case automaticTargetIsNewer(cluster, target):
		return "waiting-for-slot"
	case cluster.Status.Version != target.Version:
		return "ahead-of-default"
	default:
		return "default"
	}
}
