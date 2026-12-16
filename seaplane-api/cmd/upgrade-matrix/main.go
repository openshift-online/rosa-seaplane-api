package main

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"time"

	v1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
)

func main() {
	if err := run(os.Stdin, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// run plans a fixed matrix, records worker results, or publishes evidence from
// run artifacts. Requests without run fields use the original one-shot mode.
func run(input io.Reader, output io.Writer) error {
	var request struct {
		Regions           []string              `json:"regions"`
		Inventory         []upgrades.Inventory  `json:"inventory"`
		Target            v1.ChannelRelease     `json:"target"`
		IncludePriorMinor bool                  `json:"includePriorMinor"`
		ReleasedAt        time.Time             `json:"releasedAt"`
		Results           []upgrades.TestResult `json:"results"`
		RunID             string                `json:"runId"`
		Kind              upgrades.RunKind      `json:"kind"`
		At                time.Time             `json:"at"`
		Run               *upgrades.Run         `json:"run"`
		Runs              []upgrades.Run        `json:"runs"`
	}
	if err := json.NewDecoder(input).Decode(&request); err != nil {
		return fmt.Errorf("decode upgrade matrix input: %w", err)
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	switch {
	case request.Runs != nil:
		proof, err := upgrades.LatestEvidence(request.Runs)
		if err != nil {
			return err
		}
		return encoder.Encode(proof)
	case request.Run != nil:
		revert, err := request.Run.Record(request.At, request.Results)
		if err != nil {
			return err
		}
		state, err := request.Run.State()
		if err != nil {
			return err
		}
		return encoder.Encode(struct {
			Run    *upgrades.Run           `json:"run"`
			State  upgrades.RunState       `json:"state"`
			Revert *upgrades.RevertRequest `json:"revertRequest,omitempty"`
		}{request.Run, state, revert})
	case request.RunID != "":
		run, err := upgrades.StartRun(request.RunID, request.Kind, request.At, request.Regions, request.Inventory, request.Target, request.IncludePriorMinor)
		if err != nil {
			return err
		}
		return encoder.Encode(run)
	}
	pairs, err := upgrades.Matrix(request.Regions, request.Inventory, request.Target, request.IncludePriorMinor)
	if err != nil {
		return err
	}
	if request.Results == nil {
		return encoder.Encode(pairs)
	}
	proof, err := upgrades.Promotion(pairs, request.Results, request.ReleasedAt)
	if err != nil {
		return err
	}
	return encoder.Encode(map[string]upgrades.PromotionEvidence{request.Target.Version: proof})
}
