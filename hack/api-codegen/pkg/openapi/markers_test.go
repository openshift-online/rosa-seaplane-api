package openapi

import (
	"errors"
	"testing"

	"sigs.k8s.io/controller-tools/pkg/markers"
)

type markerRegisterFunc func(*markers.Definition) error

func (f markerRegisterFunc) Register(definition *markers.Definition) error {
	return f(definition)
}

func TestRegisterOpenAPIMarkers(t *testing.T) {
	var registry markers.Registry
	if err := registerOpenAPIMarkers(&registry); err != nil {
		t.Fatalf("registerOpenAPIMarkers(): %v", err)
	}
	definitions := registry.AllDefinitions()
	targets := make(map[markers.TargetType]bool, len(definitions))
	for _, definition := range definitions {
		targets[definition.Target] = true
	}
	if len(definitions) != 2 || !targets[markers.DescribesType] || !targets[markers.DescribesField] {
		t.Fatal("OpenAPI marker was not registered for both types and fields")
	}
}

func TestRegisterOpenAPIMarkerReturnsDefinitionAndRegistryErrors(t *testing.T) {
	if err := registerOpenAPIMarker(
		markerRegisterFunc(func(*markers.Definition) error { return nil }),
		"invalid",
		markers.DescribesType,
		make(chan int),
	); err == nil {
		t.Fatal("registerOpenAPIMarker() accepted an unsupported marker type")
	}

	wantErr := errors.New("registry unavailable")
	reject := markerRegisterFunc(func(*markers.Definition) error { return wantErr })
	if err := registerOpenAPIMarker(reject, "seaplane:openapi:test", markers.DescribesType, additionalProperties(false)); !errors.Is(err, wantErr) {
		t.Fatalf("registerOpenAPIMarker() error = %v, want %v", err, wantErr)
	}
	if err := registerOpenAPIMarkers(reject); !errors.Is(err, wantErr) {
		t.Fatalf("registerOpenAPIMarkers() error = %v, want %v", err, wantErr)
	}
}
