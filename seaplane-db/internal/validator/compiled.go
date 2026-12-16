package validator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdvalidation "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/validation"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	schemacel "k8s.io/apiextensions-apiserver/pkg/apiserver/schema/cel"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/listtype"
	apivalidation "k8s.io/apiextensions-apiserver/pkg/apiserver/validation"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	celconfig "k8s.io/apiserver/pkg/apis/cel"
)

const (
	// MaxObjectSizeBytes caps candidate payloads before JSON decoding and CEL evaluation.
	MaxObjectSizeBytes = 3 * 1024 * 1024
	// DefaultCELCostBudget mirrors Kubernetes's per-call CEL evaluation budget.
	DefaultCELCostBudget = celconfig.RuntimeCELCostBudget
)

// ErrBudgetExhausted indicates CEL validation ran out of its cost budget.
var ErrBudgetExhausted = errors.New("CEL evaluation budget exhausted")

// FieldViolation identifies one invalid field without exposing rejected values.
type FieldViolation struct {
	Field   string
	Message string
}

// ValidationError represents invalid object content (client/writer input error).
type ValidationError struct {
	GVK       string
	Fields    []FieldViolation
	rawErrors []string
}

func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Fields))
	for _, f := range e.Fields {
		if f.Field != "" {
			parts = append(parts, fmt.Sprintf("%s: %s", f.Field, f.Message))
		} else {
			parts = append(parts, f.Message)
		}
	}
	return fmt.Sprintf("storage validation failed for %s: %s", e.GVK, strings.Join(parts, "; "))
}

// CompiledValidator holds the compiled OpenAPI v3 and CEL validators for one CRD GVK.
type CompiledValidator struct {
	GVK             schema.GroupVersionKind
	gvkStr          string
	structural      *structuralschema.Structural
	schemaValidator apivalidation.SchemaValidator
	celValidator    *schemacel.Validator
	costBudget      int64
}

// CompileCRD parses a CRD YAML or JSON document, runs Kubernetes static CRD
// validation, and compiles one immutable validator per served version.
func CompileCRD(ctx context.Context, raw []byte) (map[schema.GroupVersionKind]*CompiledValidator, error) {
	jsonBytes, err := utilyaml.ToJSON(raw)
	if err != nil {
		return nil, fmt.Errorf("convert CRD to JSON: %w", err)
	}

	var crdV1 apiextensionsv1.CustomResourceDefinition
	if err := json.Unmarshal(jsonBytes, &crdV1); err != nil {
		return nil, fmt.Errorf("unmarshal CRD: %w", err)
	}
	if crdV1.APIVersion != "apiextensions.k8s.io/v1" || crdV1.Kind != "CustomResourceDefinition" {
		return nil, fmt.Errorf("unexpected CRD document GVK %s/%s", crdV1.APIVersion, crdV1.Kind)
	}

	internal := &apiextensions.CustomResourceDefinition{}
	if err := apiextensionsv1.Convert_v1_CustomResourceDefinition_To_apiextensions_CustomResourceDefinition(&crdV1, internal, nil); err != nil {
		return nil, fmt.Errorf("convert CRD to internal version: %w", err)
	}
	if len(internal.Status.StoredVersions) == 0 {
		for _, v := range internal.Spec.Versions {
			if v.Storage {
				internal.Status.StoredVersions = append(internal.Status.StoredVersions, v.Name)
			}
		}
	}
	if errs := crdvalidation.ValidateCustomResourceDefinition(ctx, internal); len(errs) > 0 {
		return nil, fmt.Errorf("invalid CRD %s: %s", internal.Name, errs.ToAggregate().Error())
	}

	out := make(map[schema.GroupVersionKind]*CompiledValidator, len(internal.Spec.Versions))
	for _, ver := range internal.Spec.Versions {
		if !ver.Served {
			continue
		}
		var root *apiextensions.JSONSchemaProps
		if ver.Schema != nil && ver.Schema.OpenAPIV3Schema != nil {
			root = ver.Schema.OpenAPIV3Schema
		} else if internal.Spec.Validation != nil {
			root = internal.Spec.Validation.OpenAPIV3Schema
		}
		if root == nil {
			return nil, fmt.Errorf("CRD %s version %s has no OpenAPI v3 schema", internal.Name, ver.Name)
		}

		structural, err := structuralschema.NewStructural(root)
		if err != nil {
			return nil, fmt.Errorf("build structural schema for %s/%s: %w", internal.Name, ver.Name, err)
		}
		schemaVal, _, err := apivalidation.NewSchemaValidator(root)
		if err != nil {
			return nil, fmt.Errorf("compile OpenAPI validator for %s/%s: %w", internal.Name, ver.Name, err)
		}
		celVal := schemacel.NewValidator(structural, true, celconfig.PerCallLimit)

		gvk := schema.GroupVersionKind{
			Group:   internal.Spec.Group,
			Version: ver.Name,
			Kind:    internal.Spec.Names.Kind,
		}
		out[gvk] = &CompiledValidator{
			GVK:             gvk,
			gvkStr:          formatGVK(gvk),
			structural:      structural,
			schemaValidator: schemaVal,
			celValidator:    celVal,
			costBudget:      DefaultCELCostBudget,
		}
	}
	return out, nil
}

// Validate checks candidateJSON (and optional oldJSON for updates) without
// defaulting, pruning, or rounding integers. It fails closed on context
// cancellation or exhausted CEL budget and strips rejected values from errors.
func (v *CompiledValidator) Validate(ctx context.Context, candidateJSON, oldJSON []byte) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("storage validation infrastructure error for %s: %w", v.gvkStr, err)
	}

	if len(candidateJSON) > MaxObjectSizeBytes {
		return &ValidationError{
			GVK: v.gvkStr,
			Fields: []FieldViolation{{
				Field:   "",
				Message: fmt.Sprintf("object size exceeds %d bytes limit", MaxObjectSizeBytes),
			}},
		}
	}

	cur, err := decodeExactUnstructured(candidateJSON)
	if err != nil {
		return &ValidationError{
			GVK:    v.gvkStr,
			Fields: []FieldViolation{{Field: "", Message: "invalid JSON object"}},
		}
	}

	var prev map[string]any
	if len(oldJSON) > 0 {
		prev, err = decodeExactUnstructured(oldJSON)
		if err != nil {
			return fmt.Errorf("storage validation infrastructure error for %s: decode stored JSON: %w", v.gvkStr, err)
		}
	}

	var violations []FieldViolation
	var rawErrors []string
	if res := v.schemaValidator.Validate(cur); !res.IsValid() {
		for _, e := range res.Errors {
			violations = append(violations, sanitizeOpenAPIError(e))
			rawErrors = append(rawErrors, e.Error())
		}
	}

	if listErrs := listtype.ValidateListSetsAndMaps(field.NewPath(""), v.structural, cur); len(listErrs) > 0 {
		for _, fe := range listErrs {
			violations = append(violations, sanitizeListError(fe))
			rawErrors = append(rawErrors, fe.Error())
		}
	}

	if v.celValidator != nil {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("storage validation infrastructure error for %s: %w", v.gvkStr, err)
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
			return fmt.Errorf("storage validation infrastructure error for %s: %w", v.gvkStr, err)
		}
		if remaining < 0 {
			violations = append(violations, FieldViolation{Field: "", Message: ErrBudgetExhausted.Error()})
			rawErrors = append(rawErrors, ErrBudgetExhausted.Error())
		}
		for _, fe := range celErrs {
			violations = append(violations, sanitizeFieldError(fe))
			rawErrors = append(rawErrors, fe.Error())
		}
	}

	if len(violations) > 0 {
		return &ValidationError{
			GVK:       v.gvkStr,
			Fields:    violations,
			rawErrors: rawErrors,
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
