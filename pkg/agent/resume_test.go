package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

type resumeAuthorityFake struct {
	*activationAuthorityFake
	bumps int
	fail  error
}

func (a *resumeAuthorityFake) ResumeManaged(ctx context.Context, _, id string, expected uint64, agent, runner string, now time.Time) (directory.Epoch, error) {
	if a.fail != nil {
		return directory.Epoch{}, a.fail
	}
	e, err := a.TryBump(ctx, id, expected, directory.ReasonClientResume, agent, runner, now)
	if err != nil {
		return e, err
	}
	a.bumps++
	a.session.Status = "RECOVERING"
	a.session.Intent.Receipt.Epoch = e
	return e, nil
}

type rebinderFake struct {
	*managedRuntimeFake
	rebindErr error
	after     func()
}

func (r *rebinderFake) Rebind(context.Context, ProcessSpec, directory.Epoch) error {
	if r.after != nil {
		r.after()
	}
	return r.rebindErr
}

func TestResidentResumeAndPendingRetry(t *testing.T) {
	ctx := context.Background()
	c, base, rt := controllerFixture(t)
	base.session.Status = "ACTIVE"
	a := &resumeAuthorityFake{activationAuthorityFake: base}
	r := &rebinderFake{managedRuntimeFake: rt, rebindErr: errors.New("ACK lost")}
	c.Authority = a
	c.Runtime = r
	epoch, err := c.Resume(ctx, "t", "s", 1)
	if err == nil || epoch.Epoch != 2 || a.session.Status != "RECOVERING" {
		t.Fatal("false success on rebind failure", epoch, err)
	}
	if a.bumps != 1 || rt.start != 0 {
		t.Fatal("resume started execution or repeated ownership")
	}
	r.rebindErr = nil
	epoch, err = c.Resume(ctx, "t", "s", 2)
	if err != nil || epoch.Epoch != 2 || a.bumps != 1 || a.session.Status != "ACTIVE" {
		t.Fatal("pending resume not recovered", epoch, err)
	}
	if _, err = c.Resume(ctx, "t", "s", 1); err == nil {
		t.Fatal("stale expected owner accepted")
	}
}

func TestResidentResumeFailsClosed(t *testing.T) {
	for _, name := range []string{"authority", "runtime", "query", "agent", "expired", "state", "adoption", "transaction", "closing", "receipt"} {
		t.Run(name, func(t *testing.T) {
			c, base, rt := controllerFixture(t)
			base.session.Status = "ACTIVE"
			a := &resumeAuthorityFake{activationAuthorityFake: base}
			r := &rebinderFake{managedRuntimeFake: rt}
			c.Authority = a
			c.Runtime = r
			switch name {
			case "authority":
				c.Authority = base
			case "runtime":
				c.Runtime = rt
			case "query":
				base.queryErr = errors.New("DB down")
			case "agent":
				c.AgentID = "wrong"
			case "expired":
				c.Clk.(*FixedClock).Advance(directory.DefaultLeaseTTL)
			case "state":
				base.session.Status = "DRAINING"
			case "adoption":
				rt.startErr = errors.New("model missing")
			case "transaction":
				a.fail = errors.New("commit unknown")
			case "closing":
				r.after = func() { base.session.Status = "DRAINING" }
			case "receipt":
				base.session.Status = "RECOVERING"
				base.session.Intent.Receipt.Epoch.Epoch = 99
			}
			if _, err := c.Resume(context.Background(), "t", "s", 1); err == nil {
				t.Fatal("invalid handoff succeeded")
			}
			if rt.start != 0 {
				t.Fatal("resume cold started")
			}
		})
	}
}
