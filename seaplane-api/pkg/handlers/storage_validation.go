package handlers

import (
	"log/slog"
	"net/http"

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

func writeStorageCreateError(
	w http.ResponseWriter,
	err error,
	conflictErr APIError,
	invalidErr APIError,
	fallbackErr APIError,
	logger *slog.Logger,
	logMsg string,
	logArgs ...any,
) {
	switch {
	case seaplanedb.IsAlreadyExists(err):
		writeAPIError(w, conflictErr, logger)
	case seaplanedb.IsInvalid(err):
		writeAPIError(w, invalidErr.WithErrors(storageValidationErrors(err)), logger)
	default:
		logger.Error(logMsg, append([]any{"error", err}, logArgs...)...)
		writeAPIError(w, fallbackErr, logger)
	}
}
