package accountaccess

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/config"
	seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type Store interface {
	RegisterAWSAccountAccess(context.Context, string, string, string, string) (AWSAccountAccess, bool, error)
	GetAWSAccountAccess(context.Context, string) (AWSAccountAccess, error)
}

type DynamoDBStore struct {
	client      *dynamodb.Client
	environment string
	tableARN    string
	revision    string
}

func NewStore(client *dynamodb.Client, cfg config.InstallerRoleConfig) (*DynamoDBStore, error) {
	if client == nil {
		return nil, fmt.Errorf("account-access DynamoDB client is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &DynamoDBStore{client: client, environment: cfg.EnvironmentID, tableARN: cfg.AccountAccess.TableARN, revision: ConfigurationRevision(cfg)}, nil
}

func (s *DynamoDBStore) key(account string) map[string]types.AttributeValue {
	return map[string]types.AttributeValue{"pk": textValue(recordKey(s.environment, account)), "sk": textValue("INSTALLER")}
}

func textValue(value string) types.AttributeValue { return &types.AttributeValueMemberS{Value: value} }

func (s *DynamoDBStore) RegisterAWSAccountAccess(ctx context.Context, account, prefix, path, revision string) (AWSAccountAccess, bool, error) {
	if !ValidConfigurationRevision(revision) {
		return AWSAccountAccess{}, false, ErrInvalidInput
	}
	if revision != s.revision {
		return AWSAccountAccess{}, false, ErrConflict
	}
	_, roleARN, err := DeriveRole(account, prefix, path)
	if err != nil {
		return AWSAccountAccess{}, false, err
	}
	record := AWSAccountAccess{CreatedAt: metav1.NewTime(time.Now().UTC().Truncate(time.Second)), AssignmentID: uuid.NewString(), ResourceVersion: uuid.NewString(), AccountID: account, EnvironmentID: s.environment, Prefix: prefix, Path: path, InstallerRoleARN: roleARN, ConfigurationRevision: revision}
	content, err := json.Marshal(record)
	if err != nil {
		return AWSAccountAccess{}, false, err
	}
	item := s.key(account)
	item["assignmentId"], item["resourceVersion"], item["record"] = textValue(record.AssignmentID), textValue(record.ResourceVersion), textValue(string(content))
	_, err = s.client.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(s.tableARN), Item: item, ConditionExpression: aws.String("attribute_not_exists(pk)")})
	if err == nil {
		return record, true, nil
	}
	var conflict *types.ConditionalCheckFailedException
	if !errors.As(err, &conflict) {
		return AWSAccountAccess{}, false, fmt.Errorf("register account-access record: %w", err)
	}
	existing, err := s.GetAWSAccountAccess(ctx, account)
	if err != nil {
		return AWSAccountAccess{}, false, err
	}
	if existing.Prefix != prefix || existing.Path != path {
		return AWSAccountAccess{}, false, ErrConflict
	}
	if existing.ConfigurationRevision != revision {
		updated, err := s.updateRevision(ctx, existing, revision)
		return updated, false, err
	}
	return existing, false, nil
}

func (s *DynamoDBStore) GetAWSAccountAccess(ctx context.Context, account string) (AWSAccountAccess, error) {
	if !accountPattern.MatchString(account) {
		return AWSAccountAccess{}, ErrInvalidInput
	}
	record, err := seaplanecommon.ReadAssociation(ctx, s.client, s.tableARN, s.environment, account)
	if err != nil {
		return AWSAccountAccess{}, fmt.Errorf("read account-access record: %w", err)
	}
	createdAt := metav1.Time{}
	if record.CreatedAt != "" {
		parsed, err := time.Parse(time.RFC3339Nano, record.CreatedAt)
		if err != nil {
			return AWSAccountAccess{}, ErrCorruptRecord
		}
		createdAt = metav1.NewTime(parsed)
	}
	converted := AWSAccountAccess{
		AssignmentID: record.AssignmentID, CreatedAt: createdAt, ResourceVersion: record.ResourceVersion,
		AccountID: record.AccountID, EnvironmentID: record.EnvironmentID, Prefix: record.Prefix,
		Path: record.Path, InstallerRoleARN: record.InstallerRoleARN,
		ConfigurationRevision: record.ConfigurationRevision,
	}
	if err := converted.Validate(s.environment, account); err != nil {
		return AWSAccountAccess{}, ErrCorruptRecord
	}
	return converted, nil
}

func (s *DynamoDBStore) updateRevision(ctx context.Context, expected AWSAccountAccess, revision string) (AWSAccountAccess, error) {
	if err := expected.Validate(s.environment, expected.AccountID); err != nil {
		return AWSAccountAccess{}, err
	}
	updated := expected
	updated.ConfigurationRevision, updated.ResourceVersion = revision, uuid.NewString()
	content, err := json.Marshal(updated)
	if err != nil {
		return AWSAccountAccess{}, err
	}
	_, err = s.client.UpdateItem(ctx, &dynamodb.UpdateItemInput{
		TableName: aws.String(s.tableARN), Key: s.key(expected.AccountID),
		ConditionExpression:      aws.String("assignmentId = :assignment AND resourceVersion = :expected"),
		UpdateExpression:         aws.String("SET #record = :record, resourceVersion = :next"),
		ExpressionAttributeNames: map[string]string{"#record": "record"},
		ExpressionAttributeValues: map[string]types.AttributeValue{
			":assignment": textValue(expected.AssignmentID), ":expected": textValue(expected.ResourceVersion),
			":next": textValue(updated.ResourceVersion), ":record": textValue(string(content)),
		},
	})
	var conflict *types.ConditionalCheckFailedException
	if errors.As(err, &conflict) {
		return AWSAccountAccess{}, ErrConflict
	}
	if err != nil {
		return AWSAccountAccess{}, fmt.Errorf("update account-access record: %w", err)
	}
	return updated, nil
}
