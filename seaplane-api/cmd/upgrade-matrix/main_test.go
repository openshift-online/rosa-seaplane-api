package main

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
)

func TestUpgradeMatrixCarriesItsSnapshotAndEmitsNightlyRevert(t *testing.T) {
	invoke := func(request map[string]any, out any) {
		t.Helper()
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		var response bytes.Buffer
		if err := run(bytes.NewReader(raw), &response); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(response.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	target := api.ChannelRelease{Version: "4.21.0-0.nightly-2026-12-12-120000", Image: "example.test/nightly:target"}
	var artifact upgrades.Run
	invoke(map[string]any{
		"runId": "nightly-1", "kind": upgrades.NightlyRun, "at": now,
		"target": target, "includePriorMinor": true,
		"regions":   []string{"east"},
		"inventory": []upgrades.Inventory{{Region: "east", Running: []string{"4.21.2", "4.20.13"}}},
	}, &artifact)
	if len(artifact.Pairs) != 2 || artifact.Pairs[0].FromVersion != "" || artifact.Pairs[1].FromVersion != "4.21.2" {
		t.Fatalf("nightly did not freeze the install and same-minor source: %+v", artifact.Pairs)
	}
	var update struct {
		Run    upgrades.Run
		State  upgrades.RunState
		Revert *upgrades.RevertRequest `json:"revertRequest"`
	}
	invoke(map[string]any{
		"run": artifact, "at": now.Add(time.Minute),
		"inventory": []upgrades.Inventory{{Region: "east", Running: []string{"4.21.9"}}},
		"results":   []upgrades.TestResult{{TestPair: artifact.Pairs[1], Passed: false}},
	}, &update)
	if update.State != upgrades.RunFailed || update.Revert == nil || update.Revert.RunID != artifact.ID || update.Revert.Target != target {
		t.Fatalf("failed nightly did not emit an exact revert request: %+v", update)
	}
	var published map[string]upgrades.PromotionEvidence
	invoke(map[string]any{"runs": []upgrades.Run{update.Run}}, &published)
	if evidence, exists := upgrades.EvidenceFor(published, target); !exists || evidence.Passed {
		t.Fatalf("failed evidence unavailable for the payload: %+v", published)
	}
}
