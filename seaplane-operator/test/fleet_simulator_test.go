package integration

import (
	"time"

	"github.com/aws/aws-sdk-go-v2/service/dynamodb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-operator/internal/fleetsim"
)

type mockClusterBehavior = fleetsim.Behavior
type hostedPhase = fleetsim.Phase
type hostedStatusEvent = fleetsim.StatusEvent
type mockHostedCluster = fleetsim.HostedCluster
type hostedFleetSimulator = fleetsim.Simulator

const (
	hostedProgressing = fleetsim.Progressing
	hostedCompleted   = fleetsim.Completed
	hostedFailed      = fleetsim.Failed
	hostedUnhealthy   = fleetsim.Unhealthy
)

var acknowledgeApplyDesires = fleetsim.AcknowledgeApplyDesires

func newHostedFleetSimulator(db *dynamodb.Client, managementCluster string, versionsByImage map[string]string) *hostedFleetSimulator {
	return fleetsim.New(db, managementCluster, versionsByImage, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
}
