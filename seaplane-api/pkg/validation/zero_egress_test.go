package validation

import (
	"strings"
	"testing"
)

func TestIsZeroEgressCluster(t *testing.T) {
	tests := []struct {
		name       string
		properties map[string]string
		want       bool
	}{
		{"absent", nil, false},
		{"true", map[string]string{"zero_egress": "true"}, true},
		{"TRUE", map[string]string{"zero_egress": "TRUE"}, true},
		{"false", map[string]string{"zero_egress": "false"}, false},
		{"unparsable", map[string]string{"zero_egress": "banana"}, false},
		{"other key", map[string]string{"team": "x"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := IsZeroEgressCluster(tt.properties); got != tt.want {
				t.Fatalf("IsZeroEgressCluster() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCanonicalZeroEgressProperty(t *testing.T) {
	for input, want := range map[string]string{"true": "true", "1": "true", "t": "true", "false": "false", "0": "false"} {
		got, ok := CanonicalZeroEgressProperty(input)
		if !ok || got != want {
			t.Errorf("CanonicalZeroEgressProperty(%q) = %q, %v; want %q, true", input, got, ok, want)
		}
	}
	if _, ok := CanonicalZeroEgressProperty("banana"); ok {
		t.Error("CanonicalZeroEgressProperty(banana) ok = true, want false")
	}
}

func TestValidateZeroEgressPropertyCreate(t *testing.T) {
	tests := []struct {
		name            string
		properties      map[string]string
		configured      bool
		wantErrContains string
	}{
		{"absent", nil, false, ""},
		{"false", map[string]string{"zero_egress": "false"}, false, ""},
		{"true with platform mirrors", map[string]string{"zero_egress": "true"}, true, ""},
		{"true without platform mirrors", map[string]string{"zero_egress": "true"}, false, "platform-configured image mirrors"},
		{"unparsable", map[string]string{"zero_egress": "banana"}, true, "must be a boolean"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateZeroEgressPropertyCreate(tt.properties, "spec.properties.zero_egress", tt.configured)
			switch {
			case tt.wantErrContains == "" && len(errs) != 0:
				t.Fatalf("unexpected errors: %v", errs)
			case tt.wantErrContains != "":
				if len(errs) == 0 || !strings.Contains(errs.Error(), tt.wantErrContains) {
					t.Fatalf("errors = %v, want substring %q", errs, tt.wantErrContains)
				}
			}
		})
	}
}

func TestValidateZeroEgressPropertyUpdate(t *testing.T) {
	tests := []struct {
		name            string
		before          map[string]string
		after           map[string]string
		wantErrContains string
	}{
		{"unchanged true", map[string]string{"zero_egress": "true"}, map[string]string{"zero_egress": "true"}, ""},
		{"unchanged absent", nil, map[string]string{"team": "x"}, ""},
		{"true to false rejected", map[string]string{"zero_egress": "true"}, map[string]string{}, "immutable"},
		{"absent to true rejected", nil, map[string]string{"zero_egress": "true"}, "immutable"},
		{"false to true rejected", map[string]string{"zero_egress": "false"}, map[string]string{"zero_egress": "true"}, "immutable"},
		{"true removed via omission is impossible to distinguish; absent-to-false ok", nil, map[string]string{"zero_egress": "false"}, ""},
		{"unparsable value rejected", map[string]string{"zero_egress": "true"}, map[string]string{"zero_egress": "banana"}, "must be a boolean"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			errs := ValidateZeroEgressPropertyUpdate(tt.before, tt.after, "spec.properties.zero_egress")
			switch {
			case tt.wantErrContains == "" && len(errs) != 0:
				t.Fatalf("unexpected errors: %v", errs)
			case tt.wantErrContains != "":
				if len(errs) == 0 || !strings.Contains(errs.Error(), tt.wantErrContains) {
					t.Fatalf("errors = %v, want substring %q", errs, tt.wantErrContains)
				}
			}
		})
	}
}
