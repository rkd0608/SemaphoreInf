package appdir

import (
	"context"
	"errors"
	"strings"
	"testing"
)

type fakePlacementStore struct {
	provider  string
	ref       string
	imageRepo string
	copied    []PlacementTarget
}

func (f *fakePlacementStore) Copy(_ context.Context, target PlacementTarget) (PlacementCopyResult, error) {
	if f.provider != "" && target.Provider != f.provider {
		return PlacementCopyResult{}, errors.New("another provider's target was routed here")
	}
	if strings.Contains(target.ArtifactSHA256, "amazonaws") {
		return PlacementCopyResult{}, errors.New("aws identity leaked into a placement copy")
	}
	f.copied = append(f.copied, target)
	out := PlacementCopyResult{ObjectRef: f.ref}
	if f.imageRepo != "" {
		out.ImageRef = f.imageRepo + "@" + target.ImageDigest
	}
	return out, nil
}

func TestPgPreparePlacementArtifactsCopiesOncePerAllowedPlacement(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	if err := f.Migrate(ctx, "../../../infra/migrations/0067_placement_artifacts.sql", "../../../infra/migrations/0070_placement_image_ref.sql", "../../../infra/migrations/0071_placement_copy_cleanup.sql"); err != nil {
		t.Fatal(err)
	}
	targets := []PlacementTarget{
		{Placement: "aws-l4", Provider: "aws", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"},
		{Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"},
	}
	aws := &fakePlacementStore{provider: "aws", ref: "aws/rev_cost_1/bundle"}
	nebius := &fakePlacementStore{provider: "nebius", ref: "nebius/rev_cost_1/bundle"}
	report, err := f.PreparePlacementArtifacts(ctx, map[string]PlacementStore{"aws-l4": aws, "nebius-l40s": nebius}, "rev_cost_1", targets)
	if err != nil || len(report.Copied) != 2 || len(report.Missing) != 0 {
		t.Fatalf("prepare: %+v %v", report, err)
	}
	if len(aws.copied) != 1 || len(nebius.copied) != 1 {
		t.Fatalf("copies aws=%d nebius=%d", len(aws.copied), len(nebius.copied))
	}
	// The nebius copy carries only the nebius identity and the revision's exact digests.
	if got := nebius.copied[0]; got.Provider != "nebius" || got.ArtifactSHA256 != "sha256:aa" || got.ImageDigest != "sha256:11" {
		t.Fatalf("nebius target %+v", got)
	}
	row, err := f.PlacementCopy(ctx, "rev_cost_1", "nebius-l40s")
	if err != nil || row.ObjectRef != "nebius/rev_cost_1/bundle" || row.ImageDigest != "sha256:11" {
		t.Fatalf("read copy: %+v %v", row, err)
	}
	// A repeated prepare verifies the copy; it does not copy again.
	if report, err := f.PreparePlacementArtifacts(ctx, map[string]PlacementStore{"aws-l4": aws, "nebius-l40s": nebius}, "rev_cost_1", targets); err != nil ||
		len(report.Copied) != 2 || len(aws.copied) != 1 || len(nebius.copied) != 1 {
		t.Fatalf("repeat prepare: %+v %v copies=%d/%d", report, err, len(aws.copied), len(nebius.copied))
	}
	// A different digest for the same immutable revision is a conflict, never an overwrite.
	changed := []PlacementTarget{{Placement: "aws-l4", Provider: "aws", ArtifactSHA256: "sha256:bb", ImageDigest: "sha256:11"}}
	if _, err := f.PreparePlacementArtifacts(ctx, map[string]PlacementStore{"aws-l4": aws}, "rev_cost_1", changed); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("changed digest: %v", err)
	}
}

func TestPgPreparePlacementArtifactsReportsMissingPlacements(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	if err := f.Migrate(ctx, "../../../infra/migrations/0067_placement_artifacts.sql", "../../../infra/migrations/0070_placement_image_ref.sql", "../../../infra/migrations/0071_placement_copy_cleanup.sql"); err != nil {
		t.Fatal(err)
	}
	targets := []PlacementTarget{
		{Placement: "aws-l4", Provider: "aws", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"},
		{Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"},
	}
	aws := &fakePlacementStore{provider: "aws", ref: "aws/bundle"}
	report, err := f.PreparePlacementArtifacts(ctx, map[string]PlacementStore{"aws-l4": aws}, "rev_cost_1", targets)
	if err != nil || len(report.Copied) != 1 || len(report.Missing) != 1 || report.Missing[0] != "nebius-l40s" {
		t.Fatalf("missing placement: %+v %v", report, err)
	}
	if _, err := f.PlacementCopy(ctx, "rev_cost_1", "nebius-l40s"); !errors.Is(err, ErrPlacementCopyMissing) {
		t.Fatalf("unprepared placement was eligible: %v", err)
	}
	// A store that refuses the copy is also reported missing, and records nothing.
	broken := &fakePlacementStore{provider: "nebius"}
	broken.ref = ""
	report, err = f.PreparePlacementArtifacts(ctx, map[string]PlacementStore{"nebius-l40s": broken}, "rev_cost_1",
		[]PlacementTarget{{Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"}})
	if err != nil || len(report.Missing) != 1 || len(report.Copied) != 0 {
		t.Fatalf("refused copy: %+v %v", report, err)
	}
	if cause := report.Failure("nebius-l40s"); !strings.Contains(cause.Error(), "no object reference") {
		t.Fatalf("refused copy cause: %v", cause)
	}
	// The store's own error is kept for the operator log (R6 s5-20261122-1526-cecc lost it).
	refused := errors.New("copy bundle to nebius-l40s: PutObject: 501 NotImplemented")
	failing := &failingPlacementStore{err: refused}
	report, err = f.PreparePlacementArtifacts(ctx, map[string]PlacementStore{"nebius-l40s": failing}, "rev_cost_1",
		[]PlacementTarget{{Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"}})
	if err != nil || len(report.Missing) != 1 || !errors.Is(report.Failure("nebius-l40s"), refused) {
		t.Fatalf("store error: %+v %v", report, err)
	}
	if report.Failure("aws-l4").Error() != "placement store did not accept the copy" {
		t.Fatal("a placement without a recorded cause needs the generic refusal")
	}
}

type failingPlacementStore struct{ err error }

func (f *failingPlacementStore) Copy(context.Context, PlacementTarget) (PlacementCopyResult, error) {
	return PlacementCopyResult{}, f.err
}

func TestPgPlacementArtifactRecordToleratesASameIdentityRace(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	if err := f.Migrate(ctx, "../../../infra/migrations/0067_placement_artifacts.sql", "../../../infra/migrations/0070_placement_image_ref.sql", "../../../infra/migrations/0071_placement_copy_cleanup.sql"); err != nil {
		t.Fatal(err)
	}
	target := PlacementTarget{Placement: "nebius-l40s", Provider: "nebius", ArtifactSHA256: "sha256:aa", ImageDigest: "sha256:11"}
	first, err := f.recordPlacementArtifact(ctx, "rev_cost_1", target, PlacementCopyResult{ObjectRef: "nebius/one"})
	if err != nil {
		t.Fatal(err)
	}
	// A second controller that copied the same identities keeps the first record.
	second, err := f.recordPlacementArtifact(ctx, "rev_cost_1", target, PlacementCopyResult{ObjectRef: "nebius/two"})
	if err != nil || second.ObjectRef != first.ObjectRef {
		t.Fatalf("same-identity race: %+v %v", second, err)
	}
	other := target
	other.ImageDigest = "sha256:22"
	if _, err := f.recordPlacementArtifact(ctx, "rev_cost_1", other, PlacementCopyResult{ObjectRef: "nebius/three"}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("different identity: %v", err)
	}
}
