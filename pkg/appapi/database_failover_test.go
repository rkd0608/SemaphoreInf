package appapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // fixture inspects real promoted-primary lineage

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

// TestPgDockerDatabaseFailover promotes a physical synchronous standby while a
// compiled worker serves an admitted session. Its proxy resets old connections;
// hosted DNS, long lease-expiring outages and Linux blackholes are separate gates.
func TestPgDockerDatabaseFailover(t *testing.T) {
	binary, evidence := os.Getenv("SEMA_TEST_APP_BINARY"), os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR")
	if binary == "" || evidence == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" || os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" || os.Getenv("SEMA_TEST_PG_BIN") == "" {
		t.Skip("requires the prepared CPU PostgreSQL wrapper")
	}
	for _, mode := range []string{"dial", "link"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
			pair := newFailoverPair(t, ctx, mode, evidence)
			primaryBefore := databaseSnapshot(t, ctx, pair.Primary)
			standbyBefore := databaseSnapshot(t, ctx, pair.Standby)
			var addresses []string
			var listener net.Listener
			if mode == "link" {
				var err error
				listener, err = net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = listener.Close() }()
				addresses = []string{listener.Addr().String()}
			}
			f := newHostedArtifactFixture(t, ctx, addresses...)
			spec, proof := preparedEchoSpec(t, []byte("database failover"))
			spec.Recycle = "reuse"
			artifact := f.uploadArtifact(spec.Name, *spec.Artifacts, []byte("database failover"))
			var deployed appdir.OrgApp
			f.request("PUT", "/v1/orgs/"+f.org.ID+"/apps/"+spec.Name, f.writer.Token, map[string]any{"spec": spec, "image_proof": proof, "artifact_id": artifact.ID}, &deployed, 200)
			certPEM, keyPEM := (&preparedReadinessCheck{t: t, authority: f.ingressAuthority}).gatewayPEM()
			credential, err := ingress.NewGatewayClient(f.ingressCA, certPEM, keyPEM)
			if err != nil {
				t.Fatal(err)
			}
			defer credential.Close()
			if mode == "link" {
				cert, err := tls.X509KeyPair(certPEM, keyPEM)
				if err != nil {
					t.Fatal(err)
				}
				roots := x509.NewCertPool()
				if !roots.AppendCertsFromPEM(f.ingressCA) {
					t.Fatal("invalid fixture CA")
				}
				links, err := workerlink.NewGateway(workerlink.GatewayConfig{Certificate: cert, Roots: roots, Live: func(ctx context.Context, identity string) error {
					allocation, epoch, ok := ingress.ParseWorkerIdentity(identity)
					if !ok {
						return errors.New("invalid worker identity")
					}
					return f.store.PreparedWorkerEpochLive(ctx, allocation, epoch)
				}})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = links.Close() }()
				go func() { _ = links.Serve(listener) }()
				credential.UseLinks(links.Dial)
			}
			api := httptest.NewServer(f.server.Handler())
			defer api.Close()
			job := f.prepareWithCompiledJob(binary, api.URL, spec.Name, deployed.ActiveRevision)
			provider := newLocalProcessProvider(t, ctx, binary, api.URL)
			provider.linkMode = mode == "link"
			allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: f.store, Provider: provider, Cluster: "dbfail-" + mode, ID: "dbfail-controller-" + mode, TTL: 10 * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			db, err := pgx.Connect(ctx, f.dsn)
			if err != nil {
				t.Fatal(err)
			}
			gw := startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
			defer gw.close()
			issuer, err := f.store.IssueOrgAppSessionKey(ctx, f.owner, f.org.ID, spec.Name, "database failover", 600)
			if err != nil {
				t.Fatal(err)
			}
			r := &realFleet{t: t, ctx: ctx, f: f, db: db, provider: provider, alloc: allocator, app: spec.Name, gw: gw, issuer: issuer.Token, cfg: appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 1, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute}}
			defer func() { _ = r.db.Close(context.Background()) }()
			r.scale(appdir.ScaleReport{Allocated: 1})
			allocation := r.allocation(deployed.ActiveRevision)
			replica, generation := r.waitServing(allocation, 0)
			workerBefore, err := f.store.PreparedWorkerStatus(ctx, allocation)
			if err != nil {
				t.Fatal(err)
			}
			conn, id := r.session("before-primary-loss", allocation, deployed.ActiveRevision, replica, generation)
			defer conn.CloseNow()
			before := r.controllerSessionSnapshot(id)
			epochsBefore := r.failoverMemberEpochs()
			grant, err := f.store.IssueSessionGrant(ctx, issuer.Token, f.org.ID, spec.Name, 30)
			if err != nil {
				t.Fatal(err)
			}
			for _, sql := range []string{`CREATE TABLE failover_marker(value text)`, `INSERT INTO failover_marker VALUES('committed-before-failover')`} {
				if _, err := db.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			var barrier, syncCommit, syncState string
			if err := db.QueryRow(ctx, `SELECT pg_current_wal_flush_lsn()::text,current_setting('synchronous_commit'),(SELECT sync_state FROM pg_stat_replication WHERE application_name='p28_standby')`).Scan(&barrier, &syncCommit, &syncState); err != nil {
				t.Fatal(err)
			}
			standby, err := pgx.Connect(ctx, pair.Standby.dsn())
			if err != nil {
				t.Fatal(err)
			}
			var replay string
			var replayed bool
			replayDeadline := time.Now().Add(5 * time.Second)
			for {
				if err := standby.QueryRow(ctx, `SELECT pg_last_wal_replay_lsn()::text,pg_last_wal_replay_lsn()>=$1::pg_lsn`, barrier).Scan(&replay, &replayed); err != nil {
					t.Fatal(err)
				}
				if replayed {
					break
				}
				if time.Now().After(replayDeadline) {
					t.Fatal("synchronous standby lacks committed barrier")
				}
				time.Sleep(20 * time.Millisecond)
			}
			_ = standby.Close(ctx)
			requested := time.Now()
			pair.Proxy.switchTo("")
			pair.command(ctx, "pg_ctl", "-D", pair.Primary.Dir, "-m", "immediate", "-t", "15", "-w", "stop")
			requireEcho(t, ctx, conn, "while-primary-unavailable")
			attempt, stop := context.WithTimeout(ctx, 750*time.Millisecond)
			denied, response, admitErr := websocket.Dial(attempt, "ws://"+gw.addr+"/v1/apps/"+spec.Name+"/sessions", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + grant.Token}}})
			stop()
			status := 0
			if response != nil {
				status = response.StatusCode
				if response.Body != nil {
					_ = response.Body.Close()
				}
			}
			if denied != nil {
				_ = denied.CloseNow()
			}
			if admitErr == nil || denied != nil || status == http.StatusSwitchingProtocols {
				t.Fatal("admitted a session without its database authority")
			}
			pair.command(ctx, "pg_ctl", "-D", pair.Standby.Dir, "-t", "15", "-w", "promote")
			primaryAfter := databaseSnapshot(t, ctx, pair.Standby)
			pair.Proxy.switchTo(pair.Standby.address())
			available := time.Now()
			if available.Sub(requested) >= 5*time.Second {
				t.Fatal("selected short failover exceeded the worker's five-second lease")
			}
			_ = r.db.Close(ctx)
			r.db, err = pgx.Connect(ctx, f.dsn)
			if err != nil {
				t.Fatal(err)
			}
			var marker string
			if err := r.db.QueryRow(ctx, `SELECT value FROM failover_marker`).Scan(&marker); err != nil || marker != "committed-before-failover" {
				t.Fatalf("lost committed marker: %q %v", marker, err)
			}
			deadline := time.Now().Add(3 * time.Second)
			for {
				if _, err = f.store.PreparedWorkerStatus(ctx, allocation); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("existing API pool did not recover: %v", err)
				}
				time.Sleep(20 * time.Millisecond)
			}
			requireEcho(t, ctx, conn, "after-standby-promotion")
			after := r.controllerSessionSnapshot(id)
			epochsAfter := r.failoverMemberEpochs()
			if before != after || epochsBefore != epochsAfter {
				t.Fatalf("short failover changed live ownership:\n%s\n%s\nepochs %s -> %s", before, after, epochsBefore, epochsAfter)
			}
			r.endSession(conn, id)
			usage := r.faultUsage(id, "closed")
			next, nextID := r.session("new-session-on-promoted-primary", allocation, deployed.ActiveRevision, replica, generation)
			r.endSession(next, nextID)
			nextUsage := r.faultUsage(nextID, "closed")
			for range 3 {
				if _, err := f.store.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := allocator.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if r.faultUsage(id) != usage || r.faultUsage(nextID) != nextUsage {
				t.Fatal("database failover duplicated or changed usage")
			}
			f.request("POST", "/v1/operator/allocations/"+allocation+"/release", admin, nil, nil, 202)
			r.scaleUntilReleased(appdir.ScaleReport{ReleasedOperator: 1})
			r.requireConfirmedStop(allocation, "confirmed")
			var release string
			if err := r.db.QueryRow(ctx, `SELECT jsonb_build_object('allocation_id',allocation_id,'state',state,'inner_cleanup',inner_cleanup,'controller_id',controller_id,'controller_epoch',controller_epoch,'release_reason',release_reason)::text FROM app_allocations WHERE allocation_id=$1`, allocation).Scan(&release); err != nil {
				t.Fatal(err)
			}
			writeFaultJSON(t, filepath.Join(evidence, "database-failover-"+mode+".json"), map[string]any{
				"mode": mode, "organization": f.org.ID, "app": spec.Name, "app_id": deployed.AppID, "revision_id": deployed.ActiveRevision, "spec_sha256": deployed.SpecSHA256, "artifact_id": job.ArtifactSHA256, "image": spec.Image,
				"allocation_id": allocation, "replica_id": replica, "generation": generation, "worker": workerBefore,
				"primary_before": primaryBefore, "standby_before": standbyBefore, "primary_after": primaryAfter,
				"endpoint": pair.Proxy.listener.Addr().String(), "barrier_lsn": barrier, "standby_replay_lsn": replay,
				"synchronous_commit": syncCommit, "sync_state": syncState, "requested_at": requested, "available_at": available, "during_admission_status": status,
				"live_before": json.RawMessage(before), "live_after": json.RawMessage(after), "epochs_before": json.RawMessage(epochsBefore), "epochs_after": json.RawMessage(epochsAfter),
				"session": json.RawMessage(usage), "new_session": json.RawMessage(nextUsage), "marker": marker, "release": json.RawMessage(release), "settlement_rechecks": 3})
		})
	}
}

func (r *realFleet) failoverMemberEpochs() string {
	r.t.Helper()
	var raw string
	if err := r.db.QueryRow(r.ctx, `SELECT jsonb_object_agg(member_id,epoch)::text FROM app_members`).Scan(&raw); err != nil {
		r.t.Fatal(err)
	}
	return raw
}
