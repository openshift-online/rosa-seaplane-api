package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/openshift-online/rosa-seaplane-api/hack/api-codegen/pkg/storagecrd"
	"sigs.k8s.io/yaml"
)

func main() {
	apiDir := flag.String("api-dir", "", "Go package directory containing internal API types (e.g. ./api/v1alpha1)")
	outputDir := flag.String("output-dir", "", "Directory where generated storage CRD YAML files are written")
	kindsFlag := flag.String("kinds", "", "Optional comma-separated list of Kind names to generate (default: all root CRDs)")
	flag.Parse()

	if *apiDir == "" || *outputDir == "" {
		fmt.Fprintln(os.Stderr, "Error: --api-dir and --output-dir are required")
		flag.Usage()
		os.Exit(1)
	}

	var kinds []string
	if *kindsFlag != "" {
		for _, k := range strings.Split(*kindsFlag, ",") {
			if trimmed := strings.TrimSpace(k); trimmed != "" {
				kinds = append(kinds, trimmed)
			}
		}
	}

	crds, err := storagecrd.Generate(context.Background(), storagecrd.Options{
		APIDir: *apiDir,
		Kinds:  kinds,
	})
	if err != nil {
		log.Fatalf("generating storage CRDs: %v", err)
	}

	if err := os.MkdirAll(*outputDir, 0755); err != nil {
		log.Fatalf("creating output dir %s: %v", *outputDir, err)
	}

	for _, crd := range crds {
		data, err := yaml.Marshal(crd)
		if err != nil {
			log.Fatalf("marshaling CRD %s: %v", crd.Name, err)
		}
		outPath := filepath.Join(*outputDir, fmt.Sprintf("%s_%s.yaml", crd.Spec.Group, crd.Spec.Names.Plural))
		if err := os.WriteFile(outPath, data, 0644); err != nil {
			log.Fatalf("writing %s: %v", outPath, err)
		}
		fmt.Printf("Generated storage CRD %s -> %s\n", crd.Spec.Names.Kind, outPath)
	}
}
