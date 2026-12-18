package appdir

import (
	"errors"
	"testing"
	"time"
)

const (
	intakeDigest  = "1111111111111111111111111111111111111111111111111111111111111111"
	intakeDigest2 = "2222222222222222222222222222222222222222222222222222222222222222"
	evidenceSHA   = "3333333333333333333333333333333333333333333333333333333333333333"
	evidenceSHA2  = "4444444444444444444444444444444444444444444444444444444444444444"
	commitB       = "fedcba9876543210fedcba9876543210fedcba98"
)

func newIntakeFixture(t *testing.T) *catalogFixture {
	t.Helper()
	f := newCatalogFixture(t)
	if err := f.Migrate(t.Context(), catalogMigrations+"0116_catalog_intake.sql"); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *catalogFixture) intakeRelease(t *testing.T, repo, licence string) CatalogRelease {
	t.Helper()
	r, err := f.CreateCatalogRelease(t.Context(), "hf-watcher", CatalogRelease{
		Source: "huggingface", Repo: repo, Revision: testCommit, LicenceID: licence, Modality: "speech_to_speech", IntakeBy: "hf-watcher",
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func observation(rev, digest string, likes int64, at time.Time) CatalogIntakeObservation {
	return CatalogIntakeObservation{
		Revision: rev, PipelineTag: "audio-to-audio", BaseModels: []string{"kyutai/moshiko-pytorch-bf16"},
		LicenceTag: "other", LicenceName: "nvidia-open-model-license", GatedMode: "auto",
		WeightsDigest: digest, WeightFiles: 2, Likes: likes, Downloads30d: 10 * likes, ObservedAt: at, ObservedBy: "hf-watcher",
	}
}

func TestPgCatalogIntakeRecordsObservationsAndFindsReleases(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "nvidia/personaplex-7b-v1", "nvidia-open-model-license")
	t0 := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)

	in, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(testCommit, intakeDigest, 3000, t0))
	if err != nil {
		t.Fatal(err)
	}
	if in.LatestRevision != testCommit || in.GatedMode != "auto" || len(in.BaseModels) != 1 {
		t.Fatalf("intake = %+v", in)
	}
	// Idempotent: the same reading again changes nothing and is not an error.
	if _, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(testCommit, intakeDigest, 3000, t0)); err != nil {
		t.Fatal(err)
	}
	// A card-only commit later: same weights, newer revision and popularity.
	if _, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(commitB, intakeDigest, 3100, t0.Add(time.Hour))); err != nil {
		t.Fatal(err)
	}
	// Different weights never attach to an existing release.
	if _, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(commitB, intakeDigest2, 1, t0)); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("err = %v", err)
	}
	// An older reading does not overwrite the release's latest popularity.
	if _, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(testCommit, intakeDigest, 2000, t0.Add(-time.Hour))); err != nil {
		t.Fatal(err)
	}
	got, err := f.CatalogRelease(ctx, rel.ID)
	if err != nil {
		t.Fatal(err)
	}
	if *got.Likes != 3100 || *got.Downloads30d != 31000 || !got.PopularityAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("popularity = %d %d %v", *got.Likes, *got.Downloads30d, got.PopularityAt)
	}
	var readings int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_release_popularity WHERE release_id=$1`, rel.ID).Scan(&readings); err != nil {
		t.Fatal(err)
	}
	if readings != 3 {
		t.Fatalf("readings = %d", readings)
	}

	m, err := f.FindCatalogRelease(ctx, CatalogReleaseLookup{Source: "huggingface", Repo: rel.Repo, Revision: commitB, WeightsDigest: intakeDigest})
	if err != nil || m.Release.ID != rel.ID || m.Match != "weights" || m.Intake == nil || m.Intake.LatestRevision != commitB {
		t.Fatalf("by weights = %+v, %v", m, err)
	}
	m, err = f.FindCatalogRelease(ctx, CatalogReleaseLookup{Source: "huggingface", Repo: rel.Repo, Revision: testCommit})
	if err != nil || m.Match != "revision" {
		t.Fatalf("by revision = %+v, %v", m, err)
	}
	if _, err := f.FindCatalogRelease(ctx, CatalogReleaseLookup{Source: "huggingface", Repo: rel.Repo, Revision: commitB, WeightsDigest: intakeDigest2}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM catalog_release_popularity WHERE release_id=$1`, rel.ID); err == nil {
		t.Fatal("popularity readings deleted")
	}
}

func TestPgCatalogIntakeCursorOnlyMovesForward(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	if _, ok, err := f.CatalogIntakeCursor(ctx, "hf-watcher", "pipeline:audio-to-audio"); err != nil || ok {
		t.Fatalf("empty cursor = %v, %v", ok, err)
	}
	t1 := time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{t1, t1.Add(-time.Hour)} {
		if err := f.SetCatalogIntakeCursor(ctx, CatalogOperator, "hf-watcher", "pipeline:audio-to-audio", at); err != nil {
			t.Fatal(err)
		}
	}
	got, ok, err := f.CatalogIntakeCursor(ctx, "hf-watcher", "pipeline:audio-to-audio")
	if err != nil || !ok || !got.Equal(t1) {
		t.Fatalf("cursor = %v %v %v", got, ok, err)
	}
	if err := f.SetCatalogIntakeCursor(ctx, CatalogOperator, "hf-watcher", "bad filter", t1); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("err = %v", err)
	}
}

func TestPgCatalogIntakeBoundsItsHistory(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "openbmb/MiniCPM-o-4_5", "apache-2.0")
	t0 := time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC)
	// A watcher polling every five minutes keeps one history row an hour; the release row
	// still takes the newest reading.
	for i := range 6 {
		if _, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(testCommit, intakeDigest, 100+int64(i), t0.Add(time.Duration(i)*5*time.Minute))); err != nil {
			t.Fatal(err)
		}
	}
	var readings, audits int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_release_popularity WHERE release_id=$1`, rel.ID).Scan(&readings); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_audit WHERE action='catalog.release.intake' AND target=$1`, rel.ID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if readings != 1 || audits != 1 {
		t.Fatalf("readings = %d, audits = %d", readings, audits)
	}
	if got, err := f.CatalogRelease(ctx, rel.ID); err != nil || *got.Likes != 105 {
		t.Fatalf("release likes = %v, %v", got.Likes, err)
	}
	// A far-future time would freeze the monotonic fields: refused.
	future := time.Now().Add(24 * time.Hour)
	if _, err := f.RecordCatalogIntake(ctx, CatalogOperator, rel.ID, observation(testCommit, intakeDigest, 1, future)); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("future reading: %v", err)
	}
	if err := f.SetCatalogIntakeCursor(ctx, CatalogOperator, "hf-watcher", "pipeline:audio-to-audio", future); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("future cursor: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `TRUNCATE catalog_release_popularity`); err == nil {
		t.Fatal("popularity history truncated")
	}
}
