package appdir

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Plan 39 R4, ADR-152 §5 as amended 2026-12-17: four licence classes decided from dated
// licence records, licence families approved once and applied as templates, and agreements.

const licenceCommit = "0123456789abcdef0123456789abcdef01234567"

// intake records a Hugging Face release of repo with no LICENSE file, as most are.
func (f *catalogFixture) intake(t *testing.T, repo, licence string) CatalogRelease {
	t.Helper()
	r, err := f.CreateCatalogRelease(t.Context(), "hf-watcher", CatalogRelease{
		Source: "huggingface", Repo: repo, Revision: strconv.FormatInt(time.Now().UnixNano(), 16) + testCommit[:24],
		LicenceID: licence, Modality: "speech_to_speech",
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func githubEvidence(licence string) CatalogLicenceRecordInput {
	return CatalogLicenceRecordInput{LicenceEvidenceInput: LicenceEvidenceInput{DeclaredTag: licence,
		TextSource: &LicenceTextSource{Kind: modelapi.SourceGitHub, URL: "https://github.com/lab/model/blob/" + licenceCommit + "/LICENSE",
			PinnedRef: licenceCommit, Licence: licence}}, DecidedBy: "catalog agent", Note: "evidence checklist"}
}

func (f *catalogFixture) releaseClass(t *testing.T, id string) string {
	t.Helper()
	r, err := f.CatalogRelease(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return r.LicenceClass
}

// A missing Hugging Face LICENSE file no longer forces review: a record citing the official
// GitHub repo at a pinned commit makes a permissive release commercial, and its revisions too.
func TestPgCatalogLicenceRecordWithoutHFFile(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	rel := f.intake(t, "openbmb/MiniCPM-o-4_5", "apache-2.0")
	if rel.LicenceClass != modelapi.LicenceNeedsReview {
		t.Fatalf("intake without a file: %s", rel.LicenceClass)
	}
	records, err := f.CatalogLicenceRecords(ctx, rel.ID)
	if err != nil || len(records) != 1 || records[0].Class != modelapi.LicenceNeedsReview || len(records[0].Conflicts) != 1 || records[0].DecidedBy != "hf-watcher" {
		t.Fatalf("intake record: %+v %v", records, err)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, "openbmb/minicpm-o-4.5", CatalogModelInput{DisplayName: "MiniCPM-o", Category: "speech_to_speech"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, "openbmb/minicpm-o-4.5", revisionInput(rel.ID, "2026-12-17", "catalog-openbmb-minicpm-20261217", true)); err != nil {
		t.Fatal(err)
	}
	// Bad evidence is refused outright: a GitHub source needs a pinned commit and an https URL.
	bad := githubEvidence("apache-2.0")
	bad.TextSource.PinnedRef = "main"
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, bad); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("unpinned github source: %v", err)
	}
	bad = githubEvidence("apache-2.0")
	bad.DecidedBy = ""
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, bad); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("no decider: %v", err)
	}
	rec, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, githubEvidence("apache-2.0"))
	if err != nil || rec.Class != modelapi.LicenceCommercial || len(rec.Conflicts) != 0 || rec.TextSource == nil || rec.TextSource.PinnedRef != licenceCommit {
		t.Fatalf("record: %+v %v", rec, err)
	}
	if c := f.releaseClass(t, rel.ID); c != modelapi.LicenceCommercial {
		t.Fatalf("release class: %s", c)
	}
	var revClass string
	if err := f.pool.QueryRow(ctx, `SELECT licence_class FROM catalog_revisions WHERE release_id=$1`, rel.ID).Scan(&revClass); err != nil || revClass != modelapi.LicenceCommercial {
		t.Fatalf("revision class: %s %v", revClass, err)
	}
	// Records are append-only, and the schema refuses a commercial record without a source.
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_licence_records SET note='x'`); err == nil {
		t.Fatal("licence records are not append-only")
	}
	if _, err := f.pool.Exec(ctx, `INSERT INTO catalog_licence_records (release_id, status, declared_tag, licence_class, decided_by)
VALUES ($1,'decided','apache-2.0','commercial','x')`, rel.ID); err == nil {
		t.Fatal("the schema let a commercial record cite no licence text")
	}
}

// Conflicts go to review whatever class the operator asks for; stricter classes may be set.
func TestPgCatalogLicenceConflictsGoToReview(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	cases := []struct {
		name   string
		mutate func(*CatalogLicenceRecordInput)
		want   string
	}{
		{"research wording", func(in *CatalogLicenceRecordInput) { in.Narrowing = []string{"released for research"} }, modelapi.LicenceNeedsReview},
		{"non-commercial base", func(in *CatalogLicenceRecordInput) { in.BaseModel, in.BaseLicence = "lab/base", "cc-by-nc-4.0" }, modelapi.LicenceNeedsReview},
		{"sources disagree", func(in *CatalogLicenceRecordInput) { in.TextSource.Licence = "mit" }, modelapi.LicenceNeedsReview},
		{"needs_agreement approved", func(in *CatalogLicenceRecordInput) {
			in.Class, in.ApprovedWithToken = modelapi.LicenceNeedsAgreement, true
		}, modelapi.LicenceNeedsAgreement},
		{"needs_review on request", func(in *CatalogLicenceRecordInput) { in.Class = modelapi.LicenceNeedsReview }, modelapi.LicenceNeedsReview},
	}
	// Asking for needs_agreement over a stricter class without the approval token is refused.
	unapproved := f.intake(t, "lab/needs-agreement-unapproved", "apache-2.0")
	ask := githubEvidence("apache-2.0")
	ask.Narrowing, ask.Class = []string{"released for research"}, modelapi.LicenceNeedsAgreement
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, unapproved.ID, ask); !errors.Is(err, ErrLicenceApprovalRequired) {
		t.Fatalf("needs_agreement without the approval token: %v", err)
	}
	for _, c := range cases {
		rel := f.intake(t, "lab/"+strings.ReplaceAll(c.name, " ", "-"), "apache-2.0")
		in := githubEvidence("apache-2.0")
		in.Class = modelapi.LicenceCommercial
		c.mutate(&in)
		rec, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, in)
		if err != nil || rec.Class != c.want || f.releaseClass(t, rel.ID) != c.want {
			t.Errorf("%s: %+v %v", c.name, rec, err)
		}
		if c.want == modelapi.LicenceNeedsReview && in.Class != modelapi.LicenceNeedsReview && len(rec.Conflicts) == 0 {
			t.Errorf("%s: no conflict recorded", c.name)
		}
	}
	// commercial_conditions comes only from an approved family's template.
	rel := f.intake(t, "lab/conditions", "cc-by-4.0")
	in := githubEvidence("cc-by-4.0")
	in.Class = modelapi.LicenceCommercialConditions
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, in); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("conditions without a family: %v", err)
	}
	// non_commercial is reclassified only by a recorded commercial grant from the licensor.
	nc := f.intake(t, "lab/nc", "cc-by-nc-4.0")
	if nc.LicenceClass != modelapi.LicenceNonCommercial {
		t.Fatalf("nc intake: %s", nc.LicenceClass)
	}
	fix := githubEvidence("apache-2.0")
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, nc.ID, fix); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("non_commercial loosened without a grant: %v", err)
	}
	// Non-commercial evidence on a release in review cannot be talked into needs_agreement either.
	rr := f.intake(t, "lab/nc-text", "apache-2.0")
	ncText := githubEvidence("apache-2.0")
	ncText.TextSource.Licence, ncText.Class, ncText.ApprovedWithToken = "cc-by-nc-4.0", modelapi.LicenceNeedsAgreement, true
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rr.ID, ncText); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("needs_agreement over non-commercial text: %v", err)
	}
	if _, err := f.RecordCatalogAgreement(ctx, CatalogOperator, nc.ID, CatalogAgreementInput{ApprovedWithToken: true, Kind: "commercial_grant",
		Counterparty: "Lab Inc.", SignedOn: "2026-12-16", Scope: "hosted API and dedicated", DocumentRef: "contracts/lab-2026-12.pdf", RecordedBy: "user"}); err != nil {
		t.Fatal(err)
	}
	if c := f.releaseClass(t, nc.ID); c != modelapi.LicenceNeedsAgreement {
		t.Fatalf("after a commercial grant: %s", c)
	}
}

// Starting positions (ADR-152 §5): Haru-4B's "released for research" wording goes to review
// even with its GitHub licence recorded; a recorded review settles it.
func TestPgCatalogLicenceHaruGoesToReview(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	rel := f.intake(t, "higurashi-ai/Haru-4B", "apache-2.0")
	rec, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, githubEvidence("apache-2.0"))
	if err != nil || rec.Class != modelapi.LicenceNeedsReview || !strings.Contains(strings.Join(rec.Conflicts, ";"), "research") {
		t.Fatalf("haru record: %+v %v", rec, err)
	}
	cls := modelapi.LicenceCommercial
	if _, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{LicenceClass: &cls, ApprovedWithToken: true,
		Reviewer: "user", Reason: "research wording describes the base checkpoint; Apache-2.0 governs"}); err != nil {
		t.Fatal(err)
	}
	records, err := f.CatalogLicenceRecords(ctx, rel.ID)
	if err != nil || len(records) != 3 {
		t.Fatalf("records: %+v %v", records, err)
	}
	last := records[len(records)-1]
	if last.Class != modelapi.LicenceCommercial || last.DecidedBy != "user" || last.TextSource == nil || last.TextSource.PinnedRef != licenceCommit || !strings.Contains(last.Note, "Apache") {
		t.Fatalf("review record: %+v", last)
	}
	// A review may not hand out commercial_conditions: that is the family template's job.
	cc := modelapi.LicenceCommercialConditions
	if _, err := f.UpdateCatalogRelease(ctx, CatalogOperator, rel.ID, CatalogReleasePatch{LicenceClass: &cc, Reviewer: "user", Reason: "x"}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("conditions by review: %v", err)
	}
}

// PersonaPlex enters pending its family's one-time review, open to the playground meanwhile;
// once the family is approved, applying its template opens the API with conditions shown.
func TestPgCatalogLicenceFamilies(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const model, day, app = "nvidia/personaplex", "2026-12-17", "catalog-nvidia-personaplex-20261217"
	rel := f.intake(t, "nvidia/personaplex-7b-v1", "nvidia-open-model-license")
	if rel.LicenceClass != modelapi.LicenceNeedsReview || rel.LicenceFamily != "nvidia-open-model-license" {
		t.Fatalf("intake: %+v", rel)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "PersonaPlex", Category: "speech_to_speech"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	var allowed bool
	var reason string
	if err := f.pool.QueryRow(ctx, `SELECT playground_allowed, playground_reason FROM catalog_models WHERE model_id=$1`, model).Scan(&allowed, &reason); err != nil || !allowed || reason == "" {
		t.Fatalf("starting position's playground: %v %q %v", allowed, reason, err)
	}
	f.deployCatalogApp(t, app)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day, "baseline"); err != nil {
		t.Fatal(err)
	}
	// The operator's later edits carry the playground decision forward.
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "PersonaPlex", Category: "speech_to_speech", Status: "live",
		PlaygroundAllowed: true, PlaygroundReason: reason}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, model), false); !errors.Is(err, ErrCatalogNotLicensed) {
		t.Fatalf("API before the family review: %v", err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, model), true); err != nil {
		t.Fatalf("playground before the family review: %v", err)
	}
	// The template needs evidence first, and the family is still a draft: the release stays
	// in review, pending.
	if _, err := f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, rel.ID, "nvidia-open-model-license", "catalog agent", ""); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("applied without a record: %v", err)
	}
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, githubEvidence("nvidia-open-model-license")); err != nil {
		t.Fatal(err)
	}
	rec, err := f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, rel.ID, "nvidia-open-model-license", "catalog agent", "")
	if err != nil || rec.Class != modelapi.LicenceNeedsReview || rec.Family != "nvidia-open-model-license" || len(rec.Conflicts) == 0 {
		t.Fatalf("draft family: %+v %v", rec, err)
	}
	// Approval needs the attribution text; an approved family is frozen.
	if _, err := f.ApproveCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", LicenceApproval{By: "user", Token: true}, "counsel reviewed"); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("approved without attribution: %v", err)
	}
	fam := CatalogLicenceFamily{DisplayName: "NVIDIA Open Model License", LicenceIDs: []string{"nvidia-open-model-license"},
		Attribution:  "Licensed by NVIDIA Corporation under the NVIDIA Open Model License",
		Restrictions: []string{"Do not bypass the model's guardrails"}, Caps: []string{}}
	if _, err := f.PutCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", fam); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ApproveCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", LicenceApproval{Token: true}, ""); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("approved by nobody: %v", err)
	}
	// The operator token alone does not approve: the user's licence approval token does.
	if _, err := f.ApproveCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", LicenceApproval{By: "user"}, "counsel reviewed"); !errors.Is(err, ErrLicenceApprovalRequired) {
		t.Fatalf("approved without the approval token: %v", err)
	}
	if got, err := f.ApproveCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", LicenceApproval{By: "user", Token: true}, "counsel reviewed"); err != nil || !got.ApprovedWithToken {
		t.Fatal(got, err)
	}
	if _, err := f.PutCatalogLicenceFamily(ctx, CatalogOperator, "nvidia-open-model-license", fam); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("approved family changed: %v", err)
	}
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_licence_families SET attribution_text='x' WHERE family_id='nvidia-open-model-license'`); err == nil {
		t.Fatal("the schema let an approved family change")
	}
	// A licence outside the family's ids goes to review.
	other := f.intake(t, "lab/other", "cc-by-4.0")
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, other.ID, githubEvidence("cc-by-4.0")); err != nil {
		t.Fatal(err)
	}
	if rec, err := f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, other.ID, "nvidia-open-model-license", "catalog agent", ""); err != nil || rec.Class != modelapi.LicenceNeedsReview {
		t.Fatalf("foreign licence: %+v %v", rec, err)
	}
	rec, err = f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, rel.ID, "nvidia-open-model-license", "catalog agent", "template applied")
	if err != nil || rec.Class != modelapi.LicenceCommercialConditions || len(rec.Conflicts) != 0 {
		t.Fatalf("approved family: %+v %v", rec, err)
	}
	got, err := f.ResolveCatalogModel(ctx, mustRef(t, model), false)
	if err != nil || got.LicenceClass != modelapi.LicenceCommercialConditions {
		t.Fatalf("API after the template: %+v %v", got, err)
	}
	entries, err := f.CatalogPublicModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var pp *modelapi.RealtimeEntry
	for i := range entries {
		if entries[i].ID == model {
			pp = &entries[i]
		}
	}
	if pp == nil || pp.LicenceConditions == nil || pp.LicenceConditions.Attribution != fam.Attribution ||
		len(pp.LicenceConditions.Restrictions) != 1 || pp.LicenceBadge != "Commercial, with conditions" {
		t.Fatalf("listing: %+v", pp)
	}
	d, err := f.CatalogPublicModel(ctx, mustRef(t, model))
	if err != nil || d.Licence == nil || d.Licence.Conditions == nil || d.Licence.Conditions.Family != "nvidia-open-model-license" {
		t.Fatalf("detail: %+v %v", d, err)
	}
}

// Fish enters as needs_agreement: playground only until the signed agreement is recorded.
func TestPgCatalogLicenceAgreements(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	const model, day, app = "fishaudio/realtime1-mini", "2026-12-17", "catalog-fishaudio-realtime1-20261217"
	rel := f.intake(t, "fishaudio/realtime1-mini-thinker", "other")
	if rel.LicenceClass != modelapi.LicenceNeedsAgreement {
		t.Fatalf("fish intake: %s", rel.LicenceClass)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "Fish", Category: "speech_to_speech"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, app)
	// An agreement opens it to the API without a new publish, so it publishes priced.
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("needs_agreement published unpriced: %v", err)
	}
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	// The starting class is a floor: clean evidence, or a family, does not lift it.
	ev := githubEvidence("apache-2.0")
	if rec, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, ev); err != nil || rec.Class != modelapi.LicenceNeedsAgreement {
		t.Fatalf("fish lifted by evidence: %+v %v", rec, err)
	}
	if _, err := f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, rel.ID, "cc-by-4.0", "catalog agent", ""); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("family applied over needs_agreement: %v", err)
	}
	if err := f.MoveCatalogAlias(ctx, CatalogOperator, model, day, "first"); err != nil {
		t.Fatal(err)
	}
	if err := f.PutCatalogModel(ctx, CatalogOperator, model, CatalogModelInput{DisplayName: "Fish", Category: "speech_to_speech", Status: "live"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ResolveCatalogModel(ctx, mustRef(t, model), false); !errors.Is(err, ErrCatalogNotLicensed) {
		t.Fatalf("API without an agreement: %v", err)
	}
	if _, err := f.RecordCatalogAgreement(ctx, CatalogOperator, rel.ID, CatalogAgreementInput{Kind: "hosting", Counterparty: "Fish Audio",
		SignedOn: "2026-12-01", Scope: "hosting", DocumentRef: "doc", RecordedBy: "agent"}); !errors.Is(err, ErrLicenceApprovalRequired) {
		t.Fatalf("agreement without the approval token: %v", err)
	}
	if _, err := f.RecordCatalogAgreement(ctx, CatalogOperator, rel.ID, CatalogAgreementInput{ApprovedWithToken: true, Kind: "hosting", Counterparty: "Fish Audio"}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("agreement without date or scope: %v", err)
	}
	a, err := f.RecordCatalogAgreement(ctx, CatalogOperator, rel.ID, CatalogAgreementInput{ApprovedWithToken: true, Kind: "hosting", Counterparty: "Fish Audio",
		SignedOn: "2026-12-17", Scope: "hosted API", DocumentRef: "contracts/fish-2026-12.pdf", RecordedBy: "user"})
	if err != nil || a.ID == 0 {
		t.Fatalf("agreement: %+v %v", a, err)
	}
	got, err := f.ResolveCatalogModel(ctx, mustRef(t, model), false)
	if err != nil || got.LicenceClass != modelapi.LicenceNeedsAgreement {
		t.Fatalf("API with an agreement: %+v %v", got, err)
	}
	entries, err := f.CatalogPublicModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.ID == model && e.LicenceBadge != "Commercial, under a hosting agreement" {
			t.Fatalf("badge: %q", e.LicenceBadge)
		}
	}
	if _, err := f.pool.Exec(ctx, `DELETE FROM catalog_licence_agreements`); err == nil {
		t.Fatal("agreements are not append-only")
	}
}

// R6's intake contract: a proposal changes nothing until an operator confirms or rejects it,
// once; confirming applies the same rules as a direct record.
func TestPgCatalogLicenceProposals(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	rel := f.intake(t, "Qwen/Qwen3-Omni-30B-A3B-Instruct", "other")
	if rel.LicenceClass != modelapi.LicenceNeedsReview {
		t.Fatalf("intake: %s", rel.LicenceClass)
	}
	records, err := f.CatalogLicenceRecords(ctx, rel.ID)
	if err != nil || len(records) != 1 || records[0].DeclaredTag != "apache-2.0" {
		t.Fatalf("the starting position's declared licence: %+v %v", records, err)
	}
	propose := func(class string) CatalogLicenceRecord {
		t.Helper()
		ev := githubEvidence("apache-2.0")
		ev.TextSource.SHA256 = strings.Repeat("ab", 32)
		p, err := f.ProposeLicenceRecord(ctx, CatalogOperator, rel.ID, LicenceProposal{LicenceEvidenceInput: ev.LicenceEvidenceInput,
			ProposedClass: class, ProposedBy: "r6-intake", Note: "GitHub LICENSE at the pinned commit"})
		if err != nil || p.Status != LicenceProposed {
			t.Fatalf("propose: %+v %v", p, err)
		}
		return p
	}
	if _, err := f.ProposeLicenceRecord(ctx, CatalogOperator, rel.ID, LicenceProposal{LicenceEvidenceInput: LicenceEvidenceInput{
		DeclaredTag: "apache-2.0", TextSource: &LicenceTextSource{Kind: "lab_page", URL: "https://lab.example/licence", SHA256: "xyz"}},
		ProposedBy: "r6-intake"}); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("bad sha256: %v", err)
	}
	p1 := propose(modelapi.LicenceCommercial)
	if f.releaseClass(t, rel.ID) != modelapi.LicenceNeedsReview {
		t.Fatal("a proposal changed the class")
	}
	pending, err := f.ListLicenceProposals(ctx)
	if err != nil || len(pending) != 1 || pending[0].ID != p1.ID {
		t.Fatalf("pending: %+v %v", pending, err)
	}
	if _, err := f.RejectLicenceProposal(ctx, CatalogOperator, p1.ID, "user", ""); !errors.Is(err, ErrCatalogInvalid) {
		t.Fatalf("rejection without a reason: %v", err)
	}
	if r, err := f.RejectLicenceProposal(ctx, CatalogOperator, p1.ID, "user", "wrong commit"); err != nil || r.Status != LicenceRejected || *r.Resolves != p1.ID {
		t.Fatalf("reject: %+v %v", r, err)
	}
	if _, err := f.ConfirmLicenceProposal(ctx, CatalogOperator, p1.ID, LicenceApproval{By: "user"}, ""); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("a rejected proposal confirmed: %v", err)
	}
	p2 := propose(modelapi.LicenceCommercial)
	c, err := f.ConfirmLicenceProposal(ctx, CatalogOperator, p2.ID, LicenceApproval{By: "user"}, "")
	if err != nil || c.Status != LicenceDecided || c.Class != modelapi.LicenceCommercial || *c.Resolves != p2.ID ||
		c.TextSource.SHA256 != strings.Repeat("ab", 32) || f.releaseClass(t, rel.ID) != modelapi.LicenceCommercial {
		t.Fatalf("confirm: %+v %v", c, err)
	}
	if _, err := f.ConfirmLicenceProposal(ctx, CatalogOperator, p2.ID, LicenceApproval{By: "user"}, ""); !errors.Is(err, ErrCatalogConflict) {
		t.Fatalf("confirmed twice: %v", err)
	}
	if pending, err := f.ListLicenceProposals(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("pending after resolving: %+v %v", pending, err)
	}
	// A proposal of commercial that the evidence does not support carries the conflict, and
	// confirming it still sends the release to review.
	haru := f.intake(t, "higurashi-ai/Haru-4B", "apache-2.0")
	ev := githubEvidence("apache-2.0")
	hp, err := f.ProposeLicenceRecord(ctx, CatalogOperator, haru.ID, LicenceProposal{LicenceEvidenceInput: ev.LicenceEvidenceInput,
		ProposedClass: modelapi.LicenceCommercial, ProposedBy: "r6-intake"})
	if err != nil || len(hp.Conflicts) == 0 || len(hp.Narrowing) != 1 {
		t.Fatalf("haru proposal: %+v %v", hp, err)
	}
	if c, err := f.ConfirmLicenceProposal(ctx, CatalogOperator, hp.ID, LicenceApproval{By: "catalog agent"}, ""); err != nil || c.Class != modelapi.LicenceNeedsReview {
		t.Fatalf("haru confirm: %+v %v", c, err)
	}
	fams, err := f.ListLicenceFamilies(ctx)
	if err != nil || len(fams) < 2 {
		t.Fatalf("families: %+v %v", fams, err)
	}
}

// One model's revisions under different classes keep the listing serving: the alias shows the
// conditions of its serving conditions revisions, and none is an error for no one.
func TestPgCatalogLicenceMixedClassListing(t *testing.T) {
	f := newCatalogFixture(t)
	ctx := t.Context()
	f.reviewedGPUCost(t, "H100", 3_000_000)
	f.servingModel(t, "qwen/qwen3-omni", "2026-12-17", "apache-2.0", "catalog-qwen-omni-20261217", false)
	// The release under a family moves to commercial_conditions; another is plain commercial.
	f.exec(t, `UPDATE catalog_licence_families SET attribution_text='Attribution', approved_by='user', approved_at=clock_timestamp(),
  approved_with_token=TRUE WHERE family_id='cc-by-4.0'`)
	rel := f.intake(t, "kyutai/moshiko-pytorch-bf16", "cc-by-4.0")
	if _, err := f.RecordCatalogLicence(ctx, CatalogOperator, rel.ID, githubEvidence("cc-by-4.0")); err != nil {
		t.Fatal(err)
	}
	if rec, err := f.ApplyCatalogLicenceFamily(ctx, CatalogOperator, rel.ID, "cc-by-4.0", "catalog agent", ""); err != nil || rec.Class != modelapi.LicenceCommercialConditions {
		t.Fatalf("apply: %+v %v", rec, err)
	}
	const model, day, app = "qwen/qwen3-omni", "2026-12-18", "catalog-qwen-omni-20261218"
	if _, err := f.AddCatalogRevision(ctx, CatalogOperator, model, revisionInput(rel.ID, day, app, true)); err != nil {
		t.Fatal(err)
	}
	f.deployCatalogApp(t, app)
	if _, err := f.AddCatalogPrice(ctx, CatalogOperator, model, day, CatalogPriceInput{}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.PublishCatalogRevision(ctx, CatalogOperator, model, day); err != nil {
		t.Fatal(err)
	}
	entries, err := f.CatalogPublicModels(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.ID == model && (e.LicenseClass != modelapi.LicenceCommercialConditions || e.LicenceConditions == nil || e.LicenceConditions.Family != "cc-by-4.0") {
			t.Fatalf("alias over mixed classes: %+v", e)
		}
	}
	d, err := f.CatalogPublicModel(ctx, mustRef(t, model+"@2026-12-17"))
	if err != nil || d.Licence == nil || d.Licence.Conditions != nil || d.Licence.Class != modelapi.LicenceCommercial {
		t.Fatalf("the commercial revision: %+v %v", d, err)
	}
	// Re-applying migration 0115 changes nothing (idempotent on every host start).
	if err := f.Migrate(ctx, catalogMigrations+"0115_catalog_licence_classes.sql"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_licence_records WHERE backfilled`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("backfill rerun: %d %v", n, err)
	}
}

// Upgrading a catalog written under the three classes: 0115 replaces the class checks once,
// backfills one record per release, and running it again changes nothing.
func TestPgCatalogLicenceMigrationUpgrade(t *testing.T) {
	ctx := t.Context()
	cf := newCostFixture(t, ctx)
	if err := cf.Migrate(ctx, catalogMigrations+"0096_model_api_credit.sql", catalogMigrations+"0107_compute_billing.sql",
		catalogMigrations+"0110_model_catalog.sql", catalogMigrations+"0111_catalog_prices.sql", catalogMigrations+"0112_catalog_loss_cap.sql"); err != nil {
		t.Fatal(err)
	}
	f := &catalogFixture{costFixture: cf}
	f.exec(t, `INSERT INTO catalog_releases (release_id, source, repo, revision, licence_id, licence_file_id, licence_class,
  modality, intake_by) VALUES
 ('rel_old0000001','huggingface','a/b',$1,'apache-2.0','apache-2.0','commercial','speech','hf-watcher'),
 ('rel_old0000002','huggingface','c/d',$1,'other','','needs_review','speech','hf-watcher')`, licenceCommit)
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_releases SET licence_class='needs_agreement' WHERE release_id='rel_old0000002'`); err == nil {
		t.Fatal("the three-class schema took a new class")
	}
	for range 2 {
		if err := f.Migrate(ctx, catalogMigrations+"0115_catalog_licence_classes.sql"); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := f.pool.QueryRow(ctx, `SELECT count(*) FROM catalog_licence_records WHERE backfilled`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("backfill: %d %v", n, err)
	}
	f.exec(t, `UPDATE catalog_releases SET licence_class='needs_agreement' WHERE release_id='rel_old0000002'`)
	if _, err := f.pool.Exec(ctx, `UPDATE catalog_releases SET licence_class='commercial_conditions', licence_family_id='cc-by-4.0'
WHERE release_id='rel_old0000001'`); err == nil {
		t.Fatal("commercial_conditions under a draft family")
	}
}
