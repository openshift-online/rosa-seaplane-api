package upgrades

import (
	"testing"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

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
	results[1].Passed = false
	if proof, err := Promotion(pairs, results, time.Now()); err != nil || proof.Passed {
		t.Fatalf("failure should withhold promotion: %+v %v", proof, err)
	}
	results[1].To.Image = "other"
	if _, err := Promotion(pairs, results, time.Now()); err == nil {
		t.Fatal("accepted evidence for a different image")
	}
}
