package appdir

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// newTestStore gives each test a private schema in the dev Postgres (make dev). It skips when
// SEMA_TEST_PG is unset, so unit-only runs stay hermetic.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG not set — durable directory tests need the dev Postgres")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("appdir_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	if err := store.Migrate(ctx, "../../../infra/migrations/0004_app_directory.sql", "../../../infra/migrations/0005_app_registry.sql", "../../../infra/migrations/0006_app_allocations.sql", "../../../infra/migrations/0007_agent_tokens.sql", "../../../infra/migrations/0008_app_waiters.sql", "../../../infra/migrations/0054_fair_waiters.sql", "../../../infra/migrations/0009_allocation_endpoint.sql", "../../../infra/migrations/0030_app_replica_ingress.sql", "../../../infra/migrations/0056_session_reroute.sql", "../../../infra/migrations/0059_event_outbox.sql", "../../../infra/migrations/0060_console_reads.sql", "../../../infra/migrations/0061_event_stream.sql", "../../../infra/migrations/0062_app_log_batches.sql", "../../../infra/migrations/0064_session_measures.sql", "../../../infra/migrations/0031_allocation_intent.sql", "../../../infra/migrations/0032_allocation_children.sql", "../../../infra/migrations/0033_worker_stop_receipts.sql", "../../../infra/migrations/0034_org_fleet_limits.sql", "../../../infra/migrations/0043_org_staged_deployment_limits.sql", "../../../infra/migrations/0044_org_gpu_type_limits.sql", "../../../infra/migrations/0046_app_fleet_budgets.sql", "../../../infra/migrations/0047_operator_worker_release.sql", "../../../infra/migrations/0037_webrtc_attachments.sql", "../../../infra/migrations/0048_org_session_end.sql", "../../../infra/migrations/0049_resident_session_detach.sql", "../../../infra/migrations/0050_resident_webrtc_relays.sql", "../../../infra/migrations/0073_create_operation.sql", "../../../infra/migrations/0077_app_incarnations.sql"); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if mode := os.Getenv("SEMA_TEST_ADMISSION_MODE"); mode != "" {
		// Both profiles install identical prerequisites; the selector is test-only.
		const migration = "../../../infra/migrations/"
		if err := store.Migrate(ctx, migration+"0010_app_organizations.sql", migration+"0011_app_deployment_revisions.sql", migration+"0017_app_session_grants.sql", migration+"0108_realtime_grants.sql", migration+"0023_app_session_duration_policy.sql", migration+"0042_org_queue_limits.sql", migration+"0097_function_admission.sql", migration+"0108_realtime_grants.sql", migration+"0109_admit_v2_realtime_grants.sql"); err != nil {
			t.Fatal(err)
		}
		if err := store.SetAdmissionMode(mode); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		store.Close()
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
	})
	return store
}

const testSpec = "spec-a"

// readyReplica joins an agent and brings one replica to ready.
func readyReplica(t *testing.T, s *Store, agentID, replicaID string, capacity int, ttl time.Duration) Member {
	t.Helper()
	ctx := context.Background()
	agent, err := s.Join(ctx, KindAgent, agentID, "127.0.0.1", ttl)
	if err != nil {
		t.Fatalf("join agent: %v", err)
	}
	r := Replica{ID: replicaID, App: "echo", SpecSHA256: testSpec, Endpoint: "http://127.0.0.1:9/echo", Capacity: capacity}
	if err := s.AddReplica(ctx, agent, r, true); err != nil {
		t.Fatalf("add replica: %v", err)
	}
	if err := s.Transition(ctx, agent, replicaID, StateStarting, StateReady); err != nil {
		t.Fatalf("ready: %v", err)
	}
	return agent
}

func replicaRow(t *testing.T, s *Store, id string) (state string, held int, generation int64) {
	t.Helper()
	err := s.pool.QueryRow(context.Background(), `SELECT state, held, generation FROM app_replicas WHERE replica_id=$1`, id).Scan(&state, &held, &generation)
	if err != nil {
		t.Fatalf("replica row: %v", err)
	}
	return
}

func usageFor(t *testing.T, s *Store, session string) []Usage {
	t.Helper()
	rows, err := s.UsageRows(context.Background())
	if err != nil {
		t.Fatalf("usage: %v", err)
	}
	var out []Usage
	for _, u := range rows {
		if u.SessionID == session {
			out = append(out, u)
		}
	}
	return out
}

func TestPgJoinFencesPreviousIncarnationAndLapsedLeases(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	first, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if second.Epoch != first.Epoch+1 {
		t.Fatalf("epoch %d after %d", second.Epoch, first.Epoch)
	}
	if err := s.Renew(ctx, first); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale incarnation renewed: %v", err)
	}
	if _, err := s.Join(ctx, KindAgent, "g1", "x", time.Minute); err == nil {
		t.Fatal("member id reused across kinds")
	}
	short, err := s.Join(ctx, KindGateway, "g2", "x", 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	if err := s.Renew(ctx, short); !errors.Is(err, ErrFenced) {
		t.Fatalf("lapsed lease revived: %v", err)
	}
}

func TestPgConcurrentAdmissionNeverExceedsCapacity(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	readyReplica(t, s, "a1", "r1", 2, time.Minute)
	readyReplica(t, s, "a2", "r2", 1, time.Minute)
	gateways := make([]Member, 2)
	for i := range gateways {
		g, err := s.Join(ctx, KindGateway, fmt.Sprintf("g%d", i), "x", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		gateways[i] = g
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	admitted, refused := 0, 0
	for i := 0; i < 40; i++ {
		wg.Add(1)
		go func(g Member) {
			defer wg.Done()
			_, err := s.Admit(ctx, g, "t1", "echo", testSpec)
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				admitted++
			case errors.Is(err, ErrNoCapacity):
				refused++
			default:
				t.Errorf("admit: %v", err)
			}
		}(gateways[i%2])
	}
	wg.Wait()
	if admitted != 3 || refused != 37 {
		t.Fatalf("admitted=%d refused=%d, want 3/37", admitted, refused)
	}
	for _, id := range []string{"r1", "r2"} {
		_, held, _ := replicaRow(t, s, id)
		if (id == "r1" && held != 2) || (id == "r2" && held != 1) {
			t.Fatalf("%s held=%d", id, held)
		}
	}
	if _, err := s.Admit(ctx, gateways[0], "t1", "echo", "other-spec"); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("admitted onto a replica of another spec: %v", err)
	}
}

func TestPgReleaseIsExactlyOnceAndDrivesRecycle(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	agent := readyReplica(t, s, "a1", "r1", 1, time.Minute)
	g, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Admit(ctx, g, "t1", "echo", testSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Connected(ctx, g, a.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, agent, "r1", StateDraining, StateRecycling); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("recycled a busy replica: %v", err)
	}
	for i := 0; i < 2; i++ {
		if err := s.Release(ctx, g, a.SessionID, "closed", true); err != nil {
			t.Fatalf("release %d: %v", i, err)
		}
	}
	if rows := usageFor(t, s, a.SessionID); len(rows) != 1 || rows[0].Reason != "closed" {
		t.Fatalf("usage rows %+v", rows)
	}
	state, held, gen := replicaRow(t, s, "r1")
	if state != StateDraining || held != 0 || gen != 1 {
		t.Fatalf("after release: %s held=%d gen=%d", state, held, gen)
	}
	if _, err := s.Admit(ctx, g, "t1", "echo", testSpec); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("admitted onto a draining replica: %v", err)
	}
	if err := s.Transition(ctx, agent, "r1", StateDraining, StateRecycling); err != nil {
		t.Fatal(err)
	}
	if err := s.Transition(ctx, agent, "r1", StateRecycling, StateReady); err != nil {
		t.Fatal(err)
	}
	if _, _, gen := replicaRow(t, s, "r1"); gen != 2 {
		t.Fatalf("generation %d after recycle", gen)
	}
	b, err := s.Admit(ctx, g, "t1", "echo", testSpec)
	if err != nil || b.Generation != 2 {
		t.Fatalf("fresh admission %+v %v", b, err)
	}
	// A handshake failure before Connected bills nothing and does not drain an untouched replica.
	if err := s.Release(ctx, g, b.SessionID, "handshake_failed", false); err != nil {
		t.Fatal(err)
	}
	if rows := usageFor(t, s, b.SessionID); len(rows) != 0 {
		t.Fatalf("unstarted session billed: %+v", rows)
	}
	if state, held, _ := replicaRow(t, s, "r1"); state != StateReady || held != 0 {
		t.Fatalf("untouched release: %s held=%d", state, held)
	}
}

func TestPgLapsedGatewayIsSweptOnceAndItsZombieIsFenced(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	readyReplica(t, s, "a1", "r1", 1, time.Minute)
	g, err := s.Join(ctx, KindGateway, "g1", "x", 500*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Admit(ctx, g, "t1", "echo", testSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Connected(ctx, g, a.SessionID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if err := s.Release(ctx, g, a.SessionID, "closed", true); !errors.Is(err, ErrFenced) {
		t.Fatalf("lapsed gateway released: %v", err)
	}
	result, err := s.Sweep(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.GatewayLost != 1 {
		t.Fatalf("sweep %+v", result)
	}
	rows := usageFor(t, s, a.SessionID)
	if len(rows) != 1 || rows[0].Reason != "gateway_lost" || rows[0].EndedAt.Before(rows[0].StartedAt) {
		t.Fatalf("usage %+v", rows)
	}
	if state, held, _ := replicaRow(t, s, "r1"); state != StateDraining || held != 0 {
		t.Fatalf("replica after gateway loss: %s held=%d", state, held)
	}
	again, err := s.Sweep(ctx)
	if err != nil || again != (SweepResult{}) {
		t.Fatalf("second sweep %+v %v", again, err)
	}
}

func TestPgLapsedAgentEndsSessionsAndIsNeverAdmittedAgain(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	agent := readyReplica(t, s, "a1", "r1", 1, 500*time.Millisecond)
	g, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Admit(ctx, g, "t1", "echo", testSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Connected(ctx, g, a.SessionID); err != nil {
		t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond)
	if err := s.Transition(ctx, agent, "r1", StateReady, StateDraining); !errors.Is(err, ErrFenced) {
		t.Fatalf("lapsed agent wrote: %v", err)
	}
	result, err := s.Sweep(ctx)
	if err != nil || result.ReplicaLost != 1 || result.ReplicasLost != 1 || result.GatewayLost != 0 {
		t.Fatalf("sweep %+v %v", result, err)
	}
	ended, err := s.Ended(ctx, g, []string{a.SessionID})
	if err != nil || ended[a.SessionID] != "replica_lost" {
		t.Fatalf("ended %v %v", ended, err)
	}
	if err := s.Release(ctx, g, a.SessionID, "upstream_disconnected", true); err != nil {
		t.Fatalf("release after loss: %v", err)
	}
	if rows := usageFor(t, s, a.SessionID); len(rows) != 1 || rows[0].Reason != "replica_lost" {
		t.Fatalf("usage %+v", rows)
	}
	if state, held, _ := replicaRow(t, s, "r1"); state != StateLost || held != 0 {
		t.Fatalf("replica %s held=%d", state, held)
	}
	if _, err := s.Admit(ctx, g, "t1", "echo", testSpec); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("admitted to a lost replica: %v", err)
	}
}

func TestPgRejoinSettlesWhatThePreviousIncarnationHeld(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	agent := readyReplica(t, s, "a1", "r1", 2, time.Minute)
	g, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	a, err := s.Admit(ctx, g, "t1", "echo", testSpec)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Connected(ctx, g, a.SessionID); err != nil {
		t.Fatal(err)
	}
	// Gateway crash and restart: the new incarnation ends the old session before serving.
	if _, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute); err != nil {
		t.Fatal(err)
	}
	if rows := usageFor(t, s, a.SessionID); len(rows) != 1 || rows[0].Reason != "gateway_lost" {
		t.Fatalf("usage after gateway rejoin %+v", rows)
	}
	// The touched replica drains; the agent recycles it before it admits again.
	if state, held, _ := replicaRow(t, s, "r1"); state != StateDraining || held != 0 {
		t.Fatalf("replica after gateway rejoin: %s held=%d", state, held)
	}
	for _, step := range [][2]string{{StateDraining, StateRecycling}, {StateRecycling, StateReady}} {
		if err := s.Transition(ctx, agent, "r1", step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	g2, err := s.Join(ctx, KindGateway, "g1", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Admit(ctx, g2, "t1", "echo", testSpec)
	if err != nil {
		t.Fatalf("admit after restart: %v", err)
	}
	if err := s.Connected(ctx, g2, b.SessionID); err != nil {
		t.Fatal(err)
	}
	// Agent crash and restart: its old replica is lost and the session ends as replica_lost.
	if _, err := s.Join(ctx, KindAgent, "a1", "127.0.0.1", time.Minute); err != nil {
		t.Fatal(err)
	}
	if rows := usageFor(t, s, b.SessionID); len(rows) != 1 || rows[0].Reason != "replica_lost" {
		t.Fatalf("usage after agent rejoin %+v", rows)
	}
	if state, held, _ := replicaRow(t, s, "r1"); state != StateLost || held != 0 {
		t.Fatalf("replica after agent rejoin: %s held=%d", state, held)
	}
}
