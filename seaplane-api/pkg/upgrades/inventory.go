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

// TestPair identifies one regional install or upgrade against a specific target image.
// An empty FromVersion identifies a direct installation.
type TestPair struct {
	Region      string            `json:"region"`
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

// indexMatrix validates both one-shot matrices and saved CI run artifacts.
func indexMatrix(pairs []TestPair, target v1.ChannelRelease) (map[TestPair]bool, error) {
	if len(pairs) == 0 {
		return nil, fmt.Errorf("no expected install or upgrade pairs")
	}
	expected := make(map[TestPair]bool, len(pairs))
	for _, pair := range pairs {
		if pair.Region == "" || pair.To != target || pair.To.Image == "" || expected[pair] {
			return nil, fmt.Errorf("invalid expected pairing in %q from %q to %q", pair.Region, pair.FromVersion, pair.To.Version)
		}
		expected[pair] = true
	}
	for _, pair := range pairs {
		if !expected[TestPair{Region: pair.Region, To: target}] {
			return nil, fmt.Errorf("no direct install for region %q", pair.Region)
		}
	}
	return expected, nil
}

// Promotion requires a result for each regional pair, bound to the exact image.
func Promotion(expected []TestPair, results []TestResult, releasedAt time.Time) (PromotionEvidence, error) {
	if len(expected) == 0 {
		return PromotionEvidence{}, fmt.Errorf("no expected install or upgrade pairs")
	}
	proof := PromotionEvidence{Image: expected[0].To.Image, ReleasedAt: releasedAt, Passed: true}
	matrix, err := indexMatrix(expected, expected[0].To)
	if err != nil {
		return PromotionEvidence{}, err
	}
	byPair := make(map[TestPair]bool, len(results))
	for _, result := range results {
		if !matrix[result.TestPair] {
			return PromotionEvidence{}, fmt.Errorf("unexpected test result in %q for %q to %q", result.Region, result.FromVersion, result.To.Version)
		}
		if _, present := byPair[result.TestPair]; present {
			return PromotionEvidence{}, fmt.Errorf("duplicate test result in %q for %q to %q", result.Region, result.FromVersion, result.To.Version)
		}
		byPair[result.TestPair] = result.Passed
	}
	for _, pair := range expected {
		passed, present := byPair[pair]
		if !present {
			return PromotionEvidence{}, fmt.Errorf("missing test result in %q for %q to %q", pair.Region, pair.FromVersion, pair.To.Version)
		}
		proof.Passed = proof.Passed && passed
	}
	return proof, nil
}

// Matrix plans an install and each eligible upgrade independently per region.
// A source that is both running and pinned in one region needs only one result there.
func Matrix(regions []string, input []Inventory, target v1.ChannelRelease, includePriorMinor bool) ([]TestPair, error) {
	to, err := version.ParseSemantic(target.Version)
	if err != nil || target.Image == "" {
		return nil, fmt.Errorf("target requires a valid version and image")
	}
	if len(regions) == 0 {
		return nil, fmt.Errorf("at least one expected region is required")
	}
	missing := make(map[string]bool, len(regions))
	for _, region := range regions {
		if region == "" || missing[region] {
			return nil, fmt.Errorf("empty or duplicate expected region %q", region)
		}
		missing[region] = true
	}
	var pairs []TestPair
	for _, inventory := range input {
		if !missing[inventory.Region] {
			return nil, fmt.Errorf("unexpected or duplicate inventory region %q", inventory.Region)
		}
		delete(missing, inventory.Region)
		pairs = append(pairs, TestPair{Region: inventory.Region, To: target})
		for _, source := range slices.Concat(inventory.Running, inventory.Pinned) {
			from, err := version.ParseSemantic(source)
			if err != nil {
				return nil, fmt.Errorf("invalid active version %q in %s", source, inventory.Region)
			}
			if source == target.Version || from.Major() != to.Major() {
				continue
			}
			if from.Minor() == to.Minor() || (includePriorMinor && from.Minor()+1 == to.Minor()) {
				pairs = append(pairs, TestPair{Region: inventory.Region, FromVersion: source, To: target})
			}
		}
	}
	for _, region := range regions {
		if missing[region] {
			return nil, fmt.Errorf("inventory for %s is missing", region)
		}
	}
	slices.SortFunc(pairs, func(a, b TestPair) int {
		return cmp.Or(cmp.Compare(a.Region, b.Region), cmp.Compare(a.FromVersion, b.FromVersion))
	})
	return slices.Compact(pairs), nil
}
