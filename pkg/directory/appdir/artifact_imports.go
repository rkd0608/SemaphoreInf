package appdir

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

var ErrImportLimit = errors.New("appdir: artifact import outstanding work limit")

const ImportLease = 30 * time.Second
const MaxPendingImports = 4

// Allow two maximum-size bundles while retaining the organization work bound.
const MaxPendingImportBytes int64 = 2 * appspec.MaxArtifactBytes

type ArtifactImportRequest struct {
	Manifest       appspec.ArtifactManifest `json:"manifest"`
	Sources        map[string]string        `json:"sources"`
	SourceRevision string                   `json:"source_revision"`
}

func (r ArtifactImportRequest) Validate() error {
	if r.Manifest.Validate() != nil || len(r.Sources) != len(r.Manifest.Files) || r.SourceRevision == "" || len(r.SourceRevision) > 256 || strings.IndexFunc(r.SourceRevision, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) >= 0 {
		return ErrOrgConflict
	}
	for _, f := range r.Manifest.Files {
		u, e := url.Parse(r.Sources[f.Path])
		if e != nil || len(r.Sources[f.Path]) > 4096 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Opaque != "" || u.Port() != "" && u.Port() != "443" {
			return ErrOrgConflict
		}
	}
	return nil
}

type ArtifactImport struct {
	ID              string `json:"id"`
	Organization    string `json:"organization"`
	App             string `json:"app"`
	State           string `json:"state"`
	ArtifactID      string `json:"artifact_id,omitempty"`
	Attempt         int    `json:"attempt"`
	DownloadedBytes int64  `json:"downloaded_bytes"`
	ReusedBytes     int64  `json:"reused_bytes"`
	FailureCode     string `json:"failure_code,omitempty"`
	// FailureMessage says what went wrong and what to do, for customers; it is chosen by
	// FailureCode from a fixed catalog and never carries source URLs or storage names.
	FailureMessage string `json:"failure_message,omitempty"`
	// FailureDocs is the code's slug on docs.semafore.app, like the API error envelope's docs.
	FailureDocs string    `json:"failure_docs,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	// Internal preparation data and credentials never enter status responses.
	Request ArtifactImportRequest `json:"-"`
	Lease   string                `json:"-"`
}

const importColumns = `job_id,org_id,app,state,CASE WHEN state='succeeded' THEN artifact_id ELSE '' END,attempt,downloaded_bytes,reused_bytes,failure_code,created_at,updated_at`

func scanArtifactImport(row pgx.Row) (ArtifactImport, error) {
	var j ArtifactImport
	err := row.Scan(&j.ID, &j.Organization, &j.App, &j.State, &j.ArtifactID, &j.Attempt, &j.DownloadedBytes, &j.ReusedBytes, &j.FailureCode, &j.CreatedAt, &j.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return describeImportFailure(j), err
}

// describeImportFailure fills the customer explanation for a failed job's code.
func describeImportFailure(j ArtifactImport) ArtifactImport {
	if j.FailureCode == "" {
		return j
	}
	failure, ok := appartifact.LookupImportFailure(j.FailureCode)
	if !ok {
		failure, _ = appartifact.LookupImportFailure(appartifact.ImportFailed)
	}
	j.FailureMessage = failure.Meaning
	if failure.Fix != "" {
		j.FailureMessage += " " + failure.Fix
	}
	j.FailureDocs = failure.Docs()
	return j
}

// importFailureCode stores only documented codes; anything else is import_failed.
func importFailureCode(code string) string {
	if _, ok := appartifact.LookupImportFailure(code); ok {
		return code
	}
	return appartifact.ImportFailed
}

// importAppIdentity is called under the organization's lock. An unused name is a
// distinct snapshot; creating an app before completion invalidates that job.
func importAppIdentity(ctx context.Context, tx pgx.Tx, org, app string) (string, error) {
	var tenant, state, id string
	err := tx.QueryRow(ctx, `SELECT tenant_id,state,COALESCE(app_id,'') FROM app_registry WHERE app=$1 FOR SHARE`, app).Scan(&tenant, &state, &id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if tenant != org || id == "" {
		return "", ErrNotFound
	}
	if state == "deleted" {
		var retired bool
		err := tx.QueryRow(ctx, `SELECT deleted_at IS NOT NULL AND repository_deleted_at IS NOT NULL
FROM app_org_revision_state WHERE org_id=$1 AND app=$2 FOR SHARE`, org, app).Scan(&retired)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !retired) {
			return "", ErrNotFound
		}
		if err != nil {
			return "", err
		}
		// Import before redeploy is necessary when the new revision needs new weights.
		// A different incarnation, including active recreation, changes this snapshot.
		return "retired:" + id, nil
	}
	if state != "active" {
		return "", ErrNotFound
	}
	deleting, err := orgAppDeleteRequested(ctx, tx, org, app)
	if err != nil {
		return "", err
	}
	if deleting {
		return "", ErrNotFound
	}
	return id, nil
}
func (s *Store) CreateArtifactImport(ctx context.Context, token, org, app string, request ArtifactImportRequest) (ArtifactImport, error) {
	if !appspec.ValidName(app) || request.Validate() != nil {
		return ArtifactImport{}, ErrOrgConflict
	}
	request.Manifest = request.Manifest.Canonical()
	raw, err := json.Marshal(request)
	if err != nil {
		return ArtifactImport{}, err
	}
	hash := fmt.Sprintf("%x", sha256.Sum256(raw))
	artifact, _ := request.Manifest.Digest()
	var reserved int64
	for _, f := range request.Manifest.Files {
		reserved += f.Size
	}
	var out ArtifactImport
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := actor.scopedApp(app); err != nil {
			return err
		}
		identity, err := importAppIdentity(ctx, tx, org, app)
		if err != nil {
			return err
		}
		existing, err := scanArtifactImport(tx.QueryRow(ctx, `SELECT `+importColumns+` FROM app_artifact_imports WHERE org_id=$1 AND app=$2 AND app_identity=$3 AND request_hash=$4 AND state IN ('queued','running','cancelling','succeeded') FOR UPDATE`, org, app, identity, hash))
		if err == nil {
			out = existing
			if existing.State == "succeeded" {
				out, err = scanArtifactImport(tx.QueryRow(ctx, `UPDATE app_artifact_imports SET updated_at=clock_timestamp() WHERE job_id=$1 RETURNING `+importColumns, existing.ID))
			}
			return err
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		var count int
		var total int64
		if err := tx.QueryRow(ctx, `SELECT count(*),COALESCE(sum(reserved_bytes),0) FROM app_artifact_imports WHERE org_id=$1 AND state IN ('queued','running','cancelling')`, org).Scan(&count, &total); err != nil {
			return err
		}
		if count >= MaxPendingImports || total > MaxPendingImportBytes-reserved {
			return ErrImportLimit
		}
		out, err = scanArtifactImport(tx.QueryRow(ctx, `INSERT INTO app_artifact_imports(job_id,org_id,app,app_identity,request_hash,artifact_id,request,reserved_bytes) VALUES($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+importColumns, newOrgID("imp_"), org, app, identity, hash, artifact, raw, reserved))
		if err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "artifact.import_requested", out.ID)
	})
	return out, err
}
func (s *Store) OrgArtifactImport(ctx context.Context, token, org, app, id string, cancel bool) (ArtifactImport, error) {
	var out ArtifactImport
	permission := OrgReadApps
	if cancel {
		permission = OrgWriteDeploy
	}
	err := s.orgTx(ctx, token, org, permission, cancel, func(tx pgx.Tx, actor orgActor) error {
		if _, err := actor.scopedApp(app); err != nil {
			return err
		}
		identity, err := importAppIdentity(ctx, tx, org, app)
		if err != nil {
			return err
		}
		out, err = scanArtifactImport(tx.QueryRow(ctx, `SELECT `+importColumns+` FROM app_artifact_imports WHERE job_id=$1 AND org_id=$2 AND app=$3 AND app_identity=$4 FOR UPDATE`, id, org, app, identity))
		if err != nil {
			return err
		}
		if cancel && (out.State == "queued" || out.State == "running") {
			out, err = scanArtifactImport(tx.QueryRow(ctx, `UPDATE app_artifact_imports SET state=CASE WHEN state='queued' THEN 'cancelled' ELSE 'cancelling' END,request=CASE WHEN state='queued' THEN NULL ELSE request END,updated_at=clock_timestamp() WHERE job_id=$1 RETURNING `+importColumns, id))
			if err != nil {
				return err
			}
			return auditOrg(ctx, tx, org, actor, "artifact.import_cancel_requested", id)
		}
		return nil
	})
	return out, err
}

// ClaimArtifactImport leases work to a trusted CPU preparation runner. Expired
// leases may retry idempotent byte publication, but only the current lease may finish.
func (s *Store) ClaimArtifactImport(ctx context.Context) (ArtifactImport, error) {
	rows, err := s.pool.Query(ctx, `SELECT job_id,org_id FROM app_artifact_imports WHERE state='queued' OR (state IN ('running','cancelling') AND lease_until<=clock_timestamp()) ORDER BY created_at LIMIT 32`)
	if err != nil {
		return ArtifactImport{}, err
	}
	type candidate struct{ id, org string }
	candidates, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := r.Scan(&c.id, &c.org)
		return c, err
	})
	if err != nil {
		return ArtifactImport{}, err
	}
	for _, c := range candidates {
		j, err := s.claimArtifactImport(ctx, c.id, c.org)
		if err == nil {
			return j, nil
		}
		if !errors.Is(err, ErrNotFound) {
			return ArtifactImport{}, err
		}
	}
	return ArtifactImport{}, ErrNotFound
}
func (s *Store) claimArtifactImport(ctx context.Context, id, org string) (ArtifactImport, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return ArtifactImport{}, err
	}
	defer tx.Rollback(ctx)
	var archived bool
	if err := tx.QueryRow(ctx, `SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE`, org).Scan(&archived); err != nil {
		return ArtifactImport{}, err
	}
	var app, identity, state string
	var raw []byte
	var expired bool
	var attempt int
	err = tx.QueryRow(ctx, `SELECT app,app_identity,state,request,deadline<=clock_timestamp(),attempt FROM app_artifact_imports WHERE job_id=$1 AND (state='queued' OR (state IN ('running','cancelling') AND lease_until<=clock_timestamp())) FOR UPDATE`, id).Scan(&app, &identity, &state, &raw, &expired, &attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ArtifactImport{}, ErrNotFound
	}
	if err != nil {
		return ArtifactImport{}, err
	}
	current, scopeErr := importAppIdentity(ctx, tx, org, app)
	if scopeErr != nil && !errors.Is(scopeErr, ErrNotFound) {
		return ArtifactImport{}, scopeErr
	}
	terminal, code := "", ""
	switch {
	case state == "cancelling":
		terminal = "cancelled"
	case archived || scopeErr != nil || current != identity:
		terminal = "failed"
		code = appartifact.ImportScopeChanged
	case expired || attempt >= 5:
		terminal = "failed"
		code = appartifact.ImportExpired
	}
	if terminal != "" {
		if _, err := tx.Exec(ctx, `UPDATE app_artifact_imports SET state=$2,failure_code=$3,request=NULL,lease_hash=NULL,lease_until=NULL,updated_at=clock_timestamp() WHERE job_id=$1`, id, terminal, code); err != nil {
			return ArtifactImport{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return ArtifactImport{}, err
		}
		return ArtifactImport{}, ErrNotFound
	}
	lease := newOrgID("imw_")
	j, err := scanArtifactImport(tx.QueryRow(ctx, `UPDATE app_artifact_imports SET state='running',attempt=attempt+1,lease_hash=$2,lease_until=clock_timestamp()+interval '30 seconds',updated_at=clock_timestamp() WHERE job_id=$1 RETURNING `+importColumns, id, hashKey(lease)))
	if err != nil {
		return ArtifactImport{}, err
	}
	if err := json.Unmarshal(raw, &j.Request); err != nil {
		return ArtifactImport{}, err
	}
	j.Lease = lease
	return j, tx.Commit(ctx)
}
func (s *Store) RenewArtifactImport(ctx context.Context, id, lease string) error {
	tag, err := s.pool.Exec(ctx, `UPDATE app_artifact_imports SET lease_until=clock_timestamp()+interval '30 seconds' WHERE job_id=$1 AND lease_hash=$2 AND state='running' AND lease_until>clock_timestamp() AND deadline>clock_timestamp()`, id, hashKey(lease))
	if err == nil && tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return err
}

// FinishArtifactImport records a leased job's outcome. failure is the job's code from
// appartifact.ClassifyImportFailure; empty means the bundle was published.
func (s *Store) FinishArtifactImport(ctx context.Context, id, lease string, report appartifact.PrepareReport, failure string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	var org, app string
	if err := tx.QueryRow(ctx, `SELECT org_id,app FROM app_artifact_imports WHERE job_id=$1`, id).Scan(&org, &app); err != nil {
		return err
	}
	var archived bool
	if err := tx.QueryRow(ctx, `SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE`, org).Scan(&archived); err != nil {
		return err
	}
	var identity, state string
	err = tx.QueryRow(ctx, `SELECT app_identity,state FROM app_artifact_imports WHERE job_id=$1 AND lease_hash=$2 AND state IN ('running','cancelling') AND lease_until>clock_timestamp() AND deadline>clock_timestamp() FOR UPDATE`, id, hashKey(lease)).Scan(&identity, &state)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrStateConflict
	}
	if err != nil {
		return err
	}
	current, scopeErr := importAppIdentity(ctx, tx, org, app)
	if scopeErr != nil && !errors.Is(scopeErr, ErrNotFound) {
		return scopeErr
	}
	code := ""
	switch {
	case state == "cancelling":
		state = "cancelled"
	case archived || scopeErr != nil || current != identity:
		state = "failed"
		code = appartifact.ImportScopeChanged
	case failure == "":
		state = "succeeded"
	default:
		state = "failed"
		code = importFailureCode(failure)
	}
	_, err = tx.Exec(ctx, `UPDATE app_artifact_imports SET state=$2,failure_code=$3,request=NULL,lease_hash=NULL,lease_until=NULL,downloaded_bytes=$4,reused_bytes=$5,updated_at=clock_timestamp() WHERE job_id=$1`, id, state, code, report.DownloadedBytes, report.ReusedBytes)
	if err != nil {
		return err
	}
	return tx.Commit(ctx)
}
