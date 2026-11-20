package appdir

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestPgQueueLimitsAcrossGatewaysAndApps(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	owner, _, err := s.IssueLocalIdentity(ctx, "queue-owner", "queue-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "queue")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	issuers := map[string]string{}
	for _, app := range []string{"echo", "other"} {
		spec.Name = app
		digest, err := spec.Digest()
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
			t.Fatal(err)
		}
		key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, app, "queue", 60)
		if err != nil {
			t.Fatal(err)
		}
		issuers[app] = key.Token
	}
	setLimit := func(app string, limit int) {
		t.Helper()
		if err := s.UpdateOrgAdmissionLimits(ctx, org.ID, app, nil, nil, &limit); err != nil {
			t.Fatal(err)
		}
	}
	setLimit("", 2)
	setLimit("echo", 1)
	newGateway := func(id string) *Gateway {
		t.Helper()
		g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: id, TTL: time.Minute, SessionGrants: true})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	a, b := newGateway("queue-a"), newGateway("queue-b")
	mint := func(app string) string {
		t.Helper()
		grant, err := s.IssueSessionGrant(ctx, issuers[app], org.ID, app, 30)
		if err != nil {
			t.Fatal(err)
		}
		return grant.Token
	}
	enqueue := func(g *Gateway, app, token string) error {
		rec, err := s.App(ctx, app)
		if err != nil {
			return err
		}
		claim, err := g.grantClaim(ctx, token, app)
		if err != nil {
			return err
		}
		claim.queueUntil = time.Now().Add(time.Minute)
		_, err = s.admit(ctx, g.member, org.ID, app, rec.SpecSHA256, true, claim)
		return err
	}
	first, second := mint("echo"), mint("echo")
	start := make(chan struct{})
	outcomes := make(chan error, 2)
	for i, g := range []*Gateway{a, b} {
		token := []string{first, second}[i]
		go func() {
			<-start
			outcomes <- enqueue(g, "echo", token)
		}()
	}
	close(start)
	left, right := <-outcomes, <-outcomes
	if (!errors.Is(left, ErrNoCapacity) || !errors.Is(right, appcontrol.ErrQueueFull)) &&
		(!errors.Is(right, ErrNoCapacity) || !errors.Is(left, appcontrol.ErrQueueFull)) {
		t.Fatalf("competing gateways: got %v and %v", left, right)
	}
	queued := first
	if err := enqueue(a, "echo", first); errors.Is(err, appcontrol.ErrQueueFull) {
		queued = second
	} else if !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("queue retry: %v", err)
	}
	if err := enqueue(b, "echo", queued); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("same grant should keep its existing waiter: %v", err)
	}
	if _, err := a.AcquireGrant(ctx, mint("echo"), "echo"); !errors.Is(err, appcontrol.ErrQueueFull) {
		t.Fatalf("gateway should return queue-full: %v", err)
	}
	id, err := s.AddWaiter(ctx, a.member, "other", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	other := mint("other")
	if err := enqueue(b, "other", other); !errors.Is(err, appcontrol.ErrQueueFull) {
		t.Fatalf("organization limit should count both waiter paths: %v", err)
	}
	if _, err := b.Acquire(ctx, org.ID, "other"); !errors.Is(err, appcontrol.ErrQueueFull) {
		t.Fatalf("non-grant gateway should return queue-full: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE app_waiters SET expires_at=now() WHERE waiter_id=$1", id); err != nil {
		t.Fatal(err)
	}
	if err := enqueue(b, "other", other); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("expired waiter should free the slot and refused grant should remain usable: %v", err)
	}
	setLimit("", 0)
	if _, err := s.AddWaiter(ctx, a.member, "other", time.Minute); err != nil {
		t.Fatalf("clearing the organization limit should permit another waiter: %v", err)
	}
	if _, err := s.AddWaiter(ctx, a.member, "echo", time.Minute); !errors.Is(err, appcontrol.ErrQueueFull) {
		t.Fatalf("clearing the organization limit should preserve the app limit: %v", err)
	}
}
