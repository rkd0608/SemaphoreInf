package appdir

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Licence records (ADR-152 §5, amended 2026-12-17). Every class decision writes a dated,
// append-only record of the evidence it was made from. Intake (R6) may propose a record; an
// operator confirms or rejects it later.

// Licence record statuses.
const (
	LicenceDecided  = "decided"
	LicenceProposed = "proposed"
	LicenceRejected = "rejected"
)

// LicenceTextSource is where the licence text was read.
type LicenceTextSource struct {
	Kind      string `json:"kind"`       // hf_file, github, lab_page (or semafore for our own code)
	URL       string `json:"url"`        // https
	PinnedRef string `json:"pinned_ref"` // the commit or revision read; a full SHA for github
	SHA256    string `json:"sha256"`     // of the licence text, when taken
	// Licence is the licence the text is; "" means the declared tag.
	Licence string `json:"licence,omitempty"`
}

// LicenceEvidenceInput is the evidence checklist a record states.
type LicenceEvidenceInput struct {
	DeclaredTag string             `json:"declared_tag"`
	TextSource  *LicenceTextSource `json:"text_source,omitempty"`
	BaseModel   string             `json:"base_model"`
	BaseLicence string             `json:"base_licence"`
	Narrowing   []string           `json:"narrowing"`
}

// CatalogLicenceRecordInput is a record an operator (or agent) decides directly. Class is the
// class asked for; "" takes what the evidence supports. commercial_conditions needs Family.
type CatalogLicenceRecordInput struct {
	LicenceEvidenceInput
	Class     string `json:"class"`
	Family    string `json:"family"`
	DecidedBy string `json:"decided_by"`
	Note      string `json:"note"`
	// ApprovedWithToken is set by the API once the licence approval token is checked; a body
	// cannot set it. Asking for needs_agreement over a stricter class needs it.
	ApprovedWithToken bool `json:"-"`
}

// LicenceProposal is a record proposed without being confirmed (R6's intake contract).
type LicenceProposal struct {
	LicenceEvidenceInput
	ProposedClass string `json:"proposed_class"`
	Family        string `json:"family"`
	ProposedBy    string `json:"proposed_by"`
	Note          string `json:"note"`
}

// CatalogLicenceRecord is one dated record on a release.
type CatalogLicenceRecord struct {
	ID          int64              `json:"id"`
	ReleaseID   string             `json:"release_id"`
	Status      string             `json:"status"`
	Resolves    *int64             `json:"resolves,omitempty"`
	DeclaredTag string             `json:"declared_tag"`
	TextSource  *LicenceTextSource `json:"text_source,omitempty"`
	BaseModel   string             `json:"base_model"`
	BaseLicence string             `json:"base_licence"`
	Narrowing   []string           `json:"narrowing"`
	Family      string             `json:"family,omitempty"`
	Class       string             `json:"class"`
	Conflicts   []string           `json:"conflicts"`
	DecidedBy   string             `json:"decided_by"`
	DecidedAt   time.Time          `json:"decided_at"`
	Note        string             `json:"note"`
}

func (r CatalogLicenceRecord) evidence() modelapi.LicenceEvidence {
	e := modelapi.LicenceEvidence{Declared: r.DeclaredTag, BaseModelLicence: r.BaseLicence, Narrowing: strings.Join(r.Narrowing, "; ")}
	if r.TextSource != nil {
		e.SourceKind, e.SourceLicence = r.TextSource.Kind, r.TextSource.Licence
	}
	return e
}

const licenceRecordColumns = `record_id, release_id, status, resolves_record_id, declared_tag, source_kind, source_url,
pinned_ref, source_sha256, source_licence, base_model, base_licence, narrowing, COALESCE(family_id,''), licence_class,
conflicts, decided_by, decided_at, note`

func scanLicenceRecord(row pgx.Row) (CatalogLicenceRecord, error) {
	var r CatalogLicenceRecord
	var src LicenceTextSource
	err := row.Scan(&r.ID, &r.ReleaseID, &r.Status, &r.Resolves, &r.DeclaredTag, &src.Kind, &src.URL, &src.PinnedRef,
		&src.SHA256, &src.Licence, &r.BaseModel, &r.BaseLicence, &r.Narrowing, &r.Family, &r.Class, &r.Conflicts,
		&r.DecidedBy, &r.DecidedAt, &r.Note)
	if src.Kind != "" {
		r.TextSource = &src
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

// insertLicenceRecord writes r (its ID and time are set by the database).
func insertLicenceRecord(ctx context.Context, tx pgx.Tx, r CatalogLicenceRecord) (CatalogLicenceRecord, error) {
	if r.Conflicts == nil {
		r.Conflicts = []string{}
	}
	if r.Narrowing == nil {
		r.Narrowing = []string{}
	}
	var src LicenceTextSource
	if r.TextSource != nil {
		src = *r.TextSource
	}
	out, err := scanLicenceRecord(tx.QueryRow(ctx, `
INSERT INTO catalog_licence_records (release_id, status, resolves_record_id, declared_tag, source_kind, source_url,
  pinned_ref, source_sha256, source_licence, base_model, base_licence, narrowing, family_id, licence_class, conflicts,
  decided_by, note)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,NULLIF($13,''),$14,$15,$16,$17)
RETURNING `+licenceRecordColumns, r.ReleaseID, r.Status, r.Resolves, r.DeclaredTag, src.Kind, src.URL, src.PinnedRef,
		src.SHA256, src.Licence, r.BaseModel, r.BaseLicence, r.Narrowing, r.Family, r.Class, r.Conflicts, r.DecidedBy, r.Note))
	if err != nil {
		return out, fmt.Errorf("licence record: %w", err)
	}
	return out, nil
}

// latestLicenceRecord is the release's newest decided record.
func latestLicenceRecord(ctx context.Context, tx pgx.Tx, release string) (CatalogLicenceRecord, bool, error) {
	r, err := scanLicenceRecord(tx.QueryRow(ctx, `SELECT `+licenceRecordColumns+`
FROM catalog_licence_records WHERE release_id=$1 AND status='decided' ORDER BY record_id DESC LIMIT 1`, release))
	if errors.Is(err, ErrNotFound) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("licence record: %w", err)
	}
	return r, true, nil
}

// CatalogLicenceRecords lists a release's records, oldest first.
func (s *Store) CatalogLicenceRecords(ctx context.Context, release string) ([]CatalogLicenceRecord, error) {
	return s.queryLicenceRecords(ctx, `WHERE release_id=$1 ORDER BY record_id`, release)
}

// ListLicenceProposals lists the proposals no one has confirmed or rejected yet, oldest first.
func (s *Store) ListLicenceProposals(ctx context.Context) ([]CatalogLicenceRecord, error) {
	return s.queryLicenceRecords(ctx, `p WHERE status='proposed' AND NOT EXISTS (
  SELECT 1 FROM catalog_licence_records r WHERE r.resolves_record_id = p.record_id) ORDER BY record_id`)
}

func (s *Store) queryLicenceRecords(ctx context.Context, where string, args ...any) ([]CatalogLicenceRecord, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+licenceRecordColumns+` FROM catalog_licence_records `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("licence records: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (CatalogLicenceRecord, error) { return scanLicenceRecord(r) })
	if err != nil {
		return nil, fmt.Errorf("licence records: %w", err)
	}
	return out, nil
}

var (
	gitCommitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
	sha256Pattern    = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// validEvidence trims and checks the evidence, and fills a text source's licence from the tag.
func validEvidence(in *LicenceEvidenceInput) error {
	in.DeclaredTag = modelapi.NormLicence(in.DeclaredTag)
	in.BaseModel, in.BaseLicence = strings.TrimSpace(in.BaseModel), modelapi.NormLicence(in.BaseLicence)
	narrowing, err := cleanTexts("narrowing", in.Narrowing, 20, 500)
	if err != nil {
		return err
	}
	in.Narrowing = narrowing
	switch {
	case in.DeclaredTag == "" || len(in.DeclaredTag) > 100 || len(in.BaseLicence) > 100:
		return catalogInvalid("declared_tag is required; licence ids are at most 100 characters")
	case len(in.BaseModel) > 200:
		return catalogInvalid("base_model is at most 200 characters")
	case in.BaseModel != "" && in.BaseLicence == "":
		return catalogInvalid("a fine-tune's base_licence is part of the evidence")
	}
	src := in.TextSource
	if src == nil {
		return nil
	}
	src.Kind, src.URL, src.PinnedRef = strings.TrimSpace(src.Kind), strings.TrimSpace(src.URL), strings.TrimSpace(src.PinnedRef)
	src.SHA256, src.Licence = strings.ToLower(strings.TrimSpace(src.SHA256)), modelapi.NormLicence(src.Licence)
	if src.Licence == "" {
		src.Licence = in.DeclaredTag
	}
	switch src.Kind {
	case modelapi.SourceHFFile, modelapi.SourceGitHub, modelapi.SourceLabPage, modelapi.SourceSemafore:
	default:
		return catalogInvalid("text_source.kind is hf_file, github or lab_page")
	}
	switch {
	case !strings.HasPrefix(src.URL, "https://") || len(src.URL) > 500:
		return catalogInvalid("text_source.url is the licence text's https URL")
	case src.Kind == modelapi.SourceGitHub && !gitCommitPattern.MatchString(src.PinnedRef):
		return catalogInvalid("a GitHub source's pinned_ref is a full commit SHA")
	case len(src.PinnedRef) > 200 || len(src.Licence) > 100:
		return catalogInvalid("pinned_ref is at most 200 characters")
	case src.SHA256 != "" && !sha256Pattern.MatchString(src.SHA256):
		return catalogInvalid("text_source.sha256 is 64 lower-case hex digits")
	}
	return nil
}

func validDecider(who, note string) (string, string, error) {
	who, note = strings.TrimSpace(who), strings.TrimSpace(note)
	if who == "" || len(who) > 200 || len(note) > 4000 {
		return "", "", catalogInvalid("name who decided (at most 200 characters); a note is at most 4000")
	}
	return who, note, nil
}

func validRequestedClass(class, family string) error {
	switch {
	case class != "" && !modelapi.ValidLicenceClass(class):
		return catalogInvalid("class %q is not a licence class", class)
	case class == modelapi.LicenceCommercialConditions && family == "":
		return catalogInvalid("commercial_conditions comes from an approved licence family: name it")
	}
	return nil
}

// lockedRelease is a release's licence state read FOR UPDATE.
type lockedRelease struct {
	id, class, repo, family string
	gated                   bool
}

func lockReleaseLicence(ctx context.Context, tx pgx.Tx, id string) (lockedRelease, error) {
	r := lockedRelease{id: id}
	err := tx.QueryRow(ctx, `SELECT licence_class, repo, COALESCE(licence_family_id,''), gated
FROM catalog_releases WHERE release_id=$1 FOR UPDATE`, id).Scan(&r.class, &r.repo, &r.family, &r.gated)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, fmt.Errorf("%w: release %s", ErrNotFound, id)
	}
	if err != nil {
		return r, fmt.Errorf("lock release: %w", err)
	}
	return r, nil
}

// classify decides the class the evidence supports for this release. Its starting position's
// narrowing and a gated repo are conflicts too, and a starting class (Fish: needs_agreement)
// is a floor no evidence lifts; only a recorded review changes it.
func (r lockedRelease) classify(e modelapi.LicenceEvidence) (string, []string) {
	start := licenceStart(r.repo)
	e.Narrowing = start.joinNarrowing(e.Narrowing)
	class, conflicts := modelapi.ClassifyEvidence(e)
	if r.gated && class != modelapi.LicenceNonCommercial {
		class, conflicts = modelapi.LicenceNeedsReview, append(conflicts, "the repo is gated behind extra access terms")
	}
	if start.Class != "" && class != modelapi.LicenceNonCommercial {
		class = start.Class
	}
	return class, conflicts
}

// hasAgreement reports whether a signed agreement of kind ("" any) is recorded on the release.
func hasAgreement(ctx context.Context, tx pgx.Tx, release, kind string) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_licence_agreements
WHERE release_id=$1 AND ($2 = '' OR kind=$2))`, release, kind).Scan(&ok)
	if err != nil {
		return false, fmt.Errorf("agreements: %w", err)
	}
	return ok, nil
}

// guardNonCommercial keeps non-commercial terms closed: when the release is non_commercial or
// its evidence says so, the only looser class is needs_agreement, and only with a recorded
// commercial grant from the licensor.
func guardNonCommercial(ctx context.Context, tx pgx.Tx, cur lockedRelease, evidence, to string) error {
	if to == modelapi.LicenceNonCommercial || (cur.class != modelapi.LicenceNonCommercial && evidence != modelapi.LicenceNonCommercial) {
		return nil
	}
	granted, err := hasAgreement(ctx, tx, cur.id, "commercial_grant")
	if err != nil {
		return err
	}
	if !granted || to != modelapi.LicenceNeedsAgreement {
		return catalogConflict("release %s has non-commercial terms: only a recorded commercial grant from the licensor "+
			"reclassifies it, to needs_agreement", cur.id)
	}
	return nil
}

// licenceDecision is what a decided record is made from.
type licenceDecision struct {
	evidence  CatalogLicenceRecord // DeclaredTag, TextSource, BaseModel, BaseLicence, Narrowing
	requested string               // "" takes what the evidence supports
	family    string               // for commercial_conditions; otherwise a family to wait under
	decidedBy string
	note      string
	resolves  *int64
	approved  bool // the licence approval token was presented
}

// decideLicence writes a decided record and moves the release (and its revisions) to its class:
// - commercial only from evidence with no conflict; any conflict sends it to review;
// - commercial_conditions only from an approved family whose template covers the licence;
// - needs_agreement, needs_review and non_commercial may be asked for (stricter is always fine);
// - non-commercial terms loosen only with a recorded commercial grant.
func decideLicence(ctx context.Context, tx pgx.Tx, cur lockedRelease, d licenceDecision) (CatalogLicenceRecord, error) {
	evClass, conflicts := cur.classify(d.evidence.evidence())
	class, family := evClass, cur.family
	if d.family != "" {
		family = d.family
	}
	switch d.requested {
	case "", modelapi.LicenceCommercial:
	case modelapi.LicenceCommercialConditions:
		var err error
		if class, conflicts, err = familyClass(ctx, tx, cur, d.family, evClass, conflicts, d.evidence.DeclaredTag); err != nil {
			return CatalogLicenceRecord{}, err
		}
	case modelapi.LicenceNeedsAgreement:
		if !d.approved && !modelapi.StricterOrEqual(modelapi.LicenceNeedsAgreement, cur.class) {
			return CatalogLicenceRecord{}, fmt.Errorf("%w: moving %s to needs_agreement", ErrLicenceApprovalRequired, cur.class)
		}
		class = modelapi.LicenceNeedsAgreement
	default:
		class = modelapi.Strictest(evClass, d.requested)
	}
	if err := guardNonCommercial(ctx, tx, cur, evClass, class); err != nil {
		return CatalogLicenceRecord{}, err
	}
	// needs_agreement was decided by a review or a grant; evidence alone does not lift it.
	if cur.class == modelapi.LicenceNeedsAgreement && !d.approved {
		class = modelapi.Strictest(class, modelapi.LicenceNeedsAgreement)
	}
	rec := d.evidence
	rec.ID, rec.ReleaseID, rec.Status, rec.Resolves = 0, cur.id, LicenceDecided, d.resolves
	rec.Narrowing = narrowingWithStart(cur.repo, rec.Narrowing)
	rec.Family, rec.Class, rec.Conflicts, rec.DecidedBy, rec.Note = family, class, conflicts, d.decidedBy, d.note
	out, err := insertLicenceRecord(ctx, tx, rec)
	if err != nil {
		return out, err
	}
	return out, setReleaseLicence(ctx, tx, cur.id, class, family)
}

// familyClass is commercial_conditions when the family is approved, covers the declared licence
// and the evidence has no conflict; otherwise needs_review with the reasons.
func familyClass(ctx context.Context, tx pgx.Tx, cur lockedRelease, family, evClass string, conflicts []string, declared string) (string, []string, error) {
	switch {
	case evClass == modelapi.LicenceCommercial:
		return "", nil, catalogConflict("release %s is permissive; it needs no licence family", cur.id)
	case evClass == modelapi.LicenceNonCommercial:
		return "", nil, catalogConflict("release %s has non-commercial terms; no family applies", cur.id)
	case cur.class == modelapi.LicenceNeedsAgreement || evClass == modelapi.LicenceNeedsAgreement:
		return "", nil, catalogConflict("release %s needs a signed agreement; only a recorded review changes that", cur.id)
	}
	fam, err := scanFamily(tx.QueryRow(ctx, `SELECT `+familyColumns+` FROM catalog_licence_families WHERE family_id=$1 FOR SHARE`, family))
	if errors.Is(err, ErrNotFound) {
		return "", nil, fmt.Errorf("%w: licence family %s", ErrNotFound, family)
	}
	if err != nil {
		return "", nil, fmt.Errorf("licence family: %w", err)
	}
	if !slices.Contains(fam.LicenceIDs, modelapi.NormLicence(declared)) {
		conflicts = append(conflicts, "the licence ("+declared+") differs from family "+family+"'s template")
	}
	if fam.ApprovedAt == nil {
		conflicts = append(conflicts, "licence family "+family+" awaits its one-time review")
	}
	if len(conflicts) > 0 {
		return modelapi.LicenceNeedsReview, conflicts, nil
	}
	return modelapi.LicenceCommercialConditions, conflicts, nil
}

func narrowingWithStart(repo string, narrowing []string) []string {
	start := licenceStart(repo)
	if start.Narrowing == "" || slices.Contains(narrowing, start.Narrowing) {
		return narrowing
	}
	return append(slices.Clone(narrowing), start.Narrowing)
}

func recordFromEvidence(in LicenceEvidenceInput) CatalogLicenceRecord {
	return CatalogLicenceRecord{DeclaredTag: in.DeclaredTag, TextSource: in.TextSource, BaseModel: in.BaseModel,
		BaseLicence: in.BaseLicence, Narrowing: in.Narrowing}
}

// RecordCatalogLicence decides a licence record from the evidence checklist. A permissive
// licence whose official text agrees is commercial without a Hugging Face LICENSE file.
func (s *Store) RecordCatalogLicence(ctx context.Context, actor, release string, in CatalogLicenceRecordInput) (CatalogLicenceRecord, error) {
	if err := validEvidence(&in.LicenceEvidenceInput); err != nil {
		return CatalogLicenceRecord{}, err
	}
	if err := validRequestedClass(in.Class, in.Family); err != nil {
		return CatalogLicenceRecord{}, err
	}
	who, note, err := validDecider(in.DecidedBy, in.Note)
	if err != nil {
		return CatalogLicenceRecord{}, err
	}
	var out CatalogLicenceRecord
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, err := lockReleaseLicence(ctx, tx, release)
		if err != nil {
			return err
		}
		out, err = decideLicence(ctx, tx, cur, licenceDecision{evidence: recordFromEvidence(in.LicenceEvidenceInput),
			requested: in.Class, family: in.Family, decidedBy: who, note: note, approved: in.ApprovedWithToken})
		if err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence.record", release, map[string]any{
			"record_id": out.ID, "class": out.Class, "from_class": cur.class, "conflicts": out.Conflicts, "decided_by": who})
	})
	return out, err
}

// ProposeLicenceRecord records a classification without confirming it: the release keeps its
// class until an operator confirms the proposal (ConfirmLicenceProposal) or rejects it. The
// record carries the class proposed (or, when none is, the one the evidence supports) and the
// conflicts the evidence shows.
func (s *Store) ProposeLicenceRecord(ctx context.Context, actor, release string, in LicenceProposal) (CatalogLicenceRecord, error) {
	if err := validEvidence(&in.LicenceEvidenceInput); err != nil {
		return CatalogLicenceRecord{}, err
	}
	in.ProposedClass, in.Family = strings.TrimSpace(in.ProposedClass), strings.TrimSpace(in.Family)
	if err := validRequestedClass(in.ProposedClass, in.Family); err != nil {
		return CatalogLicenceRecord{}, err
	}
	who, note, err := validDecider(in.ProposedBy, in.Note)
	if err != nil {
		return CatalogLicenceRecord{}, err
	}
	var out CatalogLicenceRecord
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, err := lockReleaseLicence(ctx, tx, release)
		if err != nil {
			return err
		}
		rec := recordFromEvidence(in.LicenceEvidenceInput)
		evClass, conflicts := cur.classify(rec.evidence())
		rec.ReleaseID, rec.Status, rec.Family, rec.Class = release, LicenceProposed, in.Family, evClass
		if in.ProposedClass != "" {
			rec.Class = in.ProposedClass
		}
		if rec.Class == modelapi.LicenceCommercial && evClass != modelapi.LicenceCommercial {
			conflicts = append(conflicts, "the evidence supports "+evClass+", not commercial")
		}
		rec.Narrowing = narrowingWithStart(cur.repo, rec.Narrowing)
		rec.Conflicts, rec.DecidedBy, rec.Note = conflicts, who, note
		if out, err = insertLicenceRecord(ctx, tx, rec); err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence.propose", release, map[string]any{
			"record_id": out.ID, "class": out.Class, "conflicts": conflicts, "proposed_by": who})
	})
	return out, err
}

// lockProposal locks a proposal's release and reads the proposal, refusing one already resolved.
func lockProposal(ctx context.Context, tx pgx.Tx, id int64) (lockedRelease, CatalogLicenceRecord, error) {
	var release string
	if err := tx.QueryRow(ctx, `SELECT release_id FROM catalog_licence_records WHERE record_id=$1 AND status='proposed'`, id).Scan(&release); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return lockedRelease{}, CatalogLicenceRecord{}, fmt.Errorf("%w: licence proposal %d", ErrNotFound, id)
		}
		return lockedRelease{}, CatalogLicenceRecord{}, fmt.Errorf("licence proposal: %w", err)
	}
	cur, err := lockReleaseLicence(ctx, tx, release) // the release lock serializes resolutions
	if err != nil {
		return cur, CatalogLicenceRecord{}, err
	}
	p, err := scanLicenceRecord(tx.QueryRow(ctx, `SELECT `+licenceRecordColumns+` FROM catalog_licence_records p
WHERE record_id=$1 AND NOT EXISTS (SELECT 1 FROM catalog_licence_records r WHERE r.resolves_record_id = p.record_id)`, id))
	if errors.Is(err, ErrNotFound) {
		return cur, p, catalogConflict("licence proposal %d was already confirmed or rejected", id)
	}
	if err != nil {
		return cur, p, fmt.Errorf("licence proposal: %w", err)
	}
	return cur, p, nil
}

// ConfirmLicenceProposal decides a proposal as proposed, under the same rules as a direct
// record: conflicts still send it to review.
func (s *Store) ConfirmLicenceProposal(ctx context.Context, actor string, id int64, approval LicenceApproval, note string) (CatalogLicenceRecord, error) {
	who, note, err := validDecider(approval.By, note)
	if err != nil {
		return CatalogLicenceRecord{}, err
	}
	var out CatalogLicenceRecord
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, p, err := lockProposal(ctx, tx, id)
		if err != nil {
			return err
		}
		if note == "" {
			note = p.Note
		}
		out, err = decideLicence(ctx, tx, cur, licenceDecision{evidence: p, requested: p.Class, family: p.Family,
			decidedBy: who, note: note, resolves: &id, approved: approval.Token})
		if err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence.confirm", cur.id, map[string]any{
			"proposal": id, "record_id": out.ID, "class": out.Class, "from_class": cur.class, "decided_by": who})
	})
	return out, err
}

// RejectLicenceProposal closes a proposal without changing the release.
func (s *Store) RejectLicenceProposal(ctx context.Context, actor string, id int64, decidedBy, note string) (CatalogLicenceRecord, error) {
	who, note, err := validDecider(decidedBy, note)
	if err != nil {
		return CatalogLicenceRecord{}, err
	}
	if note == "" {
		return CatalogLicenceRecord{}, catalogInvalid("a rejection says why in its note")
	}
	var out CatalogLicenceRecord
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, p, err := lockProposal(ctx, tx, id)
		if err != nil {
			return err
		}
		p.ID, p.Status, p.Resolves, p.DecidedBy, p.Note = 0, LicenceRejected, &id, who, note
		if out, err = insertLicenceRecord(ctx, tx, p); err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence.reject", cur.id, map[string]any{"proposal": id, "decided_by": who})
	})
	return out, err
}

// setReleaseLicence sets a release's class and family and copies the class to its revisions:
// release, then models in key order, then revisions (the catalog's one lock order).
func setReleaseLicence(ctx context.Context, tx pgx.Tx, id, class, family string) error {
	if _, err := tx.Exec(ctx, `
UPDATE catalog_releases SET licence_class=$2, licence_family_id=NULLIF($3,''), updated_at=clock_timestamp()
WHERE release_id=$1`, id, class, family); err != nil {
		return fmt.Errorf("set licence: %w", err)
	}
	if _, err := tx.Exec(ctx, `
SELECT 1 FROM catalog_models WHERE model_id IN (SELECT model_id FROM catalog_revisions WHERE release_id=$1)
ORDER BY model_id FOR UPDATE`, id); err != nil {
		return fmt.Errorf("set licence: %w", err)
	}
	rows, err := tx.Query(ctx, `
UPDATE catalog_revisions SET licence_class=$2 WHERE release_id=$1 AND state <> 'retired' AND licence_class <> $2
RETURNING model_id`, id, class)
	if err != nil {
		return fmt.Errorf("set licence: %w", err)
	}
	models, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("set licence: %w", err)
	}
	slices.Sort(models)
	for _, m := range slices.Compact(models) {
		if err := refreshCatalogModel(ctx, tx, m); err != nil {
			return err
		}
	}
	return nil
}

// intakeLicenceRecord is a release's first record, decided at intake from its declared tag,
// its Hugging Face LICENSE file if it has one, and its repo's starting position.
func intakeLicenceRecord(r CatalogRelease, actor string) CatalogLicenceRecord {
	start := licenceStart(r.Repo)
	declared := modelapi.NormLicence(r.LicenceID)
	if start.Declared != "" {
		declared = start.Declared
	}
	rec := CatalogLicenceRecord{ReleaseID: r.ID, Status: LicenceDecided, DeclaredTag: declared, Family: start.Family,
		DecidedBy: actor, Note: "intake"}
	if file := modelapi.NormLicence(r.LicenceFileID); file != "" {
		rec.TextSource = &LicenceTextSource{Kind: modelapi.SourceHFFile, URL: r.LicenceURL, PinnedRef: r.Revision, Licence: file}
		if r.Source == "semafore" {
			rec.TextSource.Kind = modelapi.SourceSemafore
		}
	}
	cur := lockedRelease{repo: r.Repo, gated: r.Gated}
	rec.Class, rec.Conflicts = cur.classify(rec.evidence())
	rec.Narrowing = narrowingWithStart(r.Repo, nil)
	if start.Class != "" && rec.Class == start.Class {
		rec.Note = "intake; starting position (" + startDecision + ")"
	}
	return rec
}
