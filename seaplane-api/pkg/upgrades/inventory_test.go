package upgrades

import (
	"reflect"
	"slices"
	"testing"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestRegionalInventoryDeduplicatesRunningAndPinnedVersions(t *testing.T) {
	deleted := metav1.Now()
	clusters := []v1.Cluster{
		{Status: v1.ClusterStatus{Version: "4.21.3"}},
		{Status: v1.ClusterStatus{Version: "4.20.15"}, ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{v1.PinVersionLabel: "4.20.15"}}},
		{Status: v1.ClusterStatus{Version: "4.20.15"}, ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{v1.PinVersionLabel: "4.20.15"}}},
		{Status: v1.ClusterStatus{Version: "4.19.12"}, ObjectMeta: metav1.ObjectMeta{DeletionTimestamp: &deleted, Labels: map[string]string{v1.PinVersionLabel: "4.19.12"}}},
		{},
	}
	want := Inventory{Region: "east", Running: []string{"4.20.15", "4.21.3"}, Pinned: []string{"4.20.15"}}
	if got := RegionalInventory("east", clusters); !reflect.DeepEqual(got, want) {
		t.Fatalf("regional inventory = %+v, want %+v", got, want)
	}
}

func TestMatrixAndPromotionUseAllRegionsAndExactImage(t *testing.T) {
	target := v1.ChannelRelease{Version: "4.21.1", Image: "target-image"}
	input := []Inventory{
		{Region: "west", Running: []string{"4.20.15", "4.20.16"}},
		{Region: "east", Running: []string{"4.20.15", "4.21.0"}, Pinned: []string{"4.20.13", "4.20.15"}},
	}
	pairs, err := Matrix([]string{"east", "west"}, input, target, true)
	want := []TestPair{
		{Region: "east", To: target},
		{Region: "east", FromVersion: "4.20.13", To: target},
		{Region: "east", FromVersion: "4.20.15", To: target},
		{Region: "east", FromVersion: "4.21.0", To: target},
		{Region: "west", To: target},
		{Region: "west", FromVersion: "4.20.15", To: target},
		{Region: "west", FromVersion: "4.20.16", To: target},
	}
	if err != nil || !slices.Equal(pairs, want) {
		t.Fatalf("pairs = %+v, want %+v, err = %v", pairs, want, err)
	}
	if _, err := Matrix([]string{"east", "west", "south"}, input, target, true); err == nil {
		t.Fatal("accepted missing regional inventory")
	}
	var results []TestResult
	for _, pair := range want {
		results = append(results, TestResult{TestPair: pair, Passed: true})
	}
	if proof, err := Promotion(pairs, results, time.Now()); err != nil || !proof.Passed || proof.Image != target.Image {
		t.Fatalf("unexpected evidence %+v: %v", proof, err)
	}
	extra := TestResult{TestPair: TestPair{Region: "east", FromVersion: "4.21.99", To: target}, Passed: false}
	if _, err := Promotion(pairs, append(results, extra), time.Now()); err == nil {
		t.Fatal("accepted an unexpected failing pairing alongside a complete passing matrix")
	}
	for i := range results {
		results[i].Passed = false
		if proof, err := Promotion(pairs, results, time.Now()); err != nil || proof.Passed {
			t.Fatalf("failure of %+v should withhold promotion: %+v %v", results[i], proof, err)
		}
		results[i].Passed = true
		if _, err := Promotion(pairs, slices.Concat(results[:i], results[i+1:]), time.Now()); err == nil {
			t.Fatalf("accepted matrix missing %+v", results[i])
		}
	}
	results[1].To.Image = "other"
	if _, err := Promotion(pairs, results, time.Now()); err == nil {
		t.Fatal("accepted evidence for a different image")
	}
}

func TestRegionalRunRequiresSeparateResultsForTheSameVersion(t *testing.T) {
	target := v1.ChannelRelease{Version: "4.21.1", Image: "target-image"}
	regions := []string{"east", "west"}
	input := []Inventory{
		{Region: "east", Running: []string{"4.21.0"}},
		{Region: "west", Running: []string{"4.21.0"}},
	}
	now := time.Now()
	run, err := StartRun("regional", CandidateRun, now, regions, input, target, false)
	if err != nil {
		t.Fatal(err)
	}
	partial := []TestResult{
		{TestPair: TestPair{Region: "east", To: target}, Passed: true},
		{TestPair: TestPair{Region: "west", To: target}, Passed: true},
		{TestPair: TestPair{Region: "east", FromVersion: "4.21.0", To: target}, Passed: true},
	}
	if _, err := run.Record(now, partial); err != nil {
		t.Fatal(err)
	}
	if state, err := run.State(); err != nil || state != RunPending {
		t.Fatalf("missing western upgrade: state = %s, err = %v", state, err)
	}
	if evidence, err := LatestEvidence([]Run{run}); err != nil || len(evidence) != 0 {
		t.Fatalf("incomplete regional coverage published evidence: %+v, %v", evidence, err)
	}
	west := TestResult{TestPair: TestPair{Region: "west", FromVersion: "4.21.0", To: target}, Passed: false}
	if _, err := run.Record(now, []TestResult{west}); err != nil {
		t.Fatal(err)
	}
	if state, err := run.State(); err != nil || state != RunFailed {
		t.Fatalf("western failure: state = %s, err = %v", state, err)
	}
	evidence, err := LatestEvidence([]Run{run})
	if proof, ok := EvidenceFor(evidence, target); err != nil || !ok || proof.Passed {
		t.Fatalf("failure in west should block target despite east passing: %+v, %v", evidence, err)
	}
}

func TestRegionalRunRejectsIncompleteMatrix(t *testing.T) {
	target := v1.ChannelRelease{Version: "4.21.1", Image: "target-image"}
	run := Run{ID: "regional", Kind: CandidateRun, Target: target, StartedAt: time.Now()}
	for name, pairs := range map[string][]TestPair{
		"missing region":         {{To: target}},
		"missing west install":   {{Region: "east", To: target}, {Region: "west", FromVersion: "4.21.0", To: target}},
		"duplicate east install": {{Region: "east", To: target}, {Region: "east", To: target}},
	} {
		t.Run(name, func(t *testing.T) {
			run.Pairs = pairs
			if _, err := run.State(); err == nil {
				t.Fatalf("accepted invalid matrix %+v", pairs)
			}
		})
	}
}

func TestRecordRejectsInvalidTerminalFinishTime(t *testing.T) {
	now := time.Now()
	target := v1.ChannelRelease{Version: "4.21.1", Image: "target-image"}
	pair := TestPair{Region: "east", To: target}
	run := Run{ID: "failed", Kind: NightlyRun, Target: target, StartedAt: now, Pairs: []TestPair{pair}, Results: []TestResult{{TestPair: pair}}}
	if _, err := run.Record(now, nil); err == nil {
		t.Fatal("accepted a failed run with no finish time")
	}
	beforeStart := now.Add(-time.Second)
	run.FinishedAt = &beforeStart
	if _, err := run.Record(now, nil); err == nil {
		t.Fatal("accepted a failed run that ended before it started")
	}
}

func TestLatestEvidenceRejectsConflictingRunCopies(t *testing.T) {
	target := v1.ChannelRelease{Version: "5.1.0-rc.1", Image: "target-image"}
	pair := TestPair{Region: "east", To: target}
	now := time.Now().UTC()
	passed := Run{
		ID: "candidate", Kind: CandidateRun, Target: target, StartedAt: now, FinishedAt: &now,
		Pairs: []TestPair{pair}, Results: []TestResult{{TestPair: pair, Passed: true}},
	}
	failed := passed
	failed.Results = []TestResult{{TestPair: pair, Passed: false}}
	newer := passed
	newer.ID = "later"
	newer.StartedAt = now.Add(time.Minute)
	newer.FinishedAt = &newer.StartedAt

	for _, runs := range [][]Run{{passed, failed}, {failed, passed}, {passed, newer, failed}} {
		if _, err := LatestEvidence(runs); err == nil {
			t.Fatal("accepted conflicting terminal results for one run")
		}
	}
	for _, runs := range [][]Run{{passed, passed}, {failed, newer}, {newer, failed}} {
		evidence, err := LatestEvidence(runs)
		if proof, ok := EvidenceFor(evidence, target); err != nil || !ok || !proof.Passed {
			t.Fatalf("expected passing evidence, got %+v, %v", evidence, err)
		}
	}
}
