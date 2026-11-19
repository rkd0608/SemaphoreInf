package appdir

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

type eventRow struct {
	kind, tenant, app, subject string
	fields                     map[string]any
}

func events(t *testing.T, s *Store, subject string) []eventRow {
	t.Helper()
	rows, err := s.pool.Query(context.Background(), `SELECT kind, tenant_id, app, subject, fields FROM app_events WHERE subject=$1 ORDER BY event_id`, subject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []eventRow
	for rows.Next() {
		var e eventRow
		var raw []byte
		if err := rows.Scan(&e.kind, &e.tenant, &e.app, &e.subject, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &e.fields); err != nil {
			t.Fatal(err)
		}
		out = append(out, e)
	}
	return out
}

func kinds(rows []eventRow) []string {
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = r.kind
	}
	return out
}

func sameKinds(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

func TestPgSessionLifecycleWritesEventsInItsOwnTransactions(t *testing.T) {
	f := newRerouteFixture(t)
	lease := f.admitDialed()
	first := leaseReplica(t, lease)
	if _, err := f.g.ReplicaUnreachable(f.ctx, lease, appcontrol.SuspectUnreachable); err != nil {
		t.Fatal(err)
	}
	moved, err := f.g.Reroute(f.ctx, lease)
	if err != nil {
		t.Fatal(err)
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
	got := events(t, f.s, lease.SessionID)
	if !sameKinds(kinds(got), "session.admitted", "session.moved", "session.connected", "session.ended") {
		t.Fatalf("session events %v", kinds(got))
	}
	for _, e := range got {
		if e.tenant != f.tenant || e.app != f.app {
			t.Fatalf("event %s scoped to %q/%q", e.kind, e.tenant, e.app)
		}
	}
	if got[1].fields["from"] != first || got[3].fields["reason"] != "closed" || got[3].fields["connected"] != true || got[3].fields["moved"] != true {
		t.Fatalf("fields: moved %v ended %v", got[1].fields, got[3].fields)
	}
	// The failed replica: suspect, then draining (its slot released after the failed dial).
	replica := kinds(events(t, f.s, first))
	if !sameKinds(replica[len(replica)-2:], "replica.suspect", "replica.draining") {
		t.Fatalf("replica events %v", replica)
	}
}

func TestPgARolledBackChangeWritesNoEvent(t *testing.T) {
	f := newRerouteFixture(t)
	tx, err := f.s.pool.Begin(f.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(f.ctx, `UPDATE app_replicas SET state='draining' WHERE replica_id='r1'`); err != nil {
		t.Fatal(err)
	}
	var inside int
	if err := tx.QueryRow(f.ctx, `SELECT count(*) FROM app_events WHERE subject='r1' AND kind='replica.draining'`).Scan(&inside); err != nil || inside != 1 {
		t.Fatalf("event not written in the transaction: %d %v", inside, err)
	}
	if err := tx.Rollback(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got := kinds(events(t, f.s, "r1")); len(got) != 0 && got[len(got)-1] == "replica.draining" {
		t.Fatalf("rolled-back change left an event: %v", got)
	}
	// A slot count change alone is not an event.
	before := len(events(t, f.s, "r1"))
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_replicas SET held=held+1 WHERE replica_id='r1'`); err != nil {
		t.Fatal(err)
	}
	if after := len(events(t, f.s, "r1")); after != before {
		t.Fatalf("held change wrote %d events", after-before)
	}
}

func TestPgSweptSessionsAndWorkersWriteEvents(t *testing.T) {
	s, p := newTestStore(t), newPhasedFake()
	a := newAllocator(t, s, p)
	ctx := context.Background()
	alloc, err := a.Allocate(ctx, testApp, 4)
	if err != nil {
		t.Fatal(err)
	}
	if got := kinds(events(t, s, alloc.ID)); !sameKinds(got, "worker.intent", "worker.running") {
		t.Fatalf("worker events %v", got)
	}
	readyReplica(t, s, alloc.ID, "rz", 1, time.Minute)
	gw, err := s.Join(ctx, KindGateway, "gw", "x", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	session, err := s.Admit(ctx, gw, "t", "echo", testSpec)
	if err != nil {
		t.Fatal(err)
	}
	// A bulk settlement (the provider says the worker stopped) ends the session as replica_lost.
	if _, err := s.settleLostAllocation(ctx, a.member, alloc.ID); err != nil {
		t.Fatal(err)
	}
	got := events(t, s, session.SessionID)
	if !sameKinds(kinds(got), "session.admitted", "session.ended") || got[1].fields["reason"] != "replica_lost" || got[1].fields["connected"] != false {
		t.Fatalf("session events %v %v", kinds(got), got)
	}
	if replica := kinds(events(t, s, "rz")); replica[len(replica)-1] != "replica.lost" {
		t.Fatalf("replica events %v", replica)
	}
}

func TestPgOutboxReadsMarksAndPrunes(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	insert := func(subject string, age time.Duration, shipped bool) {
		t.Helper()
		var shippedAt any
		if shipped {
			shippedAt = time.Now()
		}
		if _, err := s.pool.Exec(ctx, `INSERT INTO app_events (at, kind, tenant_id, app, subject, fields, shipped_at)
VALUES (clock_timestamp() - make_interval(secs => $1::float8), 'test.event', 'org', 'app', $2, '{"n":1}', $3)`, age.Seconds(), subject, shippedAt); err != nil {
			t.Fatal(err)
		}
	}
	insert("old-shipped", 10*24*time.Hour, true)
	insert("old-unshipped", 10*24*time.Hour, false)
	insert("ancient-unshipped", 40*24*time.Hour, false)
	insert("new-a", 0, false)
	insert("new-b", 0, false)

	got, err := s.UnshippedEvents(ctx, 2)
	if err != nil || len(got) != 2 || got[0].Subject != "old-unshipped" || got[1].Subject != "ancient-unshipped" {
		t.Fatalf("first batch %+v %v", got, err)
	}
	if got[0].TenantID != "org" || got[0].App != "app" || string(got[0].Fields) != `{"n": 1}` || got[0].ID >= got[1].ID {
		t.Fatalf("event fields %+v", got[0])
	}
	if err := s.MarkEventsShipped(ctx, []int64{got[0].ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.MarkEventsShipped(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.QuarantineEvent(ctx, got[1].ID, strings.Repeat("x", 900)); err != nil {
		t.Fatal(err)
	}
	rest, err := s.UnshippedEvents(ctx, 10)
	if err != nil || len(rest) != 2 || rest[0].Subject != "new-a" {
		t.Fatalf("after mark and quarantine %+v %v", rest, err)
	}
	var reason string
	if err := s.pool.QueryRow(ctx, `SELECT ship_error FROM app_events WHERE event_id=$1`, got[1].ID).Scan(&reason); err != nil || len(reason) != 500 {
		t.Fatalf("quarantine reason %d %v", len(reason), err)
	}
	// Shipped and older than a week: gone. Unshipped older than 30 days: gone. Others stay.
	n, err := s.PruneEvents(ctx, 7*24*time.Hour, 30*24*time.Hour)
	if err != nil || n != 3 {
		t.Fatalf("pruned %d %v", n, err)
	}
	var left []string
	rows, err := s.pool.Query(ctx, `SELECT subject FROM app_events ORDER BY event_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var subject string
		if err := rows.Scan(&subject); err != nil {
			t.Fatal(err)
		}
		left = append(left, subject)
	}
	if !sameKinds(left, "new-a", "new-b") {
		t.Fatalf("left after prune %v", left)
	}
}

func TestPgDeletedRowsAreRecorded(t *testing.T) {
	f := newRerouteFixture(t)
	lease := f.admitDialed()
	if _, err := f.s.pool.Exec(f.ctx, `DELETE FROM app_sessions WHERE session_id=$1`, lease.SessionID); err != nil {
		t.Fatal(err)
	}
	got := events(t, f.s, lease.SessionID)
	last := got[len(got)-1]
	if last.kind != "session.deleted" || last.tenant != f.tenant || last.app != f.app || last.fields["state"] != "admitted" {
		t.Fatalf("delete event %+v", last)
	}
}

// Event IDs are taken at insert but become visible at commit, so a lower ID can appear after a
// higher one has shipped. The shipper keys on each row's own mark, not a high-water ID, so the
// late event still ships.
func TestPgALateCommittingEventStillShips(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	slow, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(ctx) }()
	if _, err := slow.Exec(ctx, `INSERT INTO app_events (kind, subject) VALUES ('test.event', 'late')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO app_events (kind, subject) VALUES ('test.event', 'early')`); err != nil {
		t.Fatal(err)
	}
	first, err := s.UnshippedEvents(ctx, 10)
	if err != nil || len(first) != 1 || first[0].Subject != "early" {
		t.Fatalf("first pass %+v %v", first, err)
	}
	if err := s.MarkEventsShipped(ctx, []int64{first[0].ID}); err != nil {
		t.Fatal(err)
	}
	if err := slow.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	second, err := s.UnshippedEvents(ctx, 10)
	if err != nil || len(second) != 1 || second[0].Subject != "late" || second[0].ID >= first[0].ID {
		t.Fatalf("late event %+v %v (first id %d)", second, err, first[0].ID)
	}
}
