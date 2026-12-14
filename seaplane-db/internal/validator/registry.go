package validator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// SchemaNotifyChannel is the PostgreSQL LISTEN/NOTIFY channel fired on schema activation.
const SchemaNotifyChannel = "storage_schema_changes"

const activationLockTimeout = "10s"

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
	// RoundTrips validates the JSON each supported writer would save on spec
	// and status updates against the candidate schema revision.
	RoundTrips []WriterRoundTrip
}

// ActivationTarget specifies one GVK and target revision to activate in an
// atomic multi-GVK batch.
type ActivationTarget struct {
	GVK            schema.GroupVersionKind
	GVKStr         string
	TargetRevision int64
	RoundTrips     []WriterRoundTrip
}

// CanonicalJSONHash returns a deterministic SHA-256 hex digest of a JSON
// document (normalizing whitespace and object key ordering).
func CanonicalJSONHash(raw []byte) (string, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", fmt.Errorf("canonicalize JSON: %w", err)
	}
	norm, err := json.Marshal(v)
	if err != nil {
		return "", fmt.Errorf("marshal canonical JSON: %w", err)
	}
	sum := sha256.Sum256(norm)
	return hex.EncodeToString(sum[:]), nil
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

// PublishIfChanged compares crdJSON against the currently active schema for
// gvk by canonical JSON hash. When identical, it returns the active revision
// with changed=false without inserting a duplicate revision.
func PublishIfChanged(ctx context.Context, conn *pgx.Conn, gvk string, crdJSON []byte) (revision int64, changed bool, err error) {
	wantHash, err := CanonicalJSONHash(crdJSON)
	if err != nil {
		return 0, false, err
	}

	active, err := GetActive(ctx, conn, gvk)
	if err == nil {
		activeHash, hErr := CanonicalJSONHash(active.CRDJSON)
		if hErr == nil && activeHash == wantHash {
			return active.Revision, false, nil
		}
	} else if !errors.Is(err, ErrSchemaNotFound) {
		return 0, false, err
	}

	rev, err := Publish(ctx, conn, gvk, crdJSON)
	if err != nil {
		return 0, false, err
	}
	return rev, true, nil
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

// Activate validates all live/dying records for gvk against targetRevision and
// flips storage_schema_active atomically.
func Activate(ctx context.Context, pool *pgxpool.Pool, gvk schema.GroupVersionKind, gvkStr string, targetRevision int64, opts ActivateOptions) error {
	return ActivateBatch(ctx, pool, []ActivationTarget{{
		GVK:            gvk,
		GVKStr:         gvkStr,
		TargetRevision: targetRevision,
		RoundTrips:     opts.RoundTrips,
	}})
}

// ActivateBatch validates and activates all targets atomically using a
// two-phase scan:
//  1. Read-only scan (no exclusive lock) validates every live/dying row and
//     records the max txid_stamp watermark per GVK.
//  2. Short write transaction acquires fair-queued exclusive advisory locks in
//     sorted GVK order with a bounded lock_timeout, re-validates only rows
//     written after the watermark, flips storage_schema_active for all targets,
//     and fires pg_notify. If any target fails, zero GVKs flip.
func ActivateBatch(ctx context.Context, pool *pgxpool.Pool, targets []ActivationTarget) error {
	if len(targets) == 0 {
		return nil
	}

	// Sort targets deterministically by GVK so concurrent activations never deadlock.
	ordered := make([]ActivationTarget, len(targets))
	copy(ordered, targets)
	sort.Slice(ordered, func(i, j int) bool {
		return ordered[i].GVKStr < ordered[j].GVKStr
	})

	// Reject excluded GVKs before touching the database; writers always pass
	// NULL schema revision for excluded GVKs, so activating one would block writes.
	for _, t := range ordered {
		if IsExcludedGVK(t.GVK) {
			return fmt.Errorf("cannot activate storage schema for excluded GVK %s", t.GVKStr)
		}
	}

	poolConn, err := pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire conn for activation: %w", err)
	}
	defer poolConn.Release()
	conn := poolConn.Conn()

	type preparedTarget struct {
		target   ActivationTarget
		compiled *CompiledValidator
	}

	prepared := make([]preparedTarget, 0, len(ordered))
	for _, t := range ordered {
		var crdJSON []byte
		var revGVK string
		err := conn.QueryRow(ctx, `
			SELECT gvk, crd_json
			  FROM storage_schema_revisions
			 WHERE revision = $1`,
			t.TargetRevision,
		).Scan(&revGVK, &crdJSON)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("schema revision %d not found", t.TargetRevision)
			}
			return fmt.Errorf("load schema revision %d: %w", t.TargetRevision, err)
		}
		if revGVK != t.GVKStr {
			return fmt.Errorf("schema revision %d belongs to %s, not %s", t.TargetRevision, revGVK, t.GVKStr)
		}
		compiled, err := Compile(ctx, t.GVKStr, t.TargetRevision, crdJSON)
		if err != nil {
			return fmt.Errorf("compile target revision %d for %s: %w", t.TargetRevision, t.GVKStr, err)
		}
		prepared = append(prepared, preparedTarget{target: t, compiled: compiled})
	}

	// Phase 1: Full read-only compatibility scan without blocking writers.
	// Capture the snapshot's xmin so Phase 2 re-scans every transaction that
	// was still in-flight (or started after) Phase 1 began, preventing lower-XID
	// concurrent commits from escaping both scans.
	readTx, err := conn.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		return fmt.Errorf("begin phase-1 read scan tx: %w", err)
	}
	var snapshotXmin int64
	if err := readTx.QueryRow(ctx, `SELECT pg_snapshot_xmin(pg_current_snapshot())::text::bigint`).Scan(&snapshotXmin); err != nil {
		_ = readTx.Rollback(ctx)
		return fmt.Errorf("query phase-1 snapshot xmin: %w", err)
	}
	for i := range prepared {
		p := &prepared[i]
		if err := scanStoredRecords(ctx, readTx, p.target.GVK, p.target.GVKStr, p.compiled, p.target.RoundTrips, 0); err != nil {
			_ = readTx.Rollback(ctx)
			return err
		}
	}
	_ = readTx.Rollback(ctx)

	// Phase 2: Short locked delta scan (txid_stamp >= snapshotXmin) + atomic flip.
	tx, err := conn.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return fmt.Errorf("begin phase-2 activation tx: %w", err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL lock_timeout = '%s'", activationLockTimeout)); err != nil {
		return fmt.Errorf("set lock_timeout: %w", err)
	}

	for _, p := range prepared {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtext('storage_schema_active:' || $1))`, p.target.GVKStr); err != nil {
			return fmt.Errorf("acquire exclusive schema lock for %s: %w", p.target.GVKStr, err)
		}
	}

	for _, p := range prepared {
		if err := scanStoredRecords(ctx, tx, p.target.GVK, p.target.GVKStr, p.compiled, p.target.RoundTrips, snapshotXmin); err != nil {
			return err
		}
	}

	for _, p := range prepared {
		_, err := tx.Exec(ctx, `
			INSERT INTO storage_schema_active (gvk, active_revision, updated_at)
			VALUES ($1, $2, now())
			ON CONFLICT (gvk) DO UPDATE
			   SET active_revision = EXCLUDED.active_revision,
			       updated_at = now()`,
			p.target.GVKStr, p.target.TargetRevision,
		)
		if err != nil {
			return fmt.Errorf("update active schema pointer for %s: %w", p.target.GVKStr, err)
		}
		if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, SchemaNotifyChannel, p.target.GVKStr); err != nil {
			return fmt.Errorf("notify schema activation for %s: %w", p.target.GVKStr, err)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit batch activation: %w", err)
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
	minTxidInclusive int64,
) error {
	rows, err := tx.Query(ctx, `
		SELECT namespace, name, uid, object_version,
		       spec, status, metadata, deletion_timestamp, created_at
		  FROM kubernetes_resources
		 WHERE gvk = $1
		   AND txid_stamp::text::bigint >= $2
		   AND (deletion_timestamp IS NULL
		        OR (metadata->'finalizers' IS NOT NULL AND metadata->'finalizers' <> '[]'::jsonb))`,
		gvkStr, minTxidInclusive,
	)
	if err != nil {
		return fmt.Errorf("scan stored records for %s: %w", gvkStr, err)
	}
	defer rows.Close()

	for rows.Next() {
		var namespace, name, uid string
		var version int64
		var spec, status, metadata json.RawMessage
		var deletionTS *time.Time
		var createdAt time.Time
		if err := rows.Scan(&namespace, &name, &uid, &version, &spec, &status, &metadata, &deletionTS, &createdAt); err != nil {
			return fmt.Errorf("scan row for %s: %w", gvkStr, err)
		}

		fullJSON, err := AssembleObjectJSON(gvk, namespace, name, uid, version, spec, status, metadata, deletionTS, &createdAt)
		if err != nil {
			return fmt.Errorf("%w: assemble %s/%s: %v", ErrSchemaIncompatible, namespace, name, err)
		}
		if err := compiled.Validate(ctx, fullJSON, fullJSON); err != nil {
			return fmt.Errorf("%w: record %s/%s failed validation: %v", ErrSchemaIncompatible, namespace, name, err)
		}
		for i, rt := range roundTrips {
			candidate, err := rt(fullJSON)
			if err != nil {
				return fmt.Errorf("%w: writer round-trip #%d for %s/%s failed: %v", ErrSchemaIncompatible, i, namespace, name, err)
			}
			if err := compiled.Validate(ctx, candidate, fullJSON); err != nil {
				return fmt.Errorf("%w: writer round-trip #%d for %s/%s invalid under revision %d: %v",
					ErrSchemaIncompatible, i, namespace, name, compiled.Revision, err)
			}
		}
	}
	return rows.Err()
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
