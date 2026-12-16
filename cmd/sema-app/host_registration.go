package main

import (
	"context"
	"errors"
	"os"
	"regexp"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/provider/nebiusprov"
)

type reviewedNebiusHost struct {
	Profile          nebiusprov.RetainedHostProfile `json:"profile"`
	Worker           sharedWorkerConfig             `json:"worker"`
	Organization     string                         `json:"organization"`
	HourlyCostMicros int64                          `json:"hourly_cost_micros"`
	Limits           appdir.HostLimits              `json:"limits"`
}
type reviewedHostPoolConfig struct {
	appdir.HostPoolConfig
	RetainedHosts []reviewedNebiusHost `json:"retained_hosts,omitempty"`
}

func (r reviewedNebiusHost) spec(pool appdir.HostPoolConfig) (appdir.HostSpec, error) {
	// Validate exactly the config rendered for the host, without any credential.
	if err := validateNebiusHostConfig(r.Profile, r.Worker); err != nil {
		return appdir.HostSpec{}, err
	}
	id, placement := r.Profile.Identity()
	m := r.Profile.Machine
	if pool.Provider != "nebius" || pool.PhysicalProfile != id || pool.Placement != placement || pool.GPUType != m.GPU.Type || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`).MatchString(r.Organization) || r.HourlyCostMicros < 0 || r.Limits.Machines < 1 || r.Limits.Machines > 10000 || r.Limits.GPUs < 0 || r.Limits.GPUs < int64(m.GPU.Count) || r.Limits.HourlyCostMicros < 0 || (r.Limits.HourlyCostMicros > 0 && r.HourlyCostMicros > r.Limits.HourlyCostMicros) {
		return appdir.HostSpec{}, errors.New("reviewed host does not match pool, owner or limits")
	}
	return appdir.HostSpec{ID: r.Worker.Host, Pool: pool.Pool, Organization: r.Organization, Provider: pool.Provider, Profile: id, Placement: placement, GPUType: m.GPU.Type, GPUs: m.GPU.Count, Resources: r.Worker.Resources, HourlyCostMicros: r.HourlyCostMicros, AgentSHA256: m.AgentSHA256, RuntimeProfileSHA256: m.GPUProfileSHA256, LaunchConfigSHA256: r.Worker.digest()}, nil
}
func (c reviewedHostPoolConfig) validate() error {
	if err := c.HostPoolConfig.Validate(); err != nil {
		return err
	}
	if len(c.RetainedHosts) > 16 {
		return errors.New("at most 16 reviewed hosts per pool")
	}
	ids, refs := map[string]bool{}, map[string]bool{}
	var limits appdir.HostLimits
	for i, r := range c.RetainedHosts {
		if _, err := r.spec(c.HostPoolConfig); err != nil {
			return err
		}
		if ids[r.Worker.Host] || refs[r.Worker.Ref] {
			return errors.New("duplicate reviewed host or provider reference")
		}
		ids[r.Worker.Host] = true
		refs[r.Worker.Ref] = true
		if i > 0 && limits != r.Limits {
			return errors.New("reviewed hosts require the same pool limits")
		}
		limits = r.Limits
	}
	return nil
}

type hostInspector interface {
	InspectHost(context.Context, string, string) (appdir.HostIdentity, error)
}
type reviewedHostPoolProvider struct {
	*appdir.HostPoolProvider
	store     *appdir.Store
	config    reviewedHostPoolConfig
	observers []hostInspector
}

func (p *reviewedHostPoolProvider) BindController(ctx context.Context, c appdir.Member) error {
	if err := p.HostPoolProvider.BindController(ctx, c); err != nil {
		return err
	}
	for i, r := range p.config.RetainedHosts {
		spec, err := r.spec(p.config.HostPoolConfig)
		if err != nil {
			return err
		}
		call, cancel := context.WithTimeout(ctx, 15*time.Second)
		identity, err := p.observers[i].InspectHost(call, r.Worker.Host, r.Worker.Ref)
		cancel()
		if err != nil {
			return err
		}
		if identity.Ref != r.Worker.Ref {
			return appdir.ErrUnauthorized
		}
		if _, err := p.store.RegisterReviewedHost(ctx, c, spec, r.Limits, r.Worker.HostEpoch, identity); err != nil {
			return err
		}
	}
	return nil
}
func newReviewedHostPool(store *appdir.Store, c reviewedHostPoolConfig) (appdir.Provider, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	base, err := appdir.NewHostPoolProvider(store, c.HostPoolConfig)
	if err != nil {
		return nil, err
	}
	if len(c.RetainedHosts) == 0 {
		return base, nil
	}
	p := &reviewedHostPoolProvider{HostPoolProvider: base, store: store, config: c}
	for _, r := range c.RetainedHosts {
		v, err := newNebiusHostObserver(r.Profile, os.Getenv)
		if err != nil {
			return nil, err
		}
		p.observers = append(p.observers, v)
	}
	return p, nil
}
