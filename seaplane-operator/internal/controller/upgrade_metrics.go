package controller

import (
	"encoding/json"
	"fmt"
	"slices"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/prometheus/client_golang/prometheus"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
)

type UpgradeMetrics struct {
	started, stuck, soakStuck, versions, defaults, unresolved, pinned, pinActive *prometheus.GaugeVec
	excluded, floor, floorBelow, floorUnavailable, eolScheduled                  *prometheus.GaugeVec
	defaultUnavailable, sourceUnreadable, pinUnknown, eolBlocked                 *prometheus.GaugeVec
}

func NewUpgradeMetrics(reg prometheus.Registerer) *UpgradeMetrics {
	gauge := func(name, help string, labels ...string) *prometheus.GaugeVec {
		vector := prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "seaplane_" + name, Help: help}, labels)
		reg.MustRegister(vector)
		return vector
	}
	return &UpgradeMetrics{
		started:            gauge("channel_upgrades_started", "Clusters targeted for a release.", "channel", "version"),
		stuck:              gauge("channel_upgrades_stuck", "Clusters that missed the upgrade success timeout.", "channel", "version", "uuid"),
		soakStuck:          gauge("channel_upgrades_soak_stuck", "Clusters that lost health during upgrade soak.", "channel", "version", "uuid"),
		versions:           gauge("cluster_version", "Running OpenShift versions in the region.", "channel", "version"),
		defaults:           gauge("channel_default_version", "Current default release for a regional channel.", "channel", "version"),
		unresolved:         gauge("cluster_upgrade_target_unresolved", "Clusters whose upgrade target cannot be resolved.", "channel", "uuid"),
		pinned:             gauge("cluster_pinned", "Release versions named by active pins.", "version"),
		pinActive:          gauge("cluster_pin_active", "Clusters with a version pin.", "uuid", "channel"),
		excluded:           gauge("channel_excluded_version", "Releases excluded from automatic selection.", "channel", "version"),
		floor:              gauge("channel_min_version", "Configured minimum release for a regional channel.", "channel", "version"),
		floorBelow:         gauge("channel_hotfix_floor_below", "Clusters running below a channel's hotfix floor.", "channel", "version"),
		floorUnavailable:   gauge("channel_hotfix_floor_unavailable", "Channels without an eligible hotfix floor release.", "channel", "version"),
		defaultUnavailable: gauge("channel_default_unavailable", "Channels without a selectable default.", "channel", "severity"),
		sourceUnreadable:   gauge("channel_release_source_unreadable", "Channels whose release inputs could not be read.", "channel"),
		pinUnknown:         gauge("cluster_upgrade_pin_unknown", "Clusters pinned to a release which the region does not list.", "channel", "uuid"),
		eolScheduled:       gauge("channel_eol_scheduled", "Channels with an install closure or end-of-life date.", "channel"),
		eolBlocked:         gauge("cluster_eol_migration_blocked", "Clusters that require intervention to leave an end-of-life channel.", "channel", "uuid"),
	}
}

func (m *UpgradeMetrics) setFleet(clusters []api.Cluster, channels []api.Channel, defaults map[string]*api.ChannelRelease, releases map[string]api.ChannelRelease, history []api.Index, now time.Time, timeout time.Duration) error {
	started := make(map[string][]api.UpgradeStart, len(history))
	for _, row := range history {
		var entries []api.UpgradeStart
		if err := json.Unmarshal([]byte(row.Annotations[upgradeStartsAnnotation]), &entries); err != nil {
			return fmt.Errorf("decode upgrade starts for %s: %w", row.Name, err)
		}
		started[row.Name] = entries
	}
	inUse := make(map[string]bool)
	for _, cluster := range clusters {
		uid := string(cluster.UID)
		for _, start := range cluster.Status.UpgradeStarts {
			if !slices.Contains(started[uid], start) {
				started[uid] = append(started[uid], start)
			}
		}
		if cluster.DeletionTimestamp.IsZero() {
			inUse[cluster.Spec.Channel] = true
			if _, intermediate, err := api.ChannelHop(cluster.Status.Version, cluster.Spec.Channel); err == nil && intermediate != "" {
				inUse[intermediate] = true
			}
		}
	}
	for _, vector := range []*prometheus.GaugeVec{m.started, m.stuck, m.soakStuck, m.versions, m.defaults, m.unresolved, m.pinned, m.pinActive, m.excluded, m.floor, m.floorBelow, m.floorUnavailable, m.eolScheduled, m.defaultUnavailable, m.sourceUnreadable, m.pinUnknown, m.eolBlocked} {
		vector.Reset()
	}
	for _, releases := range started {
		for _, start := range releases {
			m.started.WithLabelValues(start.Channel, start.Version).Inc()
		}
	}
	floors := make(map[string]*version.Version)
	for i := range channels {
		channel := &channels[i]
		if !channel.DeletionTimestamp.IsZero() {
			continue
		}
		for _, excluded := range channel.Status.ExcludedVersions {
			m.excluded.WithLabelValues(channel.Name, excluded).Set(1)
		}
		if floor, err := version.ParseSemantic(channel.Spec.MinVersion); err == nil {
			floors[channel.Name] = floor
			m.floor.WithLabelValues(channel.Name, channel.Spec.MinVersion).Set(1)
		}
		unreadable := meta.IsStatusConditionPresentAndEqual(channel.Status.Conditions, api.ChannelCatalogReady, metav1.ConditionFalse)
		if !unreadable && channel.Status.FloorUnavailable {
			m.floorUnavailable.WithLabelValues(channel.Name, channel.Spec.MinVersion).Set(1)
		}
		if unreadable {
			m.sourceUnreadable.WithLabelValues(channel.Name).Set(1)
		} else if condition := meta.FindStatusCondition(channel.Status.Conditions, api.ChannelSelectable); condition != nil && condition.Reason == "NoDefault" {
			severity := "warning"
			if len(channel.Spec.FeatureGates) == 0 && inUse[channel.Name] {
				severity = "critical"
			}
			m.defaultUnavailable.WithLabelValues(channel.Name, severity).Set(1)
		}
		if channel.Spec.InstallsClosedDate != nil || channel.Spec.EOLDate != nil {
			m.eolScheduled.WithLabelValues(channel.Name).Set(1)
		}
	}
	for channel, release := range defaults {
		if release != nil {
			m.defaults.WithLabelValues(channel, release.Version).Set(1)
		}
	}
	for _, cluster := range clusters {
		if !cluster.DeletionTimestamp.IsZero() {
			continue
		}
		uid := string(cluster.UID)
		if condition := meta.FindStatusCondition(cluster.Status.Conditions, eolMigrationBlocked); condition != nil &&
			condition.Status == metav1.ConditionTrue && condition.Message == cluster.Spec.Channel {
			m.eolBlocked.WithLabelValues(cluster.Spec.Channel, uid).Set(1)
		}
		if cluster.Status.Version != "" {
			m.versions.WithLabelValues(cluster.Spec.Channel, cluster.Status.Version).Inc()
		}
		if floor := floors[cluster.Spec.Channel]; floor != nil {
			if running, err := version.ParseSemantic(cluster.Status.Version); err == nil && running.LessThan(floor) {
				m.floorBelow.WithLabelValues(cluster.Spec.Channel, floor.String()).Inc()
			}
		}
		pin := cluster.Labels[api.PinVersionLabel]
		unknownPin := pin != "" && releases[pin].Image == ""
		if pin != "" {
			m.pinActive.WithLabelValues(uid, cluster.Spec.Channel).Set(1)
			m.pinned.WithLabelValues(pin).Set(1)
		}
		if unknownPin {
			m.pinUnknown.WithLabelValues(cluster.Spec.Channel, uid).Set(1)
		}
		if cluster.Status.Phase == api.ClusterPhaseReady && !cluster.Spec.DisableUpgrades &&
			((unknownPin && pin != cluster.Status.Version) ||
				(pin == "" && cluster.Spec.Channel != "" && immediateChannelTarget(&cluster, defaults) == nil)) {
			m.unresolved.WithLabelValues(cluster.Spec.Channel, uid).Set(1)
		}
		upgrade := cluster.Status.Upgrade
		if upgrade == nil || upgrade.SoakedAt != nil {
			continue
		}
		if upgrade.SuccessfulAt == nil && now.Sub(upgrade.TargetedAt.Time) >= timeout {
			m.stuck.WithLabelValues(upgrade.Channel, upgrade.Target.Version, uid).Set(1)
		}
		if upgrade.SuccessfulAt != nil && (upgrade.SoakInterrupted || upgrade.HealthySince == nil) {
			m.soakStuck.WithLabelValues(upgrade.Channel, upgrade.Target.Version, uid).Set(1)
		}
	}
	return nil
}
