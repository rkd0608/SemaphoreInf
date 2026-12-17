package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var (
	ErrOrgStageRequired           = errors.New("appdir: replacements must use a staged deployment")
	ErrCandidateUnready           = errors.New("appdir: the exact candidate revision is not ready")
	ErrRevisionSecretsUnavailable = errors.New("appdir: a required secret version is unavailable")
	ErrOrgImageProof              = errors.New("appdir: invalid exact image proof")
	ErrStagedDeploymentQuota      = errors.New("organization staged deployment limit reached")
)

type OrgRevision struct {
	ResolvedImage  *appspec.ResolvedImage    `json:"resolved_image,omitempty"`
	Artifacts      *appspec.ArtifactManifest `json:"artifacts,omitempty"`
	ID             string                    `json:"id"`
	App            string                    `json:"app"`
	SpecSHA256     string                    `json:"spec_sha256"`
	SecretVersions []string                  `json:"secret_versions"`
	CreatedAt      time.Time                 `json:"created_at"`
	StartupFailure *StartupFailure           `json:"startup_failure,omitempty"`
	StartFailed    *RevisionStartFailure     `json:"start_failed,omitempty"`
}

type OrgDeployment struct {
	ID             string    `json:"id"`
	App            string    `json:"app"`
	RevisionID     string    `json:"revision_id"`
	RollbackSource string    `json:"rollback_source_revision_id,omitempty"`
	State          string    `json:"state"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
	// Image is the revision's exact image reference (repository@sha256:…), when it has one.
	Image          string          `json:"image,omitempty"`
	CandidateReady bool            `json:"candidate_ready,omitempty"`
	StartupFailure *StartupFailure `json:"startup_failure,omitempty"`
	// StartFailed is set when the crash-loop guard failed the revision's start-up (ADR-144).
	StartFailed *RevisionStartFailure `json:"start_failed,omitempty"`
}

// The image reference is the revision's resolved digest; every query reads the operations
// table unaliased, so the subquery names it in full.
const orgDeploymentColumns = `operation_id,app,revision_id,COALESCE(rollback_source_revision_id,''),state,created_at,updated_at,
  COALESCE((SELECT v.resolved_image->>'reference' FROM app_org_revisions v
            WHERE v.revision_id=app_org_deployment_operations.revision_id),'')`

func lockOrgApp(ctx context.Context, tx pgx.Tx, org, app string) (OrgApp, error) {
	var name string
	err := tx.QueryRow(ctx, "SELECT app FROM app_registry WHERE tenant_id=$1 AND app=$2 FOR UPDATE", org, app).Scan(&name)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgApp{}, ErrNotFound
	}
	if err != nil {
		return OrgApp{}, err
	}
	return readOrgApp(ctx, tx, org, app)
}

func authorizeOrgDeployment(ctx context.Context, tx pgx.Tx, actor orgActor, org, app string, refs []string) error {
	if !actor.allowed(OrgBindSecrets) {
		var bound bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS(
  SELECT 1 FROM app_org_revision_state s JOIN app_org_revisions v ON v.org_id=s.org_id
     AND v.app=s.app AND v.revision_id IN (s.active_revision_id,s.desired_revision_id)
  WHERE s.org_id=$1 AND s.app=$2 AND cardinality(v.secret_versions)>0
)`, org, app).Scan(&bound); err != nil {
			return err
		}
		if bound || len(refs) > 0 {
			return ErrForbidden
		}
	}
	return nil
}

func validateRevisionSecrets(ctx context.Context, tx pgx.Tx, org, app string, refs []string) error {
	if len(refs) == 0 {
		return nil
	}
	var count int
	if err := tx.QueryRow(ctx, `
SELECT count(*) FROM (
 SELECT version_id FROM app_org_secret_versions
 WHERE org_id=$1 AND app=$2 AND version_id=ANY($3) AND disabled_at IS NULL
 ORDER BY version_id FOR SHARE
) valid_versions`, org, app, refs).Scan(&count); err != nil {
		return err
	}
	if count != len(refs) {
		return ErrRevisionSecretsUnavailable
	}
	return nil
}

func insertOrgRevision(ctx context.Context, tx pgx.Tx, org, app string, spec json.RawMessage, digest string, refs []string, image *appspec.ResolvedImage, imageCUDA string) (OrgRevision, error) {
	if refs == nil {
		refs = []string{}
	}
	row := OrgRevision{ID: newOrgID("rev_"), App: app, SpecSHA256: digest, SecretVersions: refs, ResolvedImage: image}
	err := tx.QueryRow(ctx, `
INSERT INTO app_org_revisions (revision_id,org_id,app,spec,spec_sha256,secret_versions,resolved_image,created_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,clock_timestamp()) RETURNING created_at`, row.ID, org, app, spec, digest, refs, image).Scan(&row.CreatedAt)
	if err == nil && imageCUDA != "" {
		// Written only when known (migration 0106), so the controller can route it (ADR-146).
		_, err = tx.Exec(ctx, `UPDATE app_org_revisions SET image_cuda=$2 WHERE revision_id=$1`, row.ID, imageCUDA)
	}
	return row, err
}

func resolveOrgImage(app string, spec json.RawMessage, digest string, proof *appspec.ImageProof) (*appspec.ResolvedImage, error) {
	if proof == nil {
		var fields struct{ Artifacts json.RawMessage }
		if json.Unmarshal(spec, &fields) == nil && len(fields.Artifacts) != 0 {
			return nil, errors.Join(ErrOrgImageProof, errors.New("artifact manifests require an exact image proof"))
		}
		return nil, nil
	}
	parsed, err := ParseOrgSpec(app, spec)
	if err != nil {
		return nil, ErrOrgImageProof
	}
	if computed, err := parsed.Digest(); err != nil || computed != digest {
		return nil, ErrOrgImageProof
	}
	image, err := proof.Resolve(parsed.Image)
	if err != nil {
		return nil, errors.Join(ErrOrgImageProof, err)
	}
	return &image, nil
}

func scanOrgDeployment(row pgx.Row) (OrgDeployment, error) {
	var op OrgDeployment
	err := row.Scan(&op.ID, &op.App, &op.RevisionID, &op.RollbackSource, &op.State, &op.CreatedAt, &op.UpdatedAt, &op.Image)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgDeployment{}, ErrNotFound
	}
	return op, err
}

// StageOrgDeployment records desired state and an operation without changing the serving registry.
func (s *Store) StageOrgDeployment(ctx context.Context, token, org, app, key string, spec json.RawMessage, digest string, refs []string) (OrgDeployment, error) {
	return s.StageOrgDeploymentWithImageProof(ctx, token, org, app, key, spec, digest, refs, nil)
}

func (s *Store) StageOrgDeploymentWithImageProof(ctx context.Context, token, org, app, key string, spec json.RawMessage, digest string, refs []string, proof *appspec.ImageProof) (OrgDeployment, error) {
	image, err := resolveOrgImage(app, spec, digest, proof)
	if err != nil {
		return OrgDeployment{}, err
	}
	request := app + "\x00" + digest + "\x00" + strings.Join(refs, "\x00")
	if image != nil {
		request += "\x00" + image.Reference + "\x00" + image.ConfigDigest
	}
	var op OrgDeployment
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		// After authorisation, so only the org's deployers learn the fleet's driver facts.
		imageCUDA, err := s.checkImageCUDA(app, spec, proof)
		if err != nil {
			return err
		}
		return stageOrgRevisionTx(ctx, tx, actor, org, app, key, hashKey(request), "", spec, digest, refs, image, imageCUDA, &op)
	})
	return op, err
}

// StageOrgRollback copies a previously served revision into a new rollout candidate.
// A fresh revision ID requires a fresh worker and cannot inherit an old startup failure.
func (s *Store) StageOrgRollback(ctx context.Context, token, org, app, key, source string) (OrgDeployment, error) {
	if source == "" {
		return OrgDeployment{}, ErrNotFound
	}
	requestHash := hashKey("rollback\x00" + app + "\x00" + source)
	return s.stageOrgRevision(ctx, token, org, app, key, requestHash, source, nil, "", nil, nil)
}

func (s *Store) stageOrgRevision(ctx context.Context, token, org, app, key, requestHash, source string, spec json.RawMessage, digest string, refs []string, image *appspec.ResolvedImage) (OrgDeployment, error) {
	var op OrgDeployment
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		return stageOrgRevisionTx(ctx, tx, actor, org, app, key, requestHash, source, spec, digest, refs, image, "", &op)
	})
	return op, err
}

// stageOrgRevisionTx records a candidate using the caller's organization write lock.
func stageOrgRevisionTx(ctx context.Context, tx pgx.Tx, actor orgActor, org, app, key, requestHash, source string, spec json.RawMessage, digest string, refs []string, image *appspec.ResolvedImage, imageCUDA string, op *OrgDeployment) error {
	current, err := lockOrgApp(ctx, tx, org, app)
	if err != nil {
		return err
	}
	// No new revision for an app being deleted.
	if deleting, err := orgAppDeleteRequested(ctx, tx, org, app); err != nil {
		return err
	} else if deleting {
		return ErrOrgConflict
	}
	if source != "" {
		err := tx.QueryRow(ctx, `
SELECT v.spec,v.spec_sha256,v.secret_versions,v.resolved_image,COALESCE(to_jsonb(v)->>'image_cuda','') FROM app_org_revisions v
WHERE v.org_id=$1 AND v.app=$2 AND v.revision_id=$3 AND v.created_at>=`+incarnationStart("$1", "$2")+`
AND (NOT EXISTS (SELECT 1 FROM app_org_deployment_operations o WHERE o.org_id=$1 AND o.app=$2 AND o.revision_id=v.revision_id)
     OR EXISTS (SELECT 1 FROM app_org_deployment_operations o WHERE o.org_id=$1 AND o.app=$2 AND o.revision_id=v.revision_id AND o.state='promoted'))`,
			org, app, source).Scan(&spec, &digest, &refs, &image, &imageCUDA)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
	}
	if err := authorizeOrgDeployment(ctx, tx, actor, org, app, refs); err != nil {
		return err
	}
	var existingHash string
	var currentIncarnation bool
	err = tx.QueryRow(ctx, `
SELECT request_hash,`+orgDeploymentColumns+`, app=$3 AND created_at>=`+incarnationStart("$1", "$3")+`
FROM app_org_deployment_operations WHERE org_id=$1 AND idempotency_key=$2`,
		org, key, app).Scan(&existingHash, &op.ID, &op.App, &op.RevisionID, &op.RollbackSource, &op.State, &op.CreatedAt, &op.UpdatedAt, &op.Image, &currentIncarnation)
	if err == nil {
		if existingHash != requestHash || !currentIncarnation {
			return ErrOrgConflict
		}
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if current.State != "active" || source == current.ActiveRevision {
		return ErrOrgConflict
	}
	// orgTx holds the organization write lock. Superseding an existing
	// candidate for the same app uses the same staged slot.
	var full bool
	if err := tx.QueryRow(ctx, `
SELECT COALESCE((
    SELECT max_staged_deployments FROM app_org_fleet_limits WHERE org_id=$1 AND app=''
) <= count(*) AND NOT COALESCE(bool_or(app=$2),false),false)
FROM app_org_deployment_operations WHERE org_id=$1 AND state='staged'`, org, app).Scan(&full); err != nil {
		return err
	}
	if full {
		return ErrStagedDeploymentQuota
	}
	if source != "" {
		parsed, err := ParseOrgSpec(app, spec)
		if err != nil {
			return ErrOrgConflict
		}
		if computed, err := parsed.Digest(); err != nil || computed != digest {
			return ErrOrgConflict
		}
		if image != nil && image.ValidateFor(parsed.Image) != nil {
			return ErrOrgImageProof
		}
	}
	if err := validateRevisionSecrets(ctx, tx, org, app, refs); err != nil {
		if source == "" && errors.Is(err, ErrRevisionSecretsUnavailable) {
			return ErrNotFound
		}
		return err
	}
	revision, err := insertOrgRevision(ctx, tx, org, app, spec, digest, refs, image, imageCUDA)
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_deployment_operations SET state='superseded',updated_at=now()
WHERE org_id=$1 AND app=$2 AND state='staged'`, org, app); err != nil {
		return err
	}
	*op, err = scanOrgDeployment(tx.QueryRow(ctx, `
INSERT INTO app_org_deployment_operations
  (operation_id,org_id,app,revision_id,idempotency_key,request_hash,state,rollback_source_revision_id,created_at,updated_at)
VALUES ($1,$2,$3,$4,$5,$6,'staged',NULLIF($7,''),$8,$8) RETURNING `+orgDeploymentColumns,
		newOrgID("dep_"), org, app, revision.ID, key, requestHash, source, revision.CreatedAt))
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_revision_state SET desired_revision_id=$3 WHERE org_id=$1 AND app=$2`,
		org, app, revision.ID); err != nil {
		return err
	}
	action := "deployment.stage"
	if source != "" {
		action = "deployment.rollback"
	}
	return auditOrg(ctx, tx, org, actor, action, op.ID)
}

func (s *Store) OrgDeployments(ctx context.Context, token, org, app string) ([]OrgDeployment, error) {
	var list []OrgDeployment
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, _ orgActor) error {
		if _, err := readOrgApp(ctx, tx, org, app); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT `+orgDeploymentColumns+` FROM app_org_deployment_operations
WHERE org_id=$1 AND app=$2 AND created_at>=`+incarnationStart("$1", "$2")+`
ORDER BY created_at DESC,operation_id DESC LIMIT 50`, org, app)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgDeployment, error) {
			return scanOrgDeployment(row)
		})
		if err != nil {
			return err
		}
		for i := range list {
			if list[i].StartFailed, err = readStartGuard(ctx, tx, org, app, list[i].RevisionID); err != nil {
				return err
			}
		}
		return nil
	})
	return list, err
}

func (s *Store) OrgDeployment(ctx context.Context, token, org, app, operation string) (OrgDeployment, error) {
	var op OrgDeployment
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, _ orgActor) error {
		var err error
		op, err = scanOrgDeployment(tx.QueryRow(ctx, `
SELECT `+orgDeploymentColumns+` FROM app_org_deployment_operations
WHERE org_id=$1 AND app=$2 AND operation_id=$3 AND created_at>=`+incarnationStart("$1", "$2"), org, app, operation))
		if err == nil && op.State == "staged" {
			op.CandidateReady, err = candidateReady(ctx, tx, org, app, op.RevisionID, false)
		}
		if err == nil {
			op.StartupFailure, err = startupFailureMetadata(ctx, tx, org, app, op.RevisionID)
		}
		if err == nil {
			op.StartFailed, err = readStartGuard(ctx, tx, org, app, op.RevisionID)
		}
		return err
	})
	return op, err
}

func (s *Store) OrgRevision(ctx context.Context, token, org, app, revision string) (OrgRevision, error) {
	var row OrgRevision
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, _ orgActor) error {
		var raw json.RawMessage
		err := tx.QueryRow(ctx, `
SELECT revision_id,app,spec_sha256,secret_versions,created_at,resolved_image,spec FROM app_org_revisions
WHERE org_id=$1 AND app=$2 AND revision_id=$3 AND created_at>=`+incarnationStart("$1", "$2"), org, app, revision).
			Scan(&row.ID, &row.App, &row.SpecSHA256, &row.SecretVersions, &row.CreatedAt, &row.ResolvedImage, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if row.ResolvedImage != nil {
			var fields struct{ Artifacts *appspec.ArtifactManifest }
			if err := json.Unmarshal(raw, &fields); err != nil {
				return err
			}
			row.Artifacts = fields.Artifacts
		}
		if row.StartupFailure, err = startupFailureMetadata(ctx, tx, org, app, revision); err != nil {
			return err
		}
		row.StartFailed, err = readStartGuard(ctx, tx, org, app, revision)
		return err
	})
	return row, err
}

func (s *Store) CancelOrgDeployment(ctx context.Context, token, org, app, operation string) (OrgDeployment, error) {
	var op OrgDeployment
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := lockOrgApp(ctx, tx, org, app); err != nil {
			return err
		}
		if err := authorizeOrgDeployment(ctx, tx, actor, org, app, nil); err != nil {
			return err
		}
		var err error
		op, err = scanOrgDeployment(tx.QueryRow(ctx, `
SELECT `+orgDeploymentColumns+` FROM app_org_deployment_operations
WHERE org_id=$1 AND app=$2 AND operation_id=$3 AND created_at>=`+incarnationStart("$1", "$2"), org, app, operation))
		if err != nil || op.State == "cancelled" {
			return err
		}
		if op.State != "staged" {
			return ErrOrgConflict
		}
		return cancelStagedOrgDeploymentTx(ctx, tx, actor, org, app, &op)
	})
	return op, err
}

func cancelStagedOrgDeploymentTx(ctx context.Context, tx pgx.Tx, actor orgActor, org, app string, op *OrgDeployment) error {
	tag, err := tx.Exec(ctx, `
UPDATE app_org_revision_state SET desired_revision_id=active_revision_id
WHERE org_id=$1 AND app=$2 AND desired_revision_id=$3`, org, app, op.RevisionID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrOrgConflict
	}
	*op, err = scanOrgDeployment(tx.QueryRow(ctx, `
UPDATE app_org_deployment_operations SET state='cancelled',updated_at=now()
WHERE org_id=$1 AND app=$2 AND operation_id=$3 RETURNING `+orgDeploymentColumns, org, app, op.ID))
	if err != nil {
		return err
	}
	return auditOrg(ctx, tx, org, actor, "deployment.cancel", op.ID)
}

func candidateReady(ctx context.Context, tx pgx.Tx, org, app, revision string, lock bool) (bool, error) {
	query := `
SELECT r.replica_id FROM app_replicas r
JOIN app_members m ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch
JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.spec_sha256=r.spec_sha256
JOIN app_org_revision_state s ON s.org_id=v.org_id AND s.app=v.app AND s.desired_revision_id=v.revision_id
WHERE v.org_id=$1 AND v.app=$2 AND r.app=v.app AND v.revision_id=$3
 AND s.admission_mode<>'suspended' AND r.state='ready' AND m.expires_at>clock_timestamp()
 -- The same ingress gate as admission: a worker-bound replica needs a gateway-path probe at
 -- its current generation before it can become the target of new sessions.
 AND ` + replicaIngressReady + `
ORDER BY r.replica_id LIMIT 1`
	if lock {
		query += " FOR SHARE OF r"
	}
	var id string
	err := tx.QueryRow(ctx, query, org, app, revision).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func (s *Store) PromoteOrgDeployment(ctx context.Context, token, org, app, operation string) (OrgDeployment, error) {
	var op OrgDeployment
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		return promoteOrgDeploymentTx(ctx, tx, actor, org, app, operation, &op)
	})
	return op, err
}

// promoteOrgDeploymentTx moves traffic only to the exact eligible desired revision.
func promoteOrgDeploymentTx(ctx context.Context, tx pgx.Tx, actor orgActor, org, app, operation string, op *OrgDeployment) error {
	current, err := lockOrgApp(ctx, tx, org, app)
	if err != nil {
		return err
	}
	*op, err = scanOrgDeployment(tx.QueryRow(ctx, `
SELECT `+orgDeploymentColumns+` FROM app_org_deployment_operations
WHERE org_id=$1 AND app=$2 AND operation_id=$3 AND created_at>=`+incarnationStart("$1", "$2"), org, app, operation))
	if err != nil {
		return err
	}
	if err := authorizeOrgDeployment(ctx, tx, actor, org, app, nil); err != nil {
		return err
	}
	if op.State == "promoted" && op.RevisionID == current.ActiveRevision {
		return nil
	}
	if op.State != "staged" || op.RevisionID != current.DesiredRevision || current.State != "active" || current.AdmissionMode == "suspended" {
		return ErrOrgConflict
	}
	var refs []string
	if err := tx.QueryRow(ctx, `SELECT secret_versions FROM app_org_revisions WHERE revision_id=$1`, op.RevisionID).Scan(&refs); err != nil {
		return err
	}
	if err := validateRevisionSecrets(ctx, tx, org, app, refs); err != nil {
		return err
	}
	ready, err := candidateReady(ctx, tx, org, app, op.RevisionID, true)
	if err != nil {
		return err
	}
	if !ready {
		return ErrCandidateUnready
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_registry g SET spec=v.spec,spec_sha256=v.spec_sha256,version=g.version+1,updated_at=now()
FROM app_org_revisions v
WHERE g.tenant_id=$1 AND g.app=$2 AND v.org_id=g.tenant_id AND v.app=g.app AND v.revision_id=$3`,
		org, app, op.RevisionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "DELETE FROM app_org_secret_bindings WHERE org_id=$1 AND app=$2", org, app); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
INSERT INTO app_org_secret_bindings (org_id,app,version_id)
SELECT org_id,app,unnest(secret_versions) FROM app_org_revisions WHERE org_id=$1 AND app=$2 AND revision_id=$3`,
		org, app, op.RevisionID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_revision_state SET active_revision_id=desired_revision_id WHERE org_id=$1 AND app=$2`, org, app); err != nil {
		return err
	}
	*op, err = scanOrgDeployment(tx.QueryRow(ctx, `
UPDATE app_org_deployment_operations SET state='promoted',updated_at=now()
WHERE org_id=$1 AND app=$2 AND operation_id=$3 RETURNING `+orgDeploymentColumns, org, app, operation))
	if err != nil {
		return err
	}
	return auditOrg(ctx, tx, org, actor, "deployment.promote", op.ID)
}
