package upgradelab

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/go-logr/logr"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apiDB "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/handlers"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo/statusstream"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/preflight"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/render"
	hd "github.com/openshift-online/rosa-seaplane-kube-applier/seaplane-dynamo/dynamodb"
	hypershift "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/manager"
)

const account = "111222333444"
const namespace = "account-" + account
const principal = "arn:aws:iam::" + account + ":user/upgrade-lab"
const managementCluster = "upgrade-lab-mc"
const baseDomain = "upgrade-lab.example.invalid"
const maxFleet = 99

type labManager struct{ manager.Manager }

func (m labManager) GetControllerOptions() config.Controller {
	options := m.Manager.GetControllerOptions()
	// Reset registers the same controllers for fresh storage in this process.
	options.SkipNameValidation = new(true)
	return options
}

// Run starts the loopback-only lab and isolated local storage.
func Run(ctx context.Context, listener net.Listener, engine string, logger *slog.Logger) error {
	// Serve takes ownership of the listener once startup succeeds.
	serving := false
	defer func() {
		if !serving {
			if err := listener.Close(); err != nil {
				logger.Warn("Close lab listener", "error", err)
			}
		}
	}()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	host := &labHost{
		ctx: ctx, address: listener.Addr().String(), engine: engine, logger: logger,
		failures: make(chan runFailure, 2), csrfToken: rand.Text(),
	}
	logger.Info("Starting lab Postgres and DynamoDB Local")
	run, err := host.prepare(ctx)
	if err != nil {
		return err
	}
	startup, finish := context.WithTimeout(ctx, 45*time.Second)
	err = run.start(ctx, startup, host.failures)
	finish()
	if err != nil {
		run.close()
		return fmt.Errorf("start upgrade lab: %w", err)
	}
	if !host.publish(run) {
		run.close()
		return fmt.Errorf("start upgrade lab: %w", run.ctx.Err())
	}
	server := &http.Server{
		Handler: host, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 80 * time.Second,
	}
	serverResult := make(chan error, 1)
	serving = true
	go func() { serverResult <- server.Serve(listener) }()
	defer func() {
		cancel()
		shutdown, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		if err := server.Shutdown(shutdown); err != nil {
			logger.Warn("Shut down lab server", "error", err)
			if err := server.Close(); err != nil {
				logger.Warn("Force close lab server", "error", err)
			}
		}
		host.close()
	}()
	logger.Info("Upgrade lab ready", "url", host.base())
	for {
		select {
		case <-ctx.Done():
			return nil
		case failure := <-host.failures:
			host.requests.RLock()
			active := host.active.Load() == failure.run
			host.requests.RUnlock()
			if active {
				return failure.err
			}
		case err := <-serverResult:
			if errors.Is(err, http.ErrServerClosed) {
				return nil
			}
			return err
		}
	}
}

func newLab(ctx context.Context, base string, services *localServices, logger *slog.Logger) (*lab, manager.Manager, *statusstream.Manager, error) {
	source, versions, err := newSources()
	if err != nil {
		return nil, nil, nil, err
	}
	mgr, stream, err := startRuntime(ctx, services, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	if err := source.seedReleaseListingHistory(ctx, mgr.GetClient()); err != nil {
		return nil, nil, nil, err
	}
	apiServer, err := newPlatformAPI(ctx, mgr.GetClient(), services.dynamo, logger)
	if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now().UTC()
	catalog, err := source.catalog(base, now)
	if err != nil {
		return nil, nil, nil, err
	}
	settings := defaultSettings()
	registry := prometheus.NewRegistry()
	runID := uuid.NewString()
	instance := &lab{
		runID: runID, view: viewState{RunID: runID},
		base: base, client: mgr.GetClient(), api: apiServer, dynamo: services.dynamo, source: source,
		sim:     fleetsim.New(services.dynamo, managementCluster, versions, now),
		started: now, settings: settings,
		acknowledged: make(map[string]string), nextName: 1,
		timelines: make(map[string][]timelineEvent), previous: make(map[string]string),
	}
	instance.metrics = promhttp.HandlerFor(registry, promhttp.HandlerOpts{})
	instance.publisher = controller.ChannelReconciler{Client: instance.client, Catalog: catalog, Clock: instance.catalogNow}
	instance.scheduler = controller.UpgradeReconciler{Client: instance.client, Clock: instance.sim.Clock.Now, Metrics: controller.NewUpgradeMetrics(registry)}
	instance.applySchedulerSettings()
	return instance, mgr, stream, nil
}

func startRuntime(ctx context.Context, services *localServices, logger *slog.Logger) (manager.Manager, *statusstream.Manager, error) {
	if err := fleetsim.CreateTables(ctx, services.dynamo, managementCluster); err != nil {
		return nil, nil, err
	}
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		return nil, nil, err
	}
	if err := preflight.AddToScheme(scheme); err != nil {
		return nil, nil, err
	}
	if err := hypershift.AddToScheme(scheme); err != nil {
		return nil, nil, err
	}
	log := logr.FromSlogHandler(logger.Handler()).V(1)
	mgr, err := seaplanedb.NewManager(seaplanedb.Options{Scheme: scheme, DSN: services.dsn, Logger: log})
	if err != nil {
		return nil, nil, err
	}
	if err := seedAccount(ctx, mgr.GetClient()); err != nil {
		return nil, nil, err
	}
	router := controller.NewEventRouter()
	events := make(chan event.GenericEvent, 1024)
	regional := render.RegionalConfig{BaseDomainSuffix: baseDomain, AWSRegion: "us-east-1"}
	db := dynamo.NewClient(services.dynamo)
	for _, register := range []func(manager.Manager) error{
		(&controller.PlacementReconciler{Client: mgr.GetClient(), Scheme: scheme, HCPSlotCount: maxFleet}).SetupWithManager,
		(&controller.DNSReservationReconciler{Client: mgr.GetClient(), APIReader: mgr.GetAPIReader(), Scheme: scheme, RegionalConfig: regional}).SetupWithManager,
		(&controller.ClusterReconciler{Client: mgr.GetClient(), Scheme: scheme, Dynamo: db, RegionalConfig: regional,
			DisablePreflight: true, // The local simulator has no installer role or AWS account.
			StatusEvents:     events, EventRouter: router, MaxConcurrentReconciles: 8}).SetupWithManager,
	} {
		if err := register(labManager{mgr}); err != nil {
			return nil, nil, err
		}
	}
	stream := statusstream.NewManager(services.dynamo, mgr.GetClient(),
		[]string{dynamo.TableSuffixStatusApplyDesires, dynamo.TableSuffixStatusReadDesires},
		func(documentID string, _ hd.Item) { router.Dispatch(documentID) },
		log.WithName("lab-status"),
		hd.Options{PollInterval: time.Second, RelistInterval: 8 * time.Second, MaxLookbackWindow: 12 * time.Second},
	)
	return mgr, stream, nil
}

func seedAccount(ctx context.Context, c client.Client) error {
	objects := []client.Object{
		&api.ManagementCluster{ObjectMeta: metav1.ObjectMeta{Name: managementCluster}, Spec: api.ManagementClusterSpec{
			Region: "us-east-1", AccountID: account,
		}},
		&api.AccountFeatureGate{ObjectMeta: metav1.ObjectMeta{Name: "features", Namespace: namespace}, Spec: api.AccountFeatureGateSpec{
			AccountID: account, FeatureGates: map[string]bool{
				"ClusterUpgradeVersionPin": true, "DisableAutomaticUpgrades": true, "PrivateUpgradeChannels": true,
			},
		}},
	}
	for _, object := range objects {
		if err := c.Create(ctx, object); err != nil {
			return fmt.Errorf("seed %s: %w", object.GetName(), err)
		}
	}
	return nil
}

func newPlatformAPI(ctx context.Context, c client.Client, db *dynamodb.Client, logger *slog.Logger) (http.Handler, error) {
	service, err := fleetsim.SeedAuthorizer(ctx, db, account, principal, `permit(principal, action in [Seaplane::Action::"CreateCluster", Seaplane::Action::"UpdateCluster", Seaplane::Action::"UpdateClusterVersion", Seaplane::Action::"DeleteCluster"], resource);`)
	if err != nil {
		return nil, err
	}
	h := handlers.NewClusterHandler(apiDB.NewClientFrom(c, logger), "https://oidc."+baseDomain, 0,
		service, logger, handlers.WithUpgradeTestControls(true), handlers.WithRequireUpgradeChannel(true))
	router := mux.NewRouter()
	router.HandleFunc("/api/v0/clusters", h.Create).Methods(http.MethodPost)
	router.HandleFunc("/api/v0/clusters/{id}", h.Update).Methods(http.MethodPatch)
	router.HandleFunc("/api/v0/clusters/{id}", h.Delete).Methods(http.MethodDelete)
	return middleware.Identity(router), nil
}
