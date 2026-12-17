package appapi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

func TestSessionGrantGatewayFixture(t *testing.T) {
	id := os.Getenv("SEMA_GRANT_FIXTURE_ID")
	if id == "" {
		t.Skip("subprocess fixture")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store, err := appdir.Open(ctx, os.Getenv("SEMA_GRANT_FIXTURE_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: store, ID: id, Address: listener.Addr().String(), TTL: 10 * time.Second, Tick: 100 * time.Millisecond,
		QueueTimeout: 450 * time.Millisecond, SessionGrants: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = authority.Run(ctx) }()
	fmt.Println(listener.Addr().String())
	if err := http.Serve(listener, proxy); err != nil {
		t.Fatal(err)
	}
}

func startGrantGateway(t *testing.T, ctx context.Context, dsn, id string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSessionGrantGatewayFixture$")
	cmd.Env = append(os.Environ(), "SEMA_GRANT_FIXTURE_ID="+id, "SEMA_GRANT_FIXTURE_DSN="+dsn)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	addr, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || !strings.HasPrefix(addr, "127.0.0.1:") {
		t.Fatalf("gateway %s failed to start: %q (%v)", id, addr, err)
	}
	return "ws://" + strings.TrimSpace(addr)
}

func TestPgScopedSessionGrantsAcrossGateways(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), migrations+"0010_app_organizations.sql", migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql", migrations+"0022_app_service_key_permissions.sql",
		migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0024_app_revision_image_identity.sql", migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql", migrations+"0025_local_startup_reports.sql",
		migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql",
		migrations+"0042_org_queue_limits.sql", migrations+"0052_session_timing.sql"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableLocalOrganizations(bytes.Repeat([]byte{23}, 32)); err != nil {
		t.Fatal(err)
	}
	handler := s.Handler()
	object := func(method, path, token string, body any, want int) map[string]any {
		t.Helper()
		code, result, raw := call(t, handler, method, path, token, body)
		if code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, code, want, raw)
		}
		value, _ := result.Data.(map[string]any)
		return value
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || strings.Contains(r.Header.Get("Sec-WebSocket-Protocol"), "sema-grant.") ||
			strings.Contains(r.URL.RawQuery, "sg_") {
			t.Error("grant leaked to upstream")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Query().Get("fail") == "1" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{"echo"}})
		if err != nil {
			return
		}
		defer func() { _ = conn.CloseNow() }()
		for {
			kind, data, err := conn.Read(r.Context())
			if r.URL.Path == "/candidate" {
				data = append([]byte("candidate:"), data...)
			}
			if err != nil || conn.Write(r.Context(), kind, data) != nil {
				return
			}
		}
	}))
	defer upstream.Close()
	host, portText, err := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		t.Fatal(err)
	}
	agent, err := store.Join(ctx, appdir.KindAgent, "grant-agent", upstream.URL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	claimReplica := func(app, id string) {
		t.Helper()
		dir := appdir.LocalRolloutDirectory{Store: store, App: app}
		_, replica, ok, err := dir.ClaimSlot(ctx, agent, appdir.SlotClaim{ReplicaID: id, Host: host, Port: port})
		if err != nil || !ok {
			t.Fatalf("claim %s: %t %v", app, ok, err)
		}
		if err := dir.Transition(ctx, agent, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
	}
	setup := func(app string) (owner, root string) {
		t.Helper()
		owner, _, err := store.IssueLocalIdentity(ctx, app, app+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		org, err := store.CreateOrganization(ctx, owner, app)
		if err != nil {
			t.Fatal(err)
		}
		root = "/v1/orgs/" + org.ID
		var spec map[string]any
		if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
			t.Fatal(err)
		}
		spec["name"], spec["recycle"] = app, "reuse"
		object(http.MethodPut, root+"/apps/"+app, owner, map[string]any{"spec": spec}, http.StatusOK)
		claimReplica(app, app+"-replica")
		return owner, root
	}
	owner, root := setup("grant-echo")
	foreignOwner, foreign := setup("foreign-echo")
	const app = "grant-echo"
	appPath := root + "/apps/" + app
	grantPath := appPath + "/session-grants"
	newIssuer := func() map[string]any {
		t.Helper()
		return object(http.MethodPost, root+"/keys", owner,
			map[string]any{"name": "session backend", "scopes": []string{"sessions:mint"}, "app": app}, http.StatusCreated)
	}
	key := newIssuer()
	issuer := key["token"].(string)
	object(http.MethodPost, root+"/keys", owner, map[string]any{"name": "unbound", "scopes": []string{"sessions:mint"}}, http.StatusBadRequest)
	object(http.MethodPost, grantPath, owner, map[string]any{}, http.StatusForbidden)
	object(http.MethodPost, foreign+"/apps/foreign-echo/session-grants", issuer, map[string]any{}, http.StatusNotFound)
	mint := func(token string) string {
		t.Helper()
		return object(http.MethodPost, grantPath, token, map[string]int{"max_duration_s": 15}, http.StatusCreated)["token"].(string)
	}
	gateways := []string{startGrantGateway(t, ctx, dsn, "grant-a"), startGrantGateway(t, ctx, dsn, "grant-b")}
	path := "/v1/apps/" + app + "/sessions"
	type outcome struct {
		conn   *websocket.Conn
		id     string
		status int
		err    error
	}
	dial := func(gateway, suffix string, header http.Header, protocols ...string) outcome {
		c, res, err := websocket.Dial(ctx, gateway+suffix, &websocket.DialOptions{HTTPHeader: header, Subprotocols: protocols})
		o := outcome{conn: c, err: err}
		if res != nil {
			o.status, o.id = res.StatusCode, res.Header.Get("X-Semaphore-Session-ID")
			if res.Body != nil {
				_ = res.Body.Close()
			}
		}
		return o
	}
	bearer := func(token string) http.Header { return http.Header{"Authorization": {"Bearer " + token}} }
	expect := func(o outcome, want int) {
		t.Helper()
		if o.status != want || (o.conn == nil) == (want == http.StatusSwitchingProtocols) {
			if o.conn != nil {
				_ = o.conn.CloseNow()
			}
			t.Fatalf("WebSocket status %d, want %d: %v", o.status, want, o.err)
		}
	}
	awaitCount := func(sql string, want int) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Second)
		for {
			var got int
			if err := db.QueryRow(ctx, sql).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: got %d, want %d", sql, got, want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	echo := func(conn *websocket.Conn, want string) {
		t.Helper()
		if err := conn.Write(ctx, websocket.MessageBinary, []byte("echo")); err != nil {
			t.Fatal(err)
		}
		if kind, data, err := conn.Read(ctx); err != nil || kind != websocket.MessageBinary || string(data) != want {
			t.Fatalf("echo: %v %q %v, want %q", kind, data, err, want)
		}
	}

	grant := mint(issuer)
	expect(dial(gateways[0], "/v1/apps/foreign-echo/sessions", bearer(grant)), http.StatusUnauthorized)
	expect(dial(gateways[0], path, http.Header{"Origin": {"https://foreign.test"}}, "sema-grant."+grant), http.StatusForbidden)
	expect(dial(gateways[0], path, bearer(grant), "sema-grant."+grant), http.StatusBadRequest)
	expect(dial(gateways[0], path+"?token="+url.QueryEscape(grant), bearer(grant)), http.StatusBadRequest)
	bad, err := http.NewRequestWithContext(ctx, http.MethodGet, "http"+strings.TrimPrefix(gateways[0], "ws")+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	bad.Header = bearer(grant)
	bad.Header.Set("Connection", "Upgrade")
	bad.Header.Set("Upgrade", "websocket")
	bad.Header.Set("Sec-WebSocket-Version", "13")
	bad.Header.Set("Sec-WebSocket-Key", "malformed")
	res, err := http.DefaultClient.Do(bad)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("malformed upgrade status: %d", res.StatusCode)
	}
	awaitCount("SELECT count(*) FROM app_sessions", 0)
	awaitCount("SELECT count(*) FROM app_waiters", 0)

	start := make(chan struct{})
	results := make(chan outcome, 2)
	for _, addr := range gateways {
		go func() {
			<-start
			origin := http.Header{"Origin": {"http" + strings.TrimPrefix(addr, "ws")}}
			results <- dial(addr, path, origin, "sema-grant."+grant, "echo")
		}()
	}
	close(start)
	first, second := <-results, <-results
	if first.conn == nil {
		first, second = second, first
	}
	expect(first, http.StatusSwitchingProtocols)
	defer func() { _ = first.conn.CloseNow() }()
	expect(second, http.StatusUnauthorized)
	if first.conn.Subprotocol() != "echo" || first.id == "" {
		t.Fatal("app subprotocol or session ID was lost")
	}
	echo(first.conn, "echo")
	awaitCount("SELECT count(*) FROM app_sessions WHERE state='connected' AND org_revision_id IS NOT NULL", 1)
	awaitCount("SELECT coalesce(sum(held),0)::int FROM app_replicas", 1)

	reusable := mint(issuer)
	limitsPath := "/v1/operator/orgs/" + strings.TrimPrefix(root, "/v1/orgs/") + "/session-limits"
	object(http.MethodPut, limitsPath, owner, map[string]any{"max_held": 1}, http.StatusUnauthorized)
	for _, scope := range []string{"", app} {
		object(http.MethodPut, limitsPath, admin, map[string]any{"app": scope, "max_held": 1}, http.StatusOK)
		expect(dial(gateways[0], path, bearer(reusable)), http.StatusTooManyRequests)
		awaitCount("SELECT count(*) FROM app_waiters", 0)
		object(http.MethodPut, limitsPath, admin, map[string]any{"app": scope, "max_held": 0}, http.StatusOK)
	}
	expect(dial(gateways[0], path, bearer(reusable)), http.StatusServiceUnavailable)
	revokingKey := newIssuer()
	revoked := mint(revokingKey["token"].(string))
	go func() { results <- dial(gateways[1], path, bearer(revoked)) }()
	awaitCount("SELECT count(*) FROM app_waiters", 1)
	object(http.MethodDelete, root+"/keys/"+revokingKey["id"].(string), owner, nil, http.StatusOK)
	expect(<-results, http.StatusUnauthorized)
	awaitCount("SELECT count(*) FROM app_waiters", 0)
	object(http.MethodPut, limitsPath, owner, map[string]int{"max_queued": 1}, http.StatusUnauthorized)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_queued": -1}, http.StatusBadRequest)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_queued": 1}, http.StatusOK)
	go func() { results <- dial(gateways[1], path, bearer(reusable)) }()
	awaitCount("SELECT count(*) FROM app_waiters", 1)
	expect(dial(gateways[0], path, bearer(mint(issuer))), http.StatusTooManyRequests)
	awaitCount("SELECT count(*) FROM app_waiters", 1)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_queued": 0}, http.StatusOK)
	object(http.MethodPost, appPath+"/pause", owner, nil, http.StatusOK)
	expect(<-results, http.StatusServiceUnavailable)
	object(http.MethodPost, appPath+"/resume", owner, nil, http.StatusOK)
	if err := first.conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	awaitCount("SELECT count(*) FROM app_usage", 1)
	exerciseSettledSessionTiming(t, ctx, store, db, handler, first.id, owner, foreignOwner, root, foreign, app, issuer)
	next := dial(gateways[1], path, bearer(reusable))
	expect(next, http.StatusSwitchingProtocols)
	defer func() { _ = next.conn.CloseNow() }()

	var spec map[string]any
	if err := json.Unmarshal(echoSpec(t), &spec); err != nil {
		t.Fatal(err)
	}
	spec["name"], spec["recycle"], spec["path"] = app, "reuse", "/candidate"
	body, err := json.Marshal(map[string]any{"spec": spec})
	if err != nil {
		t.Fatal(err)
	}
	stage := httptest.NewRequest(http.MethodPost, appPath+"/deployments", bytes.NewReader(body))
	stage.Header.Set("Authorization", "Bearer "+owner)
	stage.Header.Set("Idempotency-Key", "grant-candidate")
	stageReply := httptest.NewRecorder()
	handler.ServeHTTP(stageReply, stage)
	var staged struct {
		Data appdir.OrgDeployment `json:"data"`
	}
	if err := json.Unmarshal(stageReply.Body.Bytes(), &staged); err != nil || stageReply.Code != http.StatusAccepted || staged.Data.ID == "" {
		t.Fatalf("staging candidate: %d %s (%v)", stageReply.Code, stageReply.Body, err)
	}
	claimReplica(app, "candidate")
	promoted := mint(issuer)
	go func() { results <- dial(gateways[0], path, bearer(promoted)) }()
	awaitCount("SELECT count(*) FROM app_waiters", 1)
	object(http.MethodPost, appPath+"/deployments/"+staged.Data.ID+"/promote", owner, nil, http.StatusOK)
	candidate := <-results
	expect(candidate, http.StatusSwitchingProtocols)
	defer func() { _ = candidate.conn.CloseNow() }()
	echo(next.conn, "echo")
	echo(candidate.conn, "candidate:echo")
	var oldReplica, newReplica, newRevision string
	if err := db.QueryRow(ctx, `
SELECT (SELECT replica_id FROM app_sessions WHERE session_id=$1),
       replica_id, org_revision_id FROM app_sessions WHERE session_id=$2`, next.id, candidate.id).
		Scan(&oldReplica, &newReplica, &newRevision); err != nil || oldReplica != app+"-replica" ||
		newReplica != "candidate" || newRevision != staged.Data.RevisionID {
		t.Fatalf("promotion: old=%s new=%s revision=%s want=%s err=%v", oldReplica, newReplica, newRevision, staged.Data.RevisionID, err)
	}
	_ = next.conn.Close(websocket.StatusNormalClosure, "")
	_ = candidate.conn.Close(websocket.StatusNormalClosure, "")
	awaitCount("SELECT count(*) FROM app_usage", 3)

	// Completed sessions under reuse leave the same generation ready.
	awaitCount("SELECT count(*) FROM app_replicas WHERE replica_id='candidate' AND state='ready' AND generation=1 AND held=0", 1)
	assertDrainAndRecycle := func(generation int64) {
		t.Helper()
		awaitCount("SELECT count(*) FROM app_replicas WHERE replica_id='candidate' AND state='draining' AND held=0", 1)
		probe := mint(issuer)
		expect(dial(gateways[1], path, bearer(probe)), http.StatusServiceUnavailable)
		dir := appdir.LocalRolloutDirectory{Store: store, App: app}
		for _, step := range [][2]string{{appdir.StateDraining, appdir.StateRecycling}, {appdir.StateRecycling, appdir.StateReady}} {
			if err := dir.Transition(ctx, agent, "candidate", step[0], step[1]); err != nil {
				t.Fatal(err)
			}
		}
		var current int64
		if err := db.QueryRow(ctx, "SELECT generation FROM app_replicas WHERE replica_id='candidate'").Scan(&current); err != nil || current != generation {
			t.Fatalf("recycled generation=%d want=%d err=%v", current, generation, err)
		}
	}
	failed := mint(issuer)
	expect(dial(gateways[0], path+"?fail=1", bearer(failed)), http.StatusBadGateway)
	expect(dial(gateways[1], path, bearer(failed)), http.StatusUnauthorized)
	awaitCount("SELECT count(*) FROM app_sessions WHERE state='ended' AND started_at IS NULL", 1)
	assertDrainAndRecycle(2)

	// The recorder cannot hijack the client connection. The upstream handshake
	// has already happened, so the claim must still be consumed and settled.
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: store, ID: "grant-client-failure", TTL: time.Minute, SessionGrants: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	attachFailure := mint(issuer)
	request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx)
	request.Header = bearer(attachFailure)
	request.Header.Set("Connection", "Upgrade")
	request.Header.Set("Upgrade", "websocket")
	request.Header.Set("Sec-WebSocket-Version", "13")
	request.Header.Set("Sec-WebSocket-Key", "MDEyMzQ1Njc4OWFiY2RlZg==")
	response := httptest.NewRecorder()
	proxy.ServeHTTP(response, request)
	if response.Code != http.StatusNotImplemented {
		t.Fatalf("failed client handshake: got %d", response.Code)
	}
	expect(dial(gateways[0], path, bearer(attachFailure)), http.StatusUnauthorized)
	awaitCount("SELECT count(*) FROM app_sessions WHERE state='ended' AND started_at IS NULL", 2)
	assertDrainAndRecycle(3)

	expired := mint(issuer)
	if _, err := db.Exec(ctx, "UPDATE app_session_grants SET expires_at=now()-interval '1 second' WHERE session_id IS NULL"); err != nil {
		t.Fatal(err)
	}
	expect(dial(gateways[1], path, bearer(expired)), http.StatusUnauthorized)
	awaitCount("SELECT count(*) FROM app_waiters", 0)
	awaitCount("SELECT coalesce(sum(held),0)::int FROM app_replicas", 0)
	awaitCount("SELECT count(*) FROM app_usage", 3)

	object(http.MethodPut, limitsPath, owner, map[string]int{"max_duration_s": 1}, http.StatusUnauthorized)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_duration_s": 86401}, http.StatusBadRequest)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_held": 1}, http.StatusOK)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_duration_s": 5}, http.StatusOK)
	holder := dial(gateways[0], path, bearer(mint(issuer)))
	expect(holder, http.StatusSwitchingProtocols)
	defer func() { _ = holder.conn.CloseNow() }()
	queuedGrant := mint(issuer)
	expect(dial(gateways[1], path, bearer(queuedGrant)), http.StatusTooManyRequests)
	awaitCount("SELECT count(*) FROM app_waiters", 0)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_held": 0}, http.StatusOK)
	go func() { results <- dial(gateways[1], path, bearer(queuedGrant)) }()
	awaitCount("SELECT count(*) FROM app_waiters", 1)
	object(http.MethodPut, limitsPath, admin, map[string]any{"app": app, "max_duration_s": 1}, http.StatusOK)
	if err := holder.conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		t.Fatal(err)
	}
	limited := <-results
	expect(limited, http.StatusSwitchingProtocols)
	defer func() { _ = limited.conn.CloseNow() }()
	echo(limited.conn, "candidate:echo")
	readCtx, stopReading := context.WithTimeout(ctx, 3*time.Second)
	_, _, readErr := limited.conn.Read(readCtx)
	stopReading()
	if readErr == nil || errors.Is(readErr, context.DeadlineExceeded) {
		t.Fatalf("operator duration policy did not close queued connection: %v", readErr)
	}
	awaitCount("SELECT count(*) FROM app_usage WHERE reason='max_duration'", 1)
	awaitCount("SELECT coalesce(sum(held),0)::int FROM app_replicas", 0)
	awaitCount("SELECT count(*) FROM app_waiters", 0)
	awaitCount("SELECT count(*) FROM app_usage", 5)
	object(http.MethodPut, limitsPath, admin, map[string]any{"app": app, "max_duration_s": 0}, http.StatusOK)
	object(http.MethodPut, limitsPath, admin, map[string]int{"max_duration_s": 0}, http.StatusOK)
	awaitCount("SELECT count(*) FROM app_org_session_limits", 0)

	// The control API may be served separately from the gateway that owns the session.
	// Revoking its app-scoped issuer, or having an ID, never gives permission to kill it.
	endKey := object(http.MethodPost, root+"/keys", owner, map[string]any{
		"name": "session supervisor", "scopes": []string{"sessions:end"}, "app": app,
	}, http.StatusCreated)["token"].(string)
	object(http.MethodPost, root+"/keys", owner, map[string]any{
		"name": "unbound", "scopes": []string{"sessions:end"},
	}, http.StatusBadRequest)
	object(http.MethodPost, grantPath, endKey, map[string]any{}, http.StatusForbidden)
	if err := store.Migrate(ctx, migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0022_app_service_key_permissions.sql", migrations+"0048_org_session_end.sql"); err != nil {
		t.Fatalf("replay migrations with a session end key: %v", err)
	}
	active, activeID, err := sessionclient.DialWebSocket(ctx, gateways[1]+path, mint(issuer))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = active.CloseNow() }()
	endSuffix := "/sessions/" + activeID + "/end"
	endPath := appPath + endSuffix
	object(http.MethodPost, endPath, issuer, nil, http.StatusForbidden)
	object(http.MethodPost, endPath, foreignOwner, nil, http.StatusNotFound)
	object(http.MethodPost, foreign+"/apps/foreign-echo"+endSuffix, endKey, nil, http.StatusNotFound)
	object(http.MethodPost, root+"/apps/foreign-echo"+endSuffix, endKey, nil, http.StatusNotFound)
	echo(active, "candidate:echo")

	var requested map[string]any
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		api := httptest.NewServer(handler)
		defer api.Close()
		cmd := exec.CommandContext(ctx, binary, "session", "end", "--org", strings.TrimPrefix(root, "/v1/orgs/"),
			"--app", app, "--session", activeID, "--output", "json")
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+api.URL, "SEMA_API_KEY="+endKey)
		var receipt struct {
			Data map[string]any `json:"data"`
		}
		if out, err := cmd.Output(); err != nil || json.Unmarshal(out, &receipt) != nil {
			t.Fatalf("compiled session end failed: %v", err)
		}
		requested = receipt.Data
	} else {
		requested = object(http.MethodPost, endPath, endKey, nil, http.StatusAccepted)
	}
	if requested["phase"] != "ending" || requested["session_id"] != activeID || requested["requested_at"] == nil {
		t.Fatalf("end request: %v", requested)
	}
	closing, done := context.WithTimeout(ctx, 3*time.Second)
	_, _, readErr = active.Read(closing)
	done()
	var ended websocket.CloseError
	if !errors.As(readErr, &ended) || ended.Code != websocket.StatusNormalClosure || ended.Reason != appcontrol.EndedByOrg {
		t.Fatalf("session did not receive organization close: %v", readErr)
	}
	if state, reason := sessionclient.CloseOutcome(readErr); state != sessionclient.Disconnected || reason != appcontrol.EndedByOrg {
		t.Fatalf("reference client reported %s/%s", state, reason)
	}
	awaitCount("SELECT count(*) FROM app_usage WHERE reason='ended_by_org'", 1)
	finished := object(http.MethodPost, endPath, owner, nil, http.StatusOK)
	if finished["phase"] != "ended" || finished["end_reason"] != appcontrol.EndedByOrg || finished["requested_at"] != requested["requested_at"] {
		t.Fatalf("end retry: %v", finished)
	}
	awaitCount("SELECT count(*) FROM app_org_audit WHERE action='session.end_requested'", 1)
	awaitCount("SELECT coalesce(sum(held),0)::int FROM app_replicas", 0)
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		org := strings.TrimPrefix(root, "/v1/orgs/")
		reader, err := store.IssueOrgAppReadKey(ctx, owner, org, app, "load usage reader", []string{appdir.OrgReadUsage}, 600)
		if err != nil {
			t.Fatal(err)
		}
		testCompiledWebSocketLoad(t, ctx, handler, binary, gateways[1]+path, org, app, issuer, reader.Token)
	}

	if _, err := store.Sweep(ctx); err != nil && !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
