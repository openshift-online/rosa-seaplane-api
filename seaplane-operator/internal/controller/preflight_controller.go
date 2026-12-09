package controller

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/google/uuid"
	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/preflight"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/retry"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	logf "sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
)

type PreflightRunner interface {
	Run(context.Context, string) []preflight.CheckStatus
}

type activePreflightRun struct {
	fingerprint string
	cancel      context.CancelFunc
}

type preflightAttempt struct {
	fingerprint string
	runID       string
	id          string
}

// PreflightResourceReconciler starts asynchronous preflight runs and persists
// each validation result on the internal PreflightResource.
type PreflightResourceReconciler struct {
	client.Client
	APIReader               client.Reader
	Scheme                  *runtime.Scheme
	Config                  preflight.Config
	Runner                  PreflightRunner
	WorkerContext           context.Context
	MaxConcurrentReconciles int

	mu       sync.Mutex
	inFlight map[types.NamespacedName]activePreflightRun
}

func (r *PreflightResourceReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := logf.FromContext(ctx)
	var resource preflight.PreflightResource
	if err := r.Get(ctx, req.NamespacedName, &resource); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}
	if !resource.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, nil
	}
	if err := r.Config.Validate(); err != nil {
		return ctrl.Result{}, fmt.Errorf("validate preflight configuration: %w", err)
	}
	if err := resource.Spec.Policy.Validate(); err != nil {
		return ctrl.Result{}, fmt.Errorf("validate preflight check policy: %w", err)
	}
	configFingerprint := r.Config.Fingerprint()
	if resource.Spec.ConfigurationFingerprint != "" &&
		resource.Spec.ConfigurationFingerprint != configFingerprint {
		return ctrl.Result{}, fmt.Errorf("preflight config fingerprint does not match the resource's configured fingerprint")
	}
	if r.Runner == nil {
		return ctrl.Result{}, fmt.Errorf("preflight runner is required")
	}

	fingerprint, err := inputFingerprint(resource.Spec, configFingerprint)
	if err != nil {
		return ctrl.Result{}, err
	}
	runID := preflight.CurrentRunID()
	if resource.Status.Phase == preflight.PhaseSucceeded &&
		resource.Status.InputFingerprint == fingerprint &&
		resource.Status.RunID == runID &&
		resource.Status.ObservedGeneration == resource.Generation &&
		resource.Status.ObservedTargetGeneration == resource.Spec.TargetGeneration {
		return ctrl.Result{}, nil
	}
	current, err := r.targetIsCurrent(ctx, resource.Spec)
	if err != nil {
		return ctrl.Result{}, err
	}
	if !current {
		return ctrl.Result{}, nil
	}

	key := req.NamespacedName
	workerCtx, cancel := context.WithTimeout(r.workerContext(), r.Config.Timeout)
	r.mu.Lock()
	if r.inFlight == nil {
		r.inFlight = make(map[types.NamespacedName]activePreflightRun)
	}
	if active, ok := r.inFlight[key]; ok && active.fingerprint == fingerprint {
		r.mu.Unlock()
		cancel()
		return ctrl.Result{RequeueAfter: r.Config.RetryInterval}, nil
	} else if ok {
		// Do not overlap runs for the same resource when its inputs change.
		active.cancel()
		r.mu.Unlock()
		cancel()
		return ctrl.Result{RequeueAfter: 5 * time.Second}, nil
	}
	r.inFlight[key] = activePreflightRun{fingerprint: fingerprint, cancel: cancel}
	r.mu.Unlock()

	attempt := preflightAttempt{fingerprint: fingerprint, runID: runID, id: uuid.NewString()}
	pending := resource.Spec.Policy.PendingChecks()
	updated, err := r.writeStatus(ctx, key, resource.UID, attempt, preflight.PhaseRunning, pending)
	if err != nil {
		r.finishRun(key, fingerprint)
		return ctrl.Result{}, err
	}
	if !updated {
		r.finishRun(key, fingerprint)
		return ctrl.Result{}, nil
	}

	spec := resource.Spec
	go r.run(workerCtx, key, resource.UID, spec, attempt)
	log.Info("started preflight", "resource", req.NamespacedName, "target", spec.Target.Name, "targetUID", spec.Target.UID)
	return ctrl.Result{RequeueAfter: r.Config.RetryInterval}, nil
}

func (r *PreflightResourceReconciler) run(ctx context.Context, key types.NamespacedName, uid types.UID, spec preflight.PreflightResourceSpec, attempt preflightAttempt) {
	defer r.finishRun(key, attempt.fingerprint)
	checks := spec.Policy.Apply(r.Runner.Run(ctx, spec.AccountID))
	phase := phaseFor(checks)
	if err := r.workerContext().Err(); err != nil {
		return
	}
	updated, err := r.writeStatus(r.workerContext(), key, uid, attempt, phase, checks)
	if err != nil {
		logf.Log.Error(err, "failed to persist preflight status", "resource", key)
		return
	}
	if !updated {
		logf.Log.Info("discarded stale preflight result", "resource", key, "attemptID", attempt.id)
	}
}

func (r *PreflightResourceReconciler) writeStatus(ctx context.Context, key types.NamespacedName, uid types.UID, attempt preflightAttempt, phase preflight.Phase, checks []preflight.CheckStatus) (bool, error) {
	updated := false
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		reader := r.APIReader
		if reader == nil {
			reader = r.Client
		}
		var latest preflight.PreflightResource
		if err := reader.Get(ctx, key, &latest); err != nil {
			return client.IgnoreNotFound(err)
		}
		if latest.UID != uid || latest.DeletionTimestamp != nil && !latest.DeletionTimestamp.IsZero() {
			return nil
		}
		// On every retry, check that a completion still owns the Running status.
		if phase != preflight.PhaseRunning &&
			(latest.Status.Phase != preflight.PhaseRunning ||
				latest.Status.RunID != attempt.runID ||
				latest.Status.AttemptID != attempt.id ||
				latest.Status.ObservedGeneration != latest.Generation) {
			return nil
		}
		liveFingerprint, err := inputFingerprint(latest.Spec, r.Config.Fingerprint())
		if err != nil {
			return err
		}
		if liveFingerprint != attempt.fingerprint ||
			latest.Spec.ConfigurationFingerprint != "" &&
				latest.Spec.ConfigurationFingerprint != r.Config.Fingerprint() {
			return nil
		}
		current, err := r.targetIsCurrent(ctx, latest.Spec)
		if err != nil {
			return err
		}
		if !current {
			return nil
		}
		now := metav1.NewTime(time.Now().UTC())
		latest.Status.Phase = phase
		latest.Status.InputFingerprint = attempt.fingerprint
		latest.Status.RunID = attempt.runID
		latest.Status.AttemptID = attempt.id
		latest.Status.Checks = append([]preflight.CheckStatus(nil), checks...)
		latest.Status.LastRunTime = &now
		latest.Status.ObservedGeneration = latest.Generation
		latest.Status.ObservedTargetGeneration = latest.Spec.TargetGeneration
		latest.Status.ObservedConfigurationFingerprint = r.Config.Fingerprint()
		if err := r.Status().Update(ctx, &latest); err != nil {
			return err
		}
		updated = true
		return nil
	})
	return updated, err
}

func (r *PreflightResourceReconciler) targetIsCurrent(ctx context.Context, spec preflight.PreflightResourceSpec) (bool, error) {
	if spec.Target.Kind != "Cluster" || spec.Target.APIVersion != seaplanev1alpha1.SchemeGroupVersion.String() ||
		spec.Target.Namespace == "" || spec.Target.Name == "" || spec.Target.UID == "" {
		return false, fmt.Errorf("preflight target reference is invalid")
	}
	reader := r.APIReader
	if reader == nil {
		reader = r.Client
	}
	var cluster seaplanev1alpha1.Cluster
	err := reader.Get(ctx, types.NamespacedName{Namespace: spec.Target.Namespace, Name: spec.Target.Name}, &cluster)
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	accountID := cluster.Spec.AccountID
	labelAccountID := cluster.Labels[accountIDLabel]
	if accountID == "" {
		accountID = labelAccountID
	}
	return cluster.UID == spec.Target.UID &&
		cluster.Generation == spec.TargetGeneration &&
		accountID == spec.AccountID &&
		(labelAccountID == "" || labelAccountID == accountID) &&
		cluster.Namespace == accountNSPrefix+accountID &&
		cluster.DeletionTimestamp.IsZero(), nil
}

func (r *PreflightResourceReconciler) workerContext() context.Context {
	if r.WorkerContext != nil {
		return r.WorkerContext
	}
	return context.Background()
}

func (r *PreflightResourceReconciler) finishRun(key types.NamespacedName, fingerprint string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	active, ok := r.inFlight[key]
	if ok && active.fingerprint == fingerprint {
		active.cancel()
		delete(r.inFlight, key)
	}
}

func (r *PreflightResourceReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		WithOptions(controller.Options{MaxConcurrentReconciles: r.MaxConcurrentReconciles}).
		For(&preflight.PreflightResource{}, builder.WithPredicates(predicate.GenerationChangedPredicate{})).
		Named("preflight").
		Complete(r)
}

func inputFingerprint(spec preflight.PreflightResourceSpec, configFingerprint string) (string, error) {
	content, err := json.Marshal(struct {
		Target            preflight.TargetReference
		TargetGeneration  int64
		AccountID         string
		Policy            preflight.Policy
		ConfigFingerprint string
	}{spec.Target, spec.TargetGeneration, spec.AccountID, spec.Policy, configFingerprint})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(content)
	return fmt.Sprintf("%x", sum), nil
}

func phaseFor(checks []preflight.CheckStatus) preflight.Phase {
	allSucceeded := len(checks) > 0
	hasFailure := false
	for _, check := range checks {
		switch check.Status {
		case metav1.ConditionFalse:
			hasFailure = true
			allSucceeded = false
		case metav1.ConditionTrue:
		default:
			allSucceeded = false
		}
	}
	if hasFailure {
		return preflight.PhaseFailed
	}
	if allSucceeded {
		return preflight.PhaseSucceeded
	}
	return preflight.PhaseRetrying
}
