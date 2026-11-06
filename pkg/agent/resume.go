package agent

import (
	"context"
	"errors"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

type resumeAuthority interface {
	ResumeManaged(context.Context, string, string, uint64, string, string, time.Time) (directory.Epoch, error)
}
type residentRebinder interface {
	Rebind(context.Context, ProcessSpec, directory.Epoch) error
}

// Resume completes a resident handoff or retries its existing RECOVERING intent. The caller
// must already authorize the tenant and replay cursor. No branch starts a process.
func (c *ActivationController) Resume(ctx context.Context, tenant, id string, expected uint64) (directory.Epoch, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	authority, ok := c.Authority.(resumeAuthority)
	if !ok {
		return directory.Epoch{}, errors.New("agent: managed resume authority unavailable")
	}
	runtime, ok := c.Runtime.(residentRebinder)
	if !ok {
		return directory.Epoch{}, errors.New("agent: resident rebind unavailable")
	}
	session, err := c.Authority.ManagedSession(ctx, tenant, id)
	if err != nil {
		return directory.Epoch{}, err
	}
	req := session.Intent.Request
	if req.OwnerAgent != c.AgentID {
		return directory.Epoch{}, directory.ErrNotOwner
	}
	lease, err := c.Authority.Current(ctx, id)
	if err != nil {
		return directory.Epoch{}, err
	}
	if lease.Epoch != expected || lease.OwnerAgent != c.AgentID || lease.OwnerRunner != req.OwnerRunner || lease.ExpiredAt(c.Clk.Now()) {
		return directory.Epoch{}, directory.ErrNotOwner
	}
	spec := ProcessSpec{SessionID: id, RunnerID: req.OwnerRunner, ModelRevision: req.ModelRevision, LeaseEpoch: lease.Epoch}
	switch session.Status {
	case "ACTIVE":
		adopter, ok := c.Runtime.(ActiveAdopter)
		if !ok {
			return directory.Epoch{}, errors.New("agent: resident adoption unavailable")
		}
		if err = adopter.AdoptOnly(ctx, spec, lease); err != nil {
			return directory.Epoch{}, err
		}
		lease, err = authority.ResumeManaged(ctx, tenant, id, expected, c.AgentID, req.OwnerRunner, c.Clk.Now())
		if err != nil {
			return directory.Epoch{}, err
		}
		spec.LeaseEpoch = lease.Epoch
	case "RECOVERING":
		if session.Intent.Receipt.Epoch.Epoch != lease.Epoch {
			return directory.Epoch{}, directory.ErrNotOwner
		}
	default:
		return directory.Epoch{}, directory.ErrNotOwner
	}
	if err = runtime.Rebind(ctx, spec, lease); err != nil {
		return lease, err
	}
	if err = c.Authority.MarkActive(ctx, id, tenant, spec.RunnerID, spec.LeaseEpoch, c.Clk.Now()); err != nil {
		return lease, err
	}
	return lease, nil
}
