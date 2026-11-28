package appdir

import (
	"context"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// loadCell is one L1 measurement: a fleet shape, a client concurrency and a quota setting.
type loadCell struct {
	Replicas         int               `json:"replicas"`
	CapacityEach     int               `json:"capacity_each"`
	Clients          int               `json:"clients"`
	Quota            bool              `json:"quota_path"`
	Seconds          float64           `json:"seconds"`
	AdmittedPerS     float64           `json:"admitted_per_s"`
	Admission        summary           `json:"admission_latency"`
	Outcomes         map[string]int    `json:"outcomes"`
	Errors           map[string]string `json:"error_examples,omitempty"`
	PoolAcquireMs    float64           `json:"pool_mean_acquire_wait_ms"`
	PoolEmptyAcq     int64             `json:"pool_acquires_that_waited"`
	DBTxPerS         float64           `json:"db_tx_per_s"`
	WaitingWhileFree int               `json:"waiting_while_free_snapshots"`
	Snapshots        int               `json:"snapshots"`
	MaxWaiters       int               `json:"max_live_waiters"`
	WaitEvents       map[string]int    `json:"wait_event_samples"`
	// The gateway's lease during the cell: a changed epoch means it fenced itself and rejoined.
	EpochStart    int64 `json:"gateway_epoch_start"`
	EpochEnd      int64 `json:"gateway_epoch_end"`
	FencedSamples int   `json:"gateway_fenced_samples"`
}

// harnessRTT is the injected client↔database round trip (default 1.3 ms, in-region RDS).
func harnessRTT() time.Duration {
	if d, err := time.ParseDuration(os.Getenv("SEMA_HARNESS_RTT")); err == nil && d >= 0 {
		return d
	}
	return 1300 * time.Microsecond
}

// TestPgHarnessAdmissionLoad is plan 25 L1: admission through injected network latency, at
// rising concurrency, for two fleet shapes with the same total capacity, with and without the
// quota path. Total capacity equals the highest concurrency, so capacity never truly binds:
// any waiting is contention inside admission itself.
func TestPgHarnessAdmissionLoad(t *testing.T) {
	requireHarness(t)
	ctx := t.Context()
	rtt := harnessRTT()
	cellLength := scaled(10 * time.Second)
	var cells []loadCell
	var measuredRTT summary
	for _, shape := range []struct{ replicas, capacity int }{{2, 32}, {32, 2}} {
		for _, quota := range []bool{false, true} {
			f := newHarnessFixture(t, ctx, shape.replicas, shape.capacity)
			if quota {
				// A limit that never binds still takes the quota-row lock on every admission.
				if err := f.admin.SetOrgSessionLimit(ctx, f.org, "", 100000); err != nil {
					t.Fatal(err)
				}
			}
			proxy := newDelayProxy(t, f.pgTarget(), rtt/2)
			store := f.processStore(t, ctx, 10, proxy)
			if measuredRTT.N == 0 {
				measuredRTT = measureRTT(ctx, t, store)
			}
			runCtx, stop := context.WithCancel(ctx)
			g := f.gateway(t, ctx, store, "load-gw", 10*time.Second)
			go func() { _ = g.Run(runCtx) }()
			for _, clients := range []int{1, 4, 16, 64} {
				cell := runLoadCell(t, ctx, f, g, store, clients, cellLength)
				cell.Replicas, cell.CapacityEach, cell.Quota = shape.replicas, shape.capacity, quota
				t.Logf("replicas=%d×%d quota=%v clients=%d: %.0f admitted/s, p50 %.1f ms, p99 %.1f ms, waiting-while-free %d/%d, gateway epoch %d->%d, fenced samples %d, outcomes %v",
					cell.Replicas, cell.CapacityEach, quota, clients, cell.AdmittedPerS, cell.Admission.P50, cell.Admission.P99,
					cell.WaitingWhileFree, cell.Snapshots, cell.EpochStart, cell.EpochEnd, cell.FencedSamples, cell.Outcomes)
				cells = append(cells, cell)
			}
			stop()
		}
	}
	writeResult(t, "l1-admission-load", map[string]any{
		"injected_rtt_ms": float64(rtt.Microseconds()) / 1000, "measured_select1_rtt": measuredRTT,
		"pool_max_conns": 10, "cells": cells,
	})
}

func measureRTT(ctx context.Context, t *testing.T, s *Store) summary {
	t.Helper()
	var l latencies
	for range 50 {
		began := time.Now()
		if _, err := s.pool.Exec(ctx, "SELECT 1"); err != nil {
			t.Fatal(err)
		}
		l.add(time.Since(began))
	}
	return l.summary()
}

func runLoadCell(t *testing.T, ctx context.Context, f *harnessFixture, g *Gateway, store *Store, clients int, length time.Duration) loadCell {
	t.Helper()
	cellCtx, end := context.WithTimeout(ctx, length)
	defer end()
	outcomes := newCounter()
	var admission latencies
	var admitted atomic.Int64
	var cell loadCell
	cell.Clients = clients

	sampleCtx, stopSampling := context.WithCancel(ctx)
	events := f.waitEvents(sampleCtx, 20*time.Millisecond)
	var checker sync.WaitGroup
	checker.Add(1)
	go func() {
		defer checker.Done()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-cellCtx.Done():
				return
			case <-ticker.C:
			}
			v, err := f.snapshot(ctx)
			if err != nil {
				continue
			}
			cell.Snapshots++
			if _, ok := g.current(); !ok {
				cell.FencedSamples++
			}
			cell.MaxWaiters = max(cell.MaxWaiters, v.LiveWaiters)
			if v.LiveWaiters > 0 && v.FreeSlots > 0 {
				cell.WaitingWhileFree++
			}
		}
	}()

	if m, ok := g.current(); ok {
		cell.EpochStart = m.Epoch
	}
	before := store.pool.Stat()
	txBefore, err := f.dbTransactions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	var wg sync.WaitGroup
	for range clients {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for cellCtx.Err() == nil {
				token, err := f.grant(ctx)
				if err != nil {
					outcomes.add(err)
					continue
				}
				call, cancel := context.WithTimeout(appcontrol.WithMaxWait(ctx, 2*time.Second), 3*time.Second)
				began := time.Now()
				lease, err := g.AcquireGrant(call, token, f.app)
				cancel()
				outcomes.add(err)
				if err != nil {
					continue
				}
				admission.add(time.Since(began))
				admitted.Add(1)
				time.Sleep(10 * time.Millisecond)
				release, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := g.Release(release, lease, "closed", false); err != nil {
					outcomes.add(err)
				}
				cancel()
			}
		}()
	}
	wg.Wait()
	checker.Wait()
	elapsed := time.Since(started)
	txAfter, err := f.dbTransactions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	after := store.pool.Stat()
	if m, ok := g.current(); ok {
		cell.EpochEnd = m.Epoch
	}
	stopSampling()
	cell.WaitEvents = events()
	cell.Seconds = elapsed.Seconds()
	cell.AdmittedPerS = float64(admitted.Load()) / elapsed.Seconds()
	cell.Admission = admission.summary()
	cell.Outcomes, cell.Errors = outcomes.snapshot()
	cell.DBTxPerS = float64(txAfter-txBefore) / elapsed.Seconds()
	if n := after.AcquireCount() - before.AcquireCount(); n > 0 {
		cell.PoolAcquireMs = float64((after.AcquireDuration() - before.AcquireDuration()).Microseconds()) / 1000 / float64(n)
	}
	cell.PoolEmptyAcq = after.EmptyAcquireCount() - before.EmptyAcquireCount()
	// Let every release settle before the next cell starts.
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if v, err := f.snapshot(ctx); err == nil && v.LiveSessions == 0 {
			break
		}
	}
	return cell
}
