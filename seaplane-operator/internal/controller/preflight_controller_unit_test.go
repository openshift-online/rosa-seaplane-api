package controller

import (
	"context"
	"testing"
	"time"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-common/mocks"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/preflight"
	"go.uber.org/mock/gomock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

const preflightTestAccountID = "123456789012"

func newPreflightTestObjects(t *testing.T) (*preflight.PreflightResource, *preflight.Runner, *mocks.MockAssociationReader, *mocks.MockRoleAssumer, client.Client) {
	t.Helper()
	roleConfig := seaplanecommon.InstallerRoleConfig{
		FormatVersion: 1, EnvironmentID: "ephemeral-test",
		JumpRoleARN:               "arn:aws:iam::123456789012:role/installer-jump",
		InstallerManagedPolicyARN: seaplanecommon.InstallerManagedPolicyARN,
		TrustTemplateVersion:      seaplanecommon.TrustTemplateVersion,
		AccountAccess: seaplanecommon.AccountAccessConfig{
			TableARN:    "arn:aws:dynamodb:us-east-1:123456789012:table/test-account-access",
			TableRegion: "us-east-1",
		},
	}
	_, roleARN, err := seaplanecommon.DeriveRole(preflightTestAccountID, "Example", "/custom/")
	if err != nil {
		t.Fatal(err)
	}
	association := seaplanecommon.Association{
		AssignmentID: "550e8400-e29b-41d4-a716-446655440000", ResourceVersion: "550e8400-e29b-41d4-a716-446655440001",
		AccountID: preflightTestAccountID, EnvironmentID: roleConfig.EnvironmentID,
		Prefix: "Example", Path: "/custom/", InstallerRoleARN: roleARN,
		ConfigurationRevision: seaplanecommon.ConfigurationRevision(roleConfig),
	}
	ctrl := gomock.NewController(t)
	store := mocks.NewMockAssociationReader(ctrl)
	assumer := mocks.NewMockRoleAssumer(ctrl)
	runner, err := preflight.NewRunner(roleConfig, store, assumer)
	if err != nil {
		t.Fatal(err)
	}

	scheme := runtime.NewScheme()
	if err := seaplanev1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := preflight.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cluster := &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: "account-" + preflightTestAccountID, Name: "test-cluster",
			UID: types.UID("cluster-uid"), Generation: 3,
			Labels: map[string]string{seaplanev1alpha1.AccountIDLabel: preflightTestAccountID},
		},
		Spec: seaplanev1alpha1.ClusterSpec{AccountID: preflightTestAccountID},
	}
	resource := &preflight.PreflightResource{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cluster.Namespace, Name: preflight.ResourceNameForClusterUID(cluster.UID),
			UID: types.UID("preflight-uid"), Generation: 1,
		},
		Spec: preflight.PreflightResourceSpec{
			Target: preflight.TargetReference{
				APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(), Kind: "Cluster",
				Namespace: cluster.Namespace, Name: cluster.Name, UID: cluster.UID,
			},
			TargetGeneration: cluster.Generation, AccountID: preflightTestAccountID,
			ConfigurationFingerprint: seaplanecommon.ConfigurationRevision(roleConfig),
			Policy:                   preflight.DefaultPolicy(),
		},
	}
	testClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster, resource).
		WithStatusSubresource(&seaplanev1alpha1.Cluster{}, &preflight.PreflightResource{}).Build()
	store.EXPECT().Get(gomock.Any(), preflightTestAccountID).Return(association, nil).AnyTimes()
	return resource, runner, store, assumer, testClient
}

func TestClusterStatusProjectsCurrentPreflightResults(t *testing.T) {
	resource, _, _, _, client := newPreflightTestObjects(t)
	var cluster seaplanev1alpha1.Cluster
	if err := client.Get(context.Background(), types.NamespacedName{
		Namespace: resource.Spec.Target.Namespace,
		Name:      resource.Spec.Target.Name,
	}, &cluster); err != nil {
		t.Fatal(err)
	}

	checkedAt := metav1.NewTime(time.Date(2026, time.December, 8, 15, 23, 53, 0, time.UTC))
	resource.Status = preflight.PreflightResourceStatus{
		PreflightStatus: seaplanev1alpha1.PreflightStatus{
			Phase:       preflight.PhaseFailed,
			LastRunTime: &checkedAt,
			Checks: []preflight.CheckStatus{
				{
					Name: preflight.CheckInstallerRoleAssociation, Status: metav1.ConditionTrue,
					Reason: "AssociationValid", Message: "Association is current", LastCheckTime: checkedAt,
				},
				{
					Name: preflight.CheckAssumeInstallerRole, Status: metav1.ConditionFalse,
					Reason: "AssumeRoleDenied", Message: "Role assumption was denied", LastCheckTime: checkedAt,
				},
			},
		},
		InputFingerprint:                 "current-input",
		RunID:                            preflight.CurrentRunID(),
		ObservedGeneration:               resource.Generation,
		ObservedTargetGeneration:         cluster.Generation,
		ObservedConfigurationFingerprint: resource.Spec.ConfigurationFingerprint,
	}
	if err := client.Status().Update(context.Background(), resource); err != nil {
		t.Fatal(err)
	}

	reconciler := &ClusterReconciler{Client: client}
	if err := reconciler.syncPreflightStatus(context.Background(), &cluster); err != nil {
		t.Fatalf("syncPreflightStatus(): %v", err)
	}

	var got seaplanev1alpha1.Cluster
	if err := client.Get(context.Background(), types.NamespacedName{
		Namespace: cluster.Namespace, Name: cluster.Name,
	}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Preflight == nil {
		t.Fatal("Cluster status.preflight was not populated")
	}
	if got.Status.Preflight.Phase != seaplanev1alpha1.PreflightPhaseFailed ||
		len(got.Status.Preflight.Checks) != 2 ||
		got.Status.Preflight.Checks[1].Reason != "AssumeRoleDenied" ||
		!got.Status.Preflight.Checks[1].LastCheckTime.Equal(&checkedAt) ||
		got.Status.Preflight.LastRunTime == nil ||
		!got.Status.Preflight.LastRunTime.Equal(&checkedAt) {
		t.Fatalf("unexpected Cluster preflight status: %+v", got.Status.Preflight)
	}
}

func TestClusterGateRequiresEveryBlockingPreflightCheck(t *testing.T) {
	resource, _, _, _, client := newPreflightTestObjects(t)
	cluster := &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  resource.Spec.Target.Namespace,
			Name:       resource.Spec.Target.Name,
			UID:        resource.Spec.Target.UID,
			Generation: resource.Spec.TargetGeneration,
		},
	}
	reconciler := &ClusterReconciler{Client: client}

	resource.Status.InputFingerprint = "current-input"
	resource.Status.RunID = preflight.CurrentRunID()
	resource.Status.ObservedGeneration = resource.Generation
	resource.Status.ObservedTargetGeneration = cluster.Generation
	resource.Status.ObservedConfigurationFingerprint = "stale-config"
	resource.Status.Checks = resource.Spec.Policy.Apply([]preflight.CheckStatus{
		{Name: preflight.CheckInstallerRoleAssociation, Status: metav1.ConditionTrue},
		{Name: preflight.CheckAssumeInstallerRole, Status: metav1.ConditionFalse},
	})
	if err := client.Status().Update(context.Background(), resource); err != nil {
		t.Fatal(err)
	}
	passed, err := reconciler.blockingPreflightChecksPassed(context.Background(), cluster)
	if err != nil {
		t.Fatal(err)
	}
	if passed {
		t.Fatal("Cluster must wait while the recorded configuration is stale")
	}

	resource.Status.ObservedConfigurationFingerprint = resource.Spec.ConfigurationFingerprint
	if err := client.Status().Update(context.Background(), resource); err != nil {
		t.Fatal(err)
	}
	passed, err = reconciler.blockingPreflightChecksPassed(context.Background(), cluster)
	if err != nil {
		t.Fatal(err)
	}
	if passed {
		t.Fatal("Cluster must wait while a blocking installer-role check has failed")
	}

	resource.Status.Checks[1].Status = metav1.ConditionTrue
	resource.Status.RunID = "prior-operator-process"
	if err := client.Status().Update(context.Background(), resource); err != nil {
		t.Fatal(err)
	}
	passed, err = reconciler.blockingPreflightChecksPassed(context.Background(), cluster)
	if err != nil {
		t.Fatal(err)
	}
	if passed {
		t.Fatal("Cluster must wait for the current operator process to validate it")
	}
	if got := clusterPreflightStatus(resource, cluster); got.Phase != preflight.PhasePending {
		t.Fatalf("status from a prior process must project as Pending, got %s", got.Phase)
	}

	resource.Status.RunID = preflight.CurrentRunID()
	if err := client.Status().Update(context.Background(), resource); err != nil {
		t.Fatal(err)
	}
	passed, err = reconciler.blockingPreflightChecksPassed(context.Background(), cluster)
	if err != nil {
		t.Fatal(err)
	}
	if !passed {
		t.Fatal("Cluster should proceed after all blocking checks pass")
	}
}

func TestPreflightReconcilerRunsAsynchronouslyAndPersistsEachCheck(t *testing.T) {
	resource, runner, _, assumer, client := newPreflightTestObjects(t)
	started := make(chan struct{})
	release := make(chan struct{})
	assumer.EXPECT().AssumeInstallerRole(gomock.Any(), gomock.Any(), preflightTestAccountID).
		DoAndReturn(func(ctx context.Context, _ seaplanecommon.Association, _ string) error {
			close(started)
			select {
			case <-release:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}).Times(1)

	r := &PreflightResourceReconciler{
		Client: client, APIReader: client, Runner: runner,
		Config: preflight.Config{
			InstallerRole: testRoleConfig(t), Timeout: 5 * time.Second, RetryInterval: time.Minute,
		},
		WorkerContext: context.Background(),
	}
	request := types.NamespacedName{Namespace: resource.Namespace, Name: resource.Name}
	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: request})
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter <= 0 {
		t.Fatal("running preflight must schedule a status refresh")
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("preflight did not start asynchronously")
	}

	// Reconciliation returns while the AWS work is still in progress. Re-entry
	// for the same resource must not start a duplicate run.
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: request}); err != nil {
		t.Fatal(err)
	}
	close(release)
	waitForPreflightPhase(t, client, request, preflight.PhaseSucceeded)

	var got preflight.PreflightResource
	if err := client.Get(context.Background(), request, &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Status.Checks) != 2 ||
		got.Status.Checks[0].Name != preflight.CheckInstallerRoleAssociation ||
		got.Status.Checks[0].Status != metav1.ConditionTrue ||
		got.Status.Checks[1].Name != preflight.CheckAssumeInstallerRole ||
		got.Status.Checks[1].Status != metav1.ConditionTrue {
		t.Fatalf("unexpected persisted check statuses: %+v", got.Status.Checks)
	}
	if got.Status.ObservedConfigurationFingerprint != resource.Spec.ConfigurationFingerprint {
		t.Fatalf("observed configuration fingerprint = %q, want %q",
			got.Status.ObservedConfigurationFingerprint, resource.Spec.ConfigurationFingerprint)
	}
	if got.Status.RunID != preflight.CurrentRunID() {
		t.Fatalf("persisted run ID = %q, want %q", got.Status.RunID, preflight.CurrentRunID())
	}
}

func TestPreflightCompletionCannotOverwriteSuccessor(t *testing.T) {
	resource, _, _, _, c := newPreflightTestObjects(t)
	cfg := preflight.Config{InstallerRole: testRoleConfig(t)}
	oldWorker := &PreflightResourceReconciler{Client: c, Config: cfg}
	newWorker := &PreflightResourceReconciler{Client: c, Config: cfg}
	fingerprint, err := inputFingerprint(resource.Spec, cfg.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	old := preflightAttempt{fingerprint: fingerprint, runID: "old-process", id: "old-attempt"}
	next := preflightAttempt{fingerprint: fingerprint, runID: "new-process", id: "new-attempt"}
	key := client.ObjectKeyFromObject(resource)
	write := func(worker *PreflightResourceReconciler, attempt preflightAttempt, phase preflight.Phase, want bool) {
		t.Helper()
		updated, err := worker.writeStatus(t.Context(), key, resource.UID, attempt, phase, nil)
		if err != nil || updated != want {
			t.Fatalf("write %s for %s: updated=%v, err=%v, want updated=%v", phase, attempt.id, updated, err, want)
		}
	}

	write(oldWorker, old, preflight.PhaseRunning, true)
	write(newWorker, next, preflight.PhaseRunning, true)
	write(oldWorker, old, preflight.PhaseFailed, false)
	// Even an attempt with the current process ID must own the Running record.
	write(newWorker, preflightAttempt{fingerprint: fingerprint, runID: next.runID, id: "other-attempt"}, preflight.PhaseFailed, false)
	write(newWorker, next, preflight.PhaseSucceeded, true)
	write(oldWorker, old, preflight.PhaseFailed, false)

	var got preflight.PreflightResource
	if err := c.Get(t.Context(), key, &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Phase != preflight.PhaseSucceeded || got.Status.RunID != next.runID || got.Status.AttemptID != next.id {
		t.Fatalf("unexpected final status: %+v", got.Status)
	}
}

func testRoleConfig(t *testing.T) *seaplanecommon.InstallerRoleConfig {
	t.Helper()
	cfg := &seaplanecommon.InstallerRoleConfig{
		FormatVersion: 1, EnvironmentID: "ephemeral-test",
		JumpRoleARN:               "arn:aws:iam::123456789012:role/installer-jump",
		InstallerManagedPolicyARN: seaplanecommon.InstallerManagedPolicyARN,
		TrustTemplateVersion:      seaplanecommon.TrustTemplateVersion,
		AccountAccess: seaplanecommon.AccountAccessConfig{
			TableARN:    "arn:aws:dynamodb:us-east-1:123456789012:table/test-account-access",
			TableRegion: "us-east-1",
		},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func waitForPreflightPhase(t *testing.T, c clientReader, key types.NamespacedName, want preflight.Phase) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		var current preflight.PreflightResource
		if err := c.Get(context.Background(), key, &current); err == nil && current.Status.Phase == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	var current preflight.PreflightResource
	err := c.Get(context.Background(), key, &current)
	t.Fatalf("preflight phase = %q, want %q (get error %v)", current.Status.Phase, want, err)
}

type clientReader interface {
	Get(context.Context, types.NamespacedName, client.Object, ...client.GetOption) error
}
