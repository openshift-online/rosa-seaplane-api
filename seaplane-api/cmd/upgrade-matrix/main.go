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

// run plans payload tests from regional inventory. After the CI wrapper runs
// the pairs, replay the same inventory and include their results to emit proof.
func run(input io.Reader, output io.Writer) error {
	var request struct {
		Regions           []string              `json:"regions"`
		Inventory         []upgrades.Inventory  `json:"inventory"`
		Target            v1.ChannelRelease     `json:"target"`
		IncludePriorMinor bool                  `json:"includePriorMinor"`
		ReleasedAt        time.Time             `json:"releasedAt"`
		Results           []upgrades.TestResult `json:"results"`
	}
	if err := json.NewDecoder(input).Decode(&request); err != nil {
		return fmt.Errorf("decode upgrade matrix input: %w", err)
	}
	pairs, err := upgrades.Matrix(request.Regions, request.Inventory, request.Target, request.IncludePriorMinor)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	if request.Results == nil {
		return encoder.Encode(pairs)
	}
	proof, err := upgrades.Promotion(pairs, request.Results, request.ReleasedAt)
	if err != nil {
		return err
	}
	return encoder.Encode(map[string]upgrades.PromotionEvidence{request.Target.Version: proof})
}
