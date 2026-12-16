package appdir

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

type logFixture struct {
	*webrtcFixture
	ctx context.Context
}

func newLogFixture(t *testing.T) *logFixture {
	t.Helper()
	ctx := t.Context()
	f := &logFixture{webrtcFixture: newWebRTCFixture(t, ctx, "websocket", nil), ctx: ctx}
	m := "../../../infra/migrations/"
	// 0062 after 0039, so the purge function covers the batches.
	if err := f.s.Migrate(ctx, m+"0039_app_output_opt_in.sql", m+"0059_event_outbox.sql", m+"0061_event_stream.sql", m+"0062_app_log_batches.sql", m+"0064_session_measures.sql", m+"0090_default_app_logs.sql"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *logFixture) batch(seq int64, texts ...string) LogBatch {
	b := LogBatch{ReplicaID: f.replica, Incarnation: "c1", Seq: seq}
	for _, text := range texts {
		b.Lines = append(b.Lines, LogLine{At: time.Now(), Stream: "stdout", Text: text})
	}
	return b
}

func (f *logFixture) put(t *testing.T, b LogBatch) LogBatchResult {
	t.Helper()
	res, err := f.s.PutLogBatch(f.ctx, f.agent, b)
	if err != nil {
		t.Fatalf("put %d: %v", b.Seq, err)
	}
	return res
}

func (f *logFixture) follow(t *testing.T, after StreamCursor, since time.Duration) StreamPage[LogBatchView] {
	t.Helper()
	page, err := f.s.StreamLogs(f.ctx, f.org, f.app, after, since)
	if err != nil {
		t.Fatal(err)
	}
	return page
}

func texts(page StreamPage[LogBatchView]) []string {
	var out []string
	for _, r := range page.Rows {
		for _, l := range r.Row.Lines {
			if l.Stream != "platform" {
				out = append(out, l.Text)
			}
		}
	}
	return out
}

func TestPgLogBatchesDefaultOnDeduplicatedAndFollowed(t *testing.T) {
	f := newLogFixture(t)
	scoped, err := f.s.LogStreamScope(f.ctx, f.owner, f.org, f.app)
	if err != nil || scoped != f.app {
		t.Fatalf("scope %q %v", scoped, err)
	}
	replay := f.follow(t, StreamCursor{}, time.Hour)
	var ready bool
	for _, row := range replay.Rows {
		for _, line := range row.Row.Lines {
			ready = ready || (line.Stream == "platform" && strings.HasPrefix(line.Text, "replica.state."))
		}
	}
	if !ready {
		t.Fatal("no lifecycle history for a replica before its first application log")
	}
	start := f.follow(t, StreamCursor{}, 0)
	for _, b := range []LogBatch{f.batch(1, "one", "two"), f.batch(1, "one", "two"), f.batch(2, "three")} {
		if res := f.put(t, b); res.Off {
			t.Fatal("output reported off")
		}
	}
	page := f.follow(t, start.Cursor, 0)
	if !sameKinds(texts(page), "one", "two", "three") || page.Rows[0].Row.Incarnation != "c1" || page.Rows[0].Row.Revision == "" {
		t.Fatalf("followed %v %+v", texts(page), page.Rows)
	}
	if more := f.follow(t, page.Cursor, 0); len(more.Rows) != 0 {
		t.Fatalf("repeat %v", texts(more))
	}
	if replay := f.follow(t, StreamCursor{}, time.Minute); !sameKinds(texts(replay), "one", "two", "three") {
		t.Fatalf("replay %v", texts(replay))
	}
	// A new process incarnation numbers from 1 again.
	b := f.batch(1, "restarted")
	b.Incarnation = "c2"
	f.put(t, b)
	if got := texts(f.follow(t, page.Cursor, 0)); !sameKinds(got, "restarted") {
		t.Fatalf("new incarnation %v", got)
	}
}

func TestPgLogBatchesAreCleanedBoundedAndFenced(t *testing.T) {
	f := newLogFixture(t)
	start := f.follow(t, StreamCursor{}, 0)
	long := strings.Repeat("é", MaxLogLineBytes) // two bytes each: cut on a character boundary
	f.put(t, f.batch(1, "token: Bearer abcdefghijklmnop", "nul\x00here", "bad\xffutf8", long))
	got := texts(f.follow(t, start.Cursor, 0))
	if len(got) != 4 || strings.Contains(got[0], "abcdefghijklmnop") || strings.Contains(got[1], "\x00") ||
		!strings.HasSuffix(got[3], logCutMarker) || len(got[3]) > MaxLogLineBytes+len(logCutMarker) || !strings.HasPrefix(got[3], "éé") {
		t.Fatalf("cleaned %q", got[:3])
	}
	bad := []LogBatch{
		{ReplicaID: f.replica, Incarnation: "c1", Seq: 0, Lines: []LogLine{{Stream: "stdout", Text: "x"}}},
		{ReplicaID: f.replica, Incarnation: "", Seq: 1, Lines: []LogLine{{Stream: "stdout", Text: "x"}}},
		{ReplicaID: f.replica, Incarnation: "platform:replica", Seq: 1, Lines: []LogLine{{Stream: "stdout", Text: "x"}}},
		{ReplicaID: f.replica, Incarnation: "c1", Seq: 1, Lines: []LogLine{{Stream: "platform", Text: "x"}}},
		{ReplicaID: f.replica, Incarnation: "c1", Seq: 9},
		{ReplicaID: f.replica, Incarnation: "c1", Seq: 9, Lines: []LogLine{{Stream: "stdin", Text: "x"}}},
		{ReplicaID: f.replica, Incarnation: "c1", Seq: 9, Lines: make([]LogLine, MaxLogBatchLines+1)},
		{ReplicaID: f.replica, Incarnation: "c1", Seq: 9, Lines: []LogLine{{Stream: "stdout", Text: strings.Repeat("x", MaxLogBatchBytes+MaxLogLineBytes)}}},
	}
	for i, b := range bad {
		if _, err := f.s.PutLogBatch(f.ctx, f.agent, b); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad batch %d accepted: %v", i, err)
		}
	}
	stale := f.agent
	stale.Epoch++
	if _, err := f.s.PutLogBatch(f.ctx, stale, f.batch(5, "fenced")); !errors.Is(err, ErrFenced) {
		t.Fatalf("stale epoch: %v", err)
	}
	other := f.batch(6, "not mine")
	other.ReplicaID = "someone-elses"
	if res := f.put(t, other); !res.Off {
		t.Fatal("stored output for a replica the agent does not own")
	}
}

func TestPgLogFloodBecomesALossMarker(t *testing.T) {
	f := newLogFixture(t)
	start := f.follow(t, StreamCursor{}, 0)
	line := strings.Repeat("x", MaxLogBatchBytes/4)
	var seq int64
	for stored := 0; stored <= logBytesPerMinute; stored += 4 * len(line) {
		seq++
		f.put(t, f.batch(seq, line, line, line, line))
	}
	seq++
	f.put(t, f.batch(seq, "over the cap", "and this"))
	var lost, kept int
	for cursor := start.Cursor; ; {
		page := f.follow(t, cursor, 0)
		for _, r := range page.Rows {
			lost += r.Row.Dropped
			kept += len(r.Row.Lines)
		}
		if len(page.Rows) == 0 {
			break
		}
		cursor = page.Cursor
	}
	if lost < 2 || kept == 0 {
		t.Fatalf("flood: kept %d lost %d", kept, lost)
	}
}

func TestPgLogsFollowAuthorizationAndRetention(t *testing.T) {
	f := newLogFixture(t)
	// An app-scoped logs:read key follows its app; one without logs:read cannot.
	reader, err := f.s.IssueOrgAppReadKey(f.ctx, f.owner, f.org, f.app, "log-follower", []string{OrgReadLogs}, 600)
	if err != nil {
		t.Fatal(err)
	}
	if scoped, err := f.s.LogStreamScope(f.ctx, reader.Token, f.org, ""); err != nil || scoped != f.app {
		t.Fatalf("app key %q %v", scoped, err)
	}
	usage, err := f.s.IssueOrgAppReadKey(f.ctx, f.owner, f.org, f.app, "usage-only", []string{OrgReadUsage}, 600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.LogStreamScope(f.ctx, usage.Token, f.org, f.app); !errors.Is(err, ErrForbidden) {
		t.Fatalf("usage key: %v", err)
	}
	if _, err := f.s.LogStreamScope(f.ctx, f.owner, f.org, "no-such-app"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown app: %v", err)
	}
	start := f.follow(t, StreamCursor{}, 0)
	f.put(t, f.batch(1, "old line"))
	page := f.follow(t, start.Cursor, 0)
	// Retention passes: the purge removes it and a follower behind it hears of the gap.
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_log_batches SET created_at = now() - interval '31 days'`); err != nil {
		t.Fatal(err)
	}
	if n, err := f.s.PurgeAppOutput(f.ctx); err != nil || n < 1 {
		t.Fatalf("purge %d %v", n, err)
	}
	if behind := f.follow(t, start.Cursor, 0); !behind.Gap {
		t.Fatal("gap not reported after retention")
	}
	if ahead := f.follow(t, page.Cursor, 0); ahead.Gap {
		t.Fatal("a follower already past the purged rows was told of a gap")
	}

}

// The agent's follower and the store together: a printed line reaches a follower within two
// seconds, and in a flood every line is either delivered or counted as dropped.
func TestPgFollowedOutputArrivesQuicklyAndFloodsAreAccounted(t *testing.T) {
	f := newLogFixture(t)
	start := f.follow(t, StreamCursor{}, 0)
	lines := make(chan LogLine, 1)
	const flood = 20000
	floodDone := make(chan struct{})
	follow := func(ctx context.Context, _ appcontrol.ManagedReplica, _ time.Time, emit func(string, LogLine)) error {
		for {
			select {
			case l := <-lines:
				emit("c1", l)
				if l.Text == "flood" {
					for i := range flood {
						emit("c1", LogLine{At: l.At.Add(time.Duration(i+1) * time.Nanosecond), Stream: "stdout", Text: strings.Repeat("z", 200)})
					}
					close(floodDone)
				}
			case <-ctx.Done():
				return nil
			}
		}
	}
	o := newOutputFollowers(f.s, f.agent, follow, slog.New(slog.DiscardHandler))
	o.reconcile(f.ctx, map[string]appcontrol.ManagedReplica{f.replica: nil})
	defer o.stop()

	sent := time.Now()
	lines <- LogLine{At: sent, Stream: "stdout", Text: "ready to talk"}
	cursor := start.Cursor
	for !slices.Contains(texts(f.follow(t, start.Cursor, 0)), "ready to talk") {
		if time.Since(sent) > 2*time.Second {
			t.Fatal("line did not reach the follower within 2 s")
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("line to follower: %v", time.Since(sent))

	lines <- LogLine{At: time.Now(), Stream: "stdout", Text: "flood"}
	<-floodDone
	deadline := time.Now().Add(20 * time.Second)
	var kept, dropped int
	for {
		kept, dropped = 0, 0
		for c := cursor; ; {
			page := f.follow(t, c, 0)
			for _, r := range page.Rows {
				for _, l := range r.Row.Lines {
					if l.Text != "ready to talk" {
						kept++
					}
				}
				dropped += r.Row.Dropped
			}
			if len(page.Rows) == 0 {
				break
			}
			c = page.Cursor
		}
		if kept+dropped == flood+1 || time.Now().After(deadline) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if kept+dropped != flood+1 || dropped == 0 {
		t.Fatalf("flood of %d (+1 marker line): kept %d, dropped %d", flood, kept, dropped)
	}
	t.Logf("flood: kept %d, counted as dropped %d", kept, dropped)
}

// A line written while one session is connected to the replica names that session; lines
// before it connected and after it ended name none.
func TestPgLogLinesNameTheServingSession(t *testing.T) {
	f := newLogFixture(t)
	start := f.follow(t, StreamCursor{}, 0)
	f.put(t, f.batch(1, "before"))
	lease, err := f.a.AcquireGrant(f.ctx, f.grant(t, f.ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.a.Connected(f.ctx, lease); err != nil {
		t.Fatal(err)
	}
	f.put(t, f.batch(2, "during"))
	if err := f.a.Release(f.ctx, lease, "client_closed", true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	f.put(t, f.batch(3, "after"))
	sessions := map[string]string{}
	for _, row := range f.follow(t, start.Cursor, 0).Rows {
		for _, line := range row.Row.Lines {
			if line.Stream != "platform" {
				sessions[line.Text] = line.SessionID
			}
		}
	}
	if sessions["before"] != "" || sessions["during"] != lease.SessionID || sessions["after"] != "" {
		t.Fatalf("line sessions %v, want only during = %s", sessions, lease.SessionID)
	}
}
