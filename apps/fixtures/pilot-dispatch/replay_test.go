package main

import (
	"bytes"
	"context"
	"crypto/sha256"

	"encoding/json"
	"fmt"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func fixtureCatalog(t *testing.T) catalog {
	t.Helper()
	tones, err := readCatalog("catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	return tones
}

// The short trace is only for loopback checks. The separate pilot trace leaves time for recycle.
func loopbackTrace() trace {
	return trace{MaxLatenessMS: 100, Offers: []offer{
		{ID: "warm", Route: "east", WaitMS: 4000, HoldMS: 1700, Direct: "served", Managed: "served"},
		{ID: "short", AtMS: 500, Route: "west", WaitMS: 1200, Direct: "refused", Managed: "refused"},
		{ID: "cancel", AtMS: 650, Route: "east", WaitMS: 4000, CancelAfter: 300, Direct: "refused", Managed: "cancelled"},
		{ID: "patient", AtMS: 900, Route: "west", WaitMS: 6000, Direct: "refused", Managed: "served"},
	}}
}

func TestDirectDispatchReplay(t *testing.T) {
	tones := fixtureCatalog(t)
	upstream := httptest.NewServer(dispatchHandler(tones, "v1", "direct"))
	defer upstream.Close()
	dial := directDial("ws" + strings.TrimPrefix(upstream.URL, "http") + "/call")
	result := replay(t.Context(), tones, loopbackTrace(), "direct-test", "direct", "v1", dial)
	if !result.Pass {
		t.Fatalf("direct replay failed: %+v", result.Offers)
	}
	if got := result.Offers[0]; len(got.Turns) != 2 || got.Turns[1].ValidatedFrames != replyFrames ||
		got.OfferToAudioMS == nil || got.Generation != "direct" {
		t.Fatalf("direct receipt did not prove streamed dialogue: %+v", got)
	}
	if tones.matches("east_dispatched", make([]byte, frameBytes)) ||
		tones.matches("west_dispatched", tones.tones["east_dispatched"]) ||
		tones.matches("east_dispatched", tones.tones["east_dispatched"][:2]) {
		t.Fatal("PCM oracle accepted silence, the wrong route or a partial frame")
	}
}

func TestPgDispatchReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	store, db := openDispatchStore(t, ctx)

	tones := fixtureCatalog(t)
	upstream := httptest.NewServer(dispatchHandler(tones, "v1", "local-worker"))
	defer upstream.Close()
	spec, err := appspec.Load("app.json")
	if err != nil {
		t.Fatal(err)
	}
	host, port, err := net.SplitHostPort(strings.TrimPrefix(upstream.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	spec.Port, err = strconv.Atoi(port)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a ready loopback replica. Restart and hosted readiness are live pilot checks.
	spec.Recycle = "reuse"
	owner, _, err := store.IssueLocalIdentity(ctx, "pilot-dispatch", "pilot-dispatch@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "pilot-dispatch")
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
	seedReplica(t, ctx, store, owner, org.ID, spec, host, upstream.URL)
	key, err := store.IssueOrgAppSessionKey(ctx, owner, org.ID, spec.Name, "pilot replay", 120)
	if err != nil {
		t.Fatal(err)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "dispatch-gateway", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close(ctx)
	edge := httptest.NewServer(proxy)
	defer edge.Close()
	endpoint := "ws" + strings.TrimPrefix(edge.URL, "http") + "/v1/apps/" + spec.Name + "/sessions"
	result := replay(ctx, tones, loopbackTrace(), "loopback-test", "managed", "v1",
		managedDial(endpoint, apiServer.URL, org.ID, spec.Name, key.Token))
	if !result.Pass {
		t.Fatalf("managed replay failed: %+v", result.Offers)
	}
	for _, index := range []int{0, 3} {
		id := result.Offers[index].SessionID
		for {
			var settled int
			if err := db.QueryRow(ctx, `SELECT count(*) FROM app_sessions s JOIN app_usage u USING (session_id)
				WHERE s.session_id = $1 AND s.state = 'ended' AND s.replica_id = u.replica_id`, id).Scan(&settled); err != nil {
				t.Fatal(err)
			}
			if settled == 1 {
				break
			}
			if !wait(ctx, 25*time.Millisecond) {
				t.Fatalf("no settled usage for %s", id)
			}
		}
	}
	var sessions, waiters, overlapping int
	if err := db.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM app_sessions),
		(SELECT count(*) FROM app_waiters),
		(SELECT count(*) FROM app_sessions a JOIN app_sessions b ON a.session_id < b.session_id
		AND a.admitted_at < b.ended_at AND b.admitted_at < a.ended_at)`).Scan(&sessions, &waiters, &overlapping); err != nil {
		t.Fatal(err)
	}
	if sessions != 2 || waiters != 0 || overlapping != 0 {
		t.Fatalf("sessions=%d remaining waiters=%d overlapping admissions=%d", sessions, waiters, overlapping)
	}
}

func openDispatchStore(t *testing.T, ctx context.Context) (*appdir.Store, *pgx.Conn) {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG for the disposable PostgreSQL integration")
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	schema := fmt.Sprintf("dispatch_%d", time.Now().UnixNano())
	if _, err := db.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE") })
	if _, err := db.Exec(ctx, "SET search_path TO "+schema); err != nil {
		t.Fatal(err)
	}
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	store, err := appdir.Open(ctx, dsn+separator+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	migrations, err := filepath.Glob("../../../infra/migrations/*.sql")
	if err != nil || len(migrations) < 4 {
		t.Fatalf("find migrations: %v (%d files)", err, len(migrations))
	}
	if err := store.Migrate(ctx, migrations[3:]...); err != nil {
		t.Fatal(err)
	}

	return store, db
}

func seedReplica(t *testing.T, ctx context.Context, store *appdir.Store, owner, org string, spec appspec.Spec, host, upstream string) {
	t.Helper()
	deployDispatch(t, ctx, store, owner, org, spec)

	agent, err := store.Join(ctx, appdir.KindAgent, "dispatch-worker", upstream, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dir := appdir.LocalRolloutDirectory{Store: store, App: spec.Name}
	_, replica, ok, err := dir.ClaimSlot(ctx, agent, appdir.SlotClaim{ReplicaID: "dispatch-replica", Host: host, Port: spec.Port})
	if !ok || err != nil {
		t.Fatalf("claim: ok=%t err=%v", ok, err)
	}
	if err := dir.Transition(ctx, agent, replica.ID, appdir.StateStarting, appdir.StateReady); err != nil {
		t.Fatal(err)
	}
}

func deployDispatch(t *testing.T, ctx context.Context, store *appdir.Store, owner, org string, spec appspec.Spec) appdir.OrgApp {
	t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	app, err := store.DeployOrgApp(ctx, owner, org, spec.Name, raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func newPilotGateway(t *testing.T, ctx context.Context, store *appdir.Store, app string) (string, string) {
	t.Helper()
	api, err := appapi.New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	apiServer := httptest.NewServer(api.Handler())
	t.Cleanup(apiServer.Close)
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: store, ID: "pilot-edge", TTL: time.Minute, Tick: 50 * time.Millisecond, SessionGrants: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: authority, GrantAuthority: authority})
	if err != nil {
		t.Fatal(err)
	}
	edge := httptest.NewServer(proxy)
	t.Cleanup(edge.Close)
	t.Cleanup(func() { _ = proxy.Close(context.Background()) })
	return apiServer.URL, "ws" + strings.TrimPrefix(edge.URL, "http") + "/v1/apps/" + app + "/sessions"
}

func writePilotReceipt(t *testing.T, name string, result receipt) {
	t.Helper()
	if dir := os.Getenv("PILOT_DISPATCH_RECEIPTS"); dir != "" {
		raw, err := json.MarshalIndent(result, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name+".json"), append(raw, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPgPilotDispatchFullOverflowAndRecycle(t *testing.T) {
	binary, image := os.Getenv("PILOT_DISPATCH_NATIVE"), os.Getenv("PILOT_DISPATCH_LOCAL_IMAGE")
	if binary == "" && image == "" {
		t.Skip("set PILOT_DISPATCH_NATIVE or PILOT_DISPATCH_LOCAL_IMAGE to exercise the full local pilot")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 95*time.Second)
	defer cancel()
	store, db := openDispatchStore(t, ctx)
	tones := fixtureCatalog(t)
	workload, digest, err := readTrace("overflow.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := appspec.Load("app.json")
	if err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "pilot-dispatch", "pilot-dispatch@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "pilot-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	if image == "" {
		catalogPath, err := filepath.Abs("catalog.json")
		if err != nil {
			t.Fatal(err)
		}
		spec.Command = []string{binary, "serve", "-catalog", catalogPath, "-listen", fmt.Sprintf("127.0.0.1:%d", port)}
	}
	deployDispatch(t, ctx, store, owner, org.ID, spec)
	key, err := store.IssueOrgAppSessionKey(ctx, owner, org.ID, spec.Name, "pilot replay", 120)
	if err != nil {
		t.Fatal(err)
	}
	workerCtx, stopWorker := context.WithCancel(ctx)
	done := make(chan error, 1)
	dir := appdir.LocalRolloutDirectory{Store: store, App: spec.Name}
	go func() {
		done <- appdir.RunAgent(workerCtx, appdir.AgentConfig{
			Directory: dir, ID: "pilot-local-agent", Address: "127.0.0.1",
			TTL: 4 * time.Second, Tick: 40 * time.Millisecond,
			Slots: []appdir.Slot{{}}, SlotPort: func(int) int { return port },
			Reap: func(context.Context) (int, error) { return 0, nil },
			NewReplica: func(_ context.Context, _ int, spec appspec.Spec) (appcontrol.ManagedReplica, error) {
				return agent.NewAppReplica(spec, agent.AppReplicaOptions{
					HostPort: port, DevCommand: image == "", LocalImage: image,
					Labels: map[string]string{"sema.pilot-dispatch": "local-e2e"},
				})
			},
		})
	}()
	defer func() {
		stopWorker()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("agent exit: %v", err)
			}
		case <-time.After(7 * time.Second):
			t.Error("agent did not stop")
		}
	}()
	readyBy := time.Now().Add(35 * time.Second)
	for {
		status, err := store.Status(ctx, spec.Name)
		if err == nil && status.Replicas[appdir.StateReady] == 1 {
			break
		}
		if time.Now().After(readyBy) || !wait(ctx, 20*time.Millisecond) {
			t.Fatalf("worker did not reach readiness: %+v (%v)", status.Replicas, err)
		}
	}
	api, endpoint := newPilotGateway(t, ctx, store, spec.Name)
	result := replay(ctx, tones, workload, digest, "managed", "v1", managedDial(endpoint, api, org.ID, spec.Name, key.Token))
	writePilotReceipt(t, "managed-overflow", result)
	if !result.Pass || result.Metrics.PeakConnected != 1 {
		for _, row := range result.Offers {
			if row.Outcome != row.Expected {
				t.Logf("%s: observed %s / expected %s, refusal %s", row.ID, row.Outcome, row.Expected, row.Refusal)
			}
		}
		t.Fatalf("managed full replay failed: %+v", result.Metrics)
	}
	seen := make(map[string]bool)
	for _, row := range result.Offers {
		if row.Outcome == "served" {
			if seen[row.Generation] {
				t.Fatalf("managed recycle reused process identity on %s", row.ID)
			}
			seen[row.Generation] = true
		}
	}
	if len(seen) != 3 {
		t.Fatalf("expected three fresh generations, got %d", len(seen))
	}
	checkDispatchLedger(t, ctx, db, spec.Name, 3)
}

func checkDispatchLedger(t *testing.T, ctx context.Context, db *pgx.Conn, app string, want int) {
	t.Helper()
	for {
		var sessions, settled, waiters, overlapping int
		if err := db.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM app_sessions WHERE app=$1),
			(SELECT count(*) FROM app_sessions s JOIN app_usage u USING (session_id)
			 WHERE s.app=$1 AND s.state='ended' AND s.replica_id=u.replica_id),
			(SELECT count(*) FROM app_waiters WHERE app=$1),
			(SELECT count(*) FROM app_sessions a JOIN app_sessions b ON a.session_id<b.session_id
			 AND a.replica_id=b.replica_id AND a.admitted_at<b.ended_at AND b.admitted_at<a.ended_at
			 WHERE a.app=$1 AND b.app=$1)`, app).Scan(&sessions, &settled, &waiters, &overlapping); err != nil {
			t.Fatal(err)
		}
		if sessions == want && settled == want && waiters == 0 && overlapping == 0 {
			return
		}
		if sessions > want || overlapping != 0 || !wait(ctx, 30*time.Millisecond) {
			t.Fatalf("%s: sessions=%d settled=%d waiters=%d overlapping=%d", app, sessions, settled, waiters, overlapping)
		}
	}
}

func TestPgPilotDispatchConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	store, db := openDispatchStore(t, ctx)
	tones := fixtureCatalog(t)
	owner, _, err := store.IssueLocalIdentity(ctx, "pilot-concurrency", "pilot-concurrency@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "pilot-concurrency")
	if err != nil {
		t.Fatal(err)
	}
	for _, width := range []int{1, 2, 4, 8} {
		t.Run(fmt.Sprintf("%d-slots", width), func(t *testing.T) {
			spec, err := appspec.Load("app.json")
			if err != nil {
				t.Fatal(err)
			}
			spec.Name = fmt.Sprintf("dispatch-%d", width)
			spec.Recycle = "reuse"
			spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = width, width
			app := deployDispatch(t, ctx, store, owner, org.ID, spec)
			var direct []dialCall
			for slot := range width {
				id := fmt.Sprintf("%s-slot-%d", spec.Name, slot)
				worker := httptest.NewServer(dispatchHandler(tones, "v1", id))
				t.Cleanup(worker.Close)
				m, err := store.Join(ctx, appdir.KindAgent, id, worker.URL, time.Minute)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := db.Exec(ctx, `
INSERT INTO app_replicas (replica_id, app, spec_sha256, agent_id, agent_epoch, endpoint, capacity,
 restart_after_session, state, org_revision_id, org_start_phase)
VALUES ($1,$2,$3,$4,$5,$6,1,false,'starting',$7,'spec')`,
					id, spec.Name, app.SpecSHA256, m.ID, m.Epoch, worker.URL+spec.Path, app.ActiveRevision); err != nil {
					t.Fatal(err)
				}
				if err := store.Transition(ctx, m, id, appdir.StateStarting, appdir.StateReady); err != nil {
					t.Fatal(err)
				}
				direct = append(direct, directDial("ws"+strings.TrimPrefix(worker.URL, "http")+spec.Path))
			}
			key, err := store.IssueOrgAppSessionKey(ctx, owner, org.ID, spec.Name, "pilot sweep", 120)
			if err != nil {
				t.Fatal(err)
			}
			api, edge := newPilotGateway(t, ctx, store, spec.Name)
			work := fixedCohort(width, 2)
			raw, err := json.Marshal(work)
			if err != nil {
				t.Fatal(err)
			}
			digest := fmt.Sprintf("%x", sha256.Sum256(raw))
			for _, arm := range []struct {
				name  string
				dials []dialCall
			}{{"direct", direct}, {"managed", []dialCall{managedDial(edge, api, org.ID, spec.Name, key.Token)}}} {
				out := replay(ctx, tones, work, digest, arm.name, "v1", arm.dials...)
				writePilotReceipt(t, fmt.Sprintf("%s-concurrency-%d", arm.name, width), out)
				m := out.Metrics
				t.Logf("%s: served=%d/%d connected=%d replying=%d offer-p95=%.1f ms turn-p95=%.1f ms",
					arm.name, m.Outcomes["served"], m.Offers, m.PeakConnected, m.PeakReplyStreams, p95(m.OfferToAudioMS), p95(m.TurnToAudioMS))
				if !out.Pass || m.PeakReplyStreams != width {
					t.Fatalf("concurrency cohort did not qualify: %+v", m)
				}
			}
			checkDispatchLedger(t, ctx, db, spec.Name, len(work.Offers))
		})
	}
}

func p95(d *distribution) float64 {
	if d == nil {
		return -1
	}
	return d.P95
}
