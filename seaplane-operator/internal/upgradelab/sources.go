package upgradelab

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"encoding/json"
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
)

const graphPath = "/api/upgrades_info/v1/graph"
const evidencePath = "/ci/evidence"
const membershipKey = "io.openshift.upgrades.graph.release.channels"

//go:embed cincinnati-amd64.json.gz
var embeddedSeed []byte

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
	ZOffset          int      `json:"zOffset"`
	MinVersion       string   `json:"minVersion"`
	InstallsClosed   bool     `json:"installsClosed"`
	FeatureGates     []string `json:"featureGates,omitempty"`
	Acknowledgements []string `json:"acknowledgements,omitempty"`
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
	dayOffset  int
	current    atomic.Pointer[snapshot]
}

func newSources() (*sources, map[string]string, error) {
	file, err := gzip.NewReader(bytes.NewReader(embeddedSeed))
	if err != nil {
		return nil, nil, err
	}
	defer file.Close()
	var seed struct {
		CapturedAt time.Time        `json:"capturedAt"`
		Graphs     map[string]graph `json:"graphs"`
	}
	if err := json.NewDecoder(file).Decode(&seed); err != nil {
		return nil, nil, err
	}
	s := &sources{
		graphs: seed.Graphs, capturedAt: seed.CapturedAt, revision: 1,
		names: slices.Sorted(maps.Keys(seed.Graphs)), policies: make(map[string]channelPolicy),
		exclusions: make(map[string]map[string]bool), mode: make(map[string]string),
		evidence: make(map[string]controller.PromotionEvidence), pending: make(map[string]bool),
	}
	versions := make(map[string]string)
	for _, name := range s.names {
		policy := channelPolicy{Allowed: true}
		group, _, _, _ := api.ChannelMinor(name)
		if group == "stable" || group == "eus" {
			policy.ZOffset = 1
		}
		s.policies[name] = policy
		s.exclusions[name] = make(map[string]bool)
		for _, node := range s.graphs[name].Nodes {
			versions[node.Image] = node.Version
			s.evidence[evidenceKey(node)] = controller.PromotionEvidence{Image: node.Image, Passed: true}
		}
	}
	return s, versions, s.publish()
}

func evidenceKey(node graphNode) string { return node.Version + "@" + node.Image }

func belongsTo(name string, node graphNode) bool {
	_, major, minor, _ := api.ChannelMinor(name)
	v, err := version.ParseSemantic(node.Version)
	if err != nil || v.Major() != uint(major) || v.Minor() != uint(minor) {
		return false
	}
	metadata := node.Metadata[membershipKey]
	return metadata == "" || slices.ContainsFunc(strings.Split(metadata, ","), func(value string) bool {
		return strings.TrimSpace(value) == name
	})
}

func (s *sources) releases(name string) []graphNode {
	var nodes []graphNode
	for _, node := range s.graphs[name].Nodes {
		if belongsTo(name, node) {
			nodes = append(nodes, node)
		}
	}
	slices.SortFunc(nodes, func(a, b graphNode) int {
		av, _ := version.ParseSemantic(a.Version)
		bv, _ := version.ParseSemantic(b.Version)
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

func (s *sources) pairedChannel(name string) string {
	group, minor, _ := strings.Cut(name, "-")
	var pair string
	switch group {
	case "stable":
		pair = "eus-" + minor
	case "eus":
		pair = "stable-" + minor
	}
	if _, exists := s.graphs[pair]; exists {
		return pair
	}
	return ""
}

// Fast can receive a release first. Stable and EUS publish the same release
// to each other and to the fast channel for that minor, when present.
func (s *sources) publicationChannels(name string) []string {
	channels := []string{name}
	if pair := s.pairedChannel(name); pair != "" {
		channels = append(channels, pair)
	}
	group, minor, _ := strings.Cut(name, "-")
	fast := "fast-" + minor
	if _, exists := s.graphs[fast]; exists && (group == "stable" || group == "eus") {
		channels = append(channels, fast)
	}
	return channels
}

func (s *sources) policiesWithOffset(name string, policy channelPolicy) map[string]channelPolicy {
	policies := maps.Clone(s.policies)
	policies[name] = policy
	if pair := s.pairedChannel(name); pair != "" {
		pairedPolicy := policies[pair]
		pairedPolicy.ZOffset = policy.ZOffset
		policies[pair] = pairedPolicy
	}
	return policies
}

func (s *sources) publish() error {
	next := &snapshot{graphs: make(map[string]json.RawMessage), outages: make(map[string]bool), evidence: maps.Clone(s.evidence)}
	for _, name := range s.names {
		switch s.mode[name] {
		case "offline":
			next.outages[name] = true
		case "unlisted":
		default:
			raw, err := json.Marshal(s.editedGraph(name))
			if err != nil {
				return err
			}
			next.graphs[name] = raw
		}
	}
	s.current.Store(next)
	return nil
}

func (s *sources) editedGraph(name string) graph {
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
		group, _ := json.Marshal(map[string]any{
			"edges": exclusions,
			"risks": []any{map[string]any{"name": "UpgradeLabExclusion", "matchingRules": []any{map[string]string{"type": "Always"}}}},
		})
		result.Conditional = append(slices.Clone(result.Conditional), group)
	}
	return result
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
		rule := controller.ReleaseChannelRule{Match: regexp.QuoteMeta(name), ZOffset: policy.ZOffset,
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
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(raw)
}
