package render

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"

	seaplanev1alpha1 "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/imagecontent"
)

func mergeImageContentSources(service, customer []hypershiftv1beta1.ImageContentSource, protectedPrefixes []string) ([]hypershiftv1beta1.ImageContentSource, error) {
	if err := imagecontent.Validate(service); err != nil {
		return nil, fmt.Errorf("invalid service-owned image content sources: %w", err)
	}
	if err := imagecontent.Validate(customer); err != nil {
		return nil, fmt.Errorf("invalid customer image content sources: %w", err)
	}

	for i, entry := range customer {
		if prefix, protected := imagecontent.MatchedProtectedPrefix(entry.Source, protectedPrefixes); protected {
			return nil, fmt.Errorf("customer image content source %d uses protected registry namespace %q", i, prefix)
		}
	}

	serviceSources := make(map[string]struct{}, len(service))
	for _, entry := range service {
		serviceSources[entry.Source] = struct{}{}
	}
	for i, entry := range customer {
		if _, exists := serviceSources[entry.Source]; exists {
			return nil, fmt.Errorf("customer image content source %d %q conflicts with a service-owned source", i, entry.Source)
		}
	}

	if len(service) == 0 {
		merged := cloneImageContentSources(customer)
		if err := imagecontent.ValidateSerializedSize(merged); err != nil {
			return nil, err
		}
		return merged, nil
	}

	merged := make([]hypershiftv1beta1.ImageContentSource, 0, len(service)+len(customer))
	merged = append(merged, cloneImageContentSources(service)...)
	merged = append(merged, cloneImageContentSources(customer)...)
	if len(merged) > imagecontent.MaxEntries {
		return nil, fmt.Errorf("effective image content source list has %d entries; maximum is %d", len(merged), imagecontent.MaxEntries)
	}
	if err := imagecontent.ValidateSerializedSize(merged); err != nil {
		return nil, err
	}
	slices.SortStableFunc(merged, func(left, right hypershiftv1beta1.ImageContentSource) int {
		switch {
		case left.Source < right.Source:
			return -1
		case left.Source > right.Source:
			return 1
		default:
			return 0
		}
	})
	return merged, nil
}

func cloneImageContentSources(sources []hypershiftv1beta1.ImageContentSource) []hypershiftv1beta1.ImageContentSource {
	if sources == nil {
		return nil
	}
	cloned := make([]hypershiftv1beta1.ImageContentSource, len(sources))
	for i := range sources {
		cloned[i] = *sources[i].DeepCopy()
	}
	return cloned
}

// customerImageContentSources converts customer-managed Day 2 image mirrors
// into HyperShift imageContentSources entries.
func customerImageContentSources(mirrors []seaplanev1alpha1.ImageMirror) ([]hypershiftv1beta1.ImageContentSource, error) {
	out := make([]hypershiftv1beta1.ImageContentSource, 0, len(mirrors))
	for i, mirror := range mirrors {
		if mirror.Type != "" && mirror.Type != seaplanev1alpha1.ImageMirrorTypeDigest {
			return nil, fmt.Errorf("image mirror %d type %q: only %q is supported", i, mirror.Type, seaplanev1alpha1.ImageMirrorTypeDigest)
		}
		out = append(out, hypershiftv1beta1.ImageContentSource{
			Source:  mirror.Source,
			Mirrors: append([]string(nil), mirror.Mirrors...),
		})
	}
	return out, nil
}

// PlatformImageContentSources combines and validates the platform-owned ECR and
// service image content sources before any cluster is rendered.
func PlatformImageContentSources(ecr ECRMirrorConfig, service []hypershiftv1beta1.ImageContentSource) ([]hypershiftv1beta1.ImageContentSource, error) {
	combined := append(ecrImageContentSources(ecr), cloneImageContentSources(service)...)
	if err := imagecontent.Validate(combined); err != nil {
		return nil, fmt.Errorf("invalid combined platform image content sources (ECR_MIRROR_SOURCES + SERVICE_IMAGE_CONTENT_SOURCES): %w", err)
	}
	return combined, nil
}

// ZeroEgressRequested reports whether the cluster is marked as running in a
// zero-egress VPC via the well-known spec.properties.zero_egress key (v1
// parity with `rosa create cluster --properties zero_egress:true`). An absent
// or unparsable value reads as false; admission validation rejects unparsable
// values on writes, so a stored value is either absent or canonical.
func ZeroEgressRequested(cluster *seaplanev1alpha1.Cluster) bool {
	raw, ok := cluster.Spec.Properties["zero_egress"]
	if !ok {
		return false
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	return err == nil && parsed
}
