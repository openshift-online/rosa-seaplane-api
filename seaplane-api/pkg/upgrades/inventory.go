package upgrades

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"k8s.io/apimachinery/pkg/util/version"
)

// Inventory is the aggregate version input for upgrade CI. It omits cluster and account identities.
type Inventory struct {
	Region  string   `json:"region"`
	Running []string `json:"running"`
	Pinned  []string `json:"pinned"`
}

func RegionalInventory(region string, clusters []v1.Cluster) Inventory {
	result := Inventory{Region: region, Running: []string{}, Pinned: []string{}}
	for _, cluster := range clusters {
		if !cluster.DeletionTimestamp.IsZero() {
			continue
		}
		if running := cluster.Status.Version; running != "" {
			result.Running = append(result.Running, running)
		}
		if pin := cluster.Labels[v1.PinVersionLabel]; pin != "" {
			result.Pinned = append(result.Pinned, pin)
		}
	}
	slices.Sort(result.Running)
	slices.Sort(result.Pinned)
	result.Running = slices.Compact(result.Running)
	result.Pinned = slices.Compact(result.Pinned)
	return result
}

// TestPair identifies one install or upgrade against a specific target image.
// An empty FromVersion identifies a direct installation.
type TestPair struct {
	FromVersion string            `json:"fromVersion,omitempty"`
	To          v1.ChannelRelease `json:"to"`
}

type TestResult struct {
	TestPair
	Passed bool `json:"passed"`
}

// PromotionEvidence binds proof to the release image that was tested.
// ReleasedAt is retained for compatibility with the original evidence format.
type PromotionEvidence struct {
	Image      string    `json:"image"`
	Passed     bool      `json:"passed"`
	ReleasedAt time.Time `json:"releasedAt"`
}

// Promotion requires a result for each expected pair, bound to the exact image.
func Promotion(expected []TestPair, results []TestResult, releasedAt time.Time) (PromotionEvidence, error) {
	if len(expected) == 0 {
		return PromotionEvidence{}, fmt.Errorf("no expected install or upgrade pairs")
	}
	proof := PromotionEvidence{Image: expected[0].To.Image, ReleasedAt: releasedAt, Passed: true}
	matrix := make(map[TestPair]struct{}, len(expected))
	for _, pair := range expected {
		if _, present := matrix[pair]; present || pair.To != expected[0].To || pair.To.Image == "" {
			return PromotionEvidence{}, fmt.Errorf("invalid expected pairing from %q to %q", pair.FromVersion, pair.To.Version)
		}
		matrix[pair] = struct{}{}
	}
	byPair := make(map[TestPair]bool, len(results))
	for _, result := range results {
		if _, present := matrix[result.TestPair]; !present {
			return PromotionEvidence{}, fmt.Errorf("unexpected test result for %q to %q", result.FromVersion, result.To.Version)
		}
		if _, present := byPair[result.TestPair]; present {
			return PromotionEvidence{}, fmt.Errorf("duplicate test result for %q to %q", result.FromVersion, result.To.Version)
		}
		byPair[result.TestPair] = result.Passed
	}
	for _, pair := range expected {
		passed, present := byPair[pair]
		if !present {
			return PromotionEvidence{}, fmt.Errorf("missing test result for %q to %q", pair.FromVersion, pair.To.Version)
		}
		proof.Passed = proof.Passed && passed
	}
	return proof, nil
}

// Matrix deduplicates all regional versions, including pinned versions, and
// creates the install plus the eligible source-version pairs for a target.
func Matrix(regions []string, input []Inventory, target v1.ChannelRelease, includePriorMinor bool) ([]TestPair, error) {
	to, err := version.ParseSemantic(target.Version)
	if err != nil || target.Image == "" {
		return nil, fmt.Errorf("target requires a valid version and image")
	}
	if len(regions) == 0 {
		return nil, fmt.Errorf("at least one expected region is required")
	}
	provided := make(map[string]bool)
	sources := make(map[string]bool)
	for _, inventory := range input {
		if inventory.Region == "" || provided[inventory.Region] {
			return nil, fmt.Errorf("missing or duplicate inventory region %q", inventory.Region)
		}
		provided[inventory.Region] = true
		for _, source := range slices.Concat(inventory.Running, inventory.Pinned) {
			from, err := version.ParseSemantic(source)
			if err != nil {
				return nil, fmt.Errorf("invalid active version %q in %s", source, inventory.Region)
			}
			if source == target.Version || from.Major() != to.Major() {
				continue
			}
			if from.Minor() == to.Minor() || (includePriorMinor && from.Minor()+1 == to.Minor()) {
				sources[source] = true
			}
		}
	}
	for _, region := range regions {
		if !provided[region] {
			return nil, fmt.Errorf("inventory for %s is missing", region)
		}
	}
	pairs := []TestPair{{To: target}}
	for source := range sources {
		pairs = append(pairs, TestPair{FromVersion: source, To: target})
	}
	slices.SortFunc(pairs, func(a, b TestPair) int { return cmp.Compare(a.FromVersion, b.FromVersion) })
	return pairs, nil
}
