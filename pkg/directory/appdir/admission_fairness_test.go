package appdir

import (
	"context"
	"encoding/json"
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
