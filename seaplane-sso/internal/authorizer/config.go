package authorizer

import (
	"fmt"
	"net/http"
	"os"
	"strconv"
	"time"
)

const (
	audience         = "cloud-services"
	productionIssuer = "https://sso.redhat.com/auth/realms/redhat-external"
	stageIssuer      = "https://sso.stage.redhat.com/auth/realms/redhat-external"
	defaultParameter = "/infra/allowed_org_ids"
)

func env(name, fallback string) string {
	if v, ok := os.LookupEnv(name); ok {
		return v
	}
	return fallback
}

func seconds(name string, fallback, min, max int) (time.Duration, error) {
	value, err := strconv.Atoi(env(name, strconv.Itoa(fallback)))
	if err != nil || value < min || value > max {
		return 0, fmt.Errorf("%s must be between %d and %d seconds", name, min, max)
	}
	return time.Duration(value) * time.Second, nil
}

// New reads the same environment variables as the Python authorizer. A realm
// selects both the issuer and its public key endpoint, never a URL from a JWT.
func New(store ParameterStore) (*Authorizer, error) {
	a := &Authorizer{
		now:       time.Now,
		store:     store,
		parameter: env("ALLOWLIST_PARAMETER_NAME", defaultParameter),
		client: &http.Client{
			Timeout:       5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
	switch env("RH_SSO_ENVIRONMENT", "production") {
	case "production":
		a.issuer = productionIssuer
	case "stage":
		a.issuer = stageIssuer
	default:
		return nil, fmt.Errorf("invalid RH_SSO_ENVIRONMENT")
	}
	if env("RH_SSO_AUDIENCE", audience) != audience || a.parameter == "" {
		return nil, fmt.Errorf("invalid SSO audience or allowlist parameter")
	}
	var err error
	if a.keyTTL, err = seconds("JWKS_CACHE_TTL_SECONDS", 3600, 60, 86400); err != nil {
		return nil, err
	}
	if a.refreshInterval, err = seconds("UNKNOWN_KID_REFRESH_INTERVAL_SECONDS", 30, 1, 300); err != nil {
		return nil, err
	}
	if a.allowlistTTL, err = seconds("ALLOWLIST_CACHE_TTL_SECONDS", 60, 1, 3600); err != nil {
		return nil, err
	}
	return a, nil
}
