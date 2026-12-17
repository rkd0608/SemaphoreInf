package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

var (
	ErrManagedDeployKeyConflict = errors.New("operation_key_conflict")
	ErrManagedDeployInProgress  = errors.New("operation_in_progress")
	ErrManagedDeployCommitted   = errors.New("already_committed")
)

const managedDeployDeadline = 2 * time.Minute

type OrgManagedDeployment struct {
	ID                    string     `json:"id"`
	App                   string     `json:"app"`
	AppID                 string     `json:"app_id"`
	RevisionID            string     `json:"revision_id"`
	RolloutID             string     `json:"rollout_id,omitempty"`
	State                 string     `json:"state"`
	Reason                string     `json:"reason,omitempty"`
	Committed             bool       `json:"committed"`
	SessionPath           string     `json:"session_path,omitempty"`
	SourceSHA256          string     `json:"source_sha256,omitempty"`
	BuildJobID            string     `json:"build_job_id,omitempty"`
	BuildConfigSHA256     string     `json:"build_config_sha256,omitempty"`
	BuildState            string     `json:"build_state,omitempty"`
	BuildAttemptID        string     `json:"build_attempt_id,omitempty"`
	BuildCleanupConfirmed bool       `json:"build_cleanup_confirmed"`
	Image                 string     `json:"published_image,omitempty"`
	ArtifactID            string     `json:"artifact_id,omitempty"`
	PreparationAttempts   int        `json:"preparation_attempts"`
	PreparationReason     string     `json:"preparation_reason,omitempty"`
	PreparationRetryAt    *time.Time `json:"preparation_retry_at,omitempty"`
	ArtifactsPrepared     bool       `json:"artifacts_prepared"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	Deadline              time.Time  `json:"deadline"`
}

type managedDeployment struct {
	OrgManagedDeployment
	requestHash, actorKind, actorID, baseline string
	due, expired                              bool
}

const managedDeployColumns = `operation_id,app,app_id,revision_id,rollout_id,state,reason,committed,
session_path,created_at,updated_at,deadline,request_hash,actor_kind,actor_id,baseline_revision_id,
next_check_at<=clock_timestamp(),deadline<=clock_timestamp()`

func scanManagedDeployment(row pgx.Row) (managedDeployment, error) {
	var op managedDeployment
	err := row.Scan(&op.ID, &op.App, &op.AppID, &op.RevisionID, &op.RolloutID, &op.State, &op.Reason, &op.Committed,
		&op.SessionPath, &op.CreatedAt, &op.UpdatedAt, &op.Deadline, &op.requestHash, &op.actorKind, &op.actorID,
		&op.baseline, &op.due, &op.expired)
	if errors.Is(err, pgx.ErrNoRows) {
		return op, ErrNotFound
	}
	return op, err
}

// SubmitManagedDeployment starts the artifact-free local CPU slice. Parent insertion
// and initial release/candidate creation commit together. A lost reply has no orphan
// revision to rediscover and the client need not keep a connection open.
func (s *Store) SubmitManagedDeployment(ctx context.Context, token, org, app, key string, raw json.RawMessage, refs []string, proof *appspec.ImageProof) (OrgManagedDeployment, error) {
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil || spec.Protocol != "websocket" || spec.Artifacts != nil {
		return OrgManagedDeployment{}, fmt.Errorf("%w: managed deployment requires an artifact-free local CPU WebSocket app", ErrInvalid)
	}
	if key == "" || len(key) > 80 || proof == nil {
		return OrgManagedDeployment{}, fmt.Errorf("%w: operation key and exact image proof required", ErrInvalid)
	}
	digest, err := spec.Digest()
	if err != nil {
		return OrgManagedDeployment{}, err
	}
	image, err := resolveOrgImage(app, raw, digest, proof)
	if err != nil {
		return OrgManagedDeployment{}, err
	}
	refs = slices.Clone(refs)
	slices.Sort(refs)
	request := hashKey(strings.Join(append([]string{"image-v1", app, digest, image.Reference, image.ConfigDigest, image.Platform}, refs...), "\x00"))
	var op managedDeployment
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := actor.scopedApp(app); err != nil {
			return err
		}
		prior, err := scanManagedDeployment(tx.QueryRow(ctx, "SELECT "+managedDeployColumns+
			" FROM app_managed_deployments WHERE org_id=$1 AND idempotency_key=$2", org, key))
		if err == nil {
			if prior.App != app || prior.requestHash != request {
				return ErrManagedDeployKeyConflict
			}
			if err := scopeManagedDeployment(ctx, tx, org, actor, prior); err != nil {
				return err
			}
			op = prior
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		prior, err = scanManagedDeployment(tx.QueryRow(ctx, "SELECT "+managedDeployColumns+
			" FROM app_managed_deployments WHERE org_id=$1 AND app=$2 AND state='running'", org, app))
		if err == nil {
			if err := scopeManagedDeployment(ctx, tx, org, actor, prior); err != nil {
				return err
			}
			op = prior
			return ErrManagedDeployInProgress
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		var current OrgApp
		current, err = lockOrgApp(ctx, tx, org, app)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return err
		}
		deleting, err := orgAppDeleteRequested(ctx, tx, org, app)
		if err != nil {
			return err
		}
		if (deleting && current.State != "deleted") || (current.State == "active" && current.ActiveRevision != current.DesiredRevision) {
			return ErrOrgConflict
		}
		id := newOrgID("mdp_")
		revision, baseline, rollout := current.ActiveRevision, current.ActiveRevision, ""
		first := current.State != "active"
		if first || (current.SpecSHA256 == digest && current.ResolvedImage != nil && *current.ResolvedImage == *image && slices.Equal(current.SecretVersions, refs)) {
			if err := deployOrgAppTx(ctx, tx, actor, org, app, raw, digest, refs, image, "", &current); err != nil {
				return err
			}
			revision = current.ActiveRevision
		} else {
			var candidate OrgDeployment
			if err := stageOrgRevisionTx(ctx, tx, actor, org, app, id, request, "", raw, digest, refs, image, "", &candidate); err != nil {
				return err
			}
			revision, rollout = candidate.RevisionID, candidate.ID
		}
		op, err = scanManagedDeployment(tx.QueryRow(ctx, `
INSERT INTO app_managed_deployments
 (operation_id,org_id,app,app_id,idempotency_key,request_hash,actor_kind,actor_id,revision_id,
  baseline_revision_id,rollout_id,state,reason,committed,deadline)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'running','waiting_for_readiness',$12,clock_timestamp()+$13::interval)
RETURNING `+managedDeployColumns, id, org, app, current.AppID, key, request, actor.kind, actor.id, revision,
			baseline, rollout, first, pgInterval(managedDeployDeadline)))
		if err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "managed_deployment.submit", op.ID)
	})
	return op.OrgManagedDeployment, err
}

func scopeManagedDeployment(ctx context.Context, tx pgx.Tx, org string, actor orgActor, op managedDeployment) error {
	if _, err := actor.scopedApp(op.App); err != nil {
		return err
	}
	if actor.app != "" {
		var id string
		err := tx.QueryRow(ctx, "SELECT COALESCE(app_id,'') FROM app_registry WHERE tenant_id=$1 AND app=$2 AND state='active'", org, op.App).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && id != op.AppID) {
			return ErrNotFound
		}
		return err
	}
	return nil
}

func readManagedDeployment(ctx context.Context, tx pgx.Tx, org, app, id string) (managedDeployment, error) {
	return scanManagedDeployment(tx.QueryRow(ctx, "SELECT "+managedDeployColumns+
		" FROM app_managed_deployments WHERE org_id=$1 AND app=$2 AND operation_id=$3", org, app, id))
}

func (s *Store) ManagedDeployment(ctx context.Context, token, org, app, id string) (OrgManagedDeployment, error) {
	var op managedDeployment
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		var err error
		op, err = readManagedDeployment(ctx, tx, org, app, id)
		if err != nil {
			return err
		}
		if err := scopeManagedDeployment(ctx, tx, org, actor, op); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `SELECT preparation_attempts,preparation_reason,preparation_retry_at FROM app_managed_deployments WHERE operation_id=$1`, op.ID).Scan(&op.PreparationAttempts, &op.PreparationReason, &op.PreparationRetryAt); err != nil {
			return err
		}
		var sourceInstalled bool
		if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_sources') IS NOT NULL").Scan(&sourceInstalled); err != nil || !sourceInstalled {
			return err
		}
		var sourceSpec json.RawMessage
		err = tx.QueryRow(ctx, `SELECT source_sha256,spec,COALESCE(to_jsonb(app_build_sources)->>'build_config_sha256',''),
CASE WHEN verified_upload_id<>'' THEN 'bld_'||substr(operation_id,5) ELSE '' END
FROM app_build_sources WHERE operation_id=$1`, op.ID).Scan(&op.SourceSHA256, &sourceSpec, &op.BuildConfigSHA256, &op.BuildJobID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // supplied-image operation
		}
		if err != nil || op.BuildJobID == "" {
			return err
		}
		var spec appspec.Spec
		if err := json.Unmarshal(sourceSpec, &spec); err != nil {
			return err
		}
		if spec.Artifacts != nil {
			op.ArtifactID, err = spec.Artifacts.Digest()
			if err != nil {
				return err
			}
			if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_org_artifact_preparation WHERE org_id=$1 AND app=$2 AND revision_id=$3 AND artifact_sha256=$4 AND prepared_at IS NOT NULL)", org, app, op.RevisionID, op.ArtifactID).Scan(&op.ArtifactsPrepared); err != nil {
				return err
			}
		}
		var launches bool
		if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_launches') IS NOT NULL").Scan(&launches); err != nil {
			return err
		}
		if launches {
			if err := tx.QueryRow(ctx, `SELECT j.state,COALESCE(l.attempt_id,''),j.state='stopped'
FROM app_build_jobs j LEFT JOIN app_build_launches l ON l.job_id=j.job_id AND l.fence=j.fence WHERE j.job_id=$1`, op.BuildJobID).Scan(&op.BuildState, &op.BuildAttemptID, &op.BuildCleanupConfirmed); err != nil {
				return err
			}
		}
		var publicationInstalled bool
		if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_publications') IS NOT NULL").Scan(&publicationInstalled); err != nil || !publicationInstalled {
			return err
		}
		var pub BuildPublication
		err = tx.QueryRow(ctx, "SELECT tag,receipt FROM app_build_publications WHERE operation_id=$1 AND published_at IS NOT NULL", op.ID).Scan(&pub.Tag, &pub.Receipt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		op.Image = pub.image().Reference
		return nil
	})
	return op.OrgManagedDeployment, err
}

// ManagedDeploymentByKey recovers an acknowledged or ambiguous submission
// without needing the customer's original working tree or resubmitting a build.
func (s *Store) ManagedDeploymentByKey(ctx context.Context, token, org, app, key string) (OrgManagedDeployment, error) {
	if key == "" || len(key) > 80 {
		return OrgManagedDeployment{}, ErrInvalid
	}
	var id string
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		op, err := scanManagedDeployment(tx.QueryRow(ctx, "SELECT "+managedDeployColumns+" FROM app_managed_deployments WHERE org_id=$1 AND app=$2 AND idempotency_key=$3", org, app, key))
		if err != nil {
			return err
		}
		if err := scopeManagedDeployment(ctx, tx, org, actor, op); err != nil {
			return err
		}
		id = op.ID
		return nil
	})
	if err != nil {
		return OrgManagedDeployment{}, err
	}
	return s.ManagedDeployment(ctx, token, org, app, id)
}

func managedChild(ctx context.Context, tx pgx.Tx, org string, op managedDeployment) (OrgDeployment, error) {
	if op.RolloutID == "" {
		return OrgDeployment{}, nil
	}
	return scanOrgDeployment(tx.QueryRow(ctx, "SELECT "+orgDeploymentColumns+
		" FROM app_org_deployment_operations WHERE org_id=$1 AND app=$2 AND operation_id=$3 AND revision_id=$4",
		org, op.App, op.RolloutID, op.RevisionID))
}

func finishManagedDeployment(ctx context.Context, tx pgx.Tx, op managedDeployment, state, reason, path string, committed bool) (managedDeployment, error) {
	if op.RevisionID == "" {
		if _, err := tx.Exec(ctx, "DELETE FROM app_build_targets WHERE operation_id=$1", op.ID); err != nil {
			return op, err
		}
	}
	return scanManagedDeployment(tx.QueryRow(ctx, `
UPDATE app_managed_deployments
SET state=$2,reason=$3,session_path=$4,committed=$5,updated_at=clock_timestamp()
WHERE operation_id=$1 AND state='running' RETURNING `+managedDeployColumns, op.ID, state, reason, path, committed))
}

func succeedManagedDeployment(ctx context.Context, tx pgx.Tx, op managedDeployment) (managedDeployment, error) {
	path := OrgAppStatus{App: op.App}
	path.setSessionPath()
	return finishManagedDeployment(ctx, tx, op, "succeeded", "", path.SessionPath, true)
}

func (s *Store) CancelManagedDeployment(ctx context.Context, token, org, app, id string) (OrgManagedDeployment, error) {
	var op managedDeployment
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		var err error
		op, err = readManagedDeployment(ctx, tx, org, app, id)
		if err != nil {
			return err
		}
		if err := scopeManagedDeployment(ctx, tx, org, actor, op); err != nil {
			return err
		}
		if op.Committed || op.State == "cancelled" {
			return nil
		}
		if op.State != "running" {
			return ErrOrgConflict
		}
		if op.RevisionID == "" {
			if _, err := lockBuildTarget(ctx, tx, app); err != nil {
				return err
			}
			op, err = finishManagedDeployment(ctx, tx, op, "cancelled", "cancel_requested", "", false)
			if err != nil {
				return err
			}
			return auditOrg(ctx, tx, org, actor, "managed_deployment.cancel", op.ID)
		}
		current, err := lockOrgApp(ctx, tx, org, app)
		if err != nil {
			return err
		}
		if current.AppID != op.AppID || current.State != "active" {
			return ErrOrgConflict
		}
		if err := authorizeOrgDeployment(ctx, tx, actor, org, app, nil); err != nil {
			return err
		}
		child, err := managedChild(ctx, tx, org, op)
		if err != nil {
			return err
		}
		if child.State == "promoted" {
			op, err = succeedManagedDeployment(ctx, tx, op)
			return err
		}
		if child.State == "staged" && current.DesiredRevision == child.RevisionID {
			if err := cancelStagedOrgDeploymentTx(ctx, tx, actor, org, app, &child); err != nil {
				return err
			}
		}
		op, err = finishManagedDeployment(ctx, tx, op, "cancelled", "cancel_requested", "", false)
		if err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "managed_deployment.cancel", op.ID)
	})
	if err == nil && op.Committed {
		err = ErrManagedDeployCommitted
	}
	return op.OrgManagedDeployment, err
}

func managedDeployActor(ctx context.Context, tx pgx.Tx, org string, op managedDeployment) (orgActor, error) {
	actor := orgActor{kind: op.actorKind, id: op.actorID}
	var err error
	if actor.kind == "human" {
		err = tx.QueryRow(ctx, "SELECT role FROM app_org_members WHERE org_id=$1 AND subject=$2", org, actor.id).Scan(&actor.role)
	} else {
		err = tx.QueryRow(ctx, `
SELECT scopes,COALESCE(app,'') FROM app_org_service_keys
WHERE key_id=$1 AND org_id=$2 AND expires_at>clock_timestamp() AND revoked_at IS NULL`, actor.id, org).Scan(&actor.scopes, &actor.app)
	}
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && !actor.allowed(OrgWriteDeploy)) {
		return actor, ErrForbidden
	}
	if err == nil {
		_, err = actor.scopedApp(op.App)
	}
	return actor, err
}

// ReconcileManagedDeployments makes bounded database-only advances. The organization
// row lock serializes each advance with submit, cancel, membership and legacy rollout.
// There is no work outside the transaction to lease and recover in this slice.
func (s *Store) ReconcileManagedDeployments(ctx context.Context) error {
	rows, err := s.pool.Query(ctx, `
SELECT org_id,app,operation_id FROM app_managed_deployments
WHERE state='running' AND next_check_at<=clock_timestamp()
ORDER BY next_check_at,operation_id LIMIT 32`)
	if err != nil {
		return err
	}
	type target struct{ Org, App, ID string }
	due, err := pgx.CollectRows(rows, pgx.RowToStructByPos[target])
	if err != nil {
		return err
	}
	var failures error
	for _, op := range due {
		if err := s.advanceManagedDeployment(ctx, op.Org, op.App, op.ID); err != nil {
			failures = errors.Join(failures, fmt.Errorf("%s: %w", op.ID, err))
		}
	}
	return failures
}

func (s *Store) advanceManagedDeployment(ctx context.Context, org, app, id string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var archived bool
	err = tx.QueryRow(ctx, `
SELECT archive_requested_at IS NOT NULL FROM app_organizations WHERE org_id=$1 FOR UPDATE SKIP LOCKED`, org).Scan(&archived)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	op, err := readManagedDeployment(ctx, tx, org, app, id)
	if err != nil || op.State != "running" || !op.due {
		return err
	}
	if op.RevisionID == "" {
		if err := reconcileBuildSource(ctx, tx, org, archived, op); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := reconcileManagedRelease(ctx, tx, org, app, archived, op); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func reconcileManagedRelease(ctx context.Context, tx pgx.Tx, org, app string, archived bool, op managedDeployment) error {
	current, err := lockOrgApp(ctx, tx, org, app)
	if err != nil && !errors.Is(err, ErrNotFound) {
		return err
	}
	child, err := managedChild(ctx, tx, org, op)
	if err != nil {
		return err
	}
	if child.State == "promoted" {
		_, err := succeedManagedDeployment(ctx, tx, op)
		return err
	}
	deleting, err := orgAppDeleteRequested(ctx, tx, org, app)
	if err != nil {
		return err
	}
	expectedActive := op.RevisionID
	if op.RolloutID != "" {
		expectedActive = op.baseline
	}
	var preparationFailure string
	if err := tx.QueryRow(ctx, `SELECT CASE WHEN (preparation_attempts>=3 OR deadline<=clock_timestamp()) AND COALESCE(preparation_lease_until,'-infinity')<=clock_timestamp()
 THEN COALESCE(NULLIF(preparation_reason,''),'preparation_interrupted') ELSE '' END FROM app_managed_deployments WHERE operation_id=$1`, op.ID).Scan(&preparationFailure); err != nil {
		return err
	}
	reason := ""
	switch {
	case archived || deleting || current.AppID != op.AppID || current.State != "active":
		reason = "target_changed"
	case child.State == "cancelled":
		reason = "rollout_cancelled"
	case child.State == "failed":
		reason = "startup_failed"
	case child.State == "superseded" || current.DesiredRevision != op.RevisionID || current.ActiveRevision != expectedActive:
		reason = "rollout_superseded"
	case preparationFailure != "":
		reason = preparationFailure
	case op.expired:
		reason = "readiness_deadline"
	}
	if reason != "" {
		return failManagedRelease(ctx, tx, org, app, op, current, child, reason)
	}
	actor, err := managedDeployActor(ctx, tx, org, op)
	if err == nil {
		err = authorizeOrgDeployment(ctx, tx, actor, org, app, nil)
	}
	if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
		return failManagedRelease(ctx, tx, org, app, op, current, child, "actor_scope_changed")
	}
	if err != nil {
		return err
	}
	if current.AdmissionMode == "open" {
		var ready bool
		if op.RolloutID == "" {
			ready, err = candidateReady(ctx, tx, org, app, op.RevisionID, true)
		} else {
			err = promoteOrgDeploymentTx(ctx, tx, actor, org, app, op.RolloutID, &child)
			ready = err == nil
			if errors.Is(err, ErrRevisionSecretsUnavailable) {
				return failManagedRelease(ctx, tx, org, app, op, current, child, "secret_version_unavailable")
			}
		}
		if err != nil && !errors.Is(err, ErrCandidateUnready) {
			return err
		}
		if ready {
			_, err = succeedManagedDeployment(ctx, tx, op)
			return err
		}
	}
	_, err = tx.Exec(ctx, "UPDATE app_managed_deployments SET next_check_at=clock_timestamp()+interval '1 second' WHERE operation_id=$1", op.ID)
	return err
}

func failManagedRelease(ctx context.Context, tx pgx.Tx, org, app string, op managedDeployment, current OrgApp, child OrgDeployment, reason string) error {
	if child.State == "staged" && current.AppID == op.AppID && current.DesiredRevision == child.RevisionID {
		actor := orgActor{kind: "system", id: "managed-deployment"}
		if err := cancelStagedOrgDeploymentTx(ctx, tx, actor, org, app, &child); err != nil {
			return err
		}
	}
	_, err := finishManagedDeployment(ctx, tx, op, "failed", reason, "", op.Committed)
	return err
}
