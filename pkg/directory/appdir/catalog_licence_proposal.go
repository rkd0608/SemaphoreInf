package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Licence classes proposed by the intake from dated evidence (Plan 39 R6, ADR-152 §5,
// migration 0117). A proposal is only a proposal: an operator confirms or rejects it.

// proposalClasses are ADR-152 §5's four classes and the intake-only needs_review.
var proposalClasses = []string{"commercial", "commercial_conditions", "needs_agreement", "non_commercial", "needs_review"}

// CatalogLicenceProposalInput is what the intake proposes.
type CatalogLicenceProposalInput struct {
	ProposedClass  string          `json:"proposed_class"`
	Family         string          `json:"family"`
	Families       []string        `json:"families"`
	Reasons        []string        `json:"reasons"`
	Conflicts      []string        `json:"conflicts"`
	Evidence       json.RawMessage `json:"evidence"`
	EvidenceSHA256 string          `json:"evidence_sha256"`
	CollectedAt    time.Time       `json:"collected_at"`
	ProposedBy     string          `json:"proposed_by"`
}

// CatalogLicenceProposal is a stored proposal and its decision.
type CatalogLicenceProposal struct {
	ID             string          `json:"id"`
	ReleaseID      string          `json:"release_id"`
	ProposedClass  string          `json:"proposed_class"`
	Family         string          `json:"family"`
	Families       []string        `json:"families"`
	Reasons        []string        `json:"reasons"`
	Conflicts      []string        `json:"conflicts"`
	Evidence       json.RawMessage `json:"evidence"`
	EvidenceSHA256 string          `json:"evidence_sha256"`
	CollectedAt    time.Time       `json:"collected_at"`
	ProposedBy     string          `json:"proposed_by"`
	ProposedAt     time.Time       `json:"proposed_at"`
	State          string          `json:"state"`
	DecidedClass   *string         `json:"decided_class,omitempty"`
	DecidedBy      string          `json:"decided_by,omitempty"`
	DecidedAt      *time.Time      `json:"decided_at,omitempty"`
	DecisionReason string          `json:"decision_reason,omitempty"`
	Applied        bool            `json:"applied"`
}

// CatalogLicenceDecision confirms (with the proposed class, or Class to override it after
// review) or rejects a proposal. Reviewer and reason are required.
type CatalogLicenceDecision struct {
	Confirm  bool   `json:"confirm"`
	Class    string `json:"class"`
	Reviewer string `json:"reviewer"`
	Reason   string `json:"reason"`
}

const proposalColumns = `proposal_id, release_id, proposed_class, family, families, reasons, conflicts, evidence,
evidence_sha256, collected_at, proposed_by, proposed_at, state, decided_class, decided_by, decided_at, decision_reason, applied`

const (
	maxProposalEvidence = 64 << 10
	maxProposalLine     = 2000
	// maxClockSkew bounds how far ahead of the database host a reported time may be; a far
	// future time would freeze the monotonic intake fields.
	maxClockSkew = 5 * time.Minute
)

var familyRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)

// boundedStrings reports whether list has at most n elements of at most size characters.
func boundedStrings(list []string, n, size int) bool {
	if len(list) > n {
		return false
	}
	for _, s := range list {
		if utf8.RuneCountInString(s) > size {
			return false
		}
	}
	return true
}

// proposalDest is the scan destinations for proposalColumns, then extra.
func proposalDest(p *CatalogLicenceProposal, extra ...any) []any {
	return append([]any{&p.ID, &p.ReleaseID, &p.ProposedClass, &p.Family, &p.Families, &p.Reasons, &p.Conflicts, &p.Evidence,
		&p.EvidenceSHA256, &p.CollectedAt, &p.ProposedBy, &p.ProposedAt, &p.State, &p.DecidedClass, &p.DecidedBy,
		&p.DecidedAt, &p.DecisionReason, &p.Applied}, extra...)
}

func scanProposal(row pgx.Row) (CatalogLicenceProposal, error) {
	var p CatalogLicenceProposal
	err := row.Scan(proposalDest(&p)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, ErrNotFound
	}
	return p, err
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// ProposeCatalogLicence records a proposal for a release. The same evidence again returns the
// existing proposal (created false); new evidence supersedes the open proposal.
func (s *Store) ProposeCatalogLicence(ctx context.Context, actor, releaseID string, in CatalogLicenceProposalInput) (CatalogLicenceProposal, bool, error) {
	if !slices.Contains(proposalClasses, in.ProposedClass) || !digestRE.MatchString(in.EvidenceSHA256) ||
		len(in.Evidence) == 0 || in.CollectedAt.IsZero() || strings.TrimSpace(in.ProposedBy) == "" {
		return CatalogLicenceProposal{}, false, catalogInvalid("a proposal needs one of %s, evidence, its 64-hex sha256, collected_at and proposed_by",
			strings.Join(proposalClasses, ", "))
	}
	var obj map[string]any
	if err := json.Unmarshal(in.Evidence, &obj); err != nil {
		return CatalogLicenceProposal{}, false, catalogInvalid("evidence must be a JSON object")
	}
	if len(in.Evidence) > maxProposalEvidence {
		return CatalogLicenceProposal{}, false, catalogInvalid("evidence is over %d bytes", maxProposalEvidence)
	}
	if in.CollectedAt.After(time.Now().Add(maxClockSkew)) {
		return CatalogLicenceProposal{}, false, catalogInvalid("collected_at is in the future")
	}
	if len(in.ProposedBy) > 100 || (in.Family != "" && !familyRE.MatchString(in.Family)) ||
		!boundedStrings(in.Families, 10, 64) || !boundedStrings(in.Reasons, 50, maxProposalLine) ||
		!boundedStrings(in.Conflicts, 50, maxProposalLine) {
		return CatalogLicenceProposal{}, false, catalogInvalid("family ids must be slugs; at most 10 families, 50 reasons and 50 conflicts of %d characters", maxProposalLine)
	}
	for _, f := range in.Families {
		if !familyRE.MatchString(f) {
			return CatalogLicenceProposal{}, false, catalogInvalid("family %q is not a slug", f)
		}
	}
	id, err := newCatalogID("lp_")
	if err != nil {
		return CatalogLicenceProposal{}, false, err
	}
	var out CatalogLicenceProposal
	created := false
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		// Lock order: the release first, as every catalog write.
		if _, err := scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1 FOR UPDATE`, releaseID)); err != nil {
			return err
		}
		var err error
		// The same evidence again (not counting when it was collected) is the proposal already
		// made, decided or not; evidence that was superseded and has come back is proposed anew.
		var same bool
		err = tx.QueryRow(ctx, `SELECT `+proposalColumns+`, (evidence - 'collected_at') = ($3::jsonb - 'collected_at')
FROM catalog_licence_proposals WHERE release_id=$1 AND evidence_sha256=$2 AND state <> 'superseded'`,
			releaseID, in.EvidenceSHA256, in.Evidence).Scan(proposalDest(&out, &same)...)
		if err == nil {
			if !same {
				return catalogConflict("evidence_sha256 %s is already recorded for other evidence", in.EvidenceSHA256)
			}
			return nil
		}
		if errors.Is(err, pgx.ErrNoRows) {
			err = ErrNotFound
		}
		if !errors.Is(err, ErrNotFound) {
			return fmt.Errorf("read proposal: %w", err)
		}
		if _, err := tx.Exec(ctx, `UPDATE catalog_licence_proposals SET state='superseded' WHERE release_id=$1 AND state='proposed'`,
			releaseID); err != nil {
			return fmt.Errorf("supersede proposal: %w", err)
		}
		out, err = scanProposal(tx.QueryRow(ctx, `
INSERT INTO catalog_licence_proposals (proposal_id, release_id, proposed_class, family, families, reasons, conflicts,
  evidence, evidence_sha256, collected_at, proposed_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
RETURNING `+proposalColumns, id, releaseID, in.ProposedClass, in.Family, nonNil(in.Families), nonNil(in.Reasons),
			nonNil(in.Conflicts), in.Evidence, in.EvidenceSHA256, in.CollectedAt, in.ProposedBy))
		if err != nil {
			return fmt.Errorf("insert proposal: %w", err)
		}
		created = true
		return auditCatalog(ctx, tx, actor, "catalog.licence.propose", releaseID, map[string]any{
			"proposal": id, "class": in.ProposedClass, "family": in.Family, "evidence_sha256": in.EvidenceSHA256})
	})
	return out, created, err
}

// CatalogLicenceProposals lists a release's proposals, newest first.
func (s *Store) CatalogLicenceProposals(ctx context.Context, releaseID string) ([]CatalogLicenceProposal, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+proposalColumns+` FROM catalog_licence_proposals WHERE release_id=$1
ORDER BY proposed_at DESC, proposal_id LIMIT 100`, releaseID)
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (CatalogLicenceProposal, error) { return scanProposal(r) })
	if err != nil {
		return nil, fmt.Errorf("list proposals: %w", err)
	}
	return out, nil
}

// DecideCatalogLicenceProposal confirms or rejects an open proposal. A confirmed class the
// release record can hold (migration 0110 holds commercial, non_commercial and needs_review) is
// written to the release through the same recorded review as PATCH /releases/{id}; the others
// stay confirmed and unapplied until the column is widened, and confirming again then applies
// them. Confirming needs_review is refused: review decides a class.
func (s *Store) DecideCatalogLicenceProposal(ctx context.Context, actor, id string, d CatalogLicenceDecision) (CatalogLicenceProposal, error) {
	d.Reviewer, d.Reason = strings.TrimSpace(d.Reviewer), strings.TrimSpace(d.Reason)
	if d.Reviewer == "" || d.Reason == "" || utf8.RuneCountInString(d.Reviewer) > 100 || utf8.RuneCountInString(d.Reason) > maxProposalLine {
		return CatalogLicenceProposal{}, catalogInvalid("a decision needs the reviewer (at most 100 characters) and a reason (at most %d)", maxProposalLine)
	}
	if !d.Confirm && d.Class != "" {
		return CatalogLicenceProposal{}, catalogInvalid("a rejection takes no class")
	}
	var out CatalogLicenceProposal
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		var releaseID string
		if err := tx.QueryRow(ctx, `SELECT release_id FROM catalog_licence_proposals WHERE proposal_id=$1`, id).Scan(&releaseID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return fmt.Errorf("read proposal: %w", err)
		}
		rel, err := scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1 FOR UPDATE`, releaseID))
		if err != nil {
			return err
		}
		cur, err := scanProposal(tx.QueryRow(ctx, `SELECT `+proposalColumns+` FROM catalog_licence_proposals WHERE proposal_id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if !d.Confirm {
			return rejectProposal(ctx, tx, actor, cur, d, &out)
		}
		return confirmProposal(ctx, tx, actor, rel, cur, d, &out)
	})
	return out, err
}

func rejectProposal(ctx context.Context, tx pgx.Tx, actor string, cur CatalogLicenceProposal, d CatalogLicenceDecision, out *CatalogLicenceProposal) error {
	if cur.State != "proposed" {
		return catalogConflict("proposal %s is %s", cur.ID, cur.State)
	}
	var err error
	*out, err = scanProposal(tx.QueryRow(ctx, `
UPDATE catalog_licence_proposals SET state='rejected', decided_by=$2, decided_at=clock_timestamp(), decision_reason=$3
WHERE proposal_id=$1 RETURNING `+proposalColumns, cur.ID, d.Reviewer, d.Reason))
	if err != nil {
		return fmt.Errorf("reject proposal: %w", err)
	}
	return auditCatalog(ctx, tx, actor, "catalog.licence.reject", cur.ReleaseID, map[string]any{
		"proposal": cur.ID, "reviewer": d.Reviewer, "reason": d.Reason})
}

func confirmProposal(ctx context.Context, tx pgx.Tx, actor string, rel CatalogRelease, cur CatalogLicenceProposal, d CatalogLicenceDecision, out *CatalogLicenceProposal) error {
	class := d.Class
	if class == "" {
		class = cur.ProposedClass
	}
	if !slices.Contains(proposalClasses, class) || class == "needs_review" {
		return catalogInvalid("the decided class must be one of the four classes, not %q: review decides needs_review", class)
	}
	switch {
	case cur.State == "proposed":
	case cur.State == "confirmed" && !cur.Applied && cur.DecidedClass != nil && *cur.DecidedClass == class:
		// A retry of an unapplied confirmation, once the release column can hold the class, and
		// only while no newer evidence has been proposed: a decision on old evidence never
		// overwrites the class later.
		var newer bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM catalog_licence_proposals
WHERE release_id=$1 AND proposal_id<>$2 AND proposed_at > $3)`, cur.ReleaseID, cur.ID, cur.ProposedAt).Scan(&newer); err != nil {
			return fmt.Errorf("check newer proposals: %w", err)
		}
		if newer {
			return catalogConflict("proposal %s was confirmed on evidence a newer proposal replaces; decide that one", cur.ID)
		}
	default:
		return catalogConflict("proposal %s is %s", cur.ID, cur.State)
	}
	applied := modelapi.ValidLicenceClass(class)
	if !applied && cur.State == "confirmed" {
		*out = cur // still not applicable: nothing changes
		return nil
	}
	if applied {
		if err := reviewReleaseLicence(ctx, tx, rel.ID, class, d.Reviewer, d.Reason); err != nil {
			return err
		}
	}
	var err error
	if cur.State == "proposed" {
		*out, err = scanProposal(tx.QueryRow(ctx, `
UPDATE catalog_licence_proposals SET state='confirmed', decided_class=$2, decided_by=$3, decided_at=clock_timestamp(),
  decision_reason=$4, applied=$5
WHERE proposal_id=$1 RETURNING `+proposalColumns, cur.ID, class, d.Reviewer, d.Reason, applied))
	} else {
		*out, err = scanProposal(tx.QueryRow(ctx, `UPDATE catalog_licence_proposals SET applied=$2 WHERE proposal_id=$1
RETURNING `+proposalColumns, cur.ID, applied))
	}
	if err != nil {
		return fmt.Errorf("confirm proposal: %w", err)
	}
	return auditCatalog(ctx, tx, actor, "catalog.licence.confirm", rel.ID, map[string]any{
		"proposal": cur.ID, "class": class, "proposed_class": cur.ProposedClass, "from_class": rel.LicenceClass,
		"applied": applied, "reviewer": d.Reviewer, "reason": d.Reason})
}
