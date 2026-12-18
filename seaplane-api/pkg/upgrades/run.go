package upgrades

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

type RunKind string

const (
	NightlyRun   RunKind = "nightly"
	CandidateRun RunKind = "candidate"
)

type RunState string

const (
	RunPending RunState = "pending"
	RunPassed  RunState = "passed"
	RunFailed  RunState = "failed"
)

// Run is the artifact passed from matrix planning to CI workers. The pairs are
// captured at startup and carried with the results, independent of live inventory.
type Run struct {
	ID         string             `json:"id"`
	Kind       RunKind            `json:"kind"`
	Target     api.ChannelRelease `json:"target"`
	StartedAt  time.Time          `json:"startedAt"`
	FinishedAt *time.Time         `json:"finishedAt,omitempty"`
	Pairs      []TestPair         `json:"pairs"`
	Results    []TestResult       `json:"results,omitempty"`
}

// RevertRequest is emitted when a nightly first fails. Use the run ID as the
// idempotency key when handing the request to the OCP revert workflow.
type RevertRequest struct {
	RunID  string             `json:"runId"`
	Target api.ChannelRelease `json:"target"`
}

func StartRun(id string, kind RunKind, started time.Time, regions []string, inventory []Inventory, target api.ChannelRelease, yPlusOne bool) (Run, error) {
	if id == "" || started.IsZero() || (kind != NightlyRun && kind != CandidateRun) {
		return Run{}, fmt.Errorf("a CI run requires an ID, start time, and nightly or candidate kind")
	}
	pairs, err := Matrix(regions, inventory, target, kind == CandidateRun && yPlusOne)
	if err != nil {
		return Run{}, err
	}
	return Run{ID: id, Kind: kind, Target: target, StartedAt: started.UTC(), Pairs: pairs}, nil
}

func (r Run) State() (RunState, error) {
	pairs, err := r.resultIndex(r.Results)
	if err != nil {
		return "", err
	}
	for _, passed := range pairs {
		if !passed {
			return RunFailed, nil
		}
	}
	if len(pairs) == len(r.Pairs) {
		return RunPassed, nil
	}
	return RunPending, nil
}

func (r Run) resultIndex(results []TestResult) (map[TestPair]bool, error) {
	if r.ID == "" || r.StartedAt.IsZero() || (r.Kind != NightlyRun && r.Kind != CandidateRun) || r.Target.Image == "" || r.Target.Version == "" {
		return nil, fmt.Errorf("incomplete CI run")
	}
	expected, err := indexMatrix(r.Pairs, r.Target)
	if err != nil {
		return nil, fmt.Errorf("invalid matrix for CI run %s: %w", r.ID, err)
	}
	outcomes := make(map[TestPair]bool, len(results))
	for _, result := range results {
		if !expected[result.TestPair] {
			return nil, fmt.Errorf("unexpected pairing in %q from %q for CI run %s", result.Region, result.FromVersion, r.ID)
		}
		if previous, found := outcomes[result.TestPair]; found && previous != result.Passed {
			return nil, fmt.Errorf("conflicting results in %q from %q for CI run %s", result.Region, result.FromVersion, r.ID)
		}
		outcomes[result.TestPair] = result.Passed
	}
	return outcomes, nil
}

// Record persists missing observations. A terminal run is immutable, including
// when slower workers report after a first failure.
func (r *Run) Record(at time.Time, results []TestResult) (*RevertRequest, error) {
	before, err := r.State()
	if err != nil {
		return nil, err
	}
	if before != RunPending {
		return nil, r.validateFinishTime()
	}
	if at.IsZero() || at.Before(r.StartedAt) {
		return nil, fmt.Errorf("invalid CI result time for run %s", r.ID)
	}
	pairs, err := r.resultIndex(slices.Concat(r.Results, results))
	if err != nil {
		return nil, err
	}
	recorded := make([]TestResult, 0, len(pairs))
	for _, pair := range r.Pairs {
		if passed, present := pairs[pair]; present {
			recorded = append(recorded, TestResult{TestPair: pair, Passed: passed})
		}
	}
	r.Results = recorded
	after, err := r.State()
	if err != nil || after == RunPending {
		return nil, err
	}
	at = at.UTC()
	r.FinishedAt = &at
	if after == RunFailed && r.Kind == NightlyRun {
		return &RevertRequest{RunID: r.ID, Target: r.Target}, nil
	}
	return nil, nil
}

func (r Run) validateFinishTime() error {
	if r.FinishedAt == nil || r.FinishedAt.Before(r.StartedAt) {
		return fmt.Errorf("CI run %s has a result without a valid finish time", r.ID)
	}
	return nil
}

func payloadKey(release api.ChannelRelease) string {
	return release.Version + "@" + release.Image
}

// EvidenceFor supports both the original version-keyed evidence and the
// exact-payload keys emitted when a version has more than one image.
func EvidenceFor(evidence map[string]PromotionEvidence, release api.ChannelRelease) (PromotionEvidence, bool) {
	proof, present := evidence[payloadKey(release)]
	if !present {
		proof, present = evidence[release.Version]
	}
	return proof, present && proof.Image != "" && proof.Image == release.Image
}

// LatestEvidence folds run artifacts without consulting current inventory or the clock.
func LatestEvidence(runs []Run) (map[string]PromotionEvidence, error) {
	type finishedRun struct {
		run   Run
		state RunState
	}
	type runKey struct {
		id        string
		startedAt time.Time
		target    api.ChannelRelease
	}
	terminal := make(map[runKey]RunState)
	latest := make(map[api.ChannelRelease]finishedRun)
	for _, run := range runs {
		state, err := run.State()
		if err != nil {
			return nil, err
		}
		if state == RunPending {
			continue
		}
		if err := run.validateFinishTime(); err != nil {
			return nil, err
		}
		// Check every copy, even if a newer run already won for this payload.
		key := runKey{id: run.ID, startedAt: run.StartedAt.UTC(), target: run.Target}
		if previous, found := terminal[key]; found && previous != state {
			return nil, fmt.Errorf("conflicting terminal results for CI run %s", run.ID)
		}
		terminal[key] = state
		last, present := latest[run.Target]
		if !present || run.StartedAt.After(last.run.StartedAt) ||
			(run.StartedAt.Equal(last.run.StartedAt) && cmp.Compare(run.ID, last.run.ID) > 0) {
			latest[run.Target] = finishedRun{run: run, state: state}
		}
	}
	proof := make(map[string]PromotionEvidence)
	versions := make(map[string]int)
	for release := range latest {
		versions[release.Version]++
	}
	for release, entry := range latest {
		key := release.Version
		if versions[key] > 1 {
			key = payloadKey(release)
		}
		proof[key] = PromotionEvidence{Image: release.Image, Passed: entry.state == RunPassed}
	}
	return proof, nil
}
