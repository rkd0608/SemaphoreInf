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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // fixture joins load attempts to durable usage and placement

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/loadtest"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

// TestPgDockerWorkerKillLoad executes the RS-01 workload with the compiled CLI.
// Lost-machine destruction is explicitly fixture-owned, as in the single-session
// fault check. The shared Python judge consumes the actual load and usage rows.
func TestPgDockerWorkerKillLoad(t *testing.T) {
	binary, evidence := os.Getenv("SEMA_TEST_APP_BINARY"), os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR")
	if binary == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" || os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" || evidence == "" {
		t.Skip("requires the prepared CPU rehearsal")
	}
	for _, mode := range []string{"dial", "link"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
			defer cancel()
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
			spec, proof := preparedEchoSpec(t, []byte("RS-01 worker kill load"))
			spec.Recycle, spec.SessionsPerReplica = "reuse", 2
			spec.Scaling.MinWarm, spec.Scaling.MaxReplicas = 2, 2
			artifact := f.uploadArtifact(spec.Name, *spec.Artifacts, []byte("RS-01 worker kill load"))
			var deployed appdir.OrgApp
			f.request("PUT", "/v1/orgs/"+f.org.ID+"/apps/"+spec.Name, f.writer.Token,
				map[string]any{"spec": spec, "image_proof": proof, "artifact_id": artifact.ID}, &deployed, 200)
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
				links, err := workerlink.NewGateway(workerlink.GatewayConfig{Certificate: cert, Roots: roots,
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
				defer func() { _ = links.Close() }()
				go func() { _ = links.Serve(listener) }()
				credential.UseLinks(links.Dial)
			}
			api := httptest.NewServer(f.server.Handler())
			defer api.Close()
			job := f.prepareWithCompiledJob(binary, api.URL, spec.Name, deployed.ActiveRevision)
			provider := newLocalProcessProvider(t, ctx, binary, api.URL)
			provider.linkMode = mode == "link"
			allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: f.store, Provider: provider,
				Cluster: "rs01-" + mode, ID: "rs01-controller-" + mode, TTL: 10 * time.Minute})
			if err != nil {
				t.Fatal(err)
			}
			db, err := pgx.Connect(ctx, f.dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
			gw := startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
			defer gw.close()
			r := &realFleet{t: t, ctx: ctx, f: f, db: db, provider: provider, alloc: allocator, app: spec.Name, gw: gw,
				cfg: appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 2, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute}}
			issuer, err := f.store.IssueOrgAppSessionKey(ctx, f.owner, f.org.ID, spec.Name, "RS-01 load", 600)
			if err != nil {
				t.Fatal(err)
			}
			usageKey, err := f.store.IssueOrgServiceKey(ctx, f.owner, f.org.ID, "RS-01 usage", []string{appdir.OrgReadUsage}, 600)
			if err != nil {
				t.Fatal(err)
			}
			r.scale(appdir.ScaleReport{Allocated: 2})
			var initial []string
			rows, err := db.Query(ctx, `SELECT allocation_id FROM app_allocations ORDER BY allocation_id`)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					t.Fatal(err)
				}
				initial = append(initial, id)
			}
			err = rows.Err()
			rows.Close()
			if err != nil || len(initial) != 2 {
				t.Fatalf("initial allocations %v: %v", initial, err)
			}
			victim, survivor := initial[0], initial[1]
			victimReplica, victimGeneration := r.waitServing(victim, 0)
			survivorReplica, survivorGeneration := r.waitServing(survivor, 0)
			workers := map[string]any{}
			for _, id := range initial {
				status, err := f.store.PreparedWorkerStatus(ctx, id)
				if err != nil {
					t.Fatal(err)
				}
				workers[id] = status
			}
			prefix := filepath.Join(evidence, "worker-kill-load-"+mode)
			workload := loadtest.Workload{App: spec.Name, Organization: f.org.ID,
				GatewayURL: "ws://" + gw.addr + "/v1/apps/" + spec.Name + "/sessions",
				Sessions:   40, Concurrency: 4, SessionSeconds: 6, DialTimeoutS: 180, MinWarm: 2,
				Probe: loadtest.Probe{Media: []loadtest.Message{{Text: "RS-01-echo"}}, CadenceMS: 100,
					FirstMedia: loadtest.FirstMedia{TextContains: "RS-01-echo"}}}
			writeFaultJSON(t, prefix+"-workload.json", workload)
			_, workloadSHA, err := loadtest.Load(prefix + "-workload.json")
			if err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(ctx, binary, "load", "--workload", prefix+"-workload.json", "--out", prefix+"-report.json", "--settle", "30s")
			cmd.Env = append(os.Environ(), "SEMA_API_URL="+api.URL, "SEMA_API_KEY="+usageKey.Token, "SEMA_LOAD_SESSION_KEY="+issuer.Token)
			log, err := os.OpenFile(prefix+"-cli.log", os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = log.Close() }()
			cmd.Stdout, cmd.Stderr = log, log
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			finished := make(chan error, 1)
			go func() { finished <- cmd.Wait() }()
			loadDone := false
			defer func() {
				if !loadDone {
					_ = cmd.Process.Kill()
					<-finished
				}
			}()
			pidFile, err := os.OpenFile(filepath.Join(evidence, "load-resources.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
			if err != nil {
				t.Fatal(err)
			}
			err = json.NewEncoder(pidFile).Encode(map[string]int{"pid": cmd.Process.Pid})
			_ = pidFile.Close()
			if err != nil {
				t.Fatal(err)
			}
			// Pin the historical timing while requiring actual useful traffic on both workers.
			time.Sleep(10 * time.Second)
			var liveVictim, liveSurvivor int
			deadline := time.Now().Add(20 * time.Second)
			for {
				err := db.QueryRow(ctx, `SELECT count(*) FILTER(WHERE allocation_id=$1),count(*) FILTER(WHERE allocation_id=$2)
FROM app_sessions WHERE state='connected' AND first_output_ms IS NOT NULL`, victim, survivor).Scan(&liveVictim, &liveSurvivor)
				if err != nil {
					t.Fatal(err)
				}
				if liveVictim == 2 && liveSurvivor == 2 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatalf("load did not exercise both workers: %d/%d", liveVictim, liveSurvivor)
				}
				time.Sleep(50 * time.Millisecond)
			}
			requested := time.Now()
			worker := provider.worker(victim)
			if err := worker.cmd.Process.Kill(); err != nil {
				t.Fatal(err)
			}
			if err := worker.waitExit(10 * time.Second); err == nil {
				t.Fatal("killed worker exited successfully")
			}
			acknowledged := time.Now()
			orphans := worker.containers()
			if len(orphans) == 0 {
				t.Fatal("missing expected lost-worker containers")
			}
			worker.removeDockerResources()
			worker.requireNoDockerResources()
			if _, err := allocator.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			var lostState, inner string
			if err := db.QueryRow(ctx, `SELECT state,inner_cleanup FROM app_allocations WHERE allocation_id=$1`, victim).Scan(&lostState, &inner); err != nil || lostState != "terminated" || inner != "unobserved" {
				t.Fatalf("lost allocation %s/%s: %v", lostState, inner, err)
			}
			r.scale(appdir.ScaleReport{Allocated: 1})
			var replacement string
			if err := db.QueryRow(ctx, `SELECT allocation_id FROM app_allocations WHERE allocation_id<>$1 AND allocation_id<>$2`, victim, survivor).Scan(&replacement); err != nil {
				t.Fatal(err)
			}
			replacementReplica, replacementGeneration := r.waitServing(replacement, 0)
			status, err := f.store.PreparedWorkerStatus(ctx, replacement)
			if err != nil {
				t.Fatal(err)
			}
			workers[replacement] = status
			loadErr := <-finished
			loadDone = true
			if loadErr != nil {
				t.Fatalf("compiled RS-01 load failed; inspect %s: %v", prefix+"-cli.log", loadErr)
			}
			raw, err := os.ReadFile(prefix + "-report.json")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), issuer.Token) || strings.Contains(string(raw), usageKey.Token) {
				t.Fatal("load report exposed credentials")
			}
			logBytes, err := os.ReadFile(prefix + "-cli.log")
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(logBytes), issuer.Token) || strings.Contains(string(logBytes), usageKey.Token) {
				t.Fatal("load log exposed credentials")
			}
			var report loadtest.Report
			if err := json.Unmarshal(raw, &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Sessions) != 40 || !report.Usage.Clean || report.Usage.Matched != 40 || report.WorkloadSHA256 != workloadSHA || report.Generator.SkippedArrivals != 0 {
				t.Fatalf("load or usage incomplete: %+v", report.Summary)
			}
			var receipts []json.RawMessage
			for _, session := range report.Sessions {
				r.waitSessionSettlement(session.SessionID)
				receipts = append(receipts, json.RawMessage(r.faultUsage(session.SessionID)))
			}
			for range 3 {
				if _, err := f.store.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := allocator.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			for i, session := range report.Sessions {
				if r.faultUsage(session.SessionID) != string(receipts[i]) {
					t.Fatal("RS-01 usage changed after settlement")
				}
			}
			// Closeout must not refill the warm floor while deliberately releasing its workers.
			r.cfg.MaxAllocations = 0
			for _, id := range []string{survivor, replacement} {
				f.request("POST", "/v1/operator/allocations/"+id+"/release", admin, nil, nil, 202)
			}
			released := 0
			deadline = time.Now().Add(time.Minute)
			for released < 2 {
				pass, err := appdir.ScaleOnce(ctx, r.cfg)
				if err != nil {
					t.Fatal(err)
				}
				released += pass.ReleasedOperator
				pass.ReleasedOperator = 0
				if pass != (appdir.ScaleReport{}) || released > 2 || time.Now().After(deadline) {
					t.Fatalf("RS-01 release failed: %+v count=%d", pass, released)
				}
				time.Sleep(100 * time.Millisecond)
			}
			var releases []json.RawMessage
			for _, id := range []string{survivor, replacement} {
				r.requireConfirmedStop(id, "confirmed")
				var raw string
				if err := db.QueryRow(ctx, `SELECT jsonb_build_object('allocation_id',allocation_id,'state',state,
'inner_cleanup',inner_cleanup,'controller_id',controller_id,'controller_epoch',controller_epoch,
'release_reason',release_reason)::text FROM app_allocations WHERE allocation_id=$1`, id).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				releases = append(releases, json.RawMessage(raw))
			}
			writeFaultJSON(t, prefix+".json", map[string]any{"mode": mode, "organization": f.org.ID,
				"app": spec.Name, "app_id": deployed.AppID, "revision_id": deployed.ActiveRevision,
				"artifact_id": job.ArtifactSHA256, "image": spec.Image, "spec_sha256": deployed.SpecSHA256,
				"victim": victim, "victim_replica": victimReplica, "victim_generation": victimGeneration,
				"survivor": survivor, "survivor_replica": survivorReplica, "survivor_generation": survivorGeneration,
				"replacement": replacement, "replacement_replica": replacementReplica, "replacement_generation": replacementGeneration,
				"requested_at": requested, "kill_acknowledged_at": acknowledged,
				"live_victim": liveVictim, "live_survivor": liveSurvivor,
				"lost_state": lostState, "lost_inner_cleanup": inner, "orphan_containers_removed": len(orphans),
				"workers": workers, "confirmed_releases": releases, "settlement_rechecks": 3, "receipts": receipts})
		})
	}
}

func writeFaultJSON(t *testing.T, path string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}
