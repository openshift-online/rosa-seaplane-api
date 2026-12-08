package handlers

import (
	"net/http"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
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
	if len(errs) != 1 {
		t.Fatalf("expected 1 validation error, got %d", len(errs))
	}
	if errs[0].Field != "spec.nodePool.platform.aws.rootVolume.size" {
		t.Fatalf("unexpected field: %q", errs[0].Field)
	}

	clusterAPI := ErrClusterValidation.WithErrors(errs)
	if clusterAPI.HTTPStatus != http.StatusUnprocessableEntity {
		t.Fatalf("Cluster validation HTTP status = %d, want 422", clusterAPI.HTTPStatus)
	}
	npAPI := ErrNodePoolValidation.WithErrors(errs)
	if npAPI.HTTPStatus != http.StatusUnprocessableEntity {
		t.Fatalf("NodePool validation HTTP status = %d, want 422", npAPI.HTTPStatus)
	}

	oidcAPI := ErrOidcConfigCreateInvalidFields.WithErrors(errs)
	if oidcAPI.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("OidcConfig validation HTTP status = %d, want 400", oidcAPI.HTTPStatus)
	}
	dnsAPI := ErrDNSReservationCreateInvalidBody.WithErrors(errs)
	if dnsAPI.HTTPStatus != http.StatusBadRequest {
		t.Fatalf("DNSReservation validation HTTP status = %d, want 400", dnsAPI.HTTPStatus)
	}
}
