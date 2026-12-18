package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// CatalogRelease is what a lab published: one repo at one commit (ADR-152 §4.1).
type CatalogRelease struct {
	ID                string     `json:"id"`
	Source            string     `json:"source"`
	Repo              string     `json:"repo"`
	Revision          string     `json:"revision"`
	LicenceID         string     `json:"licence_id"`
	LicenceFileID     string     `json:"licence_file_id"`
	LicenceURL        string     `json:"licence_url"`
	LicenceClass      string     `json:"licence_class"`
	LicenceReviewedBy string     `json:"licence_reviewed_by,omitempty"`
	LicenceReviewedAt *time.Time `json:"licence_reviewed_at,omitempty"`
	LicenceReviewNote string     `json:"licence_review_note,omitempty"`
	// LicenceFamily is the licence family the release is under: applied (commercial_conditions)
	// or pending its review.
	LicenceFamily string     `json:"licence_family,omitempty"`
	Gated         bool       `json:"gated"`
	Modality      string     `json:"modality"`
	SizeBytes     *int64     `json:"size_bytes,omitempty"`
	Parameters    *int64     `json:"parameters,omitempty"`
	Likes         *int64     `json:"likes,omitempty"`
	Downloads30d  *int64     `json:"downloads_30d,omitempty"`
	PopularityAt  *time.Time `json:"popularity_at,omitempty"`
	IntakeBy      string     `json:"intake_by"`
	IntakeAt      time.Time  `json:"intake_at"`
	State         string     `json:"state"`
	Notes         string     `json:"notes"`
}

// CatalogReleasePatch changes a release's state, notes or licence class. A class change needs
// the reviewer and a reason; moving to commercial is never automatic.
type CatalogReleasePatch struct {
	State        *string `json:"state"`
	Notes        *string `json:"notes"`
	LicenceClass *string `json:"licence_class"`
	Reviewer     string  `json:"reviewer"`
	Reason       string  `json:"reason"`
	// ApprovedWithToken is set by the API once the licence approval token is checked: a review
	// that loosens the class needs it. A body cannot set it.
	ApprovedWithToken bool `json:"-"`
}

// releaseStates are the moves a release record may make.
var releaseStates = map[string][]string{
	"new":       {"packaging", "rejected"},
	"packaging": {"new", "published", "rejected"},
	"rejected":  {"new"},
	"published": {"rejected"},
}

const releaseColumns = `release_id, source, repo, revision, licence_id, licence_file_id, licence_url, licence_class,
licence_reviewed_by, licence_reviewed_at, licence_review_note, gated, modality, size_bytes, parameters, likes,
downloads_30d, popularity_at, intake_by, intake_at, state, notes, COALESCE(licence_family_id,'')`

func scanRelease(row pgx.Row) (CatalogRelease, error) {
	var r CatalogRelease
	err := row.Scan(&r.ID, &r.Source, &r.Repo, &r.Revision, &r.LicenceID, &r.LicenceFileID, &r.LicenceURL,
		&r.LicenceClass, &r.LicenceReviewedBy, &r.LicenceReviewedAt, &r.LicenceReviewNote, &r.Gated, &r.Modality,
		&r.SizeBytes, &r.Parameters, &r.Likes, &r.Downloads30d, &r.PopularityAt, &r.IntakeBy, &r.IntakeAt, &r.State, &r.Notes, &r.LicenceFamily)
	if errors.Is(err, pgx.ErrNoRows) {
		return r, ErrNotFound
	}
	return r, err
}

func newCatalogID(prefix string) (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("catalog id: %w", err)
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

// CreateCatalogRelease records a release at intake. The licence class is set here from the
// declared licence and the repo's licence file (ADR-152 §5); a gated repo always needs review.
func (s *Store) CreateCatalogRelease(ctx context.Context, actor string, r CatalogRelease) (CatalogRelease, error) {
	r.Repo, r.Revision = strings.TrimSpace(r.Repo), strings.TrimSpace(r.Revision)
	if r.IntakeBy == "" {
		r.IntakeBy = actor
	}
	id, err := newCatalogID("rel_")
	if err != nil {
		return CatalogRelease{}, err
	}
	r.ID = id
	intake := intakeLicenceRecord(r, r.IntakeBy)
	r.LicenceClass = intake.Class
	var out CatalogRelease
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanRelease(tx.QueryRow(ctx, `
INSERT INTO catalog_releases (release_id, source, repo, revision, licence_id, licence_file_id, licence_url,
  licence_class, gated, modality, size_bytes, parameters, likes, downloads_30d, popularity_at, intake_by, notes,
  licence_family_id, licence_playground_reason)
VALUES ($1,$2,$3,$4,lower($5),lower($6),$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,NULLIF($18,''),$19)
RETURNING `+releaseColumns, id, r.Source, r.Repo, r.Revision, strings.TrimSpace(r.LicenceID), strings.TrimSpace(r.LicenceFileID),
			r.LicenceURL, r.LicenceClass, r.Gated, r.Modality, r.SizeBytes, r.Parameters, r.Likes, r.Downloads30d,
			r.PopularityAt, r.IntakeBy, r.Notes, intake.Family, licenceStart(r.Repo).PlaygroundReason))
		if err != nil {
			return fmt.Errorf("create release: %w", err)
		}
		if _, err := insertLicenceRecord(ctx, tx, intake); err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.release.create", id, map[string]any{
			"repo": r.Repo, "revision": r.Revision, "licence_id": out.LicenceID, "licence_class": out.LicenceClass})
	})
	return out, err
}

// CatalogRelease reads one release record.
func (s *Store) CatalogRelease(ctx context.Context, id string) (CatalogRelease, error) {
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	r, err := scanRelease(s.pool.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1`, id))
	if err != nil && !errors.Is(err, ErrNotFound) {
		return r, fmt.Errorf("read release: %w", err)
	}
	return r, err
}

// UpdateCatalogRelease applies a patch. A licence class change is copied to the release's
// revisions: a stricter class at once (live sessions run to their end), a looser one only
// through this recorded review.
func (s *Store) UpdateCatalogRelease(ctx context.Context, actor, id string, p CatalogReleasePatch) (CatalogRelease, error) {
	if p.State == nil && p.Notes == nil && p.LicenceClass == nil {
		return CatalogRelease{}, catalogInvalid("nothing to change")
	}
	if p.LicenceClass != nil && (!modelapi.ValidLicenceClass(*p.LicenceClass) || strings.TrimSpace(p.Reviewer) == "" || strings.TrimSpace(p.Reason) == "") {
		return CatalogRelease{}, catalogInvalid("a licence class change needs a valid class, the reviewer and a reason")
	}
	if p.LicenceClass != nil && *p.LicenceClass == modelapi.LicenceCommercialConditions {
		return CatalogRelease{}, catalogInvalid("commercial_conditions comes from applying an approved licence family")
	}
	var out CatalogRelease
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		cur, err := scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1 FOR UPDATE`, id))
		if err != nil {
			return err
		}
		if p.State != nil && *p.State != cur.State && !slices.Contains(releaseStates[cur.State], *p.State) {
			return catalogConflict("a release cannot move from %s to %s", cur.State, *p.State)
		}
		if p.State != nil || p.Notes != nil {
			if _, err := tx.Exec(ctx, `
UPDATE catalog_releases SET state=COALESCE($2,state), notes=COALESCE($3,notes), updated_at=clock_timestamp()
WHERE release_id=$1`, id, p.State, p.Notes); err != nil {
				return fmt.Errorf("update release: %w", err)
			}
		}
		if p.LicenceClass != nil && *p.LicenceClass != cur.LicenceClass {
			if !p.ApprovedWithToken && !modelapi.StricterOrEqual(*p.LicenceClass, cur.LicenceClass) {
				return fmt.Errorf("%w: a review that loosens %s to %s", ErrLicenceApprovalRequired, cur.LicenceClass, *p.LicenceClass)
			}
			if err := reviewReleaseLicence(ctx, tx, cur, *p.LicenceClass, p.Reviewer, p.Reason); err != nil {
				return err
			}
		}
		out, err = scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1`, id))
		if err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.release.update", id, map[string]any{
			"state": p.State, "notes_changed": p.Notes != nil, "licence_class": p.LicenceClass,
			"from_licence_class": cur.LicenceClass, "reviewer": p.Reviewer, "reason": p.Reason,
			"approved_with_token": p.ApprovedWithToken})
	})
	return out, err
}

// reviewReleaseLicence applies a recorded review's class: it settles conflicts the evidence
// checklist could not (ADR-152 §5). Its record carries the latest evidence and the conflicts the
// review overrode.
func reviewReleaseLicence(ctx context.Context, tx pgx.Tx, rel CatalogRelease, class, reviewer, reason string) error {
	reviewer, reason = strings.TrimSpace(reviewer), strings.TrimSpace(reason)
	cur := lockedRelease{id: rel.ID, class: rel.LicenceClass, repo: rel.Repo, family: rel.LicenceFamily, gated: rel.Gated}
	last, ok, err := latestLicenceRecord(ctx, tx, rel.ID)
	if err != nil {
		return err
	}
	if !ok {
		last = CatalogLicenceRecord{DeclaredTag: modelapi.NormLicence(rel.LicenceID)}
	}
	evClass, conflicts := modelapi.ClassifyEvidence(last.evidence())
	if err := guardNonCommercial(ctx, tx, cur, evClass, class); err != nil {
		return err
	}
	if class == modelapi.LicenceCommercial && last.TextSource == nil {
		return catalogConflict("record the licence text's official source before a commercial review")
	}
	if _, err := tx.Exec(ctx, `
UPDATE catalog_releases SET licence_reviewed_by=$2, licence_reviewed_at=clock_timestamp(), licence_review_note=$3
WHERE release_id=$1`, rel.ID, reviewer, reason); err != nil {
		return fmt.Errorf("review licence: %w", err)
	}
	last.ID, last.ReleaseID, last.Status, last.Resolves = 0, rel.ID, LicenceDecided, nil
	last.Family, last.Class, last.Conflicts = rel.LicenceFamily, class, conflicts
	last.DecidedBy, last.Note = reviewer, "review (overrides the conflicts recorded): "+reason
	if _, err := insertLicenceRecord(ctx, tx, last); err != nil {
		return err
	}
	return setReleaseLicence(ctx, tx, rel.ID, class, rel.LicenceFamily)
}
