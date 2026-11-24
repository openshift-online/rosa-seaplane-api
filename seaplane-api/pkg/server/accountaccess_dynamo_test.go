package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
)

type accountAccessDynamoRequest struct {
	TableName                 string
	Item, Key                 map[string]any
	ConditionExpression       string
	UpdateExpression          string
	ExpressionAttributeNames  map[string]string
	ExpressionAttributeValues map[string]any
}

func accountAccessDynamoKey(in accountAccessDynamoRequest) string {
	key := in.Key
	if in.Item != nil {
		key = in.Item
	}
	pk, _ := json.Marshal(key["pk"])
	sk, _ := json.Marshal(key["sk"])
	return in.TableName + string(pk) + string(sk)
}

func accountAccessDynamoConflict(in accountAccessDynamoRequest, old map[string]any) bool {
	if in.ConditionExpression == "attribute_not_exists(pk)" {
		return old != nil
	}
	if assignment := in.ExpressionAttributeValues[":assignment"]; assignment != nil {
		return old == nil ||
			!reflect.DeepEqual(old["assignmentId"], assignment) ||
			!reflect.DeepEqual(old["resourceVersion"], in.ExpressionAttributeValues[":expected"])
	}
	return false
}

// accountAccessDynamo implements the small DynamoDB JSON API surface used by the
// account-access store tests, including conditional create and optimistic update.
func accountAccessDynamo(t *testing.T) *dynamodb.Client {
	t.Helper()
	var mu sync.Mutex
	items := map[string]map[string]any{}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()

		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var in accountAccessDynamoRequest
		if err := json.Unmarshal(body, &in); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/x-amz-json-1.0")
		id := accountAccessDynamoKey(in)
		switch strings.TrimPrefix(r.Header.Get("X-Amz-Target"), "DynamoDB_20120810.") {
		case "PutItem":
			if accountAccessDynamoConflict(in, items[id]) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"__type":"com.amazonaws.dynamodb.v20120810#ConditionalCheckFailedException"}`)
				return
			}
			items[id] = in.Item
			_, _ = io.WriteString(w, `{}`)
		case "GetItem":
			_ = json.NewEncoder(w).Encode(map[string]any{"Item": items[id]})
		case "UpdateItem":
			if in.UpdateExpression != "SET #record = :record, resourceVersion = :next" ||
				in.ExpressionAttributeNames["#record"] != "record" {
				t.Errorf("unexpected account-access update expression %q", in.UpdateExpression)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			if accountAccessDynamoConflict(in, items[id]) {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = io.WriteString(w, `{"__type":"com.amazonaws.dynamodb.v20120810#ConditionalCheckFailedException"}`)
				return
			}
			items[id]["record"] = in.ExpressionAttributeValues[":record"]
			items[id]["resourceVersion"] = in.ExpressionAttributeValues[":next"]
			_, _ = io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected DynamoDB operation %s", r.Header.Get("X-Amz-Target"))
			w.WriteHeader(http.StatusInternalServerError)
		}
	}))
	t.Cleanup(endpoint.Close)
	return dynamodb.NewFromConfig(
		aws.Config{
			Region:      "us-east-1",
			Credentials: credentials.NewStaticCredentialsProvider("local", "local", ""),
		},
		func(o *dynamodb.Options) { o.BaseEndpoint = aws.String(endpoint.URL) },
	)
}
