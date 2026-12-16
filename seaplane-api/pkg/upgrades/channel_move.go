package upgrades

import (
	"errors"
	"fmt"
	"slices"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"k8s.io/apimachinery/pkg/util/version"
)

var (
	ErrUpgradeLegUnavailable     = errors.New("intermediate channel is unavailable")
	ErrUpgradeLegNoDefault       = errors.New("has no eligible default release")
	ErrUpgradeLegAcknowledgement = errors.New("requires acknowledgement")
	ErrUpgradeLegWorkerSkew      = errors.New("would have unknown or N-3 version skew")
)

func intermediateChannel(major, minor int) string {
	// The intermediate minor of an EUS hop uses the regular stable stream.
	return fmt.Sprintf("stable-%d.%d", major, minor)
}

// ChannelHop determines the control-plane hops from the running version.
func ChannelHop(running, target string) (uint, string, error) {
	group, major, minor, ok := api.ChannelMinor(target)
	current, err := version.ParseSemantic(running)
	if !ok || err != nil || uint(major) != current.Major() || uint(minor) < current.Minor() {
		return 0, "", fmt.Errorf("target channel must be on the running minor or a supported newer minor")
	}
	distance := uint(minor) - current.Minor()
	if distance > 2 || (distance == 2 && group != "eus") {
		return 0, "", fmt.Errorf("only adjacent minors and two-minor EUS moves are supported")
	}
	if distance == 2 {
		return distance, intermediateChannel(major, minor-1), nil
	}
	return distance, "", nil
}

func ValidateUpgradeLeg(channel *api.Channel, acknowledgements []string, pools []api.NodePool, skipAcknowledgements bool) error {
	if channel == nil {
		return ErrUpgradeLegUnavailable
	}
	if !channel.HasUsableDefault() {
		return fmt.Errorf("%s %w", channel.Name, ErrUpgradeLegNoDefault)
	}
	if !skipAcknowledgements {
		for _, acknowledgement := range channel.Spec.RequiredAcknowledgements {
			if !slices.Contains(acknowledgements, acknowledgement) {
				return fmt.Errorf("%s %w %q", channel.Name, ErrUpgradeLegAcknowledgement, acknowledgement)
			}
		}
	}
	return ValidateUpgradeSkew(channel.Name, pools)
}

// ValidateUpgradeSkew checks the active node pools against the channel's minor.
func ValidateUpgradeSkew(channel string, pools []api.NodePool) error {
	_, major, minor, ok := api.ChannelMinor(channel)
	if !ok {
		return fmt.Errorf("invalid upgrade channel %q", channel)
	}
	for _, pool := range pools {
		if !pool.DeletionTimestamp.IsZero() {
			continue
		}
		running, err := version.ParseSemantic(pool.Status.Version)
		if err != nil || running.Major() != uint(major) || uint(minor) >= running.Minor()+3 {
			return fmt.Errorf("%s cannot upgrade while node pool %s %w", channel, pool.Name, ErrUpgradeLegWorkerSkew)
		}
	}
	return nil
}
