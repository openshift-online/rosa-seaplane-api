package seaplanecommon

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

//go:generate mockgen -copyright_file=../hack/tools/mock-license-boilerplate.go.txt -source=interfaces.go -destination=mocks/mock_interfaces.go -package=mocks

type DynamoDBGetItemAPI interface {
	GetItem(context.Context, *dynamodb.GetItemInput, ...func(*dynamodb.Options)) (*dynamodb.GetItemOutput, error)
}

type AssociationReader interface {
	Get(context.Context, string) (Association, error)
}

type STSAPI interface {
	AssumeRole(context.Context, *sts.AssumeRoleInput, ...func(*sts.Options)) (*sts.AssumeRoleOutput, error)
}

type STSFactory func(aws.Config) STSAPI

type RoleAssumer interface {
	AssumeInstallerRole(context.Context, Association, string) error
}
