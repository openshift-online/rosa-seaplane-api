package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

var errSourceNotListed = errors.New("release source did not list the channel")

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
	proof := s.config.Evidence
	var proofErr error
	if s.config.EvidenceURL != "" {
		proof = make(map[string]PromotionEvidence)
		if err := s.getJSON(ctx, s.config.EvidenceURL, &proof); err != nil {
			proofErr = fmt.Errorf("load promotion evidence: %w", err)
		}
	}
	graphs := make(map[string]cincinnatiGraph)
	listed := make(map[string]bool)
	names := make(map[string]bool)
	var discoveryErr error
	for _, name := range s.config.DiscoveryChannels {
		names[name] = true
		graph, err := s.graph(ctx, name)
		if err != nil {
			if !errors.Is(err, errSourceNotListed) {
				discoveryErr = errors.Join(discoveryErr, err)
			}
			continue
		}
		graphs[name], listed[name] = graph, true
		for _, node := range graph.Nodes {
			for _, candidate := range strings.Split(node.Metadata["io.openshift.upgrades.graph.release.channels"], ",") {
				candidate = strings.TrimSpace(candidate)
				listed[candidate], names[candidate] = true, true
			}
		}
	}

	previous := make(map[string]*api.Channel, len(published))
	for i := range published {
		channel := &published[i]
		previous[channel.Name] = channel
		if channel.Labels[channelCatalogLabel] == "true" {
			names[channel.Name] = true
		}
	}
	for _, name := range s.config.NightlyChannels {
		names[name] = true
	}

	var channels []api.Channel
	reconcileErr := errors.Join(proofErr, discoveryErr)
	for name := range names {
		group, major, minor, ok := api.ChannelMinor(name)
		if !ok {
			continue
		}
		prior := previous[name]
		rule := s.rule(name)
		if rule == nil && (prior == nil || prior.Labels[channelCatalogLabel] != "true") {
			continue
		}
		channel := api.Channel{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{channelCatalogLabel: "true"}}}
		if prior != nil {
			channel.Spec = prior.Spec
		}
		isListed := listed[name]
		sourceErr := proofErr
		switch {
		case sourceErr != nil:
		case group == "nightly":
			isListed = false
			if slices.Contains(s.config.NightlyChannels, name) {
				sourceErr = s.nightlies(ctx, &channel, major, minor, proof)
				if errors.Is(sourceErr, errSourceNotListed) {
					sourceErr = nil
				}
				isListed = len(channel.Status.Releases) != 0
			}
		case discoveryErr != nil:
			sourceErr = discoveryErr
		case isListed:
			graph, loaded := graphs[name]
			if !loaded {
				graph, sourceErr = s.graph(ctx, name)
			}
			if errors.Is(sourceErr, errSourceNotListed) {
				sourceErr, isListed = nil, false
			}
			if sourceErr == nil && isListed {
				s.readGraph(&channel, graph, uint(major), uint(minor))
			}
		}
		if sourceErr != nil {
			if prior != nil {
				channel.Status = *prior.Status.DeepCopy()
			}
			channel.Status.Conditions = []metav1.Condition{
				catalogCondition(api.ChannelCatalogReady, false, "SourcesReadable", "SourceUnreadable"),
			}
			if proofErr == nil && discoveryErr == nil || group == "nightly" && proofErr == nil {
				reconcileErr = errors.Join(reconcileErr, sourceErr)
			}
			channels = append(channels, channel)
			continue
		}
		if !isListed && (prior == nil || prior.Labels[channelCatalogLabel] != "true") {
			continue
		}
		if rule != nil {
			channel.Spec = rule.ChannelSpec
		}
		channel.Status.Conditions = []metav1.Condition{
			catalogCondition(api.ChannelListed, isListed, "InReleaseSource", "RemovedFromReleaseSource"),
			catalogCondition(api.ChannelAllowed, rule != nil, "MatchesAllowlist", "NoAllowlistMatch"),
			catalogCondition(api.ChannelCatalogReady, true, "SourcesReadable", "SourceUnreadable"),
		}
		if isListed {
			if channel.Status.ListedSince == nil {
				channel.Status.ListedSince = make(map[string]metav1.Time, len(channel.Status.Releases))
			}
			for _, release := range channel.Status.Releases {
				date := channel.Status.ListedSince[release.Version]
				if prior != nil && date.IsZero() {
					date = prior.Status.ListedSince[release.Version]
				}
				if date.IsZero() {
					date = metav1.NewTime(now.Truncate(time.Second))
				}
				channel.Status.ListedSince[release.Version] = date
			}
			if rule != nil {
				channel.Status.Default, channel.Status.FloorUnavailable = chooseDefaultRelease(channel.Status, proof,
					rule.ZOffset, s.config.RegionalDayOffset, rule.MinVersion, now, group == "nightly" || group == "candidate")
			}
		}
		channels = append(channels, channel)
	}
	slices.SortFunc(channels, func(a, b api.Channel) int { return strings.Compare(a.Name, b.Name) })
	return channels, reconcileErr
}

func catalogCondition(kind string, ok bool, yes, no string) metav1.Condition {
	if ok {
		return metav1.Condition{Type: kind, Status: metav1.ConditionTrue, Reason: yes}
	}
	return metav1.Condition{Type: kind, Status: metav1.ConditionFalse, Reason: no}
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
		Tag          string `json:"release_tag"`
		Phase        string `json:"phase"`
		Stream       string `json:"stream"`
		Architecture string `json:"architecture"`
		Image        string `json:"pull_spec"`
	}
	endpoint := fmt.Sprintf("%s/api/releases/tags?release=%d.%d", strings.TrimRight(s.config.SippyURL, "/"), major, minor)
	if err := s.getJSON(ctx, endpoint, &tags); err != nil {
		return fmt.Errorf("get Sippy nightlies: %w", err)
	}
	for _, tag := range tags {
		if tag.Stream != "nightly" || tag.Phase != "Accepted" || tag.Architecture != s.config.Architecture {
			continue
		}
		v, err := version.ParseSemantic(tag.Tag)
		if err != nil || v.Major() != uint(major) || v.Minor() != uint(minor) {
			continue
		}
		image := tag.Image
		if image == "" {
			image = proof[tag.Tag].Image
		}
		channel.Status.Releases = append(channel.Status.Releases, api.ChannelRelease{Version: tag.Tag, Image: image})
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
	if resp.StatusCode == http.StatusNotFound {
		return errSourceNotListed
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("release endpoint returned %s", resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func chooseDefaultRelease(status api.ChannelStatus, proof map[string]PromotionEvidence, zOffset, dayOffset int, floor string, now time.Time, countReleases bool) (*api.ChannelRelease, bool) {
	type candidate struct {
		release           api.ChannelRelease
		version           *version.Version
		conflictingImages bool
	}
	releases := make(map[string]candidate)
	var newestPatch uint
	for _, release := range status.Releases {
		v, err := version.ParseSemantic(release.Version)
		if err != nil || (!countReleases && v.PreRelease() != "") {
			continue
		}
		if first, listed := releases[release.Version]; listed {
			if first.release.Image == "" {
				first.release.Image = release.Image
			} else if release.Image != "" && first.release.Image != release.Image {
				first.conflictingImages = true
			}
			releases[release.Version] = first
		} else {
			releases[release.Version] = candidate{release: release, version: v}
		}
		newestPatch = max(newestPatch, v.Patch())
	}
	usable := func(option candidate) bool {
		return option.release.Image != "" && !option.conflictingImages && !slices.Contains(status.ExcludedVersions, option.release.Version)
	}
	ordered := make([]candidate, 0, len(releases))
	for _, option := range releases {
		ordered = append(ordered, option)
	}
	slices.SortFunc(ordered, func(a, b candidate) int {
		switch {
		case a.version.LessThan(b.version):
			return 1
		case b.version.LessThan(a.version):
			return -1
		default:
			return strings.Compare(a.release.Version, b.release.Version)
		}
	})
	start := zOffset
	if !countReleases {
		start = len(ordered)
		if uint(zOffset) <= newestPatch {
			landing := newestPatch - uint(zOffset)
			for i, option := range ordered {
				if option.version.Patch() <= landing {
					start = i
					break
				}
			}
		}
	}
	var normal *candidate
	deadline := now.UTC().AddDate(0, 0, -dayOffset)
	for i := start; i < len(ordered); i++ {
		option := &ordered[i]
		evidence, present := upgrades.EvidenceFor(proof, option.release)
		listed := status.ListedSince[option.release.Version]
		if usable(*option) && present && evidence.Passed &&
			(dayOffset == 0 || !listed.IsZero() && !listed.Time.After(deadline)) {
			normal = option
			break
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
	if err != nil || (!countReleases && minimum.PreRelease() != "") {
		return target, true
	}
	if normal != nil && !normal.version.LessThan(minimum) {
		return target, false
	}
	option, listed := releases[floor]
	evidence, present := upgrades.EvidenceFor(proof, option.release)
	if listed && usable(option) && (!present || evidence.Passed) {
		return &option.release, false
	}
	return target, true
}
