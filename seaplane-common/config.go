package seaplanecommon

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	"gopkg.in/yaml.v3"
)

const (
	InstallerManagedPolicyARN = "arn:aws:iam::aws:policy/service-role/ROSAInstallerPolicy"
	InstallerRoleSuffix       = "-HCP-ROSA-Installer-Role"
	TrustTemplateVersion      = "1"
)

var (
	ErrInvalidInput    = errors.New("invalid account-access input")
	ErrConflict        = errors.New("account-access assignment or configuration changed")
	ErrSetupRequired   = errors.New("installer-role setup is required")
	ErrNotFound        = errors.New("account access resource not found")
	ErrCorruptRecord   = errors.New("invalid stored account-access record")
	environmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
	accountPattern     = regexp.MustCompile(`^[0-9]{12}$`)
	regionPattern      = regexp.MustCompile(`^[a-z]{2}(-[a-z0-9]+)+-[0-9]+$`)
	roleNamePattern    = regexp.MustCompile(`^[A-Za-z0-9_+=,.@-]{1,64}$`)
	tablePattern       = regexp.MustCompile(`^table/[A-Za-z0-9_.-]{3,255}$`)
	revisionPattern    = regexp.MustCompile(`^[a-f0-9]{64}$`)
	prefixPattern      = regexp.MustCompile(`^[A-Za-z0-9_+=,.@-]+$`)
)

// InstallerRoleConfig is the single configuration contract consumed by the
// platform API and operator. Keep JSON field names and ordering stable because
// ConfigurationRevision is stored with each account association.
type InstallerRoleConfig struct {
	FormatVersion             int                 `yaml:"formatVersion"`
	EnvironmentID             string              `yaml:"environmentId"`
	JumpRoleARN               string              `yaml:"jumpRoleArn"`
	InstallerManagedPolicyARN string              `yaml:"installerManagedPolicyArn"`
	TrustTemplateVersion      string              `yaml:"trustTemplateVersion"`
	AccountAccess             AccountAccessConfig `yaml:"accountAccess"`
}

type Config = InstallerRoleConfig

type AccountAccessConfig struct {
	TableARN    string `yaml:"tableArn"`
	TableRegion string `yaml:"tableRegion"`
}

func LoadInstallerRoleConfig(path string) (*InstallerRoleConfig, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	var document yaml.Node
	if err := decoder.Decode(&document); err != nil {
		return nil, fmt.Errorf("decode installer-role configuration: %w", err)
	}
	var trailing yaml.Node
	if err := decoder.Decode(&trailing); err != io.EOF {
		return nil, fmt.Errorf("installer-role configuration must contain exactly one YAML document")
	}
	if len(document.Content) != 1 {
		return nil, fmt.Errorf("installer-role configuration must be an object")
	}
	if err := checkConfigYAML(document.Content[0], ""); err != nil {
		return nil, err
	}
	decoder = yaml.NewDecoder(bytes.NewReader(content))
	decoder.KnownFields(true)
	var cfg InstallerRoleConfig
	if err := decoder.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("decode installer-role configuration: %w", err)
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func checkConfigYAML(node *yaml.Node, path string) error {
	if node.Anchor != "" || node.Kind == yaml.AliasNode {
		return fmt.Errorf("YAML anchors and aliases are not supported at %q", path)
	}
	if path == "" || path == "accountAccess" {
		if node.Kind != yaml.MappingNode || node.Tag != "!!map" {
			return fmt.Errorf("%q must be an object", path)
		}
		for i := 0; i < len(node.Content); i += 2 {
			key := node.Content[i]
			if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || key.Value == "<<" {
				return fmt.Errorf("invalid configuration key at %q", path)
			}
			child := key.Value
			if path != "" {
				child = path + "." + key.Value
			}
			if err := checkConfigYAML(node.Content[i+1], child); err != nil {
				return err
			}
		}
		return nil
	}
	expected := "!!str"
	if path == "formatVersion" {
		expected = "!!int"
	}
	if node.Kind != yaml.ScalarNode || node.Tag != expected {
		return fmt.Errorf("invalid YAML type for %q; expected %s", path, expected)
	}
	return nil
}

func (cfg InstallerRoleConfig) Validate() error {
	if cfg.FormatVersion != 1 {
		return fmt.Errorf("unsupported installer-role formatVersion %d; expected 1", cfg.FormatVersion)
	}
	if cfg.TrustTemplateVersion != "1" {
		return fmt.Errorf("unsupported installer-role trustTemplateVersion %q; expected 1", cfg.TrustTemplateVersion)
	}
	if !environmentPattern.MatchString(cfg.EnvironmentID) {
		return fmt.Errorf("environmentId must be 1-128 letters, digits, underscores or hyphens, starting with a letter or digit")
	}
	jump, err := arn.Parse(cfg.JumpRoleARN)
	if err != nil || jump.Partition != "aws" || jump.Service != "iam" || jump.Region != "" ||
		!accountPattern.MatchString(jump.AccountID) || !validRoleResource(jump.Resource) {
		return fmt.Errorf("jumpRoleArn must be a commercial AWS IAM role ARN with a 12-digit account ID")
	}
	if cfg.InstallerManagedPolicyARN != InstallerManagedPolicyARN {
		return fmt.Errorf("installerManagedPolicyArn must be %s", InstallerManagedPolicyARN)
	}
	if !regionPattern.MatchString(cfg.AccountAccess.TableRegion) {
		return fmt.Errorf("accountAccess.tableRegion must be an AWS region")
	}
	table, err := arn.Parse(cfg.AccountAccess.TableARN)
	if err != nil || table.Partition != "aws" || table.Service != "dynamodb" ||
		!accountPattern.MatchString(table.AccountID) || !tablePattern.MatchString(table.Resource) {
		return fmt.Errorf("accountAccess.tableArn must be a commercial AWS DynamoDB table ARN")
	}
	if table.Region != cfg.AccountAccess.TableRegion {
		return fmt.Errorf("accountAccess.tableRegion must match the region in accountAccess.tableArn")
	}
	return nil
}

func validRoleResource(resource string) bool {
	if !strings.HasPrefix(resource, "role/") {
		return false
	}
	pathAndName := strings.TrimPrefix(resource, "role/")
	name := pathAndName
	if i := strings.LastIndexByte(pathAndName, '/'); i >= 0 {
		path := pathAndName[:i+1]
		if len(path)+1 > 512 {
			return false
		}
		for _, c := range path {
			if c < 0x21 || c > 0x7e || c == '*' || c == '?' {
				return false
			}
		}
		name = pathAndName[i+1:]
	}
	return roleNamePattern.MatchString(name)
}
