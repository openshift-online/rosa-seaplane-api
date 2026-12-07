package config

import seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"

const InstallerManagedPolicyARN = seaplanecommon.InstallerManagedPolicyARN

// LoadInstallerRoleConfig reads one strict YAML document. Configuration is a
// startup snapshot; the chart's pod checksum handles subsequent changes.
func LoadInstallerRoleConfig(path string) (*InstallerRoleConfig, error) {
	return seaplanecommon.LoadInstallerRoleConfig(path)
}
