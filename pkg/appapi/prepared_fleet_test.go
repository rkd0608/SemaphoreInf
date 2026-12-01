package appapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5" //nolint:depguard // integration tests inspect durable directory rows directly

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

// localProcessProvider implements appdir.PreparedRevisionProvider with compiled prepared
// workers running as local processes. The ledger allocation ID names each process and its
// Docker labels; the provider reference is what the worker proves during enrollment. A
// resource keeps running until both the process and every labelled container are gone.
type localProcessProvider struct {
	t           *testing.T
	ctx         context.Context
	binary, api string
	linkMode    bool
	mu          sync.Mutex
	workers     map[string]*compiledWorker // by provider reference
	creates     []appdir.CreateRequest
	unenrolled  []*compiledWorker
	terminated  map[string]int
}

func newLocalProcessProvider(t *testing.T, ctx context.Context, binary, api string) *localProcessProvider {
	return &localProcessProvider{
		t: t, ctx: ctx, binary: binary, api: api,
		workers: map[string]*compiledWorker{}, terminated: map[string]int{},
	}
}

func (p *localProcessProvider) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, appdir.ErrNotCreated
}

// CreatePreparedRevision starts one worker process for the allocation. The process outlives
// the allocator's call context, as a provider instance would.
func (p *localProcessProvider) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	// Local acceptance models the prepared worker's hosted placement contract.
	return appdir.PreparedWorkerCapabilities{VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true}
}

func (p *localProcessProvider) CreatePreparedRevision(_ context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ref := "local-proc-" + req.AllocationID
	if _, ok := p.workers[ref]; ok {
		p.t.Errorf("duplicate create for allocation %s", req.AllocationID)
		return appdir.CreateResult{}, errors.New("duplicate allocation")
	}
	if req.Revision == "" || req.ResolvedImage == nil || req.AgentToken != "" {
		return appdir.CreateResult{}, errors.New("create request is not an exact prepared release")
	}
	p.creates = append(p.creates, req)
	var workerArgs []string
	if p.linkMode {
		workerArgs = []string{"--worker-path=link"}
	}
	w := startCompiledWorker(p.t, p.ctx, p.binary, p.api, req.AllocationID, ref, workerArgs...)
	p.workers[ref] = w
	p.unenrolled = append(p.unenrolled, w)
	return appdir.CreateResult{Ref: ref}, nil
}

func (p *localProcessProvider) List(context.Context, string) ([]appdir.ProviderResource, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []appdir.ProviderResource
	for ref, w := range p.workers {
		running := !w.exited() || len(w.containers()) != 0
		out = append(out, appdir.ProviderResource{AllocationID: w.allocation, Ref: ref, Running: running})
	}
	return out, nil
}

// Terminate asks the worker to stop; the listing confirms once it and its containers are gone.
func (p *localProcessProvider) Terminate(_ context.Context, ref string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.terminated[ref]++
	w, ok := p.workers[ref]
	if !ok || w.exited() {
		return nil
	}
	if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		return err
	}
	return nil
}

// enrollPending relays enrollment for workers created since the last call. The operator does
// this once the allocation's provider reference is recorded, because the challenge binds it.
func (p *localProcessProvider) enrollPending() {
	p.mu.Lock()
	pending := p.unenrolled
	p.unenrolled = nil
	p.mu.Unlock()
	for _, w := range pending {
		w.enroll()
	}
}

func (p *localProcessProvider) worker(allocation string) *compiledWorker {
	p.t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.workers["local-proc-"+allocation]
	if !ok {
		p.t.Fatalf("no worker for allocation %s", allocation)
	}
	return w
}

// realFleet drives one organization app on real compiled workers through ScaleOnce/Reconcile.
type realFleet struct {
	t        *testing.T
	ctx      context.Context
	f        *hostedArtifactFixture
	db       *pgx.Conn
	provider *localProcessProvider
	alloc    *appdir.Allocator
	cfg      appdir.ScalerConfig
	gw       *testGateway
	app      string
	issuer   string
}

// scale runs one pass and requires its report, relays enrollment for any new worker, then
// reconciles as RunScaler's next pass would.
func (r *realFleet) scale(want appdir.ScaleReport) {
	r.t.Helper()
	got, err := appdir.ScaleOnce(r.ctx, r.cfg)
	if err != nil || got != want {
		r.t.Fatalf("scale pass: got %+v %v, want %+v", got, err, want)
	}
	r.provider.enrollPending()
	if _, err := r.alloc.Reconcile(r.ctx); err != nil {
		r.t.Fatalf("reconcile: %v", err)
	}
	r.requireNoOversubscription()
}

// scaleUntilReleased runs passes until one releases the stale allocation. Passes before it
// change nothing while the live worker stops and confirms its own replicas.
func (r *realFleet) scaleUntilReleased(want appdir.ScaleReport) {
	r.t.Helper()
	deadline := time.Now().Add(time.Minute)
	for {
		got, err := appdir.ScaleOnce(r.ctx, r.cfg)
		if err != nil {
			r.t.Fatalf("scale pass: %v", err)
		}
		if got == want {
			break
		}
		if got != (appdir.ScaleReport{}) || time.Now().After(deadline) {
			r.t.Fatalf("waiting for the stale worker to stop itself: %+v", got)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if _, err := r.alloc.Reconcile(r.ctx); err != nil {
		r.t.Fatalf("reconcile: %v", err)
	}
	r.requireNoOversubscription()
}

// allocation returns the single live allocation of a revision.
func (r *realFleet) allocation(revision string) string {
	r.t.Helper()
	var id string
	var n int
	if err := r.db.QueryRow(r.ctx, `SELECT min(allocation_id),count(*) FROM app_allocations
WHERE org_revision_id=$1 AND state IN ('intent','running','unknown','terminating')`, revision).Scan(&id, &n); err != nil || n != 1 {
		r.t.Fatalf("revision %s live allocations: %d %v", revision, n, err)
	}
	return id
}

// waitServing waits for a ready replica of the allocation, newer than generation `after`,
// whose gateway path passed at its current generation.
func (r *realFleet) waitServing(allocation string, after int64) (string, int64) {
	r.t.Helper()
	w := r.provider.worker(allocation)
	deadline := time.Now().Add(3 * time.Minute)
	for {
		var id string
		var generation int64
		err := r.db.QueryRow(r.ctx, `SELECT replica_id,generation FROM app_replicas
WHERE agent_id=$1 AND state='ready' AND gateway_path_generation=generation AND generation>$2`, allocation, after).Scan(&id, &generation)
		if err == nil {
			return id, generation
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			r.t.Fatal(err)
		}
		if w.exited() || time.Now().After(deadline) {
			r.t.Fatalf("allocation %s did not serve (exited=%v): %v\n%s", allocation, w.exited(), w.exitErr, w.stderr.String())
		}
		time.Sleep(250 * time.Millisecond)
	}
}

const fleetGatewayID = "fleet-gateway"

// session checks the grant's persisted placement against the worker that should serve it.
func (r *realFleet) session(message, allocation, revision, replica string, generation int64) (*websocket.Conn, string) {
	r.t.Helper()
	grant, err := r.f.store.IssueSessionGrant(r.ctx, r.issuer, r.f.org.ID, r.app, 600)
	if err != nil {
		r.t.Fatal(err)
	}
	conn, id := r.gw.dialSession(r.t, r.ctx, r.app, grant.Token)
	requireEcho(r.t, r.ctx, conn, message)
	var bound bool
	err = r.db.QueryRow(r.ctx, `
SELECT EXISTS (
  SELECT 1 FROM app_sessions s JOIN app_members g ON g.member_id=s.gateway_id AND g.epoch=s.gateway_epoch
  WHERE s.session_id=$1 AND s.state='connected' AND s.tenant_id=$2 AND s.app=$3
    AND s.allocation_id=$4 AND s.org_revision_id=$5 AND s.replica_id=$6 AND s.generation=$7
    AND s.gateway_id=$8
)`, id, r.f.org.ID, r.app, allocation, revision, replica, generation, fleetGatewayID).Scan(&bound)
	if err != nil || !bound {
		r.t.Fatalf("session %s is missing the expected revision, allocation, replica generation, or gateway epoch: %v", id, err)
	}
	return conn, id
}

// endSession closes the client and waits until the replica no longer holds it and has left
// the recycle, so a later pass sees settled capacity.
func (r *realFleet) endSession(conn *websocket.Conn, id string) {
	r.t.Helper()
	if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
		r.t.Fatal(err)
	}
	r.waitSessionSettlement(id)
}

func (r *realFleet) waitSessionSettlement(id string) {
	r.t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		var ended bool
		var held int
		var state string
		if err := r.db.QueryRow(r.ctx, `SELECT s.state='ended',r.held,r.state FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.session_id=$1`, id).Scan(&ended, &held, &state); err != nil {
			r.t.Fatal(err)
		}
		if ended && held == 0 && state != appdir.StateRecycling && state != appdir.StateDraining {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("session %s did not settle: ended=%v held=%d state=%s", id, ended, held, state)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// requireNoOversubscription checks capacity and allocation invariants across the fleet.
func (r *realFleet) requireNoOversubscription() {
	r.t.Helper()
	var overHeld, multiReplica, sharedSession, foreignRevision int
	if err := r.db.QueryRow(r.ctx, `SELECT
  (SELECT count(*) FROM app_replicas WHERE held>capacity OR held<0),
  (SELECT count(*) FROM (SELECT agent_id FROM app_replicas WHERE state IN ('starting','ready','draining','recycling')
     GROUP BY agent_id HAVING count(*)>1) x),
  (SELECT count(*) FROM (SELECT s.replica_id FROM app_sessions s JOIN app_replicas p ON p.replica_id=s.replica_id
     WHERE s.state<>'ended' GROUP BY s.replica_id,p.capacity HAVING count(*)>p.capacity) y),
  (SELECT count(*) FROM app_replicas p JOIN app_allocations x ON x.allocation_id=p.agent_id
     WHERE p.org_revision_id IS DISTINCT FROM x.org_revision_id)`).Scan(&overHeld, &multiReplica, &sharedSession, &foreignRevision); err != nil {
		r.t.Fatal(err)
	}
	if overHeld+multiReplica+sharedSession+foreignRevision != 0 {
		r.t.Fatalf("fleet invariant broken: over-held=%d multi-replica workers=%d oversubscribed replicas=%d cross-revision replicas=%d",
			overHeld, multiReplica, sharedSession, foreignRevision)
	}
}

// releasedExit is the control plane's refusal of a released worker's final stop receipt or
// Leave: Release revokes the worker credential before the provider terminates the process.
const releasedExit = "401 Unauthorized: valid prepared worker credential required"

// requireConfirmedStop waits for the released worker to exit after stopping its own
// containers, then for reconciliation to confirm termination from the provider listing. The
// only accepted non-zero exit is the refused receipt of an already released worker.
func (r *realFleet) requireConfirmedStop(allocation, inner string) {
	r.t.Helper()
	w := r.provider.worker(allocation)
	r.provider.mu.Lock()
	terminated := r.provider.terminated["local-proc-"+allocation]
	r.provider.mu.Unlock()
	if terminated == 0 {
		r.t.Fatalf("allocation %s stopped without a provider terminate", allocation)
	}
	if err := w.waitExit(2 * time.Minute); err != nil {
		if !strings.Contains(w.stderr.String(), releasedExit) {
			r.t.Fatalf("worker %s exit: %v\n%s", allocation, err, w.stderr.String())
		}
		r.t.Logf("released worker %s exited (%v) after its revoked credential refused its final report", allocation, err)
	}
	w.requireNoDockerResources()
	w.requireQuietStdout()
	deadline := time.Now().Add(time.Minute)
	for {
		if _, err := r.alloc.Reconcile(r.ctx); err != nil {
			r.t.Fatalf("reconcile: %v", err)
		}
		var state, detail string
		if err := r.db.QueryRow(r.ctx, `SELECT state,detail FROM app_allocations WHERE allocation_id=$1`, allocation).Scan(&state, &detail); err != nil {
			r.t.Fatal(err)
		}
		if state == appdir.AllocTerminated {
			if detail != "termination confirmed by provider listing" {
				r.t.Fatalf("allocation %s terminated without a confirmed listing: %s", allocation, detail)
			}
			var recorded string
			if err := r.db.QueryRow(r.ctx, `SELECT inner_cleanup FROM app_allocations WHERE allocation_id=$1`, allocation).Scan(&recorded); err != nil || recorded != inner {
				r.t.Fatalf("allocation %s inner cleanup %q, want %q: %v", allocation, recorded, inner, err)
			}
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("allocation %s termination was not confirmed: %s %s", allocation, state, detail)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// onlyAppContainer returns the worker's single app container.
func (r *realFleet) onlyAppContainer(w *compiledWorker) string {
	r.t.Helper()
	ids := w.appContainers()
	if len(ids) != 1 {
		r.t.Fatalf("worker %s has %d app containers, want 1", w.allocation, len(ids))
	}
	return ids[0]
}

// dockerExec runs one shell command inside a container and returns its output.
func (r *realFleet) dockerExec(container, command string) string {
	r.t.Helper()
	out, err := exec.CommandContext(r.ctx, "docker", "exec", container, "sh", "-c", command).Output()
	if err != nil {
		r.t.Fatalf("docker exec %s: %v", container, err)
	}
	return string(out)
}

func (r *realFleet) revisionSpec(spec appspec.Spec) ([]byte, string) {
	r.t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		r.t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		r.t.Fatal(err)
	}
	return raw, digest
}

// TestPgDockerPreparedFleetRealWorkers warms revision A on a real compiled worker, keeps a live
// session pinned to it while candidate B warms on a surge worker, promotes B, sends new
// sessions to B while the A session keeps echoing, then drains A and confirms its worker
// process and containers stopped. Everything is driven by ScaleOnce and Reconcile.
func TestPgDockerPreparedFleetRealWorkers(t *testing.T) {
	binary := os.Getenv("SEMA_TEST_APP_BINARY")
	if binary == "" || os.Getenv("SEMA_TEST_DOCKER") == "" {
		t.Skip("set SEMA_TEST_APP_BINARY and SEMA_TEST_DOCKER to run real prepared workers")
	}
	linkMode := os.Getenv("SEMA_TEST_WORKER_PATH") == "link"
	t.Setenv("SEMA_WORKER_LINK_GATEWAYS", "")
	// Two workers start an emulated linux/amd64 image on arm64 hosts.
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Minute)
	defer cancel()
	var listener net.Listener
	var linkGateways []string
	if linkMode {
		var err error
		listener, err = net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		linkGateways = []string{listener.Addr().String()}
	}
	f := newHostedArtifactFixture(t, ctx, linkGateways...)
	payload := bytes.Repeat([]byte{0x5a}, appartifact.ObjectChunkBytes+17)
	spec, imageProof := preparedEchoSpec(t, payload)
	// Sessions must outlive the candidate's warm-up without traffic-driven keepalive.
	spec.Session.IdleTimeoutS = 600
	app := spec.Name
	artifact := f.uploadArtifact(app, *spec.Artifacts, payload)
	secret := f.createSecretVersion(app)
	var deployed appdir.OrgApp
	f.request(http.MethodPut, "/v1/orgs/"+f.org.ID+"/apps/"+app, f.writer.Token, map[string]any{
		"spec": spec, "image_proof": imageProof, "artifact_id": artifact.ID, "secret_versions": []string{secret.ID},
	}, &deployed, 200)
	revA := deployed.ActiveRevision
	certPEM, keyPEM := (&preparedReadinessCheck{t: t, authority: f.ingressAuthority}).gatewayPEM()
	credential, err := ingress.NewGatewayClient(f.ingressCA, certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	defer credential.Close()
	if linkMode {
		cert, err := tls.X509KeyPair(certPEM, keyPEM)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(f.ingressCA) {
			t.Fatal("invalid ingress CA")
		}
		links, err := workerlink.NewGateway(workerlink.GatewayConfig{
			Certificate: cert, Roots: roots,
			Live: func(ctx context.Context, identity string) error {
				allocation, epoch, ok := ingress.ParseWorkerIdentity(identity)
				if !ok {
					return errors.New("invalid worker epoch identity")
				}
				return f.store.PreparedWorkerEpochLive(ctx, allocation, epoch)
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = links.Close() })
		go func() { _ = links.Serve(listener) }()
		credential.UseLinks(links.Dial)
	}
	loopback := httptest.NewServer(f.server.Handler())
	defer loopback.Close()
	f.prepareWithCompiledJob(binary, loopback.URL, app, revA)
	provider := newLocalProcessProvider(t, ctx, binary, loopback.URL)
	provider.linkMode = linkMode
	alloc, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{
		// Nothing renews this fixture controller; the lease outlives the test context.
		Store: f.store, Provider: provider, Cluster: "prepared-fleet", ID: "fleet-controller", TTL: 20 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.WithoutCancel(ctx)) }()
	issuer, err := f.store.IssueOrgAppSessionKey(ctx, f.owner, f.org.ID, app, "fleet session backend", 600)
	if err != nil {
		t.Fatal(err)
	}
	r := &realFleet{
		t: t, ctx: ctx, f: f, db: db, provider: provider, alloc: alloc, app: app, issuer: issuer.Token,
		cfg: appdir.ScalerConfig{Allocator: alloc, MaxAllocations: 4, IdleAfter: time.Hour, StaleGrace: 2 * time.Minute},
	}
	r.gw = startTestGateway(t, ctx, f.store, credential, fleetGatewayID)

	// 1. Warm floor on A: one real worker enrolls, verifies the bundle and passes the gateway path.
	r.scale(appdir.ScaleReport{Allocated: 1})
	allocA := r.allocation(revA)
	replicaA, generationA := r.waitServing(allocA, 0)
	if linkMode {
		worker := provider.worker(allocA)
		conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(worker.ingressPort)), time.Second)
		if err == nil {
			_ = conn.Close()
			t.Fatal("link-mode worker opened its ingress port")
		}
	}
	r.scale(appdir.ScaleReport{})

	// 2. A live session through the gateway and worker ingress is pinned to A.
	connA, sessionA := r.session("A-1", allocA, revA, replicaA, generationA)
	r.scale(appdir.ScaleReport{})

	// 3. Stage B. It cannot warm until prepared; then exactly one surge worker warms it.
	specB := spec
	specB.Session.IdleTimeoutS++
	rawB, digestB := r.revisionSpec(specB)
	opB, err := f.store.StageOrgDeploymentWithImageProof(ctx, f.writer.Token, f.org.ID, app, "fleet-b", rawB, digestB,
		[]string{secret.ID}, &imageProof)
	if err != nil {
		t.Fatal(err)
	}
	revB := opB.RevisionID
	r.scale(appdir.ScaleReport{Unallocatable: 1})
	f.prepareWithCompiledJob(binary, loopback.URL, app, revB)
	r.scale(appdir.ScaleReport{CandidateAllocated: 1})
	allocB := r.allocation(revB)
	if allocB == allocA {
		t.Fatal("the candidate reused the active revision's allocation")
	}
	if _, err := f.store.PromoteOrgDeployment(ctx, f.writer.Token, f.org.ID, app, opB.ID); !errors.Is(err, appdir.ErrCandidateUnready) {
		t.Fatalf("promoted before the surge worker served: %v", err)
	}
	replicaB, generationB := r.waitServing(allocB, 0)
	requireEcho(t, ctx, connA, "A-2 while B warms")
	r.scale(appdir.ScaleReport{})

	// 4. Promote through the API. New sessions reach B; the A session keeps echoing.
	f.request(http.MethodPost, "/v1/orgs/"+f.org.ID+"/apps/"+app+"/deployments/"+opB.ID+"/promote", f.writer.Token, nil, nil, 200)
	requireEcho(t, ctx, connA, "A-3 after promotion")
	connB, sessionB := r.session("B-1", allocB, revB, replicaB, generationB)
	// The busy A worker is stale but kept for its pinned session; B's demand needs no new worker.
	r.scale(appdir.ScaleReport{})
	if provider.worker(allocA).exited() {
		t.Fatal("the A worker stopped while its pinned session was live")
	}
	requireEcho(t, ctx, connA, "A-4 after a scale pass")

	// 5. The A session ends. Within the grace period the live A worker stops and confirms its
	// own replica; only then is A released, and its process and containers are confirmed gone.
	r.endSession(connA, sessionA)
	r.scaleUntilReleased(appdir.ScaleReport{ReleasedStale: 1})
	r.requireConfirmedStop(allocA, "confirmed")
	requireEcho(t, ctx, connB, "B-2 after A drained")

	// 6. B recycles after its session into a fresh container: a file the session left in the
	// container filesystem is gone, and the next new session is served.
	workerB := provider.worker(allocB)
	sessionContainer := r.onlyAppContainer(workerB)
	r.dockerExec(sessionContainer, "echo left-by-session-b > /tmp/previous-session")
	r.endSession(connB, sessionB)
	replicaB2, generationB2 := r.waitServing(allocB, generationB)
	if recycled := r.onlyAppContainer(workerB); recycled == sessionContainer {
		t.Fatal("the recycle reused the previous session's container")
	} else if out := r.dockerExec(recycled, "cat /tmp/previous-session 2>/dev/null; true"); strings.Contains(out, "left-by-session-b") {
		t.Fatal("the next session's container still had the previous session's file")
	}
	connB2, sessionB2 := r.session("B-3", allocB, revB, replicaB2, generationB2)
	r.scale(appdir.ScaleReport{})
	r.requireTimedStarts(allocB, replicaB2)

	// 7. Exactly two creates, one per revision, and no orphan or duplicate ledger rows.
	r.requireExactCreates(map[string]string{allocA: revA, allocB: revB})

	// 8. Operator release closes admission while the pinned B session keeps echoing,
	// then waits for the worker's stop receipt and the provider's terminal observation.
	r.cfg.MaxAllocations = 1
	statusPath := "/v1/operator/allocations/" + allocB
	f.request(http.MethodPost, statusPath+"/release", f.writer.Token, nil, nil, http.StatusUnauthorized)
	var release, retry appdir.WorkerRelease
	f.request(http.MethodPost, statusPath+"/release", admin, nil, &release, http.StatusAccepted)
	f.request(http.MethodPost, statusPath+"/release", admin, nil, &retry, http.StatusAccepted)
	if release.RequestedAt.IsZero() || !release.RequestedAt.Equal(retry.RequestedAt) {
		t.Fatalf("release receipt did not survive a retry: %+v %+v", release, retry)
	}
	// R6 MC-05: the operator reads a worker's placement copy; this single-placement worker
	// reads the platform store, so it has no placement and no copy.
	var placementCopy struct {
		Placement string                    `json:"placement"`
		Copy      *appdir.PlacementArtifact `json:"copy"`
	}
	f.request(http.MethodGet, statusPath+"/placement-copy", f.writer.Token, nil, nil, http.StatusUnauthorized)
	f.request(http.MethodGet, statusPath+"/placement-copy", admin, nil, &placementCopy, http.StatusOK)
	if placementCopy.Placement != "" || placementCopy.Copy != nil {
		t.Fatalf("single-placement worker copy: %+v", placementCopy)
	}
	f.request(http.MethodGet, "/v1/operator/allocations/alloc-unknown/placement-copy", admin, nil, nil, http.StatusNotFound)
	var releaseStatus appdir.PreparedWorkerStatus
	f.request(http.MethodGet, statusPath, admin, nil, &releaseStatus, http.StatusOK)
	if releaseStatus.Phase != "draining" || releaseStatus.ReleaseRequestedAt == nil {
		t.Fatalf("release status: %+v", releaseStatus)
	}
	statusCLI := exec.CommandContext(ctx, binary, "app", "status", "--org", f.org.ID, "--name", app)
	statusCLI.Env = append(os.Environ(), "SEMA_API_URL="+loopback.URL, "SEMA_API_KEY="+f.viewer.Token)
	statusJSON, err := statusCLI.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			t.Fatalf("compiled app status: %v: %s", err, exit.Stderr)
		}
		t.Fatalf("compiled app status: %v", err)
	}
	var cliStatus struct {
		Data appdir.OrgApp
	}
	if err := json.Unmarshal(statusJSON, &cliStatus); err != nil {
		t.Fatal(err)
	}
	detail := cliStatus.Data
	if detail.ActiveRevision != revB || detail.OpenSessions != 1 || detail.AvailableSlots != 0 || detail.Runtime == nil ||
		len(detail.Runtime.Allocations) != 1 || detail.Runtime.Allocations[0].AllocationID != allocB ||
		detail.Runtime.Allocations[0].Phase != "draining" || len(detail.Runtime.Replicas) != 1 ||
		detail.Runtime.Replicas[0].HeldSlots != 1 || detail.Runtime.Replicas[0].AvailableSlots != 0 {
		t.Fatalf("compiled status did not show the pinned session and drain: %+v %+v", detail, detail.Runtime)
	}
	r.scale(appdir.ScaleReport{})
	requireEcho(t, ctx, connB2, "still serving while the operator drains")
	r.endSession(connB2, sessionB2)
	r.scaleUntilReleased(appdir.ScaleReport{ReleasedOperator: 1})
	r.requireConfirmedStop(allocB, "confirmed")
	f.request(http.MethodGet, statusPath, admin, nil, &releaseStatus, http.StatusOK)
	if releaseStatus.Phase != "stopped" {
		t.Fatalf("final release status: %+v", releaseStatus)
	}
	r.gw.close()
}

// requireTimedStarts checks the cold-start ledger of a real worker: a cold start timed through
// every startup phase to a passed gateway probe, then a recycle to the next generation.
func (r *realFleet) requireTimedStarts(allocation, replica string) {
	r.t.Helper()
	st, err := r.f.store.PreparedWorkerStatus(r.ctx, allocation)
	if err != nil {
		r.t.Fatal(err)
	}
	var starts []appdir.ReplicaStart
	for _, row := range st.Replicas {
		if row.ID == replica {
			starts = row.Starts
		}
	}
	if len(starts) < 2 {
		r.t.Fatalf("replica %s has %d timed starts, want a cold start and a recycle: %+v", replica, len(starts), starts)
	}
	cold, recycle := starts[0], starts[1]
	if recycle.ReleaseEvidence == nil || !recycle.ReleaseEvidence.Wait.Accepted {
		r.t.Fatalf("recycle did not persist the worker's release evidence: %+v", recycle)
	}
	if cold.Kind != appdir.StartCold || cold.Outcome != appdir.StartAdmittable || cold.AdmittableSeconds == nil ||
		cold.ReadySeconds == nil || *cold.AdmittableSeconds < *cold.ReadySeconds || cold.IdleSeconds == nil {
		r.t.Fatalf("cold start was not timed to admission and first session: %+v", cold)
	}
	seen := map[string]bool{}
	var sum float64
	for _, step := range cold.Steps {
		if step.Seconds == nil || *step.Seconds < 0 {
			r.t.Fatalf("cold start step %s has no duration: %+v", step.Name, cold)
		}
		seen[step.Name] = true
		sum += *step.Seconds
	}
	for _, phase := range []appcontrol.StartupPhase{appcontrol.StartupSpec, appcontrol.StartupPull, appcontrol.StartupCreate, appcontrol.StartupApplication} {
		if !seen[string(phase)] {
			r.t.Fatalf("cold start did not time %s: %+v", phase, cold.Steps)
		}
	}
	if !seen[appdir.StepGatewayProbe] || sum < *cold.AdmittableSeconds-0.001 || sum > *cold.AdmittableSeconds+0.001 {
		r.t.Fatalf("cold start steps sum to %.3fs, admittable after %.3fs: %+v", sum, *cold.AdmittableSeconds, cold.Steps)
	}
	if recycle.Kind != appdir.StartRecycle || recycle.Outcome != appdir.StartAdmittable || recycle.Generation <= cold.Generation ||
		recycle.AdmittableSeconds == nil {
		r.t.Fatalf("recycle was not timed to the next generation: %+v", recycle)
	}
	// The worker reports each recycle step, so the recycle is split rather than one step.
	var recycled []string
	for _, step := range recycle.Steps {
		if step.Seconds == nil {
			r.t.Fatalf("recycle step %s has no duration: %+v", step.Name, recycle)
		}
		recycled = append(recycled, step.Name)
	}
	wantSteps := []string{
		string(appcontrol.StartupArtifacts), string(appcontrol.RecycleStop), string(appcontrol.RecycleBaseline),
		string(appcontrol.RecycleReplace), string(appcontrol.StartupApplication), appdir.StepGatewayProbe,
	}
	if strings.Join(recycled, ",") != strings.Join(wantSteps, ",") {
		r.t.Fatalf("recycle steps = %v, want %v", recycled, wantSteps)
	}
	// The launch is one chain from the recorded intent to the first admittable replica.
	launch := st.Launch
	if launch == nil || launch.AdmittableSeconds == nil || len(launch.Milestones) == 0 ||
		launch.Milestones[len(launch.Milestones)-1].Name != appdir.LaunchAdmittable {
		r.t.Fatalf("launch was not timed to admission: %+v", launch)
	}
	if text, err := json.Marshal(launch); err == nil {
		r.t.Logf("launch ledger for %s: %s", allocation, text)
	}
	report, err := json.Marshal(starts)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Logf("cold-start ledger for %s: %s", replica, report)
}

// requireExactCreates checks the provider saw one create per expected allocation and the
// ledger holds no orphan or extra allocation.
func (r *realFleet) requireExactCreates(want map[string]string) {
	r.t.Helper()
	r.provider.mu.Lock()
	creates := append([]appdir.CreateRequest(nil), r.provider.creates...)
	r.provider.mu.Unlock()
	if len(creates) != len(want) {
		r.t.Fatalf("provider creates: %d, want %d", len(creates), len(want))
	}
	for _, c := range creates {
		if want[c.AllocationID] != c.Revision {
			r.t.Fatalf("create %s for revision %s was not expected", c.AllocationID, c.Revision)
		}
	}
	var rows, orphans int
	if err := r.db.QueryRow(r.ctx, `SELECT count(*),count(*) FILTER (WHERE orphan) FROM app_allocations WHERE cluster='prepared-fleet'`).Scan(&rows, &orphans); err != nil {
		r.t.Fatal(err)
	}
	if rows != len(want) || orphans != 0 {
		r.t.Fatalf("ledger rows %d (orphans %d), want %d", rows, orphans, len(want))
	}
}
