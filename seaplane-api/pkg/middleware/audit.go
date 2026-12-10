package middleware

import (
	"log/slog"
	"net/http"
	"regexp"

	"github.com/felixge/httpsnoop"
	"github.com/gorilla/mux"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/audit"
)

const (
	HeaderGatewayRequestID         = "X-Seaplane-Gateway-Request-Id"
	HeaderGatewayExtendedRequestID = "X-Seaplane-Gateway-Extended-Request-Id"
)

var (
	gatewayIDPattern     = regexp.MustCompile(`^[A-Za-z0-9_+=/-]{1,128}$`)
	callerARNPattern     = regexp.MustCompile(`^arn:aws:(iam|sts)::[0-9]{12}:[A-Za-z0-9+=,.@_/-]{1,512}$`)
	auditResourcePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
)

// AuditRequests logs one completion on the API port, including requests rejected before routing.
// The IDs and caller ARN are observations from the gateway integration. They never authorize a request.
func AuditRequests(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, request := audit.Begin(r.Context())
		requestID := auditHeader(r.Header, HeaderGatewayRequestID, gatewayIDPattern)
		extendedID := auditHeader(r.Header, HeaderGatewayExtendedRequestID, gatewayIDPattern)
		callerARN := auditHeader(r.Header, HeaderCallerARN, callerARNPattern)
		status := 0
		defer func() {
			logger.InfoContext(ctx, "API request completed",
				"event", "api_request_completed",
				"gateway_request_id", requestID,
				"gateway_extended_request_id", extendedID,
				"caller_arn", callerARN,
				"method", r.Method,
				"operation", request.Operation,
				"requested_resource", auditResource(request.RequestedResource),
				"resource_id", auditResource(request.ResourceID),
				"authorization_decision", request.Decision,
				"status", status,
			)
		}()
		status = httpsnoop.CaptureMetrics(next, w, r.WithContext(ctx)).Code
	})
}

// AuditRoute assigns the registered template before downstream middleware can reject the request.
func AuditRoute(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		request := audit.FromContext(r.Context())
		if route := mux.CurrentRoute(r); request != nil && route != nil {
			request.Operation, _ = route.GetPathTemplate()
			vars := mux.Vars(r)
			audit.RecordRequestedResource(r.Context(), vars["id"])
			audit.RecordRequestedResource(r.Context(), vars["accountID"])
		}
		next.ServeHTTP(w, r)
	})
}

func auditHeader(header http.Header, name string, pattern *regexp.Regexp) string {
	values := header.Values(name)
	if len(values) == 1 && pattern.MatchString(values[0]) {
		return values[0]
	}
	return ""
}

func auditResource(id string) string {
	if auditResourcePattern.MatchString(id) {
		return id
	}
	return ""
}
