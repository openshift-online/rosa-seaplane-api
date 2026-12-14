package writer_test

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/internal/model"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/internal/writer"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-db/test/testinfra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type spyDoorbell struct {
	rings atomic.Int64
}

func (s *spyDoorbell) Ring(string) {
	s.rings.Add(1)
}

type noopHooks struct{}

func (noopHooks) AfterSuppressionCheck(context.Context, pgx.Tx, bool) error { return nil }
func (noopHooks) AfterTxidAcquire(context.Context, pgx.Tx, uint64) error    { return nil }
func (noopHooks) BeforeCommit(context.Context, pgx.Tx) error                { return nil }

func insertSchemaRevision(t *testing.T, ctx context.Context, conn *pgx.Conn, gvk string) int64 {
	t.Helper()
	var rev int64
	err := conn.QueryRow(ctx, `
		INSERT INTO storage_schema_revisions (gvk, crd_json)
		VALUES ($1, '{}'::jsonb)
		RETURNING revision`, gvk).Scan(&rev)
	require.NoError(t, err)
	return rev
}

func setActiveSchemaRevision(t *testing.T, ctx context.Context, conn *pgx.Conn, gvk string, rev int64) {
	t.Helper()
	_, err := conn.Exec(ctx, `
		INSERT INTO storage_schema_active (gvk, active_revision)
		VALUES ($1, $2)
		ON CONFLICT (gvk) DO UPDATE
		   SET active_revision = EXCLUDED.active_revision,
		       updated_at = now()`, gvk, rev)
	require.NoError(t, err)
}

func TestWrite_EnforcesSchemaRevisionPrecondition(t *testing.T) {
	if testing.Short() {
		t.Skip("requires postgres")
	}

	for _, tc := range []struct {
		name  string
		hooks writer.TxHooks
	}{
		{name: "stored_proc", hooks: nil},
		{name: "multi_statement", hooks: noopHooks{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := testinfra.StartPostgres(t)
			conn := db.Connect(t)
			ctx := context.Background()

			gvk := "seaplane.io/v1alpha1/NodePool-" + tc.name
			objName := "demo.workers." + tc.name
			bell := &spyDoorbell{}
			w := writer.New(conn, tc.hooks).WithDoorbell(bell)

			// No active revision yet -> fail closed with ErrStaleSchemaRevision.
			r1 := insertSchemaRevision(t, ctx, conn, gvk)
			_, err := w.Write(ctx, model.WriteRequest{
				GVK:                    gvk,
				Namespace:              "account-1",
				Name:                   objName,
				Spec:                   json.RawMessage(`{"replicas":2}`),
				Status:                 json.RawMessage(`{}`),
				Metadata:               json.RawMessage(`{}`),
				ExpectedVersion:        0,
				ExpectedSchemaRevision: &r1,
			})
			require.ErrorIs(t, err, writer.ErrStaleSchemaRevision)
			assert.Equal(t, int64(0), bell.rings.Load())

			// Activate r1 -> omitting ExpectedSchemaRevision (NULL) is now rejected.
			setActiveSchemaRevision(t, ctx, conn, gvk, r1)
			_, err = w.Write(ctx, model.WriteRequest{
				GVK:                    gvk,
				Namespace:              "account-1",
				Name:                   objName,
				Spec:                   json.RawMessage(`{"replicas":2}`),
				Status:                 json.RawMessage(`{}`),
				Metadata:               json.RawMessage(`{}`),
				ExpectedVersion:        0,
				ExpectedSchemaRevision: nil,
			})
			require.ErrorIs(t, err, writer.ErrStaleSchemaRevision)
			assert.Equal(t, int64(0), bell.rings.Load())

			// Passing r1 -> Create succeeds.
			created, err := w.Write(ctx, model.WriteRequest{
				GVK:                    gvk,
				Namespace:              "account-1",
				Name:                   objName,
				Spec:                   json.RawMessage(`{"replicas":2}`),
				Status:                 json.RawMessage(`{}`),
				Metadata:               json.RawMessage(`{}`),
				ExpectedVersion:        0,
				ExpectedSchemaRevision: &r1,
			})
			require.NoError(t, err)
			require.Equal(t, int64(1), created.ObjectVersion)
			assert.Equal(t, int64(1), bell.rings.Load())

			// Publish and activate r2 -> stale update claiming r1 fails, version stays 1, no doorbell ring.
			r2 := insertSchemaRevision(t, ctx, conn, gvk)
			setActiveSchemaRevision(t, ctx, conn, gvk, r2)

			_, err = w.WriteObject(ctx, model.ObjectWriteRequest{
				GVK:                    gvk,
				Namespace:              "account-1",
				Name:                   objName,
				Spec:                   json.RawMessage(`{"replicas":3}`),
				Metadata:               json.RawMessage(`{}`),
				ExpectedVersion:        created.ObjectVersion,
				ExpectedUID:            &created.UID,
				ExpectedSchemaRevision: &r1,
			})
			require.ErrorIs(t, err, writer.ErrStaleSchemaRevision)
			assert.Equal(t, int64(1), bell.rings.Load())

			// Stale status update claiming r1 also fails.
			_, err = w.WriteStatus(ctx, model.StatusWriteRequest{
				GVK:                    gvk,
				Namespace:              "account-1",
				Name:                   objName,
				Status:                 json.RawMessage(`{"phase":"Ready"}`),
				ExpectedVersion:        created.ObjectVersion,
				ExpectedUID:            &created.UID,
				ExpectedSchemaRevision: &r1,
			})
			require.ErrorIs(t, err, writer.ErrStaleSchemaRevision)
			assert.Equal(t, int64(1), bell.rings.Load())

			// Verify row was untouched at version 1.
			var version int64
			var spec json.RawMessage
			err = conn.QueryRow(ctx, `
				SELECT object_version, spec FROM kubernetes_resources
				WHERE gvk = $1 AND namespace = $2 AND name = $3`,
				gvk, "account-1", objName,
			).Scan(&version, &spec)
			require.NoError(t, err)
			assert.Equal(t, int64(1), version)
			assert.JSONEq(t, `{"replicas":2}`, string(spec))

			// Retry with r2 -> succeeds and bumps version to 2.
			updated, err := w.WriteObject(ctx, model.ObjectWriteRequest{
				GVK:                    gvk,
				Namespace:              "account-1",
				Name:                   objName,
				Spec:                   json.RawMessage(`{"replicas":3}`),
				Metadata:               json.RawMessage(`{}`),
				ExpectedVersion:        created.ObjectVersion,
				ExpectedUID:            &created.UID,
				ExpectedSchemaRevision: &r2,
			})
			require.NoError(t, err)
			assert.Equal(t, int64(2), updated.ObjectVersion)
			assert.Equal(t, int64(2), bell.rings.Load())
		})
	}
}
