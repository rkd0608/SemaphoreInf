package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// 2026-11-18 local team run: under a one-session quota, a refused session retried for 12.5 s
// while two later arrivals were admitted at once. A quota-limited session now waits in line
// on the server and is admitted in arrival order; it is not counted as demand for workers.
func TestPgQuotaWaitsAreAdmittedInArrivalOrder(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	owner, _, err := s.IssueLocalIdentity(ctx, "fair-owner", "fair-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "fair")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	base, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(base, &fields); err != nil {
		t.Fatal(err)
	}
	// Two slots on the one replica, so only the quota holds sessions back.
	fields["sessions_per_replica"], fields["recycle"] = 2, "reuse"
	raw, _ := json.Marshal(fields)
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := spec.Digest()
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	agent, err := dir.Join(ctx, KindAgent, "fair-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: "fair-a", Host: "127.0.0.1", Port: 9870}); err != nil || !ok {
		t.Fatalf("claim the replica: %v", err)
	}
	if err := dir.Transition(ctx, agent, "fair-a", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	one := 1
	if err := s.UpdateOrgAdmissionLimits(ctx, org.ID, app, &one, nil, nil); err != nil {
		t.Fatal(err)
	}
	key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, app, "fair", 60)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "fair-gateway", TTL: time.Minute, SessionGrants: true, ScaleReaction: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	mint := func() string {
		t.Helper()
		grant, err := s.IssueSessionGrant(ctx, key.Token, org.ID, app, 30)
		if err != nil {
			t.Fatal(err)
		}
		return grant.Token
	}
	first, err := g.AcquireGrant(ctx, mint(), app)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, first); err != nil {
		t.Fatal(err)
	}
	type admitted struct {
		name  string
		lease appcontrol.Lease
		err   error
	}
	done := make(chan admitted, 2)
	waiters := func() int {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM app_waiters WHERE app=$1 AND expires_at>now()`, app).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	wait := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); waiters() != n; {
			if time.Now().After(deadline) {
				t.Fatalf("waiters %d, want %d", waiters(), n)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	start := func(name string) {
		token := mint()
		go func() {
			lease, err := g.AcquireGrant(ctx, token, app)
			done <- admitted{name, lease, err}
		}()
	}
	// B waits for the quota, well past the scale reaction window, then C arrives behind it.
	start("b")
	wait(1)
	time.Sleep(500 * time.Millisecond)
	start("c")
	wait(2)
	var demand int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM app_waiters WHERE app=$1 AND expires_at>now() AND reason='capacity'`, app).Scan(&demand); err != nil {
		t.Fatal(err)
	}
	if demand != 0 {
		t.Fatalf("%d quota waiters counted as demand for workers", demand)
	}
	select {
	case got := <-done:
		t.Fatalf("%s finished while the quota was held: %v", got.name, got.err)
	default:
	}
	if err := g.Release(ctx, first, "closed", true); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.name != "b" {
		t.Fatalf("first admitted after the release: %s %v, want b", got.name, got.err)
	}
	if err := g.Connected(ctx, got.lease); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-done:
		t.Fatalf("c admitted while b held the quota: %v", c.err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := g.Release(ctx, got.lease, "closed", true); err != nil {
		t.Fatal(err)
	}
	if c := <-done; c.err != nil || c.name != "c" {
		t.Fatalf("c: %v", c.err)
	}
}

// CM-03, local R4 rehearsal 2026-11-21: on one busy slot with nothing coming, a waiter that
// states its deadline waits in line past the scale reaction and is admitted in arrival order.
// capacityGrantFixture is one single-slot reuse replica of an organization app, with no quota,
// behind a grant-checking gateway whose scale reaction is 200 ms.
type capacityGrantFixture struct {
	s    *Store
	ctx  context.Context
	g    *Gateway
	app  string
	mint func() string
}

func newCapacityGrantFixture(t *testing.T) capacityGrantFixture {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	owner, _, err := s.IssueLocalIdentity(ctx, "cfair-owner", "cfair-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "cfair")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	base, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(base, &fields); err != nil {
		t.Fatal(err)
	}
	// One slot and no quota, so only capacity holds sessions back.
	fields["sessions_per_replica"], fields["recycle"] = 1, "reuse"
	raw, _ := json.Marshal(fields)
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := spec.Digest()
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	agent, err := dir.Join(ctx, KindAgent, "cfair-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: "cfair-a", Host: "127.0.0.1", Port: 9870}); err != nil || !ok {
		t.Fatalf("claim the replica: %v", err)
	}
	if err := dir.Transition(ctx, agent, "cfair-a", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, app, "cfair", 60)
	if err != nil {
		t.Fatal(err)
	}
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "cfair-gateway", TTL: time.Minute, SessionGrants: true, ScaleReaction: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	mint := func() string {
		t.Helper()
		grant, err := s.IssueSessionGrant(ctx, key.Token, org.ID, app, 30)
		if err != nil {
			t.Fatal(err)
		}
		return grant.Token
	}
	return capacityGrantFixture{s: s, ctx: ctx, g: g, app: app, mint: mint}
}

func TestPgCapacityWaitsWithDeadlineAreAdmittedInArrivalOrder(t *testing.T) {
	f := newCapacityGrantFixture(t)
	s, ctx, g, app, mint := f.s, f.ctx, f.g, f.app, f.mint
	first, err := g.AcquireGrant(ctx, mint(), app)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, first); err != nil {
		t.Fatal(err)
	}
	type admitted struct {
		name  string
		lease appcontrol.Lease
		err   error
	}
	done := make(chan admitted, 2)
	waiters := func() int {
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM app_waiters WHERE app=$1 AND expires_at>now()`, app).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	wait := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); waiters() != n; {
			if time.Now().After(deadline) {
				t.Fatalf("waiters %d, want %d", waiters(), n)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	start := func(name string) {
		token := mint()
		go func() {
			lease, err := g.AcquireGrant(appcontrol.WithMaxWait(ctx, 10*time.Second), token, app)
			done <- admitted{name, lease, err}
		}()
	}
	// B waits for the slot, well past the scale reaction window, then C arrives behind it.
	start("b")
	wait(1)
	time.Sleep(500 * time.Millisecond)
	start("c")
	wait(2)
	select {
	case got := <-done:
		t.Fatalf("%s finished while the slot was held: %v", got.name, got.err)
	default:
	}
	if err := g.Release(ctx, first, "closed", true); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil || got.name != "b" {
		t.Fatalf("first admitted after the release: %s %v, want b", got.name, got.err)
	}
	if err := g.Connected(ctx, got.lease); err != nil {
		t.Fatal(err)
	}
	select {
	case c := <-done:
		t.Fatalf("c admitted while b held the slot: %v", c.err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := g.Release(ctx, got.lease, "closed", true); err != nil {
		t.Fatal(err)
	}
	if c := <-done; c.err != nil || c.name != "c" {
		t.Fatalf("c: %v", c.err)
	}
}

// CM-05, local rehearsal 2026-11-21 after the ADR-090 amendment: two flood sessions waited in
// line 60 s and were refused with 401 because their grant's 60 s expiry passed while they
// waited. A grant is judged when it is presented; one presented in time keeps its place until
// the client's deadline. A grant that is already expired is still refused.
func TestPgGrantPresentedInTimeIsAdmittedAfterItsExpiry(t *testing.T) {
	f := newCapacityGrantFixture(t)
	first, err := f.g.AcquireGrant(f.ctx, f.mint(), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.g.Connected(f.ctx, first); err != nil {
		t.Fatal(err)
	}
	waiting := f.mint()
	done := make(chan error, 1)
	go func() {
		_, err := f.g.AcquireGrant(appcontrol.WithMaxWait(f.ctx, 10*time.Second), waiting, f.app)
		done <- err
	}()
	for deadline := time.Now().Add(5 * time.Second); ; {
		var n int
		if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_waiters WHERE app=$1 AND expires_at>now()`, f.app).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the second session never queued")
		}
		time.Sleep(20 * time.Millisecond)
	}
	// The waiting grant expires while it is in line.
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_session_grants SET expires_at=clock_timestamp()+interval '300 milliseconds' WHERE session_id IS NULL`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if err := f.g.Release(f.ctx, first, "closed", true); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("grant presented in time refused after its expiry passed in line: %v", err)
	}
	late := f.mint()
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_session_grants SET expires_at=clock_timestamp()-interval '1 second' WHERE session_id IS NULL`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.g.AcquireGrant(f.ctx, late, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatalf("expired grant: %v, want ErrSessionGrant", err)
	}
}
