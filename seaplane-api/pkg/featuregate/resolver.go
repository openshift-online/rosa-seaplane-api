package featuregate

import (
	"context"

	registryfeaturegate "github.com/openshift-online/rosa-seaplane-api/featuregate"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/validation"
)

const accountFeatureGateName = "features"

// Resolver computes the effective feature gates for an account. It keeps the
// implicit Default behavior in the storage-facing layer: an account without
// an AccountFeatureGate object still has a usable gate configuration.
type Resolver struct {
	db *seaplanedb.Client
}

func NewResolver(db *seaplanedb.Client) *Resolver {
	return &Resolver{db: db}
}

func (r *Resolver) Resolve(ctx context.Context, accountID string) (validation.FeatureGateContext, error) {
	cfg, err := r.db.GetAccountFeatureGateForAccount(ctx, accountID, accountFeatureGateName)
	if err != nil {
		if seaplanedb.IsNotFound(err) {
			return validation.DefaultFeatureGateContext(), nil
		}
		return validation.FeatureGateContext{}, err
	}

	return validation.NewFeatureGateContext(registryfeaturegate.FeatureSet(cfg.Spec.FeatureSet), cfg.Spec.FeatureGates), nil
}
