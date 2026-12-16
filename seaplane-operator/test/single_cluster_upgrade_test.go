package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	configv1 "github.com/openshift/api/config/v1"
	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

var _ = It("runs the single-cluster upgrade walkthrough", func(ctx SpecContext) {
	s := newUpgradeScenario(ctx)
	By("1. Load GitOps policy, passing CI evidence, and the initial Cincinnati graph")
	s.log("GitOps selects %s with Z offset %d and day offset %d. CI passed %s and %s.", s.stream.Name,
		s.fixture.GitOps.Rules[0].ZOffset, s.fixture.GitOps.RegionalDayOffset, initialFleetVersion, targetFleetVersion)

	By("2. Publish the channel and read its Postgres row")
	s.publish("baseline", initialFleetVersion)

	By("3. Create and install a cluster with only the channel for release selection")
	s.install("")

	By("4. Add a new Z to Cincinnati and read the changed channel row")
	s.publish("published", targetFleetVersion)
	s.expectCluster("Before the scheduler", initialFleetVersion, initialFleetVersion, "", 0)

	By("5. Reconcile the older cluster against the new default")
	s.reconcile()
	s.expectCluster("Targeted", targetFleetVersion, initialFleetVersion, targetFleetVersion, 1)

	By("6. Watch the new release image reach the hosted control plane")
	s.awaitDesire(targetFleetVersion)
	s.awaitStatus(initialFleetVersion, hostedProgressing, s.mock.Hosted.Generation)
	progress := readSimulatedHostedCluster(ctx, mc, s.mock.ReadID)
	Expect(progress.Status.ControlPlaneVersion.History[0].State).To(Equal(configv1.PartialUpdate))
	s.log("DynamoDB delivered %s. Control plane history=%s.", progress.Spec.Release.Image, progress.Status.ControlPlaneVersion.History[0].State)

	By("7. Observe successful completion before the soak finishes")
	s.advance(s.mock.Behavior.UpgradeAfter)
	s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
	s.reconcile()
	s.expectCluster("Completed and healthy", targetFleetVersion, targetFleetVersion, targetFleetVersion, 2)

	By("8. Advance the test clock through the soak and verify the cluster is stable")
	s.advance(s.soak)
	s.reconcile()
	s.expectStable(targetFleetVersion)
}, SpecTimeout(time.Minute))

type singleClusterFixture struct {
	fleetFixture
	GitOps     controller.ReleaseCatalogConfig         `json:"gitOps"`
	CIEvidence map[string]controller.PromotionEvidence `json:"ciEvidence"`
	Soak       int                                     `json:"soakSeconds"`
	Timeout    int                                     `json:"successfulTimeoutSeconds"`
	Events     map[string][]fixtureStatusEvent         `json:"hostedEvents"`
}

type upgradeScenario struct {
	ctx      context.Context
	fixture  singleClusterFixture
	conn     *pgx.Conn
	stream   client.ObjectKey
	cluster  client.ObjectKey
	images   map[string]string
	inputs   *fleetFixtureReplay
	sim      *hostedFleetSimulator
	mock     *mockHostedCluster
	soak     time.Duration
	upgrades controller.UpgradeReconciler
	registry *prometheus.Registry
	trace    strings.Builder
}

func newUpgradeScenario(ctx SpecContext) *upgradeScenario {
	s := &upgradeScenario{ctx: ctx}
	data, err := os.ReadFile("testdata/single-cluster-upgrade.json")
	Expect(err).NotTo(HaveOccurred())
	Expect(json.Unmarshal(data, &s.fixture)).To(Succeed())
	images, versions := fleetReleaseImages(s.fixture.fleetFixture)
	s.images = images
	s.stream = api.ChannelKey(s.fixture.GitOps.DiscoveryChannels[0])
	s.cluster = client.ObjectKeyFromObject(newTestCluster("walkthrough"))
	s.sim = newHostedFleetSimulator(dynamoDBCli, mc, versions)
	s.inputs = newFleetFixtureReplay(s.fixture.fleetFixture)
	DeferCleanup(s.inputs.server.Close)
	s.soak = time.Duration(s.fixture.Soak) * time.Second
	s.startScheduler()
	s.conn, err = pgx.Connect(ctx, postgresDSN)
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(func() { Expect(s.conn.Close(context.Background())).To(Succeed()) })
	DeferCleanup(func() { AddReportEntry("Walkthrough", strings.TrimSpace(s.trace.String())) })
	DeferCleanup(func(ctx SpecContext) {
		for _, name := range s.fixture.GitOps.DiscoveryChannels {
			var published api.Channel
			err := k8sClient.Get(ctx, api.ChannelKey(name), &published)
			if apierrors.IsNotFound(err) {
				continue
			}
			Expect(err).NotTo(HaveOccurred())
			Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, &published))).To(Succeed())
		}
	})
	return s
}

func (s *upgradeScenario) startScheduler() {
	s.registry = prometheus.NewRegistry()
	s.upgrades = controller.UpgradeReconciler{
		Client: k8sClient, Clock: s.sim.Clock.Now, MaxConcurrent: 1, MinReady: s.soak,
		SuccessfulTimeout: time.Duration(s.fixture.Timeout) * time.Second,
		Metrics:           controller.NewUpgradeMetrics(s.registry),
	}
}

func (s *upgradeScenario) log(format string, args ...any) {
	fmt.Fprintf(&s.trace, format+"\n", args...)
}

func (s *upgradeScenario) publish(snapshot, want string) api.ChannelStatus {
	Expect(s.inputs.apply(s.ctx, fleetFixtureStep{Cincinnati: snapshot}, nil, client.ObjectKey{})).To(Succeed())
	graphs, err := json.Marshal(s.fixture.Cincinnati[snapshot])
	Expect(err).NotTo(HaveOccurred())
	s.log("Cincinnati %s %s", snapshot, graphs)
	config := s.fixture.GitOps
	config.CincinnatiURL, config.Evidence = s.inputs.server.URL, s.fixture.CIEvidence
	catalog, err := controller.NewReleaseCatalog(config, s.inputs.server.Client())
	Expect(err).NotTo(HaveOccurred())
	channels := &controller.ChannelReconciler{Client: k8sClient, Catalog: catalog, Clock: s.sim.Clock.Now}
	Expect(channels.Reconcile(s.ctx)).To(Succeed())
	return s.expectChannel(s.stream, want)
}

func (s *upgradeScenario) expectChannel(stream client.ObjectKey, want string) api.ChannelStatus {
	var spec, status []byte
	Expect(s.conn.QueryRow(s.ctx, `SELECT spec, status FROM kubernetes_resources
		WHERE gvk = 'seaplane.io/v1alpha1/Channel' AND namespace = $1 AND name = $2`, stream.Namespace, stream.Name).
		Scan(&spec, &status)).To(Succeed())
	var published api.ChannelStatus
	Expect(json.Unmarshal(status, &published)).To(Succeed())
	if want == "" {
		Expect(published.Default).To(BeNil())
	} else {
		Expect(published.Default).To(Equal(&api.ChannelRelease{Version: want, Image: s.images[want]}))
	}
	s.log("Postgres Channel %s spec=%s status=%s", stream.Name, spec, status)
	return published
}

func (s *upgradeScenario) readCluster() api.Cluster {
	var cluster api.Cluster
	Expect(k8sClient.Get(s.ctx, s.cluster, &cluster)).To(Succeed())
	return cluster
}

func (s *upgradeScenario) install(profile string) {
	response := postWalkthroughCluster(s.ctx, newTestCluster(s.cluster.Name), s.stream.Name)
	s.finishInstall(response, profile)
}

func (s *upgradeScenario) finishInstall(response *httptest.ResponseRecorder, profile string) {
	Expect(response.Code).To(Equal(http.StatusCreated), response.Body.String())
	cluster := s.readCluster()
	Expect(cluster.Spec.Channel).To(Equal(s.stream.Name))
	Expect(cluster.Spec.HostedCluster.Release.Image).To(Equal(s.images[initialFleetVersion]))
	s.log("POST /api/v0/clusters with spec.channel=%s. The API selected %s.", s.stream.Name, cluster.Spec.HostedCluster.Release.Image)
	behavior := fleetBehavior(s.fixture.fleetFixture)
	if profile != "" {
		events, ok := s.fixture.Events[profile]
		Expect(ok).To(BeTrue(), "missing HostedCluster event profile %q", profile)
		behavior.Releases = map[string][]hostedStatusEvent{targetFleetVersion: {}}
		for _, event := range events {
			behavior.Releases[targetFleetVersion] = append(behavior.Releases[targetFleetVersion],
				hostedStatusEvent{After: time.Duration(event.AfterSeconds) * time.Second, Phase: event.Phase})
		}
	}
	s.mock = s.sim.AddCluster(string(cluster.UID), behavior)
	s.awaitDesire(initialFleetVersion)
	s.advance(behavior.InstallAfter)
	s.awaitStatus(initialFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
	s.expectCluster("Installed", initialFleetVersion, initialFleetVersion, "", 0)
}

func (s *upgradeScenario) awaitDesire(version string) {
	Eventually(func(g Gomega) {
		g.Expect(s.sim.ObserveDesires(s.ctx)).To(Succeed())
		g.Expect(s.mock.Hosted).NotTo(BeNil())
		g.Expect(s.mock.Hosted.Spec.Release.Image).To(Equal(s.images[version]))
	}).WithContext(s.ctx).Should(Succeed())
}

func (s *upgradeScenario) awaitStatus(version string, phase hostedPhase, generation int64) {
	Eventually(func(g Gomega) {
		var observed api.Cluster
		g.Expect(k8sClient.Get(s.ctx, s.cluster, &observed)).To(Succeed())
		g.Expect(observed.Status.Version).To(Equal(version))
		available := meta.FindStatusCondition(observed.Status.Conditions, "Available")
		g.Expect(available).NotTo(BeNil())
		g.Expect(available.Reason).To(Equal(string(phase)))
		g.Expect(available.ObservedGeneration).To(Equal(generation))
	}).WithContext(s.ctx).Should(Succeed())
}

func (s *upgradeScenario) advance(duration time.Duration) {
	Expect(s.sim.Advance(s.ctx, duration)).To(Succeed())
}

func (s *upgradeScenario) reconcile() {
	Expect(s.upgrades.Reconcile(s.ctx)).To(Succeed())
}

func (s *upgradeScenario) expectCluster(step, desired, running, target string, count int) {
	cluster := s.readCluster()
	Expect(cluster.Spec.HostedCluster.Release.Image).To(Equal(s.images[desired]))
	Expect(cluster.Status.Version).To(Equal(running))
	if target == "" {
		Expect(cluster.Status.Upgrade).To(BeNil())
	} else {
		Expect(cluster.Status.Upgrade).NotTo(BeNil())
		Expect(cluster.Status.Upgrade.Target.Version).To(Equal(target))
	}
	conditions := []string{api.TargetedForUpgrade, api.UpgradeSuccessful, api.UpgradeSuccessfulSoak}
	for i, condition := range conditions {
		observed := meta.FindStatusCondition(cluster.Status.Conditions, condition)
		if i < count {
			Expect(observed).NotTo(BeNil())
			Expect(observed.Status).To(Equal(metav1.ConditionTrue))
			Expect(observed.Message).To(Equal(target))
		} else if observed != nil {
			Expect(target).NotTo(BeEmpty(), condition)
			Expect(observed.Message).NotTo(Equal(target), condition)
		}
	}
	s.log("%s desired=%s running=%s target=%s upgrade conditions=%v", step, cluster.Spec.HostedCluster.Release.Image, running, target, conditions[:count])
}

func (s *upgradeScenario) expectStable(version string) {
	s.expectCluster("Soaked", version, version, version, 3)
	stable := s.readCluster()
	Expect(stable.Status.Phase).To(Equal(api.ClusterPhaseReady))
	Expect(meta.IsStatusConditionTrue(stable.Status.Conditions, "Available")).To(BeTrue())
	Expect(meta.IsStatusConditionFalse(stable.Status.Conditions, "Degraded")).To(BeTrue())
	s.log("phase=%s available=True degraded=False after %s of healthy soak.", stable.Status.Phase, s.soak)
}
