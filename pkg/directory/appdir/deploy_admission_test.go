package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestPgQueuedAdmissionRevalidatesServingRevision(t *testing.T) {
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	const tenant = "revision-test"
	if _, err := s.CreateTenant(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "revision-gw", TTL: time.Minute, QueueTimeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	agent, err := s.Join(ctx, KindAgent, "revision-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ready := func(id string, cfg appspec.Spec) string {
		t.Helper()
		digest, err := cfg.Digest()
		if err != nil {
			t.Fatal(err)
		}
		r := Replica{ID: id, App: cfg.Name, SpecSHA256: digest, Endpoint: "http://localhost:9999/echo", Capacity: 1}
		if err := s.AddReplica(ctx, agent, r, false); err != nil {
			t.Fatal(err)
		}
		if err := s.Transition(ctx, agent, id, StateStarting, StateReady); err != nil {
			t.Fatal(err)
		}
		return digest
	}
	deploy := func(cfg appspec.Spec, digest string) {
		t.Helper()
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Deploy(ctx, tenant, cfg.Name, data, digest, nil); err != nil {
			t.Fatal(err)
		}
	}
	oldDigest := ready("old-revision", spec)
	deploy(spec, oldDigest)
	held, err := g.Acquire(ctx, tenant, spec.Name)
	if err != nil || held.ReplicaID != "old-revision:1" {
		t.Fatalf("first lease %+v %v", held, err)
	}
	if err := g.Connected(ctx, held); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		lease appcontrol.Lease
		err   error
	}
	enqueue := func() <-chan outcome {
		t.Helper()
		result := make(chan outcome, 1)
		go func() {
			lease, err := g.Acquire(ctx, tenant, spec.Name)
			result <- outcome{lease, err}
		}()
		until := time.Now().Add(2 * time.Second)
		for time.Now().Before(until) {
			var waiting int
			if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM app_waiters WHERE app=$1", spec.Name).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting == 1 {
				return result
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("gateway did not record queued demand")
		return nil
	}
	waiting := enqueue()
	next := spec
	next.Session.IdleTimeoutS++
	nextDigest := ready("next-revision", next)
	deploy(next, nextDigest)
	result := <-waiting
	if result.err != nil || result.lease.ReplicaID != "next-revision:1" ||
		result.lease.IdleTimeout != time.Duration(next.Session.IdleTimeoutS)*time.Second {
		t.Fatalf("queued lease did not refresh the replica and session policy: %+v", result)
	}
	if _, used, _ := replicaRow(t, s, "old-revision"); used != 1 {
		t.Fatalf("old revision lost its held session: %d", used)
	}

	waiting = enqueue()
	if err := s.DeleteApp(ctx, tenant, spec.Name); err != nil {
		t.Fatal(err)
	}
	if result := <-waiting; !errors.Is(result.err, appcontrol.ErrUnknownApp) {
		t.Fatalf("queued request did not observe deletion: %+v", result)
	}
	if err := g.Release(ctx, held, "closed", true); err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, result.lease, "closed", false); err != nil {
		t.Fatal(err)
	}
	if rows := usageFor(t, s, held.SessionID); len(rows) != 1 {
		t.Fatalf("original session usage: %+v", rows)
	}
}
