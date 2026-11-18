package authztest

import (
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
)

func TestDynamoRejectsUnsupportedConditions(t *testing.T) {
	client := Dynamo(t)
	table := aws.String("table")
	item := map[string]types.AttributeValue{
		"pk":       &types.AttributeValueMemberS{Value: "partition"},
		"sk":       &types.AttributeValueMemberS{Value: "item"},
		"revision": &types.AttributeValueMemberS{Value: "r1"},
	}
	if _, err := client.PutItem(t.Context(), &dynamodb.PutItemInput{TableName: table, Item: item}); err != nil {
		t.Fatal(err)
	}

	// Wrong expressions must not be mistaken for the conditions the store uses.
	_, err := client.DeleteItem(t.Context(), &dynamodb.DeleteItemInput{
		TableName: table, Key: map[string]types.AttributeValue{"pk": item["pk"], "sk": item["sk"]},
		ConditionExpression:       aws.String("revision <> :expected"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":expected": item["revision"]},
	})
	assertValidationError(t, err)
	_, err = client.Query(t.Context(), &dynamodb.QueryInput{
		TableName: table, KeyConditionExpression: aws.String("sk = :pk"),
		ExpressionAttributeValues: map[string]types.AttributeValue{":pk": item["pk"]},
	})
	assertValidationError(t, err)
}

func assertValidationError(t *testing.T, err error) {
	t.Helper()
	var apiErr interface{ ErrorCode() string }
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "ValidationException" {
		t.Errorf("got %v, want ValidationException", err)
	}
}
