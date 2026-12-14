package openapi

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	crdmarkers "sigs.k8s.io/controller-tools/pkg/crd/markers"
	"sigs.k8s.io/controller-tools/pkg/markers"
)

// additionalProperties documents whether an HTTP object accepts undeclared keys.
// Kubernetes normally prunes these keys, so controller-tools has no equivalent
// marker for closed HTTP request objects.
type additionalProperties bool

func (m additionalProperties) ApplyToSchema(_ *crdmarkers.SchemaContext, schema *apiextensionsv1.JSONSchemaProps) error {
	schema.AdditionalProperties = &apiextensionsv1.JSONSchemaPropsOrBool{Allows: bool(m)}
	return nil
}

type markerRegistrar interface {
	Register(*markers.Definition) error
}

func registerOpenAPIMarkers(reg markerRegistrar) error {
	for _, target := range []markers.TargetType{markers.DescribesType, markers.DescribesField} {
		if err := registerOpenAPIMarker(reg, "seaplane:openapi:additional-properties", target, additionalProperties(false)); err != nil {
			return err
		}
	}
	return nil
}

func registerOpenAPIMarker(reg markerRegistrar, name string, target markers.TargetType, output any) error {
	definition, err := markers.MakeDefinition(name, target, output)
	if err != nil {
		return err
	}
	return reg.Register(definition)
}
