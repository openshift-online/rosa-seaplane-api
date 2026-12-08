package validator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// SchemaNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel fired on schema activation.
const SchemaNotifyChannel = "storage_schema_changes"

// ActiveSchema represents the currently active immutable CRD revision for a GVK.
type ActiveSchema struct {
	GVK      string
	Revision int64
	CRDJSON  []byte
}

// WriterRoundTrip simulates what a supported writer (e.g. API spec update or
// operator status update) would serialize for an existing stored object JSON.
type WriterRoundTrip func(storedObjectJSON []byte) (candidateJSON []byte, err error)

// ActivateOptions configures the pre-activation compatibility gate.
type ActivateOptions struct {
	// RoundTrips optionally validates the JSON each supported writer would save
	// on spec and status updates against the candidate schema revision.
	RoundTrips []WriterRoundTrip
}

// Publish compiles crdJSON to fail closed on invalid schemas/CEL, inserts an
// immutable revision into storage_schema_revisions, and returns its DB-assigned ID.
// Publishing does not change the active pointer.
func Publish(ctx context.Context, conn *pgx.Conn, gvk string, crdJSON []byte) (int64, error) {
	if _, err := Compile(ctx, gvk, 0, crdJSON); err != nil {
		return 0, fmt.Errorf("compile CRD before publish for %s: %w", gvk, err)
	}

	var revision int64
	err := conn.QueryRow(ctx, `
		INSERT INTO storage_schema_revisions (gvk, crd_json)
		VALUES ($1, $2::jsonb)
		RETURNING revision`,
		gvk, crdJSON,
	).Scan(&revision)
	if err != nil {
		return 0, fmt.Errorf("insert storage schema revision for %s: %w", gvk, err)
	}
	return revision, nil
}

// GetActive fetches the currently active CRD revision for gvk.
func GetActive(ctx context.Context, conn *pgx.Conn, gvk string) (ActiveSchema, error) {
	var out ActiveSchema
	out.GVK = gvk
	err := conn.QueryRow(ctx, `
		SELECT a.active_revision, r.crd_json
		  FROM storage_schema_active a
		  JOIN storage_schema_revisions r ON r.revision = a.active_revision
		 WHERE a.gvk = $1`,
		gvk,
	).Scan(&out.Revision, &out.CRDJSON)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ActiveSchema{}, fmt.Errorf("%w: %s", ErrSchemaNotFound, gvk)
		}
		return ActiveSchema{}, fmt.Errorf("query active schema for %s: %w", gvk, err)
	}
	return out, nil
}

// ListActive returns all currently active schemas across all GVKs.
func ListActive(ctx context.Context, conn *pgx.Conn) ([]ActiveSchema, error) {
	rows, err := conn.Query(ctx, `
		SELECT a.gvk, a.active_revision, r.crd_json
		  FROM storage_schema_active a
		  JOIN storage_schema_revisions r ON r.revision = a.active_revision
		 ORDER BY a.gvk`)
	if err != nil {
		return nil, fmt.Errorf("list active schemas: %w", err)
	}
	defer rows.Close()

	var result []ActiveSchema
	for rows.Next() {
		var s ActiveSchema
		if err := rows.Scan(&s.GVK, &s.Revision, &s.CRDJSON); err != nil {
			return nil, fmt.Errorf("scan active schema: %w", err)
		}
		result = append(result, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}

// Activate validates all existing live/dying records for gvk (plus any
// configured writer round-trips) against targetRevision, then atomically flips
// storage_schema_active under a FOR UPDATE row lock and notifies watchers.
// If any compatibility check fails, the previous active revision stays active.
func Activate(ctx context.Context, pool *pgxpool.Pool, gvk schema.GroupVersionKind, gvkStr string, targetRevision int64, opts ActivateOptions) error {
	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire conn for activation: %w", err)
	}
	defer poolConn.Release()
	conn := poolConn.Conn()

	var crdJSON []byte
	var revGVK string
	err = conn.QueryRow(ctx, `
		SELECT gvk, crd_json
		  FROM storage_schema_revisions
		 WHERE revision = $1`,
		targetRevision,
	).Scan(&revGVK, &crdJSON)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("schema revision %d not found", targetRevision)
		}
		return fmt.Errorf("load schema revision %d: %w", targetRevision, err)
	}
	if revGVK != gvkStr {
		return fmt.Errorf("schema revision %d belongs to %s, not %s", targetRevision, revGVK, gvkStr)
	}

	compiled, err := Compile(ctx, gvkStr, targetRevision, crdJSON)
	if err != nil {
		return fmt.Errorf("compile target revision %d for %s: %w", targetRevision, gvkStr, err)
	}

	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin activation tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Serialize activation against concurrent commits (which lock FOR SHARE)
	// and concurrent activations. For initial bootstrap (no active row yet),
	// lock a per-GVK advisory xact key first.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "storage_schema_active:"+gvkStr); err != nil {
		return fmt.Errorf("advisory lock for activation: %w", err)
	}
	var currentRev int64
	err = tx.QueryRow(ctx, `
		SELECT active_revision
		  FROM storage_schema_active
		 WHERE gvk = $1
		   FOR UPDATE`, gvkStr).Scan(&currentRev)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("lock active schema pointer for %s: %w", gvkStr, err)
	}

	if err := scanStoredRecords(ctx, tx, gvk, gvkStr, compiled, opts.RoundTrips); err != nil {
		return err
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO storage_schema_active (gvk, active_revision, updated_at)
		VALUES ($1, $2, now())
		ON CONFLICT (gvk) DO UPDATE
		   SET active_revision = EXCLUDED.active_revision,
		       updated_at = now()`,
		gvkStr, targetRevision,
	)
	if err != nil {
		return fmt.Errorf("update active schema pointer for %s: %w", gvkStr, err)
	}

	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, SchemaNotifyChannel, gvkStr); err != nil {
		return fmt.Errorf("notify schema activation for %s: %w", gvkStr, err)
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit activation for %s: %w", gvkStr, err)
	}
	return nil
}

func scanStoredRecords(
	ctx context.Context,
	tx pgx.Tx,
	gvk schema.GroupVersionKind,
	gvkStr string,
	compiled *CompiledValidator,
	roundTrips []WriterRoundTrip,
) error {
	rows, err := tx.Query(ctx, `
		SELECT namespace, name, uid, object_version, spec, status, metadata, deletion_timestamp, created_at
		  FROM kubernetes_resources
		 WHERE gvk = $1
		   AND (deletion_timestamp IS NULL
		        OR (metadata->'finalizers' IS NOT NULL AND metadata->'finalizers' <> '[]'::jsonb))`,
		gvkStr,
	)
	if err != nil {
		return fmt.Errorf("scan stored records for %s: %w", gvkStr, err)
	}
	defer rows.Close()

	type storedRow struct {
		namespace  string
		name       string
		uid        string
		version    int64
		spec       json.RawMessage
		status     json.RawMessage
		metadata   json.RawMessage
		deletionTS *time.Time
		createdAt  time.Time
	}

	var stored []storedRow
	for rows.Next() {
		var r storedRow
		if err := rows.Scan(&r.namespace, &r.name, &r.uid, &r.version, &r.spec, &r.status, &r.metadata, &r.deletionTS, &r.createdAt); err != nil {
			return fmt.Errorf("scan row for %s: %w", gvkStr, err)
		}
		stored = append(stored, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, r := range stored {
		fullJSON, err := AssembleObjectJSON(gvk, r.namespace, r.name, r.uid, r.version, r.spec, r.status, r.metadata, r.deletionTS, &r.createdAt)
		if err != nil {
			return fmt.Errorf("%w: assemble %s/%s: %v", ErrSchemaIncompatible, r.namespace, r.name, err)
		}
		if err := compiled.Validate(ctx, fullJSON, fullJSON); err != nil {
			return fmt.Errorf("%w: record %s/%s failed validation: %v", ErrSchemaIncompatible, r.namespace, r.name, err)
		}
		for i, rt := range roundTrips {
			candidate, err := rt(fullJSON)
			if err != nil {
				return fmt.Errorf("%w: writer round-trip #%d for %s/%s failed: %v", ErrSchemaIncompatible, i, r.namespace, r.name, err)
			}
			if err := compiled.Validate(ctx, candidate, fullJSON); err != nil {
				return fmt.Errorf("%w: writer round-trip #%d for %s/%s invalid under revision %d: %v",
					ErrSchemaIncompatible, i, r.namespace, r.name, compiled.Revision, err)
			}
		}
	}
	return nil
}

// AssembleObjectJSON builds the exact JSON representation of a resource from
// its stored/candidate spec, status, metadata, and deletion timestamp columns.
func AssembleObjectJSON(
	gvk schema.GroupVersionKind,
	namespace string,
	name string,
	uid string,
	objectVersion int64,
	spec json.RawMessage,
	status json.RawMessage,
	metadata json.RawMessage,
	deletionTS *time.Time,
	createdAt *time.Time,
) ([]byte, error) {
	metaMap := make(map[string]any)
	if len(metadata) > 0 && string(metadata) != "null" {
		if err := json.Unmarshal(metadata, &metaMap); err != nil {
			return nil, fmt.Errorf("unmarshal metadata: %w", err)
		}
	}
	if name != "" {
		metaMap["name"] = name
	}
	if namespace != "" {
		metaMap["namespace"] = namespace
	}
	if uid != "" {
		metaMap["uid"] = uid
	}
	if objectVersion > 0 {
		metaMap["resourceVersion"] = fmt.Sprintf("%d", objectVersion)
	}
	if createdAt != nil && !createdAt.IsZero() {
		metaMap["creationTimestamp"] = createdAt.UTC().Format(time.RFC3339)
	}
	if deletionTS != nil {
		metaMap["deletionTimestamp"] = deletionTS.UTC().Format(time.RFC3339)
	}

	metaBytes, err := json.Marshal(metaMap)
	if err != nil {
		return nil, fmt.Errorf("marshal metadata: %w", err)
	}

	doc := map[string]json.RawMessage{
		"apiVersion": mustJSONString(gvk.GroupVersion().String()),
		"kind":       mustJSONString(gvk.Kind),
		"metadata":   metaBytes,
	}
	if len(spec) > 0 && string(spec) != "null" {
		doc["spec"] = spec
	}
	if len(status) > 0 && string(status) != "null" && string(status) != "{}" {
		doc["status"] = status
	}
	return json.Marshal(doc)
}

func mustJSONString(s string) json.RawMessage {
	b, _ := json.Marshal(s)
	return b
}
