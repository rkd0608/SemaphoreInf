package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// gatedPlacementStore holds each copy until released, and records what it was asked to copy.
type gatedPlacementStore struct {
	mu      sync.Mutex
	targets []PlacementTarget
	release chan struct{}
	fail    error
}

func (g *gatedPlacementStore) Copy(ctx context.Context, target PlacementTarget) (PlacementCopyResult, error) {
	g.mu.Lock()
	g.targets = append(g.targets, target)
	g.mu.Unlock()
	select {
	case <-g.release:
	case <-ctx.Done():
		return PlacementCopyResult{}, ctx.Err()
	}
	if g.fail != nil {
		return PlacementCopyResult{}, g.fail
	}
	return PlacementCopyResult{
		ObjectRef: "release-artifacts/" + target.Organization + "/" + target.App,
		ImageRef:  "cr.nebius.example.test/placement/echo@" + target.ImageDigest,
	}, nil
}

func (g *gatedPlacementStore) calls() []PlacementTarget {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]PlacementTarget(nil), g.targets...)
}

// nebiusOnlyWithStore activates a Nebius-only revision and gives the fixture's Nebius placement
// its own artifact store, so every start must go to the placement that needs a copy.
func nebiusOnlyWithStore(t *testing.T, f *fleetFixture, store PlacementStore) {
	t.Helper()
	if err := f.s.Migrate(f.ctx, "../../../infra/migrations/0067_placement_artifacts.sql",
		"../../../infra/migrations/0068_allocation_catalog_placement.sql", "../../../infra/migrations/0070_placement_image_ref.sql",
		"../../../infra/migrations/0071_placement_copy_cleanup.sql"); err != nil {
		t.Fatal(err)
	}
	for i := range f.fleet.placements {
		f.fleet.placements[i].Allocator.cfg.Placement = f.fleet.placements[i].Name
		if f.fleet.placements[i].Name == "nebius-l40s" {
			f.fleet.placements[i].Provider = "nebius"
			f.fleet.placements[i].Artifacts = store
		}
	}
	spec := f.spec
	spec.Placement = &appspec.Placement{Providers: []string{"nebius"}}
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, "nebius-copy", f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(staged.RevisionID)
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_org_revision_state SET active_revision_id=$1, desired_revision_id=$1 WHERE org_id=$2 AND app=$3`,
		staged.RevisionID, f.org, fleetApp); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(f.ctx, `UPDATE app_registry SET spec=$2::jsonb WHERE app=$1`, fleetApp, string(f.specJSON(spec))); err != nil {
		t.Fatal(err)
	}
}

// runImage is the image reference a revision's workers run.
func (f *preparedFleet) runImage(revision string) string {
	f.t.Helper()
	var ref string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT coalesce(resolved_image->>'reference', spec->>'image') FROM app_org_revisions WHERE revision_id=$1`, revision).Scan(&ref); err != nil {
		f.t.Fatal(err)
	}
	return ref
}

func TestPgFleetCopiesArtifactsBeforeTheFirstWorkerOnAPlacement(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	store := &gatedPlacementStore{release: make(chan struct{})}
	nebiusOnlyWithStore(t, f, store)
	f.scaling(2, 2)
	// The first pass starts the copy and places nothing there while it runs.
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.dear.launched() != 0 {
		t.Fatal("a worker started on a placement with no artifact copy")
	}
	// A second pass while the copy runs does not start another copy.
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	// A running copy is a startup wait, not a placement block: a client waiting for slots must
	// not be told the revision cannot be placed (local R6 MC-02, 20261122-1240-f125).
	var blocks int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_org_placement_blocks WHERE revision_id=$1`,
		f.activeRevision()).Scan(&blocks); err != nil {
		t.Fatal(err)
	}
	if blocks != 0 {
		t.Fatal("a running artifact copy was reported as a placement block")
	}
	close(store.release)
	f.fleet.waitCopies()
	calls := store.calls()
	if len(calls) != 1 {
		t.Fatalf("copies started = %d", len(calls))
	}
	revision := f.activeRevision()
	got := calls[0]
	if got.Placement != "nebius-l40s" || got.Provider != "nebius" || got.Organization != f.org || got.App != fleetApp ||
		got.ArtifactSHA256 != f.artifactDigest() || !strings.HasPrefix(got.ImageDigest, "sha256:") ||
		!strings.HasSuffix(f.runImage(revision), "@"+got.ImageDigest) {
		t.Fatalf("copy target %+v", got)
	}
	row, err := f.s.PlacementCopy(f.ctx, revision, "nebius-l40s")
	if err != nil || row.ImageDigest != got.ImageDigest {
		t.Fatalf("recorded copy: %+v %v", row, err)
	}
	// With the copy recorded the placement is eligible.
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil || report.Allocated != 2 || f.dear.launched() != 2 {
		t.Fatalf("after copy: %+v %v launched=%d", report, err, f.dear.launched())
	}
	if len(store.calls()) != 1 {
		t.Fatal("a recorded copy was copied again")
	}
	// Each worker's allocation names its placement, and the API finds that placement's copy.
	var allocation, allocated string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT allocation_id, artifact_sha256 FROM app_allocations WHERE cluster='fleet-nebius' LIMIT 1`).
		Scan(&allocation, &allocated); err != nil {
		t.Fatal(err)
	}
	if allocated != row.ArtifactSHA256 {
		t.Fatalf("allocation artifact %q differs from the copy's %q", allocated, row.ArtifactSHA256)
	}
	placement, copied, err := f.s.WorkerPlacementCopy(f.ctx, allocation)
	if err != nil || placement != "nebius-l40s" || copied == nil || copied.RevisionID != revision || copied.ObjectRef != row.ObjectRef {
		t.Fatalf("worker placement copy: %q %+v %v", placement, copied, err)
	}
	if _, _, err := f.s.WorkerPlacementCopy(f.ctx, "alloc-unknown"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown allocation: %v", err)
	}
	// R6: the operator's ledger names each worker's catalog placement.
	ledger, err := f.s.AllocationTimeline(f.ctx, "fleet-nebius")
	if err != nil || len(ledger) == 0 {
		t.Fatalf("placement ledger: %+v %v", ledger, err)
	}
	for _, row := range ledger {
		if row.ID == allocation && row.CatalogPlacement != "nebius-l40s" {
			t.Fatalf("ledger placement %q, want nebius-l40s", row.CatalogPlacement)
		}
	}
	if copied.ImageRef == "" || !strings.HasSuffix(copied.ImageRef, "@"+got.ImageDigest) {
		t.Fatalf("copy recorded no placement image: %+v", copied)
	}
	// The worker's claim keeps the verified image and pulls it from the placement mirror.
	claimImage := func(allocation string) *appspec.ResolvedImage {
		t.Helper()
		var raw []byte
		var spec appspec.Spec
		if err := f.s.pool.QueryRow(f.ctx, `SELECT resolved_image::text::bytea, (SELECT spec FROM app_org_revisions WHERE revision_id=$1)->>'image' FROM app_org_revisions WHERE revision_id=$1`, revision).
			Scan(&raw, &spec.Image); err != nil {
			t.Fatal(err)
		}
		var verified appspec.ResolvedImage
		if err := json.Unmarshal(raw, &verified); err != nil {
			t.Fatal(err)
		}
		tx, err := f.s.pool.Begin(f.ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(f.ctx) }()
		image, err := placementImage(f.ctx, tx, allocation, revision, &verified, spec.Image)
		if err != nil {
			t.Fatal(err)
		}
		if image.Reference != verified.Reference || image.ConfigDigest != verified.ConfigDigest {
			t.Fatalf("claim changed the verified identity: %+v", image)
		}
		return image
	}
	if image := claimImage(allocation); image.PullReference != copied.ImageRef || image.Pull() != copied.ImageRef {
		t.Fatalf("placement worker pull reference %+v", image)
	}
	// A worker without a placement mirror pulls the verified reference itself.
	if image := claimImage("alloc-unknown"); image.PullReference != "" {
		t.Fatalf("non-placement claim got a mirror: %+v", image)
	}
}

func TestPgFleetKeepsAPlacementIneligibleWhenItsCopyFails(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	store := &gatedPlacementStore{release: make(chan struct{}), fail: errors.New("placement bucket refused the write")}
	close(store.release)
	nebiusOnlyWithStore(t, f, store)
	f.scaling(1, 1)
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	f.fleet.waitCopies()
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if f.dear.launched() != 0 {
		t.Fatal("a worker started after its placement copy failed")
	}
	if _, err := f.s.PlacementCopy(f.ctx, f.activeRevision(), "nebius-l40s"); !errors.Is(err, ErrPlacementCopyMissing) {
		t.Fatalf("a failed copy was recorded: %v", err)
	}
	var reason string
	if err := f.s.pool.QueryRow(f.ctx, `SELECT reason FROM app_org_placement_blocks WHERE revision_id=$1`, f.activeRevision()).Scan(&reason); err != nil ||
		!strings.Contains(reason, "artifact copy") {
		t.Fatalf("placement block reason %q %v", reason, err)
	}
	// The store's cause names provider internals; the organization sees only the refusal.
	if strings.Contains(reason, "bucket refused") || !strings.Contains(reason, "did not accept the copy") {
		t.Fatalf("placement block reason leaked or lost the cause: %q", reason)
	}
}

// TestPgFleetCopyStartIsVisible pins the R7 starvation lesson: a placement skipped for a
// running artifact copy must say so in the log the suite collects, and the pass must be
// counted, not silent (run s5-20261123-1838-5bd3 waited 600s with zero evidence).
func TestPgFleetCopyStartIsVisible(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	store := &gatedPlacementStore{release: make(chan struct{})}
	nebiusOnlyWithStore(t, f, store)
	f.scaling(2, 2)
	var logs bufLogger
	f.fleet.Logger = logs.logger()
	t.Cleanup(func() { close(store.release); f.fleet.waitCopies() })
	report, err := f.fleet.ScaleOnce(f.ctx, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if report.Unallocatable != 1 {
		t.Fatalf("copy-pending pass: %+v, want Unallocatable 1", report)
	}
	if !logs.has("placement artifact copy started") || !logs.hasAttr("placement", "nebius-l40s") {
		t.Fatalf("the running copy was not announced: %q", logs.lines())
	}
	if f.dear.launched() != 0 {
		t.Fatal("a worker started on a placement with no artifact copy")
	}
	// A second pass while the copy runs is a wait, not a second announcement.
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	if n := logs.count("placement artifact copy started"); n != 1 {
		t.Fatalf("copy start logged %d times, want 1", n)
	}
}
