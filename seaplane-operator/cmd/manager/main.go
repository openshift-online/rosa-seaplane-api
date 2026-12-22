/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/openshift-online/rosa-seaplane-api/api/crds"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	hd "github.com/openshift-online/rosa-seaplane-kube-applier/seaplane-dynamo/dynamodb"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	crmetrics "sigs.k8s.io/controller-runtime/pkg/metrics"
	"sigs.k8s.io/yaml"

	v1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo/statusstream"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/metrics"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/oidc"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/preflight"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/render"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/silence"
)

var setupLog = ctrl.Log.WithName("setup")

func main() {
	var metricsAddr string
	var probeAddr string
	var awsRegion string
	var baseDomain string
	var maxConcurrentReconciles int
	var watcherPollInterval time.Duration
	var watcherRelistInterval time.Duration
	var watcherMaxLookback time.Duration
	var hcpSlotCount int
	var upgrades regionalUpgrades

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "The address the metrics endpoint binds to.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "The address the probe endpoint binds to.")
	flag.StringVar(&awsRegion, "aws-region", "", "AWS region for DynamoDB and EKS (required).")
	flag.StringVar(&baseDomain, "base-domain", "", "DNS base domain for hosted clusters (required).")
	flag.IntVar(&maxConcurrentReconciles, "max-concurrent-reconciles", 10,
		"Maximum number of concurrent reconciles per controller.")
	flag.DurationVar(&watcherPollInterval, "dynamo-poll-interval", 0,
		"How often the DynamoDB GSI fast poller runs (0 uses the default: 15s).")
	flag.DurationVar(&watcherRelistInterval, "dynamo-relist-interval", 0,
		"How often the DynamoDB full consistent relist runs (0 uses the default: 5m).")
	flag.DurationVar(&watcherMaxLookback, "dynamo-max-lookback", 0,
		"Maximum lookback window for the GSI fast poller (0 defaults to --dynamo-relist-interval).")
	flag.IntVar(&hcpSlotCount, "hcp-slot-count", 0,
		"HCP slots on every management cluster, and so the most Clusters one holds (required, 1 to 99).")
	flag.DurationVar(&upgrades.minReady, "upgrade-min-ready-duration", 15*time.Minute, "Continuous healthy time to hold an upgrade slot after completion.")
	flag.DurationVar(&upgrades.successfulTimeout, "upgrade-successful-timeout", time.Hour, "Elapsed time to report an upgrade stuck before its first healthy result.")
	flag.DurationVar(&upgrades.unhealthyWarnAfter, "unhealthy-upgrade-warn-after", controller.DefaultUnhealthyUpgradeWarnAfter, "How long unhealthy clusters can be blocked from an automatic upgrade before warning.")

	flag.StringVar(&upgrades.catalogPath, "upgrade-release-catalog", "", "Path to the regional upgrade catalog YAML.")

	opts := zap.Options{Development: true}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))

	if awsRegion == "" {
		setupLog.Error(nil, "--aws-region is required")
		os.Exit(1)
	}
	if baseDomain == "" {
		setupLog.Error(nil, "--base-domain is required")
		os.Exit(1)
	}
	if hcpSlotCount < 1 || hcpSlotCount > 99 {
		setupLog.Error(nil, "--hcp-slot-count must be between 1 and 99", "value", hcpSlotCount)
		os.Exit(1)
	}

	dsn := os.Getenv("POSTGRES_DSN")
	if dsn == "" {
		setupLog.Error(nil, "POSTGRES_DSN environment variable is required")
		os.Exit(1)
	}

	replicaCount := envInt("REPLICA_COUNT", 1)
	ordinal, err := podOrdinal()
	if err != nil {
		setupLog.Error(err, "Failed to parse pod ordinal from hostname")
		os.Exit(1)
	}

	setupLog.Info("shard config",
		"replicaCount", replicaCount,
		"ordinal", ordinal,
	)

	signalCtx := ctrl.SetupSignalHandler()
	ctx := context.Background()

	// Load AWS config — credentials come from Pod Identity / IRSA automatically.
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(awsRegion))
	if err != nil {
		setupLog.Error(err, "Failed to load AWS config")
		os.Exit(1)
	}
	installerRoles, err := setupInstallerRoleRuntime(awsCfg)
	if err != nil {
		setupLog.Error(err, "Failed to configure installer-role access")
		os.Exit(1)
	}
	preflightEnabled := installerRoles.runner != nil
	if !preflightEnabled {
		setupLog.Info("No installer-role configuration provided. Preflight is disabled and new unmanaged OIDC imports require setup.")
	}
	preflightPolicy := preflight.DefaultPolicy()

	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		setupLog.Error(err, "Failed to add v1alpha1 to scheme")
		os.Exit(1)
	}
	if err := hypershiftv1beta1.AddToScheme(scheme); err != nil {
		setupLog.Error(err, "Failed to add HyperShift v1beta1 to scheme")
		os.Exit(1)
	}
	if err := preflight.AddToScheme(scheme); err != nil {
		setupLog.Error(err, "Failed to add preflight types to scheme")
		os.Exit(1)
	}

	log := ctrl.Log.WithName("pgruntime")

	mgr, err := seaplanedb.NewManager(seaplanedb.Options{
		Scheme: scheme,
		DSN:    dsn,
		Shard: &seaplanedb.ShardConfig{
			Mod:   replicaCount,
			Owned: []int{ordinal},
			UnshardedGVKs: []schema.GroupVersionKind{
				v1alpha1.SchemeGroupVersion.WithKind("ManagementCluster"),
			},
		},
		Logger:                 log,
		HealthProbeBindAddress: probeAddr,
		ValidationCRDs:         crds.FS,
		ValidationExcludedGVKs: []schema.GroupVersionKind{
			hypershiftv1beta1.GroupVersion.WithKind("HostedCluster"),
			hypershiftv1beta1.GroupVersion.WithKind("NodePool"),
			preflight.SchemeGroupVersion.WithKind("PreflightResource"),
		},
	})
	if err != nil {
		setupLog.Error(err, "Failed to create pgruntime manager")
		os.Exit(1)
	}
	upgrades.registerOrExit(mgr, ordinal)

	dynamoDBClient := dynamodb.NewFromConfig(awsCfg)
	dynamoClient := dynamo.NewClient(dynamoDBClient)

	ecrMirror := buildECRMirrorConfig()
	serviceImageContentSources, err := buildServiceImageContentSources()
	if err != nil {
		setupLog.Error(err, "invalid SERVICE_IMAGE_CONTENT_SOURCES")
		os.Exit(1)
	}
	protectedPrefixes, err := buildProtectedRepositoryPrefixes()
	if err != nil {
		setupLog.Error(err, "invalid PROTECTED_REPOSITORY_PREFIXES")
		os.Exit(1)
	}
	if _, err := render.PlatformImageContentSources(ecrMirror, serviceImageContentSources); err != nil {
		setupLog.Error(err, "invalid platform image content source configuration")
		os.Exit(1)
	}
	if len(serviceImageContentSources) > 0 {
		setupLog.Info("loaded service-owned image content sources", "count", len(serviceImageContentSources))
	}

	rcfg := render.RegionalConfig{
		BaseDomainSuffix: baseDomain,
		AWSRegion:        awsRegion,
		// Development override: when set, every HostedCluster is pinned to this
		// control-plane-operator image (empty disables the override).
		ControlPlaneOperatorImage:   os.Getenv("CONTROL_PLANE_OPERATOR_IMAGE"),
		ECRMirror:                   ecrMirror,
		ServiceImageContentSources:  serviceImageContentSources,
		ProtectedRepositoryPrefixes: protectedPrefixes,
		// AWS IAM login issuer; empty disables AWS IAM login.
		AWSIAMLoginIssuerURL: os.Getenv("AWS_IAM_LOGIN_ISSUER_URL"),
	}

	eventRouter := controller.NewEventRouter()
	clusterStatusEvents := make(chan event.GenericEvent, 256)
	nodePoolStatusEvents := make(chan event.GenericEvent, 256)

	if err := (&controller.ClusterReconciler{
		Client:                     mgr.GetClient(),
		Scheme:                     mgr.GetScheme(),
		Dynamo:                     dynamoClient,
		RegionalConfig:             rcfg,
		StatusEvents:               clusterStatusEvents,
		EventRouter:                eventRouter,
		PreflightPolicy:            preflightPolicy,
		PreflightConfigFingerprint: installerRoles.config.Fingerprint(),
		PreflightAssociationStore:  installerRoles.associationStore,
		DisablePreflight:           !preflightEnabled,
		MaxConcurrentReconciles:    maxConcurrentReconciles,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "cluster")
		os.Exit(1)
	}
	if err := setupPreflightController(mgr, installerRoles, signalCtx, maxConcurrentReconciles); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "preflight")
		os.Exit(1)
	}
	if err := (&controller.DNSReservationReconciler{
		Client:                  mgr.GetClient(),
		APIReader:               mgr.GetAPIReader(),
		Scheme:                  mgr.GetScheme(),
		RegionalConfig:          rcfg,
		MaxConcurrentReconciles: maxConcurrentReconciles,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "dnsreservation")
		os.Exit(1)
	}
	if err := (&controller.NodePoolReconciler{
		Client:                  mgr.GetClient(),
		Scheme:                  mgr.GetScheme(),
		Dynamo:                  dynamoClient,
		StatusEvents:            nodePoolStatusEvents,
		EventRouter:             eventRouter,
		MaxConcurrentReconciles: maxConcurrentReconciles,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "nodepool")
		os.Exit(1)
	}
	if err := (&controller.PlacementReconciler{
		Client:                  mgr.GetClient(),
		Scheme:                  mgr.GetScheme(),
		MaxConcurrentReconciles: maxConcurrentReconciles,
		HCPSlotCount:            hcpSlotCount,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "placement")
		os.Exit(1)
	}
	metrics.NewHCPSlotCollector(crmetrics.Registry, mgr.GetClient(), hcpSlotCount)
	oidcClient := oidc.NewAWSClient(awsCfg, installerRoles.associationStore, installerRoles.assumer)
	if err := (&controller.OidcConfigReconciler{
		Client:                  mgr.GetClient(),
		APIReader:               mgr.GetAPIReader(),
		Scheme:                  mgr.GetScheme(),
		OIDC:                    oidcClient,
		MaxConcurrentReconciles: maxConcurrentReconciles,
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "Failed to create controller", "controller", "oidcconfig")
		os.Exit(1)
	}

	alertmanagerURL := os.Getenv("ALERTMANAGER_URL")
	if alertmanagerURL != "" {
		// ALERTMANAGER_URL is the Alertmanager v2 API base URL (for example
		// https://alertmanager.example.com). When set, the cluster silence
		// reconciler is registered; when unset, lifecycle silencing is disabled.
		setupLog.Info("Registering cluster silence reconciler")
		silenceMetrics := metrics.NewSilenceMetrics(crmetrics.Registry)
		if err := (&controller.SilenceReconciler{
			Client:                  mgr.GetClient(),
			SilenceClient:           silence.NewAlertmanagerClient(alertmanagerURL, nil),
			Metrics:                 silenceMetrics,
			MaxConcurrentReconciles: maxConcurrentReconciles,
		}).SetupWithManager(mgr); err != nil {
			setupLog.Error(err, "Failed to create controller", "controller", "cluster-silence")
			os.Exit(1)
		}
	} else {
		setupLog.Info("ALERTMANAGER_URL not set; cluster silence reconciler disabled")
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "Failed to set up ready check")
		os.Exit(1)
	}

	streamMgr := statusstream.NewManager(
		dynamoDBClient,
		mgr.GetClient(),
		[]string{dynamo.TableSuffixStatusApplyDesires, dynamo.TableSuffixStatusReadDesires},
		func(documentID string, _ hd.Item) { eventRouter.Dispatch(documentID) },
		ctrl.Log.WithName("statusstream"),
		hd.Options{
			PollInterval:      watcherPollInterval,
			RelistInterval:    watcherRelistInterval,
			MaxLookbackWindow: watcherMaxLookback,
		},
	)
	watchCtx, watchCancel := context.WithCancel(context.Background())
	defer watchCancel()
	go streamMgr.Run(watchCtx, 5*time.Second)

	if err := startMetricsServer(signalCtx, metricsAddr); err != nil {
		setupLog.Error(err, "Failed to start metrics server")
		os.Exit(1)
	}

	setupLog.Info("Starting pgruntime manager")
	if err := mgr.Start(signalCtx); err != nil {
		setupLog.Error(err, "Failed to run manager")
		os.Exit(1)
	}
}

type regionalUpgrades struct {
	catalogPath                                     string
	minReady, successfulTimeout, unhealthyWarnAfter time.Duration
}

func (opts regionalUpgrades) registerOrExit(mgr manager.Manager, ordinal int) {
	// Only the first replica schedules upgrades for the region.
	if ordinal != 0 {
		return
	}
	if err := opts.register(mgr); err != nil {
		setupLog.Error(err, "configure regional upgrade controllers")
		os.Exit(1)
	}
}

func (opts regionalUpgrades) register(mgr manager.Manager) error {
	if opts.catalogPath == "" {
		return nil
	}
	if err := opts.validateDurations(); err != nil {
		return err
	}
	limit := envInt("MAX_CONCURRENT_UPGRADES", 1)
	if limit < 1 {
		return fmt.Errorf("MAX_CONCURRENT_UPGRADES must be positive, got %d", limit)
	}
	raw, err := os.ReadFile(opts.catalogPath)
	if err != nil {
		return fmt.Errorf("read release catalog: %w", err)
	}
	var config controller.ReleaseCatalogConfig
	if err := yaml.UnmarshalStrict(raw, &config); err != nil {
		return fmt.Errorf("decode release catalog: %w", err)
	}
	catalog, err := controller.NewReleaseCatalog(config, nil)
	if err != nil {
		return fmt.Errorf("configure release catalog: %w", err)
	}
	if err := mgr.Add(&controller.ChannelReconciler{Client: mgr.GetClient(), Catalog: catalog}); err != nil {
		return fmt.Errorf("register channel controller: %w", err)
	}
	// EP1 registers normal upgrades. EOL migration and customer notices are outside EP1.
	if err := mgr.Add(&controller.UpgradeReconciler{
		Client: mgr.GetClient(), MaxConcurrent: limit,
		Interval: time.Minute, MinReady: opts.minReady, SuccessfulTimeout: opts.successfulTimeout,
		UnhealthyWarnAfter: opts.unhealthyWarnAfter, Metrics: controller.NewUpgradeMetrics(crmetrics.Registry),
	}); err != nil {
		return fmt.Errorf("register upgrade controller: %w", err)
	}
	return nil
}

func (opts regionalUpgrades) validateDurations() error {
	if opts.minReady < 0 {
		return fmt.Errorf("--upgrade-min-ready-duration must be non-negative, got %s", opts.minReady)
	}
	if opts.successfulTimeout < 0 {
		return fmt.Errorf("--upgrade-successful-timeout must be non-negative, got %s", opts.successfulTimeout)
	}
	return nil
}

// startMetricsServer serves the controller-runtime registry. pgruntime's
// manager has no metrics server of its own. Binds before returning so a
// failure to listen stops startup rather than leaving the operator running
// with no way to scrape it.
func startMetricsServer(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", addr, err)
	}

	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(crmetrics.Registry, promhttp.HandlerOpts{}))
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}

	go func() {
		setupLog.Info("Starting metrics server", "addr", addr)
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			setupLog.Error(err, "Metrics server failed")
			os.Exit(1)
		}
	}()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	return nil
}

type installerRoleRuntime struct {
	config           preflight.Config
	associationStore seaplanecommon.AssociationReader
	assumer          oidc.InstallerRoleAssumer
	runner           *preflight.Runner
}

func setupInstallerRoleRuntime(awsCfg aws.Config) (installerRoleRuntime, error) {
	cfg, err := preflight.ConfigFromEnv()
	if err != nil {
		return installerRoleRuntime{}, fmt.Errorf("load installer-role preflight configuration: %w", err)
	}
	if cfg.InstallerRole == nil {
		return installerRoleRuntime{}, nil
	}

	tableAWSConfig := awsCfg.Copy()
	tableAWSConfig.Region = cfg.InstallerRole.AccountAccess.TableRegion
	associationDB := dynamodb.NewFromConfig(tableAWSConfig)
	associationReader, err := seaplanecommon.NewDynamoDBAssociationReader(associationDB, *cfg.InstallerRole)
	if err != nil {
		return installerRoleRuntime{}, fmt.Errorf("configure installer-role association reader: %w", err)
	}

	roleAssumer, err := seaplanecommon.NewAssumerWithLogger(
		awsCfg,
		*cfg.InstallerRole,
		nil,
		ctrl.Log.WithName("installer-role-assumption"),
	)
	if err != nil {
		return installerRoleRuntime{}, fmt.Errorf("configure installer-role assumption: %w", err)
	}
	runner, err := preflight.NewRunner(*cfg.InstallerRole, roleAssumer)
	if err != nil {
		return installerRoleRuntime{}, fmt.Errorf("configure preflight runner: %w", err)
	}

	return installerRoleRuntime{
		config:           cfg,
		associationStore: associationReader,
		assumer:          roleAssumer,
		runner:           runner,
	}, nil
}

func setupPreflightController(
	mgr ctrl.Manager,
	dependencies installerRoleRuntime,
	workerContext context.Context,
	maxConcurrentReconciles int,
) error {
	if dependencies.runner == nil {
		return nil
	}
	return (&controller.PreflightResourceReconciler{
		Client:                  mgr.GetClient(),
		APIReader:               mgr.GetAPIReader(),
		Scheme:                  mgr.GetScheme(),
		Config:                  dependencies.config,
		Runner:                  dependencies.runner,
		WorkerContext:           workerContext,
		MaxConcurrentReconciles: maxConcurrentReconciles,
	}).SetupWithManager(mgr)
}

// buildProtectedRepositoryPrefixes parses PROTECTED_REPOSITORY_PREFIXES, a
// comma-separated list of registry namespaces customer mirrors must not
// reference. Empty means the built-in default list.
func buildProtectedRepositoryPrefixes() ([]string, error) {
	return imagecontent.ParseProtectedRepositoryPrefixes(os.Getenv("PROTECTED_REPOSITORY_PREFIXES"))
}

// buildServiceImageContentSources parses SERVICE_IMAGE_CONTENT_SOURCES, a JSON
// list of service-owned image content sources merged into every HostedCluster.
// Empty means no service-owned entries.
func buildServiceImageContentSources() ([]hypershiftv1beta1.ImageContentSource, error) {
	raw := os.Getenv("SERVICE_IMAGE_CONTENT_SOURCES")
	if raw == "" {
		return nil, nil
	}
	return imagecontent.ParseJSON([]byte(raw))
}

// buildECRMirrorConfig reads ECR mirror configuration from environment variables.
//
//   - ECR_MIRROR_REGISTRY_ACCOUNT — AWS account ID of the ECR registry
//   - ECR_MIRROR_REGISTRY_REGION  — AWS region of the ECR registry
//   - ECR_MIRROR_REPOSITORY       — ECR repository name for OCP images
//   - ECR_MIRROR_SOURCES          — comma-separated source registry paths to redirect
//   - ECR_MIRROR_BASE_SECRET_NAME — target Secret name for the ESO ExternalSecret
//     (default: "pull-secret"). Set to a different name (e.g. "base-pull-secret")
//     when ecr-creds-sync is active so that ESO and ecr-creds-sync write to
//     separate Secrets.
//
// All five must be set together or none at all; partial configuration causes
// the operator to exit.
// ecrAccountRE validates that an ECR registry account ID is exactly 12 digits.
var ecrAccountRE = regexp.MustCompile(`^\d{12}$`)

// ecrRegionRE validates that a value looks like a supported AWS region name
// (letters, digits, and hyphens, e.g. "us-east-1" or "eu-central-1").
var ecrRegionRE = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-\d+$`)

// ecrRepositoryRE validates an ECR repository name. ECR allows lowercase
// letters, digits, hyphens, underscores, periods, and forward slashes.
// Must start and end with an alphanumeric character.
var ecrRepositoryRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]*[a-z0-9]$|^[a-z0-9]$`)

// parseECRMirrorConfig validates the five ECR mirror env var values and returns
// a populated ECRMirrorConfig, or an error describing the first problem found.
// Returns a zero ECRMirrorConfig (and nil error) when all five inputs are empty
// (mirror disabled). The caller is responsible for logging and process exit.
func parseECRMirrorConfig(account, region, repo, sourcesRaw, baseSecretName string) (render.ECRMirrorConfig, error) {
	if account == "" && region == "" && repo == "" && sourcesRaw == "" && baseSecretName == "" {
		return render.ECRMirrorConfig{}, nil
	}

	var missing []string
	if account == "" {
		missing = append(missing, "ECR_MIRROR_REGISTRY_ACCOUNT")
	}
	if region == "" {
		missing = append(missing, "ECR_MIRROR_REGISTRY_REGION")
	}
	if repo == "" {
		missing = append(missing, "ECR_MIRROR_REPOSITORY")
	}
	if sourcesRaw == "" {
		missing = append(missing, "ECR_MIRROR_SOURCES")
	}
	if baseSecretName == "" {
		missing = append(missing, "ECR_MIRROR_BASE_SECRET_NAME")
	}
	if len(missing) > 0 {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR mirror partially configured — set all five env vars or none; missing: %s", strings.Join(missing, ", "))
	}

	if !ecrAccountRE.MatchString(account) {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR_MIRROR_REGISTRY_ACCOUNT must be a 12-digit AWS account ID, got %q", account)
	}
	if !ecrRegionRE.MatchString(region) {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR_MIRROR_REGISTRY_REGION must be a valid AWS region (e.g. us-east-1), got %q", region)
	}
	if !ecrRepositoryRE.MatchString(repo) {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR_MIRROR_REPOSITORY must contain only lowercase letters, digits, hyphens, underscores, periods, and slashes, got %q", repo)
	}
	if problems := k8svalidation.IsDNS1123Subdomain(baseSecretName); len(problems) > 0 {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR_MIRROR_BASE_SECRET_NAME must be a valid Kubernetes resource name: %s", strings.Join(problems, ", "))
	}
	if baseSecretName == "pull-secret" {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR_MIRROR_BASE_SECRET_NAME must not be %q: ecr-creds-sync writes to pull-secret directly; set it to a different name (e.g. base-pull-secret) so ESO and ecr-creds-sync do not conflict", "pull-secret")
	}

	sources, err := render.ParseECRSources(sourcesRaw)
	if err != nil {
		return render.ECRMirrorConfig{}, fmt.Errorf("ECR_MIRROR_SOURCES: %w", err)
	}

	// Validate the rendered mirror URI length. HyperShift CRD enforces
	// MaxLength=255 on each mirror string in ImageContentSource.mirrors.
	mirrorURI := fmt.Sprintf("%s.dkr.ecr.%s.amazonaws.com/%s", account, region, repo)
	if len(mirrorURI) > render.ImageContentSourceMaxLength {
		return render.ECRMirrorConfig{}, fmt.Errorf("rendered ECR mirror URI length %d exceeds HyperShift MaxLength=%d", len(mirrorURI), render.ImageContentSourceMaxLength)
	}

	return render.ECRMirrorConfig{
		RegistryAccount: account,
		RegistryRegion:  region,
		Repository:      repo,
		Sources:         sources,
		BaseSecretName:  baseSecretName,
	}, nil
}

// buildECRMirrorConfig reads ECR mirror configuration from environment variables,
// logs the result, and exits on invalid input. See the block comment above for
// the full variable reference.
func buildECRMirrorConfig() render.ECRMirrorConfig {
	cfg, err := parseECRMirrorConfig(
		os.Getenv("ECR_MIRROR_REGISTRY_ACCOUNT"),
		os.Getenv("ECR_MIRROR_REGISTRY_REGION"),
		os.Getenv("ECR_MIRROR_REPOSITORY"),
		os.Getenv("ECR_MIRROR_SOURCES"),
		os.Getenv("ECR_MIRROR_BASE_SECRET_NAME"),
	)
	if err != nil {
		setupLog.Error(err, "invalid ECR mirror configuration")
		os.Exit(1)
	}
	if cfg.RegistryAccount == "" {
		if os.Getenv("ECR_MIRROR_ENABLED") == "true" {
			setupLog.Error(nil, "ECR mirror is enabled (ECR_MIRROR_ENABLED=true) but all ECR_MIRROR_* variables are empty — SSM parameters may not be populated; check /infra/image-registry/* in the RC account")
			os.Exit(1)
		}
		setupLog.Info("ECR mirror disabled: ECR_MIRROR_REGISTRY_ACCOUNT, ECR_MIRROR_REGISTRY_REGION, ECR_MIRROR_REPOSITORY, ECR_MIRROR_SOURCES, and ECR_MIRROR_BASE_SECRET_NAME are not set")
		return render.ECRMirrorConfig{}
	}
	setupLog.Info("ECR mirror enabled",
		"sources", len(cfg.Sources),
		"baseSecretName", cfg.BaseSecretName,
	)
	return cfg
}

// envInt reads an integer environment variable, returning fallback when unset.
// Exits the process if the value is set but cannot be parsed as an integer.
func envInt(key string, fallback int) int {
	s := os.Getenv(key)
	if s == "" {
		return fallback
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		setupLog.Error(err, "Invalid integer env var", "key", key, "value", s)
		os.Exit(1)
	}
	return v
}

// podOrdinal extracts the StatefulSet ordinal from the hostname.
// e.g. "seaplane-operator-2" → 2. Returns 0 if no trailing number.
func podOrdinal() (int, error) {
	hostname, err := os.Hostname()
	if err != nil {
		return 0, fmt.Errorf("get hostname: %w", err)
	}
	parts := strings.Split(hostname, "-")
	last := parts[len(parts)-1]
	ordinal, err := strconv.Atoi(last)
	if err != nil {
		return 0, nil
	}
	return ordinal, nil
}
