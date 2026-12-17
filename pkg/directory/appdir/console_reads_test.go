package appdir

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// consoleFixture: one organization with the echo app, one live and one ended session, and a
// second organization that must never see any of it.
type consoleFixture struct {
	*webrtcFixture
	live, ended   string
	other, owner2 string
}

func newConsoleFixture(t *testing.T, ctx context.Context) *consoleFixture {
	t.Helper()
	f := &consoleFixture{webrtcFixture: newWebRTCFixture(t, ctx, "websocket", nil)}
	m := "../../../infra/migrations/"
	if err := f.s.Migrate(ctx, m+"0027_app_artifact_preparation.sql", m+"0103_artifact_preparation_attempts.sql", m+"0104_allocation_weight_progress.sql", m+"0031_allocation_intent.sql", m+"0032_allocation_children.sql",
		m+"0033_worker_stop_receipts.sql", m+"0034_org_fleet_limits.sql", m+"0047_operator_worker_release.sql", m+"0059_event_outbox.sql", m+"0060_console_reads.sql", m+"0061_event_stream.sql", m+"0062_app_log_batches.sql", m+"0064_session_measures.sql"); err != nil {
		t.Fatal(err)
	}
	// Room for a second session after the first ends, without a recycle in between.
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=4, restart_after_session=false WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	ended, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Connected(ctx, ended); err != nil {
		t.Fatal(err)
	}
	if err := f.a.Release(ctx, ended, "closed", true); err != nil {
		t.Fatal(err)
	}
	live, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	f.live, f.ended = live.SessionID, ended.SessionID
	f.owner2, _, err = f.s.IssueLocalIdentity(ctx, "console-other", "console-other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org2, err := f.s.CreateOrganization(ctx, f.owner2, "console-other-org")
	if err != nil {
		t.Fatal(err)
	}
	f.other = org2.ID
	return f
}

func TestPgConsoleSessionsAreScopedAndTimelined(t *testing.T) {
	ctx := t.Context()
	f := newConsoleFixture(t, ctx)

	sum, err := f.s.ConsoleSummary(ctx, f.owner, f.org, "")
	if err != nil || sum.Sessions.Waiting != 1 || sum.Sessions.Connected != 0 || sum.At.IsZero() {
		t.Fatalf("summary %+v %v", sum, err)
	}
	all, err := f.s.ConsoleSessions(ctx, f.owner, f.org, "", "", "")
	if err != nil || len(all.Sessions) != 2 || all.Sessions[0].ID != f.live || all.Next != "" {
		t.Fatalf("sessions %+v %v", all, err)
	}
	for state, want := range map[string]string{"live": f.live, "ended": f.ended} {
		page, err := f.s.ConsoleSessions(ctx, f.owner, f.org, f.app, state, "")
		if err != nil || len(page.Sessions) != 1 || page.Sessions[0].ID != want {
			t.Fatalf("%s sessions %+v %v", state, page, err)
		}
	}
	got, err := f.s.ConsoleSession(ctx, f.owner, f.org, "", f.ended)
	if err != nil || got.State != "ended" || got.EndReason != "closed" || got.StartedAt == nil || got.Worker == "" {
		t.Fatalf("session %+v %v", got, err)
	}
	if !sameKinds(consoleKinds(got.Events), "session.admitted", "session.connected", "session.ended") {
		t.Fatalf("timeline %v", consoleKinds(got.Events))
	}
	for _, e := range got.Events {
		if _, leaked := e.Fields["gateway"]; leaked || e.App != f.app {
			t.Fatalf("event leaks internals or scope: %+v", e)
		}
	}

	// Another organization sees nothing, and cannot name this one's resources.
	if _, err := f.s.ConsoleSession(ctx, f.owner2, f.org, "", f.ended); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org session read: %v", err)
	}
	if _, err := f.s.ConsoleSession(ctx, f.owner2, f.other, "", f.ended); !errors.Is(err, ErrNotFound) {
		t.Fatalf("session through own org: %v", err)
	}
	if page, err := f.s.ConsoleSessions(ctx, f.owner2, f.other, "", "", ""); err != nil || len(page.Sessions) != 0 {
		t.Fatalf("other org sessions %+v %v", page, err)
	}
	if page, err := f.s.ConsoleActivity(ctx, f.owner2, f.other, "", 0); err != nil || len(page.Events) != 0 {
		t.Fatalf("other org activity %+v %v", page, err)
	}
	if _, err := f.s.ConsoleSummary(ctx, "usr_"+fmt.Sprintf("%064d", 0), f.org, ""); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("bad token: %v", err)
	}

	// Bad input is refused before any query.
	if _, err := f.s.ConsoleSessions(ctx, f.owner, f.org, "", "open", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad state: %v", err)
	}
	if _, err := f.s.ConsoleSessions(ctx, f.owner, f.org, "", "", "not-a-cursor"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad cursor: %v", err)
	}
	if _, err := f.s.ConsoleSession(ctx, f.owner, f.org, "", "../x"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad session id: %v", err)
	}
}

func consoleKinds(events []ConsoleEvent) []string {
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Kind
	}
	return out
}

func TestPgConsoleKeysNeedAppsReadAndStayInScope(t *testing.T) {
	ctx := t.Context()
	f := newConsoleFixture(t, ctx)
	org, err := f.s.IssueOrgServiceKey(ctx, f.owner, f.org, "console-reader", []string{OrgReadApps}, 600)
	if err != nil {
		t.Fatal(err)
	}
	if page, err := f.s.ConsoleSessions(ctx, org.Token, f.org, f.app, "", ""); err != nil || len(page.Sessions) != 2 {
		t.Fatalf("org key read %+v %v", page, err)
	}
	if _, err := f.s.ConsoleSummary(ctx, org.Token, f.other, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("org key read another organization: %v", err)
	}
	// App-scoped keys hold only logs or usage today, and the session issuer only mints: refused.
	usage, err := f.s.IssueOrgAppReadKey(ctx, f.owner, f.org, f.app, "usage-reader", []string{OrgReadUsage}, 600)
	if err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{usage.Token, f.issuer} {
		if _, err := f.s.ConsoleSummary(ctx, token, f.org, ""); !errors.Is(err, ErrForbidden) {
			t.Fatalf("key without apps:read read the console: %v", err)
		}
	}
	// The scope guard itself: an actor held to one app cannot name another.
	if _, err := (orgActor{app: f.app}).scopedApp("another-app"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("scope widened: %v", err)
	}
}

func TestPgConsolePagesAreStableAndComplete(t *testing.T) {
	ctx := t.Context()
	f := newConsoleFixture(t, ctx)
	// 120 more ended sessions, some sharing an admission time, to cross page boundaries.
	if _, err := f.s.pool.Exec(ctx, `
INSERT INTO app_sessions (session_id, tenant_id, app, replica_id, generation, gateway_id, gateway_epoch, state, admitted_at, ended_at, end_reason)
SELECT lpad(g::text, 32, '0'), s.tenant_id, s.app, s.replica_id, s.generation, s.gateway_id, s.gateway_epoch,
       'ended', s.admitted_at - make_interval(secs => (g / 3)), s.admitted_at, 'closed'
FROM app_sessions s, generate_series(1, 120) g WHERE s.session_id=$1`, f.ended); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	cursor, pages := "", 0
	var last time.Time
	for {
		page, err := f.s.ConsoleSessions(ctx, f.owner, f.org, "", "", cursor)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, s := range page.Sessions {
			if seen[s.ID] || (!last.IsZero() && s.AdmittedAt.After(last)) {
				t.Fatalf("page %d repeats or reorders %s", pages, s.ID)
			}
			seen[s.ID], last = true, s.AdmittedAt
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if len(seen) != 122 || pages != 3 {
		t.Fatalf("saw %d sessions over %d pages", len(seen), pages)
	}
	// Activity pages: newest first, no repeats, and only this organization's events.
	ids, before := map[int64]bool{}, int64(0)
	for {
		page, err := f.s.ConsoleActivity(ctx, f.owner, f.org, "", before)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range page.Events {
			if ids[e.ID] || (before != 0 && e.ID >= before) {
				t.Fatalf("activity repeats or reorders %d", e.ID)
			}
			ids[e.ID] = true
		}
		if page.Next == 0 {
			break
		}
		before = page.Next
	}
	var total int
	if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM app_events WHERE tenant_id=$1`, f.org).Scan(&total); err != nil || len(ids) != total || total < 125 {
		t.Fatalf("activity %d of %d events (%v)", len(ids), total, err)
	}
}

func TestPgConsoleWorkersShowPhasesAndTimelines(t *testing.T) {
	ctx := t.Context()
	f := newConsoleFixture(t, ctx)
	var agent string
	if err := f.s.pool.QueryRow(ctx, `SELECT agent_id FROM app_replicas WHERE replica_id=$1`, f.replica).Scan(&agent); err != nil {
		t.Fatal(err)
	}
	add := func(id, org, state string, age time.Duration) {
		t.Helper()
		if _, err := f.s.pool.Exec(ctx, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch, org_id, profile_id, placement, created_at, updated_at)
VALUES ($1, 'c', $2, 'x', $3, 'ctl', 1, $4, 'l4-small', 'aws/us-east-1', now() - make_interval(secs => $5::float8), now() - make_interval(secs => $5::float8))`,
			id, f.app, state, org, age.Seconds()); err != nil {
			t.Fatal(err)
		}
	}
	add(agent, f.org, "running", time.Minute)      // serves the fixture replica (one live session)
	add("w-launch", f.org, "intent", 0)            // launching
	add("w-old", f.org, "terminated", 2*time.Hour) // stopped long ago: hidden
	add("w-recent", f.org, "terminated", time.Minute)
	add("w-theirs", f.other, "running", 0)

	workers, err := f.s.ConsoleWorkers(ctx, f.owner, f.org, "")
	if err != nil {
		t.Fatal(err)
	}
	phases := map[string]string{}
	for _, w := range workers {
		phases[w.ID] = w.Phase
	}
	want := map[string]string{agent: "ready", "w-launch": "launching", "w-recent": "stopped"}
	if len(phases) != len(want) {
		t.Fatalf("workers %v", phases)
	}
	for id, phase := range want {
		if phases[id] != phase {
			t.Fatalf("worker %s phase %q, want %q (all %v)", id, phases[id], phase, phases)
		}
	}
	sum, err := f.s.ConsoleSummary(ctx, f.owner, f.org, "")
	if err != nil || sum.Workers["ready"] != 1 || sum.Workers["launching"] != 1 || sum.Workers["stopped"] != 0 || sum.AppsServing != 1 {
		t.Fatalf("summary %+v %v", sum, err)
	}
	w, err := f.s.ConsoleWorker(ctx, f.owner, f.org, "", agent)
	if err != nil || w.Slots != 4 || w.Busy != 1 || w.Profile != "l4-small" {
		t.Fatalf("worker %+v %v", w, err)
	}
	kinds := consoleKinds(w.Events)
	if len(kinds) < 2 || kinds[0] != "replica.starting" || !contains(kinds, "worker.running") || !contains(kinds, "replica.ready") {
		t.Fatalf("worker timeline %v", kinds)
	}
	if _, err := f.s.ConsoleWorker(ctx, f.owner, f.org, "", "w-theirs"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("read another org's worker: %v", err)
	}
	if _, err := f.s.ConsoleWorker(ctx, f.owner, f.org, "", "a/b"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("bad worker id: %v", err)
	}
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

func TestWorkerPhase(t *testing.T) {
	cases := []struct {
		ledger, replica string
		held            int
		suspect         bool
		want            string
	}{
		{"intent", "", 0, false, "launching"},
		{"running", "", 0, false, "starting"},
		{"running", "starting", 0, false, "starting"},
		{"running", "ready", 0, false, "idle"},
		{"running", "ready", 2, false, "ready"},
		{"running", "ready", 1, true, "suspect"},
		{"unknown", "draining", 1, false, "draining"},
		{"running", "recycling", 0, false, "draining"},
		{"running", "lost", 0, false, "lost"},
		{"running", "failed", 0, false, "failed"},
		{"running", "removed", 0, false, "stopping"},
		{"terminating", "ready", 1, false, "stopping"},
		{"terminated", "ready", 0, false, "stopped"},
		{"absent", "", 0, false, "stopped"},
		{"failed", "", 0, false, "failed"},
	}
	for _, c := range cases {
		if got := workerPhase(c.ledger, c.replica, c.held, c.suspect); got != c.want {
			t.Errorf("%+v: got %q", c, got)
		}
	}
}

func TestParseSessionCursorRoundTripsAndRefusesJunk(t *testing.T) {
	at := time.Date(2026, 11, 19, 1, 2, 3, 4000, time.UTC)
	id := fmt.Sprintf("%032d", 7)
	gotAt, gotID, err := ParseSessionCursor(encodeSessionCursor(sessionCursor{At: at, ID: id}))
	if err != nil || !gotAt.Equal(at) || gotID != id {
		t.Fatalf("round trip %v %q %v", gotAt, gotID, err)
	}
	for _, bad := range []string{"%%%", encodeSessionCursor(sessionCursor{ID: id}), encodeSessionCursor(sessionCursor{At: at, ID: "x'; DROP"})} {
		if _, _, err := ParseSessionCursor(bad); !errors.Is(err, ErrInvalid) {
			t.Errorf("cursor %q accepted", bad)
		}
	}
	_ = context.Background
}
