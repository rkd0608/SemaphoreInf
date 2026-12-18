package appdir

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelapi"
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
	if err := f.Migrate(t.Context(), catalogMigrations+"0116_catalog_intake.sql",
		catalogMigrations+"0117_catalog_licence_proposals.sql"); err != nil {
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

func proposal(class, sha string) CatalogLicenceProposalInput {
	return CatalogLicenceProposalInput{
		ProposedClass: class, Reasons: []string{"declared apache-2.0; GitHub LICENSE at a pinned commit is apache-2.0"},
		Evidence: json.RawMessage(`{"declared":"apache-2.0"}`), EvidenceSHA256: sha,
		CollectedAt: time.Date(2026, 12, 17, 20, 0, 0, 0, time.UTC), ProposedBy: "hf-watcher",
	}
}

func TestPgLicenceProposalIsIdempotentAndSupersedes(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "Qwen/Qwen3-Omni-30B-A3B-Instruct", "apache-2.0")
	a, created, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceCommercial, evidenceSHA))
	if err != nil || !created || a.State != "proposed" {
		t.Fatalf("first = %+v %v %v", a, created, err)
	}
	again, created, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceCommercial, evidenceSHA))
	if err != nil || created || again.ID != a.ID {
		t.Fatalf("again = %+v %v %v", again, created, err)
	}
	b, created, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceNeedsReview, evidenceSHA2))
	if err != nil || !created {
		t.Fatal(err)
	}
	list, err := f.CatalogLicenceProposals(ctx, rel.ID)
	if err != nil || len(list) != 2 || list[0].ID != b.ID || list[1].State != "superseded" {
		t.Fatalf("list = %+v %v", list, err)
	}
	if _, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal("anything", evidenceSHA2+"x")); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("err = %v", err)
	}
	if _, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, "rel_missing0000", proposal("commercial", evidenceSHA)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v", err)
	}
}

func TestPgConfirmingAProposalReviewsTheReleaseLicence(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "Qwen/Qwen3-Omni-30B-A3B-Instruct", "apache-2.0")
	if rel.LicenceClass != modelapi.LicenceNeedsReview {
		t.Fatalf("intake class = %s (no Hub LICENSE file)", rel.LicenceClass)
	}
	p, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceCommercial, evidenceSHA))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, p.ID, CatalogLicenceDecision{Confirm: true, Reviewer: "rakshit"}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("no reason: err = %v", err)
	}
	got, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, p.ID, CatalogLicenceDecision{Confirm: true, Reviewer: "rakshit", Reason: "GitHub Apache-2.0 at e423585"})
	if err != nil || got.State != "confirmed" || !got.Applied || got.DecidedClass == nil || *got.DecidedClass != modelapi.LicenceCommercial {
		t.Fatalf("confirm = %+v %v", got, err)
	}
	r, err := f.CatalogRelease(ctx, rel.ID)
	if err != nil || r.LicenceClass != modelapi.LicenceCommercial || r.LicenceReviewedBy != "rakshit" {
		t.Fatalf("release = %+v %v", r, err)
	}
	if _, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, p.ID, CatalogLicenceDecision{Reviewer: "x", Reason: "y"}); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("reject after confirm: err = %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_licence_proposals SET evidence='{}' WHERE proposal_id=$1`, p.ID); err == nil {
		t.Fatal("evidence changed")
	}
}

func TestPgConfirmedConditionsClassWaitsForTheWiderColumn(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "nvidia/personaplex-7b-v1", "nvidia-open-model-license")
	in := proposal("commercial_conditions", evidenceSHA)
	in.Family, in.Families = "nvidia-open-model", []string{"nvidia-open-model", "cc-by-4.0"}
	p, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, in)
	if err != nil {
		t.Fatal(err)
	}
	got, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, p.ID, CatalogLicenceDecision{Confirm: true, Reviewer: "rakshit", Reason: "NVIDIA family"})
	if err != nil || got.State != "confirmed" || got.Applied {
		t.Fatalf("confirm = %+v %v", got, err)
	}
	r, _ := f.CatalogRelease(ctx, rel.ID)
	if r.LicenceClass != modelapi.LicenceNeedsReview {
		t.Fatalf("release class = %s, want needs_review until 0115", r.LicenceClass)
	}
	// Confirming needs_review decides nothing.
	q, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, f.intakeRelease(t, "higurashi-ai/Haru-4B", "apache-2.0").ID, proposal("needs_review", evidenceSHA2))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, q.ID, CatalogLicenceDecision{Confirm: true, Reviewer: "r", Reason: "x"}); err == nil ||
		!strings.Contains(err.Error(), "decided class") {
		t.Fatalf("err = %v", err)
	}
	// The operator overrides the class after reviewing the conflict.
	got, err = f.DecideCatalogLicenceProposal(ctx, CatalogOperator, q.ID, CatalogLicenceDecision{Confirm: true, Class: "commercial", Reviewer: "r", Reason: "lab confirmed weights are Apache-2.0"})
	if err != nil || *got.DecidedClass != "commercial" || !got.Applied {
		t.Fatalf("override = %+v %v", got, err)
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

func TestPgLicenceProposalReturningEvidenceIsProposedAgain(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "Qwen/Qwen3-Omni-30B-A3B-Instruct", "apache-2.0")
	a, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceCommercial, evidenceSHA))
	if err != nil {
		t.Fatal(err)
	}
	b := proposal(modelapi.LicenceNeedsReview, evidenceSHA2)
	b.Evidence = json.RawMessage(`{"declared":"apache-2.0","narrowing":["research"]}`)
	if _, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, b); err != nil {
		t.Fatal(err)
	}
	// A again (A, B, A): a new open proposal, not the superseded row.
	again, created, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceCommercial, evidenceSHA))
	if err != nil || !created || again.ID == a.ID || again.State != "proposed" {
		t.Fatalf("A again = %+v, %v, %v", again, created, err)
	}
	// The same hash for other evidence is refused, not silently matched.
	other := proposal(modelapi.LicenceCommercial, evidenceSHA)
	other.Evidence = json.RawMessage(`{"declared":"mit"}`)
	if _, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, other); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("mismatched evidence: %v", err)
	}
	// A later collection time of the same evidence is the same proposal.
	later := proposal(modelapi.LicenceCommercial, evidenceSHA)
	later.Evidence = json.RawMessage(`{"declared":"apache-2.0","collected_at":"2026-12-18T00:00:00Z"}`)
	if got, created, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, later); err != nil || created || got.ID != again.ID {
		t.Fatalf("later collection = %+v, %v, %v", got, created, err)
	}
	long := proposal(modelapi.LicenceCommercial, evidenceSHA2)
	long.Families = []string{strings.Repeat("a", 65)}
	if _, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, long); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("long family: %v", err)
	}
}

func TestPgStaleConfirmationIsNeverApplied(t *testing.T) {
	f := newIntakeFixture(t)
	ctx := t.Context()
	rel := f.intakeRelease(t, "nvidia/personaplex-7b-v1", "nvidia-open-model-license")
	p, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal("commercial_conditions", evidenceSHA))
	if err != nil {
		t.Fatal(err)
	}
	dec := CatalogLicenceDecision{Confirm: true, Reviewer: "rakshit", Reason: "NVIDIA family"}
	if got, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, p.ID, dec); err != nil || got.Applied {
		t.Fatalf("confirm = %+v, %v", got, err)
	}
	// Newer evidence arrives; retrying the old confirmation must not apply it later.
	if _, _, err := f.ProposeCatalogLicence(ctx, CatalogOperator, rel.ID, proposal(modelapi.LicenceNeedsReview, evidenceSHA2)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.DecideCatalogLicenceProposal(ctx, CatalogOperator, p.ID, dec); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("stale retry: %v", err)
	}
	// The trigger lets a confirmed row change only its applied flag.
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_licence_proposals SET applied=true, reasons='{}' WHERE proposal_id=$1`, p.ID); err == nil {
		t.Fatal("a confirmed proposal's reasons changed")
	}
	if _, err := f.pool.Exec(ctx, `TRUNCATE catalog_licence_proposals CASCADE`); err == nil {
		t.Fatal("proposals truncated")
	}
}
