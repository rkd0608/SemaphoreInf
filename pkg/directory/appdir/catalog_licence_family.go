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

// CatalogLicenceFamily is a licence family's template (ADR-152 §5): reviewed once by the user,
// then applied to each release under it. Editable while a draft; frozen once approved.
type CatalogLicenceFamily struct {
	ID           string     `json:"id"`
	DisplayName  string     `json:"display_name"`
	LicenceIDs   []string   `json:"licence_ids"`
	Attribution  string     `json:"attribution_text"`
	Restrictions []string   `json:"restrictions"`
	Caps         []string   `json:"caps"`
	CreatedBy    string     `json:"created_by"`
	ApprovedBy   string     `json:"approved_by,omitempty"`
	ApprovedAt   *time.Time `json:"approved_at,omitempty"`
	ApprovalNote string     `json:"approval_note,omitempty"`
	// ApprovedWithToken records that the approval presented the licence approval token.
	ApprovedWithToken bool `json:"approved_with_token,omitempty"`
}

const familyColumns = `family_id, display_name, licence_ids, attribution_text, restrictions, caps, created_by,
approved_by, approved_at, approval_note, approved_with_token`

func scanFamily(row pgx.Row) (CatalogLicenceFamily, error) {
	var f CatalogLicenceFamily
	err := row.Scan(&f.ID, &f.DisplayName, &f.LicenceIDs, &f.Attribution, &f.Restrictions, &f.Caps, &f.CreatedBy,
		&f.ApprovedBy, &f.ApprovedAt, &f.ApprovalNote, &f.ApprovedWithToken)
	if errors.Is(err, pgx.ErrNoRows) {
		return f, ErrNotFound
	}
	return f, err
}

var familyIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,63}$`)

// cleanTexts trims each entry, drops empty ones and checks the count and length limits.
func cleanTexts(field string, in []string, max, maxLen int) ([]string, error) {
	out := []string{}
	for _, v := range in {
		if len(v) > maxLen {
			return nil, catalogInvalid("each of %s is at most %d characters", field, maxLen)
		}
		if v = strings.TrimSpace(v); v != "" {
			out = append(out, v)
		}
	}
	if len(out) > max {
		return nil, catalogInvalid("%s has at most %d entries", field, max)
	}
	return out, nil
}

func validFamily(id string, in *CatalogLicenceFamily) error {
	if !familyIDPattern.MatchString(id) {
		return catalogInvalid("a family id is lower-case letters, digits, dots and hyphens")
	}
	in.DisplayName, in.Attribution = strings.TrimSpace(in.DisplayName), strings.TrimSpace(in.Attribution)
	if in.DisplayName == "" || len(in.DisplayName) > 120 || len(in.Attribution) > 2000 {
		return catalogInvalid("display_name is required (at most 120 characters); attribution_text is at most 2000")
	}
	ids := make([]string, 0, len(in.LicenceIDs))
	for _, l := range in.LicenceIDs {
		if l = modelapi.NormLicence(l); l != "" && len(l) <= 100 && !slices.Contains(ids, l) {
			ids = append(ids, l)
		}
	}
	if len(ids) == 0 || len(ids) > 20 {
		return catalogInvalid("licence_ids names the 1 to 20 licences the template covers")
	}
	in.LicenceIDs = ids
	var err error
	if in.Restrictions, err = cleanTexts("restrictions", in.Restrictions, 50, 500); err != nil {
		return err
	}
	in.Caps, err = cleanTexts("caps", in.Caps, 20, 500)
	return err
}

// PutCatalogLicenceFamily creates or replaces a draft family's template.
func (s *Store) PutCatalogLicenceFamily(ctx context.Context, actor, id string, in CatalogLicenceFamily) (CatalogLicenceFamily, error) {
	if err := validFamily(id, &in); err != nil {
		return CatalogLicenceFamily{}, err
	}
	var out CatalogLicenceFamily
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanFamily(tx.QueryRow(ctx, `
INSERT INTO catalog_licence_families (family_id, display_name, licence_ids, attribution_text, restrictions, caps, created_by)
VALUES ($1,$2,$3,$4,$5,$6,$7)
ON CONFLICT (family_id) DO UPDATE SET display_name=EXCLUDED.display_name, licence_ids=EXCLUDED.licence_ids,
  attribution_text=EXCLUDED.attribution_text, restrictions=EXCLUDED.restrictions, caps=EXCLUDED.caps,
  updated_at=clock_timestamp()
WHERE catalog_licence_families.approved_at IS NULL
RETURNING `+familyColumns, id, in.DisplayName, in.LicenceIDs, in.Attribution, in.Restrictions, in.Caps, actor))
		if errors.Is(err, ErrNotFound) {
			return catalogConflict("licence family %s is approved and frozen; a changed template is a new family", id)
		}
		if err != nil {
			return fmt.Errorf("put licence family: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence_family.put", id, in)
	})
	return out, err
}

// ApproveCatalogLicenceFamily records the one-time review of a family: who approved it and
// why. Its template is frozen from then on.
func (s *Store) ApproveCatalogLicenceFamily(ctx context.Context, actor, id string, approval LicenceApproval, note string) (CatalogLicenceFamily, error) {
	if !approval.Token {
		return CatalogLicenceFamily{}, fmt.Errorf("%w: approving a licence family", ErrLicenceApprovalRequired)
	}
	approvedBy := approval.By
	approvedBy, note = strings.TrimSpace(approvedBy), strings.TrimSpace(note)
	if approvedBy == "" || len(approvedBy) > 200 || len(note) > 2000 {
		return CatalogLicenceFamily{}, catalogInvalid("approved_by names the reviewer; note is at most 2000 characters")
	}
	var out CatalogLicenceFamily
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, err := scanFamily(tx.QueryRow(ctx, `SELECT `+familyColumns+` FROM catalog_licence_families WHERE family_id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		switch {
		case cur.ApprovedAt != nil:
			return catalogConflict("licence family %s is already approved", id)
		case cur.Attribution == "":
			return catalogConflict("licence family %s needs its attribution text before approval", id)
		}
		out, err = scanFamily(tx.QueryRow(ctx, `
UPDATE catalog_licence_families SET approved_by=$2, approved_at=clock_timestamp(), approval_note=$3, approved_with_token=TRUE,
  updated_at=clock_timestamp()
WHERE family_id=$1 RETURNING `+familyColumns, id, approvedBy, note))
		if err != nil {
			return fmt.Errorf("approve licence family: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence_family.approve", id, map[string]any{"approved_by": approvedBy, "note": note,
			"approved_with_token": true})
	})
	return out, err
}

// ListLicenceFamilies lists the families (R6's intake contract).
func (s *Store) ListLicenceFamilies(ctx context.Context) ([]CatalogLicenceFamily, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+familyColumns+` FROM catalog_licence_families ORDER BY family_id`)
	if err != nil {
		return nil, fmt.Errorf("licence families: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (CatalogLicenceFamily, error) { return scanFamily(r) })
	if err != nil {
		return nil, fmt.Errorf("licence families: %w", err)
	}
	return out, nil
}

// ApplyCatalogLicenceFamily applies a family's template to a release from its latest decided
// record. The release becomes commercial_conditions when the family is approved, the declared
// licence is one the family covers and the evidence has no conflict; otherwise it stays in
// review, under the family (pending), with the reasons recorded.
func (s *Store) ApplyCatalogLicenceFamily(ctx context.Context, actor, release, family, decidedBy, note string) (CatalogLicenceRecord, error) {
	who, note, err := validDecider(decidedBy, note)
	if err != nil {
		return CatalogLicenceRecord{}, err
	}
	var out CatalogLicenceRecord
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, err := lockReleaseLicence(ctx, tx, release)
		if err != nil {
			return err
		}
		last, ok, err := latestLicenceRecord(ctx, tx, release)
		if err != nil {
			return err
		}
		if !ok || last.TextSource == nil {
			return catalogConflict("record the licence text's official source before applying a family")
		}
		out, err = decideLicence(ctx, tx, cur, licenceDecision{evidence: last, requested: modelapi.LicenceCommercialConditions,
			family: family, decidedBy: who, note: note})
		if err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence_family.apply", release, map[string]any{
			"family": family, "record_id": out.ID, "class": out.Class, "from_class": cur.class, "conflicts": out.Conflicts})
	})
	return out, err
}

// ErrLicenceApprovalRequired: the decision needs the user's licence approval token
// (SEMA_LICENCE_APPROVAL_TOKEN), not only the operator token.
var ErrLicenceApprovalRequired = errors.New("appdir: this licence decision needs the licence approval token")

// LicenceApproval names who approved and whether the licence approval token was presented
// (the API sets Token after checking it).
type LicenceApproval struct {
	By    string
	Token bool
}

// CatalogAgreementInput is a signed agreement with the licensor: a hosting agreement opens a
// needs_agreement release; a commercial grant reclassifies a non_commercial one.
type CatalogAgreementInput struct {
	Kind         string `json:"kind"`
	Counterparty string `json:"counterparty"`
	SignedOn     string `json:"signed_on"`
	Scope        string `json:"scope"`
	DocumentRef  string `json:"document_ref"`
	RecordedBy   string `json:"recorded_by"`
	// ApprovedWithToken is set by the API once the licence approval token is checked; a body
	// cannot set it.
	ApprovedWithToken bool `json:"-"`
}

// CatalogAgreement is a recorded agreement.
type CatalogAgreement struct {
	ID        int64  `json:"id"`
	ReleaseID string `json:"release_id"`
	CatalogAgreementInput
	RecordedAt time.Time `json:"recorded_at"`
}

func validAgreement(in *CatalogAgreementInput) error {
	for _, p := range []*string{&in.Kind, &in.Counterparty, &in.SignedOn, &in.Scope, &in.DocumentRef, &in.RecordedBy} {
		*p = strings.TrimSpace(*p)
	}
	switch {
	case in.Kind != "hosting" && in.Kind != "commercial_grant":
		return catalogInvalid("kind is hosting or commercial_grant")
	case in.Counterparty == "" || len(in.Counterparty) > 200 || in.Scope == "" || len(in.Scope) > 1000:
		return catalogInvalid("counterparty and scope are required")
	case in.DocumentRef == "" || len(in.DocumentRef) > 500 || in.RecordedBy == "" || len(in.RecordedBy) > 200:
		return catalogInvalid("document_ref and recorded_by are required")
	}
	signed, err := time.Parse(time.DateOnly, in.SignedOn)
	if err != nil || signed.After(time.Now().UTC().Add(24*time.Hour)) {
		return catalogInvalid("signed_on is the signing date, YYYY-MM-DD, not in the future")
	}
	return nil
}

// RecordCatalogAgreement records a signed agreement on a release. A commercial grant moves a
// non_commercial release to needs_agreement, which the grant then opens.
func (s *Store) RecordCatalogAgreement(ctx context.Context, actor, release string, in CatalogAgreementInput) (CatalogAgreement, error) {
	if err := validAgreement(&in); err != nil {
		return CatalogAgreement{}, err
	}
	if !in.ApprovedWithToken {
		return CatalogAgreement{}, fmt.Errorf("%w: recording a licence agreement", ErrLicenceApprovalRequired)
	}
	out := CatalogAgreement{ReleaseID: release, CatalogAgreementInput: in}
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, err := lockReleaseLicence(ctx, tx, release)
		if err != nil {
			return err
		}
		var last CatalogLicenceRecord
		grant := in.Kind == "commercial_grant" && cur.class == modelapi.LicenceNonCommercial
		if grant {
			var ok bool
			if last, ok, err = latestLicenceRecord(ctx, tx, release); err != nil {
				return err
			}
			if !ok {
				return catalogConflict("release %s has no licence record to reclassify", release)
			}
		}
		if err := tx.QueryRow(ctx, `
INSERT INTO catalog_licence_agreements (release_id, kind, counterparty, signed_on, scope, document_ref, recorded_by,
  approved_with_token)
VALUES ($1,$2,$3,$4::date,$5,$6,$7,TRUE) RETURNING agreement_id, recorded_at`,
			release, in.Kind, in.Counterparty, in.SignedOn, in.Scope, in.DocumentRef, in.RecordedBy).Scan(&out.ID, &out.RecordedAt); err != nil {
			return fmt.Errorf("record agreement: %w", err)
		}
		if grant {
			if _, err := decideLicence(ctx, tx, cur, licenceDecision{evidence: last, requested: modelapi.LicenceNeedsAgreement,
				approved: true, decidedBy: in.RecordedBy, note: "commercial grant from " + in.Counterparty + " signed " + in.SignedOn}); err != nil {
				return err
			}
		}
		return auditCatalog(ctx, tx, actor, "catalog.licence.agreement", release, map[string]any{
			"agreement_id": out.ID, "kind": in.Kind, "counterparty": in.Counterparty, "signed_on": in.SignedOn})
	})
	return out, err
}

// catalogLicenceConditions are the approved templates of the families a model's
// commercial_conditions revisions are under, as the model page and GET /v1/models show them:
// the revision's own, or for the alias every serving and deprecated revision's (merged). nil
// when none is found.
func catalogLicenceConditions(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, model, rev string, alias bool) (*modelapi.LicenceConditions, error) {
	rows, err := q.Query(ctx, `
SELECT DISTINCT f.family_id, f.attribution_text, f.restrictions, f.caps
FROM catalog_revisions r JOIN catalog_releases l USING (release_id)
JOIN catalog_licence_families f ON f.family_id = l.licence_family_id
WHERE r.model_id=$1 AND r.licence_class='commercial_conditions' AND f.approved_at IS NOT NULL
  AND (r.revision_id=$2::date OR ($3 AND r.state IN ('serving','deprecated')))
ORDER BY f.family_id`, model, rev, alias)
	if err != nil {
		return nil, fmt.Errorf("licence conditions of %s: %w", model, err)
	}
	all, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (modelapi.LicenceConditions, error) {
		var c modelapi.LicenceConditions
		return c, r.Scan(&c.Family, &c.Attribution, &c.Restrictions, &c.Caps)
	})
	if err != nil {
		return nil, fmt.Errorf("licence conditions of %s: %w", model, err)
	}
	if len(all) == 0 {
		return nil, nil
	}
	out := all[0]
	for _, c := range all[1:] {
		out.Family += ", " + c.Family
		out.Attribution += "\n" + c.Attribution
		out.Restrictions = append(out.Restrictions, c.Restrictions...)
		out.Caps = append(out.Caps, c.Caps...)
	}
	return &out, nil
}
