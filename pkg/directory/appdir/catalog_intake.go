package appdir

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// The Hugging Face watcher's side of the catalog (Plan 39 R6, migration 0116): intake metadata
// and popularity readings per release, and resumable cursors. Release records themselves are
// created with CreateCatalogRelease.

// CatalogIntakeObservation is one reading of a release by the watcher.
type CatalogIntakeObservation struct {
	Revision       string     `json:"revision"`
	PipelineTag    string     `json:"pipeline_tag"`
	Library        string     `json:"library"`
	BaseModels     []string   `json:"base_models"`
	LicenceTag     string     `json:"licence_tag"`
	LicenceName    string     `json:"licence_name"`
	LicenceLink    string     `json:"licence_link"`
	GatedMode      string     `json:"gated_mode"`
	HasLicenceFile bool       `json:"has_licence_file"`
	LicenceFiles   []string   `json:"licence_files"`
	WeightsDigest  string     `json:"weights_digest"`
	WeightFiles    int        `json:"weight_files"`
	CardSHA256     string     `json:"card_sha256"`
	LastModified   *time.Time `json:"last_modified"`
	Likes          int64      `json:"likes"`
	Downloads30d   int64      `json:"downloads_30d"`
	ObservedAt     time.Time  `json:"observed_at"`
	ObservedBy     string     `json:"observed_by"`
}

// CatalogReleaseIntake is a release's intake row.
type CatalogReleaseIntake struct {
	ReleaseID      string     `json:"release_id"`
	PipelineTag    string     `json:"pipeline_tag"`
	Library        string     `json:"library"`
	BaseModels     []string   `json:"base_models"`
	LicenceTag     string     `json:"licence_tag"`
	LicenceName    string     `json:"licence_name"`
	LicenceLink    string     `json:"licence_link"`
	GatedMode      string     `json:"gated_mode"`
	HasLicenceFile bool       `json:"has_licence_file"`
	LicenceFiles   []string   `json:"licence_files"`
	WeightsDigest  string     `json:"weights_digest"`
	WeightFiles    int        `json:"weight_files"`
	CardSHA256     string     `json:"card_sha256"`
	LatestRevision string     `json:"latest_revision"`
	LastModified   *time.Time `json:"last_modified,omitempty"`
	FirstSeenAt    time.Time  `json:"first_seen_at"`
	LastSeenAt     time.Time  `json:"last_seen_at"`
	ObservedBy     string     `json:"observed_by"`
}

const intakeColumns = `release_id, pipeline_tag, library, base_models, licence_tag, licence_name, licence_link, gated_mode,
has_licence_file, licence_files, weights_digest, weight_files, card_sha256, latest_revision, last_modified,
first_seen_at, last_seen_at, observed_by`

func scanIntake(row pgx.Row) (CatalogReleaseIntake, error) {
	var i CatalogReleaseIntake
	err := row.Scan(&i.ReleaseID, &i.PipelineTag, &i.Library, &i.BaseModels, &i.LicenceTag, &i.LicenceName, &i.LicenceLink,
		&i.GatedMode, &i.HasLicenceFile, &i.LicenceFiles, &i.WeightsDigest, &i.WeightFiles, &i.CardSHA256, &i.LatestRevision,
		&i.LastModified, &i.FirstSeenAt, &i.LastSeenAt, &i.ObservedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return i, ErrNotFound
	}
	return i, err
}

// maxClockSkew bounds how far ahead of the store's clock a reported time may be; a far
// future time would freeze the monotonic intake fields.
const maxClockSkew = 5 * time.Minute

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

var (
	commitRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
	digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// RecordCatalogIntake stores a reading of a release: the intake row (created on the first
// reading, then its latest revision and last-seen time), a popularity reading, and the
// release's popularity columns when the reading is the newest. The same reading twice is a
// no-op. A reading whose weights differ from the release's is a conflict: new weights are a new
// release.
func (s *Store) RecordCatalogIntake(ctx context.Context, actor, releaseID string, o CatalogIntakeObservation) (CatalogReleaseIntake, error) {
	if !commitRE.MatchString(o.Revision) || !digestRE.MatchString(o.WeightsDigest) || o.ObservedAt.IsZero() ||
		o.Likes < 0 || o.Downloads30d < 0 || o.ObservedBy == "" {
		return CatalogReleaseIntake{}, catalogInvalid("an intake reading needs a commit, a weights digest, observed_at, observed_by and non-negative counts")
	}
	if o.ObservedAt.After(time.Now().Add(maxClockSkew)) {
		return CatalogReleaseIntake{}, catalogInvalid("observed_at is in the future")
	}
	if len(o.ObservedBy) > 100 || !boundedStrings(o.BaseModels, 10, 200) || !boundedStrings(o.LicenceFiles, 20, 300) {
		return CatalogReleaseIntake{}, catalogInvalid("at most 10 base models of 200 characters and 20 licence files of 300")
	}
	if o.BaseModels == nil {
		o.BaseModels = []string{}
	}
	if o.LicenceFiles == nil {
		o.LicenceFiles = []string{}
	}
	var out CatalogReleaseIntake
	err := s.catalogTx(ctx, func(tx pgx.Tx) error {
		rel, err := scanRelease(tx.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases WHERE release_id=$1 FOR UPDATE`, releaseID))
		if err != nil {
			return err
		}
		cur, err := scanIntake(tx.QueryRow(ctx, `SELECT `+intakeColumns+` FROM catalog_release_intake WHERE release_id=$1`, releaseID))
		switch {
		case errors.Is(err, ErrNotFound):
			if o.Revision != rel.Revision {
				return catalogConflict("the first reading of a release must be at its own revision %s", rel.Revision)
			}
		case err != nil:
			return fmt.Errorf("read intake: %w", err)
		case cur.WeightsDigest != o.WeightsDigest:
			return catalogConflict("release %s has other weights; a new weights digest is a new release", releaseID)
		}
		out, err = scanIntake(tx.QueryRow(ctx, `
INSERT INTO catalog_release_intake (release_id, pipeline_tag, library, base_models, licence_tag, licence_name, licence_link,
  gated_mode, has_licence_file, licence_files, weights_digest, weight_files, card_sha256, latest_revision, last_modified,
  first_seen_at, last_seen_at, observed_by)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$16,$17)
ON CONFLICT (release_id) DO UPDATE SET
  pipeline_tag=EXCLUDED.pipeline_tag, library=EXCLUDED.library, base_models=EXCLUDED.base_models,
  licence_tag=EXCLUDED.licence_tag, licence_name=EXCLUDED.licence_name, licence_link=EXCLUDED.licence_link,
  gated_mode=EXCLUDED.gated_mode, has_licence_file=EXCLUDED.has_licence_file, licence_files=EXCLUDED.licence_files,
  weight_files=EXCLUDED.weight_files, card_sha256=EXCLUDED.card_sha256, latest_revision=EXCLUDED.latest_revision,
  last_modified=EXCLUDED.last_modified, last_seen_at=EXCLUDED.last_seen_at, observed_by=EXCLUDED.observed_by
  WHERE catalog_release_intake.last_seen_at <= EXCLUDED.last_seen_at
RETURNING `+intakeColumns, releaseID, o.PipelineTag, o.Library, o.BaseModels, o.LicenceTag, o.LicenceName, o.LicenceLink,
			o.GatedMode, o.HasLicenceFile, o.LicenceFiles, o.WeightsDigest, o.WeightFiles, o.CardSHA256, o.Revision, o.LastModified,
			o.ObservedAt, o.ObservedBy))
		if errors.Is(err, ErrNotFound) { // an older reading: the row keeps the newer one
			out, err = cur, nil
		}
		if err != nil {
			return fmt.Errorf("record intake: %w", err)
		}
		// History keeps at most one reading an hour per release, so a frequent watcher does not
		// grow the append-only tables without bound; the release row always takes the newest.
		tag, err := tx.Exec(ctx, `
INSERT INTO catalog_release_popularity (release_id, observed_at, likes, downloads_30d)
SELECT $1,$2::timestamptz,$3,$4 WHERE NOT EXISTS (SELECT 1 FROM catalog_release_popularity
  WHERE release_id=$1 AND observed_at > $2::timestamptz - interval '1 hour' AND observed_at < $2::timestamptz + interval '1 hour')
ON CONFLICT DO NOTHING`, releaseID, o.ObservedAt, o.Likes, o.Downloads30d)
		if err != nil {
			return fmt.Errorf("record popularity: %w", err)
		}
		if _, err := tx.Exec(ctx, `
UPDATE catalog_releases SET likes=$2, downloads_30d=$3, popularity_at=$4, updated_at=clock_timestamp()
WHERE release_id=$1 AND (popularity_at IS NULL OR popularity_at < $4)`, releaseID, o.Likes, o.Downloads30d, o.ObservedAt); err != nil {
			return fmt.Errorf("update popularity: %w", err)
		}
		if tag.RowsAffected() == 0 && cur.ReleaseID != "" && cur.LatestRevision == out.LatestRevision {
			return nil // within the hour, same revision: nothing worth an audit row
		}
		return auditCatalog(ctx, tx, actor, "catalog.release.intake", releaseID, map[string]any{
			"revision": o.Revision, "likes": o.Likes, "downloads_30d": o.Downloads30d, "observed_by": o.ObservedBy})
	})
	return out, err
}

// CatalogReleaseLookup finds a release by repo and revision, or by the weights it serves.
type CatalogReleaseLookup struct {
	Source, Repo, Revision, WeightsDigest string
}

// CatalogReleaseMatch is a found release, its intake row (nil before the first reading) and
// whether it matched by "revision" or by "weights".
type CatalogReleaseMatch struct {
	Release CatalogRelease        `json:"release"`
	Intake  *CatalogReleaseIntake `json:"intake,omitempty"`
	Match   string                `json:"match"`
}

// FindCatalogRelease returns the release at exactly (source, repo, revision), else the newest
// release of the repo with the same weights digest, else ErrNotFound.
func (s *Store) FindCatalogRelease(ctx context.Context, q CatalogReleaseLookup) (CatalogReleaseMatch, error) {
	if q.Source == "" || q.Repo == "" || q.Revision == "" || (q.WeightsDigest != "" && !digestRE.MatchString(q.WeightsDigest)) {
		return CatalogReleaseMatch{}, catalogInvalid("a lookup needs source, repo, revision and an optional 64-hex weights digest")
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	m := CatalogReleaseMatch{Match: "revision"}
	var err error
	m.Release, err = scanRelease(s.pool.QueryRow(ctx, `SELECT `+releaseColumns+` FROM catalog_releases
WHERE source=$1 AND repo=$2 AND revision=$3`, q.Source, q.Repo, q.Revision))
	if errors.Is(err, ErrNotFound) && q.WeightsDigest != "" {
		m.Match = "weights"
		m.Release, err = scanRelease(s.pool.QueryRow(ctx, `SELECT `+prefixed("r.", releaseColumns)+`
FROM catalog_releases r JOIN catalog_release_intake i USING (release_id)
WHERE r.source=$1 AND r.repo=$2 AND i.weights_digest=$3 AND r.state <> 'rejected'
ORDER BY r.intake_at DESC LIMIT 1`, q.Source, q.Repo, q.WeightsDigest))
	}
	if err != nil {
		if errors.Is(err, ErrNotFound) {
			return CatalogReleaseMatch{}, err
		}
		return CatalogReleaseMatch{}, fmt.Errorf("find release: %w", err)
	}
	in, err := scanIntake(s.pool.QueryRow(ctx, `SELECT `+intakeColumns+` FROM catalog_release_intake WHERE release_id=$1`, m.Release.ID))
	switch {
	case err == nil:
		m.Intake = &in
	case !errors.Is(err, ErrNotFound):
		return CatalogReleaseMatch{}, fmt.Errorf("find release intake: %w", err)
	}
	return m, nil
}

// prefixed qualifies a comma-separated column list with a table alias.
func prefixed(alias, cols string) string {
	out := make([]byte, 0, len(cols)*2)
	start := true
	for i := 0; i < len(cols); i++ {
		c := cols[i]
		if start && c != ' ' && c != '\n' {
			out = append(out, alias...)
			start = false
		}
		out = append(out, c)
		if c == ',' {
			start = true
		}
	}
	return string(out)
}

var (
	watcherRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	filterKeyRE = regexp.MustCompile(`^(pipeline|author):[A-Za-z0-9][A-Za-z0-9_.-]{0,99}$`)
)

// CatalogIntakeCursor returns a watcher's high-water mark for one filter, if any.
func (s *Store) CatalogIntakeCursor(ctx context.Context, watcher, filter string) (time.Time, bool, error) {
	if !watcherRE.MatchString(watcher) || !filterKeyRE.MatchString(filter) {
		return time.Time{}, false, catalogInvalid("watcher must be a slug and filter pipeline:<tag> or author:<org>")
	}
	ctx, cancel := context.WithTimeout(ctx, catalogTimeout)
	defer cancel()
	var at time.Time
	err := s.pool.QueryRow(ctx, `SELECT high_water FROM catalog_intake_cursors WHERE watcher=$1 AND filter_key=$2`,
		watcher, filter).Scan(&at)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read intake cursor: %w", err)
	}
	return at, true, nil
}

// SetCatalogIntakeCursor moves a watcher's high-water mark forward (never back).
func (s *Store) SetCatalogIntakeCursor(ctx context.Context, actor, watcher, filter string, at time.Time) error {
	if !watcherRE.MatchString(watcher) || !filterKeyRE.MatchString(filter) || at.IsZero() || at.After(time.Now().Add(maxClockSkew)) {
		return catalogInvalid("watcher must be a slug, filter pipeline:<tag> or author:<org>, and the time set and not in the future")
	}
	return s.catalogTx(ctx, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
INSERT INTO catalog_intake_cursors (watcher, filter_key, high_water) VALUES ($1,$2,$3)
ON CONFLICT (watcher, filter_key) DO UPDATE SET high_water=GREATEST(catalog_intake_cursors.high_water, EXCLUDED.high_water),
  updated_at=clock_timestamp()`, watcher, filter, at); err != nil {
			return fmt.Errorf("set intake cursor: %w", err)
		}
		return auditCatalog(ctx, tx, actor, "catalog.intake.cursor", watcher+"/"+filter, map[string]any{"high_water": at})
	})
}
