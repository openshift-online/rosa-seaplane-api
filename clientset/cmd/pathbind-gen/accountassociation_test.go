package main

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openshift-online/rosa-seaplane-api/clientset/cmd/pathbind-gen/pkg"
	"gopkg.in/yaml.v3"
)

func TestInitIncludesAccountAssociation(t *testing.T) {
	output := filepath.Join(t.TempDir(), "draft.yaml")
	if err := runInit("../../../hack/api-codegen/pkg/registry/field_metadata.json", "../../../api/v1alpha1/public/openapi.yaml", output); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	var draft pkg.Draft
	if err := yaml.Unmarshal(data, &draft); err != nil {
		t.Fatal(err)
	}
	association, ok := draft.Resources["aWSAccountAssociation"]
	if !ok || association.SDKType != "v1alpha1.AWSAccountAssociation" {
		t.Fatalf("association not registered: %+v", draft.Resources)
	}
	fields := map[string]pkg.DraftField{}
	for _, field := range association.Fields {
		fields[field.Path] = field
	}
	for _, path := range []string{"spec.prefix", "spec.path", "spec.configurationRevision"} {
		field, ok := fields[path]
		if !ok || field.GoType != "string" || !reflect.DeepEqual(field.Operations, []string{"create"}) {
			t.Errorf("incorrect generated input %s: %+v", path, field)
		}
	}
	if !reflect.DeepEqual(fields["metadata.uid"].Operations, []string{"read"}) {
		t.Error("metadata.uid must be read-only")
	}
	// GET-only configuration is accessed through its generated typed client,
	// not presented as writable CLI/Terraform configuration inputs.
	if _, ok := draft.Resources["seaplaneConfig"]; ok {
		t.Error("platform-authored configuration exposed as writable inputs")
	}
}
