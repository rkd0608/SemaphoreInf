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
	Gated             bool       `json:"gated"`
	Modality          string     `json:"modality"`
	SizeBytes         *int64     `json:"size_bytes,omitempty"`
	Parameters        *int64     `json:"parameters,omitempty"`
	Likes             *int64     `json:"likes,omitempty"`
	Downloads30d      *int64     `json:"downloads_30d,omitempty"`
	PopularityAt      *time.Time `json:"popularity_at,omitempty"`
	IntakeBy          string     `json:"intake_by"`
	IntakeAt          time.Time  `json:"intake_at"`
	State             string     `json:"state"`
	Notes             string     `json:"notes"`
}

// CatalogReleasePatch changes a release's state, notes or licence class. A class change needs
// the reviewer and a reason; moving to commercial is never automatic.
type CatalogReleasePatch struct {
	State        *string `json:"state"`
	Notes        *string `json:"notes"`
	LicenceClass *string `json:"licence_class"`
	Reviewer     string  `json:"reviewer"`
	Reason       string  `json:"reason"`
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
downloads_30d, popularity_at, intake_by, intake_at, state, notes`

func scanRelease(row pgx.Row) (CatalogRelease, error) {
	var r CatalogRelease
	err := row.Scan(&r.ID, &r.Source, &r.Repo, &r.Revision, &r.LicenceID, &r.LicenceFileID, &r.LicenceURL,
		&r.LicenceClass, &r.LicenceReviewedBy, &r.LicenceReviewedAt, &r.LicenceReviewNote, &r.Gated, &r.Modality,
		&r.SizeBytes, &r.Parameters, &r.Likes, &r.Downloads30d, &r.PopularityAt, &r.IntakeBy, &r.IntakeAt, &r.State, &r.Notes)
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
	r.LicenceClass = modelapi.ClassifyLicence(r.LicenceID, r.LicenceFileID)
	if r.Gated && r.LicenceClass == modelapi.LicenceCommercial {
		r.LicenceClass = modelapi.LicenceNeedsReview
	}
	id, err := newCatalogID("rel_")
	if err != nil {
		return CatalogRelease{}, err
	}
	var out CatalogRelease
	err = s.catalogTx(ctx, func(tx pgx.Tx) error {
		var err error
		out, err = scanRelease(tx.QueryRow(ctx, `
INSERT INTO catalog_releases (release_id, source, repo, revision, licence_id, licence_file_id, licence_url,
  licence_class, gated, modality, size_bytes, parameters, likes, downloads_30d, popularity_at, intake_by, notes)
VALUES ($1,$2,$3,$4,lower($5),lower($6),$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17)
RETURNING `+releaseColumns, id, r.Source, r.Repo, r.Revision, strings.TrimSpace(r.LicenceID), strings.TrimSpace(r.LicenceFileID),
			r.LicenceURL, r.LicenceClass, r.Gated, r.Modality, r.SizeBytes, r.Parameters, r.Likes, r.Downloads30d,
			r.PopularityAt, r.IntakeBy, r.Notes))
		if err != nil {
			return fmt.Errorf("create release: %w", err)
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
			if err := reviewReleaseLicence(ctx, tx, id, *p.LicenceClass, p.Reviewer, p.Reason); err != nil {
				return err
			}
		}
		out, err = scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1`, id))
		if err != nil {
			return err
		}
		return auditCatalog(ctx, tx, actor, "catalog.release.update", id, map[string]any{
			"state": p.State, "notes_changed": p.Notes != nil, "licence_class": p.LicenceClass,
			"from_licence_class": cur.LicenceClass, "reviewer": p.Reviewer, "reason": p.Reason})
	})
	return out, err
}

func reviewReleaseLicence(ctx context.Context, tx pgx.Tx, id, class, reviewer, reason string) error {
	if _, err := tx.Exec(ctx, `
UPDATE catalog_releases SET licence_class=$2, licence_reviewed_by=$3, licence_reviewed_at=clock_timestamp(),
       licence_review_note=$4, updated_at=clock_timestamp()
WHERE release_id=$1`, id, class, strings.TrimSpace(reviewer), strings.TrimSpace(reason)); err != nil {
		return fmt.Errorf("review licence: %w", err)
	}
	// Release, then models in key order, then revisions: the catalog's one lock order.
	if _, err := tx.Exec(ctx, `
SELECT 1 FROM catalog_models WHERE model_id IN (SELECT model_id FROM catalog_revisions WHERE release_id=$1)
ORDER BY model_id FOR UPDATE`, id); err != nil {
		return fmt.Errorf("review licence: %w", err)
	}
	rows, err := tx.Query(ctx, `
UPDATE catalog_revisions SET licence_class=$2 WHERE release_id=$1 AND state <> 'retired' RETURNING model_id`, id, class)
	if err != nil {
		return fmt.Errorf("review licence: %w", err)
	}
	models, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("review licence: %w", err)
	}
	slices.Sort(models)
	for _, m := range slices.Compact(models) {
		if err := refreshCatalogModel(ctx, tx, m); err != nil {
			return err
		}
	}
	return nil
}
