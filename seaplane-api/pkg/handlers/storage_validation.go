package handlers

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

func storageValidationErrors(err error) validation.ValidationErrors {
	var statusErr *apierrors.StatusError
	if !apierrors.IsInvalid(err) || !errors.As(err, &statusErr) || statusErr.ErrStatus.Details == nil || len(statusErr.ErrStatus.Details.Causes) == 0 {
		return validation.ValidationErrors{{Reason: "validation failed"}}
	}
	out := make(validation.ValidationErrors, 0, len(statusErr.ErrStatus.Details.Causes))
	for _, c := range statusErr.ErrStatus.Details.Causes {
		out = append(out, &validation.ValidationError{Field: c.Field, Reason: c.Message})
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
