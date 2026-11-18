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

// rerouteFixture deploys the echo example with two ready single-slot replicas, r1 and r2, on
// two agents, behind one durable gateway (ADR-093).
type rerouteFixture struct {
	t              *testing.T
	ctx            context.Context
	s              *Store
	g              *Gateway
	tenant, app    string
	digest         string
	agent1, agent2 Member
}

func newRerouteFixture(t *testing.T) *rerouteFixture {
	t.Helper()
	s := newTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	t.Cleanup(cancel)
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := &rerouteFixture{t: t, ctx: ctx, s: s, tenant: "reroute-test", app: spec.Name}
	if _, err := s.CreateTenant(ctx, f.tenant); err != nil {
		t.Fatal(err)
	}
	if f.digest, err = spec.Digest(); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(spec)
	f.agent1 = f.replica("agent-1", "r1")
	f.agent2 = f.replica("agent-2", "r2")
	if _, err := s.Deploy(ctx, f.tenant, spec.Name, data, f.digest, nil); err != nil {
		t.Fatal(err)
	}
	if f.g, err = NewGateway(ctx, GatewayConfig{Store: s, ID: "reroute-gw", TTL: time.Minute, ScaleReaction: 200 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *rerouteFixture) replica(agentID, replicaID string) Member {
	f.t.Helper()
	agent, err := f.s.Join(f.ctx, KindAgent, agentID, "local", time.Minute)
	if err != nil {
		f.t.Fatal(err)
	}
	r := Replica{ID: replicaID, App: f.app, SpecSHA256: f.digest, Endpoint: "http://127.0.0.1:9/" + replicaID, Capacity: 1}
	if err := f.s.AddReplica(f.ctx, agent, r, true); err != nil {
		f.t.Fatal(err)
	}
	if err := f.s.Transition(f.ctx, agent, replicaID, StateStarting, StateReady); err != nil {
		f.t.Fatal(err)
	}
	return agent
}

// admitDialed admits a session and records the upstream dial, as the proxy does.
func (f *rerouteFixture) admitDialed() appcontrol.Lease {
	f.t.Helper()
	lease, err := f.g.Acquire(f.ctx, f.tenant, f.app)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := f.g.BeginUpstream(f.ctx, lease, time.Second); err != nil {
		f.t.Fatal(err)
	}
	return lease
}

type sessionRow struct {
	replica, reroutedFrom, state string
	touched                      bool
}

func (f *rerouteFixture) session(id string) sessionRow {
	f.t.Helper()
	var r sessionRow
	err := f.s.pool.QueryRow(f.ctx, `SELECT replica_id, COALESCE(rerouted_from,''), state, upstream_touched FROM app_sessions WHERE session_id=$1`, id).
		Scan(&r.replica, &r.reroutedFrom, &r.state, &r.touched)
	if err != nil {
		f.t.Fatal(err)
	}
	return r
}

func leaseReplica(t *testing.T, lease appcontrol.Lease) string {
	t.Helper()
	replica, _, ok := splitLeaseReplica(lease)
	if !ok {
		t.Fatalf("lease names no replica: %q", lease.ReplicaID)
	}
	return replica
}

func TestPgRerouteMovesANeverConnectedSessionOnce(t *testing.T) {
	f := newRerouteFixture(t)
	lease := f.admitDialed()
	first := leaseReplica(t, lease)
	other := map[string]string{"r1": "r2", "r2": "r1"}[first]
	marked, err := f.g.ReplicaUnreachable(f.ctx, lease, appcontrol.SuspectUnreachable)
	if err != nil || !marked {
		t.Fatalf("suspect mark: %v %v", marked, err)
	}
	moved, err := f.g.Reroute(f.ctx, lease)
	if err != nil {
		t.Fatal(err)
	}
	if moved.SessionID != lease.SessionID || leaseReplica(t, moved) != other || moved.IdleTimeout != lease.IdleTimeout || moved.MaxDuration != lease.MaxDuration {
		t.Fatalf("moved lease %+v from %+v", moved, lease)
	}
	row := f.session(lease.SessionID)
	if row.replica != other || row.reroutedFrom != first || row.state != "admitted" || row.touched {
		t.Fatalf("session after move: %+v", row)
	}
	// The failed replica gave back its slot and restarts, as any incomplete setup does.
	if state, held, _ := replicaRow(t, f.s, first); state != StateDraining || held != 0 {
		t.Fatalf("failed replica %s held=%d", state, held)
	}
	if _, held, _ := replicaRow(t, f.s, other); held != 1 {
		t.Fatalf("new replica held=%d", held)
	}
	// A session moves at most once, even from its new replica.
	if _, err := f.g.Reroute(f.ctx, moved); !errors.Is(err, ErrNotReroutable) {
		t.Fatalf("second move: %v", err)
	}
	// A stale lease naming the old replica cannot move it either.
	if _, err := f.g.Reroute(f.ctx, lease); !errors.Is(err, ErrNotReroutable) {
		t.Fatalf("stale move: %v", err)
	}
	if err := f.g.BeginUpstream(f.ctx, moved, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Connected(f.ctx, moved); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Release(f.ctx, moved, "closed", true); err != nil {
		t.Fatal(err)
	}
	if _, held, _ := replicaRow(t, f.s, other); held != 0 {
		t.Fatalf("new replica held=%d after release", held)
	}
	if u := usageFor(t, f.s, lease.SessionID); len(u) != 1 || u[0].ReplicaID != other {
		t.Fatalf("usage %+v", u)
	}
}

func TestPgRerouteWithoutAFreeReplicaChangesNothing(t *testing.T) {
	f := newRerouteFixture(t)
	busy := f.admitDialed()
	lease := f.admitDialed()
	replica := leaseReplica(t, lease)
	short, cancel := context.WithTimeout(f.ctx, 300*time.Millisecond)
	defer cancel()
	if _, err := f.g.Reroute(short, lease); !errors.Is(err, appcontrol.ErrCapacity) {
		t.Fatalf("reroute with no free replica: %v", err)
	}
	if row := f.session(lease.SessionID); row.replica != replica || row.reroutedFrom != "" || !row.touched {
		t.Fatalf("session changed: %+v", row)
	}
	if state, held, _ := replicaRow(t, f.s, replica); state != StateReady || held != 1 {
		t.Fatalf("replica %s held=%d", state, held)
	}
	// The release after the final failure settles it exactly as before.
	if err := f.g.Release(f.ctx, lease, "handshake_failed", true); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Release(f.ctx, busy, "handshake_failed", true); err != nil {
		t.Fatal(err)
	}
	if n := openSessions(t, f.s); n != 0 {
		t.Fatalf("%d sessions still open", n)
	}
}

func TestPgRerouteWaitsForAReplicaThatFreesInTime(t *testing.T) {
	f := newRerouteFixture(t)
	busy := f.admitDialed()
	lease := f.admitDialed()
	go func() {
		time.Sleep(300 * time.Millisecond)
		_ = f.g.Connected(context.Background(), busy)
		_ = f.g.Release(context.Background(), busy, "closed", true)
		// The echo app restarts after each session; model the restart finishing.
		_, _ = f.s.pool.Exec(context.Background(), `UPDATE app_replicas SET state='ready' WHERE replica_id=$1`, leaseReplica(t, busy))
	}()
	ctx, cancel := context.WithTimeout(f.ctx, 3*time.Second)
	defer cancel()
	moved, err := f.g.Reroute(ctx, lease)
	if err != nil {
		t.Fatal(err)
	}
	if leaseReplica(t, moved) != leaseReplica(t, busy) {
		t.Fatalf("moved to %s, want the freed %s", leaseReplica(t, moved), leaseReplica(t, busy))
	}
}

func TestPgRerouteRefusesSessionsThatMustNotMove(t *testing.T) {
	f := newRerouteFixture(t)
	connected := f.admitDialed()
	if err := f.g.Connected(f.ctx, connected); err != nil {
		t.Fatal(err)
	}
	if _, err := f.g.Reroute(f.ctx, connected); !errors.Is(err, ErrNotReroutable) {
		t.Fatalf("connected session moved: %v", err)
	}
	ended := f.admitDialed()
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_sessions SET end_requested_at=now() WHERE session_id=$1`, ended.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.g.Reroute(f.ctx, ended); !errors.Is(err, ErrNotReroutable) {
		t.Fatalf("session with an end request moved: %v", err)
	}
	resident := ended
	resident.AttachmentEpoch = 1
	if _, err := f.g.Reroute(f.ctx, resident); !errors.Is(err, ErrNotReroutable) {
		t.Fatalf("resident lease moved: %v", err)
	}
	if _, err := f.g.Reroute(f.ctx, appcontrol.Lease{SessionID: "unknown"}); !errors.Is(err, ErrNotReroutable) {
		t.Fatalf("unknown session moved: %v", err)
	}
}

func TestPgRerouteRefusesAnAppNoLongerServing(t *testing.T) {
	f := newRerouteFixture(t)
	lease := f.admitDialed()
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_registry SET state='deleted' WHERE app=$1`, f.app); err != nil {
		t.Fatal(err)
	}
	if _, err := f.g.Reroute(f.ctx, lease); !errors.Is(err, errAppUnavailable) {
		t.Fatalf("reroute of a removed app: %v", err)
	}
	if row := f.session(lease.SessionID); row.reroutedFrom != "" {
		t.Fatalf("session moved: %+v", row)
	}
}

func TestPgSuspectReplicaLeavesAdmissionUntilTheMarkAges(t *testing.T) {
	f := newRerouteFixture(t)
	_, _, gen1 := replicaRow(t, f.s, "r1")
	member, _ := f.g.current()
	// A mark for another generation is not this replica's: it was recycled since the dial.
	if marked, err := f.s.markReplicaSuspect(f.ctx, member, "r1", gen1+1, appcontrol.SuspectTimeout); err != nil || marked {
		t.Fatalf("stale generation marked: %v %v", marked, err)
	}
	if _, err := f.s.markReplicaSuspect(f.ctx, member, "r1", gen1, "free text"); err == nil {
		t.Fatal("unknown suspect reason accepted")
	}
	if marked, err := f.s.markReplicaSuspect(f.ctx, member, "r1", gen1, appcontrol.SuspectTimeout); err != nil || !marked {
		t.Fatalf("mark: %v %v", marked, err)
	}
	lease, err := f.g.Acquire(f.ctx, f.tenant, f.app)
	if err != nil || leaseReplica(t, lease) != "r2" {
		t.Fatalf("admitted to %q (%v), want r2", lease.ReplicaID, err)
	}
	short, cancel := context.WithTimeout(f.ctx, 400*time.Millisecond)
	defer cancel()
	if _, err := f.g.Acquire(short, f.tenant, f.app); err == nil {
		t.Fatal("admitted to the suspect replica")
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_replicas SET suspect_at=clock_timestamp()-make_interval(secs => $1::float8) WHERE replica_id='r1'`, SuspectWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	again, err := f.g.Acquire(f.ctx, f.tenant, f.app)
	if err != nil || leaseReplica(t, again) != "r1" {
		t.Fatalf("aged mark still excludes: %q %v", again.ReplicaID, err)
	}
	// A fenced gateway cannot mark.
	if marked, err := f.s.markReplicaSuspect(f.ctx, Member{ID: member.ID, Kind: member.Kind, Epoch: member.Epoch + 7}, "r2", 1, appcontrol.SuspectTimeout); err == nil || marked {
		t.Fatalf("fenced mark: %v %v", marked, err)
	}
}

func TestPgProbeChosenBeforeASuspectMarkCannotReadmit(t *testing.T) {
	f := newRerouteFixture(t)
	_, _, gen := replicaRow(t, f.s, "r1")
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_replicas SET ingress_identity='id-r1', gateway_path_generation=generation WHERE replica_id='r1'`); err != nil {
		t.Fatal(err)
	}
	member, _ := f.g.current()
	var listed time.Time
	if err := f.s.pool.QueryRow(f.ctx, `SELECT clock_timestamp()`).Scan(&listed); err != nil {
		t.Fatal(err)
	}
	if marked, err := f.s.markReplicaSuspect(f.ctx, member, "r1", gen, appcontrol.SuspectAppUnavailable); err != nil || !marked {
		t.Fatalf("mark: %v %v", marked, err)
	}
	pathGen := func() (bool, bool, string) {
		var probed, suspect bool
		var failure string
		if err := f.s.pool.QueryRow(f.ctx, `
SELECT gateway_path_generation IS NOT DISTINCT FROM generation, suspect_at IS NOT NULL, COALESCE(gateway_path_failure,'')
FROM app_replicas WHERE replica_id='r1'`).Scan(&probed, &suspect, &failure); err != nil {
			t.Fatal(err)
		}
		return probed, suspect, failure
	}
	if probed, suspect, failure := pathGen(); probed || !suspect || failure != appcontrol.SuspectAppUnavailable {
		t.Fatalf("after mark: probed=%v suspect=%v failure=%q", probed, suspect, failure)
	}
	target := ingressProbeTarget{replica: "r1", identity: "id-r1", generation: gen, epoch: f.agent1.Epoch, listedAt: listed}
	// A pass from a probe chosen before the mark is recorded but readmits nothing.
	if err := f.s.recordGatewayPath(f.ctx, member, target, "", false); err != nil {
		t.Fatal(err)
	}
	if probed, suspect, failure := pathGen(); probed || !suspect || failure != appcontrol.SuspectAppUnavailable {
		t.Fatalf("stale pass readmitted: probed=%v suspect=%v failure=%q", probed, suspect, failure)
	}
	// A failing later probe keeps it out and says why.
	target.listedAt = time.Now().Add(time.Hour)
	if err := f.s.recordGatewayPath(f.ctx, member, target, "unreachable", false); err != nil {
		t.Fatal(err)
	}
	if probed, suspect, failure := pathGen(); probed || !suspect || failure != "unreachable" {
		t.Fatalf("after failing probe: probed=%v suspect=%v failure=%q", probed, suspect, failure)
	}
	// A later passing probe readmits it and clears the mark.
	if err := f.s.recordGatewayPath(f.ctx, member, target, "", false); err != nil {
		t.Fatal(err)
	}
	if probed, suspect, failure := pathGen(); !probed || suspect || failure != "" {
		t.Fatalf("after passing probe: probed=%v suspect=%v failure=%q", probed, suspect, failure)
	}
}

func TestPgControllerConfirmsSuspectWorkersWithTheProvider(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	alloc, err := a.Allocate(ctx, testApp, 4)
	if err != nil || alloc.State != AllocRunning {
		t.Fatalf("allocate %+v %v", alloc, err)
	}
	readyReplica(t, s, alloc.ID, "rx", 2, time.Minute)
	gw, err := s.Join(ctx, KindGateway, "gw", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.Admit(ctx, gw, "t", "echo", testSpec)
	if err != nil {
		t.Fatal(err)
	}
	confirm := func() int {
		t.Helper()
		a.suspectMu.Lock()
		a.suspectChecked = nil
		a.suspectMu.Unlock()
		lost, err := a.ConfirmSuspects(ctx)
		if err != nil {
			t.Fatalf("confirm: %v", err)
		}
		return lost
	}
	if lost := confirm(); lost != 0 {
		t.Fatalf("%d lost with no suspect", lost)
	}
	_, _, gen := replicaRow(t, s, "rx")
	if _, err := s.markReplicaSuspect(ctx, gw, "rx", gen, appcontrol.SuspectUnreachable); err != nil {
		t.Fatal(err)
	}
	// Still running at the provider: the mark stays for the probe; nothing is settled.
	if lost := confirm(); lost != 0 {
		t.Fatalf("%d lost while running", lost)
	}
	if state, _, _ := replicaRow(t, s, "rx"); state != StateReady {
		t.Fatalf("running worker's replica %s", state)
	}
	// An inspection failure concludes nothing.
	p.mu.Lock()
	p.inspectErr = errors.New("throttled")
	p.mu.Unlock()
	a.suspectChecked = nil
	if lost, err := a.ConfirmSuspects(ctx); err == nil || lost != 0 {
		t.Fatalf("inspect failure: lost=%d err=%v", lost, err)
	}
	p.mu.Lock()
	p.inspectErr = nil
	p.mu.Unlock()
	// Within the inspection interval the same worker is not asked again.
	if lost, err := a.ConfirmSuspects(ctx); err != nil || lost != 0 {
		t.Fatalf("rate limit: lost=%d err=%v", lost, err)
	}
	p.setPhase(alloc.Ref, PhaseStopping)
	if lost := confirm(); lost != 1 {
		t.Fatalf("%d lost after the provider stopped it", lost)
	}
	if state, held, _ := replicaRow(t, s, "rx"); state != "lost" || held != 0 {
		t.Fatalf("replica %s held=%d", state, held)
	}
	var reason string
	if err := s.pool.QueryRow(ctx, `SELECT end_reason FROM app_sessions WHERE session_id=$1`, session.SessionID).Scan(&reason); err != nil || reason != "replica_lost" {
		t.Fatalf("session end %q %v", reason, err)
	}
	// Settled replicas are no longer suspects.
	if lost := confirm(); lost != 0 {
		t.Fatalf("%d lost again", lost)
	}
}

func TestPgControllerSettlesASuspectWorkerTheProviderNoLongerHas(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	alloc, err := a.Allocate(ctx, testApp, 4)
	if err != nil {
		t.Fatal(err)
	}
	readyReplica(t, s, alloc.ID, "ry", 1, time.Minute)
	gw, err := s.Join(ctx, KindGateway, "gw", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	_, _, gen := replicaRow(t, s, "ry")
	if _, err := s.markReplicaSuspect(ctx, gw, "ry", gen, appcontrol.SuspectUnreachable); err != nil {
		t.Fatal(err)
	}
	p.vanish(alloc.Ref)
	if lost, err := a.ConfirmSuspects(ctx); err != nil || lost != 1 {
		t.Fatalf("lost=%d err=%v", lost, err)
	}
	if state, _, _ := replicaRow(t, s, "ry"); state != "lost" {
		t.Fatalf("replica %s", state)
	}
}

func openSessions(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM app_sessions WHERE state<>'ended'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
