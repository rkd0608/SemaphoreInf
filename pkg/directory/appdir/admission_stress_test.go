package appdir

import (
	"context"
	"math/rand/v2"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// stressPhase is one stretch of the C2 run under one quota setting.
type stressPhase struct {
	Name              string            `json:"name"`
	OrgQuota          int               `json:"org_quota"` // 0: no quota, replica capacity binds
	AppQuota          int               `json:"app_quota"`
	Seconds           float64           `json:"seconds"`
	Snapshots         int               `json:"snapshots"`
	SnapshotErrors    int               `json:"snapshot_errors"`
	MaxLive           int               `json:"max_live_sessions"`
	Violations        int               `json:"violating_snapshots"`
	FirstViolated     *invariants       `json:"first_violation,omitempty"`
	Outcomes          map[string]int    `json:"outcomes"`
	Errors            map[string]string `json:"error_examples,omitempty"`
	Admission         summary           `json:"admission_latency"`
	SetupAttempts     summary           `json:"all_setup_attempts"`
	AdmissionOutcomes map[string]int    `json:"admission_outcomes"`
	AdmittedPerS      float64           `json:"admitted_per_s"`
	// WaitingWhileFree counts snapshots with clients in line while a ready replica had a free
	// slot (and, under a quota, the quota had room): capacity sat idle while sessions waited.
	WaitingWhileFree int      `json:"waiting_while_free_snapshots"`
	Replicas         []string `json:"replicas_at_end"`
	LiveWaiters      int      `json:"live_waiters_at_end"`
}

// TestPgHarnessConcurrencyInvariants is plan 25 C2: many gateways and clients admit and release
// at once against a small fleet; capacity, quotas and grants must never be violated (P1, P2),
// and every slot must be returned at the end.
func TestPgHarnessConcurrencyInvariants(t *testing.T) {
	requireHarness(t)
	ctx := t.Context()
	const replicas, capacity, gateways = 2, 3, 4
	f := newHarnessFixture(t, ctx, replicas, capacity)
	clients := gateways * scaledN(200)
	phaseLength := scaled(20 * time.Second)

	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	gws := make([]*Gateway, gateways)
	for i := range gws {
		gws[i] = f.gateway(t, ctx, f.processStore(t, ctx, 10, nil), "stress-gw-"+strconv.Itoa(i), 10*time.Second)
		go func(g *Gateway) { _ = g.Run(runCtx) }(gws[i])
	}

	var phases []stressPhase
	for _, quota := range []struct{ org, app int }{{4, 5}, {5, 4}, {0, 0}} {
		if err := f.admin.SetOrgSessionLimit(ctx, f.org, "", quota.org); err != nil {
			t.Fatal(err)
		}
		if err := f.admin.SetOrgSessionLimit(ctx, f.org, f.app, quota.app); err != nil {
			t.Fatal(err)
		}
		phase := stressPhase{Name: "capacity binds", OrgQuota: quota.org, AppQuota: quota.app}
		if quota.org > 0 && quota.org < quota.app {
			phase.Name = "org quota binds"
		} else if quota.app > 0 {
			phase.Name = "app quota binds"
		}
		runStressPhase(t, ctx, f, gws, clients, phaseLength, &phase)
		phases = append(phases, phase)
	}

	// Every slot comes back once all clients have released.
	var final invariants
	deadline := time.Now().Add(10 * time.Second)
	for {
		v, err := f.snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		final = v
		if v.LiveSessions == 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	var held int
	if err := f.admin.pool.QueryRow(ctx, `SELECT COALESCE(sum(held),0) FROM app_replicas WHERE app=$1`, f.app).Scan(&held); err != nil {
		t.Fatal(err)
	}
	writeResult(t, "c2-concurrency-invariants", map[string]any{
		"gateways": gateways, "clients": clients, "replicas": replicas, "capacity_per_replica": capacity,
		"phases": phases, "final": final, "final_held": held,
	})
	for _, p := range phases {
		if p.SnapshotErrors > 0 {
			t.Errorf("%s: observer missed %d snapshots", p.Name, p.SnapshotErrors)
		}
		if p.Violations > 0 {
			t.Errorf("%s: %d snapshots violated an invariant; first: %+v", p.Name, p.Violations, *p.FirstViolated)
		}
		if p.Outcomes["admitted"] == 0 {
			t.Errorf("%s: nothing was admitted; the run did not exercise admission", p.Name)
		}
	}
	if final.LiveSessions != 0 || held != 0 || final.HeldMismatch != 0 {
		t.Errorf("slots leaked after the run: live=%d held=%d mismatch=%d", final.LiveSessions, held, final.HeldMismatch)
	}
}

func runStressPhase(t *testing.T, ctx context.Context, f *harnessFixture, gws []*Gateway, clients int, length time.Duration, phase *stressPhase) {
	runStressPhaseWithTimeout(t, ctx, f, gws, clients, length, 2*time.Second, phase)
}

func runStressPhaseWithTimeout(t *testing.T, ctx context.Context, f *harnessFixture, gws []*Gateway, clients int, length, callTimeout time.Duration, phase *stressPhase) {
	t.Helper()
	phaseCtx, end := context.WithTimeout(ctx, length)
	defer end()
	outcomes := newCounter()
	admissionOutcomes := newCounter()
	var admission latencies
	var setupAttempts latencies
	var admitted atomic.Int64

	var checker sync.WaitGroup
	checker.Add(1)
	go func() {
		defer checker.Done()
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-phaseCtx.Done():
				return
			case <-ticker.C:
			}
			v, err := f.snapshot(ctx)
			if err != nil {
				phase.SnapshotErrors++
				continue
			}
			phase.Snapshots++
			phase.MaxLive = max(phase.MaxLive, v.LiveSessions)
			quotaRoom := (phase.OrgQuota == 0 || v.LiveSessions < phase.OrgQuota) && (phase.AppQuota == 0 || v.LiveSessions < phase.AppQuota)
			if v.LiveWaiters > 0 && v.FreeSlots > 0 && quotaRoom {
				phase.WaitingWhileFree++
			}
			bad := v.OverCapacity > 0 || v.HeldMismatch > 0 || v.GrantsReused > 0 || v.GrantlessLive > 0 || v.OrphanedGrants > 0 ||
				(phase.OrgQuota > 0 && v.LiveSessions > phase.OrgQuota) || (phase.AppQuota > 0 && v.LiveSessions > phase.AppQuota)
			if bad {
				phase.Violations++
				if phase.FirstViolated == nil {
					first := v
					phase.FirstViolated = &first
				}
			}
		}
	}()

	started := time.Now()
	var wg sync.WaitGroup
	for i := range clients {
		wg.Add(1)
		go func(g *Gateway) {
			defer wg.Done()
			for phaseCtx.Err() == nil {
				token, err := f.grant(ctx)
				if err != nil {
					outcomes.add(err)
					continue
				}
				call, cancel := context.WithTimeout(appcontrol.WithMaxWait(ctx, time.Second), callTimeout)
				began := time.Now()
				lease, err := g.AcquireGrant(call, token, f.app)
				cancel()
				setupAttempts.add(time.Since(began))
				admissionOutcomes.add(err)
				outcomes.add(err)
				if err != nil {
					continue
				}
				admission.add(time.Since(began))
				admitted.Add(1)
				time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
				release, cancel := context.WithTimeout(ctx, 5*time.Second)
				if err := g.Release(release, lease, "closed", false); err != nil {
					outcomes.add(err)
				}
				cancel()
			}
		}(gws[i%len(gws)])
	}
	wg.Wait()
	phase.SetupAttempts = setupAttempts.summary()
	phase.AdmissionOutcomes, _ = admissionOutcomes.snapshot()
	checker.Wait()
	elapsed := time.Since(started)
	phase.Seconds = elapsed.Seconds()
	phase.Outcomes, phase.Errors = outcomes.snapshot()
	phase.Admission = admission.summary()
	phase.AdmittedPerS = float64(admitted.Load()) / elapsed.Seconds()
	phase.Replicas, phase.LiveWaiters = f.replicaStates(ctx)
}

// replicaStates describes each replica and counts live waiters, for diagnosis.
func (f *harnessFixture) replicaStates(ctx context.Context) ([]string, int) {
	var out []string
	rows, err := f.admin.pool.Query(ctx, `
SELECT replica_id||' state='||state||' held='||held||' capacity='||capacity||' gen='||generation||
       ' suspect='||(suspect_at IS NOT NULL) FROM app_replicas WHERE app=$1 ORDER BY replica_id`, f.app)
	if err == nil {
		for rows.Next() {
			var line string
			if rows.Scan(&line) == nil {
				out = append(out, line)
			}
		}
		rows.Close()
	}
	var waiters int
	_ = f.admin.pool.QueryRow(ctx, `SELECT count(*) FROM app_waiters WHERE app=$1 AND expires_at>clock_timestamp()`, f.app).Scan(&waiters)
	return out, waiters
}
