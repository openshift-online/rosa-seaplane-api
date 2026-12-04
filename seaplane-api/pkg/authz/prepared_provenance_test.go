package authz

import (
	"errors"
	"slices"
	"strings"
	"testing"

	cedar "github.com/cedar-policy/cedar-go"
)

func TestEvaluationFailureProvenance(t *testing.T) {
	records := readFixture()
	known := cedar.PolicyID(bindingDiagnosticID(records[0].Attachment))
	const unknown cedar.PolicyID = "not-in-set"
	for _, tc := range []struct {
		name        string
		diagnostics cedar.Diagnostic
		engineError error
	}{
		{name: "engine error", engineError: errors.New("engine failure")},
		{name: "unknown reason", diagnostics: cedar.Diagnostic{Reasons: []cedar.DiagnosticReason{{PolicyID: unknown}}}},
		{name: "known diagnostic", diagnostics: cedar.Diagnostic{Errors: []cedar.DiagnosticError{{PolicyID: known}}}},
		{name: "mixed diagnostics", diagnostics: cedar.Diagnostic{Errors: []cedar.DiagnosticError{{PolicyID: unknown}, {PolicyID: known}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Even an allow is unusable when evaluation reports an error.
			fixture := resolvedFixture(t, region, records)
			fixture.evaluate = func(*cedar.PolicySet, cedar.EntityMap, cedar.Request) (cedar.Decision, cedar.Diagnostic, error) {
				return cedar.Allow, tc.diagnostics, tc.engineError
			}
			p, err := fixture.Prepare(t.Context(), testIdentity(sessionARN), testRequestContext())
			if err != nil {
				t.Fatal(err)
			}
			decision, err := p.Check(t.Context(), DescribeCluster, testCluster())
			failure := checkFailure(t, err, StageEvaluation)
			if decision.Allowed || len(decision.Provenance) != 0 || !slices.Equal(failure.Diagnostics, tc.diagnostics.Errors) {
				t.Fatalf("wrong evaluation result: %+v, %+v", decision, failure)
			}

			// An unknown ID must not erase the attribution of a known diagnostic.
			var wantSources []Provenance
			if len(tc.diagnostics.Errors) != 0 {
				wantSources = []Provenance{p.provenance[known]}
			}
			if !slices.Equal(failure.Provenance, wantSources) || (tc.name == "mixed diagnostics" && !strings.Contains(failure.Err.Error(), string(unknown))) {
				t.Fatalf("wrong evaluation attribution: %+v", failure)
			}
		})
	}
}

func TestResolvedBindingFailureProvenance(t *testing.T) {
	records := readFixture()
	records[0].Policy.Content = "forbid( secret"
	fixture := resolvedFixture(t, region, records)
	prepared, err := fixture.Prepare(t.Context(), testIdentity(sessionARN), testRequestContext())
	if prepared != nil {
		t.Fatal("invalid stored policy produced prepared inputs")
	}
	failure := checkFailure(t, err, StageBinding)
	if len(failure.Provenance) != 1 {
		t.Fatalf("missing binding provenance: %+v", failure)
	}
	source := failure.Provenance[0]
	if source.PolicyID != "read" || source.AttachmentID != "role-read" || source.PolicyRevision != records[0].Policy.Revision || source.AttachmentRevision != records[0].Attachment.Revision {
		t.Fatalf("lost stored revisions: %+v", source)
	}
}
