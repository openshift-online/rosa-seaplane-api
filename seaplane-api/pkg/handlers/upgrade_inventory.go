package handlers

import (
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/api"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/clients/seaplanedb"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/middleware"
	"github.com/openshift-online/rosa-seaplane-api/seaplane-api/pkg/upgrades"
)

// NewUpgradeInventoryHandler allows only explicitly configured gateway caller
// ARNs from the platform account to read the regional version aggregate.
func NewUpgradeInventoryHandler(db *seaplanedb.Client, region, account, callerList string, logger *slog.Logger) http.HandlerFunc {
	callers := strings.FieldsFunc(callerList, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' })
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if account == "" || middleware.GetAccountID(ctx) != account || !slices.Contains(callers, middleware.GetCallerARN(ctx)) {
			http.NotFound(w, r)
			return
		}
		clusters, err := db.ListRegionalClusters(ctx)
		if err != nil {
			logger.Error("load regional upgrade inventory", "error", err)
			writeAPIError(w, ErrClusterList, logger)
			return
		}
		if err := api.Write(w, http.StatusOK, upgrades.RegionalInventory(region, clusters)); err != nil {
			logger.Error("write regional upgrade inventory", "error", err)
		}
	}
}
