package upgradelab

import (
	"cmp"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net/http"
	"slices"
	"time"
)

//go:embed web/*
var assets embed.FS

func (l *lab) routes() http.Handler {
	web, err := fs.Sub(assets, "web")
	if err != nil {
		panic(err)
	}
	router := http.NewServeMux()
	router.HandleFunc("GET "+graphPath, l.source.serveGraph)
	router.HandleFunc("GET "+evidencePath, func(w http.ResponseWriter, _ *http.Request) {
		respond(w, http.StatusOK, l.source.current.Load().evidence)
	})
	router.HandleFunc("GET /lab/state", l.serveState)
	router.HandleFunc("GET /lab/releases/{channel}", l.serveReleases)
	router.HandleFunc("GET /lab/timeline/{name}", l.serveTimeline)
	router.HandleFunc("GET /lab/monitoring", l.serveMonitoring)
	router.HandleFunc("GET /metrics", l.serveMetrics)
	router.HandleFunc("POST /lab/action", l.serveAction)
	router.HandleFunc("POST /lab/clock", l.serveClock)
	router.HandleFunc("GET /lab/scenario", l.exportScenario)
	router.HandleFunc("POST /lab/scenario", l.importScenario)
	router.Handle("GET /", http.FileServer(http.FS(web)))
	return router
}

func (l *lab) serveMetrics(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.metrics.ServeHTTP(w, r)
}

func respond(w http.ResponseWriter, code int, data any) {
	raw, err := json.Marshal(data)
	if err != nil {
		slog.Error("Encode lab response", "error", err)
		http.Error(w, "could not encode lab response", http.StatusInternalServerError)
		return
	}
	writeJSON(w, code, raw)
}

func writeJSON(w http.ResponseWriter, code int, raw []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if _, err := w.Write(raw); err != nil {
		slog.Warn("Write lab response", "status", code, "error", err)
	}
}

func reject(w http.ResponseWriter, code int, err error) {
	respond(w, code, map[string]string{"error": err.Error()})
}

func decode(w http.ResponseWriter, r *http.Request, data any) error {
	media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || media != "application/json" {
		return fmt.Errorf("expected an application/json request")
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBytes)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(data); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return fmt.Errorf("expected one JSON object")
	}
	return nil
}

func (l *lab) serveState(w http.ResponseWriter, _ *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	respond(w, http.StatusOK, l.view)
}

func (l *lab) serveReleases(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	rows, err := l.releaseRows(r.Context(), r.PathValue("channel"))
	if err != nil {
		reject(w, http.StatusBadRequest, err)
		return
	}
	respond(w, http.StatusOK, rows)
}

func (l *lab) serveTimeline(w http.ResponseWriter, r *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	respond(w, http.StatusOK, l.timelines[r.PathValue("name")])
}

func (l *lab) serveAction(w http.ResponseWriter, r *http.Request) {
	var a action
	if err := decode(w, r, &a); err != nil {
		reject(w, http.StatusBadRequest, err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ready || len(l.replay) > 0 {
		reject(w, http.StatusConflict, fmt.Errorf("wait for the lab or current replay to finish"))
		return
	}

	message, err := l.perform(r.Context(), a)
	if err != nil {
		l.recordPartialProvision(a, err)
		reject(w, http.StatusUnprocessableEntity, err)
		return
	}
	l.replayError = ""
	l.record(a)
	respond(w, http.StatusOK, map[string]string{"message": message})
}

func (l *lab) recordPartialProvision(a action, err error) {
	var batch *batchError
	if errors.As(err, &batch) && batch.created > 0 {
		a.Count = batch.created
		l.record(a)
	}
}

func (l *lab) record(a action) {
	l.actions = append(l.actions, recordedAction{AfterMS: l.sim.Clock.Now().Sub(l.started).Milliseconds(), Action: a})
}

func (l *lab) serveClock(w http.ResponseWriter, r *http.Request) {
	var request struct {
		Mode string `json:"mode"`
	}
	if err := decode(w, r, &request); err != nil {
		reject(w, http.StatusBadRequest, err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch request.Mode {
	case "pause":
		l.paused = true
	case "run":
		l.paused = false
	case "step":
		l.paused = true
		l.tick(r.Context(), true)
	default:
		reject(w, http.StatusBadRequest, fmt.Errorf("unknown clock mode %q", request.Mode))
		return
	}
	l.view.Paused = l.paused
	respond(w, http.StatusOK, map[string]bool{"paused": l.paused})
}

func (l *lab) exportScenario(w http.ResponseWriter, _ *http.Request) {
	l.mu.Lock()
	defer l.mu.Unlock()
	saved := scenario{Version: scenarioVersion, Seed: l.source.capturedAt.Format(time.RFC3339), Actions: slices.Clone(l.actions)}
	if err := validateScenarioActions(saved.Actions); err != nil {
		reject(w, http.StatusUnprocessableEntity, err)
		return
	}
	encoded, err := json.Marshal(saved)
	if err != nil {
		reject(w, http.StatusInternalServerError, err)
		return
	}
	if len(encoded) > maxRequestBytes {
		reject(w, http.StatusUnprocessableEntity, fmt.Errorf("scenario exceeds the replay upload size limit"))
		return
	}
	w.Header().Set("Content-Disposition", `attachment; filename="upgrade-lab-scenario.json"`)
	writeJSON(w, http.StatusOK, encoded)
}

func (l *lab) importScenario(w http.ResponseWriter, r *http.Request) {
	var saved scenario
	if err := decode(w, r, &saved); err != nil {
		reject(w, http.StatusBadRequest, err)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ready || len(l.actions) > 0 || len(l.replay) > 0 || len(l.sim.Clusters) > 0 {
		reject(w, http.StatusConflict, fmt.Errorf("start a fresh lab to replay a scenario"))
		return
	}
	if saved.Version != scenarioVersion || saved.Seed != l.source.capturedAt.Format(time.RFC3339) {
		reject(w, http.StatusBadRequest, fmt.Errorf("choose a scenario recorded with this lab seed"))
		return
	}
	if err := validateScenarioActions(saved.Actions); err != nil {
		reject(w, http.StatusBadRequest, err)
		return
	}
	l.replayError = ""
	l.replayWait = 0
	l.started = l.sim.Clock.Now()
	l.replayAt = l.started.Add(-time.Duration(saved.Actions[0].AfterMS) * time.Millisecond)
	l.replay = saved.Actions
	l.paused = false
	respond(w, http.StatusAccepted, map[string]string{"message": "Scenario replay started"})
}

const maxRequestBytes = 1 << 20

func validateScenarioActions(actions []recordedAction) error {
	if len(actions) == 0 || len(actions) > 1000 {
		return fmt.Errorf("scenario must contain between 1 and 1000 actions")
	}
	if actions[0].AfterMS < 0 || actions[len(actions)-1].AfterMS > (7*24*time.Hour).Milliseconds() || !slices.IsSortedFunc(actions, func(a, b recordedAction) int {
		return cmp.Compare(a.AfterMS, b.AfterMS)
	}) {
		return fmt.Errorf("scenario actions must be ordered within seven days")
	}
	for i, entry := range actions {
		if entry.Action.handler() == nil {
			return fmt.Errorf("step %d: unknown action %q", i+1, entry.Action.Kind)
		}
	}
	return nil
}
