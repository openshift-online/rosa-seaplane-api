package v1alpha1

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/version"
)

var (
	ErrUpgradeLegUnavailable     = errors.New("intermediate channel is unavailable")
	ErrUpgradeLegNoDefault       = errors.New("has no eligible default release")
	ErrUpgradeLegAcknowledgement = errors.New("requires acknowledgement")
	ErrUpgradeLegWorkerSkew      = errors.New("would have unknown or N-3 version skew")
)

const ChannelNamespace = "seaplane-channels"

const PinVersionLabel = "seaplane.io/pin-version"

const (
	TargetedForUpgrade    = "TargetedForUpgrade"
	UpgradeSuccessful     = "UpgradeSuccessful"
	UpgradeSuccessfulSoak = "UpgradeSuccessfulSoak"
	ChannelSelectable     = "Selectable"
	ChannelCatalogReady   = "CatalogReady"
	ChannelListed         = "Listed"
	ChannelAllowed        = "Allowed"
)

// ChannelKey identifies a regional release stream by name. A Cluster selects
// the stream, whose default can change across reconciles.
func ChannelKey(name string) types.NamespacedName {
	return types.NamespacedName{Namespace: ChannelNamespace, Name: name}
}

// ChannelMinor parses stream names such as stable-4.20.
func ChannelMinor(name string) (group string, major, minor int, ok bool) {
	index := strings.LastIndexByte(name, '-')
	if index < 1 {
		return "", 0, 0, false
	}
	majorText, minorText, found := strings.Cut(name[index+1:], ".")
	major, majorErr := strconv.Atoi(majorText)
	minor, minorErr := strconv.Atoi(minorText)
	return name[:index], major, minor, found && majorErr == nil && minorErr == nil && major > 0 && minor >= 0
}

func IntermediateChannel(major, minor int) string {
	// The intermediate minor of an EUS hop uses the regular stable stream.
	return fmt.Sprintf("stable-%d.%d", major, minor)
}

// ChannelHop determines the control-plane hops from the running version.
func ChannelHop(running, target string) (uint, string, error) {
	group, major, minor, ok := ChannelMinor(target)
	current, err := version.ParseSemantic(running)
	if !ok || err != nil || uint(major) != current.Major() || uint(minor) < current.Minor() {
		return 0, "", fmt.Errorf("target channel must be on the running minor or a supported newer minor")
	}
	distance := uint(minor) - current.Minor()
	if distance > 2 || (distance == 2 && group != "eus") {
		return 0, "", fmt.Errorf("only adjacent minors and two-minor EUS moves are supported")
	}
	if distance == 2 {
		return distance, IntermediateChannel(major, minor-1), nil
	}
	return distance, "", nil
}

func ValidateUpgradeLeg(channel *Channel, acknowledgements []string, pools []NodePool, skipAcknowledgements bool) error {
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

func ValidateUpgradeSkew(channel string, pools []NodePool) error {
	_, major, minor, ok := ChannelMinor(channel)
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

type ChannelRelease struct {
	Version string `json:"version"`
	Image   string `json:"image"`
}

// RegionalChannelReleases contains unambiguous payloads known to an enabled channel.
func RegionalChannelReleases(channels []Channel) map[string]ChannelRelease {
	releases := make(map[string]ChannelRelease)
	add := func(release ChannelRelease) {
		if release.Image == "" {
			return
		}
		if previous, found := releases[release.Version]; found && previous.Image != release.Image {
			release.Image = ""
		}
		releases[release.Version] = release
	}
	for i := range channels {
		channel := &channels[i]
		if !channel.DeletionTimestamp.IsZero() || channel.Disabled() {
			continue
		}
		for _, release := range channel.Status.Releases {
			add(release)
		}
		if release := channel.Status.Default; release != nil {
			add(*release)
		}
	}
	return releases
}

func (c *Channel) Disabled() bool {
	return meta.IsStatusConditionPresentAndEqual(c.Status.Conditions, ChannelListed, metav1.ConditionFalse) ||
		meta.IsStatusConditionPresentAndEqual(c.Status.Conditions, ChannelAllowed, metav1.ConditionFalse)
}

func (c *Channel) HasUsableDefault() bool {
	if c == nil || !c.DeletionTimestamp.IsZero() || c.Disabled() || c.Status.Default == nil {
		return false
	}
	release := c.Status.Default
	_, major, minor, ok := ChannelMinor(c.Name)
	parsed, err := version.ParseSemantic(release.Version)
	return ok && err == nil && parsed.Major() == uint(major) && parsed.Minor() == uint(minor) && release.Image != "" &&
		!slices.Contains(c.Status.ExcludedVersions, release.Version)
}

// CompletedRelease records the latest completed HostedCluster attempt and its health.
type CompletedRelease struct {
	ChannelRelease     `json:",inline"`
	ObservedGeneration int64        `json:"observedGeneration"`
	CompletedAt        *metav1.Time `json:"completedAt,omitempty"`
	Healthy            bool         `json:"healthy"`
	HealthySince       *metav1.Time `json:"healthySince,omitempty"`
}

type ClusterUpgrade struct {
	Target          ChannelRelease `json:"target"`
	Channel         string         `json:"channel"`
	TargetedAt      metav1.Time    `json:"targetedAt"`
	SuccessfulAt    *metav1.Time   `json:"successfulAt,omitempty"`
	HealthySince    *metav1.Time   `json:"healthySince,omitempty"`
	SoakInterrupted bool           `json:"soakInterrupted,omitempty"`
	SoakedAt        *metav1.Time   `json:"soakedAt,omitempty"`
	PinVersion      string         `json:"pinVersion,omitempty"`
}

type UpgradeQueue struct {
	Channel        string       `json:"channel"`
	PinVersion     string       `json:"pinVersion,omitempty"`
	WaitingSince   *metav1.Time `json:"waitingSince,omitempty"`
	UnhealthySince *metav1.Time `json:"unhealthySince,omitempty"`
}

type UpgradeStart struct {
	Channel string `json:"channel"`
	Version string `json:"version"`
}

type EOLNotice struct {
	Key         string      `json:"key"`
	ScheduledAt metav1.Time `json:"scheduledAt"`
	Delivered   bool        `json:"delivered"`
}

type ChannelSpec struct {
	// FeatureGates lists the account gates required to select the channel.
	// +optional
	FeatureGates []string `json:"feature_gates,omitempty"`
	// MinVersion raises the default above the normal rollout offsets.
	// +optional
	MinVersion string `json:"minVersion,omitempty"`
	// +optional
	RequiredAcknowledgements []string `json:"requiredAcknowledgements,omitempty"`
	// +optional
	InstallsClosedDate *metav1.Time `json:"installsClosedDate,omitempty"`
	// +optional
	EOLDate *metav1.Time `json:"eolDate,omitempty"`
}

type ChannelStatus struct {
	// Default is the release currently offered for installs and upgrades.
	// +optional
	Default *ChannelRelease `json:"default,omitempty"`
	// Releases are known payloads, including explicit pin targets.
	// +optional
	Releases []ChannelRelease `json:"releases,omitempty"`
	// +optional
	ExcludedVersions []string `json:"excludedVersions,omitempty"`
	// ListedSince records when the catalog first observed each release in this channel.
	// +k8s:openapi-gen=false
	// +optional
	ListedSince map[string]metav1.Time `json:"listedSince,omitempty"`
	// Conditions report channel discovery and selectability.
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
	// +k8s:openapi-gen=false
	// +optional
	FloorUnavailable bool `json:"floorUnavailable,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Namespaced

// Channel is a Postgres-backed release stream owned by the regional operator.
type Channel struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`
	Spec              ChannelSpec   `json:"spec,omitzero"`
	Status            ChannelStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

type ChannelList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Channel `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Channel{}, &ChannelList{})
		return nil
	})
}
