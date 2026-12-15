package validator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// ValidationMode selects how a writer obtains the active storage schema.
type ValidationMode int

const (
	// ValidationModeFetchOnWrite reads the active schema revision from
	// PostgreSQL before each write (Platform API).
	ValidationModeFetchOnWrite ValidationMode = iota + 1
	// ValidationModeWatchCached maintains a watched in-memory cache of active
	// compiled validators, refreshed on startup, notification, and reconnect
	// (seaplane-operator).
	ValidationModeWatchCached
)

// IsExcludedGVK reports whether gvk is exempt from storage schema validation.
// Saved rendered hypershift.openshift.io/v1beta1 HostedCluster and NodePool
// records are excluded by design.
func IsExcludedGVK(gvk schema.GroupVersionKind) bool {
	if gvk.Group == "hypershift.openshift.io" && gvk.Version == "v1beta1" {
		return gvk.Kind == "HostedCluster" || gvk.Kind == "NodePool"
	}
	// shortcut: temporary account allowlist stores empty core/v1 ConfigMaps in seaplane-db; remove once migrated to DynamoDB.
	return gvk.Group == "" && gvk.Version == "v1" && gvk.Kind == "ConfigMap"
}

const (
	defaultRefreshInterval = 30 * time.Second
	maxWatchBackoff        = 5 * time.Second
)

// Guard coordinates schema lookup, compiled validator caching, OpenAPI/CEL
// validation, and stale-cache relaxation rechecks for seaplane-db.
type Guard struct {
	mode            ValidationMode
	pool            *pgxpool.Pool
	logger          logr.Logger
	refreshInterval time.Duration

	mu    sync.RWMutex
	cache map[string]*CompiledValidator // gvk -> active compiled validator
}

// NewGuard creates a validation guard for the given mode and DB pool.
func NewGuard(mode ValidationMode, pool *pgxpool.Pool, logger logr.Logger) *Guard {
	if logger.GetSink() == nil {
		logger = logr.Discard()
	}
	return &Guard{
		mode:            mode,
		pool:            pool,
		logger:          logger,
		refreshInterval: defaultRefreshInterval,
		cache:           make(map[string]*CompiledValidator),
	}
}

// RefreshAll rebuilds the active schema cache from PostgreSQL.
// Called at operator startup and after watch reconnects.
func (g *Guard) RefreshAll(ctx context.Context) error {
	poolConn, err := g.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire conn for schema refresh: %w", err)
	}
	defer poolConn.Release()
	return g.refreshAllWithConn(ctx, poolConn.Conn())
}

func (g *Guard) refreshAllWithConn(ctx context.Context, conn *pgx.Conn) error {
	list, err := ListActive(ctx, conn)
	if err != nil {
		return err
	}

	next := make(map[string]*CompiledValidator, len(list))
	for _, s := range list {
		cv, err := g.getOrCompile(ctx, s.GVK, s.Revision, s.CRDJSON)
		if err != nil {
			return fmt.Errorf("compile active schema %s rev %d: %w", s.GVK, s.Revision, err)
		}
		next[s.GVK] = cv
	}

	// Replace the cache map so removed or superseded revisions are evicted.
	g.mu.Lock()
	g.cache = next
	g.mu.Unlock()
	return nil
}

// StartWatch listens on PostgreSQL's storage_schema_changes channel and
// refreshes the cache on startup, notification, periodic tick, and reconnect.
// It blocks until ctx is canceled.
func (g *Guard) StartWatch(ctx context.Context) error {
	if g.mode != ValidationModeWatchCached {
		<-ctx.Done()
		return nil
	}

	if err := g.RefreshAll(ctx); err != nil {
		g.logger.Error(err, "initial storage schema cache refresh failed; will retry")
	}

	backoff := 200 * time.Millisecond
	for {
		if ctx.Err() != nil {
			return nil
		}
		err := g.watchOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		g.logger.Error(err, "storage schema watch disconnected; reconnecting")
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(backoff):
		}
		if backoff < maxWatchBackoff {
			backoff *= 2
			if backoff > maxWatchBackoff {
				backoff = maxWatchBackoff
			}
		}
	}
}

func (g *Guard) watchOnce(ctx context.Context) error {
	// Open a dedicated connection for LISTEN outside the shared pool so a
	// pool with MaxConns=1 never starves client reads/writes.
	connCfg := g.pool.Config().ConnConfig.Copy()
	conn, err := pgx.ConnectConfig(ctx, connCfg)
	if err != nil {
		return fmt.Errorf("connect listen conn: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()

	if _, err := conn.Exec(ctx, "LISTEN "+SchemaNotifyChannel); err != nil {
		return fmt.Errorf("LISTEN %s: %w", SchemaNotifyChannel, err)
	}

	// Rebuild cache immediately after LISTEN using the same connection so a
	// pool with MaxConns=1 cannot deadlock waiting on a second connection.
	if err := g.refreshAllWithConn(ctx, conn); err != nil {
		return fmt.Errorf("refresh after listen: %w", err)
	}

	for {
		waitCtx, cancel := context.WithTimeout(ctx, g.refreshInterval)
		notif, err := conn.WaitForNotification(waitCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, context.DeadlineExceeded) {
				if rErr := g.refreshAllWithConn(ctx, conn); rErr != nil {
					return fmt.Errorf("periodic refresh: %w", rErr)
				}
				continue
			}
			return fmt.Errorf("wait notification: %w", err)
		}

		if notif != nil && notif.Payload != "" {
			if _, err := g.resolveValidator(ctx, conn, notif.Payload, true); err != nil {
				g.logger.Error(err, "reload active schema after notification", "gvk", notif.Payload)
			}
		}
	}
}

// ActiveRevision returns the active schema revision to pass as commit
// precondition for gvk (e.g. for mark-only deletion or finalizer-only cleanup).
func (g *Guard) ActiveRevision(ctx context.Context, conn *pgx.Conn, gvk schema.GroupVersionKind, gvkStr string, forceFetch bool) (*int64, error) {
	if IsExcludedGVK(gvk) {
		return nil, nil
	}
	cv, err := g.resolveValidator(ctx, conn, gvkStr, forceFetch)
	if err != nil {
		return nil, err
	}
	rev := cv.Revision
	return &rev, nil
}

// ValidateCandidate runs OpenAPI and CEL checks on the whole candidate JSON
// (spec, status, and metadata together) against optional oldJSON and returns
// the checked active schema revision ID.
// In WatchCached mode, if the cached schema rejects the candidate, Guard reads
// the active revision from PostgreSQL and revalidates if the schema changed
// (handling schema relaxations even after a missed watch notification).
func (g *Guard) ValidateCandidate(
	ctx context.Context,
	conn *pgx.Conn,
	gvk schema.GroupVersionKind,
	gvkStr string,
	candidateJSON []byte,
	oldJSON []byte,
	forceFetch bool,
) (*int64, error) {
	if IsExcludedGVK(gvk) {
		return nil, nil
	}

	cv, err := g.resolveValidator(ctx, conn, gvkStr, forceFetch)
	if err != nil {
		return nil, err
	}

	err = cv.Validate(ctx, candidateJSON, oldJSON)
	if err != nil {
		// Relaxation check: if a cached validator rejected a candidate, check
		// PostgreSQL for a newer active revision before reporting an error.
		var valErr *ValidationError
		if g.mode == ValidationModeWatchCached && !forceFetch && errors.As(err, &valErr) {
			fresh, rErr := g.resolveValidator(ctx, conn, gvkStr, true)
			if rErr == nil && fresh.Revision != cv.Revision {
				cv = fresh
				err = cv.Validate(ctx, candidateJSON, oldJSON)
			}
		}
		if err != nil {
			g.logFailure(gvkStr, cv.Revision, err)
			return nil, err
		}
	}

	rev := cv.Revision
	return &rev, nil
}

func (g *Guard) resolveValidator(ctx context.Context, conn *pgx.Conn, gvkStr string, forceFetch bool) (*CompiledValidator, error) {
	if g.mode == ValidationModeWatchCached && !forceFetch {
		g.mu.RLock()
		cv := g.cache[gvkStr]
		g.mu.RUnlock()
		if cv != nil {
			return cv, nil
		}
	}

	active, err := GetActive(ctx, conn, gvkStr)
	if err != nil {
		return nil, fmt.Errorf("storage validation infrastructure error for %s: %w", gvkStr, err)
	}

	cv, err := g.getOrCompile(ctx, active.GVK, active.Revision, active.CRDJSON)
	if err != nil {
		return nil, fmt.Errorf("storage validation infrastructure error for %s (revision %d): %w", gvkStr, active.Revision, err)
	}
	return cv, nil
}

func (g *Guard) getOrCompile(ctx context.Context, gvkStr string, revision int64, crdJSON []byte) (*CompiledValidator, error) {
	g.mu.RLock()
	existing := g.cache[gvkStr]
	g.mu.RUnlock()
	if existing != nil && existing.Revision == revision {
		return existing, nil
	}

	cv, err := Compile(ctx, gvkStr, revision, crdJSON)
	if err != nil {
		return nil, err
	}

	g.mu.Lock()
	g.cache[gvkStr] = cv
	g.mu.Unlock()
	return cv, nil
}

func (g *Guard) logFailure(gvk string, revision int64, err error) {
	g.logger.Info("storage validation rejected write", "gvk", gvk, "schemaRevision", revision, "reason", err.Error())
}

// IsFinalizerOnlyRemoval reports whether an update on a deleting row only
// removes one or more existing finalizers while leaving spec, deletionTimestamp,
// and all other metadata unchanged.
func IsFinalizerOnlyRemoval(
	oldDeletionTS *time.Time,
	newDeletionTS *time.Time,
	oldSpec json.RawMessage,
	newSpec json.RawMessage,
	oldMeta json.RawMessage,
	newMeta json.RawMessage,
) bool {
	if oldDeletionTS == nil || newDeletionTS == nil || !oldDeletionTS.Equal(*newDeletionTS) {
		return false
	}
	oldSpecVal, ok := decodeExactJSON(oldSpec)
	if !ok {
		return false
	}
	newSpecVal, ok := decodeExactJSON(newSpec)
	if !ok || !reflect.DeepEqual(oldSpecVal, newSpecVal) {
		return false
	}

	prevVal, ok := decodeExactJSON(oldMeta)
	if !ok {
		return false
	}
	curVal, ok := decodeExactJSON(newMeta)
	if !ok {
		return false
	}
	prevMap, ok1 := prevVal.(map[string]any)
	curMap, ok2 := curVal.(map[string]any)
	if !ok1 || !ok2 {
		return false
	}

	prevFin, ok := stringSlice(prevMap["finalizers"])
	if !ok {
		return false
	}
	curFin, ok := stringSlice(curMap["finalizers"])
	if !ok || len(curFin) >= len(prevFin) {
		return false
	}

	prevSet := make(map[string]int, len(prevFin))
	for _, f := range prevFin {
		prevSet[f]++
	}
	for _, f := range curFin {
		if prevSet[f] == 0 {
			return false
		}
		prevSet[f]--
	}

	// Compare all remaining metadata fields (labels, annotations, ownerReferences, etc.).
	delete(prevMap, "finalizers")
	delete(curMap, "finalizers")
	return reflect.DeepEqual(prevMap, curMap)
}

func decodeExactJSON(raw json.RawMessage) (any, bool) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, false
	}
	return v, true
}

func stringSlice(v any) ([]string, bool) {
	if v == nil {
		return nil, true
	}
	items, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, len(items))
	for i, item := range items {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out[i] = s
	}
	return out, true
}
