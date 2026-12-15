package validator

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	apivalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation/field"
	apiservercel "k8s.io/apiserver/pkg/apis/cel"
)

// MaxObjectSizeBytes caps the JSON payload validated and saved per object (3 MiB).
const MaxObjectSizeBytes = 3 * 1024 * 1024

// CompiledValidator holds a precompiled OpenAPI v3 and CEL validator for one
// immutable CRD revision. Safe for concurrent use after Compile returns.
type CompiledValidator struct {
	GVK             string
	Revision        int64
	schemaValidator apivalidation.SchemaValidator
	structural      *structuralschema.Structural
	celValidator    *schemacel.Validator
	costBudget      int64
}

// Compile parses and validates crdJSON and builds its OpenAPI + CEL validators.
// It fails closed on malformed JSON, invalid CRD structure, or invalid CEL.
func Compile(ctx context.Context, gvk string, revision int64, crdJSON []byte) (*CompiledValidator, error) {
	var v1CRD apiextensionsv1.CustomResourceDefinition
	if err := json.Unmarshal(crdJSON, &v1CRD); err != nil {
		return nil, fmt.Errorf("unmarshal CRD JSON: %w", err)
	}

	internalCRD := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&v1CRD, internalCRD, nil); err != nil {
		return nil, fmt.Errorf("convert CRD to internal type: %w", err)
	}
	if len(internalCRD.Status.StoredVersions) == 0 {
		for _, ver := range internalCRD.Spec.Versions {
			if ver.Storage {
				internalCRD.Status.StoredVersions = append(internalCRD.Status.StoredVersions, ver.Name)
			}
		}
	}

	if errs := crdvalidation.ValidateCustomResourceDefinition(ctx, internalCRD); len(errs) > 0 {
		return nil, fmt.Errorf("invalid CRD: %s", errs.ToAggregate().Error())
	}

	wantGroup, wantVersion, wantKind, err := splitGVKString(gvk)
	if err != nil {
		return nil, err
	}
	if internalCRD.Spec.Group != wantGroup || internalCRD.Spec.Names.Kind != wantKind {
		return nil, fmt.Errorf("CRD identity %s/%s does not match requested GVK %s",
			internalCRD.Spec.Group, internalCRD.Spec.Names.Kind, gvk)
	}

	rootSchema := selectVersionSchema(internalCRD, wantVersion)
	if rootSchema == nil {
		return nil, fmt.Errorf("CRD %s has no openAPIV3Schema for version %s", gvk, wantVersion)
	}

	schemaVal, _, err := apivalidation.NewSchemaValidator(rootSchema)
	if err != nil {
		return nil, fmt.Errorf("build OpenAPI schema validator: %w", err)
	}

	s, err := structuralschema.NewStructural(rootSchema)
	if err != nil {
		return nil, fmt.Errorf("build structural schema: %w", err)
	}

	celVal := schemacel.NewValidator(s, true, apiservercel.PerCallLimit)
	return &CompiledValidator{
		GVK:             gvk,
		Revision:        revision,
		schemaValidator: schemaVal,
		structural:      s,
		celValidator:    celVal,
		costBudget:      apiservercel.RuntimeCELCostBudget,
	}, nil
}

// Validate checks candidateJSON (and optional oldJSON for updates) without
// defaulting, pruning, or rounding integers. It fails closed on context
// cancellation or exhausted CEL budget and strips rejected values from errors.
func (v *CompiledValidator) Validate(ctx context.Context, candidateJSON, oldJSON []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("storage validation infrastructure error for %s (revision %d): %w", v.GVK, v.Revision, err)
	}

	if len(candidateJSON) > MaxObjectSizeBytes {
		return &ValidationError{
			GVK:      v.GVK,
			Revision: v.Revision,
			Fields: []FieldViolation{{
				Field:   "",
				Message: fmt.Sprintf("object size exceeds %d bytes limit", MaxObjectSizeBytes),
			}},
		}
	}

	cur, err := decodeExactUnstructured(candidateJSON)
	if err != nil {
		return &ValidationError{
			GVK:      v.GVK,
			Revision: v.Revision,
			Fields:   []FieldViolation{{Field: "", Message: "invalid JSON object"}},
		}
	}

	var prev map[string]any
	if len(oldJSON) > 0 {
		prev, err = decodeExactUnstructured(oldJSON)
		if err != nil {
			return fmt.Errorf("storage validation infrastructure error for %s (revision %d): decode stored JSON: %w", v.GVK, v.Revision, err)
		}
	}

	var violations []FieldViolation
	if res := v.schemaValidator.Validate(cur); !res.IsValid() {
		for _, e := range res.Errors {
			violations = append(violations, sanitizeOpenAPIError(e))
		}
	}

	if listErrs := listtype.ValidateListSetsAndMaps(field.NewPath(""), v.structural, cur); len(listErrs) > 0 {
		for _, fe := range listErrs {
			violations = append(violations, sanitizeListError(fe))
		}
	}

	if v.celValidator != nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("storage validation infrastructure error for %s (revision %d): %w", v.GVK, v.Revision, err)
		}
		var oldObj any
		if prev != nil {
			oldObj = prev
		}
		celErrs, remaining := v.celValidator.Validate(
			ctx,
			field.NewPath(""),
			v.structural,
			cur,
			oldObj,
			v.costBudget,
		)
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("storage validation infrastructure error for %s (revision %d): %w", v.GVK, v.Revision, err)
		}
		if remaining < 0 {
			return fmt.Errorf("storage validation infrastructure error for %s (revision %d): %w", v.GVK, v.Revision, ErrBudgetExhausted)
		}
		for _, fe := range celErrs {
			violations = append(violations, sanitizeFieldError(fe))
		}
	}

	if len(violations) > 0 {
		return &ValidationError{
			GVK:      v.GVK,
			Revision: v.Revision,
			Fields:   violations,
		}
	}
	return nil
}

// decodeExactUnstructured decodes JSON via Kubernetes's unstructured decoder,
// preserving exact int64 numbers without float rounding or defaulting.
func decodeExactUnstructured(raw []byte) (map[string]any, error) {
	var u unstructured.Unstructured
	if err := u.UnmarshalJSON(raw); err != nil {
		return nil, err
	}
	return u.Object, nil
}

func splitGVKString(gvk string) (group, version, kind string, err error) {
	parts := strings.SplitN(gvk, "/", 3)
	if len(parts) != 3 || parts[1] == "" || parts[2] == "" {
		return "", "", "", fmt.Errorf("invalid GVK %q: expected group/version/kind", gvk)
	}
	return parts[0], parts[1], parts[2], nil
}

func selectVersionSchema(crd *apiextensions.CustomResourceDefinition, wantVersion string) *apiextensions.JSONSchemaProps {
	for _, ver := range crd.Spec.Versions {
		if ver.Name != wantVersion {
			continue
		}
		if ver.Schema != nil && ver.Schema.OpenAPIV3Schema != nil {
			return ver.Schema.OpenAPIV3Schema
		}
		if crd.Spec.Validation != nil {
			return crd.Spec.Validation.OpenAPIV3Schema
		}
	}
	return nil
}

var (
	inBodyPathRe  = regexp.MustCompile(`^([a-zA-Z0-9_.\[\]-]+)\s+in body\s+(.*)$`)
	shouldMatchRe = regexp.MustCompile(`should match .*`)
	formatValueRe = regexp.MustCompile(`:\s*(?:"[^"]*"|'[^']*').*$`)
	quotedValueRe = regexp.MustCompile(`"[^"]*"|'[^']*'`)
)

// sanitizeOpenAPIError extracts the field path and reason without echoing the
// rejected input value or secret-derived content.
func sanitizeOpenAPIError(err error) FieldViolation {
	msg := err.Error()
	if m := inBodyPathRe.FindStringSubmatch(msg); len(m) == 3 {
		reason := m[2]
		if idx := strings.Index(reason, ", got "); idx >= 0 {
			reason = reason[:idx]
		}
		if idx := strings.Index(reason, ": "); idx >= 0 && strings.Contains(reason[:idx], "should be one of") {
			reason = "value is not an allowed enum value"
		}
		reason = shouldMatchRe.ReplaceAllString(reason, "does not match required format")
		reason = formatValueRe.ReplaceAllString(reason, "")
		reason = quotedValueRe.ReplaceAllString(reason, "<redacted>")
		return FieldViolation{Field: m[1], Message: strings.TrimSpace(reason)}
	}
	return FieldViolation{Field: "", Message: "schema validation failed"}
}

func sanitizeListError(fe *field.Error) FieldViolation {
	fPath := strings.TrimPrefix(strings.TrimPrefix(fe.Field, "[]."), ".")
	return FieldViolation{Field: fPath, Message: "duplicate list map/set entry"}
}

// sanitizeFieldError reports only the invalid field path and a static message
// so dynamic CEL messageExpression outputs can never leak rejected or secret values.
func sanitizeFieldError(fe *field.Error) FieldViolation {
	fPath := strings.TrimPrefix(strings.TrimPrefix(fe.Field, "[]."), ".")
	return FieldViolation{Field: fPath, Message: "failed validation rule"}
}
