package dynamo

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamodbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"k8s.io/apimachinery/pkg/runtime"
)

// spyDB implements dynamoAPI in-memory for unit tests.
type spyDB struct {
	getCount int
	putCount int
	delCount int
	items    map[string]map[string]dynamodbtypes.AttributeValue // table/docID → item
	getErr   error
	putErr   error
	delErr   error
}

func newSpyDB() *spyDB {
	return &spyDB{items: make(map[string]map[string]dynamodbtypes.AttributeValue)}
}

func (s *spyDB) key(table, docID string) string { return table + "/" + docID }

func (s *spyDB) GetItem(_ context.Context, input *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
	s.getCount++
	if s.getErr != nil {
		return nil, s.getErr
	}
	docID := input.Key[attributeDocumentID].(*dynamodbtypes.AttributeValueMemberS).Value
	item, ok := s.items[s.key(*input.TableName, docID)]
	if !ok {
		return &dynamodb.GetItemOutput{}, nil
	}
	return &dynamodb.GetItemOutput{Item: item}, nil
}

func (s *spyDB) PutItem(_ context.Context, input *dynamodb.PutItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.PutItemOutput, error) {
	s.putCount++
	if s.putErr != nil {
		return nil, s.putErr
	}
	docID := input.Item[attributeDocumentID].(*dynamodbtypes.AttributeValueMemberS).Value
	s.items[s.key(*input.TableName, docID)] = input.Item
	return &dynamodb.PutItemOutput{}, nil
}

func (s *spyDB) DeleteItem(_ context.Context, input *dynamodb.DeleteItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.DeleteItemOutput, error) {
	s.delCount++
	if s.delErr != nil {
		return nil, s.delErr
	}
	docID := input.Key[attributeDocumentID].(*dynamodbtypes.AttributeValueMemberS).Value
	delete(s.items, s.key(*input.TableName, docID))
	return &dynamodb.DeleteItemOutput{}, nil
}

func newTestClient() (*Client, *spyDB) {
	spy := newSpyDB()
	c := NewClient(spy)
	return c, spy
}

func TestUpsertCacheHit(t *testing.T) {
	c, spy := newTestClient()
	ctx := context.Background()
	table := "test-applydesires"
	docID := "doc-1"
	spec := map[string]string{"key": "value"}

	// First upsert: cache miss → GetItem + PutItem.
	res, err := c.upsertDesire(ctx, table, docID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true on first upsert")
	}
	if spy.getCount != 1 || spy.putCount != 1 {
		t.Fatalf("first upsert: got get=%d put=%d, want get=1 put=1", spy.getCount, spy.putCount)
	}

	// Second upsert with same spec: cache hit → no DynamoDB calls.
	res, err = c.upsertDesire(ctx, table, docID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatal("expected Changed=false on cache hit")
	}
	if spy.getCount != 1 || spy.putCount != 1 {
		t.Fatalf("cache hit: got get=%d put=%d, want get=1 put=1", spy.getCount, spy.putCount)
	}
}

func TestUpsertCacheChangedSpec(t *testing.T) {
	c, spy := newTestClient()
	ctx := context.Background()
	table := "test-applydesires"
	docID := "doc-1"

	// First upsert.
	if _, err := c.upsertDesire(ctx, table, docID, map[string]string{"v": "1"}); err != nil {
		t.Fatal(err)
	}

	// Second upsert with different spec: cache miss on hash → GetItem + PutItem.
	res, err := c.upsertDesire(ctx, table, docID, map[string]string{"v": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true when spec changes")
	}
	if spy.getCount != 2 || spy.putCount != 2 {
		t.Fatalf("changed spec: got get=%d put=%d, want get=2 put=2", spy.getCount, spy.putCount)
	}

	// Third upsert with same v2 spec: cache hit.
	res, err = c.upsertDesire(ctx, table, docID, map[string]string{"v": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatal("expected Changed=false after cache updated with new spec")
	}
	if spy.getCount != 2 || spy.putCount != 2 {
		t.Fatalf("after update cache hit: got get=%d put=%d, want get=2 put=2", spy.getCount, spy.putCount)
	}
}

func TestUpsertCacheColdStart(t *testing.T) {
	c, spy := newTestClient()
	ctx := context.Background()
	table := "test-applydesires"
	docID := "doc-1"
	spec := map[string]string{"key": "value"}

	// Pre-populate the spy with an existing item (simulates restart — item exists in DynamoDB but not in cache).
	hash, _ := computeSpecHash(spec)
	existingTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	spy.items[spy.key(table, docID)] = map[string]dynamodbtypes.AttributeValue{
		attributeDocumentID: &dynamodbtypes.AttributeValueMemberS{Value: docID},
		"specHash":          &dynamodbtypes.AttributeValueMemberS{Value: hash},
		"updateTime":        &dynamodbtypes.AttributeValueMemberS{Value: existingTime.Format(time.RFC3339)},
	}

	// First upsert after restart: cache miss → GetItem (hash matches) → no PutItem, cache populated.
	res, err := c.upsertDesire(ctx, table, docID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Fatal("expected Changed=false when DynamoDB hash matches")
	}
	if spy.getCount != 1 || spy.putCount != 0 {
		t.Fatalf("cold start: got get=%d put=%d, want get=1 put=0", spy.getCount, spy.putCount)
	}

	// Second upsert: cache now warm → no DynamoDB calls.
	res, err = c.upsertDesire(ctx, table, docID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if spy.getCount != 1 || spy.putCount != 0 {
		t.Fatalf("warm cache: got get=%d put=%d, want get=1 put=0", spy.getCount, spy.putCount)
	}
}

func TestDeleteClearsCache(t *testing.T) {
	c, spy := newTestClient()
	ctx := context.Background()
	table := "test-applydesires"
	docID := "doc-1"
	spec := map[string]string{"key": "value"}

	// Populate cache via upsert.
	if _, err := c.upsertDesire(ctx, table, docID, spec); err != nil {
		t.Fatal(err)
	}

	// Verify cache is populated.
	ck := c.cacheKey(table, docID)
	if _, ok := c.cache.Load(ck); !ok {
		t.Fatal("expected cache entry after upsert")
	}

	// Delete clears cache.
	if err := c.DeleteDesireSpec(ctx, table, "", docID); err != nil {
		t.Fatal(err)
	}
	if _, ok := c.cache.Load(ck); ok {
		t.Fatal("expected cache entry cleared after delete")
	}

	// Next upsert must go to DynamoDB again.
	spy.getCount = 0
	spy.putCount = 0
	res, err := c.upsertDesire(ctx, table, docID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Fatal("expected Changed=true after cache cleared")
	}
	if spy.getCount != 1 || spy.putCount != 1 {
		t.Fatalf("after delete: got get=%d put=%d, want get=1 put=1", spy.getCount, spy.putCount)
	}
}

func TestComputeSpecHash(t *testing.T) {
	h1, err := computeSpecHash(map[string]string{"a": "1"})
	if err != nil {
		t.Fatal(err)
	}
	h2, err := computeSpecHash(map[string]string{"a": "1"})
	if err != nil {
		t.Fatal(err)
	}
	h3, err := computeSpecHash(map[string]string{"a": "2"})
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Errorf("same input produced different hashes: %s != %s", h1, h2)
	}
	if h1 == h3 {
		t.Errorf("different input produced same hash: %s", h1)
	}
	if len(h1) != 64 {
		t.Errorf("expected 64-char hex hash, got %d chars", len(h1))
	}
}

func TestGetDesireStatusesAndNotFound(t *testing.T) {
	c, spy := newTestClient()
	table := "mc-status-readdesires"
	docID := "doc-read"
	spy.items[spy.key(table, docID)] = map[string]dynamodbtypes.AttributeValue{
		"status": &dynamodbtypes.AttributeValueMemberM{Value: map[string]dynamodbtypes.AttributeValue{}},
		"status_kubeContent": &dynamodbtypes.AttributeValueMemberS{
			Value: `{"apiVersion":"v1","kind":"ConfigMap"}`,
		},
	}
	spy.items[spy.key("mc-status-applydesires", docID)] = map[string]dynamodbtypes.AttributeValue{
		"status": &dynamodbtypes.AttributeValueMemberM{Value: map[string]dynamodbtypes.AttributeValue{}},
	}

	readStatus, err := c.GetReadDesireStatus(context.Background(), "mc-status", docID)
	if err != nil {
		t.Fatalf("GetReadDesireStatus(): %v", err)
	}
	if readStatus.KubeContent == nil || string(readStatus.KubeContent.Raw) != `{"apiVersion":"v1","kind":"ConfigMap"}` {
		t.Fatalf("read status KubeContent = %+v", readStatus.KubeContent)
	}

	applyStatus, err := c.GetApplyDesireStatus(context.Background(), "mc-status", docID)
	if err != nil {
		t.Fatalf("GetApplyDesireStatus(): %v", err)
	}
	if applyStatus == nil {
		t.Fatal("GetApplyDesireStatus() returned nil")
	}

	if _, err := c.GetApplyDesireStatus(context.Background(), "mc-status", "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing status error = %v, want ErrNotFound", err)
	}
}

func TestDynamoClientPropagatesStorageErrorsAndResetsCache(t *testing.T) {
	c, spy := newTestClient()
	ctx := context.Background()

	spy.getErr = errors.New("get unavailable")
	if _, err := c.GetReadDesireStatus(ctx, "mc-status", "doc"); err == nil {
		t.Fatal("GetReadDesireStatus() did not return a DynamoDB read error")
	}
	spy.getErr = nil

	spy.putErr = errors.New("put unavailable")
	if _, err := c.UpsertApplyDesire(ctx, "mc", &ApplyDesire{
		DynamoDBMetadata: DynamoDBMetadata{DocumentID: "doc"},
		Spec: ApplyDesireSpec{
			ServerSideApply: &ServerSideApplyConfig{KubeContent: &runtime.RawExtension{Raw: []byte(`{}`)}},
		},
	}); err == nil {
		t.Fatal("UpsertApplyDesire() did not return a DynamoDB write error")
	}
	spy.putErr = nil

	if err := c.DeleteDesireSpec(ctx, "mc", TableSuffixApplyDesires, "doc"); err != nil {
		t.Fatalf("DeleteDesireSpec(): %v", err)
	}
	spy.delErr = errors.New("delete unavailable")
	if err := c.DeleteDesireSpec(ctx, "mc", TableSuffixApplyDesires, "doc"); err == nil {
		t.Fatal("DeleteDesireSpec() did not return a DynamoDB delete error")
	}
	spy.delErr = nil

	if _, err := c.UpsertApplyDesire(ctx, "mc", &ApplyDesire{
		DynamoDBMetadata: DynamoDBMetadata{DocumentID: "doc"},
	}); err != nil {
		t.Fatal(err)
	}
	key := c.cacheKey("mc"+TableSuffixApplyDesires, "doc")
	if _, ok := c.cache.Load(key); !ok {
		t.Fatal("upsert did not populate cache")
	}
	c.ResetCache()
	if _, ok := c.cache.Load(key); ok {
		t.Fatal("ResetCache() left an entry in the cache")
	}
}

func TestDynamoTablePrefixes(t *testing.T) {
	if got := SpecsPrefix("mc"); got != "mc-specs" {
		t.Fatalf("SpecsPrefix() = %q", got)
	}
	if got := StatusPrefix("mc"); got != "mc-status" {
		t.Fatalf("StatusPrefix() = %q", got)
	}
}
