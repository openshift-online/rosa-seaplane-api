package seaplanedb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	pgschema "github.com/openshift-online/rosa-seaplane-api/seaplane-db/internal/schema"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/internal/validator"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

// ValidationMode selects how a writer fetches and caches active storage schemas.
type ValidationMode = validator.ValidationMode

const (
	// ValidationModeFetchOnWrite reads the active schema revision from
	// PostgreSQL before each write (Platform API).
	ValidationModeFetchOnWrite = validator.ValidationModeFetchOnWrite
	// ValidationModeWatchCached watches active revisions and caches compiled
	// validators in memory (seaplane-operator).
	ValidationModeWatchCached = validator.ValidationModeWatchCached
)

// ValidationConfig enables shared storage validation on a seaplane-db Manager or Client.
type ValidationConfig struct {
	Mode ValidationMode
}

// ActiveStorageSchema describes the active immutable CRD revision for a GVK.
type ActiveStorageSchema = validator.ActiveSchema

// WriterRoundTrip validates what a supported writer would serialize for a
// stored record during pre-activation compatibility checks.
type WriterRoundTrip = validator.WriterRoundTrip

// ActivateStorageSchemaOptions configures the compatibility scan run before
// activating a published schema revision.
type ActivateStorageSchemaOptions = validator.ActivateOptions

// StorageActivationTarget identifies one GVK and target revision for atomic
// multi-GVK activation.
type StorageActivationTarget struct {
	GVK            schema.GroupVersionKind
	TargetRevision int64
	RoundTrips     []WriterRoundTrip
}

// PublishStorageSchema compiles crdJSON and inserts an immutable revision into
// storage_schema_revisions without changing the active pointer.
func PublishStorageSchema(ctx context.Context, conn *pgx.Conn, gvk schema.GroupVersionKind, crdJSON []byte) (int64, error) {
	return validator.Publish(ctx, conn, gvkToString(gvk), crdJSON)
}

// PublishStorageSchemaIfChanged compares crdJSON against the active schema for
// gvk by canonical JSON hash and publishes only when changed.
func PublishStorageSchemaIfChanged(ctx context.Context, conn *pgx.Conn, gvk schema.GroupVersionKind, crdJSON []byte) (int64, bool, error) {
	return validator.PublishIfChanged(ctx, conn, gvkToString(gvk), crdJSON)
}

// ActivateStorageSchema scans existing live/dying rows (and any writer
// round-trips) against targetRevision, then flips storage_schema_active under
// an exclusive advisory lock and notifies watchers.
func ActivateStorageSchema(
	ctx context.Context,
	pool *pgxpool.Pool,
	gvk schema.GroupVersionKind,
	targetRevision int64,
	opts ActivateStorageSchemaOptions,
) error {
	return validator.Activate(ctx, pool, gvk, gvkToString(gvk), targetRevision, opts)
}

// ActivateStorageSchemaBatch validates and activates all targets atomically in
// one PostgreSQL transaction using a two-phase txid_stamp watermark scan.
func ActivateStorageSchemaBatch(ctx context.Context, pool *pgxpool.Pool, targets []StorageActivationTarget) error {
	internal := make([]validator.ActivationTarget, len(targets))
	for i, t := range targets {
		internal[i] = validator.ActivationTarget{
			GVK:            t.GVK,
			GVKStr:         gvkToString(t.GVK),
			TargetRevision: t.TargetRevision,
			RoundTrips:     t.RoundTrips,
		}
	}
	return validator.ActivateBatch(ctx, pool, internal)
}

// MigrateStorageSchema applies seaplane-db schema migrations on conn.
func MigrateStorageSchema(ctx context.Context, conn *pgx.Conn) error {
	return pgschema.Migrate(ctx, conn)
}

// GetActiveStorageSchema reads the active schema revision for gvk.
func GetActiveStorageSchema(ctx context.Context, conn *pgx.Conn, gvk schema.GroupVersionKind) (ActiveStorageSchema, error) {
	return validator.GetActive(ctx, conn, gvkToString(gvk))
}

// ListActiveStorageSchemas returns all currently active storage schema revisions.
func ListActiveStorageSchemas(ctx context.Context, conn *pgx.Conn) ([]ActiveStorageSchema, error) {
	return validator.ListActive(ctx, conn)
}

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

	var infraErr *validator.InfrastructureError
	if errors.As(err, &infraErr) {
		return apierrors.NewInternalError(infraErr)
	}

	return apierrors.NewInternalError(fmt.Errorf("storage validation error: %w", err))
}
