package fleetsim

import (
	"context"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dynamodbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	dynamo "github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/dynamo"
)

func CreateTables(ctx context.Context, db *dynamodb.Client, managementCluster string) error {
	suffixes := []string{"-applydesires", "-readdesires"}
	prefixes := []string{dynamo.SpecsPrefix(managementCluster), dynamo.StatusPrefix(managementCluster)}

	for _, prefix := range prefixes {
		for _, suffix := range suffixes {
			tableName := prefix + suffix
			input := &dynamodb.CreateTableInput{
				TableName: aws.String(tableName),
				AttributeDefinitions: []dynamodbtypes.AttributeDefinition{
					{
						AttributeName: aws.String("documentID"),
						AttributeType: dynamodbtypes.ScalarAttributeTypeS,
					},
					{
						AttributeName: aws.String("shard"),
						AttributeType: dynamodbtypes.ScalarAttributeTypeS,
					},
					{
						AttributeName: aws.String("updateTime"),
						AttributeType: dynamodbtypes.ScalarAttributeTypeS,
					},
				},
				KeySchema: []dynamodbtypes.KeySchemaElement{
					{
						AttributeName: aws.String("documentID"),
						KeyType:       dynamodbtypes.KeyTypeHash,
					},
				},
				GlobalSecondaryIndexes: []dynamodbtypes.GlobalSecondaryIndex{
					{
						IndexName: aws.String("updateTime-index"),
						KeySchema: []dynamodbtypes.KeySchemaElement{
							{AttributeName: aws.String("shard"), KeyType: dynamodbtypes.KeyTypeHash},
							{AttributeName: aws.String("updateTime"), KeyType: dynamodbtypes.KeyTypeRange},
						},
						Projection: &dynamodbtypes.Projection{
							ProjectionType: dynamodbtypes.ProjectionTypeAll,
						},
					},
				},
				BillingMode: dynamodbtypes.BillingModePayPerRequest,
			}
			_, err := db.CreateTable(ctx, input)
			if err != nil {
				return fmt.Errorf("create table %s: %w", tableName, err)
			}
		}
	}
	return nil
}
