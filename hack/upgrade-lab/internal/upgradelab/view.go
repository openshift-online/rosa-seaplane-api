package upgradelab

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type viewState struct {
	RunID       string                   `json:"runId"`
	Ready       bool                     `json:"ready"`
	Now         time.Time                `json:"now"`
	CatalogDate string                   `json:"catalogDate"`
	CatalogNow  time.Time                `json:"catalogNow"`
	CapturedAt  time.Time                `json:"capturedAt"`
	Revision    int                      `json:"revision"`
	ZOffsets    tierOffsets              `json:"zOffsets"`
	DayOffset   int                      `json:"dayOffset"`
	MaxFleet    int                      `json:"maxFleet"`
	Settings    timing                   `json:"settings"`
	SlotsUsed   int                      `json:"slotsUsed"`
	Stable      int                      `json:"stable"`
	Clusters    []clusterView            `json:"clusters"`
	Channels    []channelView            `json:"channels"`
	Policies    map[string]channelPolicy `json:"policies"`
	Paused      bool                     `json:"paused"`
	Replaying   int                      `json:"replaying"`
	ActionCount int                      `json:"actionCount"`
	SourceError string                   `json:"sourceError,omitempty"`
	Error       string                   `json:"error,omitempty"`
}

type channelView struct {
	Name              string              `json:"name"`
	ReleaseChannels   []string            `json:"releaseChannels"`
	LatestVersion     string              `json:"latestVersion,omitempty"`
	LatestListedSince *metav1.Time        `json:"latestListedSince,omitempty"`
	Default           *api.ChannelRelease `json:"default,omitempty"`
	Previous          string              `json:"previous,omitempty"`
	Selectable        bool                `json:"selectable"`
	Reason            string              `json:"reason,omitempty"`
	Mode              string              `json:"mode"`
}

type releaseView struct {
	Version     string       `json:"version"`
	Image       string       `json:"image"`
	ListedSince *metav1.Time `json:"listedSince,omitempty"`
	Excluded    bool         `json:"excluded"`
	Blocked     bool         `json:"blocked"`
	CI          string       `json:"ci"`
	Evidence    string       `json:"evidence"`
}

type clusterView struct {
	UID            string             `json:"uid"`
	Name           string             `json:"name"`
	Channel        string             `json:"channel"`
	Version        string             `json:"version"`
	Desired        string             `json:"desired"`
	Image          string             `json:"image"`
	Status         string             `json:"status"`
	Pin            string             `json:"pin"`
	Disabled       bool               `json:"disabled"`
	HasSlot        bool               `json:"hasSlot"`
	Armed          fleetsim.Failure   `json:"armed,omitempty"`
	Fault          fleetsim.Failure   `json:"fault,omitempty"`
	FaultTriggered bool               `json:"faultTriggered"`
	Conditions     []metav1.Condition `json:"conditions,omitempty"`
}

type timelineEvent struct {
	At      time.Time `json:"at"`
	Message string    `json:"message"`
}

func (l *lab) updateView(ctx context.Context) {
	channels, err := l.readChannels(ctx)
	if err != nil {
		l.view.Error = err.Error()
		return
	}
	var fleet api.ClusterList
	if err := l.client.List(ctx, &fleet, client.InNamespace(namespace)); err != nil {
		l.view.Error = err.Error()
		return
	}
	slots, err := l.scheduler.Reservations(ctx)
	if err != nil {
		l.view.Error = err.Error()
		return
	}
	catalogNow := l.catalogNow()
	l.view = viewState{
		RunID: l.runID, Ready: l.ready, Now: l.sim.Clock.Now(), CapturedAt: l.source.capturedAt,
		CatalogDate: catalogNow.Format("2006-01-02"), CatalogNow: catalogNow,
		Revision: l.source.revision, ZOffsets: l.source.zOffsets, DayOffset: l.source.dayOffset,
		MaxFleet: maxFleet, Settings: l.settings,
		SlotsUsed: len(slots), Channels: channels, Clusters: make([]clusterView, 0, len(fleet.Items)),
		Policies: maps.Clone(l.source.policies), Paused: l.paused, Replaying: len(l.replay),
		ActionCount: len(l.actions), SourceError: l.sourceError, Error: l.runError,
	}
	if l.replayError != "" {
		l.view.Error = l.replayError
	}
	present := make(map[string]bool)
	for _, cluster := range fleet.Items {
		uid := string(cluster.UID)
		present[uid] = true
		_, hasSlot := slots[uid]
		row := l.clusterRow(&cluster, hasSlot)
		l.view.Clusters = append(l.view.Clusters, row)
		if row.Status == "Stable" {
			l.view.Stable++
		}
		l.observeTimeline(row)
	}
	l.forgetDeleted(present)
	slices.SortFunc(l.view.Clusters, func(a, b clusterView) int { return strings.Compare(a.Name, b.Name) })
}

func (l *lab) readChannels(ctx context.Context) ([]channelView, error) {
	var list api.ChannelList
	if err := l.client.List(ctx, &list, client.InNamespace(api.ChannelNamespace)); err != nil {
		return nil, err
	}
	channels := make(map[string]api.Channel, len(list.Items))
	for _, channel := range list.Items {
		channels[channel.Name] = channel
	}
	old := make(map[string]channelView, len(l.view.Channels))
	for _, row := range l.view.Channels {
		old[row.Name] = row
	}
	out := make([]channelView, 0, len(l.source.names))
	for _, name := range l.source.names {
		channel := channels[name]
		row := channelView{Name: name, ReleaseChannels: l.source.releaseChannels(name), Default: channel.Status.Default, Mode: l.source.mode[name]}
		if row.Mode == "" {
			row.Mode = "online"
		}
		if row.Mode == "online" {
			if releases := l.source.releases(name); len(releases) > 0 {
				row.LatestVersion = releases[0].Version
				row.LatestListedSince = listedSince(channel.Status, row.LatestVersion)
			}
		}
		if condition := meta.FindStatusCondition(channel.Status.Conditions, api.ChannelSelectable); condition != nil {
			row.Selectable = condition.Status == metav1.ConditionTrue
			row.Reason = condition.Reason
		}
		row.Previous = old[name].Previous
		if before := old[name].Default; before != nil && (row.Default == nil || *row.Default != *before) {
			row.Previous = before.Version
		}
		out = append(out, row)
	}
	return out, nil
}

func listedSince(status api.ChannelStatus, release string) *metav1.Time {
	if listed := status.ListedSince[release]; !listed.IsZero() {
		return &listed
	}
	return nil
}

func (l *lab) clusterRow(c *api.Cluster, slot bool) clusterView {
	row := clusterView{
		UID: string(c.UID), Name: c.Name, Channel: c.Spec.Channel, Version: c.Status.Version,
		Image: c.Spec.HostedCluster.Release.Image, Pin: c.Labels[api.PinVersionLabel], Disabled: c.Spec.DisableUpgrades,
		HasSlot: slot, Conditions: c.Status.Conditions,
	}
	row.Desired = l.sim.VersionsByImage[row.Image]
	if mock := l.sim.Clusters[string(c.UID)]; mock != nil {
		row.Armed, row.Fault, row.FaultTriggered = mock.Armed, mock.Active, mock.Triggered
	}
	row.Status = l.clusterStatus(c, slot)
	return row
}

func (l *lab) clusterStatus(c *api.Cluster, slot bool) string {
	switch {
	case !c.DeletionTimestamp.IsZero():
		return "Deleting"
	case c.Status.CompletedRelease == nil && c.Status.Upgrade == nil:
		return "Installing"
	case slot:
		upgrade := c.Status.Upgrade
		if upgrade == nil {
			return "Targeting"
		}
		switch {
		case upgrade.SuccessfulAt == nil && l.sim.Clock.Now().Sub(upgrade.TargetedAt.Time) >= seconds(l.settings.TimeoutSeconds):
			return "Stuck"
		case upgrade.SuccessfulAt == nil:
			return "Upgrading"
		case upgrade.HealthySince == nil || upgrade.SoakInterrupted:
			return "Soak interrupted"
		default:
			return "Soaking"
		}
	case c.Labels[api.PinVersionLabel] != "":
		return "Pinned"
	case c.Spec.DisableUpgrades:
		return "Automatic disabled"
	case c.Status.UpgradeQueue != nil && c.Status.UpgradeQueue.UnhealthySince != nil:
		return "Unhealthy"
	case c.Status.UpgradeQueue != nil && c.Status.UpgradeQueue.WaitingSince != nil:
		return "Queued"
	default:
		return "Stable"
	}
}

func (l *lab) observeTimeline(row clusterView) {
	message := fmt.Sprintf("%s · %s", row.Status, row.Channel)
	if row.Version != "" {
		message += " · running " + row.Version
	}
	if row.Desired != "" && row.Desired != row.Version {
		message += " → " + row.Desired
	}
	if row.Armed != "" {
		message += " · armed " + string(row.Armed)
	}
	if row.FaultTriggered {
		message += " · injected " + string(row.Fault)
	}
	if l.previous[row.Name] == message {
		return
	}
	l.previous[row.Name] = message
	events := append(l.timelines[row.Name], timelineEvent{At: l.sim.Clock.Now(), Message: message})
	if len(events) > 80 {
		events = slices.Clone(events[len(events)-80:])
	}
	l.timelines[row.Name] = events
}

func (l *lab) forgetDeleted(present map[string]bool) {
	for uid := range l.sim.Clusters {
		if !present[uid] {
			l.sim.Forget(uid)
		}
	}
}

func (l *lab) releaseRows(ctx context.Context, channel string) ([]releaseView, error) {
	if _, ok := l.source.graphs[channel]; !ok {
		return nil, fmt.Errorf("unknown channel %s", channel)
	}
	var current api.Channel
	err := l.client.Get(ctx, api.ChannelKey(channel), &current)
	if client.IgnoreNotFound(err) != nil {
		return nil, err
	}
	nodes := l.source.releases(channel)
	output := make([]releaseView, 0, len(nodes))
	for _, node := range nodes {
		key := evidenceKey(node)
		evidence := "none"
		if proof, exists := l.source.evidence[key]; exists {
			if proof.Passed {
				evidence = "passed"
			} else {
				evidence = "failed"
			}
		}
		result := evidence
		if l.source.pending[key] {
			result = "pending"
		}
		output = append(output, releaseView{
			Version: node.Version, Image: node.Image, ListedSince: listedSince(current.Status, node.Version),
			Excluded: l.source.exclusions[channel][node.Version],
			Blocked:  slices.Contains(current.Status.ExcludedVersions, node.Version), CI: result, Evidence: evidence,
		})
	}
	return output, nil
}
