package agent

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

// ActivationAuthority is a client seam; only directory implements durable state access.
type ActivationAuthority interface {
	directory.Ledger
	ManagedSession(context.Context, string, string) (directory.ManagedSession, error)
	ManagedSessions(context.Context, string) ([]directory.ManagedSession, error)
	MarkActive(context.Context, string, string, string, uint64, time.Time) error
	Release(context.Context, string, string, string, uint64, bool, time.Time) error
}

// ManagedRuntime must keep its execution registry outside the handler/request lifetime.
// EnsureReady adopts an existing exact generation or starts it once, waits for actual readiness,
// and propagates the supplied lease to the runner. On failure, Stop must still find any half-start.
// Stop succeeds only after execution is confirmed absent, including across controller restarts.
// Missing process handles alone are not evidence of absence. Shared containers need slot-aware Stop.
type ManagedRuntime interface {
	EnsureReady(context.Context, ProcessSpec, directory.Epoch) error
	Stop(context.Context, ProcessSpec) error
}

// ActivationController serializes lifecycle acts for one agent. There must be one controller
// per agent identity; distributed duplicates require runtime-level generation idempotency.
type ActivationController struct {
	Authority ActivationAuthority
	Runtime   ManagedRuntime
	AgentID   string
	Clk       Clock
	mu        sync.Mutex
}

func (c *ActivationController) Reconcile(ctx context.Context) error {
	sessions, err := c.Authority.ManagedSessions(ctx, c.AgentID)
	if err != nil {
		return err
	}
	var failures []error
	for _, session := range sessions {
		req := session.Intent.Request
		if err = c.Sync(ctx, req.TenantID, req.Placement.SessionID); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

// Sync always rereads durable intent and authority. ACTIVE without a runtime is not silently
// restarted at the same epoch: ManagedRuntime must reject missing active execution (see AdoptOnly).
func (c *ActivationController) Sync(ctx context.Context, tenant, id string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	session, err := c.Authority.ManagedSession(ctx, tenant, id)
	if err != nil {
		return err
	}
	req := session.Intent.Request
	receipt := session.Intent.Receipt
	if req.OwnerAgent != c.AgentID {
		return directory.ErrNotOwner
	}
	spec := ProcessSpec{SessionID: id, RunnerID: req.OwnerRunner, ModelRevision: req.ModelRevision, LeaseEpoch: receipt.Epoch.Epoch}
	lease, err := c.Authority.Current(ctx, id)
	if err != nil {
		return err
	}
	if lease.Epoch != spec.LeaseEpoch || lease.OwnerRunner != spec.RunnerID || lease.OwnerAgent != c.AgentID {
		return directory.ErrNotOwner
	}
	if session.Status == "CLOSED" {
		return nil
	}
	if session.Status == "DRAINING" || lease.ExpiredAt(c.Clk.Now()) {
		if err = c.Runtime.Stop(ctx, spec); err != nil {
			return err
		}
		return c.Authority.Release(ctx, id, tenant, spec.RunnerID, spec.LeaseEpoch, true, c.Clk.Now())
	}
	if session.Status != "RESERVED" && session.Status != "ACTIVE" {
		return errors.New("agent: unsupported managed state")
	}
	if session.Status == "ACTIVE" {
		adopter, ok := c.Runtime.(ActiveAdopter)
		if !ok {
			return errors.New("agent: active adoption unsupported")
		}
		if err = adopter.AdoptOnly(ctx, spec, lease); err != nil {
			return err
		}
	} else if err = c.Runtime.EnsureReady(ctx, spec, lease); err != nil {
		return err
	}
	// Heartbeat only after observed ready/live execution; never revive an expired lease.
	if err = c.Authority.Heartbeat(ctx, id, spec.RunnerID, c.Clk.Now()); err != nil {
		return err
	}
	if publisher, ok := c.Runtime.(LeasePublisher); ok {
		renewed, err := c.Authority.Current(ctx, id)
		if err != nil {
			return err
		}
		if renewed.Epoch != spec.LeaseEpoch || renewed.OwnerRunner != spec.RunnerID || renewed.OwnerAgent != c.AgentID || renewed.ExpiredAt(c.Clk.Now()) {
			return directory.ErrNotOwner
		}
		if err = publisher.PublishLease(ctx, spec, renewed); err != nil {
			return err
		}
	}
	if err = c.Authority.MarkActive(ctx, id, tenant, spec.RunnerID, spec.LeaseEpoch, c.Clk.Now()); err != nil {
		return err
	}
	return nil
}

// ActiveAdopter verifies an existing ready unit without restarting lost model state.
type ActiveAdopter interface {
	AdoptOnly(context.Context, ProcessSpec, directory.Epoch) error
}

// LeasePublisher propagates the newly extended authority deadline after heartbeat.
type LeasePublisher interface {
	PublishLease(context.Context, ProcessSpec, directory.Epoch) error
}
