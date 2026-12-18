package appapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // integration tests inspect durable directory rows directly

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func pilotTestStore(t *testing.T) *appdir.Store {
	t.Helper()
	store, _ := pilotTestStoreWithDSN(t)
	return store
}

func pilotTestStoreWithDSN(t *testing.T) (*appdir.Store, string) {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to run the tenant session and reporting check")
	}
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("appapi_%d", time.Now().UnixNano())
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// A primary transition invalidates the original direct connection. Cleanup
		// reconnects through the same endpoint, just as a fresh client would.
		_ = conn.Close(ctx)
		cleanup, err := pgx.Connect(ctx, dsn)
		if err != nil {
			t.Errorf("connect for schema cleanup: %v", err)
			return
		}
		defer func() { _ = cleanup.Close(ctx) }()
		if _, err := cleanup.Exec(ctx, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	if _, err := conn.Exec(t.Context(), "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	scopedDSN := dsn + sep + "search_path=" + schema
	store, err := appdir.Open(t.Context(), scopedDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(),
		migrations+"0004_app_directory.sql",
		migrations+"0005_app_registry.sql",
		migrations+"0006_app_allocations.sql",
		migrations+"0007_agent_tokens.sql",
		migrations+"0008_app_waiters.sql", "../../infra/migrations/0054_fair_waiters.sql",
		migrations+"0009_allocation_endpoint.sql",
		migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql",
		migrations+"0031_allocation_intent.sql",
		migrations+"0032_allocation_children.sql",
		migrations+"0033_worker_stop_receipts.sql",
		migrations+"0034_org_fleet_limits.sql",
		migrations+"0043_org_staged_deployment_limits.sql",
		migrations+"0044_org_gpu_type_limits.sql",
		migrations+"0046_app_fleet_budgets.sql",
		migrations+"0047_operator_worker_release.sql",
		migrations+"0037_webrtc_attachments.sql",
		migrations+"0048_org_session_end.sql",
		migrations+"0049_resident_session_detach.sql",
		migrations+"0050_resident_webrtc_relays.sql",
	); err != nil {
		t.Fatal(err)
	}
	if mode := os.Getenv("SEMA_TEST_ADMISSION_MODE"); mode != "" {
		if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0011_app_deployment_revisions.sql", migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql", migrations+"0042_org_queue_limits.sql", migrations+"0097_function_admission.sql"); err != nil {
			t.Fatal(err)
		}
		if err := store.SetAdmissionMode(mode); err != nil {
			t.Fatal(err)
		}
	}
	return store, scopedDSN
}

func TestPgTenantSessionAndReportingIsolation(t *testing.T) {
	store := pilotTestStore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	api, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := api.Handler()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		kind, payload, err := c.Read(r.Context())
		if err == nil && c.Write(r.Context(), kind, payload) == nil {
			_, _, _ = c.Read(r.Context())
		}
	}))
	defer upstream.Close()

	agent, err := store.Join(ctx, appdir.KindAgent, "pilot-agent", upstream.URL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: store, ID: "pilot-gateway", Address: "localhost", TTL: time.Minute,
		QueueTimeout: 100 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: authority, Authenticator: authority, CleanupTimeout: time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	finished := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.ServeHTTP(w, r)
		finished <- struct{}{}
	}))
	defer server.Close()
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 5*time.Second)
		defer stop()
		if err := proxy.Close(cleanup); err != nil {
			t.Errorf("close gateway: %v", err)
		}
	}()
	waitForRelease := func() {
		t.Helper()
		select {
		case <-finished:
		case <-ctx.Done():
			t.Fatal("gateway handler did not finish")
		}
	}

	apps := []string{"echo", "other-echo"}
	keys := []string{tenantKey(t, handler, "first"), tenantKey(t, handler, "second")}
	for i, app := range apps {
		var spec map[string]any
		if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
			t.Fatal(err)
		}
		spec["name"] = app
		code, env, body := call(t, handler, http.MethodPut, "/v1/apps/"+app, keys[i], map[string]any{"spec": spec})
		if code != http.StatusOK {
			t.Fatalf("deploy %s: %d %s", app, code, body)
		}
		replica := appdir.Replica{
			ID: app + "-replica", App: app, SpecSHA256: env.Data.(map[string]any)["spec_sha256"].(string),
			Endpoint: upstream.URL + "/echo", Capacity: 1,
		}
		if err := store.AddReplica(ctx, agent, replica, true); err != nil {
			t.Fatal(err)
		}
		if err := store.Transition(ctx, agent, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
	}

	dial := func(app, key string) (*websocket.Conn, *http.Response, error) {
		url := "ws" + strings.TrimPrefix(server.URL, "http") + "/v1/apps/" + app + "/sessions"
		return websocket.Dial(ctx, url, &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + key}},
		})
	}
	refused := func(app, key string, want int) {
		t.Helper()
		c, response, err := dial(app, key)
		if c != nil {
			_ = c.CloseNow()
		}
		if response != nil {
			defer func() { _ = response.Body.Close() }()
		}
		if err == nil || response == nil || response.StatusCode != want ||
			response.Header.Get("X-Semaphore-Session-ID") != "" {
			t.Fatalf("%s: expected denial %d without a session ID, got %v (%v)", app, want, response, err)
		}
		waitForRelease()
	}
	refused(apps[0], keys[1], http.StatusNotFound)
	refused(apps[1], keys[0], http.StatusNotFound)

	var ids []string
	for i, app := range apps {
		c, response, err := dial(app, keys[i])
		if err != nil {
			t.Fatalf("open %s: %v", app, err)
		}
		defer func() { _ = c.CloseNow() }()
		id := response.Header.Get("X-Semaphore-Session-ID")
		if id == "" {
			t.Fatalf("%s: missing session ID", app)
		}
		ids = append(ids, id)
		refused(app, keys[i], http.StatusServiceUnavailable)
		if err := c.Write(ctx, websocket.MessageBinary, []byte(app)); err != nil {
			t.Fatal(err)
		}
		if kind, payload, err := c.Read(ctx); err != nil || kind != websocket.MessageBinary || string(payload) != app {
			t.Fatalf("%s: echo %q, kind %v, error %v", app, payload, kind, err)
		}
		if err := c.Close(websocket.StatusNormalClosure, ""); err != nil {
			t.Fatal(err)
		}
		waitForRelease()
	}

	for i, key := range keys {
		app := apps[i]
		for _, path := range []string{"/v1/usage/sessions", "/v1/usage/sessions?app=" + app} {
			code, _, body := call(t, handler, http.MethodGet, path, key, nil)
			var report struct{ Data []appdir.UsageSession }
			if code != http.StatusOK || json.Unmarshal([]byte(body), &report) != nil ||
				len(report.Data) != 1 || report.Data[0].SessionID != ids[i] ||
				report.Data[0].App != app || report.Data[0].Reason != "closed" {
				t.Fatalf("%s usage for %s: %d %s", path, app, code, body)
			}
		}
		code, _, body := call(t, handler, http.MethodGet, "/v1/usage/sessions?app="+apps[1-i], key, nil)
		var foreign struct{ Data []appdir.UsageSession }
		if code != http.StatusOK || json.Unmarshal([]byte(body), &foreign) != nil || len(foreign.Data) != 0 {
			t.Fatalf("foreign usage for %s: %d %s", app, code, body)
		}
		code, _, body = call(t, handler, http.MethodGet, "/v1/usage", key, nil)
		var totals struct{ Data []appdir.UsageTotal }
		if code != http.StatusOK || json.Unmarshal([]byte(body), &totals) != nil || len(totals.Data) != 1 ||
			totals.Data[0].App != app || totals.Data[0].Sessions != 1 {
			t.Fatalf("usage totals for %s: %d %s", app, code, body)
		}
	}
	const allocations = "/v1/operator/allocations?cluster=pilot"
	if code, _, _ := call(t, handler, http.MethodGet, allocations, keys[0], nil); code != http.StatusUnauthorized {
		t.Fatalf("tenant access to operator allocations: %d", code)
	}
	if code, _, body := call(t, handler, http.MethodGet, allocations, admin, nil); code != http.StatusOK {
		t.Fatalf("operator allocation query: %d %s", code, body)
	}
	// The integrity read is operator-only too: it counts sessions across every tenant.
	const integrity = "/v1/operator/integrity"
	if code, _, _ := call(t, handler, http.MethodGet, integrity, keys[0], nil); code != http.StatusUnauthorized {
		t.Fatalf("tenant access to operator integrity: %d", code)
	}
	code, _, body := call(t, handler, http.MethodGet, integrity, admin, nil)
	var settled struct{ Data appdir.PlatformIntegrity }
	if code != http.StatusOK || json.Unmarshal([]byte(body), &settled) != nil || settled.Data != (appdir.PlatformIntegrity{}) {
		t.Fatalf("operator integrity after settled sessions: %d %s", code, body)
	}
	// Statement statistics are operator-only: query shapes describe every tenant's traffic.
	const statements = "/v1/operator/database/statements"
	for _, path := range []string{statements, statements + "/reset"} {
		method := map[bool]string{true: http.MethodPost, false: http.MethodGet}[strings.HasSuffix(path, "/reset")]
		if code, _, _ := call(t, handler, method, path, keys[0], nil); code != http.StatusUnauthorized {
			t.Fatalf("tenant access to %s: %d", path, code)
		}
		// Either the extension answers, or the read says it is not loaded: never a 500.
		if code, _, body := call(t, handler, method, path, admin, nil); code != http.StatusOK && code != http.StatusConflict {
			t.Fatalf("operator %s: %d %s", path, code, body)
		}
	}
}
