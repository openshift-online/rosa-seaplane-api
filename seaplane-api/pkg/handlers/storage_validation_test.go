package handlers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestStorageValidationErrorMapping(t *testing.T) {
	invErr := apierrors.NewInvalid(
		schema.GroupKind{Group: "seaplane.io", Kind: "NodePool"},
		"demo.workers",
		field.ErrorList{
			field.Invalid(field.NewPath("spec.nodePool.platform.aws.rootVolume.size"), "", "must be 0 or >= 8"),
		},
	)

	errs := storageValidationErrors(invErr)
	if len(errs) != 1 || errs[0].Field != "spec.nodePool.platform.aws.rootVolume.size" {
		t.Fatalf("unexpected validation errors: %+v", errs)
	}
	fallback := storageValidationErrors(errors.New("plain error"))
	if len(fallback) != 1 || fallback[0].Reason != "validation failed" {
		t.Fatalf("unexpected fallback errors: %+v", fallback)
	}

	if got := ErrClusterValidation.WithErrors(errs).HTTPStatus; got != http.StatusUnprocessableEntity {
		t.Fatalf("Cluster validation HTTP status = %d, want 422", got)
	}
	if got := ErrNodePoolValidation.WithErrors(errs).HTTPStatus; got != http.StatusUnprocessableEntity {
		t.Fatalf("NodePool validation HTTP status = %d, want 422", got)
	}
	if got := ErrOidcConfigCreateInvalidFields.WithErrors(errs).HTTPStatus; got != http.StatusBadRequest {
		t.Fatalf("OidcConfig validation HTTP status = %d, want 400", got)
	}
	if got := ErrDNSReservationCreateInvalidBody.WithErrors(errs).HTTPStatus; got != http.StatusBadRequest {
		t.Fatalf("DNSReservation validation HTTP status = %d, want 400", got)
	}
}

func TestWriteStorageCreateError(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	gr := schema.GroupResource{Group: "seaplane.io", Resource: "clusters"}
	gk := schema.GroupKind{Group: "seaplane.io", Kind: "Cluster"}

	cases := []struct {
		name     string
		err      error
		wantCode int
	}{
		{"conflict", apierrors.NewAlreadyExists(gr, "demo"), http.StatusConflict},
		{"invalid", apierrors.NewInvalid(gk, "demo", field.ErrorList{field.Invalid(field.NewPath("spec"), "", "bad")}), http.StatusUnprocessableEntity},
		{"fallback", errors.New("boom"), http.StatusInternalServerError},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			writeStorageCreateError(rec, tc.err,
				ErrClusterCreateNameConflict, ErrClusterValidation, ErrClusterCreateFailed,
				logger, "create failed", "cluster", "demo")
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantCode)
			}
		})
	}
}

func TestHandleClusterUpdateError(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	fc := fake.NewClientBuilder().WithScheme(scheme).Build()
	h := &ClusterHandler{db: seaplanedb.NewClientFrom(fc, logger), logger: logger}

	gr := schema.GroupResource{Group: "seaplane.io", Resource: "clusters"}
	gk := schema.GroupKind{Group: "seaplane.io", Kind: "Cluster"}
	ctx := context.WithValue(context.Background(), middleware.ContextKeyAccountID, "123456789012")

	// Conflict returns the original error for retry without writing an HTTP response.
	conflictErr := apierrors.NewConflict(gr, "demo", errors.New("stale"))
	rec := httptest.NewRecorder()
	if err := h.handleClusterUpdateError(ctx, rec, conflictErr, "123456789012", "demo", true, "https://sqs.us-east-1.amazonaws.com/123456789012/q"); !errors.Is(err, conflictErr) {
		t.Fatalf("expected conflict error returned, got %v", err)
	}

	cases := []struct {
		name     string
		err      error
		wantCode int
	}{
		{"not_found", apierrors.NewNotFound(gr, "demo"), http.StatusNotFound},
		{"invalid", apierrors.NewInvalid(gk, "demo", field.ErrorList{field.Invalid(field.NewPath("spec"), "", "bad")}), http.StatusUnprocessableEntity},
		{"internal", errors.New("db down"), http.StatusInternalServerError},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			err := h.handleClusterUpdateError(ctx, rec, tc.err, "123456789012", "demo", false, "")
			if !errors.Is(err, errResponded) {
				t.Fatalf("expected errResponded, got %v", err)
			}
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantCode)
			}
		})
	}
}
