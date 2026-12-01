package appapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // integration fixture inspects durable fault settlement

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

// Gateway coverage includes orderly restart and subprocess SIGKILL. Worker loss is SIGKILL;
// fixture-owned Docker cleanup models the provider removing the lost machine afterwards.
// Neither case promises restoration of the interrupted black-box session.
func TestPgDockerWorkerPathFaults(t *testing.T) {
	binary, evidence := os.Getenv("SEMA_TEST_APP_BINARY"), os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR")
	if binary == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" || os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" || evidence == "" {
		t.Skip("requires the prepared CPU rehearsal")
	}
	for _, mode := range []string{"dial", "link"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
			defer cancel()
			var listener net.Listener
			var addresses []string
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
			spec, proof := preparedEchoSpec(t, []byte("worker path faults"))
			spec.Recycle = "reuse"
			artifact := f.uploadArtifact(spec.Name, *spec.Artifacts, []byte("worker path faults"))
			var deployed appdir.OrgApp
			f.request("PUT", "/v1/orgs/"+f.org.ID+"/apps/"+spec.Name, f.writer.Token,
				map[string]any{"spec": spec, "image_proof": proof, "artifact_id": artifact.ID}, &deployed, 200)
			certPEM, keyPEM := (&preparedReadinessCheck{t: t, authority: f.ingressAuthority}).gatewayPEM()
			var credential *ingress.GatewayClient
			var links *workerlink.Gateway
			startIngress := func() {
				t.Helper()
				var err error
				credential, err = ingress.NewGatewayClient(f.ingressCA, certPEM, keyPEM)
				if err != nil {
					t.Fatal(err)
				}
				if mode != "link" {
					return
				}
				cert, err := tls.X509KeyPair(certPEM, keyPEM)
				if err != nil {
					t.Fatal(err)
				}
				roots := x509.NewCertPool()
				if !roots.AppendCertsFromPEM(f.ingressCA) {
					t.Fatal("invalid ingress CA")
				}
				links, err = workerlink.NewGateway(workerlink.GatewayConfig{Certificate: cert, Roots: roots,
					Live: func(ctx context.Context, identity string) error {
						allocation, epoch, ok := ingress.ParseWorkerIdentity(identity)
						if !ok {
							return errors.New("invalid worker identity")
						}
						return f.store.PreparedWorkerEpochLive(ctx, allocation, epoch)
					}})
				if err != nil {
					t.Fatal(err)
				}
				currentLinks, currentListener := links, listener
				go func() { _ = currentLinks.Serve(currentListener) }()
				credential.UseLinks(links.Dial)
			}
			startIngress()
			defer func() {
				credential.Close()
				if links != nil {
					_ = links.Close()
				}
			}()
			api := httptest.NewServer(f.server.Handler())
			defer api.Close()
			job := f.prepareWithCompiledJob(binary, api.URL, spec.Name, deployed.ActiveRevision)
			provider := newLocalProcessProvider(t, ctx, binary, api.URL)
			provider.linkMode = mode == "link"
			allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: f.store, Provider: provider,
				Cluster: "fault-" + mode, ID: "fault-controller-" + mode, TTL: 10 * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			db, err := pgx.Connect(ctx, f.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
			gw := startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
			defer func() { gw.close() }()
			r := &realFleet{t: t, ctx: ctx, f: f, db: db, provider: provider, alloc: allocator, app: spec.Name, gw: gw,
				cfg: appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 1, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute}}
			issuer, err := f.store.IssueOrgAppSessionKey(ctx, f.owner, f.org.ID, spec.Name, "worker path faults", 600)
			if err != nil {
				t.Fatal(err)
			}
			r.issuer = issuer.Token
			r.scale(appdir.ScaleReport{Allocated: 1})
			allocation := r.allocation(deployed.ActiveRevision)
			replica, generation := r.waitServing(allocation, 0)
			workerBefore, err := f.store.PreparedWorkerStatus(ctx, allocation)
			if err != nil {
				t.Fatal(err)
			}
			if workerBefore.AgentEpoch == nil {
				t.Fatal("worker lacks its live epoch")
			}
			conn, restartID := r.session("before-restart", allocation, deployed.ActiveRevision, replica, generation)
			var epochBefore, epochAfter int64
			if err := db.QueryRow(ctx, `SELECT gateway_epoch FROM app_sessions WHERE session_id=$1`, restartID).Scan(&epochBefore); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			gw.close()
			faultDisconnected(t, ctx, conn, websocket.StatusGoingAway)
			r.waitSessionSettlement(restartID)
			restartUsage := r.faultUsage(restartID, "gateway_shutdown")
			credential.Close()
			if links != nil {
				if err := links.Close(); err != nil {
					t.Fatal(err)
				}
				listener, err = net.Listen("tcp", addresses[0])
				if err != nil {
					t.Fatal(err)
				}
			}
			startIngress()
			gw = startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
			r.gw = gw
			// Wait for the worker's own reconnect loop, without replacing its epoch/generation.
			if links != nil {
				identity := ingress.WorkerIdentity(allocation, *workerBefore.AgentEpoch)
				deadline := time.Now().Add(30 * time.Second)
				for !links.Has(identity) {
					if time.Now().After(deadline) {
						t.Fatal("worker did not reconnect after gateway restart")
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
			conn, recoveredID := r.session("after-restart", allocation, deployed.ActiveRevision, replica, generation)
			if err := db.QueryRow(ctx, `SELECT gateway_epoch FROM app_sessions WHERE session_id=$1`, recoveredID).Scan(&epochAfter); err != nil || epochAfter <= epochBefore {
				t.Fatalf("gateway epoch failed to advance: %d -> %d: %v", epochBefore, epochAfter, err)
			}
			restartSeconds := time.Since(started).Seconds()
			r.endSession(conn, recoveredID)
			recoveredUsage := r.faultUsage(recoveredID, "closed")

			// Move the idle gateway to an isolated process, then kill that exact
			// process during a verified session. No shutdown/Leave runs there.
			gw.close()
			credential.Close()
			var linkAddress string
			if links != nil {
				if err := links.Close(); err != nil {
					t.Fatal(err)
				}
				linkAddress = addresses[0]
			}
			processGateway, killGateway, crashPID := startFaultGatewayProcess(t, ctx, faultGatewayConfig{
				DSN: f.dsn, LinkAddress: linkAddress, CA: f.ingressCA, Cert: certPEM, Key: keyPEM,
				WorkerIdentity: ingress.WorkerIdentity(allocation, *workerBefore.AgentEpoch),
			}, evidence)
			r.gw = processGateway
			conn, crashID := r.session("before-gateway-sigkill", allocation, deployed.ActiveRevision, replica, generation)
			var crashEpoch, crashRecoveryEpoch int64
			if err := db.QueryRow(ctx, `SELECT gateway_epoch FROM app_sessions WHERE session_id=$1`, crashID).Scan(&crashEpoch); err != nil || crashEpoch <= epochAfter {
				t.Fatalf("subprocess gateway epoch: %d: %v", crashEpoch, err)
			}
			started = time.Now()
			killGateway()
			// A killed native socket has no WebSocket close frame (-1).
			faultDisconnected(t, ctx, conn, -1)
			var stateBeforeRejoin string
			var crashRenewedAt time.Time
			if err := db.QueryRow(ctx, `SELECT s.state,m.renewed_at FROM app_sessions s JOIN app_members m ON m.member_id=s.gateway_id WHERE s.session_id=$1`, crashID).Scan(&stateBeforeRejoin, &crashRenewedAt); err != nil || stateBeforeRejoin != "connected" {
				t.Fatalf("abrupt gateway unexpectedly settled before rejoin: %s: %v", stateBeforeRejoin, err)
			}
			if mode == "link" {
				listener, err = net.Listen("tcp", addresses[0])
				if err != nil {
					t.Fatal(err)
				}
			}
			startIngress()
			gw = startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
			r.gw = gw
			r.waitSessionSettlement(crashID)
			crashUsage := r.faultUsage(crashID, "gateway_lost")
			var billingBound bool
			if err := db.QueryRow(ctx, `SELECT ended_at=GREATEST(started_at,$2::timestamptz) FROM app_sessions WHERE session_id=$1`, crashID, crashRenewedAt).Scan(&billingBound); err != nil || !billingBound {
				t.Fatalf("gateway loss billed beyond its last confirmed renewal: %v", err)
			}
			if links != nil {
				deadline := time.Now().Add(30 * time.Second)
				for !links.Has(ingress.WorkerIdentity(allocation, *workerBefore.AgentEpoch)) {
					if time.Now().After(deadline) {
						t.Fatal("worker did not reconnect after gateway SIGKILL")
					}
					time.Sleep(50 * time.Millisecond)
				}
			}
			recycledReplica, recycledGeneration := r.waitServing(allocation, generation)
			if recycledReplica != replica || recycledGeneration != generation+1 {
				t.Fatalf("gateway loss did not recycle the exact replica: %s/%d", recycledReplica, recycledGeneration)
			}
			recycledWorker, err := f.store.PreparedWorkerStatus(ctx, allocation)
			if err != nil {
				t.Fatal(err)
			}
			conn, crashRecoveredID := r.session("after-gateway-sigkill", allocation, deployed.ActiveRevision, replica, recycledGeneration)
			if err := db.QueryRow(ctx, `SELECT gateway_epoch FROM app_sessions WHERE session_id=$1`, crashRecoveredID).Scan(&crashRecoveryEpoch); err != nil || crashRecoveryEpoch <= crashEpoch {
				t.Fatalf("crashed gateway epoch failed to advance: %d -> %d: %v", crashEpoch, crashRecoveryEpoch, err)
			}
			crashSeconds := time.Since(started).Seconds()
			controller := r.restartFaultController(conn, crashRecoveredID, allocation, mode, evidence)
			allocator = r.alloc
			r.endSession(conn, crashRecoveredID)
			crashRecoveredUsage := r.faultUsage(crashRecoveredID, "closed")

			conn, killedID := r.session("before-worker-loss", allocation, deployed.ActiveRevision, replica, recycledGeneration)
			worker := provider.worker(allocation)
			started = time.Now()
			if err := worker.cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := worker.waitExit(10 * time.Second); err == nil {
				t.Fatal("SIGKILL worker exited successfully")
			}
			faultDisconnected(t, ctx, conn, 0)
			r.waitSessionSettlement(killedID)
			lostUsage := r.faultUsage(killedID, "upstream_disconnected", "replica_lost")
			// A process kill is not proof of VM/container destruction. Record and remove
			// the exact owned leftovers before letting the provider report terminal.
			leftovers := worker.containers()
			if len(leftovers) == 0 {
				t.Fatal("worker kill did not leave the expected Docker workload")
			}
			worker.removeDockerResources()
			worker.requireNoDockerResources()
			if _, err := allocator.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			var state, cleanup string
			if err := db.QueryRow(ctx, `SELECT state,inner_cleanup FROM app_allocations WHERE allocation_id=$1`, allocation).Scan(&state, &cleanup); err != nil || state != appdir.AllocTerminated || cleanup != "unobserved" {
				t.Fatalf("lost worker settlement %s/%s: %v", state, cleanup, err)
			}
			r.scale(appdir.ScaleReport{Allocated: 1})
			replacement := r.allocation(deployed.ActiveRevision)
			if replacement == allocation {
				t.Fatal("replacement reused a lost allocation")
			}
			replacementReplica, replacementGeneration := r.waitServing(replacement, 0)
			conn, replacementID := r.session("after-worker-loss", replacement, deployed.ActiveRevision, replacementReplica, replacementGeneration)
			lossSeconds := time.Since(started).Seconds()
			r.endSession(conn, replacementID)
			replacementUsage := r.faultUsage(replacementID, "closed")
			// Repeated sweeps and provider reconciliation must preserve every receipt.
			for range 3 {
				if _, err := f.store.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := allocator.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for id, before := range map[string]string{restartID: restartUsage, recoveredID: recoveredUsage, crashID: crashUsage, crashRecoveredID: crashRecoveredUsage, killedID: lostUsage, replacementID: replacementUsage} {
				if after := r.faultUsage(id); after != before {
					t.Fatalf("usage changed after repeated settlement for %s", id)
				}
			}
			workerAfter, err := f.store.PreparedWorkerStatus(ctx, replacement)
			if err != nil {
				t.Fatal(err)
			}
			result := map[string]any{"mode": mode, "organization": f.org.ID, "app": spec.Name, "app_id": deployed.AppID,
				"revision_id": deployed.ActiveRevision, "artifact_id": job.ArtifactSHA256, "image": spec.Image, "spec_sha256": deployed.SpecSHA256,
				"allocation_id": allocation, "replica_id": replica, "generation": generation, "worker": workerBefore,
				"replacement_allocation_id": replacement, "replacement_replica_id": replacementReplica, "replacement_generation": replacementGeneration, "replacement_worker": workerAfter,
				"gateway_epoch_before": epochBefore, "gateway_epoch_after": epochAfter, "restart_recovery_s": restartSeconds, "worker_loss_recovery_s": lossSeconds,
				"restart_session": json.RawMessage(restartUsage), "restart_recovery_session": json.RawMessage(recoveredUsage),
				"crash_epoch_before": crashEpoch, "crash_epoch_after": crashRecoveryEpoch, "crash_recovery_s": crashSeconds,
				"crash_state_before_rejoin": stateBeforeRejoin, "crash_pid": crashPID,
				"crash_last_renewed_at": crashRenewedAt, "recycled_generation": recycledGeneration, "recycled_worker": recycledWorker,
				"crash_session": json.RawMessage(crashUsage), "crash_recovery_session": json.RawMessage(crashRecoveredUsage),
				"controller_restart":  controller,
				"worker_loss_session": json.RawMessage(lostUsage), "replacement_session": json.RawMessage(replacementUsage),
				"orphan_containers_removed": len(leftovers), "lost_inner_cleanup": cleanup, "settlement_rechecks": 3,
				"scope": "orderly gateway restart; SIGKILL gateway/controller subprocesses and worker; controller session continuity; fixture-owned outer cleanup; fresh sessions after gateway/worker loss"}
			f.request("POST", "/v1/operator/allocations/"+replacement+"/release", admin, nil, nil, 202)
			r.scaleUntilReleased(appdir.ScaleReport{ReleasedOperator: 1})
			r.requireConfirmedStop(replacement, "confirmed")
			var released string
			if err := db.QueryRow(ctx, `SELECT jsonb_build_object('allocation_id',allocation_id,'state',state,
'controller_id',controller_id,'controller_epoch',controller_epoch,'release_reason',release_reason,
'inner_cleanup',inner_cleanup)::text FROM app_allocations WHERE allocation_id=$1`, replacement).Scan(&released); err != nil {
				t.Fatal(err)
			}
			controller["release"] = json.RawMessage(released)
			raw, err := json.MarshalIndent(result, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(evidence, "worker-path-faults-"+mode+".json"), append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func faultDisconnected(t *testing.T, parent context.Context, conn *websocket.Conn, status websocket.StatusCode) {
	t.Helper()
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(parent, 15*time.Second)
	defer cancel()
	_, _, err := conn.Read(ctx)
	if err == nil || ctx.Err() != nil || (status != 0 && websocket.CloseStatus(err) != status) || (status == 0 && websocket.CloseStatus(err) == websocket.StatusNormalClosure) {
		t.Fatalf("fault did not terminate the client explicitly: %v", err)
	}
}

// Inspect both entire durable rows, and require the one usage row to match the exact
// session lifetime, replica and reason. Returning canonical JSON detects later rebilling.
func (r *realFleet) faultUsage(id string, reasons ...string) string {
	r.t.Helper()
	var raw, reason string
	var count int
	if err := r.db.QueryRow(r.ctx, `SELECT jsonb_build_object('session',to_jsonb(s),'usage',to_jsonb(u))::text,
s.end_reason,(SELECT count(*) FROM app_usage WHERE session_id=s.session_id)
FROM app_sessions s JOIN app_usage u USING(session_id)
WHERE s.session_id=$1 AND s.state='ended' AND s.started_at IS NOT NULL
AND u.replica_id=s.replica_id AND u.started_at=s.started_at AND u.ended_at=s.ended_at AND u.reason=s.end_reason`, id).Scan(&raw, &reason, &count); err != nil || count != 1 {
		r.t.Fatalf("fault session %s lacks exactly one matching usage receipt: count=%d %v", id, count, err)
	}
	if len(reasons) != 0 {
		found := false
		for _, want := range reasons {
			found = found || reason == want
		}
		if !found {
			r.t.Fatalf("fault session %s ended as %q, want one of %v", id, reason, reasons)
		}
	}
	return raw
}
