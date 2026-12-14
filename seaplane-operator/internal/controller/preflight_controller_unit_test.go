package controller

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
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

func preflightTestRoleConfig() seaplanecommon.InstallerRoleConfig {
	return seaplanecommon.InstallerRoleConfig{
		FormatVersion: 1, EnvironmentID: "ephemeral-test",
		JumpRoleARN:               "arn:aws:iam::123456789012:role/installer-jump",
		InstallerManagedPolicyARN: seaplanecommon.InstallerManagedPolicyARN,
		TrustTemplateVersion:      seaplanecommon.TrustTemplateVersion,
		AccountAccess: seaplanecommon.AccountAccessConfig{
			TableARN:    "arn:aws:dynamodb:us-east-1:123456789012:table/test-account-access",
			TableRegion: "us-east-1",
		},
	}
}

func newPreflightTestObjects(t *testing.T) (*preflight.PreflightResource, *preflight.Runner, *mocks.MockAssociationReader, *mocks.MockRoleAssumer, client.Client) {
	t.Helper()
	roleConfig := preflightTestRoleConfig()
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
	runner, err := preflight.NewRunner(roleConfig, assumer)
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
			Namespace: cluster.Namespace, Name: cluster.Name,
			UID: types.UID("preflight-uid"), Generation: 1,
			Labels: map[string]string{clusterUIDLabel: string(cluster.UID)},
		},
		Spec: preflight.PreflightResourceSpec{
			Target: preflight.TargetReference{
				APIVersion: seaplanev1alpha1.SchemeGroupVersion.String(), Kind: "Cluster",
				Namespace: cluster.Namespace, Name: cluster.Name, UID: cluster.UID,
			},
			TargetGeneration: cluster.Generation, AccountID: preflightTestAccountID,
			Association: preflight.AssociationSnapshot{
				ReadStatus:  metav1.ConditionTrue,
				Association: association,
			},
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
	cluster.Status.Preflight = &seaplanev1alpha1.PreflightStatus{
		InitialAdmissionGranted: true,
	}

	checkedAt := metav1.NewTime(time.Date(2026, time.December, 8, 15, 23, 53, 0, time.UTC))
	fingerprint, err := inputFingerprint(resource.Spec, resource.Spec.ConfigurationFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	resource.Status = preflight.PreflightResourceStatus{
		Phase: preflight.PhaseFailed,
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
		LastRunTime:                      &checkedAt,
		InputFingerprint:                 fingerprint,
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
	if got.Status.Preflight.Condition.Type != "Preflight" ||
		got.Status.Preflight.Condition.Status != metav1.ConditionFalse ||
		got.Status.Preflight.Condition.Reason != "ChecksFailed" ||
		!got.Status.Preflight.InitialAdmissionGranted ||
		len(got.Status.Preflight.Checks) != 2 ||
		got.Status.Preflight.Checks[1].Reason != "AssumeRoleDenied" ||
		got.Status.Preflight.Checks[1].Result != metav1.ConditionFalse {
		t.Fatalf("unexpected Cluster preflight status: %+v", got.Status.Preflight)
	}
	projected, err := json.Marshal(got.Status.Preflight)
	if err != nil {
		t.Fatal(err)
	}
	for _, internalField := range []string{"lastRunTime", "lastCheckTime", "phase"} {
		if strings.Contains(string(projected), internalField) {
			t.Fatalf("internal field %q leaked into Cluster preflight status: %s", internalField, projected)
		}
	}
}

func TestClusterHasSubmittedApplyDesires(t *testing.T) {
	for _, phase := range []seaplanev1alpha1.ClusterPhase{
		seaplanev1alpha1.ClusterPhaseProvisioning,
		seaplanev1alpha1.ClusterPhaseReady,
	} {
		cluster := &seaplanev1alpha1.Cluster{Status: seaplanev1alpha1.ClusterStatus{Phase: phase}}
		if !clusterHasSubmittedApplyDesires(cluster) {
			t.Errorf("phase %s should indicate prior ApplyDesire submission", phase)
		}
	}

	waiting := &seaplanev1alpha1.Cluster{
		Status: seaplanev1alpha1.ClusterStatus{Phase: seaplanev1alpha1.ClusterPhaseWaitingForPlacement},
	}
	if clusterHasSubmittedApplyDesires(waiting) {
		t.Fatal("WaitingForPlacement should not indicate prior ApplyDesire submission")
	}

	synced := &seaplanev1alpha1.Cluster{
		Status: seaplanev1alpha1.ClusterStatus{Conditions: []metav1.Condition{{
			Type: "Synced", Status: metav1.ConditionFalse, Reason: "AwaitingSync",
		}}},
	}
	if !clusterHasSubmittedApplyDesires(synced) {
		t.Fatal("an existing Synced condition should indicate prior ApplyDesire submission")
	}
}

func TestClusterAccountIDValidation(t *testing.T) {
	accountID := preflightTestAccountID
	base := seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: accountNamespace(accountID),
			Labels:    map[string]string{accountIDLabel: accountID},
		},
		Spec: seaplanev1alpha1.ClusterSpec{AccountID: accountID},
	}
	tests := []struct {
		name      string
		cluster   seaplanev1alpha1.Cluster
		want      string
		wantError bool
	}{
		{name: "spec and label agree", cluster: base, want: accountID},
		{
			name: "falls back to label",
			cluster: func() seaplanev1alpha1.Cluster {
				cluster := base.DeepCopy()
				cluster.Spec.AccountID = ""
				return *cluster
			}(),
			want: accountID,
		},
		{
			name: "spec and label conflict",
			cluster: func() seaplanev1alpha1.Cluster {
				cluster := base.DeepCopy()
				cluster.Labels[accountIDLabel] = "444444444444"
				return *cluster
			}(),
			wantError: true,
		},
		{
			name: "account id has wrong length",
			cluster: func() seaplanev1alpha1.Cluster {
				cluster := base.DeepCopy()
				cluster.Spec.AccountID = "123"
				cluster.Labels = nil
				return *cluster
			}(),
			wantError: true,
		},
		{
			name: "account id is not numeric",
			cluster: func() seaplanev1alpha1.Cluster {
				cluster := base.DeepCopy()
				cluster.Spec.AccountID = "12345678901x"
				cluster.Labels = nil
				return *cluster
			}(),
			wantError: true,
		},
		{
			name: "namespace mismatch",
			cluster: func() seaplanev1alpha1.Cluster {
				cluster := base.DeepCopy()
				cluster.Namespace = "account-444444444444"
				return *cluster
			}(),
			wantError: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := clusterAccountID(&tc.cluster)
			if (err != nil) != tc.wantError {
				t.Fatalf("clusterAccountID() error = %v, wantError %t", err, tc.wantError)
			}
			if err == nil && got != tc.want {
				t.Fatalf("clusterAccountID() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPendingPublicPreflightChecks(t *testing.T) {
	tests := []struct {
		name   string
		policy preflight.Policy
		want   []string
	}{
		{
			name: "default policy",
			want: []string{preflight.CheckInstallerRoleAssociation, preflight.CheckAssumeInstallerRole},
		},
		{
			name: "configured policy",
			policy: preflight.Policy{Checks: []preflight.CheckPolicy{
				{Name: "CustomCheck", GateMode: preflight.GateModeObserve},
			}},
			want: []string{"CustomCheck"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			checks := pendingPublicPreflightChecks(tc.policy)
			if len(checks) != len(tc.want) {
				t.Fatalf("pending checks = %+v, want names %v", checks, tc.want)
			}
			for i, check := range checks {
				if check.Name != tc.want[i] || check.Result != metav1.ConditionUnknown ||
					check.Reason != "PreflightPending" || check.Message == "" {
					t.Errorf("pending check %d = %+v", i, check)
				}
			}
		})
	}
}

func TestRequiresInitialPreflightGateOnlyBeforeAdmission(t *testing.T) {
	tests := []struct {
		name    string
		cluster *seaplanev1alpha1.Cluster
		want    bool
	}{
		{
			name: "not yet admitted",
			cluster: &seaplanev1alpha1.Cluster{
				Status: seaplanev1alpha1.ClusterStatus{Phase: seaplanev1alpha1.ClusterPhaseWaitingForPlacement},
			},
			want: true,
		},
		{
			name: "marker set",
			cluster: &seaplanev1alpha1.Cluster{
				Status: seaplanev1alpha1.ClusterStatus{
					Phase: seaplanev1alpha1.ClusterPhaseWaitingForPlacement,
					Preflight: &seaplanev1alpha1.PreflightStatus{
						InitialAdmissionGranted: true,
					},
				},
			},
			want: false,
		},
		{
			name: "legacy Cluster already provisioning",
			cluster: &seaplanev1alpha1.Cluster{
				Status: seaplanev1alpha1.ClusterStatus{Phase: seaplanev1alpha1.ClusterPhaseProvisioning},
			},
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := requiresInitialPreflightGate(tt.cluster); got != tt.want {
				t.Fatalf("requiresInitialPreflightGate() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestClusterPreflightCanBeTemporarilyDisabled(t *testing.T) {
	reconciler := &ClusterReconciler{DisablePreflight: true}
	cluster := &seaplanev1alpha1.Cluster{}

	if err := reconciler.reconcilePreflight(t.Context(), cluster); err != nil {
		t.Fatalf("reconcilePreflight() with feature disabled: %v", err)
	}
	admitted, err := reconciler.admitInitialPreflight(t.Context(), cluster)
	if err != nil || !admitted {
		t.Fatalf("admitInitialPreflight() = (%t, %v), want admitted without checks", admitted, err)
	}
	if cluster.Status.Preflight != nil {
		t.Fatalf("disabled preflight mutated Cluster status: %+v", cluster.Status.Preflight)
	}
}

func TestMarkInitialPreflightAdmissionGrantedPersists(t *testing.T) {
	resource, _, _, _, c := newPreflightTestObjects(t)
	var cluster seaplanev1alpha1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{
		Namespace: resource.Spec.Target.Namespace,
		Name:      resource.Spec.Target.Name,
	}, &cluster); err != nil {
		t.Fatal(err)
	}
	cluster.Status.Preflight = &seaplanev1alpha1.PreflightStatus{
		Condition: metav1.Condition{Type: "Preflight", Status: metav1.ConditionTrue, Reason: "ChecksPassed"},
	}

	reconciler := &ClusterReconciler{Client: c}
	if err := reconciler.markInitialPreflightAdmissionGranted(context.Background(), &cluster); err != nil {
		t.Fatalf("markInitialPreflightAdmissionGranted(): %v", err)
	}

	var got seaplanev1alpha1.Cluster
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(&cluster), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.Preflight == nil || !got.Status.Preflight.InitialAdmissionGranted {
		t.Fatal("initial-admission marker was not persisted")
	}
}

func TestEnsurePreflightResourceUsesClusterName(t *testing.T) {
	resource, _, store, _, c := newPreflightTestObjects(t)
	var cluster seaplanev1alpha1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{
		Namespace: resource.Spec.Target.Namespace,
		Name:      resource.Spec.Target.Name,
	}, &cluster); err != nil {
		t.Fatal(err)
	}

	reconciler := &ClusterReconciler{
		Client:                     c,
		PreflightPolicy:            preflight.DefaultPolicy(),
		PreflightConfigFingerprint: resource.Spec.ConfigurationFingerprint,
		PreflightAssociationStore:  store,
	}
	if err := reconciler.ensurePreflightResource(context.Background(), &cluster); err != nil {
		t.Fatalf("ensurePreflightResource(): %v", err)
	}

	var got preflight.PreflightResource
	if err := c.Get(context.Background(), types.NamespacedName{
		Namespace: cluster.Namespace,
		Name:      cluster.Name,
	}, &got); err != nil {
		t.Fatal(err)
	}
	if got.Spec.Target.UID != cluster.UID {
		t.Fatalf("target UID = %q, want %q", got.Spec.Target.UID, cluster.UID)
	}
	if got.Spec.Association.ReadStatus != metav1.ConditionTrue ||
		got.Spec.Association.Association.AssignmentID == "" {
		t.Fatalf("resolved association snapshot missing from child spec: %+v", got.Spec.Association)
	}
	if got.Labels[clusterUIDLabel] != string(cluster.UID) {
		t.Fatalf("cluster UID label = %q, want %q", got.Labels[clusterUIDLabel], cluster.UID)
	}
}

func TestClusterFinalizerDeletesPreflightResourcesByClusterUID(t *testing.T) {
	resource, _, _, _, c := newPreflightTestObjects(t)
	clusterUID := string(resource.Spec.Target.UID)
	legacyChild := &preflight.PreflightResource{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: resource.Namespace,
			Name:      "preflight-legacy-name",
			Labels:    map[string]string{clusterUIDLabel: clusterUID},
		},
	}
	if err := c.Create(context.Background(), legacyChild); err != nil {
		t.Fatalf("create legacy PreflightResource: %v", err)
	}

	var cluster seaplanev1alpha1.Cluster
	if err := c.Get(context.Background(), types.NamespacedName{
		Namespace: resource.Namespace,
		Name:      resource.Spec.Target.Name,
	}, &cluster); err != nil {
		t.Fatal(err)
	}
	reconciler := &ClusterReconciler{Client: c}
	result, err := reconciler.cleanupAndRemoveFinalizer(context.Background(), &cluster)
	if err != nil {
		t.Fatalf("cleanupAndRemoveFinalizer(): %v", err)
	}
	if result.RequeueAfter != 5*time.Second {
		t.Fatalf("RequeueAfter = %s, want 5s while child deletion settles", result.RequeueAfter)
	}

	var remaining preflight.PreflightResourceList
	if err := c.List(context.Background(), &remaining, client.MatchingLabels{clusterUIDLabel: clusterUID}); err != nil {
		t.Fatal(err)
	}
	if len(remaining.Items) != 0 {
		t.Fatalf("found %d PreflightResources after cleanup, want none", len(remaining.Items))
	}
}

func TestPreflightCheckResultsEqualIgnoresInternalTimestamps(t *testing.T) {
	checkedAt := metav1.NewTime(time.Date(2026, time.December, 8, 15, 23, 53, 0, time.UTC))
	oldChecks := []preflight.CheckStatus{{
		Name: preflight.CheckAssumeInstallerRole, Status: metav1.ConditionTrue,
		Reason: "RoleAssumable", Message: "The installer role can be assumed",
		LastCheckTime: checkedAt,
	}}
	newChecks := append([]preflight.CheckStatus(nil), oldChecks...)
	newChecks[0].LastCheckTime = metav1.NewTime(checkedAt.Add(time.Minute))
	if !preflightCheckResultsEqual(oldChecks, newChecks) {
		t.Fatal("timestamp-only change should not enqueue the Cluster owner")
	}

	newChecks[0].Reason = "AssumeRoleDenied"
	if preflightCheckResultsEqual(oldChecks, newChecks) {
		t.Fatal("a changed check result should enqueue the Cluster owner")
	}
}

func TestClusterGateRequiresEveryBlockingPreflightCheck(t *testing.T) {
	resource, _, _, _, client := newPreflightTestObjects(t)
	for i := range resource.Spec.Policy.Checks {
		resource.Spec.Policy.Checks[i].GateMode = preflight.GateModeBlock
	}
	if err := client.Update(context.Background(), resource); err != nil {
		t.Fatalf("configure blocking policy: %v", err)
	}
	cluster := &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace:  resource.Spec.Target.Namespace,
			Name:       resource.Spec.Target.Name,
			UID:        resource.Spec.Target.UID,
			Generation: resource.Spec.TargetGeneration,
		},
	}
	reconciler := &ClusterReconciler{Client: client}

	fingerprint, err := inputFingerprint(resource.Spec, resource.Spec.ConfigurationFingerprint)
	if err != nil {
		t.Fatal(err)
	}
	resource.Status.InputFingerprint = fingerprint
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
	if !passed {
		t.Fatal("a current successful result should remain valid after operator restart")
	}
	if got := clusterPreflightStatus(resource, cluster); got.Condition.Status != metav1.ConditionTrue {
		t.Fatalf("status from a prior process should project True, got %s", got.Condition.Status)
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
	var running preflight.PreflightResource
	if err := client.Get(context.Background(), request, &running); err != nil {
		t.Fatal(err)
	}
	if running.Status.LastRunTime != nil {
		t.Fatalf("LastRunTime set before completion: %v", running.Status.LastRunTime)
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
	if got.Status.LastRunTime == nil {
		t.Fatal("LastRunTime was not set on completion")
	}
	if got.Status.RunID != preflight.CurrentRunID() {
		t.Fatalf("persisted run ID = %q, want %q", got.Status.RunID, preflight.CurrentRunID())
	}
}

func TestPreflightReconcilerReusesSuccessfulSnapshotAfterRestart(t *testing.T) {
	resource, runner, _, _, c := newPreflightTestObjects(t)
	cfg := preflight.Config{
		InstallerRole: testRoleConfig(t),
		Timeout:       5 * time.Second,
		RetryInterval: time.Minute,
	}
	fingerprint, err := inputFingerprint(resource.Spec, cfg.Fingerprint())
	if err != nil {
		t.Fatal(err)
	}
	checkedAt := metav1.Now()
	resource.Status = preflight.PreflightResourceStatus{
		Phase: preflight.PhaseSucceeded,
		Checks: resource.Spec.Policy.Apply([]preflight.CheckStatus{
			{Name: preflight.CheckInstallerRoleAssociation, Status: metav1.ConditionTrue, Reason: "AssociationValid", LastCheckTime: checkedAt},
			{Name: preflight.CheckAssumeInstallerRole, Status: metav1.ConditionTrue, Reason: "RoleAssumable", LastCheckTime: checkedAt},
		}),
		LastRunTime:                      &checkedAt,
		InputFingerprint:                 fingerprint,
		RunID:                            "previous-process",
		AttemptID:                        "completed-attempt",
		ObservedGeneration:               resource.Generation,
		ObservedTargetGeneration:         resource.Spec.TargetGeneration,
		ObservedConfigurationFingerprint: resource.Spec.ConfigurationFingerprint,
	}
	if err := c.Status().Update(context.Background(), resource); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(context.Background(), &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: resource.Spec.Target.Namespace,
			Name:      resource.Spec.Target.Name,
		},
	}); err != nil {
		t.Fatal(err)
	}

	reconciler := &PreflightResourceReconciler{
		Client: c, APIReader: c, Config: cfg, Runner: runner,
	}
	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: client.ObjectKeyFromObject(resource),
	})
	if err != nil {
		t.Fatalf("Reconcile() after restart: %v", err)
	}
	if result != (ctrl.Result{}) {
		t.Fatalf("successful current snapshot should not rerun after restart: %+v", result)
	}

	var got preflight.PreflightResource
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(resource), &got); err != nil {
		t.Fatal(err)
	}
	if got.Status.RunID != "previous-process" || got.Status.AttemptID != "completed-attempt" {
		t.Fatalf("successful result was rerun after restart: %+v", got.Status)
	}
}

func TestPreflightReconcilerUsesChildSnapshotWithoutTargetRead(t *testing.T) {
	resource, runner, _, assumer, c := newPreflightTestObjects(t)
	target := &seaplanev1alpha1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: resource.Spec.Target.Namespace,
			Name:      resource.Spec.Target.Name,
		},
	}
	if err := c.Delete(context.Background(), target); err != nil {
		t.Fatal(err)
	}
	assumer.EXPECT().AssumeInstallerRole(gomock.Any(), gomock.Any(), preflightTestAccountID).Return(nil)

	r := &PreflightResourceReconciler{
		Client: c, APIReader: c, Runner: runner,
		Config: preflight.Config{
			InstallerRole: testRoleConfig(t), Timeout: 5 * time.Second, RetryInterval: time.Minute,
		},
		WorkerContext: context.Background(),
	}
	request := types.NamespacedName{Namespace: resource.Namespace, Name: resource.Name}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: request}); err != nil {
		t.Fatalf("Reconcile() without target object: %v", err)
	}
	waitForPreflightPhase(t, c, request, preflight.PhaseSucceeded)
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

func TestValidatePreflightTargetSnapshot(t *testing.T) {
	resource, _, _, _, _ := newPreflightTestObjects(t)
	valid := resource.Spec
	if err := validatePreflightTargetSnapshot(valid); err != nil {
		t.Fatalf("valid target rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*preflight.PreflightResourceSpec)
		want   string
	}{
		{name: "wrong kind", mutate: func(spec *preflight.PreflightResourceSpec) { spec.Target.Kind = "NodePool" }, want: "target reference"},
		{name: "wrong API version", mutate: func(spec *preflight.PreflightResourceSpec) { spec.Target.APIVersion = "other/v1" }, want: "target reference"},
		{name: "missing namespace", mutate: func(spec *preflight.PreflightResourceSpec) { spec.Target.Namespace = "" }, want: "target reference"},
		{name: "missing name", mutate: func(spec *preflight.PreflightResourceSpec) { spec.Target.Name = "" }, want: "target reference"},
		{name: "missing UID", mutate: func(spec *preflight.PreflightResourceSpec) { spec.Target.UID = "" }, want: "target reference"},
		{name: "missing account", mutate: func(spec *preflight.PreflightResourceSpec) { spec.AccountID = "" }, want: "target namespace"},
		{name: "account namespace mismatch", mutate: func(spec *preflight.PreflightResourceSpec) { spec.Target.Namespace = "account-444444444444" }, want: "target namespace"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := valid
			tc.mutate(&spec)
			if err := validatePreflightTargetSnapshot(spec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("validatePreflightTargetSnapshot() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestPreflightPhaseForResults(t *testing.T) {
	for _, tc := range []struct {
		name   string
		checks []preflight.CheckStatus
		want   preflight.Phase
	}{
		{name: "empty results retry", want: preflight.PhaseRetrying},
		{name: "all passed", checks: []preflight.CheckStatus{{Status: metav1.ConditionTrue}}, want: preflight.PhaseSucceeded},
		{name: "one failed", checks: []preflight.CheckStatus{{Status: metav1.ConditionTrue}, {Status: metav1.ConditionFalse}}, want: preflight.PhaseFailed},
		{name: "pending", checks: []preflight.CheckStatus{{Status: metav1.ConditionUnknown}}, want: preflight.PhaseRetrying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := phaseFor(tc.checks); got != tc.want {
				t.Fatalf("phaseFor() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestPreflightReconcileRejectsInvalidInputs(t *testing.T) {
	for _, tc := range []struct {
		name       string
		config     bool
		nilRunner  bool
		mutateSpec func(*preflight.PreflightResourceSpec)
		want       string
	}{
		{name: "invalid config", config: true, want: "validate preflight configuration"},
		{name: "duplicate policy", mutateSpec: func(spec *preflight.PreflightResourceSpec) {
			spec.Policy.Checks = append(spec.Policy.Checks, spec.Policy.Checks[0])
		}, want: "validate preflight check policy"},
		{name: "fingerprint mismatch", mutateSpec: func(spec *preflight.PreflightResourceSpec) {
			spec.ConfigurationFingerprint = "stale-fingerprint"
		}, want: "fingerprint"},
		{name: "missing runner", nilRunner: true, want: "runner is required"},
		{name: "invalid target reference", mutateSpec: func(spec *preflight.PreflightResourceSpec) {
			spec.Target.Kind = "NodePool"
		}, want: "target reference"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resource, runner, _, _, c := newPreflightTestObjects(t)
			if tc.mutateSpec != nil {
				tc.mutateSpec(&resource.Spec)
				if err := c.Update(t.Context(), resource); err != nil {
					t.Fatal(err)
				}
			}
			cfg := preflight.Config{
				InstallerRole: testRoleConfig(t), Timeout: 5 * time.Second, RetryInterval: time.Minute,
			}
			if tc.config {
				cfg = preflight.Config{}
			}
			var configuredRunner PreflightRunner = runner
			if tc.nilRunner {
				configuredRunner = nil
			}
			reconciler := &PreflightResourceReconciler{
				Client: c, APIReader: c, Config: cfg, Runner: configuredRunner,
			}
			_, err := reconciler.Reconcile(t.Context(), ctrl.Request{
				NamespacedName: client.ObjectKeyFromObject(resource),
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Reconcile() error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestPreflightReconcileIgnoresMissingAndDeletingResources(t *testing.T) {
	resource, runner, _, _, c := newPreflightTestObjects(t)
	cfg := preflight.Config{
		InstallerRole: testRoleConfig(t), Timeout: 5 * time.Second, RetryInterval: time.Minute,
	}
	reconciler := &PreflightResourceReconciler{Client: c, Config: cfg, Runner: runner}
	request := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(resource)}

	if result, err := reconciler.Reconcile(t.Context(), ctrl.Request{
		NamespacedName: types.NamespacedName{Namespace: resource.Namespace, Name: "missing"},
	}); err != nil || result != (ctrl.Result{}) {
		t.Fatalf("missing resource Reconcile() = (%+v, %v), want zero result and nil error", result, err)
	}

	resource.Finalizers = []string{"hold-for-test"}
	if err := c.Update(t.Context(), resource); err != nil {
		t.Fatal(err)
	}
	if err := c.Delete(t.Context(), resource); err != nil {
		t.Fatal(err)
	}
	if result, err := reconciler.Reconcile(t.Context(), request); err != nil || result != (ctrl.Result{}) {
		t.Fatalf("deleting resource Reconcile() = (%+v, %v), want zero result and nil error", result, err)
	}
}

func TestPreflightWorkerContextAndPhaseHelpers(t *testing.T) {
	plain := &PreflightResourceReconciler{}
	if plain.workerContext().Err() != nil {
		t.Fatal("default worker context should not be canceled")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	configured := &PreflightResourceReconciler{WorkerContext: ctx}
	if configured.workerContext() != ctx {
		t.Fatal("workerContext() did not return the configured context")
	}
}

type fixedPreflightRunner []preflight.CheckStatus

func (r fixedPreflightRunner) Run(context.Context, string, preflight.AssociationSnapshot) []preflight.CheckStatus {
	return []preflight.CheckStatus(r)
}

func TestPreflightRunHandlesCanceledAndStaleWorkers(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cancel   bool
		staleUID bool
		writeErr bool
	}{
		{name: "canceled worker", cancel: true},
		{name: "superseded resource UID", staleUID: true},
		{name: "status read failure", writeErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resource, _, _, _, c := newPreflightTestObjects(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			fingerprint, err := inputFingerprint(
				resource.Spec,
				(preflight.Config{InstallerRole: testRoleConfig(t)}).Fingerprint(),
			)
			if err != nil {
				t.Fatal(err)
			}
			r := &PreflightResourceReconciler{
				Client: c, Runner: fixedPreflightRunner{{Name: "check", Status: metav1.ConditionTrue}},
				WorkerContext: ctx,
			}
			if tc.writeErr {
				r.Client = &getFailureClient{Client: c, err: errors.New("status read failed")}
			}
			uid := resource.UID
			if tc.staleUID {
				uid = types.UID("successor-resource")
			}
			r.run(ctx, client.ObjectKeyFromObject(resource), uid, resource.Spec, preflightAttempt{
				fingerprint: fingerprint, runID: "test-run", id: "test-attempt",
			})

			var got preflight.PreflightResource
			if err := c.Get(context.Background(), client.ObjectKeyFromObject(resource), &got); err != nil {
				t.Fatal(err)
			}
			if got.Status.Phase != "" {
				t.Fatalf("worker unexpectedly changed status: %+v", got.Status)
			}
		})
	}
}

func testRoleConfig(t *testing.T) *seaplanecommon.InstallerRoleConfig {
	t.Helper()
	cfg := preflightTestRoleConfig()
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	return &cfg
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
