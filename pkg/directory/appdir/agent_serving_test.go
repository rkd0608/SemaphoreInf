package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os/exec"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// stallingDirectory stands in for a stuck reconcile: Replicas fails while stalled.
type stallingDirectory struct {
	*Store
	stalled *atomic.Bool
}

func (d stallingDirectory) Replicas(ctx context.Context, m Member) ([]Replica, error) {
	if d.stalled.Load() {
		return nil, errors.New("test: reconcile stalled")
	}
	return d.Store.Replicas(ctx, m)
}

// ADR-117 end to end: the real agent loop keeps the ingress serving set in step with start,
// recycle, a stalled reconcile, shutdown and a restart under a new epoch.
func TestPgAgentKeepsTheServingSetInStep(t *testing.T) {
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	const tenant, worker = "serving-tenant", "serving-worker"
	if _, err := s.CreateTenant(ctx, tenant); err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, tenant, spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()

	const tick = 50 * time.Millisecond
	stalled := &atomic.Bool{}
	start := func(set *ServingSet) (stop func()) {
		runCtx, stopRun := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() {
			done <- RunAgent(runCtx, AgentConfig{
				Directory: stallingDirectory{Store: s, stalled: stalled}, ID: worker, Address: "127.0.0.1",
				TTL: time.Minute, Tick: tick, Slots: []Slot{{}}, SlotPort: func(int) int { return port },
				Reap:    func(context.Context) (int, error) { return 0, nil },
				Serving: set,
				NewReplica: func(_ context.Context, _ int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
					spec.Command[0], spec.Port, spec.Env = python, port, []string{"PORT=" + strconv.Itoa(port)}
					return agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: port, DevCommand: true})
				},
			})
		}()
		return func() {
			stopRun()
			if err := <-done; err != nil {
				t.Errorf("agent shutdown: %v", err)
			}
		}
	}
	// replicaRow reads this agent's current-epoch replica.
	replicaRow := func() (id, state string, generation int64, ok bool) {
		err := s.pool.QueryRow(ctx, `
SELECT r.replica_id, r.state, r.generation FROM app_replicas r JOIN app_members m
  ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch
WHERE r.agent_id=$1 AND r.state NOT IN ('lost','removed') ORDER BY r.updated_at DESC LIMIT 1`, worker).Scan(&id, &state, &generation)
		return id, state, generation, err == nil
	}
	eventually := func(what string, check func() bool) {
		t.Helper()
		deadline := time.Now().Add(15 * time.Second)
		for !check() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	set, err := NewServingSet(3 * tick)
	if err != nil {
		t.Fatal(err)
	}
	// Rule 1: nothing serves before the agent has acknowledged anything.
	if err := set.Serving(ctx, "anything", 1); err == nil {
		t.Fatal("empty set served")
	}
	stop := start(set)

	var id string
	eventually("generation 1 ready", func() bool {
		var state string
		var generation int64
		var ok bool
		id, state, generation, ok = replicaRow()
		return ok && state == StateReady && generation == 1
	})
	eventually("generation 1 serving", func() bool { return set.Serving(ctx, id, 1) == nil })
	if err := set.Serving(ctx, id, 2); err == nil {
		t.Fatal("a future generation served")
	}

	// A completed session on a restart-after-session app recycles the replica.
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "serving-gateway", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	lease, err := g.Acquire(ctx, tenant, spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.BeginUpstream(ctx, lease, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := g.Release(ctx, lease, "closed", true); err != nil {
		t.Fatal(err)
	}
	// Rule 2: once the directory shows the recycle, the old generation never serves again.
	sawRecycle := false
	for deadline := time.Now().Add(15 * time.Second); ; {
		_, state, generation, ok := replicaRow()
		if ok && (state == StateRecycling || generation >= 2) {
			sawRecycle = true
			if set.Serving(ctx, id, 1) == nil {
				t.Fatalf("generation 1 served while the directory showed %s@%d", state, generation)
			}
		}
		if ok && state == StateReady && generation == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("recycle did not complete: %s@%d", state, generation)
		}
		time.Sleep(2 * time.Millisecond)
	}
	if !sawRecycle {
		t.Fatal("the recycle was never observed")
	}
	readyAt := time.Now()
	eventually("generation 2 serving", func() bool { return set.Serving(ctx, id, 2) == nil })
	t.Logf("generation 2 served %v after the directory showed it ready", time.Since(readyAt))
	if err := set.Serving(ctx, id, 1); err == nil {
		t.Fatal("generation 1 still served after the recycle")
	}

	// Rule 6: a stuck reconcile makes the set stale; it recovers when the reconcile does.
	stalled.Store(true)
	eventually("stale refusal", func() bool { return errors.Is(set.Serving(ctx, id, 2), ErrServingSetStale) })
	stalled.Store(false)
	eventually("recovery after the stall", func() bool { return set.Serving(ctx, id, 2) == nil })

	// Rule 2 where it is essential: a new version retires the old replica, which is still ready in
	// the directory while the agent closes its container. Once the agent starts that, the old
	// replica never serves again. (For a recycle, the reconcile that saw the drain has already
	// dropped it, so withdrawal there is defense in depth.)
	next := spec
	next.Env = append(append([]string(nil), spec.Env...), "SERVING_TEST_VERSION=2")
	nextRaw, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	nextDigest, err := next.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Deploy(ctx, tenant, spec.Name, nextRaw, nextDigest, nil); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(15 * time.Second); ; {
		var state string
		err := s.pool.QueryRow(ctx, `SELECT state FROM app_replicas WHERE replica_id=$1`, id).Scan(&state)
		retired := err != nil || state != StateReady
		if retired && set.Serving(ctx, id, 2) == nil {
			t.Fatalf("the retiring replica served while the directory showed %q (%v)", state, err)
		}
		if retired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the old version was never retired")
		}
		time.Sleep(time.Millisecond)
	}
	var successor string
	eventually("the new version serving", func() bool {
		var state string
		var generation int64
		var ok bool
		successor, state, generation, ok = replicaRow()
		return ok && successor != id && state == StateReady && set.Serving(ctx, successor, generation) == nil
	})

	// Rule 4: shutdown clears the set.
	stop()
	if err := set.Serving(ctx, successor, 1); err == nil {
		t.Fatal("set served after the agent stopped")
	}

	// Crash and restart: a new incarnation (new epoch) starts empty and serves only its own
	// new replica; the old one is settled by Join and never serves again.
	restarted, err := NewServingSet(3 * tick)
	if err != nil {
		t.Fatal(err)
	}
	stop = start(restarted)
	defer stop()
	var newID string
	eventually("new incarnation ready", func() bool {
		var state string
		var ok bool
		newID, state, _, ok = replicaRow()
		return ok && newID != id && newID != successor && state == StateReady
	})
	eventually("new replica serving", func() bool { return restarted.Serving(ctx, newID, 1) == nil })
	for _, old := range []string{id, successor} {
		for _, gen := range []int64{1, 2} {
			if err := restarted.Serving(ctx, old, gen); err == nil {
				t.Fatalf("the previous incarnation's replica %s served at %d", old, gen)
			}
		}
	}
}
