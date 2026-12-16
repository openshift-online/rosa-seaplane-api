package upgradelab

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"time"

	apiDB "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
)

type action struct {
	Kind             string             `json:"kind"`
	Name             string             `json:"name,omitempty"`
	Channel          string             `json:"channel,omitempty"`
	Channels         []string           `json:"channels,omitempty"`
	Count            int                `json:"count,omitempty"`
	Version          string             `json:"version,omitempty"`
	Image            string             `json:"image,omitempty"`
	Mode             string             `json:"mode,omitempty"`
	Excluded         *bool              `json:"excluded,omitempty"`
	CI               string             `json:"ci,omitempty"`
	Policy           *channelPolicyEdit `json:"policy,omitempty"`
	ZOffsets         *tierOffsets       `json:"zOffsets,omitempty"`
	DayOffset        *int               `json:"dayOffset,omitempty"`
	Days             int                `json:"days,omitempty"`
	Settings         *timing            `json:"settings,omitempty"`
	Pin              *string            `json:"pin,omitempty"`
	Disable          *bool              `json:"disable,omitempty"`
	Acknowledgements []string           `json:"acknowledgements,omitempty"`
	Failure          fleetsim.Failure   `json:"failure,omitempty"`
}

type channelPolicyEdit struct {
	channelPolicy
	// Retain the input shape used by older scenario exports.
	LegacyZOffset *int `json:"zOffset,omitempty"`
}

type recordedAction struct {
	AfterMS int64  `json:"afterMs"`
	Action  action `json:"action"`
}

type scenario struct {
	Version int              `json:"version"`
	Seed    string           `json:"seed"`
	Actions []recordedAction `json:"actions"`
}

const scenarioVersion = 2

func (l *lab) perform(ctx context.Context, a action) (string, error) {
	handle := a.handler()
	if handle == nil {
		return "", fmt.Errorf("unknown action %q", a.Kind)
	}
	return handle(ctx, l)
}

// Scenario import can check that each action has a handler without executing it.
func (a action) handler() func(context.Context, *lab) (string, error) {
	switch a.Kind {
	case "release", "channel-source", "add-release":
		return func(_ context.Context, l *lab) (string, error) { return l.updateSources(a) }
	case "gitops":
		return func(_ context.Context, l *lab) (string, error) { return l.applyPolicy(a) }
	case "advance-date":
		return func(ctx context.Context, l *lab) (string, error) { return l.advanceDate(ctx, a.Days) }
	case "settings":
		return func(_ context.Context, l *lab) (string, error) { return l.applySettings(a) }
	case "provision":
		return func(ctx context.Context, l *lab) (string, error) { return l.provision(ctx, a.Channel, a.Count) }
	case "cluster":
		return func(ctx context.Context, l *lab) (string, error) { return l.patchCluster(ctx, a) }
	case "delete":
		return func(ctx context.Context, l *lab) (string, error) {
			if err := l.platform(ctx, http.MethodDelete, clusterPath(a.Name), nil, nil); err != nil {
				return "", err
			}
			return "Deletion requested for " + a.Name, nil
		}
	case "arm", "recover":
		return func(ctx context.Context, l *lab) (string, error) { return l.changeFailure(ctx, a) }
	default:
		return nil
	}
}

func (l *lab) applySettings(a action) (string, error) {
	if a.Settings == nil {
		return "", fmt.Errorf("settings are required")
	}
	next := *a.Settings
	if next.DefaultProvisionCount == 0 {
		// Earlier scenario exports did not include a provision count.
		next.DefaultProvisionCount = l.settings.DefaultProvisionCount
	}
	if err := next.validate(); err != nil {
		return "", err
	}
	// Lowering the cap lets current slot holders finish.
	l.settings = next
	l.applySchedulerSettings()
	return "Timing and limits applied", nil
}

func (l *lab) advanceDate(ctx context.Context, days int) (string, error) {
	if days < 1 || days > 365 {
		return "", fmt.Errorf("enter a date advance between 1 and 365 days")
	}
	if l.catalogNow().AddDate(0, 0, days).Year() > 9999 {
		return "", fmt.Errorf("the catalog date is outside the supported range")
	}
	// Let the catalog observe a just-published release before aging it.
	if l.sourceError != "" || !l.sim.Clock.Now().Before(l.nextPublish) {
		if err := l.publishChannels(ctx); err != nil {
			l.sourceError = err.Error()
			return "", fmt.Errorf("cannot advance the catalog date: %w", err)
		}
	}
	l.calendarDays += days
	l.nextPublish = l.sim.Clock.Now()
	return "Catalog date advanced to " + l.catalogNow().Format("2006-01-02"), nil
}

func (l *lab) updateSources(a action) (string, error) {
	s := l.source
	if _, exists := s.graphs[a.Channel]; !exists {
		return "", fmt.Errorf("unknown Cincinnati channel %q", a.Channel)
	}
	message := "Updated Cincinnati and CI inputs for " + a.Channel
	switch a.Kind {
	case "channel-source":
		switch a.Mode {
		case "online", "unlisted", "offline":
			s.mode[a.Channel] = a.Mode
		default:
			return "", fmt.Errorf("unknown source mode %q", a.Mode)
		}
	case "add-release":
		published, err := l.addRelease(a)
		if err != nil {
			return "", err
		}
		message = "Published " + a.Version + " to " + strings.Join(published, ", ")
	case "release":
		node, found := s.release(a.Channel, a.Version)
		if !found {
			return "", fmt.Errorf("unknown release %q on %s", a.Version, a.Channel)
		}
		if err := validateCI(a.CI); err != nil {
			return "", err
		}
		if a.Excluded != nil {
			s.exclusions[a.Channel][a.Version] = *a.Excluded
		}
		s.setEvidence(node, a.CI)
	}
	if err := s.publish(); err != nil {
		return "", err
	}
	l.nextPublish = l.sim.Clock.Now()
	return message, nil
}

func validateCI(state string) error {
	switch state {
	case "", "passed", "failed", "pending", "none":
		return nil
	default:
		return fmt.Errorf("unknown CI result %q", state)
	}
}

func (s *sources) setEvidence(node graphNode, result string) {
	key := evidenceKey(node)
	switch result {
	case "pending":
		// A pending run leaves the most recent finished result in the feed.
		s.pending[key] = true
	case "none":
		delete(s.pending, key)
		delete(s.evidence, key)
	case "passed", "failed":
		delete(s.pending, key)
		s.evidence[key] = controller.PromotionEvidence{Image: node.Image, Passed: result == "passed"}
	}
}

func (l *lab) addRelease(a action) ([]string, error) {
	if err := validateCI(a.CI); err != nil {
		return nil, err
	}
	v, err := version.ParseSemantic(a.Version)
	if err != nil || v.String() != a.Version || v.PreRelease() != "" {
		return nil, fmt.Errorf("enter a stable release version such as 4.20.50")
	}
	node := graphNode{Version: a.Version, Image: strings.TrimSpace(a.Image)}
	if !belongsTo(a.Channel, node) {
		return nil, fmt.Errorf("%s is outside the minor version of %s", a.Version, a.Channel)
	}
	available := l.source.releaseChannels(a.Channel)
	targets, err := publicationTargets(a, available)
	if err != nil {
		return nil, err
	}
	var added []string
	for _, channel := range available {
		existing, found := l.source.release(channel, a.Version)
		if !found {
			if slices.Contains(targets, channel) {
				added = append(added, channel)
			}
			continue
		}
		if node.Image == "" {
			node.Image = existing.Image
		}
		if node.Image != existing.Image {
			return nil, fmt.Errorf("%s already uses a different image on %s", a.Version, channel)
		}
	}
	if len(added) == 0 {
		return nil, fmt.Errorf("%s already exists on the selected channels", a.Version)
	}
	if node.Image == "" {
		node.Image = "registry.example.invalid/upgrade-lab/release:" + a.Version
	}
	if previous := l.sim.VersionsByImage[node.Image]; previous != "" && previous != node.Version {
		return nil, fmt.Errorf("that image already represents %s", previous)
	}
	for _, channel := range added {
		node.Metadata = map[string]string{membershipKey: channel}
		g := l.source.graphs[channel]
		g.Nodes = append(g.Nodes, node)
		l.source.graphs[channel] = g
	}
	l.sim.VersionsByImage[node.Image] = node.Version
	l.source.setEvidence(node, a.CI)
	return added, nil
}

func publicationTargets(a action, available []string) ([]string, error) {
	targets := a.Channels
	if targets == nil {
		// Older scenario exports used the selected channel to choose the tiers.
		if strings.HasPrefix(a.Channel, "fast-") {
			return []string{a.Channel}, nil
		}
		return available, nil
	}
	if len(targets) == 0 {
		return nil, fmt.Errorf("select at least one tier to publish to")
	}
	for _, target := range targets {
		if !slices.Contains(available, target) {
			return nil, fmt.Errorf("%s is outside the available channels for %s", target, a.Channel)
		}
	}
	return targets, nil
}

func (l *lab) applyPolicy(a action) (string, error) {
	if a.Policy == nil && a.ZOffsets == nil && a.DayOffset == nil {
		return "", fmt.Errorf("a channel policy or rollout settings are required")
	}
	s := l.source
	policies, zOffsets, dayOffset := s.policies, s.zOffsets, s.dayOffset
	if a.Policy != nil {
		if _, exists := policies[a.Channel]; !exists {
			return "", fmt.Errorf("unknown rollout channel %q", a.Channel)
		}
		if a.Policy.MinVersion != "" && !belongsTo(a.Channel, graphNode{Version: a.Policy.MinVersion}) {
			return "", fmt.Errorf("minimum version must belong to %s", a.Channel)
		}
		policies = maps.Clone(policies)
		policies[a.Channel] = a.Policy.channelPolicy
		if a.Policy.LegacyZOffset != nil {
			tier, _, _ := strings.Cut(a.Channel, "-")
			switch tier {
			case "stable", "eus":
				zOffsets.Stable, zOffsets.EUS = *a.Policy.LegacyZOffset, *a.Policy.LegacyZOffset
			case "fast":
				zOffsets.Fast = *a.Policy.LegacyZOffset
			}
		}
	}
	if a.ZOffsets != nil {
		zOffsets = *a.ZOffsets
	}
	if a.DayOffset != nil {
		dayOffset = *a.DayOffset
	}
	for _, offset := range []int{zOffsets.Stable, zOffsets.EUS, zOffsets.Fast} {
		if offset < 0 || offset > 100 {
			return "", fmt.Errorf("tier Z-offsets must be between 0 and 100")
		}
	}
	if dayOffset < 0 || dayOffset > 365 {
		return "", fmt.Errorf("regional day-offset must be between 0 and 365")
	}
	previousPolicies, previousZOffsets, previousDayOffset := s.policies, s.zOffsets, s.dayOffset
	s.policies, s.zOffsets, s.dayOffset = policies, zOffsets, dayOffset
	catalog, err := s.catalog(l.base, l.sim.Clock.Now())
	if err != nil {
		s.policies, s.zOffsets, s.dayOffset = previousPolicies, previousZOffsets, previousDayOffset
		return "", err
	}
	l.publisher.Catalog = catalog
	s.revision++
	l.nextPublish = l.sim.Clock.Now()
	return fmt.Sprintf("GitOps revision %d applied", s.revision), nil
}

type batchError struct {
	created int
	err     error
}

func (e *batchError) Error() string { return fmt.Sprintf("created %d clusters: %s", e.created, e.err) }
func (e *batchError) Unwrap() error { return e.err }

func (l *lab) provision(ctx context.Context, channel string, count int) (string, error) {
	if count < 1 || count > maxFleet {
		return "", fmt.Errorf("enter a count between 1 and %d", maxFleet)
	}
	if count > maxFleet-len(l.sim.Clusters) {
		return "", fmt.Errorf("the local management cluster holds %d clusters", maxFleet)
	}
	for i := range count {
		if err := l.createCluster(ctx, channel); err != nil {
			return "", &batchError{created: i, err: err}
		}
	}
	return fmt.Sprintf("Requested %d cluster(s) on %s", count, channel), nil
}

func (l *lab) createCluster(ctx context.Context, channel string) error {
	name := fmt.Sprintf("cluster-%03d", l.nextName)
	cluster := apiDB.InternalToPublicCluster(fleetsim.ClusterTemplate(name))
	cluster.ObjectMeta = metav1.ObjectMeta{Name: name}
	cluster.Spec.Channel = channel
	cluster.Spec.HostedCluster.Release.Image = ""
	cluster.Spec.HostedCluster.IssuerURL = ""
	if err := l.platform(ctx, http.MethodPost, "/api/v0/clusters", cluster, cluster); err != nil {
		return err
	}
	l.nextName++
	if cluster.UID == "" {
		return fmt.Errorf("created %s without a UID in the API response", name)
	}
	l.sim.AddCluster(string(cluster.UID), fleetsim.Behavior{
		InstallAfter: seconds(l.settings.InstallSeconds), UpgradeAfter: seconds(l.settings.UpgradeSeconds),
	})
	return nil
}

func clusterPath(name string) string { return "/api/v0/clusters/" + url.PathEscape(name) }

func (l *lab) patchCluster(ctx context.Context, a action) (string, error) {
	spec := make(map[string]any)
	if a.Channel != "" {
		spec["channel"] = a.Channel
		spec["upgradeAcknowledgements"] = a.Acknowledgements
	}
	if a.Pin != nil {
		spec["pinVersion"] = *a.Pin
	}
	if a.Disable != nil {
		spec["disableUpgrades"] = *a.Disable
	}
	if len(spec) == 0 {
		return "", fmt.Errorf("choose a cluster change")
	}
	if err := l.platform(ctx, http.MethodPatch, clusterPath(a.Name), map[string]any{"spec": spec}, nil); err != nil {
		return "", err
	}
	return "Updated " + a.Name + " through the Platform API", nil
}

func (l *lab) platform(ctx context.Context, method, path string, body, result any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, method, path, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(middleware.HeaderAccountID, account)
	request.Header.Set(middleware.HeaderCallerARN, principal)
	response := httptest.NewRecorder()
	l.api.ServeHTTP(response, request)
	if response.Code >= 200 && response.Code < 300 {
		if result != nil {
			return json.Unmarshal(response.Body.Bytes(), result)
		}
		return nil
	}
	var status metav1.Status
	if json.Unmarshal(response.Body.Bytes(), &status) == nil {
		if status.Details != nil && len(status.Details.Causes) != 0 {
			cause := status.Details.Causes[0]
			return fmt.Errorf("request rejected by the Platform API (%d): %s", response.Code, cause.Message)
		}
		if status.Message != "" {
			return fmt.Errorf("request rejected by the Platform API (%d): %s", response.Code, status.Message)
		}
	}
	return fmt.Errorf("request rejected by the Platform API (HTTP %d)", response.Code)
}

func (l *lab) changeFailure(ctx context.Context, a action) (string, error) {
	cluster, err := l.lookup(ctx, a.Name)
	if err != nil {
		return "", err
	}
	uid := string(cluster.UID)
	simulated := l.sim.Clusters[uid]
	if simulated == nil {
		return "", fmt.Errorf("no simulated HostedCluster for %s", a.Name)
	}
	if a.Kind == "recover" {
		if err := l.sim.Recover(ctx, uid); err != nil {
			return "", err
		}
		return "Reported healthy for " + a.Name, nil
	}
	if err := simulated.Arm(a.Failure, max(time.Second, seconds(l.settings.SoakSeconds)/3)); err != nil {
		return "", err
	}
	if a.Failure == "" {
		return "Cleared armed failure for " + a.Name, nil
	}
	return "Armed the next upgrade for " + a.Name, nil
}
