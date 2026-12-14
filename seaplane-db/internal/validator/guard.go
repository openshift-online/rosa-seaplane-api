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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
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

type cacheKey struct {
	gvk      string
	revision int64
}

// Guard coordinates schema lookup, compiled validator caching, OpenAPI/CEL +
// ownership validation, and stale-cache relaxation rechecks for seaplane-db.
type Guard struct {
	mode            ValidationMode
	pool            *pgxpool.Pool
	logger          logr.Logger
	refreshInterval time.Duration

	mu       sync.RWMutex
	active   map[string]int64                // gvk -> active revision (used in WatchCached mode)
	compiled map[cacheKey]*CompiledValidator // (gvk, revision) -> compiled immutable validator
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
		active:          make(map[string]int64),
		compiled:        make(map[cacheKey]*CompiledValidator),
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

	nextActive := make(map[string]int64, len(list))
	nextCompiled := make(map[cacheKey]*CompiledValidator, len(list))
	for _, s := range list {
		cv, err := g.getOrCompile(ctx, s.GVK, s.Revision, s.CRDJSON)
		if err != nil {
			return fmt.Errorf("compile active schema %s rev %d: %w", s.GVK, s.Revision, err)
		}
		nextActive[s.GVK] = s.Revision
		nextCompiled[cacheKey{gvk: s.GVK, revision: s.Revision}] = cv
	}

	// Replace both maps so superseded revisions are evicted from memory.
	g.mu.Lock()
	g.active = nextActive
	g.compiled = nextCompiled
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
		rev, hasRev := g.active[gvkStr]
		var cv *CompiledValidator
		if hasRev {
			cv = g.compiled[cacheKey{gvk: gvkStr, revision: rev}]
		}
		g.mu.RUnlock()
		if cv != nil {
			return cv, nil
		}
	}

	var active ActiveSchema
	var err error
	if conn != nil {
		active, err = GetActive(ctx, conn, gvkStr)
	} else {
		poolConn, aErr := g.pool.Acquire(ctx)
		if aErr != nil {
			return nil, &InfrastructureError{GVK: gvkStr, Cause: aErr}
		}
		defer poolConn.Release()
		active, err = GetActive(ctx, poolConn.Conn(), gvkStr)
	}
	if err != nil {
		return nil, &InfrastructureError{GVK: gvkStr, Cause: err}
	}

	cv, err := g.getOrCompile(ctx, active.GVK, active.Revision, active.CRDJSON)
	if err != nil {
		return nil, &InfrastructureError{GVK: gvkStr, Revision: active.Revision, Cause: err}
	}

	if g.mode == ValidationModeWatchCached {
		g.mu.Lock()
		g.active[gvkStr] = active.Revision
		g.mu.Unlock()
	}
	return cv, nil
}

func (g *Guard) getOrCompile(ctx context.Context, gvkStr string, revision int64, crdJSON []byte) (*CompiledValidator, error) {
	key := cacheKey{gvk: gvkStr, revision: revision}

	g.mu.RLock()
	existing := g.compiled[key]
	g.mu.RUnlock()
	if existing != nil {
		return existing, nil
	}

	cv, err := Compile(ctx, gvkStr, revision, crdJSON)
	if err != nil {
		return nil, err
	}

	g.mu.Lock()
	// Evict any superseded compiled revisions for this GVK to bound cache memory.
	for k := range g.compiled {
		if k.gvk == gvkStr && k.revision != revision {
			delete(g.compiled, k)
		}
	}
	g.compiled[key] = cv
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
	if !exactJSONEqual(oldSpec, newSpec) {
		return false
	}

	var prev, cur metav1.ObjectMeta
	if err := json.Unmarshal(oldMeta, &prev); err != nil {
		return false
	}
	if err := json.Unmarshal(newMeta, &cur); err != nil {
		return false
	}

	// Must strictly remove at least one existing finalizer and add none.
	if len(cur.Finalizers) >= len(prev.Finalizers) {
		return false
	}
	prevSet := make(map[string]int, len(prev.Finalizers))
	for _, f := range prev.Finalizers {
		prevSet[f]++
	}
	for _, f := range cur.Finalizers {
		if prevSet[f] == 0 {
			return false
		}
		prevSet[f]--
	}

	// Compare all other metadata fields (labels, annotations, ownerReferences, etc.)
	// by clearing finalizers on copies and checking exact JSON equality.
	prevMap := make(map[string]any)
	curMap := make(map[string]any)
	if err := json.Unmarshal(oldMeta, &prevMap); err != nil {
		return false
	}
	if err := json.Unmarshal(newMeta, &curMap); err != nil {
		return false
	}
	delete(prevMap, "finalizers")
	delete(curMap, "finalizers")
	prevClean, err1 := json.Marshal(prevMap)
	curClean, err2 := json.Marshal(curMap)
	if err1 != nil || err2 != nil {
		return false
	}
	return exactJSONEqual(prevClean, curClean)
}

// exactJSONEqual compares two JSON documents while preserving exact numeric
// tokens (json.Number) so large 64-bit integers beyond 2^53 are never rounded.
func exactJSONEqual(a, b json.RawMessage) bool {
	var va, vb any
	decA := json.NewDecoder(bytes.NewReader(a))
	decA.UseNumber()
	if err := decA.Decode(&va); err != nil {
		return false
	}
	decB := json.NewDecoder(bytes.NewReader(b))
	decB.UseNumber()
	if err := decB.Decode(&vb); err != nil {
		return false
	}
	return reflect.DeepEqual(va, vb)
}
