package seaplanedb

import (
	"errors"
	"fmt"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/internal/validator"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func mapValidationError(err error, gvk schema.GroupVersionKind, name string) error {
	var valErr *validator.ValidationError
	if errors.As(err, &valErr) {
		fieldErrs := make(field.ErrorList, 0, len(valErr.Fields))
		for _, f := range valErr.Fields {
			// Pass empty badValue so rejected input values are never echoed.
			fieldErrs = append(fieldErrs, field.Invalid(field.NewPath(f.Field), "", f.Message))
		}
		return apierrors.NewInvalid(gvk.GroupKind(), name, fieldErrs)
	}
	return apierrors.NewInternalError(fmt.Errorf("storage validation error: %w", err))
}
