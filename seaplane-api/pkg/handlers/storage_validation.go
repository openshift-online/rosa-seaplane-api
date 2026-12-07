package handlers

import (
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
)

func storageValidationErrors(err error) validation.ValidationErrors {
	causes := seaplanedb.InvalidCauses(err)
	out := make(validation.ValidationErrors, 0, len(causes))
	for _, c := range causes {
		out = append(out, &validation.ValidationError{
			Field:  c.Field,
			Reason: c.Message,
		})
	}
	return out
}
