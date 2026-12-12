package upgradelab

import (
	"log/slog"
	"testing"

	api "github.com/openshift-online/rosa-seaplane-api/api/v1alpha1"
	apiDB "github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/featuregate"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestLabAccountCanUseUpgradeControls(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := api.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	db := fake.NewClientBuilder().WithScheme(scheme).Build()
	if err := seedAccount(ctx, db); err != nil {
		t.Fatal(err)
	}
	gates, err := featuregate.NewResolver(apiDB.NewClientFrom(db, slog.Default())).Resolve(ctx, account)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ClusterUpgradeVersionPin", "DisableAutomaticUpgrades", "PrivateUpgradeChannels"} {
		if !gates.IsGateGranted(name) {
			t.Errorf("the lab account lacks %s", name)
		}
	}
}
