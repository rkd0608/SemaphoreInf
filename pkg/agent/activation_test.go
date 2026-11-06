package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

type activationAuthorityFake struct {
	directory.Ledger
	session                        directory.ManagedSession
	queryErr, readyErr, releaseErr error
}

func (a *activationAuthorityFake) ManagedSession(context.Context, string, string) (directory.ManagedSession, error) {
	return a.session, a.queryErr
}

func (a *activationAuthorityFake) ManagedSessions(context.Context, string) ([]directory.ManagedSession, error) {
	return []directory.ManagedSession{a.session}, a.queryErr
}

func (a *activationAuthorityFake) MarkActive(context.Context, string, string, string, uint64, time.Time) error {
	if a.readyErr != nil {
		return a.readyErr
	}
	if a.session.Status == "DRAINING" {
		return errors.New("closing")
	}
	a.session.Status = "ACTIVE"
	return nil
}

func (a *activationAuthorityFake) Release(context.Context, string, string, string, uint64, bool, time.Time) error {
	if a.releaseErr != nil {
		return a.releaseErr
	}
	a.session.Status = "CLOSED"
	return nil
}

type managedRuntimeFake struct {
	start, adopt, stop int
	startErr, stopErr  error
	onStart            func()
}

func (r *managedRuntimeFake) EnsureReady(context.Context, ProcessSpec, directory.Epoch) error {
	r.start++
	if r.onStart != nil {
		r.onStart()
	}
	return r.startErr
}

func (r *managedRuntimeFake) AdoptOnly(context.Context, ProcessSpec, directory.Epoch) error {
	r.adopt++
	return r.startErr
}
func (r *managedRuntimeFake) Stop(context.Context, ProcessSpec) error { r.stop++; return r.stopErr }
func controllerFixture(t *testing.T) (*ActivationController, *activationAuthorityFake, *managedRuntimeFake) {
	t.Helper()
	clk := NewFixedClock(time.Unix(100, 0))
	ledger := directory.NewMemLedger()
	e, err := ledger.TryBump(context.Background(), "s", 0, directory.ReasonSessionCreate, "a", "r", clk.Now())
	if err != nil {
		t.Fatal(err)
	}
	a := &activationAuthorityFake{Ledger: ledger, session: directory.ManagedSession{Status: "RESERVED", Intent: directory.ActivationIntent{Request: directory.ActivationRequest{TenantID: "t", OwnerAgent: "a", OwnerRunner: "r"}, Receipt: directory.ActivationReceipt{Epoch: e}}}}
	a.session.Intent.Request.Placement.SessionID = "s"
	r := &managedRuntimeFake{}
	return &ActivationController{Authority: a, Runtime: r, AgentID: "a", Clk: clk}, a, r
}

func TestManagedControllerLifecycle(t *testing.T) {
	ctx := context.Background()
	c, a, r := controllerFixture(t)
	if err := c.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	if r.start != 1 || r.adopt != 1 {
		t.Fatal("duplicate active start")
	}
	a.session.Status = "DRAINING"
	r.stopErr = errors.New("stop unknown")
	if err := c.Reconcile(ctx); err == nil || a.session.Status != "DRAINING" {
		t.Fatal("unconfirmed stop released capacity")
	}
	r.stopErr = nil
	if err := c.Reconcile(ctx); err != nil || a.session.Status != "CLOSED" {
		t.Fatal(err)
	}
	if err := c.Sync(ctx, "t", "s"); err != nil {
		t.Fatal(err)
	}
}

func TestManagedControllerFailClosed(t *testing.T) {
	ctx := context.Background()
	for _, name := range []string{"query", "owner", "epoch", "expired", "start", "adopt", "unsupported", "heartbeat", "closing_during_start", "ready", "release"} {
		t.Run(name, func(t *testing.T) {
			c, a, r := controllerFixture(t)
			wantError := true
			switch name {
			case "query":
				a.queryErr = errors.New("db unavailable")
			case "owner":
				c.AgentID = "wrong"
			case "epoch":
				a.session.Intent.Receipt.Epoch.Epoch = 2
			case "expired":
				c.Clk.(*FixedClock).Advance(directory.DefaultLeaseTTL)
				wantError = false
			case "start":
				r.startErr = errors.New("spawn or readiness failed")
			case "adopt":
				a.session.Status = "ACTIVE"
				r.startErr = errors.New("model state missing")
			case "unsupported":
				a.session.Status = "PAUSED"
			case "heartbeat":
				r.onStart = func() { c.Clk.(*FixedClock).Advance(directory.DefaultLeaseTTL) }
			case "closing_during_start":
				r.onStart = func() { a.session.Status = "DRAINING" }
			case "ready":
				a.readyErr = errors.New("ack unavailable")
			case "release":
				a.session.Status = "DRAINING"
				a.releaseErr = errors.New("db unavailable")
			}
			err := c.Reconcile(ctx)
			if (err != nil) != wantError {
				t.Fatalf("unexpected error %v", err)
			}
			if name == "expired" && (r.start != 0 || r.stop != 1) {
				t.Fatal("expired work restarted")
			}
			if name == "adopt" && r.start != 0 {
				t.Fatal("lost model silently restarted")
			}
		})
	}
}

func TestLocalActivationRuntimeRetainsLifetime(t *testing.T) {
	lifetime, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := &ExecRuntime{Command: func(ProcessSpec) (string, []string) { return "/bin/sleep", []string{"30"} }}
	probe := func(_ context.Context, p RunnerProc, _ directory.Epoch) error {
		select {
		case <-p.(*execProc).done:
			return errors.New("exited")
		default:
			return nil
		}
	}
	runtime := &LocalActivationRuntime{Runtime: rt, Lookup: rt, Lifetime: lifetime, Probe: probe, Absent: func(_ context.Context, s ProcessSpec) (bool, error) { return s.SessionID == "s", nil }}
	s := ProcessSpec{SessionID: "s", RunnerID: "r", LeaseEpoch: 1}
	lease := directory.Epoch{SessionID: "s", OwnerRunner: "r", Epoch: 1}
	unknown := s
	unknown.SessionID = "unverified"
	if err := runtime.EnsureReady(context.Background(), unknown, lease); err == nil {
		t.Fatal("ambiguous absence allowed spawn")
	}
	verifier := runtime.Absent
	runtime.Absent = nil
	if err := runtime.EnsureReady(context.Background(), s, lease); err == nil {
		t.Fatal("missing absence oracle allowed spawn")
	}
	runtime.Absent = func(context.Context, ProcessSpec) (bool, error) { return false, errors.New("registry unavailable") }
	if err := runtime.EnsureReady(context.Background(), s, lease); err == nil {
		t.Fatal("unavailable registry allowed spawn")
	}
	runtime.Absent = verifier
	req, cancelRequest := context.WithCancel(context.Background())
	if err := runtime.EnsureReady(req, s, lease); err != nil {
		t.Fatal(err)
	}
	cancelRequest()
	if err := runtime.AdoptOnly(context.Background(), s, lease); err != nil {
		t.Fatal("request cancellation killed child", err)
	}
	if err := runtime.EnsureReady(context.Background(), s, lease); err != nil {
		t.Fatal(err)
	}
	other := s
	other.RunnerID = "wrong"
	if err := runtime.Stop(context.Background(), other); err == nil {
		t.Fatal("foreign stop")
	}
	if err := runtime.AdoptOnly(context.Background(), other, lease); err == nil {
		t.Fatal("foreign adopt")
	}
	if err := runtime.Stop(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	if err := runtime.EnsureReady(context.Background(), s, lease); err == nil {
		t.Fatal("dead process treated ready")
	}
	missing := s
	missing.SessionID = "unknown"
	if err := runtime.Stop(context.Background(), missing); err == nil {
		t.Fatal("missing handle proved stop")
	}
	if err := runtime.AdoptOnly(context.Background(), missing, lease); err == nil {
		t.Fatal("missing active silently started")
	}
	runtime.Probe = nil
	if err := runtime.AdoptOnly(context.Background(), s, lease); err == nil {
		t.Fatal("no readiness probe")
	}
	failed := &ExecRuntime{Command: func(ProcessSpec) (string, []string) { return "/definitely/not/a/program", nil }}
	broken := &LocalActivationRuntime{Runtime: failed, Lookup: failed, Lifetime: lifetime, Probe: probe, Absent: func(_ context.Context, s ProcessSpec) (bool, error) { return s.SessionID == "s", nil }}
	if err := broken.EnsureReady(context.Background(), s, lease); err == nil {
		t.Fatal("spawn failure hidden")
	}
}
