package handlers

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"sort"

	"github.com/gorilla/mux"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
)

var (
	errImageMirrorBody     = APIError{Code: "IMAGE-MIRROR-BODY-001", HTTPStatus: http.StatusBadRequest, Message: "Invalid image mirror request body"}
	errImageMirrorInvalid  = APIError{Code: "IMAGE-MIRROR-VALIDATION-001", HTTPStatus: http.StatusUnprocessableEntity, Message: "Invalid image mirror"}
	errImageMirrorExists   = APIError{Code: "IMAGE-MIRROR-VALIDATION-002", HTTPStatus: http.StatusConflict, Message: "An image mirror with this id or source already exists for the cluster"}
	errImageMirrorNotReady = APIError{Code: "IMAGE-MIRROR-VALIDATION-003", HTTPStatus: http.StatusConflict, Message: "Image mirrors can only be configured on a Ready cluster"}
	errImageMirrorNotFound = APIError{Code: "IMAGE-MIRROR-NOTFOUND-001", HTTPStatus: http.StatusNotFound, Message: "Image mirror not found"}
	errImageMirrorFailed   = APIError{Code: "IMAGE-MIRROR-FAILED-001", HTTPStatus: http.StatusInternalServerError, Message: "Image mirror operation failed"}
)

// imageMirrorIDRE enforces the DDR id naming convention (lowercase alphanumeric
// and hyphens, max 63 characters).
var imageMirrorIDRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

type imageMirrorPayload struct {
	ID      string   `json:"id,omitempty"`
	Type    string   `json:"type,omitempty"`
	Source  string   `json:"source,omitempty"`
	Mirrors []string `json:"mirrors,omitempty"`
}

type imageMirrorView struct {
	ID                  string       `json:"id"`
	Type                string       `json:"type"`
	Source              string       `json:"source"`
	Mirrors             []string     `json:"mirrors"`
	CreationTimestamp   *metav1.Time `json:"creationTimestamp,omitempty"`
	LastUpdateTimestamp *metav1.Time `json:"lastUpdateTimestamp,omitempty"`
}

type imageMirrorListView struct {
	Kind  string            `json:"kind"`
	Total int               `json:"total"`
	Items []imageMirrorView `json:"items"`
}

func imageMirrorTypeOrDigest(value string) string {
	if value == "" {
		return seaplanev1alpha1.ImageMirrorTypeDigest
	}
	return value
}

func imageMirrorViewFrom(m seaplanev1alpha1.ImageMirror) imageMirrorView {
	mirrors := append([]string(nil), m.Mirrors...)
	return imageMirrorView{
		ID:                  m.ID,
		Type:                imageMirrorTypeOrDigest(m.Type),
		Source:              m.Source,
		Mirrors:             mirrors,
		CreationTimestamp:   m.CreationTimestamp,
		LastUpdateTimestamp: m.LastUpdateTimestamp,
	}
}

func decodeImageMirrorPayload(w http.ResponseWriter, r *http.Request, payload *imageMirrorPayload) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(payload); err != nil {
		return false
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return false
	}
	return true
}

// imageMirrorWritable reports whether the cluster can accept image mirror
// writes: it must be Ready and not already be deleting.
func imageMirrorWritable(cr *seaplanev1alpha1.Cluster) bool {
	return cr.Status.Phase == seaplanev1alpha1.ClusterPhaseReady && cr.DeletionTimestamp == nil
}

// validateEffectiveImageContentSources enforces the serialized-size budget on
// the list that would be rendered: customer entries plus platform inventory.
func (h *ClusterHandler) validateEffectiveImageContentSources(w http.ResponseWriter, cr *seaplanev1alpha1.Cluster, customer []seaplanev1alpha1.ImageMirror) bool {
	entries := make([]hypershiftv1beta1.ImageContentSource, 0,
		len(customer)+len(h.serviceImageContentSources)+len(cr.Spec.HostedCluster.ImageContentSources))
	// The renderer treats passthrough entries as service-owned and includes them
	// in the effective list.
	entries = append(entries, cr.Spec.HostedCluster.ImageContentSources...)
	entries = append(entries, h.serviceImageContentSources...)
	for _, mirror := range customer {
		entries = append(entries, hypershiftv1beta1.ImageContentSource{Source: mirror.Source, Mirrors: mirror.Mirrors})
	}
	if err := imagecontent.ValidateSerializedSize(entries); err != nil {
		writeAPIError(w, errImageMirrorInvalid.WithErrors(validation.ValidationErrors{{
			Field:  "mirrors",
			Reason: err.Error(),
		}}), h.logger)
		return false
	}
	return true
}

// validateImageMirrorEntry validates the DDR rules shared by create and update.
// requireID is false for PATCH, where id/source are immutable and validated
// against the stored entry instead.
func validateImageMirrorEntry(payload *imageMirrorPayload, requireID bool, protectedPrefixes []string) validation.ValidationErrors {
	var errs validation.ValidationErrors
	add := func(field, reason string) {
		errs = append(errs, &validation.ValidationError{Field: field, Reason: reason})
	}

	if requireID {
		if payload.ID == "" {
			add("id", "must not be empty")
		} else if !imageMirrorIDRE.MatchString(payload.ID) {
			add("id", "must contain only lowercase alphanumeric characters or '-', start and end with an alphanumeric character, and be at most 63 characters")
		}
	}
	if payload.Type != "" && payload.Type != seaplanev1alpha1.ImageMirrorTypeDigest {
		add("type", fmt.Sprintf("must be %q", seaplanev1alpha1.ImageMirrorTypeDigest))
	}
	if payload.Source == "" {
		add("source", "must not be empty")
	} else {
		if _, err := imagecontent.ValidateRepository(payload.Source); err != nil {
			add("source", err.Error())
		}
		if prefix, protected := imagecontent.MatchedProtectedPrefix(payload.Source, protectedPrefixes); protected {
			add("source", fmt.Sprintf("must not use protected registry namespace %q", prefix))
		}
	}
	if len(payload.Mirrors) == 0 {
		add("mirrors", "must contain at least one mirror")
	}
	if len(payload.Mirrors) > imagecontent.MaxMirrorsPerSource {
		add("mirrors", fmt.Sprintf("must not exceed %d entries", imagecontent.MaxMirrorsPerSource))
	}
	seenMirrors := make(map[string]int, len(payload.Mirrors))
	for i, mirror := range payload.Mirrors {
		validated, err := imagecontent.ValidateMirrorRepository(mirror)
		if err != nil {
			add(fmt.Sprintf("mirrors[%d]", i), err.Error())
			continue
		}
		if payload.Source != "" && validated == payload.Source {
			add(fmt.Sprintf("mirrors[%d]", i), fmt.Sprintf("must differ from source %q", payload.Source))
		}
		if previous, exists := seenMirrors[validated]; exists {
			add(fmt.Sprintf("mirrors[%d]", i), fmt.Sprintf("must not duplicate mirrors[%d]", previous))
			continue
		}
		seenMirrors[validated] = i
	}
	return errs
}

func (h *ClusterHandler) loadClusterForImageMirrors(w http.ResponseWriter, r *http.Request) (*seaplanev1alpha1.Cluster, bool) {
	clusterName := mux.Vars(r)["id"]
	cr, err := h.db.GetCluster(r.Context(), clusterName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, errImageMirrorNotFound, h.logger)
			return nil, false
		}
		h.logger.Error("failed to get cluster for image mirrors", "error", err, "cluster_name", clusterName)
		writeAPIError(w, errImageMirrorFailed, h.logger)
		return nil, false
	}
	return cr, true
}

// ListImageMirrors handles GET /api/v0/clusters/{id}/image_mirrors.
func (h *ClusterHandler) ListImageMirrors(w http.ResponseWriter, r *http.Request) {
	cr, ok := h.loadClusterForImageMirrors(w, r)
	if !ok {
		return
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.DescribeCluster, h.clusterResource(cr)) {
		return
	}
	items := make([]imageMirrorView, 0, len(cr.Spec.ImageMirrors))
	for _, mirror := range cr.Spec.ImageMirrors {
		items = append(items, imageMirrorViewFrom(mirror))
	}
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
	if err := api.Write(w, http.StatusOK, imageMirrorListView{Kind: "ImageMirrorList", Total: len(items), Items: items}); err != nil {
		h.logger.Error("failed to write image mirror list", "error", err)
	}
}

// GetImageMirror handles GET /api/v0/clusters/{id}/image_mirrors/{mirrorID}.
func (h *ClusterHandler) GetImageMirror(w http.ResponseWriter, r *http.Request) {
	cr, ok := h.loadClusterForImageMirrors(w, r)
	if !ok {
		return
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.DescribeCluster, h.clusterResource(cr)) {
		return
	}
	mirrorID := mux.Vars(r)["mirrorID"]
	for _, mirror := range cr.Spec.ImageMirrors {
		if mirror.ID == mirrorID {
			if err := api.Write(w, http.StatusOK, imageMirrorViewFrom(mirror)); err != nil {
				h.logger.Error("failed to write image mirror", "error", err)
			}
			return
		}
	}
	writeAPIError(w, errImageMirrorNotFound, h.logger)
}

// CreateImageMirror handles POST /api/v0/clusters/{id}/image_mirrors.
func (h *ClusterHandler) CreateImageMirror(w http.ResponseWriter, r *http.Request) {
	var payload imageMirrorPayload
	if !decodeImageMirrorPayload(w, r, &payload) {
		writeAPIError(w, errImageMirrorBody, h.logger)
		return
	}
	if errs := validateImageMirrorEntry(&payload, true, h.protectedRepositoryPrefixes); len(errs) > 0 {
		writeAPIError(w, errImageMirrorInvalid.WithErrors(errs), h.logger)
		return
	}
	if _, conflict := h.serviceImageSourceSet[payload.Source]; conflict {
		writeAPIError(w, errImageMirrorInvalid.WithErrors(validation.ValidationErrors{{
			Field:  "source",
			Reason: "conflicts with a service-owned image content source",
		}}), h.logger)
		return
	}
	clusterName := mux.Vars(r)["id"]
	var created seaplanev1alpha1.ImageMirror
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cr, err := h.db.GetCluster(r.Context(), clusterName)
		if err != nil {
			if seaplanedb.IsNotFound(err) {
				writeAPIError(w, errImageMirrorNotFound, h.logger)
				return errResponded
			}
			h.logger.Error("failed to get cluster for image mirror create", "error", err, "cluster_name", clusterName)
			writeAPIError(w, errImageMirrorFailed, h.logger)
			return errResponded
		}
		if !authorizeResource(w, r, h.authorizer, h.logger, authz.UpdateCluster, h.clusterResource(cr)) {
			return errResponded
		}
		if !imageMirrorWritable(cr) {
			writeAPIError(w, errImageMirrorNotReady, h.logger)
			return errResponded
		}
		for _, existing := range cr.Spec.ImageMirrors {
			if existing.ID == payload.ID || existing.Source == payload.Source {
				writeAPIError(w, errImageMirrorExists, h.logger)
				return errResponded
			}
		}
		for _, passthrough := range cr.Spec.HostedCluster.ImageContentSources {
			if passthrough.Source == payload.Source {
				writeAPIError(w, errImageMirrorInvalid.WithErrors(validation.ValidationErrors{{
					Field:  "source",
					Reason: "conflicts with a service-owned image content source",
				}}), h.logger)
				return errResponded
			}
		}
		if len(cr.Spec.ImageMirrors)+len(h.serviceImageContentSources) >= imagecontent.MaxEntries {
			writeAPIError(w, errImageMirrorInvalid.WithErrors(validation.ValidationErrors{{
				Field:  "id",
				Reason: fmt.Sprintf("must not exceed %d image mirrors", imagecontent.MaxEntries),
			}}), h.logger)
			return errResponded
		}
		now := metav1.Now()
		created = seaplanev1alpha1.ImageMirror{
			ID:                  payload.ID,
			Type:                imageMirrorTypeOrDigest(payload.Type),
			Source:              payload.Source,
			Mirrors:             append([]string(nil), payload.Mirrors...),
			CreationTimestamp:   &now,
			LastUpdateTimestamp: &now,
		}
		prospective := append(append([]seaplanev1alpha1.ImageMirror(nil), cr.Spec.ImageMirrors...), created)
		if !h.validateEffectiveImageContentSources(w, cr, prospective) {
			return errResponded
		}
		cr.Spec.ImageMirrors = prospective
		if err := h.db.UpdateCluster(r.Context(), cr); err != nil {
			if seaplanedb.IsConflict(err) {
				return err
			}
			if seaplanedb.IsNotFound(err) {
				writeAPIError(w, errImageMirrorNotFound, h.logger)
				return errResponded
			}
			h.logger.Error("failed to create image mirror", "error", err, "cluster_name", clusterName)
			writeAPIError(w, errImageMirrorFailed, h.logger)
			return errResponded
		}
		return nil
	})
	h.finishImageMirrorWrite(w, err, func() {
		if err := api.Write(w, http.StatusCreated, imageMirrorViewFrom(created)); err != nil {
			h.logger.Error("failed to write image mirror", "error", err)
		}
	})
}

// validateImageMirrorMirrors validates a replacement mirrors list.
func validateImageMirrorMirrors(mirrors []string) validation.ValidationErrors {
	if len(mirrors) == 0 {
		return validation.ValidationErrors{{Field: "mirrors", Reason: "must contain at least one mirror"}}
	}
	var errs validation.ValidationErrors
	if len(mirrors) > imagecontent.MaxMirrorsPerSource {
		errs = append(errs, &validation.ValidationError{
			Field:  "mirrors",
			Reason: fmt.Sprintf("must not exceed %d entries", imagecontent.MaxMirrorsPerSource),
		})
	}
	seen := make(map[string]int, len(mirrors))
	for i, mirror := range mirrors {
		normalized, err := imagecontent.ValidateMirrorRepository(mirror)
		if err != nil {
			errs = append(errs, &validation.ValidationError{Field: fmt.Sprintf("mirrors[%d]", i), Reason: err.Error()})
			continue
		}
		if previous, exists := seen[normalized]; exists {
			errs = append(errs, &validation.ValidationError{
				Field:  fmt.Sprintf("mirrors[%d]", i),
				Reason: fmt.Sprintf("must not duplicate mirrors[%d]", previous),
			})
			continue
		}
		seen[normalized] = i
	}
	return errs
}

// applyImageMirrorPatch enforces id/source/type immutability and returns the
// updated entry with the replacement mirrors list.
func applyImageMirrorPatch(stored seaplanev1alpha1.ImageMirror, payload imageMirrorPayload) (seaplanev1alpha1.ImageMirror, validation.ValidationErrors) {
	var errs validation.ValidationErrors
	if payload.ID != "" && payload.ID != stored.ID {
		errs = append(errs, &validation.ValidationError{Field: "id", Reason: "field is immutable and cannot be changed"})
	}
	if payload.Source != "" && payload.Source != stored.Source {
		errs = append(errs, &validation.ValidationError{Field: "source", Reason: "field is immutable and cannot be changed"})
	}
	if payload.Type != "" && payload.Type != imageMirrorTypeOrDigest(stored.Type) {
		errs = append(errs, &validation.ValidationError{Field: "type", Reason: "field is immutable and cannot be changed"})
	}
	for i, mirror := range payload.Mirrors {
		if normalized, err := imagecontent.ValidateMirrorRepository(mirror); err == nil && normalized == stored.Source {
			errs = append(errs, &validation.ValidationError{
				Field:  fmt.Sprintf("mirrors[%d]", i),
				Reason: fmt.Sprintf("must differ from source %q", stored.Source),
			})
		}
	}
	if len(errs) > 0 {
		return stored, errs
	}
	now := metav1.Now()
	stored.Mirrors = append([]string(nil), payload.Mirrors...)
	stored.LastUpdateTimestamp = &now
	if stored.Type == "" {
		stored.Type = seaplanev1alpha1.ImageMirrorTypeDigest
	}
	return stored, nil
}

// updateImageMirrorOnce performs one authorized read-modify-write attempt.
func (h *ClusterHandler) updateImageMirrorOnce(w http.ResponseWriter, r *http.Request, clusterName, mirrorID string,
	payload imageMirrorPayload, updated *seaplanev1alpha1.ImageMirror) error {
	cr, err := h.db.GetCluster(r.Context(), clusterName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, errImageMirrorNotFound, h.logger)
			return errResponded
		}
		h.logger.Error("failed to get cluster for image mirror update", "error", err, "cluster_name", clusterName)
		writeAPIError(w, errImageMirrorFailed, h.logger)
		return errResponded
	}
	if !authorizeResource(w, r, h.authorizer, h.logger, authz.UpdateCluster, h.clusterResource(cr)) {
		return errResponded
	}
	if !imageMirrorWritable(cr) {
		writeAPIError(w, errImageMirrorNotReady, h.logger)
		return errResponded
	}
	index := -1
	for i, mirror := range cr.Spec.ImageMirrors {
		if mirror.ID == mirrorID {
			index = i
			break
		}
	}
	if index < 0 {
		writeAPIError(w, errImageMirrorNotFound, h.logger)
		return errResponded
	}
	stored, errs := applyImageMirrorPatch(cr.Spec.ImageMirrors[index], payload)
	if len(errs) > 0 {
		writeAPIError(w, errImageMirrorInvalid.WithErrors(errs), h.logger)
		return errResponded
	}
	prospective := append([]seaplanev1alpha1.ImageMirror(nil), cr.Spec.ImageMirrors...)
	prospective[index] = stored
	if !h.validateEffectiveImageContentSources(w, cr, prospective) {
		return errResponded
	}
	cr.Spec.ImageMirrors = prospective
	*updated = stored
	if err := h.db.UpdateCluster(r.Context(), cr); err != nil {
		if seaplanedb.IsConflict(err) {
			return err
		}
		if seaplanedb.IsNotFound(err) {
			writeAPIError(w, errImageMirrorNotFound, h.logger)
			return errResponded
		}
		h.logger.Error("failed to update image mirror", "error", err, "cluster_name", clusterName)
		writeAPIError(w, errImageMirrorFailed, h.logger)
		return errResponded
	}
	return nil
}

// UpdateImageMirror handles PATCH /api/v0/clusters/{id}/image_mirrors/{mirrorID}.
// id, type, and source are immutable; mirrors are replaced wholesale.
func (h *ClusterHandler) UpdateImageMirror(w http.ResponseWriter, r *http.Request) {
	var payload imageMirrorPayload
	if !decodeImageMirrorPayload(w, r, &payload) {
		writeAPIError(w, errImageMirrorBody, h.logger)
		return
	}
	if errs := validateImageMirrorMirrors(payload.Mirrors); len(errs) > 0 {
		writeAPIError(w, errImageMirrorInvalid.WithErrors(errs), h.logger)
		return
	}
	clusterName := mux.Vars(r)["id"]
	mirrorID := mux.Vars(r)["mirrorID"]
	var updated seaplanev1alpha1.ImageMirror
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		return h.updateImageMirrorOnce(w, r, clusterName, mirrorID, payload, &updated)
	})
	h.finishImageMirrorWrite(w, err, func() {
		if err := api.Write(w, http.StatusOK, imageMirrorViewFrom(updated)); err != nil {
			h.logger.Error("failed to write image mirror", "error", err)
		}
	})
}

// DeleteImageMirror handles DELETE /api/v0/clusters/{id}/image_mirrors/{mirrorID}.
func (h *ClusterHandler) DeleteImageMirror(w http.ResponseWriter, r *http.Request) {
	clusterName := mux.Vars(r)["id"]
	mirrorID := mux.Vars(r)["mirrorID"]
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		cr, err := h.db.GetCluster(r.Context(), clusterName)
		if err != nil {
			if seaplanedb.IsNotFound(err) {
				writeAPIError(w, errImageMirrorNotFound, h.logger)
				return errResponded
			}
			h.logger.Error("failed to get cluster for image mirror delete", "error", err, "cluster_name", clusterName)
			writeAPIError(w, errImageMirrorFailed, h.logger)
			return errResponded
		}
		if !authorizeResource(w, r, h.authorizer, h.logger, authz.UpdateCluster, h.clusterResource(cr)) {
			return errResponded
		}
		if !imageMirrorWritable(cr) {
			writeAPIError(w, errImageMirrorNotReady, h.logger)
			return errResponded
		}
		filtered := make([]seaplanev1alpha1.ImageMirror, 0, len(cr.Spec.ImageMirrors))
		for _, mirror := range cr.Spec.ImageMirrors {
			if mirror.ID != mirrorID {
				filtered = append(filtered, mirror)
			}
		}
		if len(filtered) == len(cr.Spec.ImageMirrors) {
			writeAPIError(w, errImageMirrorNotFound, h.logger)
			return errResponded
		}
		cr.Spec.ImageMirrors = filtered
		if err := h.db.UpdateCluster(r.Context(), cr); err != nil {
			if seaplanedb.IsConflict(err) {
				return err
			}
			if seaplanedb.IsNotFound(err) {
				writeAPIError(w, errImageMirrorNotFound, h.logger)
				return errResponded
			}
			h.logger.Error("failed to delete image mirror", "error", err, "cluster_name", clusterName)
			writeAPIError(w, errImageMirrorFailed, h.logger)
			return errResponded
		}
		return nil
	})
	h.finishImageMirrorWrite(w, err, func() { w.WriteHeader(http.StatusNoContent) })
}

func (h *ClusterHandler) finishImageMirrorWrite(w http.ResponseWriter, err error, ok func()) {
	if errors.Is(err, errResponded) {
		return
	}
	if seaplanedb.IsConflict(err) {
		writeAPIError(w, ErrResourceConflict, h.logger)
		return
	}
	if err != nil {
		h.logger.Error("image mirror operation failed", "error", err)
		writeAPIError(w, errImageMirrorFailed, h.logger)
		return
	}
	ok()
}
