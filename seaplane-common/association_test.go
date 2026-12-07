package seaplanecommon_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-common/mocks"
	"go.uber.org/mock/gomock"
)

func TestDynamoDBAssociationReaderBindsEnvironmentAndOwner(t *testing.T) {
	cfg := testConfig()
	const accountID = "123456789012"
	_, roleARN, err := DeriveRole(accountID, "Example", "/custom/")
	if err != nil {
		t.Fatal(err)
	}
	record := Association{
		AssignmentID: "550e8400-e29b-41d4-a716-446655440000", ResourceVersion: "550e8400-e29b-41d4-a716-446655440001",
		AccountID: accountID, EnvironmentID: cfg.EnvironmentID, Prefix: "Example", Path: "/custom/",
		InstallerRoleARN: roleARN, ConfigurationRevision: ConfigurationRevision(cfg),
	}
	content, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	pk := AssociationPartitionKey(cfg.EnvironmentID, accountID)
	ctrl := gomock.NewController(t)
	db := mocks.NewMockDynamoDBGetItemAPI(ctrl)
	db.EXPECT().GetItem(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, input *dynamodb.GetItemInput, _ ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error) {
		if aws.ToString(input.TableName) != cfg.AccountAccess.TableARN || aws.ToBool(input.ConsistentRead) != true {
			t.Errorf("unexpected DynamoDB query: %+v", input)
		}
		return &dynamodb.GetItemOutput{Item: map[string]types.AttributeValue{
			"pk":              &types.AttributeValueMemberS{Value: pk},
			"sk":              &types.AttributeValueMemberS{Value: "INSTALLER"},
			"assignmentId":    &types.AttributeValueMemberS{Value: record.AssignmentID},
			"resourceVersion": &types.AttributeValueMemberS{Value: record.ResourceVersion},
			"record":          &types.AttributeValueMemberS{Value: string(content)},
		}}, nil
	})
	reader, err := NewDynamoDBAssociationReader(db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.Get(t.Context(), accountID)
	if err != nil || got != record {
		t.Fatalf("got %+v, %v; want %+v", got, err, record)
	}
}

func TestDynamoDBAssociationReaderRejectsMissingAndCorruptRecords(t *testing.T) {
	cfg := testConfig()
	ctrl := gomock.NewController(t)
	db := mocks.NewMockDynamoDBGetItemAPI(ctrl)
	db.EXPECT().GetItem(gomock.Any(), gomock.Any()).Return(&dynamodb.GetItemOutput{}, nil)
	reader, err := NewDynamoDBAssociationReader(db, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.Get(t.Context(), "123456789012"); !errors.Is(err, ErrSetupRequired) {
		t.Fatalf("missing association error = %v", err)
	}

	corruptDB := mocks.NewMockDynamoDBGetItemAPI(gomock.NewController(t))
	corruptDB.EXPECT().GetItem(gomock.Any(), gomock.Any()).Return(&dynamodb.GetItemOutput{Item: map[string]types.AttributeValue{
		"pk":     &types.AttributeValueMemberS{Value: "ENV#other#ACCOUNT#123456789012"},
		"sk":     &types.AttributeValueMemberS{Value: "INSTALLER"},
		"record": &types.AttributeValueMemberS{Value: `{}`},
	}}, nil)
	corruptReader, err := NewDynamoDBAssociationReader(corruptDB, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := corruptReader.Get(t.Context(), "123456789012"); !errors.Is(err, ErrCorruptRecord) {
		t.Fatalf("corrupt association error = %v", err)
	}
}
