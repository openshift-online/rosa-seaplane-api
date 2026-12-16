package fleetsim

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
	configv1 "github.com/openshift/api/config/v1"
	hypershift "github.com/openshift/hypershift/api/hypershift/v1beta1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type dynamoHTTPFunc func(*http.Request) (*http.Response, error)

func (f dynamoHTTPFunc) Do(r *http.Request) (*http.Response, error) { return f(r) }

type dynamoItem map[string]any

type dynamoRequest struct {
	TableName              string
	Item                   dynamoItem
	ExclusiveStartKey      dynamoItem
	KeySchema              []map[string]string
	GlobalSecondaryIndexes []struct {
		IndexName string
		KeySchema []map[string]string
	}
}

func stubDynamo(t *testing.T, handler func(string, dynamoRequest) (int, any)) *dynamodb.Client {
	t.Helper()
	return dynamodb.New(dynamodb.Options{
		Region: "us-east-1", Credentials: aws.AnonymousCredentials{}, Retryer: aws.NopRetryer{},
		HTTPClient: dynamoHTTPFunc(func(r *http.Request) (*http.Response, error) {
			defer func() {
				if err := r.Body.Close(); err != nil {
					t.Errorf("close simulated DynamoDB request: %v", err)
				}
			}()
			var input dynamoRequest
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Fatal(err)
			}
			status, body := handler(strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "DynamoDB_20120810."), input)
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
		}),
	})
}

func stringAttribute(value string) map[string]string { return map[string]string{"S": value} }

func TestSimulatorUpgradeFaultsAndRecovery(t *testing.T) {
	tests := []struct {
		name        string
		fault       Failure
		atUpgrade   Phase
		triggerSoon bool
	}{
		{name: "healthy", atUpgrade: Completed},
		{name: "stalled", fault: Stall, atUpgrade: Progressing, triggerSoon: true},
		{name: "before healthy", fault: BeforeHealthy, atUpgrade: Failed},
		{name: "during soak", fault: DuringSoak, atUpgrade: Completed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testSimulatorUpgrade(t, tt.fault, tt.atUpgrade, tt.triggerSoon)
		})
	}
}

func testSimulatorUpgrade(t *testing.T, fault Failure, atUpgrade Phase, triggerSoon bool) {
	const oldImage, newImage = "registry.invalid/release:4.20.1", "registry.invalid/release:4.20.2"
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	image := oldImage
	var written []hypershift.HostedCluster
	db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
		switch operation + " " + input.TableName {
		case "Scan test-specs-readdesires":
			return http.StatusOK, map[string]any{"Items": []dynamoItem{desireFixture("read-1", "uid", "")}}
		case "Scan test-specs-applydesires":
			return http.StatusOK, map[string]any{"Items": []dynamoItem{desireFixture("apply-1", "uid", image)}}
		case "PutItem test-status-readdesires":
			if got := input.Item["documentID"].(map[string]any)["S"]; got != "read-1" {
				t.Fatalf("status written to %v, want read-1", got)
			}
			payload := input.Item["status_kubeContent"].(map[string]any)["S"].(string)
			var hosted hypershift.HostedCluster
			if err := json.Unmarshal([]byte(payload), &hosted); err != nil {
				t.Fatal(err)
			}
			written = append(written, hosted)
		default:
			t.Fatalf("unexpected DynamoDB call %s %s", operation, input.TableName)
		}
		return http.StatusOK, dynamoItem{}
	})
	sim := New(db, "test", map[string]string{oldImage: "4.20.1", newImage: "4.20.2"}, now)
	cluster := sim.AddCluster("uid", Behavior{InstallAfter: 2 * time.Second, UpgradeAfter: 3 * time.Second})
	mustSucceed(t, cluster.Arm(fault, 2*time.Second))
	observe := func() { mustSucceed(t, sim.ObserveDesires(t.Context())) }
	advance := func(by time.Duration) { mustSucceed(t, sim.Advance(t.Context(), by)) }

	observe()
	assertPhase(t, written, Progressing, 1, now)
	advance(time.Second)
	observe()
	if cluster.Armed != fault || len(written) != 1 {
		t.Fatalf("install consumed a fault or restarted an unchanged desire: fault=%q, writes=%d", cluster.Armed, len(written))
	}
	advance(time.Second)
	assertPhase(t, written, Completed, 1, now.Add(2*time.Second))

	image = newImage
	observe()
	assertPhase(t, written, Progressing, 2, now.Add(2*time.Second))
	if cluster.Armed != "" || cluster.Active != fault || cluster.Triggered != triggerSoon {
		t.Fatalf("unexpected fault state after targeting: armed=%q, active=%q, triggered=%v", cluster.Armed, cluster.Active, cluster.Triggered)
	}
	advance(3 * time.Second)
	assertUpgradeFault(t, sim, cluster, written, fault, atUpgrade, now)
}

func assertUpgradeFault(t *testing.T, sim *Simulator, cluster *HostedCluster, written []hypershift.HostedCluster, fault Failure, atUpgrade Phase, now time.Time) {
	t.Helper()
	when := now.Add(5 * time.Second)
	if fault == Stall {
		when = now.Add(2 * time.Second)
	}
	assertPhase(t, written, atUpgrade, 2, when)
	if fault == "" {
		if err := sim.Recover(t.Context(), "uid"); err == nil {
			t.Fatal("recovered a cluster with no injected fault")
		}
		return
	}
	if fault == DuringSoak {
		if err := sim.Recover(t.Context(), "uid"); !errors.Is(err, ErrFailureNotReady) {
			t.Fatalf("recovered before the soak fault fired: %v", err)
		}
		mustSucceed(t, sim.Advance(t.Context(), 2*time.Second))
		if got := meta.FindStatusCondition(cluster.Hosted.Status.Conditions, "Degraded"); got.Status != metav1.ConditionTrue || got.Reason != string(Unhealthy) {
			t.Fatalf("soak fault did not degrade the cluster: %+v", got)
		}
	}
	mustSucceed(t, sim.Recover(t.Context(), "uid"))
	history := cluster.Hosted.Status.ControlPlaneVersion.History
	if cluster.Active != "" || cluster.Triggered || len(cluster.pending) != 0 ||
		len(history) != 2 || history[0].State != configv1.CompletedUpdate || history[1].Version != "4.20.1" {
		t.Fatalf("fault recovery lost the completed upgrade history: %+v", history)
	}
	sim.Forget("uid")
	if len(sim.Clusters) != 0 || len(sim.clusterOrder) != 0 {
		t.Fatal("deleted cluster still present in the simulator")
	}
}

func assertPhase(t *testing.T, written []hypershift.HostedCluster, phase Phase, generation int64, at time.Time) {
	t.Helper()
	if len(written) == 0 {
		t.Fatal("no HostedCluster status writes")
	}
	hosted := written[len(written)-1]
	got := meta.FindStatusCondition(hosted.Status.Conditions, "Available")
	if got == nil || got.Reason != string(phase) || got.ObservedGeneration != generation || !got.LastTransitionTime.Time.Equal(at) {
		t.Fatalf("available condition = %+v, want %s generation %d at %s", got, phase, generation, at)
	}
	if phase == Completed && got.Status != metav1.ConditionTrue {
		t.Fatalf("completed release is not available: %+v", got)
	}
	if phase == Failed {
		degraded := meta.FindStatusCondition(hosted.Status.Conditions, "Degraded")
		if degraded == nil || degraded.Status != metav1.ConditionTrue || degraded.Reason != string(Failed) {
			t.Fatalf("upgrade failure did not degrade the cluster: %+v", degraded)
		}
	}
}

func desireFixture(id, uid, image string) dynamoItem {
	spec := dynamoItem{
		"clusterID":  stringAttribute(uid),
		"targetItem": dynamoItem{"M": dynamoItem{"resource": stringAttribute("hostedclusters")}},
		"type":       stringAttribute(string(dynamo.ApplyDesireTypeServerSideApply)),
	}
	return dynamoItem{
		"documentID":       stringAttribute(id),
		"spec":             dynamoItem{"M": spec},
		"spec_kubeContent": stringAttribute(`{"spec":{"release":{"image":"` + image + `"}}}`),
	}
}

func TestAcknowledgeApplyDesireRevisions(t *testing.T) {
	now := "2026-12-12T00:00:00Z"
	hash := "a"
	puts := 0
	var lastWrite time.Time
	db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
		switch operation {
		case "Scan":
			if input.ExclusiveStartKey == nil {
				return http.StatusOK, dynamoItem{"LastEvaluatedKey": dynamoItem{"documentID": stringAttribute("cursor")}}
			}
			return http.StatusOK, dynamoItem{"Items": []dynamoItem{
				{"documentID": stringAttribute("apply-1"), "updateTime": stringAttribute(now), "specHash": stringAttribute(hash)},
			}}
		case "PutItem":
			updated, err := time.Parse(time.RFC3339Nano, input.Item["updateTime"].(map[string]any)["S"].(string))
			if err != nil || updated.Equal(lastWrite) {
				t.Fatalf("watcher cannot distinguish consecutive writes: previous=%v, current=%v, err=%v", lastWrite, updated, err)
			}
			lastWrite = updated
			status := input.Item["status"].(map[string]any)["M"].(map[string]any)
			if input.TableName != "test-status-applydesires" || status["observedDesireUpdateTime"].(map[string]any)["S"] != now {
				t.Fatalf("bad acknowledgement for %s: %v", input.TableName, input.Item)
			}
			puts++
			return http.StatusOK, dynamoItem{}
		default:
			t.Fatalf("unexpected operation %s", operation)
			return 0, nil
		}
	})
	acknowledged := map[string]string{}
	mustSucceed(t, AcknowledgeApplyDesires(t.Context(), db, "test", acknowledged))
	mustSucceed(t, AcknowledgeApplyDesires(t.Context(), db, "test", acknowledged))
	if puts != 1 || acknowledged["apply-1"] != "a/"+now {
		t.Fatalf("unchanged revision was acknowledged again: writes=%d, revisions=%v", puts, acknowledged)
	}
	hash = "b"
	mustSucceed(t, AcknowledgeApplyDesires(t.Context(), db, "test", acknowledged))
	if puts != 2 || acknowledged["apply-1"] != "b/"+now {
		t.Fatalf("changed revision was not acknowledged: writes=%d, revisions=%v", puts, acknowledged)
	}
}

func TestAcknowledgeApplyDesiresContinuesAfterFailedWrite(t *testing.T) {
	const now = "2026-12-12T00:00:00Z"
	attempts := map[string]int{}
	db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
		switch operation {
		case "Scan":
			return http.StatusOK, dynamoItem{"Items": []dynamoItem{
				{"documentID": stringAttribute("first"), "updateTime": stringAttribute(now)},
				{"documentID": stringAttribute("second"), "updateTime": stringAttribute(now)},
			}}
		case "PutItem":
			id := input.Item["documentID"].(map[string]any)["S"].(string)
			attempts[id]++
			if id == "first" && attempts[id] == 1 {
				return http.StatusInternalServerError, dynamoItem{"message": "write failed"}
			}
			return http.StatusOK, dynamoItem{}
		default:
			t.Fatalf("unexpected operation %s", operation)
			return 0, nil
		}
	})
	acknowledged := map[string]string{}
	err := AcknowledgeApplyDesires(t.Context(), db, "test", acknowledged)
	if err == nil || !strings.Contains(err.Error(), "first") || acknowledged["first"] != "" || acknowledged["second"] != "/"+now {
		t.Fatalf("expected only the second desire to be acknowledged: %v, %v", acknowledged, err)
	}
	mustSucceed(t, AcknowledgeApplyDesires(t.Context(), db, "test", acknowledged))
	if attempts["first"] != 2 || attempts["second"] != 1 || len(acknowledged) != 2 {
		t.Fatalf("expected only the failed write to be retried: %v, %v", attempts, acknowledged)
	}
}

func TestSimulatorIsolatesClusterFailures(t *testing.T) {
	for _, failure := range []string{"unknown image", "invalid JSON", "initial write", "completion write"} {
		t.Run(failure, func(t *testing.T) {
			broken := true
			writes := map[string]int{}
			db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
				if operation == "Scan" {
					first := desireFixture("a", "a", "good")
					if broken && failure == "unknown image" {
						first = desireFixture("a", "a", "missing")
					}
					if broken && failure == "invalid JSON" {
						first["spec_kubeContent"] = stringAttribute("{")
					}
					return http.StatusOK, dynamoItem{"Items": []dynamoItem{first, desireFixture("b", "b", "good")}}
				}
				id := input.Item["documentID"].(map[string]any)["S"].(string)
				if id == "a" && broken && (failure == "initial write" || failure == "completion write" && writes[id] == 1) {
					return http.StatusServiceUnavailable, dynamoItem{"message": "unavailable"}
				}
				writes[id]++
				return http.StatusOK, dynamoItem{}
			})
			sim := New(db, "test", map[string]string{"good": "4.20.1"}, time.Now())
			a := sim.AddCluster("a", Behavior{InstallAfter: time.Second})
			b := sim.AddCluster("b", Behavior{InstallAfter: time.Second})
			err := sim.ObserveDesires(t.Context())
			if failure == "completion write" {
				mustSucceed(t, err)
				if err := sim.Advance(t.Context(), time.Second); err == nil || len(a.pending) != 1 || len(b.pending) != 0 {
					t.Fatalf("completion failure affected other events: %v", err)
				}
			} else if !errors.Is(err, ErrPartialObservation) || a.Hosted != nil || b.Hosted == nil {
				t.Fatalf("failed attempt affected other clusters: %v", err)
			}
			broken = false
			mustSucceed(t, sim.ObserveDesires(t.Context()))
			mustSucceed(t, sim.Advance(t.Context(), time.Second))
			if writes["a"] != 2 || writes["b"] != 2 {
				t.Fatalf("expected one start and completion per cluster, got %v", writes)
			}
		})
	}
}

func TestSimulatorRetriesFailedStatusWrite(t *testing.T) {
	const img = "registry.invalid/4.20.1"
	calls := 0
	db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
		if operation != "PutItem" || input.TableName != "test-status-readdesires" {
			t.Fatalf("unexpected DynamoDB call %s %s", operation, input.TableName)
		}
		calls++
		if calls == 2 {
			return http.StatusInternalServerError, dynamoItem{"message": "DynamoDB unavailable"}
		}
		return http.StatusOK, dynamoItem{}
	})
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	sim := New(db, "test", map[string]string{img: "4.20.1"}, now)
	cluster := sim.AddCluster("uid", Behavior{InstallAfter: 2 * time.Second})
	hosted := &hypershift.HostedCluster{}
	hosted.Spec.Release.Image = img
	mustSucceed(t, sim.startAttempt(t.Context(), cluster, hosted, "read-1"))
	if err := sim.Advance(t.Context(), 2*time.Second); err == nil || !strings.Contains(err.Error(), "send Completed HostedCluster status") {
		t.Fatalf("expected completion write to fail: %v", err)
	}
	if cluster.Hosted.Status.ControlPlaneVersion.History[0].State != configv1.PartialUpdate || len(cluster.pending) != 1 {
		t.Fatal("event was consumed before committing its status")
	}
	mustSucceed(t, sim.Advance(t.Context(), time.Second))
	completed := cluster.Hosted.Status.ControlPlaneVersion.History[0].CompletionTime
	if calls != 3 || len(cluster.pending) != 0 || !completed.Time.Equal(now.Add(2*time.Second)) {
		t.Fatalf("retry changed the completion timestamp: calls=%d, completed=%v", calls, completed)
	}
}

func TestCreateTablesDefinesDesireStatusLookbackIndex(t *testing.T) {
	seen := map[string]bool{}
	db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
		if operation != "CreateTable" || seen[input.TableName] {
			t.Fatalf("unexpected DynamoDB call %s %s", operation, input.TableName)
		}
		if len(input.KeySchema) != 1 || input.KeySchema[0]["AttributeName"] != "documentID" {
			t.Fatalf("%s has wrong primary key: %v", input.TableName, input.KeySchema)
		}
		indexes := input.GlobalSecondaryIndexes
		if len(indexes) != 1 || indexes[0].IndexName != "updateTime-index" || len(indexes[0].KeySchema) != 2 ||
			indexes[0].KeySchema[0]["AttributeName"] != "shard" || indexes[0].KeySchema[1]["AttributeName"] != "updateTime" {
			t.Fatalf("%s lacks the poller's shard/time lookback index: %+v", input.TableName, indexes)
		}
		seen[input.TableName] = true
		return http.StatusOK, dynamoItem{}
	})
	mustSucceed(t, CreateTables(t.Context(), db, "test"))
	for _, table := range []string{"test-specs-readdesires", "test-specs-applydesires", "test-status-readdesires", "test-status-applydesires"} {
		if !seen[table] {
			t.Errorf("table %s was not created", table)
		}
	}
}

func TestSeedAuthorizerStoresOnePrincipalAttachment(t *testing.T) {
	const account = "111222333444"
	const arn = "arn:aws:iam::111222333444:user/fleet-test"
	const policy = "permit(principal, action, resource);"
	tables := map[string]bool{}
	partitions := map[string]string{}
	db := stubDynamo(t, func(operation string, input dynamoRequest) (int, any) {
		switch operation {
		case "CreateTable":
			tables[input.TableName] = true
		case "PutItem":
			if !tables[input.TableName] {
				t.Fatalf("auth record written before %s was created", input.TableName)
			}
			partition := input.Item["pk"].(map[string]any)["S"].(string)
			partitions[partition] = input.Item["record"].(map[string]any)["S"].(string)
		default:
			t.Fatalf("unexpected DynamoDB call %s %s", operation, input.TableName)
		}
		return http.StatusOK, dynamoItem{}
	})
	service, err := SeedAuthorizer(t.Context(), db, account, arn, policy)
	mustSucceed(t, err)
	if service == nil || len(tables) != 3 || len(partitions) != 2 {
		t.Fatalf("expected three tables with one policy and one attachment: %v %v", tables, partitions)
	}
	if !strings.Contains(partitions["ACCOUNT#"+account], policy) ||
		!strings.Contains(partitions["ACCOUNT#"+account+"#EXACT#"+arn], arn) {
		t.Fatalf("authorization was not scoped to the requested account and principal: %v", partitions)
	}
}

func mustSucceed(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
