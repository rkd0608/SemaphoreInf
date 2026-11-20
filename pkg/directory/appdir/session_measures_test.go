package appdir

import (
	"errors"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func ms(v int) *int { return &v }

func TestPgGatewayTimingIsKeptAndCarriedByTheEndEvent(t *testing.T) {
	f := newRerouteFixture(t)
	lease := f.admitDialed()
	if err := f.g.Connected(f.ctx, lease); err != nil {
		t.Fatal(err)
	}
	// The first output arrives live, once; a second partial does not move it.
	for _, v := range []int{180, 999} {
		if err := f.g.RecordTiming(f.ctx, lease, appcontrol.SessionTiming{FirstOutputMS: ms(v)}); err != nil {
			t.Fatal(err)
		}
	}
	var first *int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT first_output_ms FROM app_sessions WHERE session_id=$1`, lease.SessionID).Scan(&first); err != nil || first == nil || *first != 180 {
		t.Fatalf("live first output %v %v", first, err)
	}
	replies := []int{400, 250, 900, 300, 310}
	final := appcontrol.SessionTiming{FirstOutputMS: ms(180), FirstResponseMS: ms(400), Replies: 6, ReplyMS: replies, MaxStallMS: ms(120), Final: true}
	if err := f.g.RecordTiming(f.ctx, lease, final); err != nil {
		t.Fatal(err)
	}
	if err := f.g.Release(f.ctx, lease, "client_closed", true); err != nil {
		t.Fatal(err)
	}
	got := events(t, f.s, lease.SessionID)
	end := got[len(got)-1]
	if end.kind != "session.ended" {
		t.Fatalf("last event %s", end.kind)
	}
	want := map[string]float64{"first_output_ms": 180, "first_response_ms": 400, "replies": 6, "reply_p50_ms": 310, "reply_p95_ms": 900, "reply_max_ms": 900, "max_stall_ms": 120}
	for k, v := range want {
		if end.fields[k] != v {
			t.Errorf("%s = %v, want %v (fields %v)", k, end.fields[k], v, end.fields)
		}
	}
	// An ended session takes no more measurement; neither does a stale or foreign lease.
	if err := f.g.RecordTiming(f.ctx, lease, final); err != nil && !errors.Is(err, ErrFenced) {
		t.Fatalf("after end: %v", err)
	}
	stranger := lease
	stranger.SessionID = "0123456789abcdef0123456789abcdef"
	if err := f.g.RecordTiming(f.ctx, stranger, final); !errors.Is(err, ErrFenced) {
		t.Fatalf("a session this gateway does not hold: %v", err)
	}
}

func TestTimingValidationAndPercentiles(t *testing.T) {
	bad := []appcontrol.SessionTiming{
		{FirstOutputMS: ms(-1)},
		{FirstOutputMS: ms(maxMeasureMS + 1)},
		{Replies: 1, ReplyMS: []int{1, 2}},
		{Replies: 1, ReplyMS: []int{-5}},
		{Replies: -1},
	}
	for i, tm := range bad {
		if err := validTiming(tm); !errors.Is(err, ErrInvalid) {
			t.Errorf("bad timing %d accepted", i)
		}
	}
	sorted := []int{100, 200, 300, 400, 1000}
	if percentile(sorted, 50) != 300 || percentile(sorted, 95) != 1000 || percentile([]int{7}, 50) != 7 || percentile(nil, 50) != 0 {
		t.Fatal("percentiles")
	}
}

func TestPgConsoleShowsRecentLatencyAndASessionsTiming(t *testing.T) {
	ctx := t.Context()
	f := newConsoleFixture(t, ctx)
	before, err := f.s.ConsoleSummary(ctx, f.owner, f.org, "")
	if err != nil || before.Latency.FirstOutputP50MS != nil || before.Latency.Sessions != 0 {
		t.Fatalf("no measurement yet: %+v %v", before.Latency, err)
	}
	for i, v := range []int{100, 200, 300} {
		if _, err := f.s.pool.Exec(ctx, `UPDATE app_sessions SET first_output_ms=$2, reply_p50_ms=$3 WHERE session_id=$1`,
			[]string{f.live, f.ended, f.live}[i], v, v*2); err != nil {
			t.Fatal(err)
		}
	}
	sum, err := f.s.ConsoleSummary(ctx, f.owner, f.org, "")
	if err != nil || sum.Latency.Sessions != 2 || sum.Latency.FirstOutputP50MS == nil || *sum.Latency.FirstOutputP50MS != 250 {
		t.Fatalf("latency %+v %v", sum.Latency, err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_sessions SET replies=2, reply_ms='[400,250]'::jsonb, reply_max_ms=400 WHERE session_id=$1`, f.ended); err != nil {
		t.Fatal(err)
	}
	got, err := f.s.ConsoleSession(ctx, f.owner, f.org, "", f.ended)
	if err != nil || got.Timing == nil || *got.Timing.FirstOutputMS != 200 || len(got.Timing.ReplyMS) != 2 || *got.Timing.ReplyMaxMS != 400 {
		t.Fatalf("session timing %+v %v", got.Timing, err)
	}
	// Another organization's owner sees none of it.
	other, err := f.s.ConsoleSummary(ctx, f.owner2, f.other, "")
	if err != nil || other.Latency.Sessions != 0 {
		t.Fatalf("other org latency %+v %v", other.Latency, err)
	}
}
