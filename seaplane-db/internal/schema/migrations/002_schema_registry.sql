-- Immutable published storage CRD revisions, assigned a database-local ID.
CREATE TABLE IF NOT EXISTS storage_schema_revisions (
    revision   BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    gvk        TEXT        NOT NULL,
    crd_json   JSONB       NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_storage_schema_revisions_gvk
    ON storage_schema_revisions (gvk, revision DESC);

-- Active schema pointer per GVK. Writes acquire a fair-queued shared
-- transaction advisory lock per GVK; activation acquires the exclusive
-- advisory lock so continuous writes cannot starve schema switches.
CREATE TABLE IF NOT EXISTS storage_schema_active (
    gvk             TEXT        PRIMARY KEY,
    active_revision BIGINT      NOT NULL REFERENCES storage_schema_revisions(revision),
    updated_at      TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Extend pgctl_write with a schema revision precondition.
-- Acquires a fair-queued shared advisory lock for p_gvk and checks
-- storage_schema_active:
--   - If an active schema exists for p_gvk, p_expected_schema_revision must
--     be non-NULL and match active_revision (preventing misconfigured writers
--     from silently bypassing validation), or ERRCODE P0005 is raised.
--   - If no active schema exists for p_gvk and p_expected_schema_revision is
--     non-NULL, ERRCODE P0005 is raised.
DROP FUNCTION IF EXISTS pgctl_write;
CREATE OR REPLACE FUNCTION pgctl_write(
    p_status_only              BOOLEAN,
    p_gvk                      TEXT,
    p_namespace                TEXT,
    p_name                     TEXT,
    p_expected_version         BIGINT,
    p_expected_uid             UUID,
    p_force_write              BOOLEAN,
    p_spec                     JSONB,
    p_status                   JSONB,
    p_metadata                 JSONB,
    p_deletion_ts              TIMESTAMPTZ DEFAULT NULL,
    p_expected_schema_revision BIGINT      DEFAULT NULL
) RETURNS TABLE(out_uid UUID, out_version BIGINT, out_txid xid8, out_changed BOOLEAN,
                out_suppress_us BIGINT, out_upsert_us BIGINT)
LANGUAGE plpgsql AS $$
DECLARE
    v_txid            xid8;
    v_uid             UUID;
    v_version         BIGINT;
    v_active_revision BIGINT;
    v_existing        RECORD;
    v_t0              TIMESTAMPTZ;
    v_suppress_us     BIGINT := 0;
    v_upsert_us       BIGINT := 0;
BEGIN
    PERFORM pg_advisory_xact_lock_shared(hashtext('storage_schema_active:' || p_gvk));

    SELECT ssa.active_revision
      INTO v_active_revision
      FROM storage_schema_active ssa
     WHERE ssa.gvk = p_gvk;

    IF FOUND THEN
        IF p_expected_schema_revision IS NULL OR v_active_revision <> p_expected_schema_revision THEN
            RAISE EXCEPTION 'stale schema revision' USING ERRCODE = 'P0005';
        END IF;
    ELSIF p_expected_schema_revision IS NOT NULL THEN
        RAISE EXCEPTION 'stale schema revision' USING ERRCODE = 'P0005';
    END IF;

    v_txid := pg_current_xact_id();

    -- 1. Suppression check (skip creates and force_write).
    -- A duplicate Create must reach the primary-key check and return AlreadyExists.
    v_t0 := clock_timestamp();
    IF NOT p_force_write AND p_expected_version > 0 THEN
        SELECT kr.uid, kr.object_version, kr.spec, kr.status, kr.metadata, kr.deletion_timestamp
          INTO v_existing
          FROM kubernetes_resources kr
         WHERE kr.gvk = p_gvk AND kr.namespace = p_namespace AND kr.name = p_name;

        IF FOUND THEN
            IF v_existing.object_version <> p_expected_version
               OR (p_expected_uid IS NOT NULL AND v_existing.uid <> p_expected_uid) THEN
                RAISE EXCEPTION 'conflict' USING ERRCODE = 'P0002';
            END IF;

            IF p_status_only THEN
                IF v_existing.status = p_status THEN
                    v_suppress_us := extract(microseconds from clock_timestamp() - v_t0)::BIGINT;
                    RETURN QUERY SELECT v_existing.uid, v_existing.object_version, '0'::xid8, false,
                        v_suppress_us, v_upsert_us;
                    RETURN;
                END IF;
            ELSE
                IF v_existing.spec = p_spec
                   AND (p_status IS NULL OR v_existing.status = p_status)
                   AND v_existing.metadata = p_metadata
                   AND v_existing.deletion_timestamp IS NOT DISTINCT FROM p_deletion_ts THEN
                    v_suppress_us := extract(microseconds from clock_timestamp() - v_t0)::BIGINT;
                    RETURN QUERY SELECT v_existing.uid, v_existing.object_version, '0'::xid8, false,
                        v_suppress_us, v_upsert_us;
                    RETURN;
                END IF;
            END IF;
        END IF;
    END IF;
    v_suppress_us := extract(microseconds from clock_timestamp() - v_t0)::BIGINT;

    -- 2. Upsert — three mutually exclusive branches:
    --    a) p_status_only            -> WriteStatus (update status only, version > 0)
    --    b) p_expected_version = 0   -> Create (with tombstone revival on conflict)
    --    c) else                     -> Update via Write/WriteObject
    v_t0 := clock_timestamp();

    IF p_status_only THEN
        IF p_expected_version = 0 THEN
            RAISE EXCEPTION 'WriteStatus requires ExpectedVersion > 0' USING ERRCODE = 'P0004';
        END IF;

        UPDATE kubernetes_resources
           SET txid_stamp      = v_txid,
               object_version  = object_version + 1,
               status          = p_status,
               updated_at      = now()
         WHERE gvk = p_gvk AND namespace = p_namespace AND name = p_name
           AND object_version = p_expected_version
           AND (p_expected_uid IS NULL OR uid = p_expected_uid)
         RETURNING uid, object_version INTO v_uid, v_version;

        IF NOT FOUND THEN
            RAISE EXCEPTION 'conflict' USING ERRCODE = 'P0002';
        END IF;
    ELSIF p_expected_version = 0 THEN
        BEGIN
            INSERT INTO kubernetes_resources
                (gvk, namespace, name, txid_stamp,
                 object_version, spec, status, metadata, deletion_timestamp)
            VALUES (p_gvk, p_namespace, p_name, v_txid,
                    1, p_spec, p_status, p_metadata, p_deletion_ts)
            RETURNING uid, object_version INTO v_uid, v_version;
        EXCEPTION WHEN unique_violation THEN
            UPDATE kubernetes_resources
               SET uid                = gen_random_uuid(),
                   txid_stamp         = v_txid,
                   object_version     = 1,
                   spec               = p_spec,
                   status             = COALESCE(p_status, '{}'::jsonb),
                   metadata           = p_metadata,
                   deletion_timestamp = NULL,
                   created_at         = now(),
                   updated_at         = now()
             WHERE gvk = p_gvk AND namespace = p_namespace AND name = p_name
               AND deletion_timestamp IS NOT NULL
               AND (metadata->'finalizers' IS NULL OR metadata->'finalizers' = '[]'::jsonb)
            RETURNING uid, object_version INTO v_uid, v_version;

            IF NOT FOUND THEN
                RAISE EXCEPTION 'already exists' USING ERRCODE = 'P0003';
            END IF;
        END;
    ELSE
        UPDATE kubernetes_resources
           SET txid_stamp          = v_txid,
               object_version      = object_version + 1,
               spec                = p_spec,
               status              = COALESCE(p_status, status),
               metadata            = p_metadata,
               deletion_timestamp  = p_deletion_ts,
               updated_at          = now()
         WHERE gvk = p_gvk AND namespace = p_namespace AND name = p_name
           AND object_version = p_expected_version
           AND (p_expected_uid IS NULL OR uid = p_expected_uid)
         RETURNING uid, object_version INTO v_uid, v_version;

        IF NOT FOUND THEN
            RAISE EXCEPTION 'conflict' USING ERRCODE = 'P0002';
        END IF;
    END IF;
    v_upsert_us := extract(microseconds from clock_timestamp() - v_t0)::BIGINT;

    RETURN QUERY SELECT v_uid, v_version, v_txid, true,
        v_suppress_us, v_upsert_us;
END;
$$;
