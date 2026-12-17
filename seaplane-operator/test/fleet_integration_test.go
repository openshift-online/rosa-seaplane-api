package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	seaplanedb "github.com/openshift-online/rosa-seaplane-api/seaplane-db"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	dynamo "github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/render"
)

const (
	initialFleetVersion = "4.20.13"
	targetFleetVersion  = "4.20.14"
)

var _ = Describe("Fleet simulation", func() {
	It("round-trips an install and upgrade through the local status poller", func(specCtx SpecContext) {
		fixture, err := loadFleetFixture()
		Expect(err).NotTo(HaveOccurred())
		images, versions := fleetReleaseImages(fixture)
		cluster := newTestCluster("simulated-hcp")
		cluster.Spec.Channel = "stable-4.20"
		cluster.Spec.HostedCluster.Release.Image = images[initialFleetVersion]
		Expect(createTestClusterWithReservation(specCtx, cluster)).To(Succeed())

		sim := newHostedFleetSimulator(dynamoDBCli, mc, versions)
		mock := sim.AddCluster(string(cluster.UID), fleetBehavior(fixture))
		awaitDesiredRelease := func(version string) {
			Eventually(func(g Gomega) {
				g.Expect(sim.ObserveDesires(specCtx)).To(Succeed())
				g.Expect(mock.Hosted).NotTo(BeNil())
				g.Expect(mock.Hosted.Spec.Release.Image).To(Equal(images[version]))
			}).WithContext(specCtx).Should(Succeed())
		}
		awaitObservedRelease := func(version string) {
			// An apply notification can also trigger a reconcile. Require the
			// read poller to route this exact completion as well.
			want, err := json.Marshal(mock.Hosted)
			Expect(err).NotTo(HaveOccurred())
			Eventually(func(g Gomega) {
				payload, routed := routedReads.Load(mock.ReadID)
				g.Expect(routed).To(BeTrue(), "read poller did not route %s", mock.ReadID)
				g.Expect(payload).To(MatchJSON(want))
				var observed seaplanev1alpha1.Cluster
				g.Expect(k8sClient.Get(specCtx, client.ObjectKeyFromObject(cluster), &observed)).To(Succeed())
				g.Expect(observed.Status.Version).To(Equal(version))
				g.Expect(observed.Status.Phase).To(Equal(seaplanev1alpha1.ClusterPhaseReady))
				available := meta.FindStatusCondition(observed.Status.Conditions, "Available")
				g.Expect(available).NotTo(BeNil())
				g.Expect(available.Status).To(Equal(metav1.ConditionTrue))
				g.Expect(available.Reason).To(Equal(string(hostedCompleted)))
				g.Expect(available.ObservedGeneration).To(Equal(mock.Hosted.Generation))
			}).WithContext(specCtx).Should(Succeed())
		}

		awaitDesiredRelease(initialFleetVersion)
		Expect(sim.Advance(specCtx, mock.Behavior.InstallAfter-time.Second)).To(Succeed())
		Expect(readSimulatedHostedCluster(specCtx, mc, mock.ReadID).Status.ControlPlaneVersion.History[0].State).To(Equal(configv1.PartialUpdate))
		Expect(sim.Advance(specCtx, time.Second)).To(Succeed())
		awaitObservedRelease(initialFleetVersion)
		installed := readSimulatedHostedCluster(specCtx, mc, mock.ReadID)

		key := seaplanev1alpha1.ChannelKey(cluster.Spec.Channel)
		DeferCleanup(func(ctx SpecContext) error {
			channel := &seaplanev1alpha1.Channel{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}}
			return client.IgnoreNotFound(k8sClient.Delete(ctx, channel))
		})
		channelController := &controller.ChannelReconciler{Client: k8sClient, Channels: []seaplanev1alpha1.Channel{{
			ObjectMeta: metav1.ObjectMeta{Name: key.Name},
			Status: seaplanev1alpha1.ChannelStatus{Default: &seaplanev1alpha1.ChannelRelease{
				Version: targetFleetVersion, Image: images[targetFleetVersion],
			}},
		}}}
		Expect(channelController.Reconcile(specCtx)).To(Succeed())
		var published seaplanev1alpha1.Channel
		Expect(k8sClient.Get(specCtx, key, &published)).To(Succeed())
		Expect(published.Status.Default).To(Equal(channelController.Channels[0].Status.Default))
		upgrade := &controller.UpgradeReconciler{Client: k8sClient, Clock: sim.Clock.Now, MinReady: time.Minute}
		Expect(upgrade.Reconcile(specCtx)).To(Succeed())
		awaitDesiredRelease(targetFleetVersion)
		progress := readSimulatedHostedCluster(specCtx, mc, mock.ReadID)
		Expect(progress.Status.ControlPlaneVersion.History[0].State).To(Equal(configv1.PartialUpdate))
		Expect(progress.Generation).To(Equal(installed.Generation + 1))
		Expect(progress.Status.ControlPlaneVersion.History[1].Version).To(Equal(initialFleetVersion))

		// Replay an old callback after the new image is already desired. Only
		// the simulator's current attempt should complete when the clock advances.
		Expect(sim.WriteStatus(specCtx, mock.ReadID, installed)).To(Succeed())
		Expect(sim.ObserveDesires(specCtx)).To(Succeed())
		Expect(sim.Advance(specCtx, mock.Behavior.UpgradeAfter-time.Second)).To(Succeed())
		stale := readSimulatedHostedCluster(specCtx, mc, mock.ReadID)
		Expect(stale.Status.ControlPlaneVersion.ObservedGeneration).To(Equal(installed.Status.ControlPlaneVersion.ObservedGeneration))
		Expect(stale.Status.ControlPlaneVersion.History[0].Version).To(Equal(initialFleetVersion))

		Expect(sim.Advance(specCtx, time.Second)).To(Succeed())
		completed := readSimulatedHostedCluster(specCtx, mc, mock.ReadID)
		Expect(completed.Status.ControlPlaneVersion.History[0].State).To(Equal(configv1.CompletedUpdate))
		Expect(completed.Status.ControlPlaneVersion.History[0].Version).To(Equal(targetFleetVersion))
		Expect(completed.Status.ControlPlaneVersion.ObservedGeneration).To(Equal(progress.Status.ControlPlaneVersion.ObservedGeneration))
		awaitObservedRelease(targetFleetVersion)
		Expect(upgrade.Reconcile(specCtx)).To(Succeed())
		var upgraded seaplanev1alpha1.Cluster
		Expect(k8sClient.Get(specCtx, client.ObjectKeyFromObject(cluster), &upgraded)).To(Succeed())
		Expect(upgraded.Spec.HostedCluster.Release.Image).To(Equal(images[targetFleetVersion]))
		Expect(upgraded.Status.Upgrade.SuccessfulAt).NotTo(BeNil())
		Expect(upgraded.Status.Upgrade.SoakedAt).To(BeNil())
		Expect(sim.Advance(specCtx, time.Minute)).To(Succeed())
		restarted := &controller.UpgradeReconciler{Client: k8sClient, Clock: sim.Clock.Now, MinReady: time.Minute}
		Expect(restarted.Reconcile(specCtx)).To(Succeed())
		Expect(k8sClient.Get(specCtx, client.ObjectKeyFromObject(cluster), &upgraded)).To(Succeed())
		Expect(upgraded.Status.Upgrade.SoakedAt).NotTo(BeNil())
	}, SpecTimeout(time.Minute))

	It("replays a 100-cluster mixed scenario twice", func(specCtx SpecContext) {
		first := replayMixedFleet(specCtx, 100, "first")
		second := replayMixedFleet(specCtx, 100, "second")
		Expect(second).To(Equal(first))
	}, SpecTimeout(5*time.Minute))

	It("honors each management cluster's cap across schedulers and keeps in-flight targets through an exclusion", func(ctx SpecContext) {
		storage := newFleetDB(ctx, "managed")
		fixture, err := loadFleetFixture()
		Expect(err).NotTo(HaveOccurred())
		images, _ := fleetReleaseImages(fixture)
		fixtureReplay := newFleetFixtureReplay(fixture)
		DeferCleanup(fixtureReplay.server.Close)
		proof := make(map[string]controller.PromotionEvidence, len(images))
		for version, image := range images {
			proof[version] = controller.PromotionEvidence{Image: image, Passed: true}
		}
		key := seaplanev1alpha1.ChannelKey("stable-4.20")
		catalog, err := controller.NewReleaseCatalog(controller.ReleaseCatalogConfig{
			CincinnatiURL: fixtureReplay.server.URL, DiscoveryChannels: []string{key.Name}, Evidence: proof,
			Rules: []controller.ReleaseChannelRule{{Match: `stable-4\.20`}},
		}, fixtureReplay.server.Client())
		Expect(err).NotTo(HaveOccurred())
		publish := &controller.ChannelReconciler{Client: storage, Catalog: catalog}
		var keys []client.ObjectKey
		for index, placement := range []string{"mc01", "mc01", "mc02", "mc02"} {
			cluster := newTestCluster(fmt.Sprintf("managed-%d", index))
			cluster.Spec.Channel = key.Name
			cluster.Spec.HostedCluster.Release.Image = images[initialFleetVersion]
			Expect(storage.Create(ctx, cluster)).To(Succeed())
			cluster.Status.PlacementRef = &seaplanev1alpha1.PlacementReference{ManagementCluster: placement}
			cluster.Status.Phase = seaplanev1alpha1.ClusterPhaseReady
			cluster.Status.Version = initialFleetVersion
			cluster.Status.Conditions = []metav1.Condition{{Type: "Available", Status: metav1.ConditionTrue, Reason: "Ready"}}
			cluster.Status.CompletedRelease = &seaplanev1alpha1.CompletedRelease{
				ChannelRelease: seaplanev1alpha1.ChannelRelease{Version: initialFleetVersion, Image: images[initialFleetVersion]}, Healthy: true,
			}
			Expect(storage.Status().Update(ctx, cluster)).To(Succeed())
			keys = append(keys, client.ObjectKeyFromObject(cluster))
		}
		replay := func(name, want string) {
			for _, step := range fixture.Steps {
				if step.Name == name {
					step.Pin = nil
					Expect(fixtureReplay.apply(ctx, step, storage, keys[0])).To(Succeed())
				}
			}
			Expect(publish.Reconcile(ctx)).To(Succeed())
			var stream seaplanev1alpha1.Channel
			Expect(storage.Get(ctx, key, &stream)).To(Succeed())
			Expect(stream.Status.Default.Version).To(Equal(want))
		}
		replay(fixture.Steps[1].Name, targetFleetVersion)
		scheduler := func() *controller.UpgradeReconciler {
			return &controller.UpgradeReconciler{Client: storage, MaxConcurrent: 1}
		}
		var workers sync.WaitGroup
		var results [2]error
		for i := range results {
			workers.Go(func() { results[i] = scheduler().Reconcile(ctx) })
		}
		workers.Wait()
		Expect(results).To(Equal([2]error{}))
		assertTargets := func(mc01Version string) map[string]client.ObjectKey {
			versions := map[string]string{"mc01": mc01Version, "mc02": targetFleetVersion}
			claims, err := scheduler().Reservations(ctx)
			Expect(err).NotTo(HaveOccurred())
			Expect(claims).To(HaveLen(len(versions)))
			targeted := make(map[string]client.ObjectKey)
			for _, key := range keys {
				var cluster seaplanev1alpha1.Cluster
				Expect(storage.Get(ctx, key, &cluster)).To(Succeed())
				if upgrade := cluster.Status.Upgrade; upgrade != nil {
					placement := cluster.Status.PlacementRef.ManagementCluster
					Expect(upgrade.ManagementCluster).To(Equal(placement))
					Expect(claims[string(cluster.UID)].ManagementCluster).To(Equal(placement))
					Expect(targeted).NotTo(HaveKey(placement))
					targeted[placement] = key
					version := versions[placement]
					Expect(upgrade.Target.Version).To(Equal(version))
					Expect(cluster.Spec.HostedCluster.Release.Image).To(Equal(images[version]))
				}
			}
			Expect(targeted).To(HaveLen(2))
			return targeted
		}
		targeted := assertTargets(targetFleetVersion)
		replay(fixture.Steps[2].Name, initialFleetVersion)
		Expect(scheduler().Reconcile(ctx)).To(Succeed())
		Expect(assertTargets(targetFleetVersion)).To(Equal(targeted))
		Expect(fixtureReplay.apply(ctx, fixture.Steps[2], storage, targeted["mc01"])).To(Succeed())
		Expect(scheduler().Reconcile(ctx)).To(Succeed())
		Expect(assertTargets(initialFleetVersion)).To(Equal(targeted))
	}, SpecTimeout(time.Minute))

	It("measures the 1000-cluster mixed scenario", func(specCtx SpecContext) {
		if os.Getenv("SEAPLANE_FLEET_SIM_BENCHMARK") != "1" {
			Skip("set SEAPLANE_FLEET_SIM_BENCHMARK=1 for the 1000-cluster run")
		}
		replayMixedFleet(specCtx, 1000, "benchmark")
	}, SpecTimeout(5*time.Minute))
})

func fleetReleaseImages(fixture fleetFixture) (imagesByVersion, versionsByImage map[string]string) {
	var graph fixtureGraph
	Expect(json.Unmarshal(fixture.Cincinnati["published"][fleetGraphQuery], &graph)).To(Succeed())
	imagesByVersion, versionsByImage = make(map[string]string), make(map[string]string)
	for _, node := range graph.Nodes {
		imagesByVersion[node.Version], versionsByImage[node.Payload] = node.Payload, node.Version
	}
	Expect(imagesByVersion).To(HaveKey(initialFleetVersion))
	Expect(imagesByVersion).To(HaveKey(targetFleetVersion))
	return imagesByVersion, versionsByImage
}

func fleetBehavior(fixture fleetFixture) mockClusterBehavior {
	return mockClusterBehavior{
		InstallAfter: time.Duration(fixture.InstallSeconds) * time.Second,
		UpgradeAfter: time.Duration(fixture.UpgradeSeconds) * time.Second,
	}
}

func setFleetImage(ctx context.Context, c client.Client, key client.ObjectKey, image string) error {
	return retry.RetryOnConflict(retry.DefaultRetry, func() error {
		var cluster seaplanev1alpha1.Cluster
		if err := c.Get(ctx, key, &cluster); err != nil {
			return err
		}
		cluster.Spec.HostedCluster.Release.Image = image
		return c.Update(ctx, &cluster)
	})
}

func readSimulatedHostedCluster(ctx context.Context, managementCluster, readID string) *hypershiftv1beta1.HostedCluster {
	status, err := dynamoCli.GetReadDesireStatus(ctx, dynamo.StatusPrefix(managementCluster), readID)
	Expect(err).NotTo(HaveOccurred())
	Expect(status.KubeContent).NotTo(BeNil())
	var hosted hypershiftv1beta1.HostedCluster
	Expect(json.Unmarshal(status.KubeContent.Raw, &hosted)).To(Succeed())
	Expect(hosted.Status.ControlPlaneVersion.History).NotTo(BeEmpty())
	return &hosted
}

func replayMixedFleet(ctx context.Context, count int, run string) []map[string]hostedPhase {
	start := time.Now()
	lastStep := "setup"
	var sim *hostedFleetSimulator
	defer func() {
		waiting := 0
		if sim != nil {
			for _, cluster := range sim.Clusters {
				if cluster.Hosted == nil || cluster.Hosted.Status.ControlPlaneVersion.History[0].State == configv1.PartialUpdate {
					waiting++
				}
			}
		}
		AddReportEntry(fmt.Sprintf("fleet simulation %d clusters (%s)", count, run),
			fmt.Sprintf("%s through %s (%d partial or pending)", time.Since(start).Round(time.Millisecond), lastStep, waiting))
	}()
	fixture, err := loadFleetFixture()
	Expect(err).NotTo(HaveOccurred())
	images, versions := fleetReleaseImages(fixture)
	replay := newFleetFixtureReplay(fixture)
	DeferCleanup(replay.server.Close)

	// Each run uses its own schema and DynamoDB tables. Calling the same
	// reconciler directly makes delivery deterministic and avoids poll delays.
	storage := newFleetDB(ctx, run)
	managementCluster := "test-mc-fleet-" + run
	createTables(ctx, dynamoDBCli, managementCluster)
	reconciler := &controller.ClusterReconciler{
		Client: storage, Scheme: mgr.GetScheme(), Dynamo: dynamo.NewClient(dynamoDBCli),
		DisablePreflight: true, // The isolated fleet has no preflight controller.
		RegionalConfig:   render.RegionalConfig{BaseDomainSuffix: "e2e.example.com", AWSRegion: "us-east-1"},
	}
	sim = newHostedFleetSimulator(dynamoDBCli, managementCluster, versions)
	Expect(fixture.ClusterProfiles).NotTo(BeEmpty())
	keys := make([]client.ObjectKey, 0, count)
	for index := range count {
		cluster := seedFleetCluster(ctx, storage, managementCluster, index, images[initialFleetVersion])
		keys = append(keys, client.ObjectKeyFromObject(cluster))
		behavior := fleetBehavior(fixture)
		profile := fixture.ClusterProfiles[index%len(fixture.ClusterProfiles)]
		behavior.Releases = make(map[string][]hostedStatusEvent, len(profile))
		for version, changes := range profile {
			// An explicitly empty list is a stall. An absent key uses the default duration.
			events := make([]hostedStatusEvent, 0, len(changes))
			for _, change := range changes {
				events = append(events, hostedStatusEvent{After: time.Duration(change.AfterSeconds) * time.Second, Phase: change.Phase})
			}
			behavior.Releases[version] = events
		}
		sim.AddCluster(string(cluster.UID), behavior)
	}
	// First pass adds the Cluster finalizers; the baseline step renders desires.
	reconcileSimulatedFleet(ctx, reconciler, keys, "initial finalizers")
	acknowledged := make(map[string]string)
	var totals []map[hostedPhase]int
	var outcomes []map[string]hostedPhase
	for index, step := range fixture.Steps {
		lastStep = step.Name
		By(fmt.Sprintf("replaying %s for %d clusters", step.Name, count))
		Expect(replay.apply(ctx, step, storage, keys[0])).To(Succeed())
		assertFixtureInputs(ctx, replay, step.Name, storage, keys[0])
		if step.DesiredVersion != "" {
			// Explicitly deliver the chosen image. The new controllers will own
			// this decision after Phase 0.
			image, known := images[step.DesiredVersion]
			Expect(known).To(BeTrue(), "no image fixture for %s", step.DesiredVersion)
			for _, key := range keys {
				Expect(setFleetImage(ctx, storage, key, image)).To(Succeed(), "set image on %s", key)
			}
		}
		advanceBy := time.Duration(step.AdvanceSeconds) * time.Second
		if index == 0 || step.DesiredVersion != "" {
			reconcileSimulatedFleet(ctx, reconciler, keys, step.Name+" desire")
			Expect(sim.ObserveDesires(ctx)).To(Succeed(), "read desires at %s", step.Name)
			Expect(acknowledgeApplyDesires(ctx, dynamoDBCli, managementCluster, acknowledged)).To(Succeed())
		}
		if index == 0 {
			advanceBy = fleetBehavior(fixture).InstallAfter
		}
		Expect(sim.Advance(ctx, advanceBy)).To(Succeed(), "advance clock at %s", step.Name)
		reconcileSimulatedFleet(ctx, reconciler, keys, step.Name+" status")
		phases, counts := fleetOutcomes(ctx, storage, sim, count, step.Name)
		outcomes = append(outcomes, phases)
		totals = append(totals, counts)
	}
	group := count / 5
	Expect(totals).To(Equal([]map[hostedPhase]int{
		{hostedCompleted: count},
		{hostedProgressing: count},
		{hostedCompleted: 2 * group, hostedProgressing: 2 * group, hostedFailed: group},
		{hostedCompleted: 2 * group, hostedProgressing: group, hostedFailed: group, hostedUnhealthy: group},
	}))
	return outcomes
}

func newFleetDB(ctx context.Context, run string) client.Client {
	schema, ok := map[string]struct{ name, create string }{
		"first":     {"fleet_sim_first", "CREATE SCHEMA fleet_sim_first"},
		"second":    {"fleet_sim_second", "CREATE SCHEMA fleet_sim_second"},
		"managed":   {"fleet_sim_managed", "CREATE SCHEMA fleet_sim_managed"},
		"benchmark": {"fleet_sim_benchmark", "CREATE SCHEMA fleet_sim_benchmark"},
	}[run]
	Expect(ok).To(BeTrue(), "unknown fleet replay %q", run)
	conn, err := pgx.Connect(ctx, postgresDSN)
	Expect(err).NotTo(HaveOccurred())
	defer func() { Expect(conn.Close(context.Background())).To(Succeed()) }()
	_, err = conn.Exec(ctx, schema.create)
	Expect(err).NotTo(HaveOccurred())

	dsn, err := url.Parse(postgresDSN)
	Expect(err).NotTo(HaveOccurred())
	query := dsn.Query()
	query.Set("search_path", schema.name)
	dsn.RawQuery = query.Encode()
	storage, closeStorage, err := seaplanedb.NewClient(seaplanedb.Options{Scheme: mgr.GetScheme(), DSN: dsn.String()})
	Expect(err).NotTo(HaveOccurred())
	DeferCleanup(closeStorage)
	return storage
}

func seedFleetCluster(ctx context.Context, c client.Client, managementCluster string, index int, image string) *seaplanev1alpha1.Cluster {
	cluster := newTestCluster(fmt.Sprintf("fleet-%04d", index))
	domain := cluster.Name + ".0.e2e.example.com"
	reservation := &seaplanev1alpha1.DNSReservation{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cluster.Namespace, Name: "dns-" + cluster.Name,
			Labels: map[string]string{seaplanev1alpha1.AccountIDLabel: cluster.Spec.AccountID},
		},
		Status: seaplanev1alpha1.DNSReservationStatus{
			Phase: seaplanev1alpha1.DNSReservationPhaseReady, BaseDomain: domain, InternalHostedClusterName: cluster.Name,
		},
	}
	Expect(c.Create(ctx, reservation)).To(Succeed())
	cluster.Spec.HostedClusterName = reservation.Status.InternalHostedClusterName
	cluster.Spec.DNSReservationID = string(reservation.UID)
	cluster.Spec.HostedCluster.Release.Image = image
	cluster.Status.BaseDomain = domain
	Expect(c.Create(ctx, cluster)).To(Succeed())
	reservation.Labels[seaplanev1alpha1.ClaimedByClusterUIDLabel] = string(cluster.UID)
	Expect(c.Update(ctx, reservation)).To(Succeed())
	// Seed bound placement at scale. The single-cluster spec exercises real capacity allocation.
	placement := &seaplanev1alpha1.Placement{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: cluster.Namespace, Name: cluster.Name + ".placement",
			Labels: map[string]string{seaplanev1alpha1.ClusterUIDLabel: string(cluster.UID)},
		},
		Spec:   seaplanev1alpha1.PlacementSpec{ClusterName: cluster.Name, ManagementCluster: managementCluster, HCPSlot: 1},
		Status: seaplanev1alpha1.PlacementStatus{Phase: seaplanev1alpha1.PlacementPhaseBound},
	}
	Expect(controllerutil.SetControllerReference(cluster, placement, mgr.GetScheme())).To(Succeed())
	Expect(c.Create(ctx, placement)).To(Succeed())
	return cluster
}

func reconcileSimulatedFleet(ctx context.Context, reconciler *controller.ClusterReconciler, keys []client.ObjectKey, step string) {
	// Each key is reconciled once. Wait for the full wave before advancing the
	// fixture so wall-clock scheduling cannot change the simulated timeline.
	workers := min(8, len(keys))
	errs := make([]error, len(keys))
	var wave sync.WaitGroup
	for worker := range workers {
		wave.Go(func() {
			for index := worker; index < len(keys); index += workers {
				if err := ctx.Err(); err != nil {
					errs[index] = err
					return
				}
				_, errs[index] = reconciler.Reconcile(ctx, reconcile.Request{NamespacedName: keys[index]})
				if errs[index] != nil {
					return
				}
			}
		})
	}
	wave.Wait()
	for index, err := range errs {
		Expect(err).NotTo(HaveOccurred(), "%s: reconcile %s", step, keys[index])
	}
}

func fleetOutcomes(ctx context.Context, c client.Client, sim *hostedFleetSimulator, count int, step string) (map[string]hostedPhase, map[hostedPhase]int) {
	var fleet seaplanev1alpha1.ClusterList
	Expect(c.List(ctx, &fleet)).To(Succeed())
	Expect(fleet.Items).To(HaveLen(count))
	counts := make(map[hostedPhase]int)
	phases := make(map[string]hostedPhase, count)
	for _, cluster := range fleet.Items {
		mock := sim.Clusters[string(cluster.UID)]
		Expect(mock.Hosted).NotTo(BeNil(), "%s: no HostedCluster attempt for %s", step, cluster.Name)
		status := meta.FindStatusCondition(cluster.Status.Conditions, "Available")
		Expect(status).NotTo(BeNil(), "%s: missing HostedCluster feedback for %s", step, cluster.Name)
		wantStatus := meta.FindStatusCondition(mock.Hosted.Status.Conditions, "Available")
		Expect(wantStatus).NotTo(BeNil(), "%s: missing simulated health for %s", step, cluster.Name)
		Expect(status.Status).To(Equal(wantStatus.Status), "%s: availability of %s", step, cluster.Name)
		Expect(status.Reason).To(Equal(wantStatus.Reason), "%s: reason of %s", step, cluster.Name)
		observed := mock.Hosted.Status.ControlPlaneVersion.History[0]
		if observed.State == configv1.CompletedUpdate {
			Expect(cluster.Status.Version).To(Equal(observed.Version), "%s: version of %s", step, cluster.Name)
		}
		wantDegraded := meta.IsStatusConditionTrue(mock.Hosted.Status.Conditions, "Degraded")
		Expect(meta.IsStatusConditionTrue(cluster.Status.Conditions, "Degraded")).To(Equal(wantDegraded), "%s: health of %s", step, cluster.Name)
		phases[cluster.Name] = hostedPhase(status.Reason)
		counts[phases[cluster.Name]]++
	}
	return phases, counts
}

func assertFixtureInputs(ctx context.Context, replay *fleetFixtureReplay, step string, c client.Client, pinTarget client.ObjectKey) {
	var graph fixtureGraph
	Expect(replay.getJSON(ctx, fleetGraphPath+"?"+fleetGraphQuery, &graph)).To(Succeed())
	var tags []struct {
		Phase string `json:"phase"`
	}
	Expect(replay.getJSON(ctx, fleetSippyPath+"?"+fleetSippyQuery, &tags)).To(Succeed())
	var cluster seaplanev1alpha1.Cluster
	Expect(c.Get(ctx, pinTarget, &cluster)).To(Succeed())
	inputs := replay.inputs.Load()
	switch step {
	case "baseline":
		Expect(graph.Nodes).To(HaveLen(1))
		Expect(tags).To(HaveLen(1))
		Expect(tags[0].Phase).To(Equal("Accepted"))
		Expect(inputs.gitOps.Revision).To(Equal("initial"))
	case "published":
		Expect(graph.Nodes).To(HaveLen(2))
		Expect(graph.Edges).To(Equal([][2]int{{0, 1}}))
		Expect(tags).To(HaveLen(2))
		Expect(tags[0].Phase).To(Equal("Rejected"))
		Expect(inputs.ci[targetFleetVersion]).To(Equal("pending"))
	case "excluded":
		Expect(graph.Edges).To(BeEmpty())
		Expect(graph.ConditionalEdges).To(HaveLen(1))
		Expect(cluster.Labels).To(HaveKeyWithValue(fleetPinLabel, initialFleetVersion))
	case "restored":
		Expect(graph.Edges).To(Equal([][2]int{{0, 1}}))
		Expect(graph.ConditionalEdges).To(BeEmpty())
		Expect(cluster.Labels).NotTo(HaveKey(fleetPinLabel))
		Expect(inputs.gitOps).To(Equal(fleetGitOps{Revision: "hotfix", MinVersion: targetFleetVersion}))
		Expect(inputs.ci[targetFleetVersion]).To(Equal("passed"))
	default:
		Fail("unexpected fixture step " + step)
	}
}
