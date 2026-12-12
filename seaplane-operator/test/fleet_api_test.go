package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/feature/dynamodb/attributevalue"
	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	dbtypes "github.com/aws/aws-sdk-go-v2/service/dynamodb/types"
	"github.com/google/uuid"
	"github.com/gorilla/mux"
	. "github.com/onsi/gomega"
	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/authz"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/handlers"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func postWalkthroughCluster(ctx context.Context, template *api.Cluster, channel string) *httptest.ResponseRecorder {
	handler := newWalkthroughHandler(ctx, template, `permit(principal, action == Seaplane::Action::"CreateCluster", resource);`)
	return postWalkthroughInstall(ctx, handler, template, channel, "", false)
}

func postWalkthroughInstall(ctx context.Context, handler *handlers.ClusterHandler, template *api.Cluster, channel, pin string, disable bool) *httptest.ResponseRecorder {
	request := seaplanedb.InternalToPublicCluster(template)
	request.ObjectMeta = metav1.ObjectMeta{Name: template.Name}
	request.Spec.Channel = channel
	request.Spec.PinVersion = pin
	request.Spec.DisableUpgrades = disable
	request.Spec.HostedCluster.Release.Image = ""
	request.Spec.HostedCluster.IssuerURL = ""
	body, err := json.Marshal(request)
	Expect(err).NotTo(HaveOccurred())
	post := httptest.NewRequest(http.MethodPost, "/api/v0/clusters", bytes.NewReader(body)).WithContext(ctx)
	return serveWalkthroughRequest(template, handler.Create, post)
}

func patchWalkthroughChannel(ctx context.Context, handler *handlers.ClusterHandler, cluster *api.Cluster, channel string, acknowledgements ...string) *httptest.ResponseRecorder {
	type channelChange struct {
		Channel          string   `json:"channel"`
		Acknowledgements []string `json:"upgradeAcknowledgements,omitempty"`
	}
	body, err := json.Marshal(struct {
		Spec channelChange `json:"spec"`
	}{Spec: channelChange{Channel: channel, Acknowledgements: acknowledgements}})
	Expect(err).NotTo(HaveOccurred())
	patch := httptest.NewRequest(http.MethodPatch, "/api/v0/clusters/"+cluster.Name, bytes.NewReader(body)).WithContext(ctx)
	patch = mux.SetURLVars(patch, map[string]string{"id": cluster.Name})
	return serveWalkthroughRequest(cluster, handler.Update, patch)
}

func patchWalkthroughPin(ctx context.Context, handler *handlers.ClusterHandler, cluster *api.Cluster, version string) *httptest.ResponseRecorder {
	body, err := json.Marshal(map[string]any{"spec": map[string]string{"pinVersion": version}})
	Expect(err).NotTo(HaveOccurred())
	patch := httptest.NewRequest(http.MethodPatch, "/api/v0/clusters/"+cluster.Name, bytes.NewReader(body)).WithContext(ctx)
	patch = mux.SetURLVars(patch, map[string]string{"id": cluster.Name})
	return serveWalkthroughRequest(cluster, handler.Update, patch)
}

func newWalkthroughHandler(ctx context.Context, cluster *api.Cluster, policy string, opts ...handlers.ClusterHandlerOption) *handlers.ClusterHandler {
	authorizer := seedFleetAuthorizer(ctx, cluster.Spec.AccountID, cluster.Spec.CreatorARN, policy)
	logger := slog.Default()
	return handlers.NewClusterHandler(seaplanedb.NewClientFrom(k8sClient, logger), "https://oidc.e2e.example.com", 0, authorizer, logger, opts...)
}

func serveWalkthroughRequest(cluster *api.Cluster, handler http.HandlerFunc, request *http.Request) *httptest.ResponseRecorder {
	request.Header.Set(middleware.HeaderAccountID, cluster.Spec.AccountID)
	request.Header.Set(middleware.HeaderCallerARN, cluster.Spec.CreatorARN)
	result := httptest.NewRecorder()
	middleware.Identity(handler).ServeHTTP(result, request)
	return result
}

// Seed the grant in DynamoDB Local so the walkthrough uses the API's
// real Cedar authorizer and Postgres write path.
func seedFleetAuthorizer(ctx context.Context, account, arn, content string) *authz.Service {
	prefix := "fleet-api-" + uuid.NewString()
	config := authz.ServiceConfig{PolicyTable: prefix + "-policies", GlobalTable: prefix + "-global", RegionalTable: prefix + "-regional"}
	for _, table := range []string{config.PolicyTable, config.GlobalTable, config.RegionalTable} {
		_, err := dynamoDBCli.CreateTable(ctx, &dynamodb.CreateTableInput{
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
		Expect(err).NotTo(HaveOccurred())
	}
	const id = "fleet-api-walkthrough"
	policy := authz.StoredPolicy{
		ID: id, OwnerAccountID: account, Revision: uuid.NewString(), Kind: authz.CustomPolicy,
		Content: content,
	}
	attachment := authz.StoredAttachment{
		ID: id, OwnerAccountID: account, Revision: uuid.NewString(),
		AttachmentSpec: authz.AttachmentSpec{
			Policy: authz.PolicyRef{ID: id, Kind: authz.CustomPolicy}, Scope: authz.GlobalScope, PrincipalARN: arn,
		},
	}
	seed := func(table, pk, sk, revision string, record any) {
		payload, err := json.Marshal(record)
		Expect(err).NotTo(HaveOccurred())
		item, err := attributevalue.MarshalMap(map[string]string{"pk": pk, "sk": sk, "revision": revision, "record": string(payload)})
		Expect(err).NotTo(HaveOccurred())
		_, err = dynamoDBCli.PutItem(ctx, &dynamodb.PutItemInput{TableName: aws.String(table), Item: item})
		Expect(err).NotTo(HaveOccurred())
	}
	seed(config.PolicyTable, "ACCOUNT#"+account, "POLICY#"+id, policy.Revision, policy)
	seed(config.GlobalTable, "ACCOUNT#"+account+"#EXACT#"+arn, "ATTACHMENT#"+id, attachment.Revision, attachment)
	authorizer, err := authz.NewService(dynamoDBCli, config, "us-east-1")
	Expect(err).NotTo(HaveOccurred())
	return authorizer
}
