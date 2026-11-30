package appdir

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// stormLevel is one F5 measurement at a fixed number of waiting clients.
type stormLevel struct {
	Waiters       int               `json:"waiters"`
	Seconds       float64           `json:"measured_seconds"`
	Renewal       summary           `json:"lease_renewal_latency"`
	RenewFailures int               `json:"lease_renewal_failures"`
	FencedSamples int               `json:"gateway_fenced_samples"`
	DBTxPerS      float64           `json:"db_tx_per_s"`
	PoolAcquireMs float64           `json:"pool_mean_acquire_wait_ms"`
	PoolEmptyAcq  int64             `json:"pool_acquires_that_waited"`
	Outcomes      map[string]int    `json:"outcomes"`
	Errors        map[string]string `json:"error_examples,omitempty"`
	OverAdmitted  bool              `json:"over_admitted"`
	LivenessOK    bool              `json:"p4_liveness_ok"`
	MintSeconds   float64           `json:"grant_mint_seconds"`
}

// TestPgHarnessWaiterStorm is plan 25 F5: the only slot is held while more and more clients
// wait for it on one gateway with a production-sized pool and lease. Lease renewal must never
// be starved (P4) and database load must not grow with the number of waiters (P6). Today's
// numbers are recorded; SEMA_HARNESS_ENFORCE=1 turns the P4/P6 gates into failures.
func TestPgHarnessWaiterStorm(t *testing.T) {
	requireHarness(t)
	ctx := t.Context()
	const ttl = 10 * time.Second // the gateway's production lease (durable.go --ttl)
	f := newHarnessFixture(t, ctx, 1, 1)
	store := f.processStore(t, ctx, 10, nil)
	g := f.gateway(t, ctx, store, "storm-gw", ttl)
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	go func() { _ = g.Run(runCtx) }()

	// The holder takes the only slot for the whole run.
	token, err := f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	holder, err := g.AcquireGrant(ctx, token, f.app)
	if err != nil {
		t.Fatalf("holder admission: %v", err)
	}
	// Connect it, as a real session does, so the abandoned-handshake sweep never frees the slot.
	if err := g.BeginUpstream(ctx, holder, 5*time.Second); err != nil {
		t.Fatalf("holder upstream: %v", err)
	}
	if err := g.Connected(ctx, holder); err != nil {
		t.Fatalf("holder connected: %v", err)
	}
	defer func() { _ = g.Release(context.WithoutCancel(ctx), holder, "closed", false) }()

	levelLength := scaled(20 * time.Second)
	var levels []stormLevel
	for _, waiters := range []int{0, scaledN(500), scaledN(2000), scaledN(5000)} {
		levels = append(levels, runStormLevel(t, ctx, f, g, store, waiters, levelLength, ttl))
		l := levels[len(levels)-1]
		t.Logf("waiters=%d: renewal p50 %.1f ms p99 %.1f ms max %.1f ms, failures %d, fenced samples %d, db %.0f tx/s, pool wait %.1f ms",
			waiters, l.Renewal.P50, l.Renewal.P99, l.Renewal.Max, l.RenewFailures, l.FencedSamples, l.DBTxPerS, l.PoolAcquireMs)
	}
	writeResult(t, "f5-waiter-storm", map[string]any{
		"lease_ttl_s": ttl.Seconds(), "renewal_budget_ms": float64((ttl / 3).Milliseconds()), "pool_max_conns": 10,
		"levels": levels,
	})
	for _, l := range levels {
		if l.OverAdmitted {
			t.Errorf("waiters=%d: more than the one slot was admitted", l.Waiters)
		}
	}
	if os.Getenv("SEMA_HARNESS_ENFORCE") == "1" {
		for _, l := range levels {
			if !l.LivenessOK {
				t.Errorf("P4 violated at %d waiters: renewal p99 %.1f ms, failures %d, fenced samples %d", l.Waiters, l.Renewal.P99, l.RenewFailures, l.FencedSamples)
			}
		}
		base, top := levels[1], levels[len(levels)-1]
		if base.DBTxPerS > 0 && top.DBTxPerS > 2*base.DBTxPerS {
			t.Errorf("P6 violated: db load grew %.1f× from %d to %d waiters", top.DBTxPerS/base.DBTxPerS, base.Waiters, top.Waiters)
		}
	}
}

func runStormLevel(t *testing.T, ctx context.Context, f *harnessFixture, g *Gateway, store *Store, waiters int, length, ttl time.Duration) stormLevel {
	t.Helper()
	level := stormLevel{Waiters: waiters}
	// Mint every grant first, on the admin pool, so minting is not part of the storm.
	minted := time.Now()
	tokens := make([]string, waiters)
	var mintErr error
	var mintMu sync.Mutex
	var mint sync.WaitGroup
	for w := range 32 {
		mint.Add(1)
		go func(w int) {
			defer mint.Done()
			for i := w; i < waiters; i += 32 {
				token, err := f.grant(ctx)
				if err != nil {
					mintMu.Lock()
					mintErr = err
					mintMu.Unlock()
					return
				}
				tokens[i] = token
			}
		}(w)
	}
	mint.Wait()
	if mintErr != nil {
		t.Fatalf("mint grants: %v", mintErr)
	}
	level.MintSeconds = time.Since(minted).Seconds()

	outcomes := newCounter()
	var wg sync.WaitGroup
	for _, token := range tokens {
		wg.Add(1)
		go func(token string) {
			defer wg.Done()
			call, cancel := context.WithTimeout(appcontrol.WithMaxWait(ctx, length), length+5*time.Second)
			defer cancel()
			lease, err := g.AcquireGrant(call, token, f.app)
			outcomes.add(err)
			if err == nil {
				_ = g.Release(context.WithoutCancel(ctx), lease, "closed", false)
			}
		}(token)
	}

	// Measure after the ramp, inside the level.
	time.Sleep(min(2*time.Second, length/4))
	before := store.pool.Stat()
	txBefore, err := f.dbTransactions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var renewal latencies
	window := length - min(2*time.Second, length/4) - time.Second
	measureStart := time.Now()
	ticker := time.NewTicker(250 * time.Millisecond)
	for time.Since(measureStart) < window {
		<-ticker.C
		member, ok := g.current()
		if !ok {
			level.FencedSamples++
			continue
		}
		call, cancel := context.WithTimeout(ctx, ttl/3) // the gateway's own renewal bound
		began := time.Now()
		err := store.Renew(call, member)
		cancel()
		if err != nil {
			level.RenewFailures++
			continue
		}
		renewal.add(time.Since(began))
		if v, err := f.snapshot(ctx); err == nil && v.LiveSessions > 1 {
			level.OverAdmitted = true
		}
	}
	ticker.Stop()
	elapsed := time.Since(measureStart)
	txAfter, err := f.dbTransactions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	after := store.pool.Stat()
	wg.Wait()

	level.Seconds = elapsed.Seconds()
	level.Renewal = renewal.summary()
	level.DBTxPerS = float64(txAfter-txBefore) / elapsed.Seconds()
	if n := after.AcquireCount() - before.AcquireCount(); n > 0 {
		level.PoolAcquireMs = float64((after.AcquireDuration() - before.AcquireDuration()).Microseconds()) / 1000 / float64(n)
	}
	level.PoolEmptyAcq = after.EmptyAcquireCount() - before.EmptyAcquireCount()
	level.Outcomes, level.Errors = outcomes.snapshot()
	level.LivenessOK = level.Renewal.N > 0 && level.RenewFailures == 0 && level.FencedSamples == 0 &&
		level.Renewal.P99 < float64((ttl/3).Milliseconds())
	return level
}
