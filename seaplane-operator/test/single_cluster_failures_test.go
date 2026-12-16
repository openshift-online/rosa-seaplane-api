package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	hypershift "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"k8s.io/apimachinery/pkg/api/meta"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

var _ = Describe("Single-cluster non-happy paths", func() {
	It("withholds a release for missing CI, failed CI, and Cincinnati exclusions", func(ctx SpecContext) {
		s := newUpgradeScenario(ctx)
		s.publish("baseline", initialFleetVersion)
		s.install("")

		By("Publishing the new payload before CI has passed")
		evidence := s.fixture.CIEvidence[targetFleetVersion]
		delete(s.fixture.CIEvidence, targetFleetVersion)
		s.publish("published", initialFleetVersion)
		s.reconcile()
		s.expectCluster("CI missing", initialFleetVersion, initialFleetVersion, "", 0)
		failed := evidence
		failed.Passed = false
		s.fixture.CIEvidence[targetFleetVersion] = failed
		s.publish("published", initialFleetVersion)
		s.reconcile()
		s.expectCluster("CI failed", initialFleetVersion, initialFleetVersion, "", 0)

		By("Passing CI while Cincinnati excludes the payload")
		s.fixture.CIEvidence[targetFleetVersion] = evidence
		channel := s.publish("excluded", initialFleetVersion)
		Expect(channel.ExcludedVersions).To(ConsistOf(targetFleetVersion))
		s.reconcile()
		s.expectCluster("Excluded after CI passed", initialFleetVersion, initialFleetVersion, "", 0)
		s.expectGauge("seaplane_channel_excluded_version", 1)

		By("Raising the GitOps minimum to the excluded release")
		s.fixture.GitOps.Rules[0].MinVersion = targetFleetVersion
		s.publish("excluded", initialFleetVersion)
		s.reconcile()
		s.expectGauge("seaplane_channel_hotfix_floor_unavailable", 1)
		s.expectCluster("Unmet hotfix floor keeps the normal default", initialFleetVersion, initialFleetVersion, "", 0)

		By("Backing off past the oldest listed release")
		s.fixture.GitOps.Rules[0].ZOffset = 2
		s.publish("excluded", "")
		s.reconcile()
		s.expectGauge("seaplane_channel_hotfix_floor_unavailable", 1)
		s.expectCluster("No usable default", initialFleetVersion, initialFleetVersion, "", 0)
		s.expectSlot("")
		result := postWalkthroughCluster(ctx, newTestCluster("no-default"), s.stream.Name)
		Expect(result.Code).To(Equal(http.StatusUnprocessableEntity), result.Body.String())
		Expect(result.Body.String()).To(ContainSubstring("channel has no installable default release"))
		s.log("Install with no default returned HTTP %d.", result.Code)

		By("Restoring the release and completing the upgrade")
		s.fixture.GitOps.Rules[0].ZOffset = 0
		s.startUpgrade()
		s.expectGauge("seaplane_channel_hotfix_floor_unavailable", 0)
		s.advance(s.mock.Behavior.UpgradeAfter)
		s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
		s.reconcile()
		s.advance(s.soak)
		s.reconcile()
		s.expectStable(targetFleetVersion)

		By("Excluding the running release and confirming the lower default does not downgrade it")
		s.fixture.GitOps.Rules[0].MinVersion = ""
		s.publish("excluded", initialFleetVersion)
		s.reconcile()
		s.expectStable(targetFleetVersion)
		s.expectSlot("")
	}, SpecTimeout(2*time.Minute))

	It("holds a stalled or failed upgrade through stale feedback and restart", func(ctx SpecContext) {
		s := newUpgradeScenario(ctx)
		s.publish("baseline", initialFleetVersion)
		s.install("failed-then-recovered")
		installed := s.mock.Hosted.DeepCopy()
		s.startUpgrade()

		By("Replaying the old completion at the timeout and restarting the scheduler")
		s.advance(s.upgrades.SuccessfulTimeout)
		s.replayOldCompletion(installed)
		s.startScheduler()
		s.reconcile()
		s.expectCluster("Stalled after restart and stale completion", targetFleetVersion, initialFleetVersion, targetFleetVersion, 1)
		s.expectGauge("seaplane_channel_upgrades_stuck", 1)
		s.expectSlot(targetFleetVersion)

		By("Reporting failure, then a valid completion for the target")
		s.advance(10 * time.Second)
		s.awaitStatus(initialFleetVersion, hostedFailed, s.mock.Hosted.Generation)
		s.reconcile()
		s.expectCluster("Failed", targetFleetVersion, initialFleetVersion, targetFleetVersion, 1)
		s.expectGauge("seaplane_channel_upgrades_stuck", 1)
		s.expectSlot(targetFleetVersion)
		s.advance(35 * time.Second)
		s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
		s.reconcile()
		s.expectCluster("Recovered and healthy", targetFleetVersion, targetFleetVersion, targetFleetVersion, 2)
		s.expectSlot(targetFleetVersion)
		s.reconcile()
		s.expectGauge("seaplane_channel_upgrades_stuck", 0)
		s.advance(s.soak)
		s.reconcile()
		s.expectStable(targetFleetVersion)
		s.expectSlot("")
	}, SpecTimeout(2*time.Minute))

	It("restarts the soak after the target loses health", func(ctx SpecContext) {
		s := newUpgradeScenario(ctx)
		s.publish("baseline", initialFleetVersion)
		s.install("interrupted-soak")
		s.startUpgrade()
		s.advance(15 * time.Second)
		s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
		s.reconcile()
		s.expectCluster("First healthy completion", targetFleetVersion, targetFleetVersion, targetFleetVersion, 2)

		By("Losing health halfway through the soak")
		s.advance(30 * time.Second)
		s.awaitStatus(targetFleetVersion, hostedUnhealthy, s.mock.Hosted.Generation)
		s.reconcile()
		s.expectCluster("Soak interrupted", targetFleetVersion, targetFleetVersion, targetFleetVersion, 2)
		s.expectGauge("seaplane_channel_upgrades_soak_stuck", 1)
		s.expectSlot(targetFleetVersion)

		By("Recovering at the original soak deadline and waiting a fresh full soak")
		s.advance(30 * time.Second)
		s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
		s.reconcile()
		s.advance(s.soak - time.Second)
		s.reconcile()
		s.expectCluster("One second left in the new soak", targetFleetVersion, targetFleetVersion, targetFleetVersion, 2)
		s.expectGauge("seaplane_channel_upgrades_soak_stuck", 1)
		s.expectSlot(targetFleetVersion)
		s.advance(time.Second)
		s.reconcile()
		s.expectStable(targetFleetVersion)
		s.expectGauge("seaplane_channel_upgrades_soak_stuck", 0)
		s.expectSlot("")
	}, SpecTimeout(2*time.Minute))

	It("keeps the active target for an unresolved pin and replaces it for a valid pin", func(ctx SpecContext) {
		s := newUpgradeScenario(ctx)
		s.publish("baseline", initialFleetVersion)
		s.install("")
		previousInstall := s.mock.Hosted.DeepCopy()
		s.startUpgrade()
		s.advance(time.Second)

		By("Applying a pin with no known image during the upgrade")
		s.pin("4.20.99")
		s.reconcile()
		s.expectCluster("Unknown pin", targetFleetVersion, initialFleetVersion, targetFleetVersion, 1)
		s.expectGauge("seaplane_cluster_upgrade_target_unresolved", 1)
		s.expectSlot(targetFleetVersion)

		By("Pinning the prior payload and proving the old install cannot complete the new attempt")
		s.pin(initialFleetVersion)
		// A concurrent status write can defer delivery to the next scheduler pass.
		Eventually(func() string {
			s.reconcile()
			return s.readCluster().Spec.HostedCluster.Release.Image
		}, 10*time.Second, 250*time.Millisecond).WithContext(ctx).Should(Equal(s.images[initialFleetVersion]))
		s.awaitDesire(initialFleetVersion)
		s.awaitStatus(initialFleetVersion, hostedProgressing, s.mock.Hosted.Generation)
		s.replayOldCompletion(previousInstall)
		s.reconcile()
		s.expectCluster("Retargeted in the same slot", initialFleetVersion, initialFleetVersion, initialFleetVersion, 1)
		s.expectGauge("seaplane_cluster_upgrade_target_unresolved", 0)
		s.expectSlot(initialFleetVersion)
		s.advance(s.mock.Behavior.UpgradeAfter)
		s.awaitStatus(initialFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
		s.reconcile()
		s.advance(s.soak)
		s.reconcile()
		s.expectStable(initialFleetVersion)
		s.expectSlot("")

		By("Removing the pin to resume automatic rollout")
		s.pin("")
		s.reconcile()
		s.expectCluster("Automatic rollout resumed", targetFleetVersion, initialFleetVersion, targetFleetVersion, 1)
		s.expectGauge("seaplane_cluster_pin_active", 0)
		s.expectSlot(targetFleetVersion)
		s.awaitDesire(targetFleetVersion)
		s.advance(s.mock.Behavior.UpgradeAfter)
		s.awaitStatus(targetFleetVersion, hostedCompleted, s.mock.Hosted.Generation)
		s.reconcile()
		s.advance(s.soak)
		s.reconcile()
		s.expectStable(targetFleetVersion)
		s.expectSlot("")
	}, SpecTimeout(2*time.Minute))
})

type replayReader struct {
	dynamo.DesireClient
	observed *dynamo.ReadDesireStatus
}

func (r *replayReader) GetReadDesireStatus(ctx context.Context, prefix, id string) (*dynamo.ReadDesireStatus, error) {
	status, err := r.DesireClient.GetReadDesireStatus(ctx, prefix, id)
	r.observed = status
	return status, err
}

func (s *upgradeScenario) replayOldCompletion(installed *hypershift.HostedCluster) {
	Expect(installed.Generation).To(BeNumerically("<", s.mock.Hosted.Generation))
	Expect(s.sim.WriteStatus(s.ctx, s.mock.ReadID, installed)).To(Succeed())

	// Progressing is already true before the replay. Run one reconciliation
	// synchronously and check exactly what it read before inspecting status.
	r := clusterReconciler
	reader := &replayReader{DesireClient: r.Dynamo}
	r.Dynamo = reader
	_, err := r.Reconcile(s.ctx, reconcile.Request{NamespacedName: s.cluster})
	Expect(err).NotTo(HaveOccurred())
	Expect(reader.observed).NotTo(BeNil())
	Expect(reader.observed.KubeContent).NotTo(BeNil())
	payload, err := json.Marshal(installed)
	Expect(err).NotTo(HaveOccurred())
	Expect(reader.observed.KubeContent.Raw).To(MatchJSON(payload))

	cluster := s.readCluster()
	available := meta.FindStatusCondition(cluster.Status.Conditions, "Available")
	Expect(available).NotTo(BeNil())
	Expect(available.ObservedGeneration).To(Equal(s.mock.Hosted.Generation))
	Expect(available.Reason).To(Equal(string(hostedProgressing)))
	Expect(cluster.Status.CompletedRelease).To(BeNil())
}

func (s *upgradeScenario) startUpgrade() {
	s.publish("published", targetFleetVersion)
	s.reconcile()
	s.expectCluster("Targeted", targetFleetVersion, initialFleetVersion, targetFleetVersion, 1)
	s.awaitDesire(targetFleetVersion)
	s.awaitStatus(initialFleetVersion, hostedProgressing, s.mock.Hosted.Generation)
}

func (s *upgradeScenario) pin(version string) {
	Expect(s.inputs.apply(s.ctx, fleetFixtureStep{Pin: &fleetPin{Version: version}}, k8sClient, s.cluster)).To(Succeed())
}

func (s *upgradeScenario) expectGauge(name string, want float64) {
	families, err := s.registry.Gather()
	Expect(err).NotTo(HaveOccurred())
	var value float64
	for _, family := range families {
		if family.GetName() == name {
			for _, metric := range family.Metric {
				value += metric.GetGauge().GetValue()
			}
		}
	}
	Expect(value).To(Equal(want), name)
	s.log("%s=%g", name, value)
}

func (s *upgradeScenario) expectSlot(version string) {
	claims, err := s.upgrades.Reservations(s.ctx)
	Expect(err).NotTo(HaveOccurred())
	if version == "" {
		Expect(claims).To(BeEmpty())
		s.log("No upgrade slot held.")
		return
	}
	Expect(claims).To(HaveLen(1))
	claim := claims[string(s.readCluster().UID)]
	Expect(claim.Target.Version).To(Equal(version))
	Expect(claim.ManagementCluster).To(Equal(mc))
	s.log("Slot on %s held for %s.", mc, version)
}
