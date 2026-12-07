package seaplanecommon_test

import seaplanecommon "github.com/openshift-online/rosa-seaplane-api/seaplane-common"

type Config = seaplanecommon.InstallerRoleConfig
type AccountAccessConfig = seaplanecommon.AccountAccessConfig
type Association = seaplanecommon.Association
type STSAPI = seaplanecommon.STSAPI
type STSFactory = seaplanecommon.STSFactory

var (
	InstallerManagedPolicyARN = seaplanecommon.InstallerManagedPolicyARN
	TrustTemplateVersion      = seaplanecommon.TrustTemplateVersion
	ErrAssumeRole             = seaplanecommon.ErrAssumeRole
	ErrCorruptRecord          = seaplanecommon.ErrCorruptRecord
	ErrSetupRequired          = seaplanecommon.ErrSetupRequired

	ConfigurationRevision        = seaplanecommon.ConfigurationRevision
	DeriveRole                   = seaplanecommon.DeriveRole
	LoadInstallerRoleConfig      = seaplanecommon.LoadInstallerRoleConfig
	NewAssumer                   = seaplanecommon.NewAssumer
	NewAssumerWithLogger         = seaplanecommon.NewAssumerWithLogger
	NewDynamoDBAssociationReader = seaplanecommon.NewDynamoDBAssociationReader
	AssociationPartitionKey      = seaplanecommon.AssociationPartitionKey
)
