package fleetsim

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
)

// SeedAuthorizer installs a scoped Cedar policy in the simulator's DynamoDB.
func SeedAuthorizer(ctx context.Context, db *dynamodb.Client, account, arn, policyText string) (*authz.Service, error) {
	prefix := "fleet-api-" + uuid.NewString()
	config := authz.ServiceConfig{PolicyTable: prefix + "-policies", GlobalTable: prefix + "-global", RegionalTable: prefix + "-regional"}
	for _, table := range []string{config.PolicyTable, config.GlobalTable, config.RegionalTable} {
		_, err := db.CreateTable(ctx, &dynamodb.CreateTableInput{
			TableName: aws.String(table), BillingMode: dbtypes.BillingModePayPerRequest,
			AttributeDefinitions: []dbtypes.AttributeDefinition{
				{AttributeName: aws.String("pk"), AttributeType: dbtypes.ScalarAttributeTypeS},
				{AttributeName: aws.String("sk"), AttributeType: dbtypes.ScalarAttributeTypeS},
			},
			KeySchema: []dbtypes.KeySchemaElement{
				{AttributeName: aws.String("pk"), KeyType: dbtypes.KeyTypeHash},
				{AttributeName: aws.String("sk"), KeyType: dbtypes.KeyTypeRange},
			},
		})
		if err != nil {
			return nil, fmt.Errorf("create auth table %s: %w", table, err)
		}
	}
	const id = "fleet-api-walkthrough"
	policy := authz.StoredPolicy{
		ID: id, OwnerAccountID: account, Revision: uuid.NewString(), Kind: authz.CustomPolicy,
		Content: policyText,
	}
	attachment := authz.StoredAttachment{
		ID: id, OwnerAccountID: account, Revision: uuid.NewString(),
		AttachmentSpec: authz.AttachmentSpec{
			Policy: authz.PolicyRef{ID: id, Kind: authz.CustomPolicy}, Scope: authz.GlobalScope, PrincipalARN: arn,
		},
	}
	if err := writeAuthRecord(ctx, db, config.PolicyTable, "ACCOUNT#"+account, "POLICY#"+id, policy.Revision, policy); err != nil {
		return nil, err
	}
	if err := writeAuthRecord(ctx, db, config.GlobalTable, "ACCOUNT#"+account+"#EXACT#"+arn, "ATTACHMENT#"+id, attachment.Revision, attachment); err != nil {
		return nil, err
	}
	return authz.NewService(db, config, "us-east-1")
}

func writeAuthRecord(ctx context.Context, db *dynamodb.Client, table, pk, sk, revision string, record any) error {
	payload, err := json.Marshal(record)
	if err != nil {
		return err
	}
	item, err := attributevalue.MarshalMap(map[string]string{"pk": pk, "sk": sk, "revision": revision, "record": string(payload)})
	if err != nil {
		return err
	}
	_, err = db.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(table), Item: item})
	return err
}
