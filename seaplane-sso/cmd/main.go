package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/aws/aws-lambda-go/lambda"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/ssm"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-sso/internal/authorizer"
)

func newHandler(ctx context.Context) (*authorizer.Authorizer, error) {
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithHTTPClient(&http.Client{Timeout: 5 * time.Second}),
		config.WithRetryMaxAttempts(2),
	)
	if err != nil {
		return nil, errors.New("cannot load AWS configuration")
	}
	return authorizer.New(ssm.NewFromConfig(cfg))
}

func main() {
	handler, err := newHandler(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	lambda.Start(handler.Handle)
}
