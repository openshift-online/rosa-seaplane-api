package upgradelab

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/controller"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const tickSize = time.Second

type timing struct {
	Slots                 int `json:"slots"`
	InstallSeconds        int `json:"installSeconds"`
	UpgradeSeconds        int `json:"upgradeSeconds"`
	SoakSeconds           int `json:"soakSeconds"`
	TimeoutSeconds        int `json:"timeoutSeconds"`
	DefaultProvisionCount int `json:"defaultProvisionCount,omitempty"`
}

func defaultSettings() timing {
	return timing{Slots: 5, InstallSeconds: 3, UpgradeSeconds: 5, SoakSeconds: 6, TimeoutSeconds: 15, DefaultProvisionCount: 10}
}

func (t timing) validate() error {
	if t.Slots < 1 || t.Slots > maxFleet {
		return fmt.Errorf("slot limit must be between 1 and %d", maxFleet)
	}
	if t.DefaultProvisionCount < 1 || t.DefaultProvisionCount > maxFleet {
		return fmt.Errorf("default provision count must be between 1 and %d", maxFleet)
	}
	for _, seconds := range []int{t.InstallSeconds, t.UpgradeSeconds, t.TimeoutSeconds} {
		if seconds < 1 || seconds > 600 {
			return fmt.Errorf("install, upgrade and timeout must each be between 1 and 600 seconds")
		}
	}
	if t.SoakSeconds < 4 || t.SoakSeconds > 600 {
		return fmt.Errorf("soak must be between 4 and 600 seconds")
	}
	return nil
}

func seconds(n int) time.Duration { return time.Duration(n) * time.Second }

type lab struct {
	mu           sync.Mutex
	runID        string
	base         string
	client       client.Client
	api          http.Handler
	metrics      http.Handler
	monitor      *labMonitor
	dynamo       *dynamodb.Client
	source       *sources
	sim          *fleetsim.Simulator
	publisher    controller.ChannelReconciler
	scheduler    controller.UpgradeReconciler
	acknowledged map[string]string
	settings     timing
	started      time.Time
	calendarDays int
	nextName     int
	nextPublish  time.Time
	sourceError  string
	runError     string
	retryAdvance bool
	paused       bool
	ready        bool
	view         viewState
	timelines    map[string][]timelineEvent
	previous     map[string]string
	actions      []recordedAction
	replay       []recordedAction
	replayAt     time.Time
	replayWait   time.Duration
	replayError  string
}

// Catalog aging can jump days without skipping HostedCluster or soak events.
func (l *lab) catalogNow() time.Time {
	return l.sim.Clock.Now().UTC().AddDate(0, 0, l.calendarDays)
}

func (l *lab) applySchedulerSettings() {
	l.scheduler.MaxConcurrent = l.settings.Slots
	l.scheduler.MinReady = seconds(l.settings.SoakSeconds)
	l.scheduler.SuccessfulTimeout = seconds(l.settings.TimeoutSeconds)
	for _, cluster := range l.sim.Clusters {
		cluster.Behavior.UpgradeAfter = seconds(l.settings.UpgradeSeconds)
	}
}

func (l *lab) run(ctx context.Context) {
	ticker := time.NewTicker(tickSize)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			l.mu.Lock()
			l.tick(ctx, !l.paused)
			l.mu.Unlock()
		}
	}
}

func (l *lab) tick(ctx context.Context, advance bool) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	l.runError = ""
	if l.nextPublish.IsZero() || !l.sim.Clock.Now().Before(l.nextPublish) {
		if err := l.publishChannels(ctx); err != nil {
			// Keep the simulator running so the user can restore an offline source.
			l.sourceError = err.Error()
		}
	}
	if !advance {
		l.updateView(ctx)
		return
	}
	err := l.driveControllers(ctx)
	if err != nil {
		l.runError = err.Error()
	}
	l.applyReplay(ctx)
	l.updateView(ctx)
}

func (l *lab) publishChannels(ctx context.Context) error {
	l.sourceError = ""
	l.nextPublish = l.sim.Clock.Now().Add(5 * time.Second)
	l.ready = true
	return l.publisher.Reconcile(ctx)
}

func (l *lab) driveControllers(ctx context.Context) error {
	if err := fleetsim.AcknowledgeApplyDesires(ctx, l.dynamo, managementCluster, l.acknowledged); err != nil {
		return err
	}
	observeErr := l.sim.ObserveDesires(ctx)
	if observeErr != nil && !errors.Is(observeErr, fleetsim.ErrPartialObservation) {
		return observeErr
	}
	// Retry an undelivered status at the same simulated time. Give the
	// poller a tick to observe the recovery before scheduling again.
	if l.retryAdvance {
		err := l.sim.Advance(ctx, 0)
		l.retryAdvance = err != nil
		return errors.Join(observeErr, err)
	}
	if err := l.sim.Advance(ctx, tickSize); err != nil {
		l.retryAdvance = true
		return errors.Join(observeErr, err)
	}
	if observeErr != nil {
		return observeErr
	}
	return l.scheduler.Reconcile(ctx)
}

func (l *lab) applyReplay(ctx context.Context) {
	for len(l.replay) > 0 && l.sim.Clock.Now().Sub(l.replayAt).Milliseconds() >= l.replay[0].AfterMS {
		entry := l.replay[0]
		if _, err := l.perform(ctx, entry.Action); err != nil {
			if errors.Is(err, fleetsim.ErrFailureNotReady) && l.replayWait < 10*time.Minute {
				// Reservation order depends on generated cluster UIDs. Keep
				// later actions relative to when this particular fault fires.
				l.replayAt = l.replayAt.Add(tickSize)
				l.replayWait += tickSize
				return
			}
			l.recordPartialProvision(entry.Action, err)
			l.replayError = "replay stopped: " + err.Error()
			l.replay = nil
			return
		}
		l.replayWait = 0
		l.replay = l.replay[1:]
		l.record(entry.Action)
	}
}

func (l *lab) lookup(ctx context.Context, name string) (api.Cluster, error) {
	var cluster api.Cluster
	err := l.client.Get(ctx, client.ObjectKey{Namespace: namespace, Name: name}, &cluster)
	return cluster, err
}
