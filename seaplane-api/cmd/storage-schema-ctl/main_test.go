package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

func TestParseGVK(t *testing.T) {
	got, err := parseGVK("seaplane.io/v1alpha1/NodePool")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "NodePool"}
	if got != want {
		t.Fatalf("got %v, want %v", got, want)
	}

	for _, bad := range []string{"", "seaplane.io", "seaplane.io/v1alpha1", "seaplane.io//NodePool", "seaplane.io/v1alpha1/"} {
		if _, err := parseGVK(bad); err == nil {
			t.Fatalf("expected error for %q", bad)
		}
	}
}

func TestTypedWriterRoundTrips(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add scheme: %v", err)
	}

	unknownGVK := schema.GroupVersionKind{Group: "unknown.io", Version: "v1", Kind: "Thing"}
	if rts := typedWriterRoundTrips(scheme, unknownGVK); rts != nil {
		t.Fatalf("expected nil round trips for unknown GVK, got %d", len(rts))
	}

	npGVK := schema.GroupVersionKind{Group: "seaplane.io", Version: "v1alpha1", Kind: "NodePool"}
	rts := typedWriterRoundTrips(scheme, npGVK)
	if len(rts) != 2 {
		t.Fatalf("expected 2 round trips (spec + status), got %d", len(rts))
	}

	stored := []byte(`{"apiVersion":"seaplane.io/v1alpha1","kind":"NodePool","metadata":{"name":"demo.workers","namespace":"account-1"},"spec":{"accountId":"1","nodePool":{"clusterName":"demo","release":{"image":""},"platform":{"type":"AWS"}}},"status":{"phase":"Ready"}}`)

	// Spec round-trip preserves stored status.
	specOut, err := rts[0](stored)
	if err != nil {
		t.Fatalf("spec round-trip failed: %v", err)
	}
	var specDoc map[string]any
	if err := json.Unmarshal(specOut, &specDoc); err != nil {
		t.Fatalf("unmarshal specOut: %v", err)
	}
	statusMap, ok := specDoc["status"].(map[string]any)
	if !ok || statusMap["phase"] != "Ready" {
		t.Fatalf("spec round-trip did not preserve stored status: %s", string(specOut))
	}

	// Status round-trip preserves stored spec.
	statusOut, err := rts[1](stored)
	if err != nil {
		t.Fatalf("status round-trip failed: %v", err)
	}
	var statusDoc map[string]any
	if err := json.Unmarshal(statusOut, &statusDoc); err != nil {
		t.Fatalf("unmarshal statusOut: %v", err)
	}
	specMap, ok := statusDoc["spec"].(map[string]any)
	if !ok || specMap["accountId"] != "1" {
		t.Fatalf("status round-trip did not preserve stored spec: %s", string(statusOut))
	}

	// Malformed JSON returns an error.
	if _, err := rts[0]([]byte(`{invalid`)); err == nil {
		t.Fatalf("expected error on invalid JSON")
	}
}

func TestRunPublishOrSync_InputErrors(t *testing.T) {
	scheme := runtime.NewScheme()
	ctx := context.Background()

	if err := runPublishOrSync(ctx, nil, scheme, filepath.Join(t.TempDir(), "missing"), false); err == nil {
		t.Fatalf("expected error for missing directory")
	}

	emptyDir := t.TempDir()
	if err := runPublishOrSync(ctx, nil, scheme, emptyDir, false); err == nil {
		t.Fatalf("expected error for empty directory")
	}

	badYAMLDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badYAMLDir, "bad.yaml"), []byte("kind: [unterminated"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runPublishOrSync(ctx, nil, scheme, badYAMLDir, false); err == nil {
		t.Fatalf("expected error for invalid YAML")
	}

	noVerDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(noVerDir, "nover.yaml"), []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nspec:\n  group: seaplane.io\n  names:\n    kind: Foo\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := runPublishOrSync(ctx, nil, scheme, noVerDir, false); err == nil {
		t.Fatalf("expected error for CRD without versions")
	}
}
