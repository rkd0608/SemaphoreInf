package appapi

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/telemetry"
)

// fakeConsole records what reached the store and answers with canned results.
type fakeConsole struct {
	scopeErr error
	scoped   string
	got      []string
}

func (f *fakeConsole) note(parts ...string) { f.got = append(f.got, strings.Join(parts, "|")) }

func (f *fakeConsole) ConsoleScope(_ context.Context, token, org, app string) (string, error) {
	f.note("scope", token, org, app)
	return f.scoped, f.scopeErr
}

func (f *fakeConsole) ConsoleSummary(_ context.Context, token, org, app string) (appdir.ConsoleSummary, error) {
	f.note("summary", token, org, app)
	return appdir.ConsoleSummary{AppsServing: 2}, f.scopeErr
}

func (f *fakeConsole) ConsoleSessions(_ context.Context, token, org, app, state, cursor string) (appdir.ConsoleSessionPage, error) {
	f.note("sessions", org, app, state, cursor)
	if state == "bogus" {
		return appdir.ConsoleSessionPage{}, appdir.ErrInvalid
	}
	return appdir.ConsoleSessionPage{Sessions: []appdir.ConsoleSession{}}, nil
}

func (f *fakeConsole) ConsoleSession(_ context.Context, token, org, app, session string) (appdir.ConsoleSession, error) {
	f.note("session", org, app, session)
	return appdir.ConsoleSession{}, appdir.ErrNotFound
}

func (f *fakeConsole) ConsoleActivity(_ context.Context, token, org, app string, before int64) (appdir.ConsoleActivityPage, error) {
	f.note("activity", org, app, strings.Repeat("x", int(before%10)))
	return appdir.ConsoleActivityPage{Events: []appdir.ConsoleEvent{}}, nil
}

func (f *fakeConsole) ConsoleWorkers(_ context.Context, token, org, app string) ([]appdir.ConsoleWorker, error) {
	f.note("workers", org, app)
	return []appdir.ConsoleWorker{{ID: "w1", Phase: "ready"}}, nil
}

func (f *fakeConsole) ConsoleWorker(_ context.Context, token, org, app, worker string) (appdir.ConsoleWorker, error) {
	f.note("worker", org, app, worker)
	return appdir.ConsoleWorker{ID: worker}, nil
}

func (f *fakeConsole) ConsoleCosts(_ context.Context, token, org, app, window string) (appdir.ConsoleCost, error) {
	f.note("costs", org, app, window)
	if _, ok := appdir.CostWindow(window); !ok {
		return appdir.ConsoleCost{}, appdir.ErrCostWindowInvalid
	}
	return appdir.ConsoleCost{Window: window, Groups: []appdir.CostGroup{}}, nil
}

func (f *fakeConsole) ConsoleColdStart(_ context.Context, token, org, app, window string) (appdir.ConsoleColdStart, error) {
	f.note("coldstart", org, app, window)
	if _, ok := appdir.ConsoleWindow(window); !ok {
		return appdir.ConsoleColdStart{}, appdir.ErrWindowInvalid
	}
	return appdir.ConsoleColdStart{Window: window, Steps: []appdir.ColdStartStep{}}, nil
}

func (f *fakeConsole) ConsoleCostBudget(_ context.Context, token, org, app string) (appdir.CostBudget, error) {
	f.note("budget", org, app)
	return appdir.CostBudget{App: app, LimitMicros: 4_500_000}, nil
}

func (f *fakeConsole) SetConsoleCostBudget(_ context.Context, token, org, app string, limit int64, alertPercent int) (appdir.CostBudget, error) {
	f.note("setbudget", org, app, strconv.FormatInt(limit, 10), strconv.Itoa(alertPercent))
	if limit <= 0 {
		return appdir.CostBudget{}, appdir.ErrCostBudgetInvalid
	}
	if f.scopeErr != nil {
		return appdir.CostBudget{}, f.scopeErr
	}
	return appdir.CostBudget{App: app, LimitMicros: limit, AlertPercent: alertPercent}, nil
}

func (f *fakeConsole) StreamEvents(_ context.Context, org, app string, after appdir.StreamCursor, since time.Duration) (appdir.StreamPage[appdir.ConsoleEvent], error) {
	f.note("stream", org, app, after.String(), since.String())
	return appdir.StreamPage[appdir.ConsoleEvent]{Cursor: after}, nil
}

type fakeSeries struct {
	got telemetry.SeriesQuery
	err error
}

func (f *fakeSeries) Series(_ context.Context, q telemetry.SeriesQuery) (telemetry.Series, error) {
	f.got = q
	return telemetry.Series{Window: q.Window, Step: 60, Buckets: []time.Time{}, Counts: map[string][]int{}}, f.err
}

func consoleHandler(t *testing.T, store *fakeConsole, series SeriesReader) http.Handler {
	t.Helper()
	srv, err := New(&fakeStore{}, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if series != nil {
		srv.EnableConsoleSeries(series)
	}
	mux := http.NewServeMux()
	srv.consoleReadRoutes(mux, store)
	return mux
}

func TestConsoleRoutesPassScopeAndRefuseBadQueries(t *testing.T) {
	store := &fakeConsole{}
	h := consoleHandler(t, store, nil)
	cases := []struct {
		path string
		want int
		got  string
	}{
		{"/v1/orgs/o1/summary", 200, "summary|tok|o1|"},
		{"/v1/orgs/o1/summary?app=voice", 200, "summary|tok|o1|voice"},
		{"/v1/orgs/o1/sessions?state=live&cursor=abc", 200, "sessions|o1||live|abc"},
		{"/v1/orgs/o1/sessions?state=bogus", 400, "sessions|o1||bogus|"},
		{"/v1/orgs/o1/sessions/abc", 404, "session|o1||abc"},
		{"/v1/orgs/o1/workers?app=voice", 200, "workers|o1|voice"},
		{"/v1/orgs/o1/workers/w-9", 200, "worker|o1||w-9"},
		{"/v1/orgs/o1/costs", 200, "costs|o1||24h"},
		{"/v1/orgs/o1/costs?app=voice&window=7d", 200, "costs|o1|voice|7d"},
		{"/v1/orgs/o1/costs?window=2h", 400, "costs|o1||2h"},
		{"/v1/orgs/o1/cold-start?app=voice", 200, "coldstart|o1|voice|24h"},
		{"/v1/orgs/o1/cold-start?window=7d", 200, "coldstart|o1||7d"},
		{"/v1/orgs/o1/cold-start?window=nope", 400, "coldstart|o1||nope"},
		{"/v1/orgs/o1/costs/budget?app=voice", 200, "budget|o1|voice"},
		{"/v1/orgs/o1/activity?before=13", 200, "activity|o1||xxx"},
		// Refused before the store is asked.
		{"/v1/orgs/o1/summary?app=Bad_Name", 400, ""},
		{"/v1/orgs/o1/summary?app=a&app=b", 400, ""},
		{"/v1/orgs/o1/summary?org=o2", 400, ""},
		{"/v1/orgs/o1/sessions?state=live&limit=1000", 400, ""},
		{"/v1/orgs/o1/activity?before=-1", 400, ""},
		{"/v1/orgs/o1/activity?before=x", 400, ""},
		{"/v1/orgs/o1/series?revision=../x", 400, ""},
	}
	for _, c := range cases {
		store.got = nil
		code, _, raw := call(t, h, http.MethodGet, c.path, "tok", nil)
		if code != c.want {
			t.Errorf("GET %s: %d, want %d: %s", c.path, code, c.want, raw)
		}
		if got := strings.Join(store.got, ","); got != c.got {
			t.Errorf("GET %s reached the store as %q, want %q", c.path, got, c.got)
		}
	}
}

func TestConsoleSeriesAuthorizesFirstAndUsesTheScopedApp(t *testing.T) {
	// Unauthorized callers learn nothing about the time-series store.
	denied := &fakeConsole{scopeErr: appdir.ErrForbidden}
	if code, _, raw := call(t, consoleHandler(t, denied, nil), http.MethodGet, "/v1/orgs/o1/series", "tok", nil); code != http.StatusForbidden {
		t.Fatalf("forbidden caller got %d: %s", code, raw)
	}
	// Authorized, but no time-series store configured: 503, never a fabricated empty chart.
	store := &fakeConsole{scoped: "voice"}
	if code, _, _ := call(t, consoleHandler(t, store, nil), http.MethodGet, "/v1/orgs/o1/series", "tok", nil); code != http.StatusServiceUnavailable {
		t.Fatalf("no store: %d", code)
	}
	series := &fakeSeries{}
	h := consoleHandler(t, store, series)
	code, env, raw := call(t, h, http.MethodGet, "/v1/orgs/o1/series?window=24h&revision=rev_ab12", "tok", nil)
	if code != http.StatusOK || series.got.App != "voice" || series.got.Org != "o1" || series.got.Window != "24h" || series.got.Revision != "rev_ab12" {
		t.Fatalf("series %d %+v %s", code, series.got, raw)
	}
	if env.Data == nil {
		t.Fatal("series body empty")
	}
	if code, _, _ := call(t, h, http.MethodGet, "/v1/orgs/o1/series?window=30d", "tok", nil); code != http.StatusBadRequest {
		t.Fatalf("bad window: %d", code)
	}
	// The store failing is 503 with a fixed message (its error is logged, not returned).
	series.err = errors.New("clickhouse: HTTP 500 (code 241): memory limit, query SELECT secret")
	code, _, raw = call(t, h, http.MethodGet, "/v1/orgs/o1/series", "tok", nil)
	if code != http.StatusServiceUnavailable || strings.Contains(raw, "secret") || strings.Contains(raw, "clickhouse") {
		t.Fatalf("store failure %d: %s", code, raw)
	}
}

func TestConsoleCostBudgetWriteRefusesBadBodies(t *testing.T) {
	store := &fakeConsole{}
	h := consoleHandler(t, store, nil)
	code, env, raw := call(t, h, http.MethodPut, "/v1/orgs/o1/costs/budget?app=voice", "tok",
		map[string]any{"limit_micros": 4_500_000, "alert_percent": 80})
	if code != http.StatusOK || env.Data == nil {
		t.Fatalf("set budget %d: %s", code, raw)
	}
	if got := strings.Join(store.got, ","); got != "setbudget|o1|voice|4500000|80" {
		t.Fatalf("store saw %q", got)
	}
	for _, body := range []any{
		map[string]any{"limit_micros": 4_500_000},
		map[string]any{"limit_micros": 4_500_000, "alert_percent": 80, "extra": 1},
		map[string]any{"limit_micros": "lots", "alert_percent": 80},
	} {
		if code, _, _ := call(t, h, http.MethodPut, "/v1/orgs/o1/costs/budget", "tok", body); code != http.StatusBadRequest {
			t.Fatalf("body %v accepted: %d", body, code)
		}
	}
	denied := &fakeConsole{scopeErr: appdir.ErrForbidden}
	if code, _, _ := call(t, consoleHandler(t, denied, nil), http.MethodPut, "/v1/orgs/o1/costs/budget", "tok",
		map[string]any{"limit_micros": 1, "alert_percent": 80}); code != http.StatusForbidden {
		t.Fatalf("forbidden set %d", code)
	}
}

func TestPgConsoleRoutesServeRealOrganizations(t *testing.T) {
	ctx := t.Context()
	store := pilotTestStore(t)
	const m = "../../infra/migrations/"
	if err := store.Migrate(ctx, m+"0010_app_organizations.sql", m+"0019_app_organization_archive.sql", m+"0021_app_service_key_rotation_audit.sql",
		m+"0022_app_service_key_permissions.sql", m+"0011_app_deployment_revisions.sql", m+"0074_org_app_delete.sql", m+"0075_service_key_creator.sql", m+"0076_org_registry_limit.sql", m+"0077_app_incarnations.sql", m+"0024_app_revision_image_identity.sql",
		m+"0012_local_rollout_workers.sql", m+"0017_app_session_grants.sql", m+"0108_realtime_grants.sql", m+"0027_app_artifact_preparation.sql", m+"0103_artifact_preparation_attempts.sql", m+"0104_allocation_weight_progress.sql", m+"0031_allocation_intent.sql",
		m+"0034_org_fleet_limits.sql", m+"0059_event_outbox.sql", m+"0060_console_reads.sql", m+"0061_event_stream.sql", m+"0062_app_log_batches.sql", m+"0064_session_measures.sql", m+"0065_cost_attribution.sql"); err != nil {
		t.Fatal(err)
	}
	server, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
		t.Fatal(err)
	}
	h := server.Handler()
	newOrg := func(name string) (string, string) {
		t.Helper()
		owner, _, err := store.IssueLocalIdentity(ctx, name, name+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		org, err := store.CreateOrganization(ctx, owner, name)
		if err != nil {
			t.Fatal(err)
		}
		return owner, org.ID
	}
	ownerA, orgA := newOrg("console-first")
	ownerB, _ := newOrg("console-second")
	for _, path := range []string{"summary", "sessions", "workers", "activity", "costs", "costs/budget", "cold-start"} {
		if code, _, raw := call(t, h, http.MethodGet, "/v1/orgs/"+orgA+"/"+path, ownerA, nil); code != http.StatusOK {
			t.Fatalf("owner GET %s: %d %s", path, code, raw)
		}
		if code, _, _ := call(t, h, http.MethodGet, "/v1/orgs/"+orgA+"/"+path, ownerB, nil); code != http.StatusNotFound {
			t.Fatalf("other owner GET %s: %d", path, code)
		}
		if code, _, _ := call(t, h, http.MethodGet, "/v1/orgs/"+orgA+"/"+path, "", nil); code != http.StatusUnauthorized {
			t.Fatalf("anonymous GET %s: %d", path, code)
		}
	}
	if code, _, _ := call(t, h, http.MethodGet, "/v1/orgs/"+orgA+"/series", ownerA, nil); code != http.StatusServiceUnavailable {
		t.Fatalf("series without ClickHouse: %d", code)
	}
}
