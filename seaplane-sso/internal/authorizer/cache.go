package authorizer

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/ssm"
)

// ParameterStore is the subset of the AWS SSM client used for the organization allowlist.
type ParameterStore interface {
	GetParameter(context.Context, *ssm.GetParameterInput, ...func(*ssm.Options)) (*ssm.GetParameterOutput, error)
}

// Authorizer caches only trusted public keys and organization IDs. Tokens
// and authorization decisions never persist across calls.
type Authorizer struct {
	client          *http.Client
	issuer          string
	store           ParameterStore
	parameter       string
	now             func() time.Time
	keyTTL          time.Duration
	refreshInterval time.Duration
	allowlistTTL    time.Duration

	mu                      sync.Mutex
	keys                    map[string]*rsa.PublicKey
	keysExpire, nextRefresh time.Time
	orgs                    map[string]bool
	orgsExpire              time.Time
}

func (a *Authorizer) publicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if now.Before(a.keysExpire) {
		if key := a.keys[kid]; key != nil {
			return key, nil
		}
		// Permit early rotation without fetching once per unknown kid.
		if now.Before(a.nextRefresh) {
			return nil, errInvalidToken
		}
		a.nextRefresh = now.Add(a.refreshInterval)
	} else {
		a.nextRefresh = time.Time{}
	}
	keys, err := a.fetchKeys(ctx)
	if err != nil {
		return nil, err
	}
	a.keys, a.keysExpire = keys, a.now().Add(a.keyTTL)
	if keys[kid] == nil {
		return nil, errInvalidToken
	}
	return keys[kid], nil
}

func (a *Authorizer) allowed(ctx context.Context, org string) (bool, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.now().Before(a.orgsExpire) {
		return a.orgs[org], nil
	}
	result, err := a.store.GetParameter(ctx, &ssm.GetParameterInput{
		Name: aws.String(a.parameter), WithDecryption: aws.Bool(false),
	})
	if err != nil || result == nil || result.Parameter == nil {
		return false, errAllowlist
	}
	var ids []string
	if json.Unmarshal([]byte(aws.ToString(result.Parameter.Value)), &ids) != nil || len(ids) == 0 {
		return false, errAllowlist
	}
	orgs := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !orgID.MatchString(id) {
			return false, errAllowlist
		}
		orgs[id] = true
	}
	a.orgs, a.orgsExpire = orgs, a.now().Add(a.allowlistTTL)
	return orgs[org], nil
}
