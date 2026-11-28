package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

// TestPgConnectThroughARealGateway runs `sema-app connect` with no flags in a project against
// the real API (session grants on PostgreSQL) and a real durable gateway proxying to a live
// WebSocket app, then checks the session was admitted once and settled.
func TestPgConnectThroughARealGateway(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to run connect through a real gateway")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	schema := fmt.Sprintf("connect_cli_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE") }()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	migrations := strings.Split(defaultAppMigrations, ",")
	for i, path := range migrations {
		migrations[i] = filepath.Join("../..", path)
	}
	if err := store.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "connect-owner", "connect-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "connect")
	if err != nil {
		t.Fatal(err)
	}
	api, err := appapi.New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	apiServer := httptest.NewServer(api.Handler())
	defer apiServer.Close()

	// The app: a WebSocket echo that must never see the platform grant.
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the grant reached the app")
		}
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for {
			kind, data, err := c.Read(r.Context())
			if err != nil || c.Write(r.Context(), kind, append([]byte("echo: "), data...)) != nil {
				return
			}
		}
	}))
	defer upstream.Close()

	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	const app = "connect-echo"
	spec["name"], spec["recycle"] = app, "reuse"
	specRaw, _ := json.Marshal(spec)
	digestSpec, err := appdir.ParseLocalOrgSpec(app, specRaw)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := digestSpec.Digest()
	if _, err := store.DeployOrgApp(ctx, owner, org.ID, app, specRaw, digest, nil); err != nil {
		t.Fatal(err)
	}
	host, portText, _ := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	port, _ := strconv.Atoi(portText)
	agent, err := store.Join(ctx, appdir.KindAgent, "connect-agent", upstream.URL, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dir := appdir.LocalRolloutDirectory{Store: store, App: app}
	_, replica, ok, err := dir.ClaimSlot(ctx, agent, appdir.SlotClaim{ReplicaID: "connect-replica", Host: host, Port: port})
	if err != nil || !ok {
		t.Fatalf("claim: %t %v", ok, err)
	}
	if err := dir.Transition(ctx, agent, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
		t.Fatal(err)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "connect-gateway", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	gatewayServer := httptest.NewServer(proxy)
	defer gatewayServer.Close()

	project := t.TempDir()
	if err := os.WriteFile(filepath.Join(project, "app.json"), specRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(project)
	t.Setenv("SEMA_API_URL", apiServer.URL)
	t.Setenv("SEMA_API_KEY", owner)
	t.Setenv("SEMA_ORG", org.ID)
	t.Setenv("SEMA_GATEWAY_URL", gatewayServer.URL)
	var out bytes.Buffer
	if err := runConnect([]string{"--message", "ping", "--timeout", "15s"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "echo: ping\n" {
		t.Fatalf("connect printed %q", out.String())
	}
	out.Reset()
	if err := runConnect([]string{"--output", "json", "--timeout", "15s"}, &out); err != nil {
		t.Fatal(err)
	}
	var result connectResult
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.App != app || result.FirstOutput <= 0 || len(result.SessionID) != 32 {
		t.Fatalf("json result %s (%v)", out.Bytes(), err)
	}
	// Each connect created one 5-minute app session key and revoked it on the way out.
	var keys, live int
	if err := conn.QueryRow(ctx, "SELECT count(*), count(*) FILTER (WHERE revoked_at IS NULL) FROM "+schema+".app_org_service_keys WHERE name='sema-app-connect'").Scan(&keys, &live); err != nil {
		t.Fatal(err)
	}
	if keys != 2 || live != 0 {
		t.Fatalf("connect session keys: %d created, %d still live", keys, live)
	}
	// Both sessions were admitted once each and settle as ended.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var ended int
		if err := conn.QueryRow(ctx, "SELECT count(*) FROM "+schema+".app_sessions WHERE app=$1 AND state='ended'", app).Scan(&ended); err != nil {
			t.Fatal(err)
		}
		if ended == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of 2 sessions settled", ended)
		}
		time.Sleep(100 * time.Millisecond)
	}
}
