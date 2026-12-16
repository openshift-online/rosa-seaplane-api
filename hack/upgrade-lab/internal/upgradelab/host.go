package upgradelab

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo/statusstream"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

const csrfHeader = "X-Lab-CSRF-Token"

// labHost serves the same address across runs. Reset prepares isolated
// storage before replacing the active run, so a failed start preserves it.
type labHost struct {
	ctx       context.Context
	address   string
	engine    string
	logger    *slog.Logger
	csrfToken string
	requests  sync.RWMutex
	active    atomic.Pointer[labRun]
	resetting atomic.Bool
	failures  chan runFailure
}

type labRun struct {
	lifecycle sync.Mutex // serializes publication with manager failure
	services  *localServices
	lab       *lab
	handler   http.Handler
	manager   manager.Manager
	stream    *statusstream.Manager
	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	activate  chan struct{}
}

type runFailure struct {
	run *labRun
	err error
}

func (h *labHost) base() string { return "http://" + h.address }

func (h *labHost) prepare(ctx context.Context) (*labRun, error) {
	services := &localServices{engine: h.engine, logger: h.logger}
	if err := services.start(ctx); err != nil {
		services.close()
		return nil, err
	}
	lab, mgr, stream, err := newLab(ctx, h.base(), services, h.logger)
	if err != nil {
		services.close()
		return nil, err
	}
	lab.monitor, err = startMonitoring(ctx, services, lab.serveMetrics)
	if err != nil {
		services.close()
		return nil, err
	}
	return &labRun{services: services, lab: lab, handler: lab.routes(), manager: mgr, stream: stream}, nil
}

func (run *labRun) start(parent, startup context.Context, failures chan<- runFailure) error {
	ready := make(chan struct{})
	if err := run.manager.Add(manager.RunnableFunc(func(context.Context) error {
		close(ready)
		return nil
	})); err != nil {
		return err
	}
	managerFailure := make(chan error, 1)
	ctx, cancel := context.WithCancel(parent)
	run.ctx = ctx
	run.cancel = cancel
	run.done = make(chan struct{})
	run.activate = make(chan struct{})
	go func() {
		defer close(run.done)
		var workers sync.WaitGroup
		workers.Go(func() {
			err := run.manager.Start(ctx)
			if ctx.Err() == nil {
				if err == nil {
					err = fmt.Errorf("lab manager stopped unexpectedly")
				}
				run.lifecycle.Lock()
				cancel()
				run.lifecycle.Unlock()
				managerFailure <- err
				select {
				case <-run.activate:
				default:
					return // A failed startup has no active run to notify.
				}
				select {
				case failures <- runFailure{run: run, err: err}:
				case <-parent.Done():
				}
			}
		})
		// The catalog reads the host's fixture routes. Start its loop only
		// once this run is serving those routes.
		select {
		case <-run.activate:
			workers.Go(func() { run.stream.Run(ctx, time.Second) })
			workers.Go(func() { run.lab.run(ctx) })
			workers.Go(func() { run.lab.monitor.trackAlerts(ctx) })
		case <-ctx.Done():
		}
		workers.Wait()
	}()
	select {
	case <-ready:
		return ctx.Err()
	case err := <-managerFailure:
		return err
	case <-startup.Done():
		return startup.Err()
	}
}

// publish makes checking manager health and activating the run one operation.
// The host holds requests during a reset, before retiring the previous run.
func (h *labHost) publish(run *labRun) bool {
	run.lifecycle.Lock()
	defer run.lifecycle.Unlock()
	if run.ctx.Err() != nil {
		return false
	}
	h.active.Store(run)
	close(run.activate)
	return true
}

func (run *labRun) close() {
	if run.cancel != nil {
		run.cancel()
		select {
		case <-run.done:
		case <-time.After(5 * time.Second):
		}
	}
	if err := run.lab.monitor.scraper.Close(); err != nil {
		run.services.logger.Warn("Close lab metrics server", "error", err)
	}
	run.services.close()
}

func (h *labHost) close() {
	h.requests.Lock()
	run := h.active.Swap(nil)
	h.requests.Unlock()
	if run != nil {
		run.close()
	}
}

func (h *labHost) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; form-action 'self'")
	// All edits are confined to this loopback origin.
	if r.Host != h.address || (r.Method == http.MethodPost && r.Header.Get("Origin") != "" && r.Header.Get("Origin") != h.base()) {
		http.Error(w, "use the lab's loopback address", http.StatusForbidden)
		return
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	// The host and token survive a reset. Check all writes before dispatching reset.
	if r.Method == http.MethodGet && r.URL.Path == "/lab/state" {
		w.Header().Set(csrfHeader, h.csrfToken)
	}
	if r.Method == http.MethodPost && (h.csrfToken == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get(csrfHeader)), []byte(h.csrfToken)) != 1) {
		http.Error(w, "invalid lab token, refresh the page", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodPost && r.URL.Path == "/lab/reset" {
		h.reset(w, r)
		return
	}
	// The catalog reads these routes while its controller holds the run
	// mutex. Leave them available while reset waits for other requests.
	if r.URL.Path != graphPath && r.URL.Path != evidencePath {
		h.requests.RLock()
		defer h.requests.RUnlock()
	}
	run := h.active.Load()
	if run == nil {
		reject(w, http.StatusServiceUnavailable, fmt.Errorf("the lab is stopping"))
		return
	}
	if r.Method == http.MethodPost && h.resetting.Load() {
		reject(w, http.StatusConflict, fmt.Errorf("wait for the reset to finish"))
		return
	}
	run.handler.ServeHTTP(w, r)
}

func (h *labHost) reset(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Confirmed bool `json:"confirmed"`
	}
	if err := decode(w, r, &request); err != nil {
		reject(w, http.StatusBadRequest, err)
		return
	}
	if !request.Confirmed {
		reject(w, http.StatusBadRequest, fmt.Errorf("confirm that you want to delete the current run"))
		return
	}
	if !h.resetting.CompareAndSwap(false, true) {
		reject(w, http.StatusConflict, fmt.Errorf("the lab is already resetting"))
		return
	}
	defer h.resetting.Store(false)
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	stop := context.AfterFunc(h.ctx, cancel)
	defer stop()
	next, err := h.prepare(ctx)
	if err != nil {
		reject(w, http.StatusServiceUnavailable, fmt.Errorf("could not start a fresh run: %w", err))
		return
	}
	if err := next.start(h.ctx, ctx, h.failures); err != nil {
		next.close()
		reject(w, http.StatusServiceUnavailable, fmt.Errorf("could not start a fresh run: %w", err))
		return
	}

	h.requests.Lock()
	old := h.active.Load()
	if ctx.Err() != nil || old == nil || !h.publish(next) {
		h.requests.Unlock()
		next.close()
		reject(w, http.StatusServiceUnavailable, fmt.Errorf("reset was interrupted"))
		return
	}
	old.cancel()
	h.requests.Unlock()

	old.close()
	respond(w, http.StatusOK, map[string]string{"message": "Run reset"})
}
