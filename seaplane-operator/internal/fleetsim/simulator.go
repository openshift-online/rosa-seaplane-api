// Package fleetsim simulates managed clusters at the DynamoDB desire boundary.
package fleetsim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamodbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	configv1 "github.com/openshift/api/config/v1"
	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clocktesting "k8s.io/utils/clock/testing"

	dynamo "github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	hd "github.com/openshift-online/rosa-seaplane-kube-applier/seaplane-dynamo/dynamodb"
)

type Behavior struct {
	InstallAfter, UpgradeAfter time.Duration
	// An empty script leaves the release in progress indefinitely.
	Releases map[string][]StatusEvent
}

type Phase string

const (
	Progressing Phase = "Progressing"
	Completed   Phase = "Completed"
	Failed      Phase = "Failed"
	Unhealthy   Phase = "Unhealthy"
)

type StatusEvent struct {
	After time.Duration
	Phase Phase
}

type Failure string

const (
	Stall         Failure = "stall"
	BeforeHealthy Failure = "before-healthy"
	DuringSoak    Failure = "during-soak"
)

// ErrFailureNotReady means a fault is armed or scheduled but has not fired.
var ErrFailureNotReady = errors.New("the next upgrade failure has not fired yet")

// ErrPartialObservation means the scan succeeded but individual attempts failed.
var ErrPartialObservation = errors.New("some HostedCluster desires could not be applied")

type HostedCluster struct {
	Behavior  Behavior
	ReadID    string
	Hosted    *hypershiftv1beta1.HostedCluster
	Armed     Failure
	Active    Failure
	Triggered bool
	started   time.Time
	pending   []StatusEvent
	soakDelay time.Duration
}

func (c *HostedCluster) Arm(failure Failure, soakDelay time.Duration) error {
	switch failure {
	case "", Stall, BeforeHealthy, DuringSoak:
		c.Armed, c.soakDelay = failure, soakDelay
		return nil
	default:
		return fmt.Errorf("unknown failure %q", failure)
	}
}

// Forget removes the simulator's state after a Cluster has been deleted.
func (s *Simulator) Forget(uid string) {
	delete(s.Clusters, uid)
	s.clusterOrder = slices.DeleteFunc(s.clusterOrder, func(id string) bool { return id == uid })
}

func (s *Simulator) Recover(ctx context.Context, uid string) error {
	cluster := s.Clusters[uid]
	if cluster == nil || (cluster.Active == "" && cluster.Armed == "") {
		return fmt.Errorf("cluster has no injected failure to recover")
	}
	if !cluster.Triggered {
		return ErrFailureNotReady
	}
	hosted := cluster.Hosted.DeepCopy()
	applyHostedPhase(hosted, Completed, metav1.NewTime(s.Clock.Now()))
	if err := s.WriteStatus(ctx, cluster.ReadID, hosted); err != nil {
		return err
	}
	cluster.Hosted, cluster.Active, cluster.Triggered, cluster.pending = hosted, "", false, nil
	return nil
}

// Simulator implements the management side of the DynamoDB desire protocol.
// Callers serialize changes and advance its clock between controller steps.
type Simulator struct {
	db                *dynamodb.Client
	managementCluster string
	Clock             *clocktesting.FakeClock
	VersionsByImage   map[string]string
	Clusters          map[string]*HostedCluster // Cluster UID
	clusterOrder      []string                  // fixture order, independent of DynamoDB page order
}

func New(db *dynamodb.Client, managementCluster string, versionsByImage map[string]string, now time.Time) *Simulator {
	return &Simulator{
		db: db, managementCluster: managementCluster, VersionsByImage: versionsByImage,
		Clock:    clocktesting.NewFakeClock(now),
		Clusters: make(map[string]*HostedCluster),
	}
}

func (s *Simulator) AddCluster(uid string, behavior Behavior) *HostedCluster {
	cluster := &HostedCluster{Behavior: behavior}
	s.Clusters[uid] = cluster
	s.clusterOrder = append(s.clusterOrder, uid)
	return cluster
}

func (s *Simulator) ObserveDesires(ctx context.Context) error {
	specs := dynamo.SpecsPrefix(s.managementCluster)
	readDesires, err := scanDesireTable(ctx, s.db, specs+dynamo.TableSuffixReadDesires)
	if err != nil {
		return err
	}
	readIDs := make(map[string]string, len(readDesires))
	for _, item := range readDesires {
		if AttributeString(item, "spec", "targetItem", "resource") == "hostedclusters" {
			readIDs[AttributeString(item, "spec", "clusterID")] = AttributeString(item, "documentID")
		}
	}
	applyDesires, err := scanDesireTable(ctx, s.db, specs+dynamo.TableSuffixApplyDesires)
	if err != nil {
		return err
	}
	hostedDesires := make(map[string]string, len(s.Clusters))
	for _, item := range applyDesires {
		uid := AttributeString(item, "spec", "clusterID")
		if readIDs[uid] != "" && AttributeString(item, "spec", "targetItem", "resource") == "hostedclusters" &&
			AttributeString(item, "spec", "type") == string(dynamo.ApplyDesireTypeServerSideApply) {
			hostedDesires[uid] = AttributeString(item, "spec_kubeContent")
		}
	}
	var failures []error
	for _, uid := range s.clusterOrder {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		payload, seen := hostedDesires[uid]
		if !seen {
			continue
		}
		var hosted hypershiftv1beta1.HostedCluster
		if err := json.Unmarshal([]byte(payload), &hosted); err != nil {
			failures = append(failures, fmt.Errorf("decode HostedCluster desire for %s: %w", uid, err))
			continue
		}
		cluster, readID := s.Clusters[uid], readIDs[uid]
		if cluster.Hosted != nil && cluster.Hosted.Spec.Release.Image == hosted.Spec.Release.Image && cluster.ReadID == readID {
			continue
		}
		if err := s.startAttempt(ctx, cluster, &hosted, readID); err != nil {
			failures = append(failures, fmt.Errorf("start HostedCluster attempt for %s: %w", uid, err))
		}
	}
	if len(failures) > 0 {
		return fmt.Errorf("%w: %w", ErrPartialObservation, errors.Join(failures...))
	}
	return nil
}

func (s *Simulator) startAttempt(ctx context.Context, cluster *HostedCluster, hosted *hypershiftv1beta1.HostedCluster, readID string) error {
	image := hosted.Spec.Release.Image
	version, ok := s.VersionsByImage[image]
	if !ok {
		return fmt.Errorf("no version fixture for image %q", image)
	}
	started := s.Clock.Now()
	stamp := metav1.NewTime(started)
	hosted.Generation = 1
	history := []hypershiftv1beta1.ControlPlaneUpdateHistory{{State: configv1.PartialUpdate, StartedTime: stamp, Version: version, Image: image}}
	delay := cluster.Behavior.InstallAfter
	if cluster.Hosted != nil {
		delay = cluster.Behavior.UpgradeAfter
		hosted.Generation = cluster.Hosted.Generation + 1
		history = append(history, cluster.Hosted.Status.ControlPlaneVersion.History...)
		if history[1].CompletionTime.IsZero() {
			history[1].CompletionTime = stamp
		}
	}
	hosted.Status.ControlPlaneVersion = hypershiftv1beta1.ControlPlaneVersionStatus{
		Desired:            configv1.Release{Version: version, Image: image},
		ObservedGeneration: hosted.Generation,
		History:            history,
	}
	applyHostedPhase(hosted, Progressing, stamp)
	if err := s.WriteStatus(ctx, readID, hosted); err != nil {
		return err
	}
	pending, overridden := cluster.Behavior.Releases[version]
	if !overridden {
		pending = []StatusEvent{{After: delay, Phase: Completed}}
	}
	if cluster.Hosted != nil {
		cluster.Active, cluster.Armed = cluster.Armed, ""
		cluster.Triggered = cluster.Active == Stall
		switch cluster.Active {
		case Stall:
			pending = nil
		case BeforeHealthy:
			pending = []StatusEvent{{After: delay, Phase: Failed}}
		case DuringSoak:
			pending = []StatusEvent{{After: delay, Phase: Completed}, {After: delay + cluster.soakDelay, Phase: Unhealthy}}
		}
	}
	cluster.ReadID, cluster.Hosted, cluster.started, cluster.pending = readID, hosted, started, pending
	return nil
}

func (s *Simulator) Advance(ctx context.Context, by time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.Clock.Step(by)
	var failures []error
	for _, uid := range s.clusterOrder {
		cluster := s.Clusters[uid]
		for len(cluster.pending) > 0 {
			if err := ctx.Err(); err != nil {
				return errors.Join(append(failures, err)...)
			}
			event := cluster.pending[0]
			when := cluster.started.Add(event.After)
			if when.After(s.Clock.Now()) {
				break
			}
			status := cluster.Hosted.DeepCopy()
			applyHostedPhase(status, event.Phase, metav1.NewTime(when))
			if err := s.WriteStatus(ctx, cluster.ReadID, status); err != nil {
				failures = append(failures, fmt.Errorf("send %s HostedCluster status for %s: %w", event.Phase, uid, err))
				break // Retry this event before any later event for this cluster.
			}
			cluster.Hosted = status
			cluster.pending = cluster.pending[1:]
			if (cluster.Active == BeforeHealthy && event.Phase == Failed) ||
				(cluster.Active == DuringSoak && event.Phase == Unhealthy) {
				cluster.Triggered = true
			}
		}
	}
	return errors.Join(failures...)
}

func applyHostedPhase(hosted *hypershiftv1beta1.HostedCluster, phase Phase, when metav1.Time) {
	available := metav1.ConditionFalse
	degraded := metav1.ConditionFalse
	history := hosted.Status.ControlPlaneVersion.History
	if phase == Completed {
		available = metav1.ConditionTrue
		if history[0].State != configv1.CompletedUpdate {
			history[0].State, history[0].CompletionTime = configv1.CompletedUpdate, when
		}
	}
	if phase == Progressing && len(history) > 1 && history[1].State == configv1.CompletedUpdate {
		available = metav1.ConditionTrue
	}
	if phase == Failed || phase == Unhealthy {
		degraded = metav1.ConditionTrue
	}
	hosted.Status.Conditions = []metav1.Condition{
		{Type: "Available", Status: available, Reason: string(phase), ObservedGeneration: hosted.Generation, LastTransitionTime: when},
		{Type: "Degraded", Status: degraded, Reason: string(phase), ObservedGeneration: hosted.Generation, LastTransitionTime: when},
	}
}

func (s *Simulator) WriteStatus(ctx context.Context, readID string, hosted *hypershiftv1beta1.HostedCluster) error {
	payload, err := json.Marshal(hosted)
	if err != nil {
		return fmt.Errorf("encode HostedCluster status: %w", err)
	}
	return putDesireStatus(ctx, s.db, dynamo.StatusPrefix(s.managementCluster)+dynamo.TableSuffixReadDesires, readID,
		"status_kubeContent", &dynamodbtypes.AttributeValueMemberS{Value: string(payload)})
}

func scanDesireTable(ctx context.Context, db *dynamodb.Client, table string) ([]map[string]dynamodbtypes.AttributeValue, error) {
	paginator := dynamodb.NewScanPaginator(db, &dynamodb.ScanInput{TableName: aws.String(table), ConsistentRead: aws.Bool(true)})
	var items []map[string]dynamodbtypes.AttributeValue
	for paginator.HasMorePages() {
		page, err := paginator.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("scan %s: %w", table, err)
		}
		items = append(items, page.Items...)
	}
	return items, nil
}

// Passing a revision map lets a simulation acknowledge only changed desires.
func AcknowledgeApplyDesires(ctx context.Context, db *dynamodb.Client, managementCluster string, acknowledged map[string]string) error {
	items, err := scanDesireTable(ctx, db, dynamo.SpecsPrefix(managementCluster)+dynamo.TableSuffixApplyDesires)
	if err != nil {
		return err
	}
	table := dynamo.StatusPrefix(managementCluster) + dynamo.TableSuffixApplyDesires
	var failures []error
	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(failures, err)...)
		}
		docID := AttributeString(item, "documentID")
		updatedAt := AttributeString(item, "updateTime")
		revision := AttributeString(item, "specHash") + "/" + updatedAt
		if acknowledged[docID] == revision {
			continue
		}
		observed, err := time.Parse(time.RFC3339, updatedAt)
		if err != nil {
			failures = append(failures, fmt.Errorf("parse updateTime for desire %s: %w", docID, err))
			continue
		}
		status, err := attributevalue.MarshalMap(dynamo.ApplyDesireStatus{
			ObservedDesireUpdateTime: observed,
			Conditions: []metav1.Condition{{
				Type: dynamo.DesireConditionSuccessful, Status: metav1.ConditionTrue,
				Reason: "NoErrors", LastTransitionTime: metav1.Now(),
			}},
		})
		if err != nil {
			failures = append(failures, fmt.Errorf("marshal status for desire %s: %w", docID, err))
			continue
		}
		if err := putDesireStatus(ctx, db, table, docID, "status", &dynamodbtypes.AttributeValueMemberM{Value: status}); err != nil {
			failures = append(failures, err)
			continue
		}
		if acknowledged != nil {
			acknowledged[docID] = revision
		}
	}
	return errors.Join(failures...)
}

func putDesireStatus(ctx context.Context, db *dynamodb.Client, table, docID, attribute string, value dynamodbtypes.AttributeValue) error {
	// The watcher deduplicates by document ID and update time. Preserve
	// subsecond precision when several scenario events arrive in one poll.
	_, err := db.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(table),
		Item: map[string]dynamodbtypes.AttributeValue{
			"documentID": &dynamodbtypes.AttributeValueMemberS{Value: docID},
			"updateTime": &dynamodbtypes.AttributeValueMemberS{Value: time.Now().UTC().Format("2006-01-02T15:04:05.000000000Z")},
			"shard":      &dynamodbtypes.AttributeValueMemberS{Value: hd.ComputeShardDefault(docID)},
			attribute:    value,
		},
	})
	if err != nil {
		return fmt.Errorf("put %s/%s: %w", table, docID, err)
	}
	return nil
}
