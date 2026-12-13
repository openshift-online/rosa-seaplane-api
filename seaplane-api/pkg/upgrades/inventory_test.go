package upgrades

import (
	"reflect"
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
		{Region: "east", Running: []string{"4.20.15", "4.21.0"}, Pinned: []string{"4.20.13"}},
		{Region: "west", Running: []string{"4.20.15", "4.21.0"}},
	}
	pairs, err := Matrix([]string{"east", "west"}, input, target, true)
	if err != nil || len(pairs) != 4 {
		t.Fatalf("pairs = %+v, err = %v", pairs, err)
	}
	if _, err := Matrix([]string{"east", "west", "south"}, input, target, true); err == nil {
		t.Fatal("accepted missing regional inventory")
	}
	var results []TestResult
	for _, pair := range pairs {
		results = append(results, TestResult{TestPair: pair, Passed: true})
	}
	if proof, err := Promotion(pairs, results, time.Now()); err != nil || !proof.Passed || proof.Image != target.Image {
		t.Fatalf("unexpected evidence %+v: %v", proof, err)
	}
	extra := TestResult{TestPair: TestPair{FromVersion: "4.21.99", To: target}, Passed: false}
	if _, err := Promotion(pairs, append(results, extra), time.Now()); err == nil {
		t.Fatal("accepted an unexpected failing pairing alongside a complete passing matrix")
	}
	results[1].Passed = false
	if proof, err := Promotion(pairs, results, time.Now()); err != nil || proof.Passed {
		t.Fatalf("failure should withhold promotion: %+v %v", proof, err)
	}
	results[1].To.Image = "other"
	if _, err := Promotion(pairs, results, time.Now()); err == nil {
		t.Fatal("accepted evidence for a different image")
	}
}

func TestRecordRejectsInvalidTerminalFinishTime(t *testing.T) {
	now := time.Now()
	target := v1.ChannelRelease{Version: "4.21.1", Image: "target-image"}
	pair := TestPair{To: target}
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
