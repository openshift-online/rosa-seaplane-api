package upgradelab

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apiDB "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/featuregate"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

type startupManager struct {
	manager.Manager
	runnable manager.Runnable
	err      error
	stop     chan error
}

func (m *startupManager) Add(runnable manager.Runnable) error {
	m.runnable = runnable
	return nil
}

func (m *startupManager) Start(ctx context.Context) error {
	if m.err != nil {
		return m.err
	}
	if err := m.runnable.Start(ctx); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-m.stop:
		return err
	}
}

func TestLabRunWaitsForManagerStartup(t *testing.T) {
	startup, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	failure := errors.New("manager startup failed")
	for _, managerError := range []error{failure, nil} {
		run := &labRun{manager: &startupManager{err: managerError}}
		err := run.start(t.Context(), startup, make(chan runFailure, 1))
		run.cancel()
		<-run.done
		if !errors.Is(err, managerError) {
			t.Fatalf("run.start returned %v, want %v", err, managerError)
		}
	}
}

func TestFailedLabRunCannotReplaceActiveRun(t *testing.T) {
	host := &labHost{}
	current := &labRun{ctx: t.Context(), activate: make(chan struct{})}
	if !host.publish(current) {
		t.Fatal("could not publish a healthy lab")
	}
	stop := make(chan error)
	next := &labRun{manager: &startupManager{stop: stop}}
	failures := make(chan runFailure, 1)
	if err := next.start(t.Context(), t.Context(), failures); err != nil {
		t.Fatal(err)
	}
	// The manager got past startup but failed before reset could publish it.
	stop <- errors.New("manager failed after becoming ready")
	<-next.done
	if host.publish(next) || host.active.Load() != current || len(failures) != 0 {
		t.Fatal("failed run replaced the current lab")
	}
}

func TestLabAccountCanUseUpgradeControls(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db := fake.NewClientBuilder().WithScheme(scheme).Build()
	if err := seedAccount(ctx, db); err != nil {
		t.Fatal(err)
	}
	gates, err := featuregate.NewResolver(apiDB.NewClientFrom(db, slog.Default())).Resolve(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ClusterUpgradeVersionPin", "DisableAutomaticUpgrades", "PrivateUpgradeChannels"} {
		if !gates.IsGateGranted(name) {
			t.Errorf("the lab account lacks %s", name)
		}
	}
}
