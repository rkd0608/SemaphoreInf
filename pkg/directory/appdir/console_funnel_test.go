package appdir

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestPgConsoleFunnel(t *testing.T) {
	f := newSessionFixture(t)
	if err := f.Migrate(f.ctx, catalogMigrations+"0059_event_outbox.sql", catalogMigrations+"0122_console_funnel.sql"); err != nil {
		t.Fatal(err)
	}
	count := func(kind string) int {
		t.Helper()
		var n int
		if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_events WHERE kind=$1 AND tenant_id='' AND fields->>'org'=$2`, kind, f.org).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	cases := []struct {
		name string
		in   FunnelEventInput
		want bool
		err  error
	}{
		{"page view", FunnelEventInput{Event: "model_page_view", Model: "qwen/qwen3-omni"}, true, nil},
		{"same page view today", FunnelEventInput{Event: "model_page_view", Model: "qwen/qwen3-omni"}, false, nil},
		{"another model", FunnelEventInput{Event: "model_page_view", Model: "nvidia/personaplex@2026-12-17"}, true, nil},
		{"first session", FunnelEventInput{Event: "first_playground_session", Model: "qwen/qwen3-omni"}, true, nil},
		{"first session again", FunnelEventInput{Event: "first_playground_session", Model: "qwen/qwen3-omni"}, false, nil},
		{"dedicated by app name", FunnelEventInput{Event: "dedicated_deployed", Model: "lisbon-voice"}, true, nil},
		{"no model", FunnelEventInput{Event: "key_created"}, true, nil},
		{"unknown event", FunnelEventInput{Event: "purchase"}, false, ErrFunnelInvalid},
		{"bad model", FunnelEventInput{Event: "get_code_copy", Model: "<script>"}, false, ErrFunnelInvalid},
	}
	for _, c := range cases {
		got, err := f.RecordFunnelEvent(f.ctx, f.owner, f.org, c.in)
		if got != c.want || !errors.Is(err, c.err) {
			t.Fatalf("%s: %v %v", c.name, got, err)
		}
	}
	if count("funnel.model_page_view") != 2 || count("funnel.first_playground_session") != 1 || count("funnel.key_created") != 1 {
		t.Fatal("events not as recorded")
	}
	// Only signed-in users: a service key is refused, and nothing personal is stored.
	var fields string
	if err := f.pool.QueryRow(f.ctx, `SELECT fields::text FROM app_events WHERE kind='funnel.key_created'`).Scan(&fields); err != nil {
		t.Fatal(err)
	}
	if subject := f.ownerSubject(t); subject != "" && strings.Contains(fields, subject) {
		t.Fatalf("subject stored: %s", fields)
	}
	key, err := f.IssueOrgServiceKey(f.ctx, f.owner, f.org, "k", []string{"apps:read"}, 600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.RecordFunnelEvent(f.ctx, key.Token, f.org, FunnelEventInput{Event: "key_created"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("service key: %v", err)
	}
}

func TestPgConsoleFunnelDailyCap(t *testing.T) {
	f := newSessionFixture(t)
	if err := f.Migrate(f.ctx, catalogMigrations+"0059_event_outbox.sql", catalogMigrations+"0122_console_funnel.sql"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < MaxFunnelMarksPerUserDay; i++ {
		got, err := f.RecordFunnelEvent(f.ctx, f.owner, f.org, FunnelEventInput{Event: "model_page_view", Model: fmt.Sprintf("o/m%d", i)})
		if err != nil || !got {
			t.Fatalf("mark %d: %v %v", i, got, err)
		}
	}
	got, err := f.RecordFunnelEvent(f.ctx, f.owner, f.org, FunnelEventInput{Event: "model_page_view", Model: "o/over"})
	if err != nil || got {
		t.Fatalf("past the cap: %v %v", got, err)
	}
	var n int
	if err := f.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_events WHERE kind='funnel.model_page_view'`).Scan(&n); err != nil || n != MaxFunnelMarksPerUserDay {
		t.Fatalf("events %d %v", n, err)
	}
}
