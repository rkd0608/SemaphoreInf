package appdir

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

type recordingCleaner struct {
	mu        sync.Mutex
	deleted   []PlacementArtifact
	keeps     [][2]bool
	deletions []PlacementDeletion
	fail      error
}

func (c *recordingCleaner) Delete(_ context.Context, copied PlacementArtifact, d PlacementDeletion) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fail != nil {
		return c.fail
	}
	c.deleted = append(c.deleted, copied)
	c.keeps = append(c.keeps, [2]bool{d.KeepObjects, d.KeepImage})
	c.deletions = append(c.deletions, d)
	return nil
}

// activate stages a Nebius-only revision of the fixture app with env marker and makes it the
// active and desired revision.
func (f *fleetFixture) activate(t *testing.T, marker string) string {
	t.Helper()
	spec := f.spec
	spec.Placement = &appspec.Placement{Providers: []string{"nebius"}}
	spec.Env = append(append([]string(nil), spec.Env...), "SEMA_REVISION_MARKER="+marker)
	staged, err := f.s.StageOrgDeploymentWithImageProof(f.ctx, f.key, f.org, fleetApp, marker, f.specJSON(spec), f.digest(spec), nil, f.proof)
	if err != nil {
		t.Fatal(err)
	}
	f.prepare(staged.RevisionID)
	f.exec(`UPDATE app_org_revision_state SET active_revision_id=$1, desired_revision_id=$1 WHERE org_id=$2 AND app=$3`,
		staged.RevisionID, f.org, fleetApp)
	f.exec(`UPDATE app_registry SET spec=$2::jsonb WHERE app=$1`, fleetApp, string(f.specJSON(spec)))
	return staged.RevisionID
}

// copyNow runs fleet passes until the revision has a recorded Nebius copy.
func (f *fleetFixture) copyNow(t *testing.T, revision string) {
	t.Helper()
	for range 3 {
		if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
			t.Fatal(err)
		}
		f.fleet.waitCopies()
		if _, err := f.s.PlacementCopy(f.ctx, revision, "nebius-l40s"); err == nil {
			return
		}
	}
	t.Fatalf("revision %s was not copied", revision)
}

// age makes the revision's copy and allocations look older than the retention window.
func (f *fleetFixture) age(revision string, ended bool) {
	f.exec(`UPDATE app_placement_artifacts SET copied_at = now() - interval '2 hours' WHERE revision_id=$1`, revision)
	if ended {
		f.exec(`UPDATE app_allocations SET state='terminated', updated_at = now() - interval '2 hours' WHERE org_revision_id=$1`, revision)
	}
}

func TestPgPlacementCopyCleanupRemovesOnlyRetiredCopies(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	store := &gatedPlacementStore{release: make(chan struct{})}
	close(store.release)
	nebiusOnlyWithStore(t, f, store)
	f.scaling(1, 1)
	first := f.activeRevision()
	f.copyNow(t, first)
	// A worker of the first revision exists, so its allocation history matters below.
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	var allocations int
	if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_allocations WHERE org_revision_id=$1`, first).Scan(&allocations); err != nil || allocations == 0 {
		t.Fatalf("no allocation of the first revision: %d %v", allocations, err)
	}
	cleaner := &recordingCleaner{}
	clean := func() int {
		t.Helper()
		n, err := f.s.CleanPlacementCopies(f.ctx, "nebius-l40s", cleaner, time.Hour, 10)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	// The current revision is never cleaned, however old.
	f.age(first, true)
	if n := clean(); n != 0 {
		t.Fatalf("cleaned the active revision's copy: %d", n)
	}
	// A second revision with the same bundle and image becomes current and is copied.
	second := f.activate(t, "second")
	f.copyNow(t, second)
	// The first revision is retired, but an allocation of it ended a minute ago: it waits.
	f.exec(`UPDATE app_allocations SET state='terminated', updated_at = now() - interval '1 minute' WHERE org_revision_id=$1`, first)
	if n := clean(); n != 0 {
		t.Fatalf("cleaned a copy within the retention window: %d", n)
	}
	// An open allocation also blocks it.
	f.exec(`UPDATE app_allocations SET state='running', updated_at = now() - interval '2 hours' WHERE org_revision_id=$1`, first)
	if n := clean(); n != 0 {
		t.Fatalf("cleaned a copy with an open allocation: %d", n)
	}
	// Retired past the window: removed, keeping objects and image the second copy still names.
	f.age(first, true)
	if n := clean(); n != 1 || len(cleaner.deleted) != 1 || cleaner.deleted[0].RevisionID != first {
		t.Fatalf("first cleanup: %d %+v", n, cleaner.deleted)
	}
	if cleaner.keeps[0] != [2]bool{true, true} || len(cleaner.deletions[0].Blobs) != 0 || cleaner.deletions[0].Organization != f.org {
		t.Fatalf("shared bundle, image or files were not kept: %+v", cleaner.deletions[0])
	}
	if _, err := f.s.PlacementCopy(f.ctx, first, "nebius-l40s"); !errors.Is(err, ErrPlacementCopyMissing) {
		t.Fatalf("cleaned copy still readable: %v", err)
	}
	if _, err := f.s.PlacementCopy(f.ctx, second, "nebius-l40s"); err != nil {
		t.Fatalf("the current copy was touched: %v", err)
	}

	// A failed delete leaves the row marked: unusable, not copied again, and retried later.
	third := f.activate(t, "third")
	f.exec(`DELETE FROM app_allocations WHERE org_revision_id=$1`, second)
	f.age(second, false)
	cleaner.fail = errors.New("placement bucket unavailable")
	if _, err := f.s.CleanPlacementCopies(f.ctx, "nebius-l40s", cleaner, time.Hour, 10); err == nil {
		t.Fatal("a failed delete was reported as success")
	}
	if _, err := f.s.PlacementCopy(f.ctx, second, "nebius-l40s"); !errors.Is(err, ErrPlacementCopyMissing) {
		t.Fatalf("a copy under deletion was usable: %v", err)
	}
	report, err := f.s.PreparePlacementArtifacts(f.ctx, map[string]PlacementStore{"nebius-l40s": store}, second,
		[]PlacementTarget{{Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "x", ImageDigest: "y"}})
	if err != nil || len(report.Missing) != 1 {
		t.Fatalf("a copy under deletion was copied again: %+v %v", report, err)
	}
	cleaner.fail = nil
	if n := clean(); n != 1 || cleaner.deleted[1].RevisionID != second {
		t.Fatalf("retry: %d %+v", n, cleaner.deleted)
	}
	// Nothing else names that bundle or image now, so both are deleted.
	if cleaner.keeps[1] != [2]bool{false, false} {
		t.Fatalf("unshared copy was kept: %v", cleaner.keeps[1])
	}
	// Its files are listed by no other copy now, so their blobs go too.
	if want := f.spec.Artifacts.Files[0].SHA256; len(cleaner.deletions[1].Blobs) != 1 || cleaner.deletions[1].Blobs[0] != want {
		t.Fatalf("blobs to delete %v, want [%s]", cleaner.deletions[1].Blobs, want)
	}
	if _, err := f.s.PlacementCopy(f.ctx, third, "nebius-l40s"); !errors.Is(err, ErrPlacementCopyMissing) {
		t.Fatalf("third revision unexpectedly has a copy: %v", err)
	}
}

// The fleet's background cleanup uses each placement's own store and runs once at a time.
func TestPgFleetCleansRetiredCopiesInTheBackground(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	store := &cleaningPlacementStore{gatedPlacementStore: gatedPlacementStore{release: make(chan struct{})}}
	close(store.release)
	nebiusOnlyWithStore(t, f, store)
	f.scaling(1, 1)
	first := f.activeRevision()
	f.copyNow(t, first)
	f.activate(t, "replacement")
	f.age(first, true)
	f.fleet.CopyRetention = time.Hour
	f.fleet.CleanPlacementCopies(f.ctx)
	f.fleet.CleanPlacementCopies(f.ctx) // a second call while one runs is skipped or finds nothing
	f.fleet.waitCopies()
	if got := store.cleaned(); len(got) != 1 || got[0] != first {
		t.Fatalf("background cleanup removed %v", got)
	}
	if _, err := f.s.PlacementCopy(f.ctx, first, "nebius-l40s"); !errors.Is(err, ErrPlacementCopyMissing) {
		t.Fatalf("retired copy remains: %v", err)
	}
}

type cleaningPlacementStore struct {
	gatedPlacementStore
	cleanMu sync.Mutex
	removed []string
}

func (c *cleaningPlacementStore) Delete(_ context.Context, copied PlacementArtifact, _ PlacementDeletion) error {
	c.cleanMu.Lock()
	defer c.cleanMu.Unlock()
	c.removed = append(c.removed, copied.RevisionID)
	return nil
}

func (c *cleaningPlacementStore) cleaned() []string {
	c.cleanMu.Lock()
	defer c.cleanMu.Unlock()
	return append([]string(nil), c.removed...)
}

// Cleanup on a placement waits while a copy there runs, so it never deletes a blob the copy
// has just reused.
func TestPgFleetCleanupWaitsForARunningCopy(t *testing.T) {
	f := newFleetFixture(t, 8, 8)
	store := &cleaningPlacementStore{gatedPlacementStore: gatedPlacementStore{release: make(chan struct{})}}
	nebiusOnlyWithStore(t, f, store)
	f.scaling(1, 1)
	old := f.activeRevision()
	// Give the old revision a recorded, retired copy directly.
	f.exec(`INSERT INTO app_placement_artifacts (revision_id, placement, provider, artifact_sha256, image_digest, object_ref, copied_at)
SELECT $1, 'nebius-l40s', 'nebius', 'a', 'b', 'release-artifacts/x', now() - interval '2 hours'`, old)
	f.activate(t, "copying")
	// A copy of the new revision starts and blocks inside the placement store.
	if _, err := f.fleet.ScaleOnce(f.ctx, f.cfg); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for len(store.calls()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(store.calls()) == 0 {
		t.Fatal("the copy did not start")
	}
	f.fleet.CopyRetention = time.Hour
	f.fleet.CleanPlacementCopies(f.ctx)
	time.Sleep(200 * time.Millisecond)
	if got := store.cleaned(); len(got) != 0 {
		t.Fatalf("cleanup ran during a copy: %v", got)
	}
	close(store.release)
	f.fleet.waitCopies()
	if got := store.cleaned(); len(got) != 1 || got[0] != old {
		t.Fatalf("cleanup after the copy: %v", got)
	}
}
