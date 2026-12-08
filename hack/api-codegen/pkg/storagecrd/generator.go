package storagecrd

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"golang.org/x/tools/go/packages"
	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	runtimeschema "k8s.io/apimachinery/pkg/runtime/schema"
	crdgen "sigs.k8s.io/controller-tools/pkg/crd"
	crdmarkers "sigs.k8s.io/controller-tools/pkg/crd/markers"
	"sigs.k8s.io/controller-tools/pkg/loader"
	ctmarkers "sigs.k8s.io/controller-tools/pkg/markers"
)

// Generate builds shape-only storage CRDs from internal Go types in opts.APIDir,
// attaches +seaplane:storage:* marker rules, and compiles every resulting CRD
// against Kubernetes structural OpenAPI and CEL validation.
func Generate(ctx context.Context, opts Options) ([]apiextensionsv1.CustomResourceDefinition, error) {
	if opts.APIDir == "" {
		return nil, fmt.Errorf("APIDir is required")
	}

	bindings, err := ScanStorageMarkers(opts.APIDir)
	if err != nil {
		return nil, fmt.Errorf("scanning storage markers: %w", err)
	}

	crds, err := buildShapeOnlyCRDs(opts.APIDir, opts.Kinds)
	if err != nil {
		return nil, fmt.Errorf("building shape-only CRDs: %w", err)
	}

	byKind := make(map[string][]RuleBinding)
	for _, b := range bindings {
		byKind[b.OwnerKind] = append(byKind[b.OwnerKind], b)
	}

	for i := range crds {
		crd := &crds[i]
		kind := crd.Spec.Names.Kind
		if len(crd.Spec.Versions) == 0 || crd.Spec.Versions[0].Schema == nil || crd.Spec.Versions[0].Schema.OpenAPIV3Schema == nil {
			return nil, fmt.Errorf("CRD %s has no openAPIV3Schema", kind)
		}

		rootSchema := crd.Spec.Versions[0].Schema.OpenAPIV3Schema
		if err := applyBindings(rootSchema, byKind[kind]); err != nil {
			return nil, fmt.Errorf("applying storage markers to %s: %w", kind, err)
		}

		if err := ValidateCompiledCRD(ctx, crd); err != nil {
			return nil, fmt.Errorf("validating storage CRD %s: %w", kind, err)
		}
	}

	return crds, nil
}

func buildShapeOnlyCRDs(apiDir string, filterKinds []string) ([]apiextensionsv1.CustomResourceDefinition, error) {
	roots, err := loader.LoadRootsWithConfig(&packages.Config{Dir: apiDir}, ".")
	if err != nil {
		return nil, fmt.Errorf("loading packages from %s: %w", apiDir, err)
	}

	reg := &ctmarkers.Registry{}
	if err := crdmarkers.Register(reg); err != nil {
		return nil, fmt.Errorf("registering controller-tools markers: %w", err)
	}

	parser := &crdgen.Parser{
		Collector:           &ctmarkers.Collector{Registry: reg},
		Checker:             &loader.TypeChecker{},
		AllowDangerousTypes: true,
	}
	crdgen.AddKnownTypes(parser)

	for _, root := range roots {
		parser.NeedPackage(root)
	}

	metav1Pkg := crdgen.FindMetav1(roots)
	if metav1Pkg == nil {
		return nil, fmt.Errorf("metav1 package not found in imports of %s", apiDir)
	}
	kubeKinds := crdgen.FindKubeKinds(parser, metav1Pkg)

	wantKinds := make(map[string]bool, len(filterKinds))
	for _, k := range filterKinds {
		wantKinds[k] = true
	}

	var gks []runtimeschema.GroupKind
	for _, gk := range kubeKinds {
		if strings.HasSuffix(gk.Kind, "List") {
			continue
		}
		if len(wantKinds) > 0 && !wantKinds[gk.Kind] {
			continue
		}
		gks = append(gks, gk)
	}

	sort.Slice(gks, func(i, j int) bool {
		if gks[i].Group != gks[j].Group {
			return gks[i].Group < gks[j].Group
		}
		return gks[i].Kind < gks[j].Kind
	})

	if len(filterKinds) > 0 && len(gks) != len(filterKinds) {
		found := make(map[string]bool, len(gks))
		for _, gk := range gks {
			found[gk.Kind] = true
		}
		var missing []string
		for _, k := range filterKinds {
			if !found[k] {
				missing = append(missing, k)
			}
		}
		return nil, fmt.Errorf("requested kinds not found in %s: %s", apiDir, strings.Join(missing, ", "))
	}

	crds := make([]apiextensionsv1.CustomResourceDefinition, 0, len(gks))
	for _, gk := range gks {
		parser.NeedCRDFor(gk, nil)
		crd, ok := parser.CustomResourceDefinitions[gk]
		if !ok {
			return nil, fmt.Errorf("controller-tools did not emit CRD for %s", gk.String())
		}

		// Clear controller-gen metadata and strip every non-shape validation/default.
		crd.Annotations = nil
		for vi := range crd.Spec.Versions {
			v := &crd.Spec.Versions[vi]
			v.AdditionalPrinterColumns = nil
			if v.Schema != nil && v.Schema.OpenAPIV3Schema != nil {
				stripToShapeOnly(v.Schema.OpenAPIV3Schema)
			}
		}
		crds = append(crds, crd)
	}

	if err := collectPackageErrors(roots); err != nil {
		return nil, err
	}

	return crds, nil
}

func collectPackageErrors(roots []*loader.Package) error {
	visited := make(map[*loader.Package]bool)
	var errs []string
	var walk func(pkg *loader.Package)
	walk = func(pkg *loader.Package) {
		if pkg == nil || visited[pkg] {
			return
		}
		visited[pkg] = true
		for _, e := range pkg.Errors {
			// Skip packages.TypeError produced by controller-tools's partial syntax loading
			// of transitive stdlib/upstream packages (matches controller-gen's PrintErrors filter).
			if e.Kind == packages.TypeError {
				continue
			}
			errs = append(errs, fmt.Sprintf("%s: %v", pkg.PkgPath, e))
		}
		for _, dep := range pkg.Imports() {
			walk(dep)
		}
	}
	for _, root := range roots {
		walk(root)
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return fmt.Errorf("controller-tools package errors: %s", strings.Join(errs, "; "))
	}
	return nil
}

// stripToShapeOnly removes all kubebuilder and upstream HyperShift validation
// markers and defaults while preserving JSON wire shape and structural metadata.
func stripToShapeOnly(s *apiextensionsv1.JSONSchemaProps) {
	if s == nil {
		return
	}

	s.Description = ""
	s.Default = nil
	s.Required = nil
	s.Enum = nil
	s.Minimum = nil
	s.Maximum = nil
	s.ExclusiveMinimum = false
	s.ExclusiveMaximum = false
	s.MultipleOf = nil
	s.MinLength = nil
	s.MaxLength = nil
	s.Pattern = ""
	s.MinItems = nil
	s.MaxItems = nil
	s.UniqueItems = false
	s.MinProperties = nil
	s.MaxProperties = nil
	s.Nullable = false
	s.XListType = nil
	s.XListMapKeys = nil
	s.XMapType = nil
	s.XValidations = nil
	s.AllOf = nil
	s.OneOf = nil
	s.Not = nil

	// Preserve int-or-string wire encoding anyOf ([integer, string]); strip all other anyOf rules.
	if s.XIntOrString {
		s.AnyOf = []apiextensionsv1.JSONSchemaProps{
			{Type: "integer"},
			{Type: "string"},
		}
	} else {
		s.AnyOf = nil
	}

	for name, prop := range s.Properties {
		propCopy := prop
		stripToShapeOnly(&propCopy)
		s.Properties[name] = propCopy
	}
	if s.Items != nil && s.Items.Schema != nil {
		stripToShapeOnly(s.Items.Schema)
	}
	if s.AdditionalProperties != nil && s.AdditionalProperties.Schema != nil {
		stripToShapeOnly(s.AdditionalProperties.Schema)
	}
}

type appliedFields map[string]map[string]string // path -> constraintKey -> source location

func applyBindings(root *apiextensionsv1.JSONSchemaProps, bindings []RuleBinding) error {
	seen := make(appliedFields)

	for _, b := range bindings {
		loc := fmt.Sprintf("%s:%d", b.SourceFile, b.SourceLine)
		var segments []string
		if b.Path != "" {
			segments = strings.Split(b.Path, ".")
		}

		err := updateSchemaAtPath(root, segments, b.Path, func(target *apiextensionsv1.JSONSchemaProps) error {
			if b.Schema != nil {
				if err := attachSchemaSpec(target, b.Path, loc, b.Schema, seen); err != nil {
					return err
				}
			}
			if b.CEL != nil {
				target.XValidations = append(target.XValidations, *b.CEL)
			}
			return nil
		})
		if err != nil {
			return fmt.Errorf("%s: %w", loc, err)
		}
	}
	return nil
}

// updateSchemaAtPath walks openAPIV3Schema along dot-separated JSON segments,
// mutates the target node via fn, and writes mutated map values back.
// Segments ending in "[]" traverse into array items; "*" traverses additionalProperties.
func updateSchemaAtPath(
	node *apiextensionsv1.JSONSchemaProps,
	segments []string,
	fullPath string,
	fn func(*apiextensionsv1.JSONSchemaProps) error,
) error {
	if len(segments) == 0 {
		return fn(node)
	}

	rawSeg := segments[0]
	rest := segments[1:]

	if rawSeg == "*" {
		if node.AdditionalProperties == nil || node.AdditionalProperties.Schema == nil {
			return fmt.Errorf("unknown schema path %q: node has no additionalProperties schema", fullPath)
		}
		return updateSchemaAtPath(node.AdditionalProperties.Schema, rest, fullPath, fn)
	}

	stepItems := false
	seg := rawSeg
	if strings.HasSuffix(seg, "[]") {
		stepItems = true
		seg = strings.TrimSuffix(seg, "[]")
	}

	if seg == "" {
		if node.Items == nil || node.Items.Schema == nil {
			return fmt.Errorf("unknown schema path %q: node is not an array", fullPath)
		}
		return updateSchemaAtPath(node.Items.Schema, rest, fullPath, fn)
	}

	if node.Properties == nil {
		return fmt.Errorf("unknown schema path %q: segment %q has no parent properties", fullPath, seg)
	}
	prop, ok := node.Properties[seg]
	if !ok {
		return fmt.Errorf("unknown schema path %q: property %q not found", fullPath, seg)
	}

	var err error
	if stepItems {
		if prop.Items == nil || prop.Items.Schema == nil {
			return fmt.Errorf("unknown schema path %q: property %q is not an array", fullPath, seg)
		}
		err = updateSchemaAtPath(prop.Items.Schema, rest, fullPath, fn)
	} else {
		err = updateSchemaAtPath(&prop, rest, fullPath, fn)
	}
	if err != nil {
		return err
	}

	node.Properties[seg] = prop
	return nil
}

func claimConstraint(seen appliedFields, path, key, loc string) error {
	if seen[path] == nil {
		seen[path] = make(map[string]string)
	}
	if prev, exists := seen[path][key]; exists {
		return fmt.Errorf("conflicting %s declaration on path %q (already set at %s)", key, path, prev)
	}
	seen[path][key] = loc
	return nil
}

func setPtr[T any](seen appliedFields, path, key, loc string, src *T, dst **T) error {
	if src == nil {
		return nil
	}
	if err := claimConstraint(seen, path, key, loc); err != nil {
		return err
	}
	*dst = src
	return nil
}

func setSlice[T any](seen appliedFields, path, key, loc string, src []T, dst *[]T) error {
	if len(src) == 0 {
		return nil
	}
	if err := claimConstraint(seen, path, key, loc); err != nil {
		return err
	}
	*dst = src
	return nil
}

func setTrue(seen appliedFields, path, key, loc string, src bool, dst *bool) error {
	if !src {
		return nil
	}
	if err := claimConstraint(seen, path, key, loc); err != nil {
		return err
	}
	*dst = true
	return nil
}

func attachSchemaSpec(
	target *apiextensionsv1.JSONSchemaProps,
	path string,
	loc string,
	spec *StorageSchemaSpec,
	seen appliedFields,
) error {
	checks := []error{
		setSlice(seen, path, "anyOf", loc, spec.AnyOf, &target.AnyOf),
		setSlice(seen, path, "oneOf", loc, spec.OneOf, &target.OneOf),
		setSlice(seen, path, "allOf", loc, spec.AllOf, &target.AllOf),
		setPtr(seen, path, "not", loc, spec.Not, &target.Not),
		setPtr(seen, path, "minimum", loc, spec.Minimum, &target.Minimum),
		setPtr(seen, path, "maximum", loc, spec.Maximum, &target.Maximum),
		setTrue(seen, path, "exclusiveMinimum", loc, spec.ExclusiveMinimum, &target.ExclusiveMinimum),
		setTrue(seen, path, "exclusiveMaximum", loc, spec.ExclusiveMaximum, &target.ExclusiveMaximum),
		setPtr(seen, path, "minLength", loc, spec.MinLength, &target.MinLength),
		setPtr(seen, path, "maxLength", loc, spec.MaxLength, &target.MaxLength),
		setPtr(seen, path, "minItems", loc, spec.MinItems, &target.MinItems),
		setPtr(seen, path, "maxItems", loc, spec.MaxItems, &target.MaxItems),
		setPtr(seen, path, "minProperties", loc, spec.MinProperties, &target.MinProperties),
		setPtr(seen, path, "maxProperties", loc, spec.MaxProperties, &target.MaxProperties),
	}
	for _, err := range checks {
		if err != nil {
			return err
		}
	}

	if spec.Pattern != "" {
		if err := claimConstraint(seen, path, "pattern", loc); err != nil {
			return err
		}
		target.Pattern = spec.Pattern
	}
	if len(spec.Enum) > 0 {
		if err := claimConstraint(seen, path, "enum", loc); err != nil {
			return err
		}
		enums := make([]apiextensionsv1.JSON, len(spec.Enum))
		for i, raw := range spec.Enum {
			enums[i] = apiextensionsv1.JSON{Raw: append(json.RawMessage(nil), raw...)}
		}
		target.Enum = enums
	}
	if spec.Nullable != nil {
		if err := claimConstraint(seen, path, "nullable", loc); err != nil {
			return err
		}
		target.Nullable = *spec.Nullable
	}
	if len(spec.Required) > 0 {
		existing := make(map[string]bool, len(target.Required))
		for _, r := range target.Required {
			existing[r] = true
		}
		for _, req := range spec.Required {
			if target.Properties == nil {
				return fmt.Errorf("required field %q on path %q has no properties", req, path)
			}
			if _, ok := target.Properties[req]; !ok {
				return fmt.Errorf("required field %q does not exist on path %q", req, path)
			}
			if !existing[req] {
				target.Required = append(target.Required, req)
				existing[req] = true
			}
		}
		sort.Strings(target.Required)
	}
	return nil
}

// ValidateCompiledCRD converts the generated v1 CRD to Kubernetes internal
// apiextensions types and runs static CRD validation, including structural
// schema checks and nested CEL / messageExpression compilation.
func ValidateCompiledCRD(ctx context.Context, crd *apiextensionsv1.CustomResourceDefinition) error {
	internalCRD := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(crd, internalCRD, nil); err != nil {
		return fmt.Errorf("converting CRD to internal type: %w", err)
	}
	if len(internalCRD.Status.StoredVersions) == 0 {
		for _, ver := range internalCRD.Spec.Versions {
			if ver.Storage {
				internalCRD.Status.StoredVersions = append(internalCRD.Status.StoredVersions, ver.Name)
			}
		}
	}

	if errs := crdvalidation.ValidateCustomResourceDefinition(ctx, internalCRD); len(errs) > 0 {
		return fmt.Errorf("CRD validation failed: %s", errs.ToAggregate().Error())
	}

	for _, ver := range internalCRD.Spec.Versions {
		root := versionSchema(internalCRD, ver)
		if root == nil {
			continue
		}
		if _, err := structuralschema.NewStructural(root); err != nil {
			return fmt.Errorf("version %s structural schema: %w", ver.Name, err)
		}
	}
	return nil
}

func versionSchema(crd *apiextensions.CustomResourceDefinition, ver apiextensions.CustomResourceDefinitionVersion) *apiextensions.JSONSchemaProps {
	if ver.Schema != nil && ver.Schema.OpenAPIV3Schema != nil {
		return ver.Schema.OpenAPIV3Schema
	}
	if crd.Spec.Validation != nil {
		return crd.Spec.Validation.OpenAPIV3Schema
	}
	return nil
}
