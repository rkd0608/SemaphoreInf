package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // integration fixture checks the admitted session's pins

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appspec"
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

type deployUploadMeter struct {
	bytes atomic.Int64
	puts  atomic.Int64
}

func (m *deployUploadMeter) relay(w http.ResponseWriter, r *http.Request, minio string) {
	path := strings.TrimPrefix(r.URL.RequestURI(), "/fixture-minio")
	upstream, err := http.NewRequestWithContext(r.Context(), http.MethodPut, minio+path, r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	upstream.Header = r.Header.Clone()
	upstream.ContentLength = r.ContentLength
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Do(upstream)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode == http.StatusOK {
		m.bytes.Add(r.ContentLength)
		m.puts.Add(1)
	}
	maps.Copy(w.Header(), response.Header)
	w.WriteHeader(response.StatusCode)
	_, _ = io.Copy(w, response.Body)
}

// The fault is on the upload request itself. The retry uses the real signed MinIO
// grants. Capture acceptance after the deployment transaction has returned.
func timedDeployAPI(api http.Handler, reject *atomic.Bool, rejectedBytes *atomic.Int64, accepted chan<- acceptedDeploy, appPath, minio string, meter *deployUploadMeter) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/fixture-rejected-upload":
			n, err := io.Copy(io.Discard, r.Body)
			if err == nil {
				rejectedBytes.Add(n)
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/fixture-minio/"):
			meter.relay(w, r, minio)
		case r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, appPath+"/artifacts/") && strings.HasSuffix(r.URL.Path, "/grant"):
			if reject.Load() {
				reply(w, http.StatusOK, appartifact.UploadGrant{URL: "http://" + r.Host + "/fixture-rejected-upload?X-Amz-Signature=fixture"}, "")
				return
			}
			response := httptest.NewRecorder()
			api.ServeHTTP(response, r)
			if response.Code != http.StatusOK {
				maps.Copy(w.Header(), response.Header())
				w.WriteHeader(response.Code)
				_, _ = w.Write(response.Body.Bytes())
				return
			}
			var envelope struct{ Data appartifact.UploadGrant }
			if json.Unmarshal(response.Body.Bytes(), &envelope) != nil || !strings.HasPrefix(envelope.Data.URL, minio+"/") {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			envelope.Data.URL = "http://" + r.Host + "/fixture-minio" + strings.TrimPrefix(envelope.Data.URL, minio)
			reply(w, http.StatusOK, envelope.Data, "")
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
	registry := os.Getenv("SEMA_TEST_DELIVERY_REGISTRY")
	host, _, err := net.SplitHostPort(registry)
	if err != nil || host != "127.0.0.1" {
		t.Fatal("requires the rehearsal's disposable loopback registry")
	}
	layout := appregistry.Layout{Registry: registry, Prefix: "sema"}
	issuerFixture, err := appregistry.NewStaticIssuer(layout, "fixture-user", "fixture-password")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.server.EnableRegistryPush(issuerFixture, layout); err != nil {
		t.Fatal(err)
	}
	payload := []byte("plan28 fixture weights")
	stable := []byte("unmodified fixture config")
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
	write(filepath.Join(weights, "other"), stable)
	specPath := filepath.Join(project, "app.json")
	writeJSON(specPath, spec)
	writeJSON(filepath.Join(project, "image-proof.json"), proof)

	var reject atomic.Bool
	var rejectedBytes atomic.Int64
	var meter deployUploadMeter
	accepted := make(chan acceptedDeploy, 1)
	appPath := "/v1/orgs/" + f.org.ID + "/apps/" + spec.Name
	api := httptest.NewServer(timedDeployAPI(f.server.Handler(), &reject, &rejectedBytes, accepted, appPath, os.Getenv("SEMA_TEST_MINIO"), &meter))
	defer api.Close()
	command := func(args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, binary, args...)
		cmd.Dir = project
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+api.URL, "SEMA_API_KEY="+f.writer.Token)
		return cmd
	}
	deploy := func(report string, args ...string) *exec.Cmd {
		return command(append([]string{"deploy", "--org", f.org.ID, "--report", filepath.Join(evidence, report)}, args...)...)
	}
	reject.Store(true)
	if output, err := deploy("deploy-transfer-failed.json", "--no-build").CombinedOutput(); err == nil || !bytes.Contains(output, []byte("object upload returned HTTP 503")) || rejectedBytes.Load() != int64(len(stable)) {
		t.Fatalf("expected one rejected weight transfer: bytes=%d %v\n%s", rejectedBytes.Load(), err, output)
	}
	select {
	case <-accepted:
		t.Fatal("the failed upload reached deployment acceptance")
	default:
	}
	reject.Store(false)
	write(filepath.Join(project, "Dockerfile"), []byte("FROM "+spec.Image+"\nCOPY build-marker /plan28-build-marker\n"))
	write(filepath.Join(project, "build-marker"), []byte("Plan 28 delivery fixture\n"))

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
		cfg: appdir.ScalerConfig{Allocator: allocator, MaxAllocations: 2, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute},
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
	if deployed.App.ResolvedImage == nil || !strings.HasPrefix(deployed.App.ResolvedImage.Reference, registry+"/sema/"+f.org.ID+"/"+spec.Name+"@sha256:") {
		t.Fatal("deployment did not pin its published registry image")
	}
	initialBytes, initialParts := meter.bytes.Load(), meter.puts.Load()
	if initialBytes != int64(len(payload)+len(stable)) || initialParts != 2 {
		t.Fatalf("initial MinIO transfer: %d bytes across %d parts", initialBytes, initialParts)
	}
	preparationStarted := time.Now()
	job := f.prepareWithCompiledJob(binary, api.URL, spec.Name, revision)
	preparationFinished := time.Now()
	// The local placement shares a Docker daemon with the builder. Pull the
	// published manifest by digest so the worker consumes the registry artifact.
	image := deployed.App.ResolvedImage.Reference
	prefetch := exec.CommandContext(ctx, "docker", "pull", "--platform", appspec.ExactImagePlatform, image)
	if output, err := prefetch.CombinedOutput(); err != nil {
		t.Fatalf("prefetch the published fixture image: %v\n%s", err, output)
	}
	prefetchFinished := time.Now()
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
	r.issuer = issuer.Token
	first := r.probeDeployment(revision, allocation, replica, generation)
	var worker appdir.PreparedWorkerStatus
	f.request(http.MethodGet, "/v1/worker-enrollment/"+allocation+"/status", admin, nil, &worker, http.StatusOK)
	if worker.Revision != revision || worker.AgentEpoch == nil || *worker.AgentEpoch != first.epoch || worker.VerifiedEpoch == nil || *worker.VerifiedEpoch != first.epoch {
		t.Fatal("worker status did not attest the release at the session's epoch")
	}
	writeJSON(filepath.Join(evidence, "deploy-to-useful.json"), map[string]any{
		"cohort": "build_publish_local_weights", "organization": f.org.ID, "app": spec.Name,
		"base_image": spec.Image, "registry": registry, "upload_bytes": initialBytes, "upload_parts": initialParts,
		"image": deployed.App.ResolvedImage.Reference, "placement": "local_process",
		"app_id": deployed.App.AppID, "revision_id": revision, "spec_sha256": deployed.App.SpecSHA256,
		"artifact_id": job.ArtifactSHA256, "preparation_job_id": job.ID,
		"session_id": first.session, "allocation_id": allocation, "replica_id": replica,
		"generation": generation, "agent_epoch": first.epoch, "worker": worker,
		"rejected_transfer_bytes": rejectedBytes.Load(), "fixture_delay_s": deployProbeDelay.Seconds(),
		"acceptance_s": deployed.At.Sub(invoked).Seconds(), "preparation_start_s": preparationStarted.Sub(invoked).Seconds(),
		"preparation_end_s": preparationFinished.Sub(invoked).Seconds(), "serving_observed_s": servingObserved.Sub(invoked).Seconds(),
		"image_prefetch_end_s": prefetchFinished.Sub(invoked).Seconds(),
		"cli_exit_s":           exit.ended.Sub(invoked).Seconds(), "probe_start_s": first.requested.Sub(invoked).Seconds(),
		"probe_send_s": first.sent.Sub(invoked).Seconds(), "first_useful_s": first.useful.Sub(invoked).Seconds(),
		"acceptance_to_first_useful_s": first.useful.Sub(deployed.At).Seconds(),
	})
	r.endSession(first.conn, first.session)
	replica, generation = r.waitServing(allocation, generation)

	unchangedStarted := time.Now()
	if output, err := deploy("deploy-unchanged.json", "--no-build").CombinedOutput(); err != nil {
		t.Fatalf("unchanged redeploy: %v\n%s", err, output)
	}
	unchangedReady := time.Now()
	select {
	case unchanged := <-accepted:
		if unchanged.App.ActiveRevision != revision || unchanged.App.AppID != deployed.App.AppID {
			t.Fatal("an unchanged deploy switched the serving app or revision")
		}
	default:
		t.Fatal("unchanged deploy did not reach API acceptance")
	}
	if meter.bytes.Load() != initialBytes || meter.puts.Load() != initialParts {
		t.Fatal("an unchanged deploy transferred weight data")
	}
	unchanged := r.probeDeployment(revision, allocation, replica, generation)
	r.endSession(unchanged.conn, unchanged.session)

	changedPayload := []byte("plan28 changed fixture weight values")
	writtenSpec, err := appspec.Load(specPath)
	if err != nil {
		t.Fatal(err)
	}
	for i := range writtenSpec.Artifacts.Files {
		if writtenSpec.Artifacts.Files[i].Path == "weights" {
			writtenSpec.Artifacts.Files[i].Size = int64(len(changedPayload))
			writtenSpec.Artifacts.Files[i].SHA256 = fmt.Sprintf("sha256:%x", sha256.Sum256(changedPayload))
		}
	}
	write(filepath.Join(weights, "weights"), changedPayload)
	writeJSON(specPath, writtenSpec)
	invoke := func(args ...string) []byte {
		t.Helper()
		output, err := command(args...).Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				t.Fatalf("%s %s: %v\n%s", args[0], args[1], err, exit.Stderr)
			}
			t.Fatal(err)
		}
		return output
	}
	changedStarted := time.Now()
	upload := invoke("artifact", "upload", "--org", f.org.ID, "--spec", specPath, "--source", weights)
	changedUploaded := time.Now()
	var artifact appartifact.UploadStatus
	wantArtifact, err := writtenSpec.Artifacts.Digest()
	if err != nil || json.Unmarshal(upload, &artifact) != nil || !artifact.Complete || artifact.ID != wantArtifact || artifact.ID == job.ArtifactSHA256 {
		t.Fatal("changed upload did not publish its exact new artifact")
	}
	changedBytes, changedParts := meter.bytes.Load()-initialBytes, meter.puts.Load()-initialParts
	if changedBytes != int64(len(changedPayload)) || changedParts != 1 {
		t.Fatalf("one changed file transferred %d bytes across %d parts", changedBytes, changedParts)
	}
	write(filepath.Join(evidence, "deploy-changed-upload.json"), upload)
	staged := invoke("deployment", "stage", "--org", f.org.ID, "--spec", specPath,
		"--image-proof", filepath.Join(project, "image-proof.json"), "--artifact", artifact.ID,
		"--idempotency-key", "plan28-change-one-file", "--output", "json")
	stageFinished := time.Now()
	write(filepath.Join(evidence, "deploy-changed-stage.json"), staged)
	ops, err := f.store.OrgDeployments(ctx, f.owner, f.org.ID, spec.Name)
	if err != nil || len(ops) != 1 || ops[0].RevisionID == revision || ops[0].State != "staged" {
		t.Fatalf("changed deployment was not staged as a distinct revision: %+v %v", ops, err)
	}
	changedOp := ops[0]
	changedJob := f.prepareWithCompiledJob(binary, api.URL, spec.Name, changedOp.RevisionID)
	if changedJob.ArtifactSHA256 != artifact.ID {
		t.Fatal("changed deployment prepared another artifact")
	}
	r.scale(appdir.ScaleReport{CandidateAllocated: 1})
	changedAllocation := r.allocation(changedOp.RevisionID)
	changedReplica, changedGeneration := r.waitServing(changedAllocation, 0)
	promoted := invoke("deployment", "promote", "--org", f.org.ID, "--app", spec.Name,
		"--operation", changedOp.ID, "--output", "json")
	changedPromoted := time.Now()
	write(filepath.Join(evidence, "deploy-changed-promote.json"), promoted)
	active, err := f.store.OrgApp(ctx, f.owner, f.org.ID, spec.Name)
	if err != nil || active.ActiveRevision != changedOp.RevisionID || active.AppID != deployed.App.AppID || active.ResolvedImage == nil || active.ResolvedImage.Reference != deployed.App.ResolvedImage.Reference {
		t.Fatalf("promotion did not preserve the image and app incarnation: %v", err)
	}
	changed := r.probeDeployment(changedOp.RevisionID, changedAllocation, changedReplica, changedGeneration)
	writeJSON(filepath.Join(evidence, "deploy-redeployments.json"), map[string]any{
		"app_id": deployed.App.AppID, "image": active.ResolvedImage.Reference, "changed_file_size": len(changedPayload),
		"unchanged": map[string]any{
			"revision_id": revision, "artifact_id": job.ArtifactSHA256, "allocation_id": allocation,
			"session_id": unchanged.session, "generation": generation, "upload_bytes": int64(0), "upload_parts": int64(0),
			"cli_exit_s": unchangedReady.Sub(unchangedStarted).Seconds(), "first_useful_s": unchanged.useful.Sub(unchangedStarted).Seconds(),
		},
		"changed": map[string]any{
			"revision_id": changedOp.RevisionID, "artifact_id": artifact.ID, "allocation_id": changedAllocation,
			"session_id": changed.session, "generation": changedGeneration, "upload_bytes": changedBytes, "upload_parts": changedParts,
			"upload_end_s": changedUploaded.Sub(changedStarted).Seconds(), "stage_end_s": stageFinished.Sub(changedStarted).Seconds(),
			"promotion_end_s": changedPromoted.Sub(changedStarted).Seconds(), "first_useful_s": changed.useful.Sub(changedStarted).Seconds(),
		},
	})
	r.scaleUntilReleased(appdir.ScaleReport{ReleasedStale: 1})
	r.requireConfirmedStop(allocation, "confirmed")
	r.cfg.MaxAllocations = 1
	f.request(http.MethodPost, "/v1/operator/allocations/"+changedAllocation+"/release", admin, nil, nil, http.StatusAccepted)
	r.endSession(changed.conn, changed.session)
	r.scaleUntilReleased(appdir.ScaleReport{ReleasedOperator: 1})
	r.requireConfirmedStop(changedAllocation, "confirmed")
}

type deploymentProbe struct {
	conn                    *websocket.Conn
	session                 string
	epoch                   int64
	requested, sent, useful time.Time
}

func (r *realFleet) probeDeployment(revision, allocation, replica string, generation int64) deploymentProbe {
	r.t.Helper()
	grant, err := r.f.store.IssueSessionGrant(r.ctx, r.issuer, r.f.org.ID, r.app, 30)
	if err != nil {
		r.t.Fatal(err)
	}
	probe := deploymentProbe{requested: time.Now()}
	probe.conn, probe.session = r.gw.dialSession(r.t, r.ctx, r.app, grant.Token)
	r.t.Cleanup(func() { _ = probe.conn.CloseNow() })
	probe.sent = time.Now()
	requireEcho(r.t, r.ctx, probe.conn, deployProbePayload)
	probe.useful = time.Now()
	if probe.useful.Sub(probe.sent) < deployProbeDelay {
		r.t.Fatalf("fixture delayed response did not run: %v", probe.useful.Sub(probe.sent))
	}
	if err := r.db.QueryRow(r.ctx, `SELECT r.agent_epoch FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.session_id=$1 AND s.state='connected' AND s.tenant_id=$2 AND s.app=$3 AND s.org_revision_id=$4
  AND s.allocation_id=$5 AND s.replica_id=$6 AND s.generation=$7 AND r.generation=s.generation`,
		probe.session, r.f.org.ID, r.app, revision, allocation, replica, generation).Scan(&probe.epoch); err != nil {
		r.t.Fatalf("useful response did not come from the deployed replica: %v", err)
	}
	return probe
}
