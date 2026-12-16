package upgrades

import (
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
)

var ciExampleStart = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)

func ciExampleRows(t *testing.T, prefix string) [][]string {
	t.Helper()
	path := os.Getenv("SEAPLANE_UPGRADE_EXAMPLES")
	var content []byte
	var err error
	if path == "" {
		content, err = os.ReadFile("../../../../rosa-seaplane-cluster-ugprades/docs/design/cluster-upgrades-examples.md") //nolint:misspell // The sibling worktree has this literal directory name.
		if os.IsNotExist(err) {
			content, err = os.ReadFile("../../../seaplane-operator/internal/controller/testdata/cluster-upgrades-examples.md")
		}
	} else {
		content, err = os.ReadFile(path)
	}
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]string
	for line := range strings.SplitSeq(string(content), "\n") {
		suffix, found := strings.CutPrefix(line, "| "+prefix)
		if !found || len(suffix) == 0 || suffix[0] < '0' || suffix[0] > '9' {
			continue
		}
		fields := strings.SplitN(strings.Trim(line, "|"), "|", 4)
		if len(fields) != 4 {
			t.Fatalf("malformed CI example %q", line)
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
		}
		rows = append(rows, fields)
	}
	return rows
}

func TestUpgradeDesignMatrix(t *testing.T) {
	rows := ciExampleRows(t, "X")
	if len(rows) != 4 {
		t.Fatalf("got %d matrix rows, want X1–X4", len(rows))
	}
	for _, row := range rows {
		t.Run(row[0], func(t *testing.T) {
			regions := []string{"east", "west"}
			inventory := []Inventory{
				{Region: "east", Running: []string{"4.20.13", "4.21.3"}},
				{Region: "west", Running: []string{"4.21.5"}, Pinned: []string{"4.21.1"}},
			}
			target := api.ChannelRelease{Version: "4.21.6", Image: "example.test/release:target"}
			kind, yPlusOne := CandidateRun, false
			const newSource = "candidate 4.21.6; a cluster reaches 4.21.4 after the run starts"
			switch row[1] {
			case "nightly for 4.21":
				kind = NightlyRun
				target.Version = "4.21.0-0.nightly-2026-12-12-120000"
			case "candidate 4.21.6", newSource:
			case "candidate 4.22.0-rc.1, a Y+1 target":
				target.Version, yPlusOne = "4.22.0-rc.1", true
			default:
				t.Fatalf("unsupported matrix fixture %q", row[1])
			}
			run, err := StartRun(row[0], kind, ciExampleStart, regions, inventory, target, yPlusOne)
			if err != nil {
				t.Fatal(err)
			}
			want := strings.Split(strings.SplitN(row[2], ". The run's result", 2)[0], ", ")
			if got := matrixSources(t, run, target); !slices.Equal(got, want) {
				t.Fatalf("%s sources = %v, want %v", row[1], got, want)
			}

			finished := func(r *Run) {
				t.Helper()
				results := make([]TestResult, 0, len(r.Pairs))
				for _, pair := range r.Pairs {
					results = append(results, TestResult{TestPair: pair, Passed: true})
				}
				if _, err := r.Record(ciExampleStart.Add(time.Hour), results); err != nil {
					t.Fatal(err)
				}
			}
			if row[1] == newSource {
				inventory[1].Running = append(inventory[1].Running, "4.21.4")
				finished(&run)
				proof, err := LatestEvidence([]Run{run})
				if err != nil || !proof[target.Version].Passed {
					t.Fatalf("updated fleet invalidated a finished run: %v, %v", proof, err)
				}
				next, err := StartRun("next", kind, ciExampleStart.Add(2*time.Hour), regions, inventory, target, yPlusOne)
				if err != nil {
					t.Fatal(err)
				}
				if got := matrixSources(t, next, target); !slices.Equal(got, []string{"4.21.1", "4.21.3", "4.21.4", "4.21.5"}) {
					t.Fatalf("new run did not capture the changed fleet: %v", got)
				}
			}
		})
	}
}

func matrixSources(t *testing.T, run Run, target api.ChannelRelease) []string {
	t.Helper()
	var got []string
	var installs []string
	for _, pair := range run.Pairs {
		if pair.To != target {
			t.Fatalf("pair lost its exact target: %+v", pair)
		}
		if pair.FromVersion == "" {
			installs = append(installs, pair.Region)
		} else {
			got = append(got, pair.FromVersion)
		}
	}
	if !slices.Equal(installs, []string{"east", "west"}) {
		t.Fatalf("direct install regions = %v, want east and west", installs)
	}
	slices.Sort(got)
	return got
}

func TestUpgradeDesignCIResults(t *testing.T) {
	rows := ciExampleRows(t, "R")
	if len(rows) != 8 {
		t.Fatalf("got %d CI results rows, want R1–R8", len(rows))
	}
	target := api.ChannelRelease{Version: "4.21.6", Image: "example.test/release:exact"}
	for _, row := range rows {
		t.Run(row[0], func(t *testing.T) {
			runCount := 0
			makeRun := func(kind RunKind, size, observed int, pass bool, started time.Time) Run {
				t.Helper()
				regions := []string{"east"}
				inventory := []Inventory{{Region: "east"}}
				for i := 0; i < size-1; i++ {
					inventory[0].Running = append(inventory[0].Running, fmt.Sprintf("4.21.%d", 20+i))
				}
				runCount++
				run, err := StartRun(fmt.Sprint(runCount), kind, started, regions, inventory, target, false)
				if err != nil {
					t.Fatal(err)
				}
				var results []TestResult
				for _, pair := range run.Pairs[:observed] {
					results = append(results, TestResult{TestPair: pair, Passed: pass})
				}
				revert, err := run.Record(started.Add(time.Minute), results)
				if err != nil {
					t.Fatal(err)
				}
				if (revert != nil) != (observed > 0 && !pass && kind == NightlyRun) {
					t.Fatalf("revert = %+v, kind = %s, passed = %t", revert, kind, pass)
				}
				if revert != nil && (revert.RunID != run.ID || revert.Target != run.Target) {
					t.Fatal("nightly revert was not bound to the failed run and payload")
				}
				return run
			}
			old := func(pass bool) Run { return makeRun(CandidateRun, 2, 2, pass, ciExampleStart.Add(-time.Hour)) }
			newRun := func(pass bool) Run { return makeRun(CandidateRun, 2, 2, pass, ciExampleStart) }
			var runs []Run
			switch row[1] {
			case "passed":
				runs = []Run{newRun(true)}
			case "pending":
				runs = []Run{makeRun(CandidateRun, 2, 0, true, ciExampleStart)}
			case "passed, then pending":
				runs = []Run{makeRun(CandidateRun, 2, 1, true, ciExampleStart), old(true)}
			case "passed, then failed":
				runs = []Run{newRun(false), old(true)}
			case "failed, then passed":
				runs = []Run{newRun(true), old(false)}
			case "passed 90 days ago, nothing since":
				runs = []Run{makeRun(CandidateRun, 2, 2, true, ciExampleStart.Add(-90*24*time.Hour))}
			case "one run: 11 of 12 pairings passed, 1 still running":
				runs = []Run{old(true), makeRun(CandidateRun, 12, 11, true, ciExampleStart)}
			case "one run: 1 pairing failed, 3 still running":
				runs = []Run{makeRun(NightlyRun, 4, 1, false, ciExampleStart)}
			default:
				t.Fatalf("unsupported CI fixture %q", row[1])
			}
			checkCIResultExample(t, row[1], row[2], target, runs)
		})
	}
}

func checkCIResultExample(t *testing.T, scenario, result string, target api.ChannelRelease, runs []Run) {
	t.Helper()
	proof, err := LatestEvidence(runs)
	if err != nil {
		t.Fatal(err)
	}
	got, present := EvidenceFor(proof, target)
	wantPresent, wantPassed := true, true
	switch result {
	case "passed":
	case "none, which is not a pass":
		wantPresent = false
	case "failed":
		wantPassed = false
	case "the run is pending; the payload result is unchanged":
		run := runs[len(runs)-1]
		state, err := run.State()
		if err != nil || state != RunPending || run.FinishedAt != nil {
			t.Fatalf("last run state = %s, err=%v, finished=%v", state, err, run.FinishedAt)
		}
		previous, err := LatestEvidence(runs[:len(runs)-1])
		if err != nil {
			t.Fatal(err)
		}
		prior, ok := EvidenceFor(previous, target)
		if present != ok || got != prior {
			t.Fatalf("pending run changed evidence from %+v to %+v", prior, got)
		}
		wantPresent, wantPassed = ok, prior.Passed
	case "the run has failed":
		wantPassed = false
		run := runs[len(runs)-1]
		state, err := run.State()
		if err != nil || state != RunFailed || run.FinishedAt == nil || len(run.Results) != 1 || len(run.Pairs) < 2 {
			t.Fatalf("run with unfinished pairings = %s, err=%v", state, err)
		}
		more := TestResult{TestPair: run.Pairs[1], Passed: true}
		if revert, err := run.Record(ciExampleStart.Add(time.Hour), []TestResult{more}); err != nil || revert != nil || len(run.Results) != 1 {
			t.Fatalf("late pairing changed a terminal run or repeated its revert: %v, %v", revert, err)
		}
	default:
		t.Fatalf("unsupported CI outcome %q", result)
	}
	if present != wantPresent || present && got.Passed != wantPassed {
		t.Fatalf("%s: evidence = %+v, present=%t (%s)", scenario, got, present, result)
	}
	if _, other := EvidenceFor(proof, api.ChannelRelease{Version: target.Version, Image: "other-image"}); other {
		t.Fatal("evidence was applied to a different payload with the same version")
	}
}
