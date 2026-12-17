package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"

	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

const (
	fleetGraphPath  = "/api/upgrades_info/v1/graph"
	fleetGraphQuery = "arch=amd64&channel=stable-4.20"
	fleetSippyPath  = "/api/releases/tags"
	fleetSippyQuery = "release=4.20"
	fleetPinLabel   = "seaplane.io/pin-version"
)

// A snapshot can serve multiple channels or releases, keyed by the encoded query string.
type releaseSnapshot map[string]json.RawMessage

type fleetFixture struct {
	InstallSeconds  int                               `json:"installSeconds"`
	UpgradeSeconds  int                               `json:"upgradeSeconds"`
	ClusterProfiles []map[string][]fixtureStatusEvent `json:"clusterProfiles"`
	Cincinnati      map[string]releaseSnapshot        `json:"cincinnati"`
	Sippy           map[string]releaseSnapshot        `json:"sippy"`
	Steps           []fleetFixtureStep                `json:"steps"`
}

type fixtureStatusEvent struct {
	AfterSeconds int         `json:"afterSeconds"`
	Phase        hostedPhase `json:"phase"`
}

type fleetFixtureStep struct {
	Name           string            `json:"name"`
	Cincinnati     string            `json:"cincinnati"`
	Sippy          string            `json:"sippy"`
	GitOps         *fleetGitOps      `json:"gitOps"`
	CI             map[string]string `json:"ci"`
	Pin            *fleetPin         `json:"pin"`
	AdvanceSeconds int               `json:"advanceSeconds"`
	DesiredVersion string            `json:"desiredVersion"`
}

type fleetGitOps struct {
	Revision   string `json:"revision"`
	MinVersion string `json:"minVersion"`
}

type fleetPin struct {
	Version string `json:"version"`
}

type fixtureInputs struct {
	cincinnati releaseSnapshot
	sippy      releaseSnapshot
	gitOps     fleetGitOps
	ci         map[string]string
}

type fleetFixtureReplay struct {
	fixture fleetFixture
	server  *httptest.Server
	inputs  atomic.Pointer[fixtureInputs]
}

func loadFleetFixture() (fleetFixture, error) {
	var fixture fleetFixture
	data, err := os.ReadFile("testdata/fleet-simulation.json")
	if err != nil {
		return fixture, err
	}
	return fixture, json.Unmarshal(data, &fixture)
}

func newFleetFixtureReplay(fixture fleetFixture) *fleetFixtureReplay {
	replay := &fleetFixtureReplay{fixture: fixture}
	replay.inputs.Store(&fixtureInputs{})
	replay.server = httptest.NewServer(http.HandlerFunc(replay.serveHTTP))
	return replay
}

func (r *fleetFixtureReplay) apply(ctx context.Context, step fleetFixtureStep, c client.Client, pinTarget client.ObjectKey) error {
	next := *r.inputs.Load()
	if step.Cincinnati != "" {
		snapshot, ok := r.fixture.Cincinnati[step.Cincinnati]
		if !ok {
			return fmt.Errorf("unknown Cincinnati snapshot %q", step.Cincinnati)
		}
		next.cincinnati = snapshot
	}
	if step.Sippy != "" {
		snapshot, ok := r.fixture.Sippy[step.Sippy]
		if !ok {
			return fmt.Errorf("unknown Sippy snapshot %q", step.Sippy)
		}
		next.sippy = snapshot
	}
	if step.GitOps != nil {
		next.gitOps = *step.GitOps
	}
	if step.CI != nil {
		next.ci = step.CI
	}
	if step.Pin != nil {
		// Replay the persisted effect of an approved action. ZOA entry points
		// and approval checks belong to the phases that add them.
		if err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			var cluster seaplanev1alpha1.Cluster
			if err := c.Get(ctx, pinTarget, &cluster); err != nil {
				return err
			}
			if step.Pin.Version == "" {
				delete(cluster.Labels, fleetPinLabel)
			} else {
				if cluster.Labels == nil {
					cluster.Labels = make(map[string]string)
				}
				cluster.Labels[fleetPinLabel] = step.Pin.Version
			}
			return c.Update(ctx, &cluster)
		}); err != nil {
			return fmt.Errorf("apply fixture pin to %s: %w", pinTarget, err)
		}
	}
	r.inputs.Store(&next)
	return nil
}

func (r *fleetFixtureReplay) serveHTTP(w http.ResponseWriter, req *http.Request) {
	inputs := r.inputs.Load()
	query := req.URL.Query().Encode()
	var body json.RawMessage
	switch req.URL.Path {
	case fleetGraphPath:
		body = inputs.cincinnati[query]
	case fleetSippyPath:
		body = inputs.sippy[query]
	}
	if req.Method != http.MethodGet || len(body) == 0 {
		http.NotFound(w, req)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

func (r *fleetFixtureReplay) getJSON(ctx context.Context, path string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.server.URL+path, nil)
	if err != nil {
		return err
	}
	resp, err := r.server.Client().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("fixture %s: %s", path, resp.Status)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

type fixtureGraph struct {
	Nodes []struct {
		Version string `json:"version"`
		Payload string `json:"payload"`
	} `json:"nodes"`
	Edges            [][2]int          `json:"edges"`
	ConditionalEdges []json.RawMessage `json:"conditionalEdges"`
}
