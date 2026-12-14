package controller

import (
	"log/slog"
	"sync"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

// EventTarget pairs a channel for GenericEvents with the CR identity
// that should be reconciled when a DynamoDB status stream event arrives.
type EventTarget struct {
	Channel chan<- event.GenericEvent
	Key     types.NamespacedName
}

// EventRouter maps DynamoDB document IDs to controller event channels.
type EventRouter struct {
	mu        sync.RWMutex
	index     map[string]EventTarget
	listeners []chan<- event.GenericEvent
}

func NewEventRouter() *EventRouter {
	return &EventRouter{index: make(map[string]EventTarget)}
}

func (r *EventRouter) Register(docID string, target EventTarget) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.index[docID] = target
}

func (r *EventRouter) Deregister(docID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.index, docID)
}

func (r *EventRouter) Lookup(docID string) (EventTarget, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	t, ok := r.index[docID]
	return t, ok
}

// AddListener registers a channel that receives a copy of every dispatched
// GenericEvent. This lets controllers that are not the 1:1 target (e.g. the
// silence reconciler) react to status-stream events without their own
// EventRouter registration.
func (r *EventRouter) AddListener(ch chan<- event.GenericEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.listeners = append(r.listeners, ch)
}

// Dispatch sends a GenericEvent to the target registered for docID.
// Returns false if no target is registered. Uses a non-blocking send
// to avoid stalling the stream watcher goroutine when the channel is full.
func (r *EventRouter) Dispatch(docID string) bool {
	target, ok := r.Lookup(docID)
	if !ok {
		return false
	}
	evt := event.GenericEvent{
		Object: &metav1.PartialObjectMetadata{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: target.Key.Namespace,
				Name:      target.Key.Name,
			},
		},
	}
	select {
	case target.Channel <- evt:
	default:
		slog.Warn("EventRouter: channel full, dropping event", "docID", docID, "key", target.Key.String())
	}

	r.mu.RLock()
	listeners := r.listeners
	r.mu.RUnlock()
	for _, ch := range listeners {
		select {
		case ch <- evt:
		default:
			slog.Warn("EventRouter: listener channel full, dropping event", "docID", docID, "key", target.Key.String())
		}
	}

	return true
}
