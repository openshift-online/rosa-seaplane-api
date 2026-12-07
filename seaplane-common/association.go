package seaplanecommon

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"
)

// Association is the durable environment/account record shared by the platform
// API and operator. It is not itself a public Kubernetes resource.
type Association struct {
	AssignmentID          string `json:"assignmentId"`
	CreatedAt             string `json:"createdAt,omitempty"`
	ResourceVersion       string `json:"resourceVersion"`
	AccountID             string `json:"accountId"`
	EnvironmentID         string `json:"environmentId"`
	Prefix                string `json:"prefix"`
	Path                  string `json:"path"`
	InstallerRoleARN      string `json:"installerRoleArn"`
	ConfigurationRevision string `json:"configurationRevision"`
}

type DynamoDBAssociationReader struct {
	client      DynamoDBGetItemAPI
	tableARN    string
	environment string
}

func NewDynamoDBAssociationReader(client DynamoDBGetItemAPI, cfg Config) (*DynamoDBAssociationReader, error) {
	if client == nil {
		return nil, fmt.Errorf("account-access DynamoDB client is required")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &DynamoDBAssociationReader{
		client:      client,
		tableARN:    cfg.AccountAccess.TableARN,
		environment: cfg.EnvironmentID,
	}, nil
}

func AssociationPartitionKey(environmentID, accountID string) string {
	return strings.Join([]string{"ENV", environmentID, "ACCOUNT", accountID}, "#")
}

func stringAttribute(item map[string]types.AttributeValue, key string) string {
	value, _ := item[key].(*types.AttributeValueMemberS)
	if value == nil {
		return ""
	}
	return value.Value
}

func (r *DynamoDBAssociationReader) Get(ctx context.Context, accountID string) (Association, error) {
	return ReadAssociation(ctx, r.client, r.tableARN, r.environment, accountID)
}

func ReadAssociation(ctx context.Context, client DynamoDBGetItemAPI, tableARN, environmentID, accountID string) (Association, error) {
	if client == nil || tableARN == "" || environmentID == "" {
		return Association{}, fmt.Errorf("association reader is not configured")
	}
	if !accountPattern.MatchString(accountID) {
		return Association{}, ErrInvalidInput
	}
	pk := AssociationPartitionKey(environmentID, accountID)
	out, err := client.GetItem(ctx, &dynamodb.GetItemInput{
		TableName:      aws.String(tableARN),
		ConsistentRead: aws.Bool(true),
		Key: map[string]types.AttributeValue{
			"pk": &types.AttributeValueMemberS{Value: pk},
			"sk": &types.AttributeValueMemberS{Value: "INSTALLER"},
		},
	})
	if err != nil {
		return Association{}, fmt.Errorf("read installer-role association: %w", err)
	}
	if out == nil || len(out.Item) == 0 {
		return Association{}, ErrSetupRequired
	}
	if stringAttribute(out.Item, "pk") != pk || stringAttribute(out.Item, "sk") != "INSTALLER" {
		return Association{}, ErrCorruptRecord
	}
	var association Association
	if err := json.Unmarshal([]byte(stringAttribute(out.Item, "record")), &association); err != nil {
		return Association{}, fmt.Errorf("%w: malformed record", ErrCorruptRecord)
	}
	if err := association.Validate(environmentID, accountID); err != nil ||
		stringAttribute(out.Item, "assignmentId") != association.AssignmentID ||
		stringAttribute(out.Item, "resourceVersion") != association.ResourceVersion {
		return Association{}, ErrCorruptRecord
	}
	return association, nil
}

func DeriveRole(accountID, prefix, path string) (string, string, error) {
	if !accountPattern.MatchString(accountID) {
		return "", "", fmt.Errorf("%w: account must contain 12 digits", ErrInvalidInput)
	}
	if !prefixPattern.MatchString(prefix) || len(prefix)+len(InstallerRoleSuffix) > 64 {
		return "", "", fmt.Errorf("%w: prefix must contain 1-%d IAM role-name characters", ErrInvalidInput, 64-len(InstallerRoleSuffix))
	}
	if path == "" || path == "//" || len(path) > 512 || path[0] != '/' || path[len(path)-1] != '/' {
		return "", "", fmt.Errorf("%w: IAM path must start and end with / and contain at most 512 bytes", ErrInvalidInput)
	}
	for _, c := range path {
		if c < 0x21 || c > 0x7e || c == '*' || c == '?' {
			return "", "", fmt.Errorf("%w: IAM path must contain printable ASCII without wildcards", ErrInvalidInput)
		}
	}
	name := prefix + InstallerRoleSuffix
	return name, "arn:aws:iam::" + accountID + ":role" + path + name, nil
}

func (association Association) Validate(environmentID, accountID string) error {
	_, expectedARN, err := DeriveRole(accountID, association.Prefix, association.Path)
	if err != nil || association.AccountID != accountID || association.EnvironmentID != environmentID ||
		association.InstallerRoleARN != expectedARN || !ValidVersion(association.AssignmentID) ||
		!ValidVersion(association.ResourceVersion) {
		return ErrCorruptRecord
	}
	if association.ConfigurationRevision != "" && !ValidConfigurationRevision(association.ConfigurationRevision) {
		return ErrCorruptRecord
	}
	return nil
}

func ValidVersion(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func ValidConfigurationRevision(value string) bool {
	return revisionPattern.MatchString(value)
}

func RequiredTags() map[string]string {
	return map[string]string{"red-hat-managed": "true", "seaplane-access": "true"}
}

func ConfigurationRevision(cfg Config) string {
	content, _ := json.Marshal(struct {
		Config Config
		Tags   map[string]string
	}{cfg, RequiredTags()})
	return fmt.Sprintf("%x", sha256.Sum256(content))
}

func RoleName(association Association) string {
	return association.Prefix + InstallerRoleSuffix
}

func TrustPolicy(jumpRoleARN, accountID string) json.RawMessage {
	policy, _ := json.Marshal(map[string]any{
		"Version": "2012-10-17",
		"Statement": []any{map[string]any{
			"Effect": "Allow", "Principal": map[string]string{"AWS": jumpRoleARN}, "Action": "sts:AssumeRole",
			"Condition": map[string]any{"StringEquals": map[string]string{"sts:ExternalId": accountID}},
		}},
	})
	return policy
}
