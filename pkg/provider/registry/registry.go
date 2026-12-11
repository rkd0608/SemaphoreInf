// Package registry is the versioned extension point for controller provider adapters.
// Registration is explicit at program construction, never a mutable global plugin loader.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"regexp"
)

const Version = 1

type Factory func() (appdir.Provider, error)

type WorkerVerifier interface {
	VerifyWorker(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerRoute, error)
}

// Configure must validate offline and return a lazy factory. Credentials and provider calls
// belong in that factory, after the entire catalog has passed validation.
type Adapter struct {
	Version   int
	Legacy    Factory
	Configure func(json.RawMessage) (Factory, error)
	// IdentityEnvironment enables the API verifier; IdentityPrefix routes the allocation's
	// recorded launch profile. The worker cannot select a different provider verifier.
	IdentityEnvironment string
	IdentityPrefix      string
	Verifier            func(func(string) string) (WorkerVerifier, error)
	// ConfigureVerifier constructs an API observer for an exact catalog launch profile.
	// The whole catalog is validated by Configure before any of these are invoked.
	ConfigureVerifier func(json.RawMessage, func(string) string) (string, WorkerVerifier, error)
}

type Registry struct{ adapters map[string]Adapter }

func New() *Registry { return &Registry{adapters: map[string]Adapter{}} }

var name = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)

func (r *Registry) Register(provider string, adapter Adapter) error {
	if !name.MatchString(provider) || adapter.Version != Version || (adapter.Configure == nil && adapter.Legacy == nil) {
		return errors.New("invalid provider extension")
	}
	if _, ok := r.adapters[provider]; ok {
		return errors.New("duplicate provider extension")
	}
	if adapter.Verifier != nil && (adapter.IdentityEnvironment == "" || !name.MatchString(adapter.IdentityPrefix)) {
		return errors.New("provider verifier requires an environment selector and profile prefix")
	}
	for _, other := range r.adapters {
		if adapter.Verifier != nil && other.Verifier != nil && other.IdentityPrefix == adapter.IdentityPrefix {
			return errors.New("duplicate provider identity prefix")
		}
	}
	r.adapters[provider] = adapter
	return nil
}
func (r *Registry) Adapters() map[string]Adapter {
	out := make(map[string]Adapter, len(r.adapters))
	for k, v := range r.adapters {
		out[k] = v
	}
	return out
}
