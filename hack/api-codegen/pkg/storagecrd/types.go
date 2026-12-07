package storagecrd

import (
	"encoding/json"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
)

// StorageSchemaSpec defines OpenAPI v3 constraints parsed from a
// +seaplane:storage:schema={...} marker.
type StorageSchemaSpec struct {
	Path             string                            `json:"path,omitempty"`
	AnyOf            []apiextensionsv1.JSONSchemaProps `json:"anyOf,omitempty"`
	OneOf            []apiextensionsv1.JSONSchemaProps `json:"oneOf,omitempty"`
	AllOf            []apiextensionsv1.JSONSchemaProps `json:"allOf,omitempty"`
	Not              *apiextensionsv1.JSONSchemaProps  `json:"not,omitempty"`
	Minimum          *float64                          `json:"minimum,omitempty"`
	Maximum          *float64                          `json:"maximum,omitempty"`
	ExclusiveMinimum bool                              `json:"exclusiveMinimum,omitempty"`
	ExclusiveMaximum bool                              `json:"exclusiveMaximum,omitempty"`
	MinLength        *int64                            `json:"minLength,omitempty"`
	MaxLength        *int64                            `json:"maxLength,omitempty"`
	Pattern          string                            `json:"pattern,omitempty"`
	Enum             []json.RawMessage                 `json:"enum,omitempty"`
	MinItems         *int64                            `json:"minItems,omitempty"`
	MaxItems         *int64                            `json:"maxItems,omitempty"`
	MinProperties    *int64                            `json:"minProperties,omitempty"`
	MaxProperties    *int64                            `json:"maxProperties,omitempty"`
	Nullable         *bool                             `json:"nullable,omitempty"`
	Required         []string                          `json:"required,omitempty"`
}

// StorageCELSpec defines a CEL validation rule parsed from a
// +seaplane:storage:cel={...} marker.
type StorageCELSpec struct {
	Path              string `json:"path,omitempty"`
	Rule              string `json:"rule"`
	Message           string `json:"message,omitempty"`
	MessageExpression string `json:"messageExpression,omitempty"`
	FieldPath         string `json:"fieldPath,omitempty"`
	OptionalOldSelf   *bool  `json:"optionalOldSelf,omitempty"`
}

// RuleBinding binds one parsed storage marker to a resolved JSON path on a
// specific root CRD Kind.
type RuleBinding struct {
	OwnerKind  string
	Path       string
	SourceFile string
	SourceLine int
	Schema     *StorageSchemaSpec
	CEL        *apiextensionsv1.ValidationRule
}

// Options configures storage CRD generation.
type Options struct {
	// APIDir is the Go package directory containing the internal API types (e.g. api/v1alpha1).
	APIDir string
	// Kinds optionally limits generation to specific root Kind names (e.g. ["NodePool"]).
	// When empty, all root CRDs in APIDir are generated.
	Kinds []string
}
