package integration

import (
	"context"
	"encoding/json"
	"fmt"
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

type mockClusterBehavior struct {
	installAfter, upgradeAfter time.Duration
	// An empty script leaves the release in progress indefinitely.
	releases map[string][]hostedStatusEvent
}

type hostedPhase string

const (
	hostedProgressing hostedPhase = "Progressing"
	hostedCompleted   hostedPhase = "Completed"
	hostedFailed      hostedPhase = "Failed"
	hostedUnhealthy   hostedPhase = "Unhealthy"
)

type hostedStatusEvent struct {
	after time.Duration
	phase hostedPhase
}

type mockHostedCluster struct {
	behavior mockClusterBehavior
	readID   string
	hosted   *hypershiftv1beta1.HostedCluster
	started  time.Time
	pending  []hostedStatusEvent
}

// hostedFleetSimulator implements the management side of the DynamoDB desire
// protocol. The test owns its clock and calls it between controller steps.
type hostedFleetSimulator struct {
	db                *dynamodb.Client
	managementCluster string
	clock             *clocktesting.FakeClock
	versionsByImage   map[string]string
	clusters          map[string]*mockHostedCluster // Cluster UID
	clusterOrder      []string                      // fixture order, independent of DynamoDB page order
}

func newHostedFleetSimulator(db *dynamodb.Client, managementCluster string, versionsByImage map[string]string) *hostedFleetSimulator {
	return &hostedFleetSimulator{
		db: db, managementCluster: managementCluster, versionsByImage: versionsByImage,
		clock:    clocktesting.NewFakeClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)),
		clusters: make(map[string]*mockHostedCluster),
	}
}

func (s *hostedFleetSimulator) addCluster(uid string, behavior mockClusterBehavior) *mockHostedCluster {
	cluster := &mockHostedCluster{behavior: behavior}
	s.clusters[uid] = cluster
	s.clusterOrder = append(s.clusterOrder, uid)
	return cluster
}

func (s *hostedFleetSimulator) observeDesires(ctx context.Context) error {
	specs := dynamo.SpecsPrefix(s.managementCluster)
	readDesires, err := scanDesireTable(ctx, s.db, specs+dynamo.TableSuffixReadDesires)
	if err != nil {
		return err
	}
	readIDs := make(map[string]string, len(readDesires))
	for _, item := range readDesires {
		if attrString(item, "spec", "targetItem", "resource") == "hostedclusters" {
			readIDs[attrString(item, "spec", "clusterID")] = attrString(item, "documentID")
		}
	}
	applyDesires, err := scanDesireTable(ctx, s.db, specs+dynamo.TableSuffixApplyDesires)
	if err != nil {
		return err
	}
	hostedDesires := make(map[string]string, len(s.clusters))
	for _, item := range applyDesires {
		uid := attrString(item, "spec", "clusterID")
		if readIDs[uid] != "" && attrString(item, "spec", "targetItem", "resource") == "hostedclusters" &&
			attrString(item, "spec", "type") == string(dynamo.ApplyDesireTypeServerSideApply) {
			hostedDesires[uid] = attrString(item, "spec_kubeContent")
		}
	}
	for _, uid := range s.clusterOrder {
		payload, seen := hostedDesires[uid]
		if !seen {
			continue
		}
		var hosted hypershiftv1beta1.HostedCluster
		if err := json.Unmarshal([]byte(payload), &hosted); err != nil {
			return fmt.Errorf("decode HostedCluster desire for %s: %w", uid, err)
		}
		cluster, readID := s.clusters[uid], readIDs[uid]
		if cluster.hosted != nil && cluster.hosted.Spec.Release.Image == hosted.Spec.Release.Image && cluster.readID == readID {
			continue
		}
		if err := s.startAttempt(ctx, cluster, &hosted, readID); err != nil {
			return fmt.Errorf("start HostedCluster attempt for %s: %w", uid, err)
		}
	}
	return nil
}

func (s *hostedFleetSimulator) startAttempt(ctx context.Context, cluster *mockHostedCluster, hosted *hypershiftv1beta1.HostedCluster, readID string) error {
	image := hosted.Spec.Release.Image
	version, ok := s.versionsByImage[image]
	if !ok {
		return fmt.Errorf("no version fixture for image %q", image)
	}
	started := s.clock.Now()
	stamp := metav1.NewTime(started)
	hosted.Generation = 1
	history := []configv1.UpdateHistory{{State: configv1.PartialUpdate, StartedTime: stamp, Version: version, Image: image}}
	delay := cluster.behavior.installAfter
	if cluster.hosted != nil {
		delay = cluster.behavior.upgradeAfter
		hosted.Generation = cluster.hosted.Generation + 1
		history = append(history, cluster.hosted.Status.Version.History...)
		if history[1].CompletionTime == nil {
			history[1].CompletionTime = &stamp
		}
	}
	hosted.Status.Version = &hypershiftv1beta1.ClusterVersionStatus{
		Desired:            configv1.Release{Version: version, Image: image},
		ObservedGeneration: hosted.Generation,
		History:            history,
	}
	applyHostedPhase(hosted, hostedProgressing, stamp)
	if err := s.writeStatus(ctx, readID, hosted); err != nil {
		return err
	}
	pending, overridden := cluster.behavior.releases[version]
	if !overridden {
		pending = []hostedStatusEvent{{after: delay, phase: hostedCompleted}}
	}
	cluster.readID, cluster.hosted, cluster.started, cluster.pending = readID, hosted, started, pending
	return nil
}

func (s *hostedFleetSimulator) advance(ctx context.Context, by time.Duration) error {
	s.clock.Step(by)
	for _, uid := range s.clusterOrder {
		cluster := s.clusters[uid]
		for len(cluster.pending) > 0 {
			event := cluster.pending[0]
			when := cluster.started.Add(event.after)
			if when.After(s.clock.Now()) {
				break
			}
			status := cluster.hosted.DeepCopy()
			applyHostedPhase(status, event.phase, metav1.NewTime(when))
			if err := s.writeStatus(ctx, cluster.readID, status); err != nil {
				return fmt.Errorf("send %s HostedCluster status for %s: %w", event.phase, uid, err)
			}
			cluster.hosted = status
			cluster.pending = cluster.pending[1:]
		}
	}
	return nil
}

func applyHostedPhase(hosted *hypershiftv1beta1.HostedCluster, phase hostedPhase, when metav1.Time) {
	available := metav1.ConditionFalse
	degraded := metav1.ConditionFalse
	if phase == hostedCompleted {
		available = metav1.ConditionTrue
		history := &hosted.Status.Version.History[0]
		if history.State != configv1.CompletedUpdate {
			history.State, history.CompletionTime = configv1.CompletedUpdate, &when
		}
	}
	if phase == hostedProgressing && len(hosted.Status.Version.History) > 1 &&
		hosted.Status.Version.History[1].State == configv1.CompletedUpdate {
		available = metav1.ConditionTrue
	}
	if phase == hostedFailed || phase == hostedUnhealthy {
		degraded = metav1.ConditionTrue
	}
	hosted.Status.Conditions = []metav1.Condition{
		{Type: "Available", Status: available, Reason: string(phase), ObservedGeneration: hosted.Generation, LastTransitionTime: when},
		{Type: "Degraded", Status: degraded, Reason: string(phase), ObservedGeneration: hosted.Generation, LastTransitionTime: when},
	}
}

func (s *hostedFleetSimulator) writeStatus(ctx context.Context, readID string, hosted *hypershiftv1beta1.HostedCluster) error {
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
func acknowledgeApplyDesires(ctx context.Context, db *dynamodb.Client, managementCluster string, acknowledged map[string]string) error {
	items, err := scanDesireTable(ctx, db, dynamo.SpecsPrefix(managementCluster)+dynamo.TableSuffixApplyDesires)
	if err != nil {
		return err
	}
	table := dynamo.StatusPrefix(managementCluster) + dynamo.TableSuffixApplyDesires
	for _, item := range items {
		docID := attrString(item, "documentID")
		updatedAt := attrString(item, "updateTime")
		revision := attrString(item, "specHash") + "/" + updatedAt
		if acknowledged[docID] == revision {
			continue
		}
		observed, err := time.Parse(time.RFC3339, updatedAt)
		if err != nil {
			return fmt.Errorf("parse updateTime for desire %s: %w", docID, err)
		}
		status, err := attributevalue.MarshalMap(dynamo.ApplyDesireStatus{
			ObservedDesireUpdateTime: observed,
			Conditions: []metav1.Condition{{
				Type: dynamo.DesireConditionSuccessful, Status: metav1.ConditionTrue,
				Reason: "NoErrors", LastTransitionTime: metav1.Now(),
			}},
		})
		if err != nil {
			return err
		}
		if err := putDesireStatus(ctx, db, table, docID, "status", &dynamodbtypes.AttributeValueMemberM{Value: status}); err != nil {
			return err
		}
		if acknowledged != nil {
			acknowledged[docID] = revision
		}
	}
	return nil
}

func putDesireStatus(ctx context.Context, db *dynamodb.Client, table, docID, attribute string, value dynamodbtypes.AttributeValue) error {
	// The transport poller uses a wall-clock lookback. The status payload can
	// carry logical timestamps from a much faster scenario clock.
	_, err := db.PutItem(ctx, &dynamodb.PutItemInput{
		TableName: aws.String(table),
		Item: map[string]dynamodbtypes.AttributeValue{
			"documentID": &dynamodbtypes.AttributeValueMemberS{Value: docID},
			"updateTime": &dynamodbtypes.AttributeValueMemberS{Value: time.Now().UTC().Format(time.RFC3339)},
			"shard":      &dynamodbtypes.AttributeValueMemberS{Value: hd.ComputeShardDefault(docID)},
			attribute:    value,
		},
	})
	if err != nil {
		return fmt.Errorf("put %s/%s: %w", table, docID, err)
	}
	return nil
}
