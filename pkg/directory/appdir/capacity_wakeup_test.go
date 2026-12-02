package appdir

import (
	"context"
	"sort"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestCapacityQueueHeadAndCancellation(t *testing.T) {
	g := &Gateway{}
	first := g.joinCapacityQueue("a")
	second := g.joinCapacityQueue("a")
	third := g.joinCapacityQueue("a")
	select {
	case <-first.turn:
	default:
		t.Fatal("oldest not selected")
	}
	select {
	case <-second.turn:
		t.Fatal("two active heads")
	default:
	}
	g.leaveCapacityQueue(second)
	g.leaveCapacityQueue(first)
	select {
	case <-third.turn:
	default:
		t.Fatal("cancelled entry blocked successor")
	}
	g.leaveCapacityQueue(third)
	if len(g.capacityQueues) != 0 {
		t.Fatal("empty app retained")
	}
}

func TestPgCapacityWakeupRenewsQueuedDemand(t *testing.T) {
	ctx := t.Context()
	f, g := d4Gateway(t)
	token, err := f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := g.AcquireGrant(ctx, token, f.app)
	if err != nil {
		t.Fatal(err)
	}
	token, err = f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancel := context.WithCancel(appcontrol.WithMaxWait(ctx, time.Minute))
	done := make(chan error, 1)
	go func() { _, e := g.AcquireGrant(waitCtx, token, f.app); done <- e }()
	defer func() { cancel(); <-done; _ = g.Release(context.WithoutCancel(ctx), holder, "closed", false) }()
	until := time.Now().Add(14 * time.Second)
	for {
		var seconds float64
		err = f.admin.pool.QueryRow(ctx, `SELECT EXTRACT(EPOCH FROM expires_at-clock_timestamp())::float8 FROM app_waiters WHERE grant_hash=$1`, hashKey(token)).Scan(&seconds)
		if err == nil && time.Until(until) < 3*time.Second && seconds > 22 {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("queued demand was not renewed: remaining=%v error=%v", seconds, err)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func d4Gateway(t *testing.T) (*harnessFixture, *Gateway) {
	t.Helper()
	t.Setenv("SEMA_D4_ENABLE", "1")
	f := newHarnessFixture(t, t.Context(), 1, 1)
	g := f.gateway(t, t.Context(), f.processStore(t, t.Context(), 10, nil), "d4-gw", time.Minute)
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); _ = g.Run(ctx) }()
	t.Cleanup(func() {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("listener did not stop")
		}
	})
	for until := time.Now().Add(5 * time.Second); !g.capacityListening.Load(); time.Sleep(time.Millisecond) {
		if time.Now().After(until) {
			t.Fatal("LISTEN did not become active")
		}
	}
	return f, g
}

func TestPgCapacityNotifyCommitOnlyAndNeverOnAdmission(t *testing.T) {
	t.Setenv("SEMA_D4_ENABLE", "1")
	ctx := t.Context()
	f := newHarnessFixture(t, ctx, 1, 2)
	conn, err := pgx.ConnectConfig(ctx, f.admin.pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	if _, err = conn.Exec(ctx, "LISTEN app_capacity"); err != nil {
		t.Fatal(err)
	}
	// Increasing held consumes capacity and must not notify.
	if _, err = f.admin.pool.Exec(ctx, "UPDATE app_replicas SET held=held+1 WHERE replica_id=$1", f.replicas[0]); err != nil {
		t.Fatal(err)
	}
	if _, err = f.admin.pool.Exec(ctx, "SELECT pg_notify('app_capacity','sentinel')"); err != nil {
		t.Fatal(err)
	}
	call, cancel := context.WithTimeout(ctx, time.Second)
	n, err := conn.WaitForNotification(call)
	cancel()
	if err != nil || n.Payload != "sentinel" {
		t.Fatalf("admission notified: %v %v", n, err)
	}
	tx, err := f.admin.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, "UPDATE app_replicas SET held=held-1 WHERE replica_id=$1", f.replicas[0]); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = f.admin.pool.Exec(ctx, "SELECT pg_notify('app_capacity','sentinel')"); err != nil {
		t.Fatal(err)
	}
	call, cancel = context.WithTimeout(ctx, time.Second)
	n, err = conn.WaitForNotification(call)
	cancel()
	if err != nil || n.Payload != "sentinel" {
		t.Fatalf("rollback notified: %v %v", n, err)
	}
	if _, err = f.admin.pool.Exec(ctx, "UPDATE app_replicas SET held=held-1 WHERE replica_id=$1", f.replicas[0]); err != nil {
		t.Fatal(err)
	}
	call, cancel = context.WithTimeout(ctx, time.Second)
	n, err = conn.WaitForNotification(call)
	cancel()
	if err != nil || n.Payload != f.app {
		t.Fatalf("committed release did not notify: %v %v", n, err)
	}
}

func TestPgCapacityWakeupReleaseLatencyAndListenerReconnect(t *testing.T) {
	ctx := t.Context()
	f, g := d4Gateway(t)
	var latencies []time.Duration
	for sample := range 31 {
		token, err := f.grant(ctx)
		if err != nil {
			t.Fatal(err)
		}
		holder, err := g.AcquireGrant(ctx, token, f.app)
		if err != nil {
			t.Fatal(err)
		}
		token, err = f.grant(ctx)
		if err != nil {
			t.Fatal(err)
		}
		type answer struct {
			lease appcontrol.Lease
			err   error
		}
		done := make(chan answer, 1)
		call, cancel := context.WithTimeout(appcontrol.WithMaxWait(ctx, 5*time.Second), 6*time.Second)
		go func() { lease, e := g.AcquireGrant(call, token, f.app); done <- answer{lease, e} }()
		for until := time.Now().Add(3 * time.Second); ; time.Sleep(time.Millisecond) {
			g.capacityMu.Lock()
			q := g.capacityQueues[f.app]
			waiting := q != nil && len(q.entries) > 0
			g.capacityMu.Unlock()
			if waiting {
				break
			}
			if time.Now().After(until) {
				cancel()
				t.Fatal("waiter never queued")
			}
		}
		if sample == 15 {
			if _, err = f.admin.pool.Exec(ctx, "SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE application_name=$1", "sema-capacity-listener:d4-gw"); err != nil {
				t.Fatal(err)
			}
			// A new listening backend proves reconnect before measuring notification latency.
			time.Sleep(1100 * time.Millisecond)
			for until := time.Now().Add(5 * time.Second); !g.capacityListening.Load(); time.Sleep(time.Millisecond) {
				if time.Now().After(until) {
					t.Fatal("listener failed to reconnect")
				}
			}
		}
		began := time.Now()
		if err = g.Release(ctx, holder, "closed", false); err != nil {
			cancel()
			t.Fatal(err)
		}
		got := <-done
		elapsed := time.Since(began)
		cancel()
		if got.err != nil {
			t.Fatal(got.err)
		}
		if sample > 0 {
			latencies = append(latencies, elapsed)
		}
		if err = g.Release(ctx, got.lease, "closed", false); err != nil {
			t.Fatal(err)
		}
	}
	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	median := latencies[len(latencies)/2]
	t.Logf("C2 release-to-admission n=%d median=%v max=%v", len(latencies), median, latencies[len(latencies)-1])
	writeResult(t, "d4-release-latency", map[string]any{"samples": len(latencies), "median_ms": float64(median.Microseconds()) / 1000, "max_ms": float64(latencies[len(latencies)-1].Microseconds()) / 1000})
	if median >= 10*time.Millisecond {
		t.Fatalf("C2 median %v is not single-digit milliseconds", median)
	}
}
