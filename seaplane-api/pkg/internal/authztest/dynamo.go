package authztest

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
)

type dynamoRequest struct {
	TableName                 string
	Item, Key                 map[string]any
	ConditionExpression       string
	KeyConditionExpression    string
	ExpressionAttributeValues map[string]any
	TransactItems             []struct{ Put, Delete, ConditionCheck *dynamoRequest }
	RequestItems              map[string]struct{ Keys []map[string]any }
}

type primaryKey struct{ table, partition, sort string }

// dynamoString reads a string attribute without accepting other DynamoDB types.
func dynamoString(attribute any) string {
	value, _ := attribute.(map[string]any)
	text, _ := value["S"].(string)
	return text
}

// dynamoKey identifies a record without relying on JSON formatting or delimiters.
func dynamoKey(in *dynamoRequest) primaryKey {
	key := in.Key
	if in.Item != nil {
		key = in.Item
	}
	return primaryKey{in.TableName, dynamoString(key["pk"]), dynamoString(key["sk"])}
}

func (key primaryKey) isValid() bool {
	return key.table != "" && key.partition != "" && key.sort != ""
}

// dynamoConflict checks only the exact expressions sent by the store.
func dynamoConflict(in *dynamoRequest, old map[string]any) (hasConflict, isSupported bool) {
	switch in.ConditionExpression {
	case "":
		return false, true
	case "attribute_not_exists(pk)":
		return old != nil, true
	case "revision = :expected", "revision = :policy":
		token := strings.TrimPrefix(in.ConditionExpression, "revision = ")
		expected := dynamoString(in.ExpressionAttributeValues[token])
		return expected != dynamoString(old["revision"]), expected != ""
	default:
		return false, false
	}
}

// dynamoQuery returns the partition's items, or nil for an unsupported query.
func dynamoQuery(in dynamoRequest, items map[primaryKey]map[string]any) []map[string]any {
	pk := dynamoString(in.ExpressionAttributeValues[":pk"])
	if in.TableName == "" || in.KeyConditionExpression != "pk = :pk" || pk == "" {
		return nil
	}
	found := []map[string]any{}
	for id, item := range items {
		if id.table == in.TableName && id.partition == pk {
			found = append(found, item)
		}
	}
	return found
}

// Dynamo runs a DynamoDB JSON transport fixture with conditional writes and partition queries.
func Dynamo(t *testing.T) *dynamodb.Client {
	t.Helper()
	var mu sync.Mutex
	items := map[primaryKey]map[string]any{}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		// Resolution cancels sibling queries after the first failure, so a client
		// can abandon its request mid-body; only malformed JSON is a test error.
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		var in dynamoRequest
		if err := json.Unmarshal(body, &in); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		operation := strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "DynamoDB_20120810.")
		respond := func(status int, body any) {
			w.WriteHeader(status)
			if err := json.NewEncoder(w).Encode(body); err != nil {
				t.Errorf("write DynamoDB %s response: %v", operation, err)
			}
		}
		invalid := func() {
			respond(http.StatusBadRequest, json.RawMessage(`{"__type":"ValidationException"}`))
		}
		checkWrite := func(in *dynamoRequest, conflict json.RawMessage) bool {
			key := dynamoKey(in)
			blocked, supported := dynamoConflict(in, items[key])
			if !key.isValid() || !supported {
				invalid()
				return false
			}
			if blocked {
				respond(http.StatusBadRequest, conflict)
				return false
			}
			return true
		}

		id := dynamoKey(&in)
		switch operation {
		case "PutItem", "DeleteItem":
			if !checkWrite(&in, json.RawMessage(`{"__type":"ConditionalCheckFailedException"}`)) {
				return
			}
			if operation == "PutItem" {
				items[id] = in.Item
			} else {
				delete(items, id)
			}
			respond(http.StatusOK, struct{}{})
		case "TransactWriteItems":
			// Check every condition before mutating any transaction item.
			conflict := json.RawMessage(`{"__type":"TransactionCanceledException","CancellationReasons":[{"Code":"ConditionalCheckFailed"}]}`)
			for _, write := range in.TransactItems {
				for _, part := range []*dynamoRequest{write.Put, write.Delete, write.ConditionCheck} {
					if part != nil && !checkWrite(part, conflict) {
						return
					}
				}
			}
			for _, write := range in.TransactItems {
				if write.Put != nil {
					items[dynamoKey(write.Put)] = write.Put.Item
				}
				if write.Delete != nil {
					delete(items, dynamoKey(write.Delete))
				}
			}
			respond(http.StatusOK, struct{}{})
		case "GetItem":
			if !id.isValid() {
				invalid()
				return
			}
			respond(http.StatusOK, map[string]any{"Item": items[id]})
		case "BatchGetItem":
			responses := map[string][]map[string]any{}
			for table, request := range in.RequestItems {
				responses[table] = []map[string]any{}
				for _, key := range request.Keys {
					id := dynamoKey(&dynamoRequest{TableName: table, Key: key})
					if !id.isValid() {
						invalid()
						return
					}
					if item := items[id]; item != nil {
						responses[table] = append(responses[table], item)
					}
				}
			}
			respond(http.StatusOK, map[string]any{"Responses": responses})
		case "Query":
			found := dynamoQuery(in, items)
			if found == nil {
				invalid()
				return
			}
			respond(http.StatusOK, map[string]any{"Items": found})
		default:
			t.Errorf("unexpected DynamoDB operation %s", operation)
			w.WriteHeader(500)
		}
	}))
	t.Cleanup(endpoint.Close)
	return dynamodb.NewFromConfig(aws.Config{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("local", "local", "")}, func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(endpoint.URL) })
}

// Tables are the table names every fixture service uses.
var Tables = authz.ServiceConfig{PolicyTable: "policies", GlobalTable: "global", RegionalTable: "regional"}

// AdminPolicy is the management grant pre-prod CI seeds for its admin role.
const AdminPolicy = `permit(principal, action in Seaplane::Action::"PolicyAdmin", resource);`

// Admin returns a caller in a session of the fixture admin role, which SeedAdmin grants management.
func Admin(account string) authz.ManagementCaller {
	return authz.ManagementCaller{AccountID: account, CallerARN: "arn:aws:sts::" + account + ":assumed-role/admin/session", Request: authz.RequestContext{RequestTime: time.Now()}}
}

// Seed writes one grant exactly as pre-prod CI does in rosa-seaplane ci/e2e-tests.sh, bypassing the API:
// a custom policy plus a global attachment for an IAM role, sharing one fixed ID.
// The fixture requires empty keys and fails the test on a duplicate seed.
// Literal JSON, not store code, so the contract test catches store format drift.
func Seed(t *testing.T, client *dynamodb.Client, cfg authz.ServiceConfig, account, role, id, content string) {
	t.Helper()
	policyRevision, attachmentRevision := uuid.NewString(), uuid.NewString()
	policy, err := json.Marshal(map[string]string{"ID": id, "OwnerAccountID": account, "Content": content, "Revision": policyRevision, "Kind": "custom"})
	if err != nil {
		t.Fatal(err)
	}
	attachment, err := json.Marshal(map[string]any{
		"Policy": map[string]string{"ID": id, "Kind": "custom"}, "PrincipalARN": "arn:aws:iam::" + account + ":role/" + role,
		"Scope": "global", "ID": id, "OwnerAccountID": account, "Region": "", "Revision": attachmentRevision,
	})
	if err != nil {
		t.Fatal(err)
	}
	put := func(table, pk, sk, revision string, record []byte) types.TransactWriteItem {
		item := map[string]types.AttributeValue{}
		for name, value := range map[string]string{"pk": pk, "sk": sk, "revision": revision, "record": string(record)} {
			item[name] = &types.AttributeValueMemberS{Value: value}
		}
		return types.TransactWriteItem{Put: &types.Put{TableName: aws.String(table), Item: item, ConditionExpression: aws.String("attribute_not_exists(pk)")}}
	}
	accountKey := "ACCOUNT#" + account
	_, err = client.TransactWriteItems(t.Context(), &dynamodb.TransactWriteItemsInput{TransactItems: []types.TransactWriteItem{
		put(cfg.PolicyTable, accountKey, "POLICY#"+id, policyRevision, policy),
		put(cfg.GlobalTable, accountKey, "ATTACHMENT#"+id, attachmentRevision, attachment),
		put(cfg.GlobalTable, accountKey+"#ROLE#aws/"+account+"/"+role, "ATTACHMENT#"+id, attachmentRevision, attachment),
	}})
	if err != nil {
		t.Fatal(err)
	}
}

// SeedAdmin grants management to the fixture admin role's sessions in account.
func SeedAdmin(t *testing.T, client *dynamodb.Client, cfg authz.ServiceConfig, account string) {
	t.Helper()
	Seed(t, client, cfg, account, "admin", "seed-admin", AdminPolicy)
}

// Management returns a service whose account admin is seeded and whose test user holds the given policies.
func Management(t *testing.T, account, region string, policies ...string) *authz.Service {
	t.Helper()
	client := Dynamo(t)
	management, err := authz.NewService(client, Tables, region)
	if err != nil {
		t.Fatal(err)
	}
	SeedAdmin(t, client, Tables, account)
	caller := Admin(account)
	for i, content := range policies {
		id := fmt.Sprintf("grant-%d", i)
		if _, err := management.CreatePolicy(t.Context(), caller, id, content); err != nil {
			t.Fatal(err)
		}
		if _, err := management.CreateAttachment(t.Context(), caller, authz.AttachmentSpec{Policy: authz.PolicyRef{ID: id, Kind: authz.CustomPolicy}, PrincipalARN: "arn:aws:iam::" + account + ":user/test", Scope: authz.GlobalScope}); err != nil {
			t.Fatal(err)
		}
	}
	return management
}
