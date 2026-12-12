package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
)

const channelCatalogLabel = "seaplane.io/release-catalog"

type ReleaseCatalogConfig struct {
	CincinnatiURL       string                       `json:"cincinnatiURL"`
	SippyURL            string                       `json:"sippyURL,omitempty"`
	Architecture        string                       `json:"architecture"`
	DiscoveryChannels   []string                     `json:"discoveryChannels"`
	NightlyChannels     []string                     `json:"nightlyChannels,omitempty"`
	RegionalDayOffset   int                          `json:"regionalDayOffset"`
	PlatformRiskPattern string                       `json:"platformRiskPattern,omitempty"`
	EvidenceURL         string                       `json:"evidenceURL,omitempty"`
	Evidence            map[string]PromotionEvidence `json:"evidence,omitempty"`
	Rules               []ReleaseChannelRule         `json:"rules"`
}

type ReleaseChannelRule struct {
	Match   string `json:"match"`
	ZOffset int    `json:"zOffset"`
	api.ChannelSpec
}

type PromotionEvidence = upgrades.PromotionEvidence

type ReleaseCatalog struct {
	config       ReleaseCatalogConfig
	client       *http.Client
	patterns     []*regexp.Regexp
	platformRisk *regexp.Regexp
}

func NewReleaseCatalog(config ReleaseCatalogConfig, client *http.Client) (*ReleaseCatalog, error) {
	if config.RegionalDayOffset < 0 || len(config.Rules) == 0 {
		return nil, fmt.Errorf("catalog requires channel rules and a non-negative day offset")
	}
	if len(config.DiscoveryChannels) > 0 && config.CincinnatiURL == "" {
		return nil, fmt.Errorf("Cincinnati URL is required for channel discovery")
	}
	if len(config.NightlyChannels) > 0 && config.SippyURL == "" {
		return nil, fmt.Errorf("Sippy URL is required for nightly channels")
	}
	if config.Architecture == "" {
		config.Architecture = "amd64"
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	source := &ReleaseCatalog{config: config, client: client}
	for _, rule := range config.Rules {
		if rule.Match == "" || rule.ZOffset < 0 {
			return nil, fmt.Errorf("channel rule requires a match and non-negative Z-offset")
		}
		pattern, err := regexp.Compile("^(?:" + rule.Match + ")$")
		if err != nil {
			return nil, fmt.Errorf("compile channel rule %q: %w", rule.Match, err)
		}
		source.patterns = append(source.patterns, pattern)
	}
	if config.PlatformRiskPattern != "" {
		var err error
		source.platformRisk, err = regexp.Compile(config.PlatformRiskPattern)
		if err != nil {
			return nil, fmt.Errorf("compile platform risk pattern: %w", err)
		}
	}
	return source, nil
}

type cincinnatiGraph struct {
	Nodes []struct {
		Version  string            `json:"version"`
		Payload  string            `json:"payload"`
		Metadata map[string]string `json:"metadata"`
	} `json:"nodes"`
	ConditionalEdges []struct {
		Edges []struct {
			To string `json:"to"`
		} `json:"edges"`
		Risks []struct {
			Name          string `json:"name"`
			MatchingRules []struct {
				Type string `json:"type"`
			} `json:"matchingRules"`
		} `json:"risks"`
	} `json:"conditionalEdges"`
}

func (s *ReleaseCatalog) Channels(ctx context.Context, now time.Time, published []api.Channel) ([]api.Channel, error) {
	proof := maps.Clone(s.config.Evidence)
	if s.config.EvidenceURL != "" {
		proof = make(map[string]PromotionEvidence)
		if err := s.getJSON(ctx, s.config.EvidenceURL, &proof); err != nil {
			return nil, fmt.Errorf("load promotion evidence: %w", err)
		}
	}
	graphs := make(map[string]cincinnatiGraph)
	names := make(map[string]bool)
	for _, name := range s.config.DiscoveryChannels {
		graph, err := s.graph(ctx, name)
		if err != nil {
			return nil, err
		}
		graphs[name], names[name] = graph, true
		for _, node := range graph.Nodes {
			for _, candidate := range strings.Split(node.Metadata["io.openshift.upgrades.graph.release.channels"], ",") {
				names[strings.TrimSpace(candidate)] = true
			}
		}
	}
	for _, name := range s.config.NightlyChannels {
		names[name] = true
	}
	var channels []api.Channel
	previous := make(map[string]api.ChannelStatus, len(published))
	for _, channel := range published {
		previous[channel.Name] = channel.Status
	}
	for name := range names {
		group, major, minor, ok := api.ChannelMinor(name)
		if !ok {
			continue
		}
		rule := s.rule(name)
		if rule == nil {
			continue
		}
		channel := api.Channel{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{channelCatalogLabel: "true"}}, Spec: rule.ChannelSpec}
		if group == "nightly" && slices.Contains(s.config.NightlyChannels, name) {
			if err := s.nightlies(ctx, &channel, major, minor, proof); err != nil {
				return nil, err
			}
			channel.Status.Default = chooseNightlyDefault(channel.Status.Releases, proof, rule.ZOffset, s.config.RegionalDayOffset, rule.MinVersion, now)
		} else {
			graph, loaded := graphs[name]
			if !loaded {
				var err error
				graph, err = s.graph(ctx, name)
				if err != nil {
					return nil, err
				}
			}
			s.readGraph(&channel, graph, uint(major), uint(minor))
			channel.Status.ListedSince = make(map[string]metav1.Time, len(channel.Status.Releases))
			for _, release := range channel.Status.Releases {
				date := previous[name].ListedSince[release.Version]
				if date.IsZero() {
					date = metav1.NewTime(now.Truncate(time.Second))
				}
				channel.Status.ListedSince[release.Version] = date
			}
			channel.Status.Default, channel.Status.FloorUnavailable = chooseDefaultRelease(channel.Status, proof,
				rule.ZOffset, s.config.RegionalDayOffset, rule.MinVersion, now)
		}
		channels = append(channels, channel)
	}
	slices.SortFunc(channels, func(a, b api.Channel) int { return strings.Compare(a.Name, b.Name) })
	return channels, nil
}

func (s *ReleaseCatalog) rule(name string) *ReleaseChannelRule {
	for i, pattern := range s.patterns {
		if pattern.MatchString(name) {
			return &s.config.Rules[i]
		}
	}
	return nil
}

func (s *ReleaseCatalog) graph(ctx context.Context, name string) (cincinnatiGraph, error) {
	var graph cincinnatiGraph
	query := url.Values{"arch": []string{s.config.Architecture}, "channel": []string{name}}
	if err := s.getJSON(ctx, strings.TrimRight(s.config.CincinnatiURL, "/")+"/api/upgrades_info/v1/graph?"+query.Encode(), &graph); err != nil {
		return graph, fmt.Errorf("get Cincinnati channel %s: %w", name, err)
	}
	return graph, nil
}

func (s *ReleaseCatalog) readGraph(channel *api.Channel, graph cincinnatiGraph, major, minor uint) {
	for _, node := range graph.Nodes {
		membership := node.Metadata["io.openshift.upgrades.graph.release.channels"]
		if membership != "" && !slices.ContainsFunc(strings.Split(membership, ","), func(name string) bool { return strings.TrimSpace(name) == channel.Name }) {
			continue
		}
		parsed, err := version.ParseSemantic(node.Version)
		if err == nil && parsed.Major() == major && parsed.Minor() == minor && node.Payload != "" {
			channel.Status.Releases = append(channel.Status.Releases, api.ChannelRelease{Version: node.Version, Image: node.Payload})
		}
	}
	for _, group := range graph.ConditionalEdges {
		blocked := false
		for _, risk := range group.Risks {
			blocked = blocked || (s.platformRisk != nil && s.platformRisk.MatchString(risk.Name)) ||
				slices.ContainsFunc(risk.MatchingRules, func(rule struct {
					Type string `json:"type"`
				}) bool {
					return rule.Type == "Always"
				})
		}
		if blocked {
			for _, edge := range group.Edges {
				channel.Status.ExcludedVersions = append(channel.Status.ExcludedVersions, edge.To)
			}
		}
	}
	slices.Sort(channel.Status.ExcludedVersions)
	channel.Status.ExcludedVersions = slices.Compact(channel.Status.ExcludedVersions)
}

func (s *ReleaseCatalog) nightlies(ctx context.Context, channel *api.Channel, major, minor int, proof map[string]PromotionEvidence) error {
	var tags []struct {
		Tag          string    `json:"release_tag"`
		Phase        string    `json:"phase"`
		Stream       string    `json:"stream"`
		Architecture string    `json:"architecture"`
		ReleasedAt   time.Time `json:"release_time"`
	}
	endpoint := fmt.Sprintf("%s/api/releases/tags?release=%d.%d", strings.TrimRight(s.config.SippyURL, "/"), major, minor)
	if err := s.getJSON(ctx, endpoint, &tags); err != nil {
		return fmt.Errorf("get Sippy nightlies: %w", err)
	}
	for _, tag := range tags {
		if evidence := proof[tag.Tag]; tag.Stream == "nightly" && tag.Phase == "Accepted" && tag.Architecture == s.config.Architecture && evidence.Image != "" {
			channel.Status.Releases = append(channel.Status.Releases, api.ChannelRelease{Version: tag.Tag, Image: evidence.Image})
			if !tag.ReleasedAt.IsZero() {
				evidence.ReleasedAt = tag.ReleasedAt
				proof[tag.Tag] = evidence
			}
		}
	}
	return nil
}

func (s *ReleaseCatalog) getJSON(ctx context.Context, endpoint string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("release endpoint returned %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func chooseDefaultRelease(status api.ChannelStatus, proof map[string]PromotionEvidence, zOffset, dayOffset int, floor string, now time.Time) (*api.ChannelRelease, bool) {
	type candidate struct {
		release           api.ChannelRelease
		version           *version.Version
		conflictingImages bool
	}
	releases := make(map[string]candidate)
	var newestPatch uint
	for _, release := range status.Releases {
		v, err := version.ParseSemantic(release.Version)
		if err != nil || v.PreRelease() != "" || release.Image == "" {
			continue
		}
		if first, listed := releases[release.Version]; listed {
			first.conflictingImages = first.conflictingImages || first.release.Image != release.Image
			releases[release.Version] = first
		} else {
			releases[release.Version] = candidate{release: release, version: v}
		}
		newestPatch = max(newestPatch, v.Patch())
	}
	usable := func(option candidate) bool {
		return !option.conflictingImages && !slices.Contains(status.ExcludedVersions, option.release.Version)
	}
	var normal *candidate
	deadline := now.UTC().AddDate(0, 0, -dayOffset)
	if uint(zOffset) <= newestPatch {
		landing := newestPatch - uint(zOffset)
		for _, option := range releases {
			evidence := proof[option.release.Version]
			listed := status.ListedSince[option.release.Version]
			if option.version.Patch() <= landing && usable(option) &&
				evidence.Image == option.release.Image && evidence.Passed &&
				(dayOffset == 0 || !listed.IsZero() && !listed.Time.After(deadline)) &&
				(normal == nil || normal.version.LessThan(option.version)) {
				normal = &option
			}
		}
	}
	var target *api.ChannelRelease
	if normal != nil {
		target = &normal.release
	}
	if floor == "" {
		return target, false
	}
	minimum, err := version.ParseSemantic(floor)
	if err != nil || minimum.PreRelease() != "" {
		return target, true
	}
	if normal != nil && !normal.version.LessThan(minimum) {
		return target, false
	}
	option, listed := releases[floor]
	evidence := proof[floor]
	if listed && usable(option) && (evidence.Image != option.release.Image || evidence.Passed) {
		return &option.release, false
	}
	return target, true
}

func chooseNightlyDefault(releases []api.ChannelRelease, proof map[string]PromotionEvidence, zOffset, dayOffset int, floor string, now time.Time) *api.ChannelRelease {
	type candidate struct {
		release api.ChannelRelease
		version *version.Version
	}
	var candidates []candidate
	for _, release := range releases {
		if parsed, err := version.ParseSemantic(release.Version); err == nil && release.Image != "" {
			candidates = append(candidates, candidate{release, parsed})
		}
	}
	slices.SortFunc(candidates, func(a, b candidate) int {
		switch {
		case a.version.LessThan(b.version):
			return 1
		case b.version.LessThan(a.version):
			return -1
		default:
			return strings.Compare(a.release.Image, b.release.Image)
		}
	})
	eligible := func(option candidate) bool {
		evidence := proof[option.release.Version]
		return evidence.Passed && evidence.Image == option.release.Image && !evidence.ReleasedAt.After(now)
	}
	var normal *candidate
	deadline := now.AddDate(0, 0, -dayOffset)
	for i := zOffset; i < len(candidates); i++ {
		option := &candidates[i]
		released := proof[option.release.Version].ReleasedAt
		if eligible(*option) && (dayOffset == 0 || (!released.IsZero() && !released.After(deadline))) {
			normal = option
			break
		}
	}
	if floor == "" {
		if normal == nil {
			return nil
		}
		return &normal.release
	}
	minimum, err := version.ParseSemantic(floor)
	if err != nil {
		return nil
	}
	if normal != nil && !normal.version.LessThan(minimum) {
		return &normal.release
	}
	for i := len(candidates) - 1; i >= 0; i-- {
		option := &candidates[i]
		if !option.version.LessThan(minimum) && eligible(*option) {
			return &option.release
		}
	}
	return nil
}
