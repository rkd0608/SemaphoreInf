package appdir

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type fakePlacementStore struct {
	provider string
	ref      string
	copied   []PlacementTarget
}

func (f *fakePlacementStore) Copy(_ context.Context, target PlacementTarget) (string, error) {
	if f.provider != "" && target.Provider != f.provider {
		return "", errors.New("another provider's target was routed here")
	}
	if strings.Contains(target.ArtifactSHA256, "amazonaws") {
		return "", errors.New("aws identity leaked into a placement copy")
	}
	f.copied = append(f.copied, target)
	return f.ref, nil
}

func (f *fakePlacementStore) SignDownload(_ context.Context, ref string, _ time.Duration) (string, error) {
	return "https://" + f.provider + ".example.test/" + ref, nil
}

func TestPgPreparePlacementArtifactsCopiesOncePerAllowedPlacement(t *testing.T) {
	ctx := t.Context()
	f := newCostFixture(t, ctx)
	if err := f.Migrate(ctx, "../../../infra/migrations/0067_placement_artifacts.sql"); err != nil {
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
	if err := f.Migrate(ctx, "../../../infra/migrations/0067_placement_artifacts.sql"); err != nil {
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
}
