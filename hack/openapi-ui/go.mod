module github.com/openshift-online/rosa-seaplane-api/hack/openapi-ui

go 1.27.0

replace (
	github.com/openshift-online/rosa-seaplane-api/api => ../../api
	github.com/openshift-online/rosa-seaplane-api/clientset => ../../clientset
	github.com/openshift-online/rosa-seaplane-api/seaplane-api => ../../seaplane-api
)

require (
	github.com/aws/aws-sdk-go-v2 v1.51.3
	github.com/aws/aws-sdk-go-v2/config v1.34.4
	github.com/aws/aws-sdk-go-v2/credentials v1.22.4
	github.com/aws/aws-sdk-go-v2/service/cloudformation v1.90.2
	github.com/aws/aws-sdk-go-v2/service/ec2 v1.358.1
	github.com/aws/aws-sdk-go-v2/service/iam v1.72.4
	github.com/aws/aws-sdk-go-v2/service/sts v1.57.4
	github.com/aws/smithy-go v1.33.1
	github.com/cedar-policy/cedar-go v1.9.5
	github.com/openshift-online/rosa-seaplane-api/clientset v0.1.31
	github.com/openshift-online/rosa-seaplane-api/seaplane-api v0.0.0
	github.com/swaggest/swgui v1.8.9
	github.com/vearutop/statigz v1.5.0
	sigs.k8s.io/yaml v1.6.0
)

require (
	github.com/aws/aws-sdk-go-v2/feature/ec2/imds v1.20.18 // indirect
	github.com/aws/aws-sdk-go-v2/internal/configsources v1.5.21 // indirect
	github.com/aws/aws-sdk-go-v2/internal/endpoints/v2 v2.8.21 // indirect
	github.com/aws/aws-sdk-go-v2/internal/v4a v1.5.21 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/accept-encoding v1.13.33 // indirect
	github.com/aws/aws-sdk-go-v2/service/internal/presigned-url v1.14.21 // indirect
	github.com/aws/aws-sdk-go-v2/service/signin v1.16.4 // indirect
	github.com/aws/aws-sdk-go-v2/service/sso v1.41.4 // indirect
	github.com/aws/aws-sdk-go-v2/service/ssooidc v1.46.4 // indirect
	github.com/go-json-experiment/json v1.27.2 // indirect
	go.yaml.in/yaml/v2 v2.4.4 // indirect
	golang.org/x/exp v0.0.0-20261113113407-e3970619a1a4 // indirect
)
