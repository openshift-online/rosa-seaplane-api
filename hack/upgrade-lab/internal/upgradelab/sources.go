package upgradelab

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const graphPath = "/api/upgrades_info/v1/graph"
const evidencePath = "/ci/evidence"
const membershipKey = "io.openshift.upgrades.graph.release.channels"

//go:embed cincinnati-amd64.json.gz
var embeddedSeed []byte

//go:embed cincinnati-listing-history.json
var embeddedListingHistory []byte

type graphNode struct {
	Version  string            `json:"version"`
	Image    string            `json:"payload"`
	Metadata map[string]string `json:"metadata,omitempty"`
}

type graph struct {
	Nodes       []graphNode       `json:"nodes"`
	Edges       [][2]int          `json:"edges"`
	Conditional []json.RawMessage `json:"conditionalEdges,omitempty"`
}

type channelPolicy struct {
	Allowed          bool     `json:"allowed"`
	MinVersion       string   `json:"minVersion"`
	InstallsClosed   bool     `json:"installsClosed"`
	FeatureGates     []string `json:"featureGates,omitempty"`
	Acknowledgements []string `json:"acknowledgements,omitempty"`
}

type tierOffsets struct {
	Stable int `json:"stable"`
	EUS    int `json:"eus"`
	Fast   int `json:"fast"`
}

func (o tierOffsets) forChannel(name string) int {
	tier, _, _, _ := api.ChannelMinor(name)
	switch tier {
	case "stable":
		return o.Stable
	case "eus":
		return o.EUS
	case "fast":
		return o.Fast
	default:
		return 0
	}
}

type snapshot struct {
	graphs   map[string]json.RawMessage
	outages  map[string]bool
	evidence map[string]controller.PromotionEvidence
}

type sources struct {
	capturedAt time.Time
	graphs     map[string]graph
	names      []string
	policies   map[string]channelPolicy
	exclusions map[string]map[string]bool
	mode       map[string]string
	evidence   map[string]controller.PromotionEvidence
	pending    map[string]bool
	revision   int
	zOffsets   tierOffsets
	dayOffset  int
	current    atomic.Pointer[snapshot]
}

func newSources() (*sources, map[string]string, error) {
	file, err := gzip.NewReader(bytes.NewReader(embeddedSeed))
	if err != nil {
		return nil, nil, err
	}
	var seed struct {
		CapturedAt time.Time        `json:"capturedAt"`
		Graphs     map[string]graph `json:"graphs"`
	}
	if err := errors.Join(json.NewDecoder(file).Decode(&seed), file.Close()); err != nil {
		return nil, nil, err
	}
	s := &sources{
		graphs: seed.Graphs, capturedAt: seed.CapturedAt, revision: 1,
		zOffsets: tierOffsets{Stable: 1, EUS: 1, Fast: 0},
		names:    slices.Sorted(maps.Keys(seed.Graphs)), policies: make(map[string]channelPolicy),
		exclusions: make(map[string]map[string]bool), mode: make(map[string]string),
		evidence: make(map[string]controller.PromotionEvidence), pending: make(map[string]bool),
	}
	versions := make(map[string]string)
	for _, name := range s.names {
		s.policies[name] = channelPolicy{Allowed: true}
		s.exclusions[name] = make(map[string]bool)
		for _, node := range s.graphs[name].Nodes {
			versions[node.Image] = node.Version
			s.evidence[evidenceKey(node)] = controller.PromotionEvidence{Image: node.Image, Passed: true}
		}
	}
	return s, versions, s.publish()
}

// Seed the observations a running catalog would already have for the captured
// releases. Simulated additions go through the ordinary first-observation path.
func (s *sources) seedReleaseListingHistory(ctx context.Context, db client.Client) error {
	var history struct {
		Channels map[string]map[string]metav1.Time `json:"channels"`
	}
	if err := json.Unmarshal(embeddedListingHistory, &history); err != nil {
		return fmt.Errorf("decode Cincinnati listing history: %w", err)
	}
	for _, name := range s.names {
		listed := make(map[string]metav1.Time)
		for _, release := range s.releases(name) {
			observed := history.Channels[name][release.Version]
			if observed.IsZero() {
				observed = metav1.NewTime(s.capturedAt)
			}
			listed[release.Version] = observed
		}
		channel := &api.Channel{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: api.ChannelNamespace}}
		if err := db.Create(ctx, channel); err != nil {
			return fmt.Errorf("create seeded channel %s: %w", name, err)
		}
		channel.Status.ListedSince = listed
		if err := db.Status().Update(ctx, channel); err != nil {
			return fmt.Errorf("seed listing timestamps for %s: %w", name, err)
		}
	}
	return nil
}

func evidenceKey(node graphNode) string { return node.Version + "@" + node.Image }

func belongsTo(name string, node graphNode) bool {
	return channelVersion(name, node) != nil
}

func channelVersion(name string, node graphNode) *version.Version {
	_, major, minor, _ := api.ChannelMinor(name)
	v, err := version.ParseSemantic(node.Version)
	if err != nil || v.Major() != uint(major) || v.Minor() != uint(minor) {
		return nil
	}
	metadata := node.Metadata[membershipKey]
	if metadata == "" || slices.ContainsFunc(strings.Split(metadata, ","), func(value string) bool {
		return strings.TrimSpace(value) == name
	}) {
		return v
	}
	return nil
}

func (s *sources) releases(name string) []graphNode {
	var nodes []graphNode
	versions := make(map[string]*version.Version)
	for _, node := range s.graphs[name].Nodes {
		if v := channelVersion(name, node); v != nil {
			versions[node.Version] = v
			nodes = append(nodes, node)
		}
	}
	slices.SortFunc(nodes, func(a, b graphNode) int {
		av, bv := versions[a.Version], versions[b.Version]
		if av.LessThan(bv) {
			return 1
		}
		if bv.LessThan(av) {
			return -1
		}
		return strings.Compare(a.Image, b.Image)
	})
	return nodes
}

func (s *sources) release(name, v string) (graphNode, bool) {
	for _, node := range s.releases(name) {
		if node.Version == v {
			return node, true
		}
	}
	return graphNode{}, false
}

func (s *sources) releaseChannels(name string) []string {
	_, major, minor, _ := api.ChannelMinor(name)
	var channels []string
	for _, candidate := range s.names {
		_, candidateMajor, candidateMinor, valid := api.ChannelMinor(candidate)
		if valid && candidateMajor == major && candidateMinor == minor {
			channels = append(channels, candidate)
		}
	}
	return channels
}

func (s *sources) publish() error {
	next := &snapshot{graphs: make(map[string]json.RawMessage), outages: make(map[string]bool), evidence: maps.Clone(s.evidence)}
	for _, name := range s.names {
		switch s.mode[name] {
		case "offline":
			next.outages[name] = true
		case "unlisted":
		default:
			edited, err := s.editedGraph(name)
			if err != nil {
				return err
			}
			raw, err := json.Marshal(edited)
			if err != nil {
				return err
			}
			next.graphs[name] = raw
		}
	}
	s.current.Store(next)
	return nil
}

func (s *sources) editedGraph(name string) (graph, error) {
	result := s.graphs[name]
	var exclusions []map[string]string
	_, major, minor, _ := api.ChannelMinor(name)
	fromVersion := fmt.Sprintf("%d.%d.0", major, minor)
	for _, node := range result.Nodes {
		if s.exclusions[name][node.Version] {
			exclusions = append(exclusions, map[string]string{"from": fromVersion, "to": node.Version})
		}
	}
	if len(exclusions) > 0 {
		group, err := json.Marshal(map[string]any{
			"edges": exclusions,
			"risks": []any{map[string]any{"name": "UpgradeLabExclusion", "matchingRules": []any{map[string]string{"type": "Always"}}}},
		})
		if err != nil {
			return graph{}, fmt.Errorf("encode exclusions for %s: %w", name, err)
		}
		result.Conditional = append(slices.Clone(result.Conditional), group)
	}
	return result, nil
}

func (s *sources) catalog(base string, now time.Time) (*controller.ReleaseCatalog, error) {
	config := controller.ReleaseCatalogConfig{
		CincinnatiURL: base, EvidenceURL: base + evidencePath, DiscoveryChannels: s.names,
		RegionalDayOffset: s.dayOffset,
	}
	for _, name := range s.names {
		policy := s.policies[name]
		if !policy.Allowed {
			continue
		}
		rule := controller.ReleaseChannelRule{Match: regexp.QuoteMeta(name), ZOffset: s.zOffsets.forChannel(name),
			ChannelSpec: api.ChannelSpec{MinVersion: policy.MinVersion, FeatureGates: policy.FeatureGates,
				RequiredAcknowledgements: policy.Acknowledgements}}
		if policy.InstallsClosed {
			closed := metav1.NewTime(now)
			rule.InstallsClosedDate = &closed
		}
		config.Rules = append(config.Rules, rule)
	}
	// The catalog requires a rule. A regex for an unrelated channel models an
	// empty allowlist without adding a channel to discovery.
	if len(config.Rules) == 0 {
		config.Rules = []controller.ReleaseChannelRule{{Match: "unused-0[.]1"}}
	}
	return controller.NewReleaseCatalog(config, &http.Client{Timeout: 2 * time.Second})
}

func (s *sources) serveGraph(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("channel")
	current := s.current.Load()
	if current.outages[name] {
		http.Error(w, "simulated Cincinnati outage", http.StatusServiceUnavailable)
		return
	}
	raw, found := current.graphs[name]
	if !found || r.URL.Query().Get("arch") != "amd64" {
		http.NotFound(w, r)
		return
	}
	writeJSON(w, http.StatusOK, raw)
}
