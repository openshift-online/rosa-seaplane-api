package imagecontent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	hypershiftv1beta1 "github.com/openshift/hypershift/api/hypershift/v1beta1"
	k8svalidation "k8s.io/apimachinery/pkg/util/validation"
)

const (
	MaxEntries             = 255
	MaxMirrorsPerSource    = 255
	MaxRepositoryNameChars = 255
	// MaxSerializedBytes caps the compact JSON size of the effective
	// imageContentSources list. The rendered HostedCluster is published as a
	// single DynamoDB item (400 KB limit), so the mirror list must leave room
	// for the rest of the cluster spec and item overhead.
	MaxSerializedBytes = 200 * 1024
)

// DefaultProtectedRepositoryPrefixes are the service namespaces that customer
// IDMS entries must not reference directly. Matching is exact or by path
// prefix, never by substring. Deployments may override the list with
// PROTECTED_REPOSITORY_PREFIXES; DefaultProtectedRepositoryPrefixes applies
// when no override is configured.
var DefaultProtectedRepositoryPrefixes = []string{
	"quay.io/openshift-release-dev/ocp-v4.0-art-dev",
	"quay.io/openshift-release-dev/ocp-release",
	"quay.io/app-sre",
	"registry.redhat.io",
	"registry.access.redhat.com",
}

// pathSegmentRE matches one lowercase repository path segment.
var pathSegmentRE = regexp.MustCompile(`^[a-z0-9]+(?:(?:[._]|__|[-]+)[a-z0-9]+)*$`)

// portRE matches a decimal port; strconv.Atoi would also accept a leading sign.
var portRE = regexp.MustCompile(`^[0-9]+$`)

// ValidateRepository validates a canonical registry/repository reference. It
// rejects URLs, credentials, tags, digests, whitespace, uppercase characters,
// and familiar-name normalization. A wildcard is permitted only as the leading
// label of the host ("*.example.com[/path]"), matching the image mirror
// patterns supported by ImageDigestMirrorSet.
func ValidateRepository(value string) (string, error) {
	if value == "" {
		return "", fmt.Errorf("must not be empty")
	}
	if len(value) > MaxRepositoryNameChars {
		return "", fmt.Errorf("must not exceed %d characters", MaxRepositoryNameChars)
	}
	if strings.ToLower(value) != value {
		return "", fmt.Errorf("must contain only lowercase characters")
	}
	if strings.Contains(value, "://") {
		return "", fmt.Errorf("must be a registry/repository reference, not a URL")
	}
	if strings.IndexFunc(value, unicode.IsSpace) >= 0 {
		return "", fmt.Errorf("must not contain whitespace")
	}
	if strings.Contains(value, "*") {
		return validateWildcardRepository(value)
	}
	if strings.ContainsAny(value, "?") {
		return "", fmt.Errorf("must not contain wildcards")
	}
	// Registry-only scopes such as "registry.example.com" or
	// "registry.example.com:5000" are valid IDMS patterns and are validated as
	// hosts. Familiar short names such as "busybox" are rejected below.
	if !strings.Contains(value, "/") && looksLikeRegistryHost(value) {
		if err := validateRegistryHost(value); err != nil {
			return "", err
		}
		return value, nil
	}

	host, path, hasPath := strings.Cut(value, "/")
	if !looksLikeRegistryHost(host) {
		return "", fmt.Errorf("must be a canonical registry/repository reference")
	}
	if err := validateRegistryHost(host); err != nil {
		return "", err
	}
	if !hasPath || path == "" {
		return "", fmt.Errorf("must be a registry/repository reference: empty path")
	}
	if strings.Contains(path, "@") {
		return "", fmt.Errorf("must not include a digest")
	}
	if strings.Contains(path, ":") {
		return "", fmt.Errorf("must not include a tag")
	}
	for _, segment := range strings.Split(path, "/") {
		if !pathSegmentRE.MatchString(segment) {
			return "", fmt.Errorf("must be a registry/repository reference: invalid path segment %q", segment)
		}
	}
	return value, nil
}

// looksLikeRegistryHost reports whether a slash-free value should be treated as
// a registry host rather than a familiar image name.
func looksLikeRegistryHost(value string) bool {
	return value == "localhost" || strings.ContainsAny(value, ".:")
}

// validateRegistryHost validates host[:port].
func validateRegistryHost(value string) error {
	hostname, port := value, ""
	if idx := strings.LastIndex(value, ":"); idx >= 0 {
		hostname, port = value[:idx], value[idx+1:]
		if port == "" {
			return fmt.Errorf("must be a registry/repository reference: invalid port")
		}
	}
	if hostname != "localhost" {
		if errs := k8svalidation.IsDNS1123Subdomain(hostname); len(errs) > 0 {
			return fmt.Errorf("registry host %q is not a valid DNS-1123 subdomain: %s", hostname, strings.Join(errs, ", "))
		}
	}
	if port != "" {
		if !portRE.MatchString(port) {
			return fmt.Errorf("must be a registry/repository reference: invalid port %q", port)
		}
		parsed, err := strconv.Atoi(port)
		if err != nil || parsed < 1 || parsed > 65535 || strconv.Itoa(parsed) != port {
			return fmt.Errorf("must be a registry/repository reference: invalid port %q", port)
		}
	}
	return nil
}

// ValidateMirrorRepository validates a mirror destination. Mirrors are concrete
// repositories, so wildcard host patterns (valid for sources) are rejected.
func ValidateMirrorRepository(value string) (string, error) {
	if strings.ContainsAny(value, "*?") {
		return "", fmt.Errorf("must not contain wildcards")
	}
	return ValidateRepository(value)
}

// validateWildcardRepository validates the "[*.]host" form. ImageDigestMirrorSet
// only supports a wildcard as the whole source host; paths and ports are not
// allowed with a wildcard.
func validateWildcardRepository(value string) (string, error) {
	if !strings.HasPrefix(value, "*.") {
		return "", fmt.Errorf("wildcard is only allowed as a leading \"*.\" host label")
	}
	if strings.Contains(value, "/") {
		return "", fmt.Errorf("wildcard source must be a host only (no path)")
	}
	if strings.Contains(value, ":") {
		return "", fmt.Errorf("wildcard source must be a host only (no port)")
	}
	base := strings.TrimPrefix(value, "*.")
	if base == "" {
		return "", fmt.Errorf("wildcard host must include a domain")
	}
	if errs := k8svalidation.IsDNS1123Subdomain(base); len(errs) > 0 {
		return "", fmt.Errorf("wildcard host %q is not a valid DNS-1123 subdomain: %s", base, strings.Join(errs, ", "))
	}
	return value, nil
}

// MatchedProtectedPrefix returns the protected namespace matched by value.
// A nil or empty prefixes list falls back to DefaultProtectedRepositoryPrefixes.
func MatchedProtectedPrefix(value string, prefixes []string) (string, bool) {
	if len(prefixes) == 0 {
		prefixes = DefaultProtectedRepositoryPrefixes
	}
	value = strings.ToLower(strings.TrimSuffix(value, "/"))
	// A registry reference may spell the default HTTPS port explicitly
	// ("registry.redhat.io:443"). Normalize it away so both spellings hit the
	// same protected-namespace guard; other ports are part of the registry
	// identity and are preserved.
	value = normalizeDefaultRegistryPort(value)
	host := value
	if idx := strings.Index(value, "/"); idx >= 0 {
		host = value[:idx]
	}
	for _, prefix := range prefixes {
		if value == prefix || strings.HasPrefix(value, prefix+"/") {
			return prefix, true
		}
		// A registry-only scope such as "quay.io" is an ancestor of a protected
		// namespace ("quay.io/app-sre") and would redirect its pulls.
		if strings.HasPrefix(prefix, value+"/") {
			return prefix, true
		}
		// A wildcard source such as "*.redhat.io" covers protected hosts such
		// as "registry.redhat.io". Treat any covered protected host as a match
		// so the protected-namespace policy cannot be bypassed by wildcards.
		if strings.HasPrefix(host, "*.") {
			base := strings.TrimPrefix(host, "*.")
			if idx := strings.Index(base, ":"); idx >= 0 {
				base = base[:idx]
			}
			prefixHost := prefix
			if idx := strings.Index(prefixHost, "/"); idx >= 0 {
				prefixHost = prefixHost[:idx]
			}
			if idx := strings.Index(prefixHost, ":"); idx >= 0 {
				prefixHost = prefixHost[:idx]
			}
			if prefixHost == base || strings.HasSuffix(prefixHost, "."+base) {
				return prefix, true
			}
		}
	}
	return "", false
}

// normalizeDefaultRegistryPort removes an explicit ":443" from the registry
// host, keeping any repository path intact.
func normalizeDefaultRegistryPort(value string) string {
	host, rest := value, ""
	if idx := strings.Index(value, "/"); idx >= 0 {
		host, rest = value[:idx], value[idx:]
	}
	idx := strings.LastIndex(host, ":")
	if idx < 0 {
		return value
	}
	port := host[idx+1:]
	parsed, err := strconv.Atoi(port)
	if err == nil && portRE.MatchString(port) && parsed == 443 {
		return host[:idx] + rest
	}
	return value
}

// SerializedSize returns the compact JSON size of an image content source list.
func SerializedSize(sources []hypershiftv1beta1.ImageContentSource) (int, error) {
	if len(sources) == 0 {
		return 0, nil
	}
	data, err := json.Marshal(sources)
	if err != nil {
		return 0, fmt.Errorf("marshal image content sources: %w", err)
	}
	return len(data), nil
}

// ValidateSerializedSize rejects lists whose serialized JSON exceeds
// MaxSerializedBytes.
func ValidateSerializedSize(sources []hypershiftv1beta1.ImageContentSource) error {
	size, err := SerializedSize(sources)
	if err != nil {
		return err
	}
	if size > MaxSerializedBytes {
		return fmt.Errorf("serialized image content sources must not exceed %d bytes (got %d)", MaxSerializedBytes, size)
	}
	return nil
}

// Validate validates a service-owned image content source list.
func Validate(sources []hypershiftv1beta1.ImageContentSource) error {
	if len(sources) > MaxEntries {
		return fmt.Errorf("must not exceed %d entries", MaxEntries)
	}

	seenSources := make(map[string]int, len(sources))
	for i, entry := range sources {
		source, err := ValidateRepository(entry.Source)
		if err != nil {
			return fmt.Errorf("entry %d source: %w", i, err)
		}
		if previous, exists := seenSources[source]; exists {
			return fmt.Errorf("entry %d source %q duplicates entry %d", i, source, previous)
		}
		seenSources[source] = i

		if len(entry.Mirrors) == 0 {
			return fmt.Errorf("entry %d mirrors: must contain at least one mirror", i)
		}
		if len(entry.Mirrors) > MaxMirrorsPerSource {
			return fmt.Errorf("entry %d mirrors: must not exceed %d entries", i, MaxMirrorsPerSource)
		}
		seenMirrors := make(map[string]int, len(entry.Mirrors))
		for j, mirror := range entry.Mirrors {
			mirror, err := ValidateMirrorRepository(mirror)
			if err != nil {
				return fmt.Errorf("entry %d mirror %d: %w", i, j, err)
			}
			if mirror == source {
				return fmt.Errorf("entry %d mirror %d: must differ from source %q", i, j, source)
			}
			if previous, exists := seenMirrors[mirror]; exists {
				return fmt.Errorf("entry %d mirror %d %q duplicates mirror %d", i, j, mirror, previous)
			}
			seenMirrors[mirror] = j
		}
	}
	return nil
}

// ParseJSON parses and validates a JSON-encoded service-owned mirror list.
func ParseJSON(data []byte) ([]hypershiftv1beta1.ImageContentSource, error) {
	var sources []hypershiftv1beta1.ImageContentSource
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&sources); err != nil {
		return nil, fmt.Errorf("decode image content sources: %w", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("decode image content sources: unexpected trailing JSON value")
		}
		return nil, fmt.Errorf("decode image content sources: %w", err)
	}
	if err := Validate(sources); err != nil {
		return nil, err
	}
	return sources, nil
}

// ParseProtectedRepositoryPrefixes parses a comma-separated list of protected
// registry namespaces (the PROTECTED_REPOSITORY_PREFIXES environment variable).
// An empty value yields nil, which falls back to DefaultProtectedRepositoryPrefixes.
// Every entry must be a canonical registry/repository reference.
func ParseProtectedRepositoryPrefixes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var prefixes []string
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		prefix, err := ValidateRepository(part)
		if err != nil {
			return nil, fmt.Errorf("invalid protected repository prefix %q: %w", part, err)
		}
		prefixes = append(prefixes, prefix)
	}
	return prefixes, nil
}
