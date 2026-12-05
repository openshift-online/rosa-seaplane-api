// Command main is the AWS Lambda entry point for the browser API Gateway
// custom authorizer.
package main

import (
	"log"

	"github.com/aws/aws-lambda-go/lambda"

	"github.com/openshift-online/rosa-seaplane-api/custom-authorizer/internal/authorizer"
)

func main() {
	cfg, err := authorizer.ConfigFromEnv()
	if err != nil {
		log.Fatalf("invalid authorizer configuration: %v", err)
	}

	lambda.Start(authorizer.NewHandler(cfg).Handle)
}
