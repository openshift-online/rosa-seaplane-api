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
	// MinimumReleaseVersion excludes unsupported payloads from every channel,
	// including the regional pin inventory. An empty value leaves all versions eligible.
	MinimumReleaseVersion  string                       `json:"minimumReleaseVersion,omitempty"`
	CincinnatiURL          string                       `json:"cincinnatiURL"`
	SippyURL               string                       `json:"sippyURL,omitempty"`
	Architecture           string                       `json:"architecture"`
	DiscoveryChannels      []string                     `json:"discoveryChannels"`
	NightlyChannels        []string                     `json:"nightlyChannels,omitempty"`
	RegionalDayOffset      int                          `json:"regionalDayOffset"`
	PlatformRiskPattern    string                       `json:"platformRiskPattern,omitempty"`
	EvidenceURL            string                       `json:"evidenceURL,omitempty"`
	Evidence               map[string]PromotionEvidence `json:"evidence,omitempty"`
	AllowMissingCIEvidence bool                         `json:"allowMissingCIEvidence,omitempty"`
	Rules                  []ReleaseChannelRule         `json:"rules"`
}

type ReleaseChannelRule struct {
	Match   string `json:"match"`
	ZOffset int    `json:"zOffset"`
	api.ChannelSpec
}

type PromotionEvidence = upgrades.PromotionEvidence

type ReleaseCatalog struct {
	minimumRelease *version.Version
	config         ReleaseCatalogConfig
	client         *http.Client
	patterns       []*regexp.Regexp
	platformRisk   *regexp.Regexp
}

func NewReleaseCatalog(config ReleaseCatalogConfig, client *http.Client) (*ReleaseCatalog, error) {
	if config.RegionalDayOffset < 0 || len(config.Rules) == 0 {
		return nil, fmt.Errorf("catalog requires channel rules and a non-negative day offset")
	}
	if len(config.DiscoveryChannels) > 0 && config.CincinnatiURL == "" {
		return nil, fmt.Errorf("channel discovery requires a Cincinnati URL")
	}
	if len(config.NightlyChannels) > 0 && config.SippyURL == "" {
		return nil, fmt.Errorf("nightly channels require a Sippy URL")
	}
	if config.Architecture == "" {
		config.Architecture = "amd64"
	}
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	source := &ReleaseCatalog{config: config, client: client}
	if config.MinimumReleaseVersion != "" {
		minimum, err := version.ParseSemantic(config.MinimumReleaseVersion)
		if err != nil {
			return nil, fmt.Errorf("invalid minimumReleaseVersion: %w", err)
		}
		source.minimumRelease = minimum
	}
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
	proof, proofErr := s.evidence(ctx)
	graphs, listed, discoveryErr := s.discover(ctx)
	previous := make(map[string]*api.Channel, len(published))
	names := make(map[string]bool)
	for _, name := range slices.Concat(s.config.DiscoveryChannels, s.config.NightlyChannels) {
		names[name] = true
	}
	for name := range listed {
		names[name] = true
	}
	for i := range published {
		channel := &published[i]
		previous[channel.Name] = channel
		if channel.Labels[channelCatalogLabel] == "true" {
			names[channel.Name] = true
		}
	}

	var channels []api.Channel
	reconcileErr := errors.Join(proofErr, discoveryErr)
	for name := range names {
		prior := previous[name]
		rule := s.rule(name)
		owned := prior != nil && prior.Labels[channelCatalogLabel] == "true"
		group, major, minor, valid := api.ChannelMinor(name)
		if !valid || (rule == nil && !owned) {
			continue
		}
		channel := api.Channel{ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{channelCatalogLabel: "true"}}}
		if prior != nil {
			channel.Spec = prior.Spec
		}
		// D1 and G3: an unreadable source leaves the published selection intact.
		if proofErr != nil || (group != "nightly" && discoveryErr != nil) {
			s.markCatalogUnreadable(&channel, prior)
			channels = append(channels, channel)
			continue
		}
		isListed, err := s.readChannel(ctx, &channel, group, major, minor, graphs, listed[name], proof)
		if err != nil {
			s.markCatalogUnreadable(&channel, prior)
			reconcileErr = errors.Join(reconcileErr, err)
		} else if isListed || owned {
			s.publishSelection(&channel, prior, rule, isListed, group, proof, now)
		} else {
			continue
		}
		channels = append(channels, channel)
	}
	slices.SortFunc(channels, func(a, b api.Channel) int { return strings.Compare(a.Name, b.Name) })
	return channels, reconcileErr
}

func (s *ReleaseCatalog) evidence(ctx context.Context) (map[string]PromotionEvidence, error) {
	if s.config.EvidenceURL == "" {
		return s.config.Evidence, nil
	}
	proof := make(map[string]PromotionEvidence)
	if err := s.getJSON(ctx, s.config.EvidenceURL, &proof); err != nil {
		return nil, fmt.Errorf("load promotion evidence: %w", err)
	}
	return proof, nil
}

// G2: discovery uses the configured entry points and their graph membership.
func (s *ReleaseCatalog) discover(ctx context.Context) (map[string]cincinnatiGraph, map[string]bool, error) {
	graphs := make(map[string]cincinnatiGraph)
	listed := make(map[string]bool)
	var discoveryErr error
	for _, name := range s.config.DiscoveryChannels {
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
				if name := strings.TrimSpace(candidate); name != "" {
					listed[name] = true
				}
			}
		}
	}
	return graphs, listed, discoveryErr
}

func (s *ReleaseCatalog) readChannel(ctx context.Context, channel *api.Channel, group string, major, minor int, graphs map[string]cincinnatiGraph, listed bool, proof map[string]PromotionEvidence) (bool, error) {
	if group == "nightly" {
		if !slices.Contains(s.config.NightlyChannels, channel.Name) {
			return false, nil
		}
		err := s.nightlies(ctx, channel, major, minor, proof)
		if errors.Is(err, errSourceNotListed) {
			return false, nil
		}
		return len(channel.Status.Releases) != 0, err
	}
	if !listed {
		return false, nil
	}
	graph, loaded := graphs[channel.Name]
	if !loaded {
		var err error
		graph, err = s.graph(ctx, channel.Name)
		if errors.Is(err, errSourceNotListed) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
	}
	s.readGraph(channel, graph, uint(major), uint(minor))
	return true, nil
}

// Enforce the support boundary before applying offsets or the per-channel
// hotfix minVersion, which can fall back to the normal selection.
func (s *ReleaseCatalog) enforceMinimum(status *api.ChannelStatus) {
	if s.minimumRelease == nil {
		return
	}
	unsupported := func(raw string) bool {
		v, err := version.ParseSemantic(raw)
		return err != nil || v.LessThan(s.minimumRelease)
	}
	status.Releases = slices.DeleteFunc(status.Releases, func(release api.ChannelRelease) bool {
		return unsupported(release.Version)
	})
	for listed := range status.ListedSince {
		if unsupported(listed) {
			delete(status.ListedSince, listed)
		}
	}
	if status.Default != nil && unsupported(status.Default.Version) {
		status.Default = nil
	}
}

func (s *ReleaseCatalog) markCatalogUnreadable(channel, prior *api.Channel) {
	if prior != nil {
		channel.Status = *prior.Status.DeepCopy()
		s.enforceMinimum(&channel.Status)
	}
	channel.Status.Conditions = []metav1.Condition{
		catalogCondition(api.ChannelCatalogReady, false, "SourcesReadable", "SourceUnreadable"),
	}
}

// G3 and D3: publish the channel's source and allowlist state, retain listing
// timestamps, then compute the current default from the observed inputs.
func (s *ReleaseCatalog) publishSelection(channel, prior *api.Channel, rule *ReleaseChannelRule, listed bool, group string, proof map[string]PromotionEvidence, now time.Time) {
	channel.Status.Conditions = []metav1.Condition{
		catalogCondition(api.ChannelListed, listed, "InReleaseSource", "RemovedFromReleaseSource"),
		catalogCondition(api.ChannelAllowed, rule != nil, "MatchesAllowlist", "NoAllowlistMatch"),
		catalogCondition(api.ChannelCatalogReady, true, "SourcesReadable", "SourceUnreadable"),
	}
	if rule != nil {
		channel.Spec = rule.ChannelSpec
	}
	if !listed {
		return
	}
	s.enforceMinimum(&channel.Status)
	channel.Status.ListedSince = make(map[string]metav1.Time, len(channel.Status.Releases))
	for _, release := range channel.Status.Releases {
		date := metav1.NewTime(now.Truncate(time.Second))
		if prior != nil && !prior.Status.ListedSince[release.Version].Time.IsZero() {
			date = prior.Status.ListedSince[release.Version]
		}
		channel.Status.ListedSince[release.Version] = date
	}
	if rule != nil {
		channel.Status.Default, channel.Status.FloorUnavailable = chooseDefaultRelease(channel.Status, proof,
			rule.ZOffset, s.config.RegionalDayOffset, rule.MinVersion, now, group == "nightly" || group == "candidate", s.config.AllowMissingCIEvidence)
	}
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
	// Only an explicit empty array can withdraw all releases from a channel.
	if graph.Nodes == nil {
		return graph, fmt.Errorf("get Cincinnati channel %s: missing or null nodes", name)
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

type catalogCandidate struct {
	release           api.ChannelRelease
	version           *version.Version
	conflictingImages bool
}

func (option catalogCandidate) usable(excluded []string) bool {
	return option.release.Image != "" && !option.conflictingImages && !slices.Contains(excluded, option.release.Version)
}

func chooseDefaultRelease(status api.ChannelStatus, proof map[string]PromotionEvidence, zOffset, dayOffset int, floor string, now time.Time, countReleases, allowMissingCIEvidence bool) (*api.ChannelRelease, bool) {
	releases, newestPatch := indexCatalogReleases(status.Releases, countReleases)
	ordered := orderCatalogReleases(releases)
	landing := landingIndex(ordered, newestPatch, zOffset, countReleases)
	normal := selectCatalogDefault(ordered[landing:], status, proof, dayOffset, now, allowMissingCIEvidence)
	floorOption := releases[floor]
	return applyCatalogFloor(normal, floorOption, floor, proof, status.ExcludedVersions, countReleases)
}

func indexCatalogReleases(list []api.ChannelRelease, countReleases bool) (map[string]catalogCandidate, uint) {
	releases := make(map[string]catalogCandidate)
	var newestPatch uint
	for _, release := range list {
		v, err := version.ParseSemantic(release.Version)
		if err != nil || (!countReleases && v.PreRelease() != "") {
			continue
		}
		option, listed := releases[release.Version]
		switch {
		case !listed:
			option = catalogCandidate{release: release, version: v}
		case option.release.Image == "":
			option.release.Image = release.Image
		case release.Image != "" && option.release.Image != release.Image:
			option.conflictingImages = true
		}
		releases[release.Version] = option
		newestPatch = max(newestPatch, v.Patch())
	}
	return releases, newestPatch
}

func orderCatalogReleases(releases map[string]catalogCandidate) []catalogCandidate {
	ordered := make([]catalogCandidate, 0, len(releases))
	for _, option := range releases {
		ordered = append(ordered, option)
	}
	slices.SortFunc(ordered, func(a, b catalogCandidate) int {
		switch {
		case a.version.LessThan(b.version):
			return 1
		case b.version.LessThan(a.version):
			return -1
		default:
			return strings.Compare(a.release.Version, b.release.Version)
		}
	})
	return ordered
}

// D4: stable channels count patch numbers. Prerelease channels count releases.
func landingIndex(ordered []catalogCandidate, newestPatch uint, offset int, countReleases bool) int {
	if countReleases {
		return min(offset, len(ordered))
	}
	if uint(offset) <= newestPatch {
		for i, option := range ordered {
			if option.version.Patch() <= newestPatch-uint(offset) {
				return i
			}
		}
	}
	return len(ordered)
}

// D2, D3 and D5: find the first eligible payload at or below the landing point.
func selectCatalogDefault(ordered []catalogCandidate, status api.ChannelStatus, proof map[string]PromotionEvidence, dayOffset int, now time.Time, allowMissingCIEvidence bool) *catalogCandidate {
	deadline := now.UTC().AddDate(0, 0, -dayOffset)
	for i, option := range ordered {
		evidence, present := upgrades.EvidenceFor(proof, option.release)
		ciEligible := (present && evidence.Passed) || (!present && allowMissingCIEvidence)
		listed := status.ListedSince[option.release.Version]
		if option.usable(status.ExcludedVersions) && ciEligible &&
			(dayOffset == 0 || !listed.IsZero() && !listed.After(deadline)) {
			return &ordered[i]
		}
	}
	return nil
}

// D6 and D7: the exact floor can bypass offsets and missing CI evidence,
// while an unavailable floor leaves the normal selection in place.
func applyCatalogFloor(normal *catalogCandidate, option catalogCandidate, floor string, proof map[string]PromotionEvidence, excluded []string, countReleases bool) (*api.ChannelRelease, bool) {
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
	evidence, present := upgrades.EvidenceFor(proof, option.release)
	if option.usable(excluded) && (!present || evidence.Passed) {
		return &option.release, false
	}
	return target, true
}
