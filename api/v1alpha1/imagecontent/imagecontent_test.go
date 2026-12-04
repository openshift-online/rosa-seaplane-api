package imagecontent

import (
	"strings"
	"testing"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
)

func TestValidateRepository(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    string
		wantErr string
	}{
		{name: "registry repository", value: "quay.io/example/application", want: "quay.io/example/application"},
		{name: "registry with port", value: "registry.example.com:5000/team/application", want: "registry.example.com:5000/team/application"},
		{name: "registry only", value: "registry.example.com", want: "registry.example.com"},
		{name: "registry only with port", value: "registry.example.com:5000", want: "registry.example.com:5000"},
		{name: "empty", wantErr: "must not be empty"},
		{name: "too long", value: "quay.io/" + strings.Repeat("a", MaxRepositoryNameChars), wantErr: "must not exceed"},
		{name: "uppercase", value: "quay.io/Example/application", wantErr: "lowercase"},
		{name: "wildcard host", value: "*.example.com", want: "*.example.com"},
		{name: "wildcard host with path", value: "*.example.com/team/application", wantErr: "host only"},
		{name: "wildcard host with port", value: "*.example.com:5000", wantErr: "host only"},
		{name: "wildcard in path", value: "quay.io/example/*", wantErr: "wildcard is only allowed"},
		{name: "wildcard in middle of host", value: "foo*.example.com/team", wantErr: "wildcard is only allowed"},
		{name: "double underscore separator", value: "quay.io/example/app__prod", want: "quay.io/example/app__prod"},
		{name: "repeated hyphen separator", value: "quay.io/example/app--prod", want: "quay.io/example/app--prod"},
		{name: "signed port", value: "registry.example.com:+443/team", wantErr: "invalid port"},
		{name: "whitespace", value: "quay.io/example app", wantErr: "whitespace"},
		{name: "familiar name", value: "busybox", wantErr: "canonical"},
		{name: "familiar name with tag", value: "busybox:latest", wantErr: "invalid port"},
		{name: "url", value: "https://quay.io/example/application", wantErr: "registry/repository"},
		{name: "tag", value: "quay.io/example/application:latest", wantErr: "tag"},
		{name: "digest", value: "quay.io/example/application@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", wantErr: "digest"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ValidateRepository(tt.value)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("ValidateRepository() error = %v, want containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("ValidateRepository() error = %v", err)
			}
			if got != tt.want {
				t.Errorf("ValidateRepository() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMatchedProtectedPrefix(t *testing.T) {
	tests := []struct {
		value string
		want  string
		match bool
	}{
		{value: "quay.io/app-sre", want: "quay.io/app-sre", match: true},
		{value: "quay.io/app-sre/team/image", want: "quay.io/app-sre", match: true},
		{value: "registry.redhat.io/openshift4/ose-cli", want: "registry.redhat.io", match: true},
		{value: "quay.io", want: "quay.io/openshift-release-dev/ocp-v4.0-art-dev", match: true},
		{value: "quay.io/customer", match: false},
		{value: "*.redhat.io", want: "registry.redhat.io", match: true},
		{value: "*.redhat.com", want: "registry.access.redhat.com", match: true},
		{value: "*.example.com", match: false},
		{value: "*.redhat.io.example.com", match: false},
		{value: "quay.io/app-sre-other/image", match: false},
		{value: "quay.io/example/app", match: false},
		// An explicit default HTTPS port must not bypass the guard.
		{value: "registry.redhat.io:443", want: "registry.redhat.io", match: true},
		{value: "registry.redhat.io:443/openshift4/ose-cli", want: "registry.redhat.io", match: true},
		{value: "quay.io:443", want: "quay.io/openshift-release-dev/ocp-v4.0-art-dev", match: true},
		{value: "quay.io:443/app-sre", want: "quay.io/app-sre", match: true},
		// Non-default ports identify a different registry, as do unprotected hosts.
		{value: "registry.redhat.io:8443/openshift4/ose-cli", match: false},
		{value: "registry.example.com:443/team", match: false},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			got, match := MatchedProtectedPrefix(tt.value)
			if match != tt.match || got != tt.want {
				t.Errorf("MatchedProtectedPrefix(%q) = (%q, %v), want (%q, %v)", tt.value, got, match, tt.want, tt.match)
			}
		})
	}
}

func TestValidate(t *testing.T) {
	valid := []hypershiftv1beta1.ImageContentSource{{
		Source:  "quay.io/example/application",
		Mirrors: []string{"123456789012.dkr.ecr.us-east-1.amazonaws.com/example/application"},
	}}
	if err := Validate(valid); err != nil {
		t.Fatalf("Validate(valid) error = %v", err)
	}

	duplicateMirrors := []hypershiftv1beta1.ImageContentSource{{
		Source:  valid[0].Source,
		Mirrors: []string{valid[0].Mirrors[0], valid[0].Mirrors[0]},
	}}
	if err := Validate(duplicateMirrors); err == nil || !strings.Contains(err.Error(), "duplicates") {
		t.Fatalf("Validate(duplicate mirrors) error = %v, want duplicate rejection", err)
	}

	tests := []struct {
		name    string
		sources []hypershiftv1beta1.ImageContentSource
		wantErr string
	}{
		{name: "missing mirrors", sources: []hypershiftv1beta1.ImageContentSource{{Source: "quay.io/example/application"}}, wantErr: "at least one mirror"},
		{name: "duplicate sources", sources: []hypershiftv1beta1.ImageContentSource{valid[0], valid[0]}, wantErr: "duplicates"},
		{name: "source equals mirror", sources: []hypershiftv1beta1.ImageContentSource{{Source: valid[0].Source, Mirrors: []string{valid[0].Source}}}, wantErr: "differ from source"},
		{name: "wildcard mirror", sources: []hypershiftv1beta1.ImageContentSource{{Source: valid[0].Source, Mirrors: []string{"*.mirror.example.com"}}}, wantErr: "must not contain wildcards"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := Validate(tt.sources)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestParseJSON(t *testing.T) {
	got, err := ParseJSON([]byte(`[{"source":"quay.io/example/application","mirrors":["123456789012.dkr.ecr.us-east-1.amazonaws.com/example/application"]}]`))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	if len(got) != 1 || got[0].Source != "quay.io/example/application" {
		t.Fatalf("ParseJSON() = %#v", got)
	}

	if _, err := ParseJSON([]byte(`[{"source":"quay.io/example/application","unknown":true}]`)); err == nil {
		t.Fatal("ParseJSON() accepted an unknown field")
	}
	if _, err := ParseJSON([]byte(`[{"source":"quay.io/example/application"}]`)); err == nil {
		t.Fatal("ParseJSON() accepted a source without mirrors")
	}
	if _, err := ParseJSON([]byte(`[{"source":"quay.io/example/application","mirrors":["mirror.example.com/application"]}] {}`)); err == nil || !strings.Contains(err.Error(), "trailing") {
		t.Fatalf("ParseJSON() error = %v, want trailing JSON rejection", err)
	}
}
