package upgrades

import (
	"errors"
	"testing"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func TestChannelHopFromRunningVersion(t *testing.T) {
	tests := []struct {
		running, channel, intermediate string
		distance                       uint
		reject                         bool
	}{
		{running: "4.20.49", channel: "fast-4.20"},
		{running: "4.20.49", channel: "stable-4.21", distance: 1},
		{running: "4.20.49", channel: "eus-4.22", intermediate: "stable-4.21", distance: 2},
		{running: "4.20.49", channel: "stable-4.22", reject: true},
		{running: "4.20.49", channel: "eus-4.24", reject: true},
		{running: "4.22.1", channel: "stable-4.21", reject: true},
		{running: "4.20.49", channel: "stable-5.0", reject: true},
		{running: "4.20.49", channel: "invalid", reject: true},
		{running: "", channel: "stable-4.21", reject: true},
	}
	for _, tt := range tests {
		t.Run(tt.running+"/"+tt.channel, func(t *testing.T) {
			hops, intermediate, err := ChannelHop(tt.running, tt.channel)
			if (err != nil) != tt.reject || hops != tt.distance || intermediate != tt.intermediate {
				t.Fatalf("got hops=%d, intermediate=%q, err=%v, want hops=%d, intermediate=%q, reject=%v",
					hops, intermediate, err, tt.distance, tt.intermediate, tt.reject)
			}
		})
	}
}

func TestValidateUpgradeLegSeparatesAcknowledgementAndWorkerSkew(t *testing.T) {
	empty := &api.Channel{ObjectMeta: metav1.ObjectMeta{Name: "stable-4.21"}}
	target := empty.DeepCopy()
	target.Status.Default = &api.ChannelRelease{Version: "4.21.1", Image: "example.invalid/release:4.21.1"}
	target.Spec.RequiredAcknowledgements = []string{"workload-change"}
	poolN2 := api.NodePool{ObjectMeta: metav1.ObjectMeta{Name: "n2"}, Status: api.NodePoolStatus{Version: "4.19.1"}}
	poolN3 := *poolN2.DeepCopy()
	poolN3.Status.Version = "4.18.1"
	deleting := *poolN3.DeepCopy()
	stamp := metav1.Now()
	deleting.DeletionTimestamp = &stamp
	unknown := *poolN2.DeepCopy()
	unknown.Status.Version = ""
	otherMajor := *poolN2.DeepCopy()
	otherMajor.Status.Version = "5.0.0"
	tests := []struct {
		name         string
		channel      *api.Channel
		acknowledged []string
		pools        []api.NodePool
		skipAck      bool
		want         error
	}{
		{name: "missing channel", want: ErrUpgradeLegUnavailable},
		{name: "missing default", channel: empty, want: ErrUpgradeLegNoDefault},
		{name: "missing acknowledgement", channel: target, pools: []api.NodePool{poolN3}, want: ErrUpgradeLegAcknowledgement},
		{name: "N-2 allowed", channel: target, acknowledged: []string{"workload-change"}, pools: []api.NodePool{poolN2}},
		{name: "N-3 blocked even when skipping acknowledgements", channel: target, pools: []api.NodePool{poolN3}, skipAck: true, want: ErrUpgradeLegWorkerSkew},
		{name: "deleting pool ignored", channel: target, pools: []api.NodePool{deleting}, skipAck: true},
		{name: "unknown worker version blocks", channel: target, pools: []api.NodePool{unknown}, skipAck: true, want: ErrUpgradeLegWorkerSkew},
		{name: "different worker major blocks", channel: target, pools: []api.NodePool{otherMajor}, skipAck: true, want: ErrUpgradeLegWorkerSkew},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateUpgradeLeg(tt.channel, tt.acknowledged, tt.pools, tt.skipAck); !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}
