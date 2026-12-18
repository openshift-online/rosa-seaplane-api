module github.com/openshift-online/rosa-seaplane-api/seaplane-common

go 1.26.3

require (
	github.com/aws/aws-sdk-go-v2 v1.50.0
	github.com/aws/aws-sdk-go-v2/credentials v1.22.0
	github.com/aws/aws-sdk-go-v2/service/dynamodb v1.76.0
	github.com/aws/aws-sdk-go-v2/service/sts v1.57.0
	github.com/google/uuid v1.6.0
	go.uber.org/mock v0.6.0
	gopkg.in/yaml.v3 v3.0.1
)

require (
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.17 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.17 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.17 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.29 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/endpoint-discovery v1.13.17 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.17 // indirect
	github.com/aws/smithy-go v1.30.1 // indirect
)
