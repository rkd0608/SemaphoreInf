package appdir

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"log/slog"
	"slices"

	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// bufLogger captures one line per record so tests can assert controller logging.
type bufLogger struct {
	mu  sync.Mutex
	out []string
}

func (b *bufLogger) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&lockedWriter{b: b}, &slog.HandlerOptions{Level: slog.LevelInfo}))
}

func (b *bufLogger) has(substr string) bool {
	return b.count(substr) > 0
}

func (b *bufLogger) hasAttr(key, value string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	needle := key + "=" + value
	for _, line := range b.out {
		for from := 0; ; {
			at := strings.Index(line[from:], needle)
			if at < 0 {
				break
			}
			at += from
			end := at + len(needle)
			if end == len(line) || line[end] == ' ' || line[end] == '\n' {
				return true
			}
			from = at + 1 // advance past this partial match
		}
	}
	return false
}

// count sums how many captured lines contain substr.
func (b *bufLogger) count(substr string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := 0
	for _, line := range b.out {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

func (b *bufLogger) lines() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.out)
}

type lockedWriter struct{ b *bufLogger }

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.b.mu.Lock()
	w.b.out = append(w.b.out, string(p))
	w.b.mu.Unlock()
	return len(p), nil
}

// preparedFake is the injected provider for dedicated workers. It records the exact revision
// each allocation was created for.
type preparedFake struct {
	*fakeProvider
	mu        sync.Mutex
	revisions map[string]string
}

func (p *preparedFake) PreparedWorkerCapabilities() PreparedWorkerCapabilities {
	return PreparedWorkerCapabilities{
		VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true, UDPIngress: true,
	}
}

func (p *preparedFake) CreatePreparedRevision(ctx context.Context, req CreateRequest) (CreateResult, error) {
	p.mu.Lock()
	p.revisions[req.AllocationID] = req.Revision
	p.mu.Unlock()
	return p.Create(ctx, req)
}

type placementCheckedFake struct {
	*preparedFake
	gpu  appspec.GPU
	caps PreparedWorkerCapabilities
}

func (p *placementCheckedFake) PreparedWorkerCapabilities() PreparedWorkerCapabilities {
	return p.caps
}

func (p *placementCheckedFake) CheckPreparedPlacement(spec appspec.Spec) error {
	if spec.GPU != p.gpu {
		return ErrPlacementUnavailable
	}
	return nil
}

func TestPgPreparedPlacementRefusesBeforeRecordingIntent(t *testing.T) {
	provider := &placementCheckedFake{
		preparedFake: &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}},
		gpu:          appspec.GPU{Type: "H100", Count: 1},
	}
	provider.caps = provider.preparedFake.PreparedWorkerCapabilities()
	f := newPreparedFleetWith(t, provider)
	view, err := f.s.OrgApp(f.ctx, f.key, f.org, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	media := f.spec
	media.Protocol = "webrtc"
	media.WebRTC = &appspec.WebRTC{ICEUDPPort: 40000}
	candidate, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp,
		"incompatible-profile", f.specJSON(media), f.digest(media), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(candidate.RevisionID)
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, view.ActiveRevision, 2); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("explicit active placement: %v", err)
	}
	if _, err := f.alloc.AllocateCandidateSurge(f.ctx, f.org, fleetApp, candidate.RevisionID, 2); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("explicit candidate placement: %v", err)
	}
	report, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Unallocatable != 2 || report.Allocated != 0 || report.CandidateAllocated != 0 {
		t.Fatalf("scale with incompatible profile: %+v %v", report, err)
	}
	provider.gpu = appspec.GPU{}
	eligible := provider.caps
	for _, tc := range []struct {
		name    string
		disable func(*PreparedWorkerCapabilities)
	}{
		{"VM isolation", func(c *PreparedWorkerCapabilities) { c.VMIsolation = false }},
		{"private network", func(c *PreparedWorkerCapabilities) { c.PrivateNetwork = false }},
		{"worker identity", func(c *PreparedWorkerCapabilities) { c.InstanceIdentity = false }},
		{"pinned image", func(c *PreparedWorkerCapabilities) { c.CustomImages = false }},
	} {
		provider.caps = eligible
		tc.disable(&provider.caps)
		if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, view.ActiveRevision, 2); !errors.Is(err, ErrPlacementUnavailable) {
			t.Fatalf("placement without %s: %v", tc.name, err)
		}
	}
	provider.caps = eligible
	provider.caps.UDPIngress = false
	if _, err := f.alloc.AllocateCandidateSurge(f.ctx, f.org, fleetApp, candidate.RevisionID, 2); !errors.Is(err, ErrPlacementUnavailable) {
		t.Fatalf("WebRTC candidate without UDP: %v", err)
	}
	volumeConfig := f.alloc.cfg
	volumeConfig.CacheVolumesPerOrg = 1
	if _, err := NewAllocator(f.ctx, volumeConfig); err == nil {
		t.Fatal("accepted cache-volume config on a provider without volume support")
	}
	var allocations int
	if err := f.s.pool.QueryRow(f.ctx, "SELECT count(*) FROM app_allocations").Scan(&allocations); err != nil ||
		allocations != 0 || len(provider.revisions) != 0 {
		t.Fatalf("placement refusal wrote an intent or reached provider: %d %d %v", allocations, len(provider.revisions), err)
	}
	// A WebSocket revision needs no UDP capability.
	alloc, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, view.ActiveRevision, 2)
	if err != nil || alloc.Ref == "" || provider.revisions[alloc.ID] != view.ActiveRevision {
		t.Fatalf("matching profile did not launch the exact revision: %+v %v", alloc, err)
	}
}

// preparedFleet is one organization app served by prepared revisions on real PostgreSQL.
type preparedFleet struct {
	t        *testing.T
	ctx      context.Context
	s        *Store
	provider *preparedFake
	alloc    *Allocator
	key, org string
	spec     appspec.Spec
	proof    *appspec.ImageProof
	cfg      ScalerConfig
	seq      int
}

const fleetApp = "echo"

func newPreparedFleet(t *testing.T, maxReplicas ...int) *preparedFleet {
	t.Helper()
	provider := &preparedFake{fakeProvider: newFake(), revisions: map[string]string{}}
	f := newPreparedFleetWith(t, provider, maxReplicas...)
	f.provider = provider
	return f
}

// newPreparedFleetWith deploys and prepares the fleet app with the given provider.
func newPreparedFleetWith(t *testing.T, provider PreparedRevisionProvider, maxReplicas ...int) *preparedFleet {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	const migrations = "../../../infra/migrations/"
	if err := s.Migrate(ctx, migrations+"0027_app_artifact_preparation.sql", migrations+"0103_artifact_preparation_attempts.sql", migrations+"0104_allocation_weight_progress.sql", migrations+"0028_app_worker_enrollment.sql",
		migrations+"0029_app_worker_readiness.sql", migrations+"0035_replica_timeline.sql", migrations+"0036_allocation_timeline.sql", migrations+"0045_prepared_fleet_order.sql",
		migrations+"0051_worker_private_route.sql", migrations+"0063_worker_route_reach.sql", migrations+"0053_placement_blocks.sql",
		migrations+"0066_worker_replacements.sql", migrations+"0100_replacement_allocation.sql", migrations+"0105_revision_start_guard.sql", migrations+"0106_revision_image_cuda.sql"); err != nil {
		t.Fatal(err)
	}
	key, _, err := s.IssueLocalIdentity(ctx, "fleet-owner", "fleet-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "fleet")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec(fleetApp, raw)
	if err != nil {
		t.Fatal(err)
	}
	rawProof, err := os.ReadFile("../../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(rawProof, &proof); err != nil {
		t.Fatal(err)
	}
	spec.Image = fmt.Sprintf("python@sha256:%x", sha256.Sum256(proof.Root))
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights", Size: 1, SHA256: "sha256:" + strings.Repeat("cd", 32)},
	}}
	if len(maxReplicas) > 0 {
		spec.Scaling.MaxReplicas = maxReplicas[0]
	}
	f := &preparedFleet{t: t, ctx: ctx, s: s, alloc: newAllocator(t, s, provider), key: key, org: org.ID, spec: spec, proof: &proof}
	f.cfg = ScalerConfig{Allocator: f.alloc, MaxAllocations: 8, IdleAfter: time.Hour}
	deployed, err := s.DeployOrgAppWithImageProof(ctx, key, org.ID, fleetApp, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(deployed.ActiveRevision)
	return f
}

func (f *preparedFleet) specJSON(spec appspec.Spec) []byte {
	f.t.Helper()
	raw, err := json.Marshal(spec)
	if err != nil {
		f.t.Fatal(err)
	}
	return raw
}

func (f *preparedFleet) digest(spec appspec.Spec) string {
	f.t.Helper()
	d, err := spec.Digest()
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

// prepare records a finished artifact preparation for the revision, as the operator's
// preparation job would after verifying the bundle.
func (f *preparedFleet) prepare(revision string) {
	f.t.Helper()
	_, err := f.s.pool.Exec(f.ctx, `
INSERT INTO app_org_artifact_preparation (org_id,app,revision_id,job_id,token_hash,spec_sha256,artifact_sha256,expires_at,prepared_at)
SELECT v.org_id,v.app,v.revision_id,'prep_'||v.revision_id,'hash_'||v.revision_id,v.spec_sha256,$2,now()+interval '1 hour',now()
FROM app_org_revisions v WHERE v.revision_id=$1`, revision, f.artifactDigest())
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *preparedFleet) artifactDigest() string {
	d, err := f.spec.Artifacts.Digest()
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

// stage stages a distinct candidate revision and prepares it.
func (f *preparedFleet) stage(name string) OrgDeployment {
	f.t.Helper()
	f.seq++
	spec := f.spec
	spec.Session.IdleTimeoutS += f.seq
	op, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, name, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		f.t.Fatal(err)
	}
	f.prepare(op.RevisionID)
	return op
}

func (f *preparedFleet) deployPreparedApp(key, org, app, gpuType string) string {
	f.t.Helper()
	spec := f.spec
	spec.Name = app
	deployed, err := f.s.DeployOrgAppWithImageProof(f.ctx, key, org, app, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		f.t.Fatal(err)
	}
	if gpuType != "" {
		// The organization deploy API is CPU-only. Seed an exact GPU spec in the
		// disposable directory before its preparation, for the fake provider only.
		spec.GPU = appspec.GPU{Type: gpuType, Count: 1}
		raw, digest := f.specJSON(spec), f.digest(spec)
		f.exec("UPDATE app_org_revisions SET spec=$2,spec_sha256=$3 WHERE revision_id=$1", deployed.ActiveRevision, raw, digest)
		f.exec("UPDATE app_registry SET spec=$2,spec_sha256=$3 WHERE app=$1", app, raw, digest)
	}
	f.prepare(deployed.ActiveRevision)
	return deployed.ActiveRevision
}

func TestPgPreparedScalerSharesCapacityAcrossOrganizations(t *testing.T) {
	f := newPreparedFleet(t)
	f.deployPreparedApp(f.key, f.org, "alpha", "")
	// Seed the last-turn ledger for the first organization before the newcomer exists.
	f.cfg.MaxAllocations = 1
	f.scale(ScaleReport{Allocated: 1})
	var firstID string
	if err := f.s.pool.QueryRow(f.ctx, "SELECT allocation_id FROM app_allocations WHERE state='running'").Scan(&firstID); err != nil {
		t.Fatal(err)
	}
	if err := f.alloc.Release(f.ctx, firstID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	key, _, err := f.s.IssueLocalIdentity(f.ctx, "new-fleet-owner", "new-fleet-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := f.s.CreateOrganization(f.ctx, key, "new fleet")
	if err != nil {
		t.Fatal(err)
	}
	f.deployPreparedApp(key, org.ID, "zulu", "")
	// Rejoin the same controller after a restart. The newly competing organization
	// gets the only available slot, even though the incumbent owns both earlier app names.
	f.alloc = newAllocator(t, f.s, f.provider)
	f.cfg.Allocator = f.alloc
	f.scale(ScaleReport{Allocated: 1})
	var allocatedOrg string
	if err := f.s.pool.QueryRow(f.ctx, "SELECT org_id FROM app_allocations WHERE state='running'").Scan(&allocatedOrg); err != nil || allocatedOrg != org.ID {
		t.Fatalf("the older turn should win after restart: %q %v", allocatedOrg, err)
	}
	// Both organizations want more room. The next two slots go to different
	// organizations, even though the first could use both for its two apps.
	gateway, err := f.s.Join(f.ctx, KindGateway, "fairness-gateway", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.s.AddWaiter(f.ctx, gateway, "zulu", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	f.cfg.MaxAllocations = 3
	f.scale(ScaleReport{Allocated: 2})
	var incumbent, newcomer int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FILTER (WHERE org_id=$1), count(*) FILTER (WHERE org_id=$2)
FROM app_allocations WHERE state='running'`, f.org, org.ID).Scan(&incumbent, &newcomer); err != nil || incumbent != 1 || newcomer != 2 {
		t.Fatalf("expected one new worker per organization: incumbent=%d newcomer=%d err=%v", incumbent, newcomer, err)
	}
}

// scale runs one scaler pass, then reconciles as RunScaler's next pass would, so a released
// worker's row moves from terminating to terminated only once the provider confirms it.
func (f *preparedFleet) scale(want ScaleReport) {
	f.t.Helper()
	got, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || got != want {
		f.t.Fatalf("scale pass: got %+v %v, want %+v", got, err, want)
	}
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		f.t.Fatal(err)
	}
}

// open lists running or ambiguous allocations by revision.
func (f *preparedFleet) open() map[string][]string {
	f.t.Helper()
	rows, err := f.s.pool.Query(f.ctx, `SELECT org_revision_id,allocation_id FROM app_allocations
WHERE state IN ('intent','running','unknown','terminating') ORDER BY created_at`)
	if err != nil {
		f.t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var revision, id string
		if err := rows.Scan(&revision, &id); err != nil {
			f.t.Fatal(err)
		}
		out[revision] = append(out[revision], id)
	}
	return out
}

// ready enrolls the allocation's worker and brings its replica to ready through the
// readiness trigger, as a joined, artifact-verified epoch would.
func (f *preparedFleet) ready(allocation, replica string) Member {
	f.t.Helper()
	var ref, revision, specSHA, app string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT provider_ref,org_revision_id,spec_sha256,app FROM app_allocations WHERE allocation_id=$1`,
		allocation).Scan(&ref, &revision, &specSHA, &app); err != nil {
		f.t.Fatal(err)
	}
	m, err := f.s.Join(f.ctx, KindAgent, allocation, "127.0.0.1", time.Hour)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `
INSERT INTO app_worker_enrollment (allocation_id,provider_ref,challenge,challenge_expires_at,public_key,agent_epoch,artifact_verified_epoch,artifact_verified_at)
VALUES ($1,$2,'wn_'||$1,now(),'key-'||$1,$3,$3,now())`, allocation, ref, m.Epoch); err != nil {
		f.t.Fatal(err)
	}
	tag, err := f.s.pool.Exec(f.ctx, `
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id,ingress_identity,updated_at)
VALUES ($1,$2,$3,$4,$5,'https://127.0.0.1:18443',1,false,'ready',$6,$7,now()-interval '1 day')`,
		replica, app, specSHA, allocation, m.Epoch, revision, ingress.WorkerIdentity(allocation, m.Epoch))
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("readiness trigger refused the replica: %v", err)
	}
	return m
}

func (f *preparedFleet) exec(sql string, args ...any) {
	f.t.Helper()
	if _, err := f.s.pool.Exec(f.ctx, sql, args...); err != nil {
		f.t.Fatal(err)
	}
}

func TestPgPreparedFleetWarmsCandidatePromotesAndDrains(t *testing.T) {
	f := newPreparedFleet(t)
	active := func() OrgApp {
		app, err := f.s.OrgApp(f.ctx, f.key, f.org, fleetApp)
		if err != nil {
			t.Fatal(err)
		}
		return app
	}
	revA := active().ActiveRevision
	f.scale(ScaleReport{Allocated: 1})
	f.scale(ScaleReport{})
	allocA := f.open()[revA][0]
	f.ready(allocA, "replica-a")

	// A staged candidate gets exactly one surge worker and is never mistaken for stale.
	opB := f.stage("b")
	f.scale(ScaleReport{CandidateAllocated: 1})
	f.scale(ScaleReport{})
	allocB := f.open()[opB.RevisionID]
	if len(allocB) != 1 || f.provider.revisions[allocB[0]] != opB.RevisionID {
		t.Fatalf("candidate surge was not one worker for the exact revision: %v %v", allocB, f.provider.revisions)
	}
	// The allocation transaction rechecks each role: no surge for the active revision and no
	// scale-out for the candidate.
	if _, err := f.alloc.AllocateCandidateSurge(f.ctx, f.org, fleetApp, revA, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("surge allocated the active revision: %v", err)
	}
	if _, err := f.alloc.AllocatePreparedRevision(f.ctx, f.org, fleetApp, opB.RevisionID, 2); !errors.Is(err, ErrNotFound) {
		t.Fatalf("scale-out allocated the unpromoted candidate: %v", err)
	}
	if _, err := f.alloc.AllocateCandidateSurge(f.ctx, f.org, fleetApp, opB.RevisionID, 2); !errors.Is(err, ErrNoCapacity) {
		t.Fatalf("a second surge worker was allocated: %v", err)
	}

	// Promotion waits for a ready candidate that passed the gateway-path probe.
	if _, err := f.s.PromoteOrgDeployment(f.ctx, f.key, f.org, fleetApp, opB.ID); !errors.Is(err, ErrCandidateUnready) {
		t.Fatalf("promoted without a ready candidate: %v", err)
	}
	f.ready(allocB[0], "replica-b")
	if _, err := f.s.PromoteOrgDeployment(f.ctx, f.key, f.org, fleetApp, opB.ID); !errors.Is(err, ErrCandidateUnready) {
		t.Fatalf("promoted before the gateway-path probe: %v", err)
	}
	f.exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id='replica-b'`)
	// A session stays pinned to A through the promotion.
	f.exec(`UPDATE app_replicas SET held=1 WHERE replica_id='replica-a'`)
	if _, err := f.s.PromoteOrgDeployment(f.ctx, f.key, f.org, fleetApp, opB.ID); err != nil {
		t.Fatal(err)
	}
	// One session on each revision: only B's counts as demand for B (desired stays 1), and the
	// busy A worker is kept for its pinned session.
	f.exec(`UPDATE app_replicas SET held=1 WHERE replica_id='replica-b'`)
	f.scale(ScaleReport{})
	if open := f.open(); len(open[revA]) != 1 || len(open[opB.RevisionID]) != 1 {
		t.Fatalf("promotion changed supply: %v", open)
	}
	f.exec(`UPDATE app_replicas SET held=0 WHERE replica_id IN ('replica-a','replica-b')`)
	f.scale(ScaleReport{ReleasedStale: 1})
	if open := f.open(); len(open[revA]) != 0 || len(open[opB.RevisionID]) != 1 || f.provider.running() != 1 {
		t.Fatalf("drained revision was not released exactly once: %v running=%d", open, f.provider.running())
	}

	// A superseded candidate's worker is released and the new candidate warms in its place.
	opC := f.stage("c")
	f.scale(ScaleReport{CandidateAllocated: 1})
	opD := f.stage("d")
	f.scale(ScaleReport{ReleasedStale: 1, CandidateAllocated: 1})
	if open := f.open(); len(open[opC.RevisionID]) != 0 || len(open[opD.RevisionID]) != 1 {
		t.Fatalf("supersession left the wrong candidate warm: %v", open)
	}
	// Cancelling releases the candidate's worker; nothing warms afterwards.
	if _, err := f.s.CancelOrgDeployment(f.ctx, f.key, f.org, fleetApp, opD.ID); err != nil {
		t.Fatal(err)
	}
	f.scale(ScaleReport{ReleasedStale: 1})
	f.scale(ScaleReport{})

	// Without budget room the surge is refused and counted, and nothing is created.
	opE := f.stage("e")
	f.cfg.MaxAllocations = 1
	creates := f.provider.creates
	f.scale(ScaleReport{SurgeRefused: 1})
	if f.provider.creates != creates {
		t.Fatal("a refused surge reached the provider")
	}
	f.cfg.MaxAllocations = 8
	if _, err := f.s.CancelOrgDeployment(f.ctx, f.key, f.org, fleetApp, opE.ID); err != nil {
		t.Fatal(err)
	}

	// Pause keeps warmth; suspend drains and releases; resume restores the warm floor.
	for _, step := range []struct {
		action string
		want   ScaleReport
	}{{"pause", ScaleReport{}}, {"suspend", ScaleReport{ReleasedStale: 1}}, {"resume", ScaleReport{Allocated: 1}}} {
		if _, err := f.s.SetOrgAppTraffic(f.ctx, f.key, f.org, fleetApp, step.action); err != nil {
			t.Fatalf("%s: %v", step.action, err)
		}
		f.scale(step.want)
	}
	if open := f.open(); len(open[opB.RevisionID]) != 1 || len(open) != 1 {
		t.Fatalf("resume did not restore exactly the warm floor: %v", open)
	}
}

func TestPgPreparedFleetScalesOnWaitersAndRetiresIdleSurplus(t *testing.T) {
	f := newPreparedFleet(t)
	app, err := f.s.OrgApp(f.ctx, f.key, f.org, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	revision := app.ActiveRevision
	f.scale(ScaleReport{Allocated: 1})
	gateway, err := f.s.Join(f.ctx, KindGateway, "fleet-gateway", "127.0.0.1", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	// Three waiting sessions on one-session replicas want three workers, bounded by max_replicas.
	for range 3 {
		if _, err := f.s.AddWaiter(f.ctx, gateway, fleetApp, time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	f.scale(ScaleReport{Allocated: 1})
	f.scale(ScaleReport{})
	ids := f.open()[revision]
	if len(ids) != f.spec.Scaling.MaxReplicas {
		t.Fatalf("scale-up exceeded or missed max_replicas: %v", ids)
	}
	for i, id := range ids {
		f.ready(id, fmt.Sprintf("replica-%d", i))
	}
	// While sessions wait nothing is retired; once they are gone, one idle surplus worker is.
	f.cfg.IdleAfter = time.Second
	f.scale(ScaleReport{})
	f.exec(`DELETE FROM app_waiters`)
	f.scale(ScaleReport{Retired: 1})
	f.scale(ScaleReport{})
	if open := f.open(); len(open[revision]) != 1 || f.provider.running() != 1 {
		t.Fatalf("idle retirement went below the warm floor or skipped release: %v running=%d", open, f.provider.running())
	}
}

// promote readies the staged candidate's surge worker, records its gateway-path probe and
// promotes it, returning the candidate's allocation.
func (f *preparedFleet) promote(op OrgDeployment, replica string) string {
	f.t.Helper()
	f.scale(ScaleReport{CandidateAllocated: 1})
	ids := f.open()[op.RevisionID]
	if len(ids) != 1 {
		f.t.Fatalf("candidate allocations: %v", ids)
	}
	f.ready(ids[0], replica)
	f.exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id=$1`, replica)
	if _, err := f.s.PromoteOrgDeployment(f.ctx, f.key, f.org, fleetApp, op.ID); err != nil {
		f.t.Fatal(err)
	}
	return ids[0]
}

func (f *preparedFleet) innerCleanup(allocation string) string {
	f.t.Helper()
	var state, inner string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT state,inner_cleanup FROM app_allocations WHERE allocation_id=$1`, allocation).Scan(&state, &inner); err != nil {
		f.t.Fatal(err)
	}
	if state != AllocTerminated {
		f.t.Fatalf("allocation %s is %s, not terminated", allocation, state)
	}
	return inner
}

func TestPgStaleWorkerStopsItselfBeforeRelease(t *testing.T) {
	f := newPreparedFleet(t)
	f.cfg.StaleGrace = time.Minute
	app, err := f.s.OrgApp(f.ctx, f.key, f.org, fleetApp)
	if err != nil {
		t.Fatal(err)
	}
	f.scale(ScaleReport{Allocated: 1})
	allocA := f.open()[app.ActiveRevision][0]
	f.ready(allocA, "replica-a")
	f.exec(`UPDATE app_replicas SET held=1 WHERE replica_id='replica-a'`)
	f.promote(f.stage("b"), "replica-b")
	staleSince := func(id string) bool {
		t.Helper()
		var marked bool
		if err := f.s.pool.QueryRow(f.ctx, `SELECT stale_since IS NOT NULL FROM app_allocations WHERE allocation_id=$1`, id).Scan(&marked); err != nil {
			t.Fatal(err)
		}
		return marked
	}
	// A session pinned to the stale worker keeps it, and its grace has not started.
	f.scale(ScaleReport{})
	if staleSince(allocA) {
		t.Fatal("grace started while a session was pinned")
	}
	// Once empty, the live worker gets the grace period to stop its own replica.
	f.exec(`UPDATE app_replicas SET held=0 WHERE replica_id='replica-a'`)
	f.scale(ScaleReport{})
	if !staleSince(allocA) || len(f.open()) != 2 {
		t.Fatalf("a live worker was released before it could stop itself: %v", f.open())
	}
	// The worker closes the replica and confirms it; the next pass releases the allocation.
	f.exec(`UPDATE app_replicas SET state='removed', stop_confirmed=true WHERE replica_id='replica-a'`)
	f.scale(ScaleReport{ReleasedStale: 1})
	if inner := f.innerCleanup(allocA); inner != "confirmed" {
		t.Fatalf("worker-confirmed stop recorded as %q", inner)
	}

	// A lapsed lease means the worker cannot stop itself: the controller retires it at once.
	allocB := f.open()[f.active()][0]
	f.promote(f.stage("c"), "replica-c")
	f.exec(`UPDATE app_members SET expires_at=now()-interval '1 second' WHERE member_id=$1`, allocB)
	f.scale(ScaleReport{ReleasedStale: 1})
	if inner := f.innerCleanup(allocB); inner != "unobserved" {
		t.Fatalf("controller-retired worker recorded as %q", inner)
	}

	// A live worker that does not stop within the grace period is retired by the controller.
	allocC := f.open()[f.active()][0]
	f.promote(f.stage("d"), "replica-d")
	f.scale(ScaleReport{})
	f.exec(`UPDATE app_allocations SET stale_since=now()-interval '2 minutes' WHERE allocation_id=$1`, allocC)
	f.scale(ScaleReport{ReleasedStale: 1})
	if inner := f.innerCleanup(allocC); inner != "unobserved" {
		t.Fatalf("grace-expired worker recorded as %q", inner)
	}
	if open := f.open(); len(open) != 1 {
		t.Fatalf("stale workers left open: %v", open)
	}
}

func (f *preparedFleet) active() string {
	f.t.Helper()
	app, err := f.s.OrgApp(f.ctx, f.key, f.org, fleetApp)
	if err != nil {
		f.t.Fatal(err)
	}
	return app.ActiveRevision
}

type preparedQuotaRejectingProvider struct {
	*preparedFake
	rejections int
}

func (p *preparedQuotaRejectingProvider) CreatePreparedRevision(ctx context.Context, req CreateRequest) (CreateResult, error) {
	if req.App == fleetApp {
		p.rejections++
		return CreateResult{}, fmt.Errorf("%w: provider detail excluded from the ledger", ProviderQuotaExceeded)
	}
	return p.preparedFake.CreatePreparedRevision(ctx, req)
}

func TestPgProviderQuotaRefusalLeavesCapacityForAnotherApp(t *testing.T) {
	p := &preparedQuotaRejectingProvider{preparedFake: &preparedFake{
		fakeProvider: newFake(), revisions: map[string]string{},
	}}
	f := newPreparedFleetWith(t, p)
	f.deployPreparedApp(f.key, f.org, "zulu", "")
	f.cfg.MaxAllocations = 1
	report, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil || report != (ScaleReport{Allocated: 1, ProviderFailures: ProviderCreateFailures{Quota: 1}}) {
		t.Fatalf("refusal must leave a slot and count only the actual allocation: %+v %v", report, err)
	}
	var state, detail string
	if err := f.s.pool.QueryRow(f.ctx, "SELECT state,detail FROM app_allocations WHERE app=$1", fleetApp).Scan(&state, &detail); err != nil ||
		state != AllocFailed || detail != ProviderQuotaExceeded.Error() || p.rejections != 1 || p.running() != 1 {
		t.Fatalf("unexpected provider failure state=%s detail=%q rejections=%d running=%d: %v", state, detail, p.rejections, p.running(), err)
	}
}

// TestPgPreparedFleetWarmStartNoCapacityIsCounted pins the R7 starvation signal: a warm
// start whose placement has no usable capacity must be counted, logged once and exported,
// not return three empty arrays (R7 run s5-20261123-1556-a3bc).
func TestPgPreparedFleetWarmStartNoCapacityIsCounted(t *testing.T) {
	f := newPreparedFleet(t)
	f.deployPreparedApp(f.key, f.org, "alpha", "")
	var logs bufLogger
	f.alloc.cfg.Logger = logs.logger()

	// Fill the warm floors (baseline echo + alpha) with no reconcile, so no worker ever
	// enrolls — exactly the R7 shape.
	for range 2 {
		if _, err := ScaleOnce(f.ctx, f.cfg); err != nil {
			t.Fatal(err)
		}
	}

	// Real demand for a second alpha replica: two queued waiters drive desired past the
	// one warm worker.
	gateway, err := f.s.Join(f.ctx, KindGateway, "starve-gateway", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := f.s.AddWaiter(f.ctx, gateway, "alpha", time.Minute); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := ScaleOnce(f.ctx, f.cfg); err != nil || got.Allocated != 1 {
		t.Fatalf("second warm start: got %+v %v, want Allocated 1", got, err)
	}

	// Release the newest still-running worker (terminated rows remain listed) without
	// reconciling: the dead worker keeps its revision slot while demand waits — the R7
	// starvation shape. The next warm start must be counted, not silent.
	all, err := f.alloc.Allocations(f.ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	second := ""
	for _, x := range all {
		if x.State == "running" {
			second = x.ID
		}
	}
	if second == "" {
		t.Fatalf("no running alpha allocation: %v", all)
	}
	if err := f.alloc.Release(f.ctx, second); err != nil {
		t.Fatal(err)
	}
	got, err := ScaleOnce(f.ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got.NoCapacity != 1 {
		t.Fatalf("starved warm start: got %+v, want NoCapacity 1", got)
	}
	const slotWait = "slot bound fully held"
	if !logs.has(slotWait) || !logs.hasAttr("app", "alpha") {
		t.Fatalf("starvation was not logged with the app: lines=%q", logs.lines())
	}

	// Still starved on the next pass (the released worker keeps its slot): the warning
	// stays once per episode.
	if got, err := ScaleOnce(f.ctx, f.cfg); err != nil || got.NoCapacity != 1 {
		t.Fatalf("second starved pass: got %+v %v", got, err)
	}
	if n := logs.count(slotWait); n != 1 {
		t.Fatalf("warn fired %d times in one episode, want 1", n)
	}

	// Reconcile confirms the release; the freed slot lets the warm start succeed and ends
	// the episode. Releasing again starves a fresh episode, which warns a second time —
	// proving the success cleared the first episode's flag. (Both episodes starve the same
	// allocator; the fleet-wide cross-placement clear loop is not covered by these tests.)
	if _, err := f.alloc.Reconcile(f.ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := ScaleOnce(f.ctx, f.cfg); err != nil || got.Allocated != 1 || got.NoCapacity != 0 {
		t.Fatalf("post-reconcile pass: got %+v %v, want Allocated 1", got, err)
	}
	if n := logs.count(slotWait); n != 1 {
		t.Fatalf("warn should stay at 1 after a successful create, got %d", n)
	}
	all, err = f.alloc.Allocations(f.ctx, "alpha")
	if err != nil {
		t.Fatal(err)
	}
	second = ""
	for _, x := range all {
		if x.State == "running" {
			second = x.ID
		}
	}
	if second == "" {
		t.Fatalf("no running alpha allocation: %v", all)
	}
	if err := f.alloc.Release(f.ctx, second); err != nil {
		t.Fatal(err)
	}
	if got, err := ScaleOnce(f.ctx, f.cfg); err != nil || got.NoCapacity != 1 {
		t.Fatalf("second-episode pass: got %+v %v", got, err)
	}
	if n := logs.count(slotWait); n != 2 {
		t.Fatalf("fresh episode should warn again: got %d warns, want 2", n)
	}

	// The controller's scale_decisions metric exports the signal.
	m, _ := newControllerMetrics(t)
	m.observeScale(got, nil, time.Second)
	if exported := testutil.ToFloat64(m.scaleDecisions.WithLabelValues("no_capacity")); exported != float64(got.NoCapacity) {
		t.Fatalf("scale_decisions no_capacity = %v, want %d", exported, got.NoCapacity)
	}
}
