package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // integration fixture checks the admitted session's pins

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

const (
	deployProbePayload = "plan28-first-useful"
	deployProbeDelay   = 200 * time.Millisecond
)

type acceptedDeploy struct {
	App appdir.OrgApp
	At  time.Time
}

// The fault is on the upload request itself. The retry uses the real signed MinIO
// grants. Capture acceptance after the deployment transaction has returned.
func timedDeployAPI(api http.Handler, reject *atomic.Bool, rejectedBytes *atomic.Int64, accepted chan<- acceptedDeploy, appPath string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/fixture-rejected-upload":
			n, err := io.Copy(io.Discard, r.Body)
			if err == nil {
				rejectedBytes.Add(n)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		case reject.Load() && r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, appPath+"/artifacts/") && strings.HasSuffix(r.URL.Path, "/grant"):
			reply(w, http.StatusOK, appartifact.UploadGrant{URL: "http://" + r.Host + "/fixture-rejected-upload?X-Amz-Signature=fixture"}, "")
		case r.Method == http.MethodPut && r.URL.Path == appPath:
			response := httptest.NewRecorder()
			api.ServeHTTP(response, r)
			if response.Code == http.StatusOK {
				var envelope struct{ Data appdir.OrgApp }
				if json.Unmarshal(response.Body.Bytes(), &envelope) == nil {
					select {
					case accepted <- acceptedDeploy{App: envelope.Data, At: time.Now()}:
					case <-r.Context().Done():
					}
				}
			}
			maps.Copy(w.Header(), response.Header())
			w.WriteHeader(response.Code)
			_, _ = w.Write(response.Body.Bytes())
		default:
			api.ServeHTTP(w, r)
		}
	})
}

// TestPgDockerPreparedDeployToFirstUseful correlates compiled CLI deployment,
// preparation and Docker worker startup with the first matching client response.
func TestPgDockerPreparedDeployToFirstUseful(t *testing.T) {
	binary, evidence := os.Getenv("SEMA_TEST_APP_BINARY"), os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR")
	if binary == "" || os.Getenv("SEMA_TEST_DOCKER") != "1" || os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" || evidence == "" {
		t.Skip("requires the prepared CPU rehearsal's binary, Docker and evidence directory")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	f := newHostedArtifactFixture(t, ctx)
	payload := []byte("plan28 fixture weights")
	spec, proof := preparedEchoSpec(t, payload)
	// Only the workload's exact data response is delayed. Health and the native
	// readiness exchange use different paths or payloads.
	const emit = "                    self.frame(kind, bytes(fragments))"
	if len(spec.Command) != 4 || strings.Count(spec.Command[3], emit) != 1 {
		t.Fatal("prepared Echo no longer has the expected data response")
	}
	delayed := fmt.Sprintf("                    if fragments == b'%s':\n                        __import__('time').sleep(%g)\n%s",
		deployProbePayload, deployProbeDelay.Seconds(), emit)
	spec.Command[3] = strings.Replace(spec.Command[3], emit, delayed, 1)
	project := t.TempDir()
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON := func(path string, value any) {
		t.Helper()
		raw, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		write(path, append(raw, '\n'))
	}
	weights := filepath.Join(project, "weights")
	if err := os.Mkdir(weights, 0o700); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(weights, "weights"), payload)
	write(filepath.Join(weights, "zero"), nil)
	writeJSON(filepath.Join(project, "app.json"), spec)
	writeJSON(filepath.Join(project, "image-proof.json"), proof)

	var reject atomic.Bool
	var rejectedBytes atomic.Int64
	accepted := make(chan acceptedDeploy, 1)
	appPath := "/v1/orgs/" + f.org.ID + "/apps/" + spec.Name
	api := httptest.NewServer(timedDeployAPI(f.server.Handler(), &reject, &rejectedBytes, accepted, appPath))
	defer api.Close()
	deploy := func(report string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, "deploy", "--no-build", "--org", f.org.ID, "--report", filepath.Join(evidence, report))
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+api.URL, "SEMA_API_KEY="+f.writer.Token)
		return cmd
	}
	reject.Store(true)
	if output, err := deploy("deploy-transfer-failed.json").CombinedOutput(); err == nil || !bytes.Contains(output, []byte("object upload returned HTTP 503")) || rejectedBytes.Load() != int64(len(payload)) {
		t.Fatalf("expected one rejected weight transfer: bytes=%d %v\n%s", rejectedBytes.Load(), err, output)
	}
	select {
	case <-accepted:
		t.Fatal("the failed upload reached deployment acceptance")
	default:
	}
	reject.Store(false)

	cert, key := (&preparedReadinessCheck{t: t, authority: f.ingressAuthority}).gatewayPEM()
	credential, err := ingress.NewGatewayClient(f.ingressCA, cert, key)
	if err != nil {
		t.Fatal(err)
	}
	defer credential.Close()
	gw := startTestGateway(t, ctx, f.store, credential, fleetGatewayID)
	defer gw.close()
	provider := newLocalProcessProvider(t, ctx, binary, api.URL)
	allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{
		Store: f.store, Provider: provider, Cluster: "deploy-trace", ID: "deploy-trace-controller", TTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	r := &realFleet{
		t: t, ctx: ctx, f: f, db: db, provider: provider, alloc: allocator, app: spec.Name, gw: gw,
		cfg: appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 1, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute},
	}
	type result struct {
		output []byte
		err    error
		ended  time.Time
	}
	completed := make(chan result, 1)
	done := make(chan struct{})
	cmd := deploy("deploy-ready.json")
	invoked := time.Now()
	go func() {
		defer close(done)
		output, err := cmd.CombinedOutput()
		completed <- result{output: output, err: err, ended: time.Now()}
	}()
	defer func() { cancel(); <-done }()
	var deployed acceptedDeploy
	select {
	case deployed = <-accepted:
	case exit := <-completed:
		t.Fatalf("deployment exited before API acceptance: %v\n%s", exit.err, exit.output)
	case <-ctx.Done():
		t.Fatal("timed out waiting for deployment acceptance")
	}
	revision := deployed.App.ActiveRevision
	if revision == "" || deployed.App.AppID == "" || revision != deployed.App.DesiredRevision {
		t.Fatal("missing exact deployed app or revision")
	}
	if deployed.App.ResolvedImage == nil || deployed.App.ResolvedImage.Reference != spec.Image {
		t.Fatal("deployment did not retain the cached image reference")
	}
	preparationStarted := time.Now()
	job := f.prepareWithCompiledJob(binary, api.URL, spec.Name, revision)
	preparationFinished := time.Now()
	r.scale(appdir.ScaleReport{Allocated: 1})
	allocation := r.allocation(revision)
	replica, generation := r.waitServing(allocation, 0)
	servingObserved := time.Now()
	exit := <-completed
	if exit.err != nil {
		t.Fatalf("deployment did not reach ready: %v\n%s", exit.err, exit.output)
	}
	issuer, err := f.store.IssueOrgAppSessionKey(ctx, f.owner, f.org.ID, spec.Name, "timed deploy fixture", 600)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := f.store.IssueSessionGrant(ctx, issuer.Token, f.org.ID, spec.Name, 30)
	if err != nil {
		t.Fatal(err)
	}
	requested := time.Now()
	conn, session := gw.dialSession(t, ctx, spec.Name, grant.Token)
	defer func() { _ = conn.CloseNow() }()
	sent := time.Now()
	requireEcho(t, ctx, conn, deployProbePayload)
	useful := time.Now()
	if useful.Sub(sent) < deployProbeDelay {
		t.Fatalf("fixture delayed response did not run: %v", useful.Sub(sent))
	}
	var epoch int64
	if err := db.QueryRow(ctx, `SELECT r.agent_epoch FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.session_id=$1 AND s.state='connected' AND s.tenant_id=$2 AND s.app=$3 AND s.org_revision_id=$4
  AND s.allocation_id=$5 AND s.replica_id=$6 AND s.generation=$7 AND r.generation=s.generation`,
		session, f.org.ID, spec.Name, revision, allocation, replica, generation).Scan(&epoch); err != nil {
		t.Fatalf("useful response did not come from the deployed replica: %v", err)
	}
	var worker appdir.PreparedWorkerStatus
	f.request(http.MethodGet, "/v1/worker-enrollment/"+allocation+"/status", admin, nil, &worker, http.StatusOK)
	if worker.Revision != revision || worker.AgentEpoch == nil || *worker.AgentEpoch != epoch || worker.VerifiedEpoch == nil || *worker.VerifiedEpoch != epoch {
		t.Fatal("worker status did not attest the release at the session's epoch")
	}
	writeJSON(filepath.Join(evidence, "deploy-to-useful.json"), map[string]any{
		"cohort": "cached_image_local_weights", "organization": f.org.ID, "app": spec.Name,
		"image": deployed.App.ResolvedImage.Reference, "placement": "local_process",
		"app_id": deployed.App.AppID, "revision_id": revision, "spec_sha256": deployed.App.SpecSHA256,
		"artifact_id": job.ArtifactSHA256, "preparation_job_id": job.ID,
		"session_id": session, "allocation_id": allocation, "replica_id": replica,
		"generation": generation, "agent_epoch": epoch, "worker": worker,
		"rejected_transfer_bytes": rejectedBytes.Load(), "fixture_delay_s": deployProbeDelay.Seconds(),
		"acceptance_s": deployed.At.Sub(invoked).Seconds(), "preparation_start_s": preparationStarted.Sub(invoked).Seconds(),
		"preparation_end_s": preparationFinished.Sub(invoked).Seconds(), "serving_observed_s": servingObserved.Sub(invoked).Seconds(),
		"cli_exit_s": exit.ended.Sub(invoked).Seconds(), "probe_start_s": requested.Sub(invoked).Seconds(),
		"probe_send_s": sent.Sub(invoked).Seconds(), "first_useful_s": useful.Sub(invoked).Seconds(),
		"acceptance_to_first_useful_s": useful.Sub(deployed.At).Seconds(),
	})
	// Release this fixture's only worker after the session settles.
	f.request(http.MethodPost, "/v1/operator/allocations/"+allocation+"/release", admin, nil, nil, http.StatusAccepted)
	r.endSession(conn, session)
	r.scaleUntilReleased(appdir.ScaleReport{ReleasedOperator: 1})
	r.requireConfirmedStop(allocation, "confirmed")
}
