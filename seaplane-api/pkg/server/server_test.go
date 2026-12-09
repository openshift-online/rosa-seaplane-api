package server

import (
	"testing"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
)

func TestPlatformImageContentSources(t *testing.T) {
	cfg := &config.Config{Regional: config.RegionalConfig{
		ServiceImageContentSources: []hypershiftv1beta1.ImageContentSource{{
			Source:  "quay.io/service/app",
			Mirrors: []string{"mirror.example.com/app"},
		}},
		ECRMirrorSources: []string{
			"quay.io/openshift-release-dev/ocp-release",
			"quay.io/app-sre",
		},
		ECRMirrorRegistryAccount: "123456789012",
		ECRMirrorRegistryRegion:  "us-east-1",
		ECRMirrorRepository:      "ocp-mirror",
	}}

	got := platformImageContentSources(cfg)
	want := []string{
		"quay.io/service/app",
		"quay.io/openshift-release-dev/ocp-release",
		"quay.io/app-sre",
	}
	if len(got) != len(want) {
		t.Fatalf("platformImageContentSources() = %#v, want %d entries", got, len(want))
	}
	for i, source := range want {
		if got[i].Source != source {
			t.Errorf("entry %d source = %q, want %q", i, got[i].Source, source)
		}
	}
	ecrMirror := "123456789012.dkr.ecr.us-east-1.amazonaws.com/ocp-mirror"
	for i := 1; i < len(got); i++ {
		if len(got[i].Mirrors) != 1 || got[i].Mirrors[0] != ecrMirror {
			t.Errorf("entry %d mirrors = %v, want [%q]", i, got[i].Mirrors, ecrMirror)
		}
	}
}

func TestPlatformImageContentSourcesEmpty(t *testing.T) {
	if got := platformImageContentSources(&config.Config{}); len(got) != 0 {
		t.Errorf("platformImageContentSources() = %#v, want empty", got)
	}
}
