package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/buildsource"
)

type BuildSourceRequest struct {
	Source            buildsource.Manifest `json:"source"`
	Spec              json.RawMessage      `json:"spec"`
	SecretVersions    []string             `json:"secret_versions,omitempty"`
	ArtifactID        string               `json:"artifact_id,omitempty"`
	BuildConfigSHA256 string               `json:"build_config_sha256,omitempty"`
}

var ErrBuildSourceQuota = errors.New("pending source registration limit reached")

// lockBuildTarget uses the same name lock for registration and every legacy create.
// Older partial test schemas have no source feature; production migrations install it.
func lockBuildTarget(ctx context.Context, tx pgx.Tx, app string) (bool, error) {
	var installed bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_targets') IS NOT NULL").Scan(&installed); err != nil || !installed {
		return false, err
	}
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('build-target:' || $1,0))", app)
	return true, err
}

func refuseReservedBuildTarget(ctx context.Context, tx pgx.Tx, app string) error {
	installed, err := lockBuildTarget(ctx, tx, app)
	if err != nil || !installed {
		return err
	}
	var reserved bool
	if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_build_targets WHERE app=$1)", app).Scan(&reserved); err != nil {
		return err
	}
	if reserved {
		return ErrOrgConflict
	}
	return refuseAbandonedPublicationAccess(ctx, tx, app)
}

// A pre-revision publication can leave registry access after the operation
// releases its target. Hold unused names through expiry of that access.
func refuseAbandonedPublicationAccess(ctx context.Context, tx pgx.Tx, app string) error {
	var installed bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('app_build_publications') IS NOT NULL").Scan(&installed); err != nil || !installed {
		return err
	}
	var pending bool
	err := tx.QueryRow(ctx, `
SELECT EXISTS(
 SELECT 1 FROM app_registry_access a JOIN app_build_publications p ON p.job_id=a.build_job_id
 JOIN app_managed_deployments o USING(operation_id)
 WHERE a.app=$1 AND a.expires_at>clock_timestamp() AND o.state<>'running' AND o.revision_id=''
 AND NOT EXISTS(SELECT 1 FROM app_registry g WHERE g.app=a.app AND g.tenant_id=a.org_id AND g.state='active')
)`, app).Scan(&pending)
	if err == nil && pending {
		return ErrOrgConflict
	}
	return err
}

// RegisterBuildSource stores source/build intent and a name reservation atomically.
// It grants no storage or worker authority. A source receipt will be verified by the
// upload stage before any executor may start.
func (s *Store) RegisterBuildSource(ctx context.Context, token, org, app, key string, request BuildSourceRequest) (OrgManagedDeployment, error) {
	return s.registerBuildSource(ctx, token, org, app, key, request, false)
}

// RegisterHostedBuildSource admits existing hosted spec classes, including GPU
// serving and exact uploaded weights. The disposable builder itself remains CPU.
// The API verifies the completed bundle before calling this directory method.
func (s *Store) RegisterHostedBuildSource(ctx context.Context, token, org, app, key string, request BuildSourceRequest) (OrgManagedDeployment, error) {
	return s.registerBuildSource(ctx, token, org, app, key, request, true)
}

func (s *Store) registerBuildSource(ctx context.Context, token, org, app, key string, request BuildSourceRequest, hosted bool) (OrgManagedDeployment, error) {
	sourceDigest, err := request.Source.Digest()
	if err != nil {
		return OrgManagedDeployment{}, fmt.Errorf("%w: %v", ErrInvalid, err)
	}
	parse := ParseLocalOrgSpec
	if hosted {
		parse = ParseOrgSpec
	}
	spec, err := parse(app, request.Spec)
	if err != nil || (!hosted && (spec.Protocol != "websocket" || spec.Artifacts != nil)) ||
		key == "" || len(key) > 80 || strings.TrimSpace(key) != key || strings.IndexFunc(key, unicode.IsControl) >= 0 ||
		len(request.SecretVersions) > 16 {
		return OrgManagedDeployment{}, fmt.Errorf("%w: source, operation key and supported deployment spec required", ErrInvalid)
	}
	if spec.Artifacts != nil {
		id, err := spec.Artifacts.Digest()
		if err != nil || id != request.ArtifactID {
			return OrgManagedDeployment{}, fmt.Errorf("%w: exact artifact ID required", ErrInvalid)
		}
	} else if request.ArtifactID != "" {
		return OrgManagedDeployment{}, ErrInvalid
	}
	request.SecretVersions = slices.Clone(request.SecretVersions)
	slices.Sort(request.SecretVersions)
	for i, id := range request.SecretVersions {
		if len(id) != 67 || !strings.HasPrefix(id, "sv_") || (i > 0 && request.SecretVersions[i-1] == id) {
			return OrgManagedDeployment{}, ErrInvalid
		}
	}
	specDigest, err := spec.Digest()
	if err != nil {
		return OrgManagedDeployment{}, err
	}
	mode := "source-v1"
	if hosted {
		mode = "source-hosted-v1"
	}
	if request.BuildConfigSHA256 != "" {
		if len(request.BuildConfigSHA256) != 71 || !strings.HasPrefix(request.BuildConfigSHA256, "sha256:") {
			return OrgManagedDeployment{}, ErrInvalid
		}
		mode += "\x00" + request.BuildConfigSHA256
	}
	requestHash := hashKey(strings.Join(append([]string{mode, app, sourceDigest, specDigest}, request.SecretVersions...), "\x00"))
	var op managedDeployment
	err = s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := actor.scopedApp(app); err != nil {
			return err
		}
		prior, err := scanManagedDeployment(tx.QueryRow(ctx, "SELECT "+managedDeployColumns+
			" FROM app_managed_deployments WHERE org_id=$1 AND idempotency_key=$2", org, key))
		if err == nil {
			if prior.App != app || prior.requestHash != requestHash {
				return ErrManagedDeployKeyConflict
			}
			if err := scopeManagedDeployment(ctx, tx, org, actor, prior); err != nil {
				return err
			}
			op = prior
			op.SourceSHA256 = sourceDigest
			return nil
		}
		if !errors.Is(err, ErrNotFound) {
			return err
		}
		if _, err := lockBuildTarget(ctx, tx, app); err != nil {
			return err
		}
		pendingAccess, err := registryAccessPending(ctx, tx, app)
		if err != nil {
			return err
		}
		var tenant, state, appID string
		err = tx.QueryRow(ctx, "SELECT tenant_id,state,COALESCE(app_id,'') FROM app_registry WHERE app=$1", app).Scan(&tenant, &state, &appID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if tenant != "" && tenant != org {
			return ErrNotFound
		}
		if pendingAccess && state != "active" {
			return ErrOrgConflict
		}
		if state != "" && state != "active" && state != "deleted" {
			return ErrOrgConflict
		}
		baseline := ""
		if state != "" {
			current, err := lockOrgApp(ctx, tx, org, app)
			if err != nil {
				return err
			}
			deleting, err := orgAppDeleteRequested(ctx, tx, org, app)
			if err != nil {
				return err
			}
			if state == "deleted" {
				var retired bool
				if err := tx.QueryRow(ctx, "SELECT deleted_at IS NOT NULL AND repository_deleted_at IS NOT NULL FROM app_org_revision_state WHERE org_id=$1 AND app=$2", org, app).Scan(&retired); err != nil {
					return err
				}
				if !retired {
					return ErrOrgConflict
				}
			} else if deleting || current.ActiveRevision != current.DesiredRevision {
				return ErrOrgConflict
			}
			baseline = current.ActiveRevision
		}
		var reserved bool
		err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_build_targets WHERE app=$1) OR
EXISTS(SELECT 1 FROM app_managed_deployments WHERE org_id=$2 AND app=$1 AND state='running')`, app, org).Scan(&reserved)
		if err != nil {
			return err
		}
		if reserved {
			return ErrOrgConflict
		}
		var pending int
		if err := tx.QueryRow(ctx, "SELECT count(*) FROM app_managed_deployments WHERE org_id=$1 AND state='running' AND revision_id=''", org).Scan(&pending); err != nil {
			return err
		}
		if pending >= 2 {
			return ErrBuildSourceQuota
		}
		if err := authorizeOrgDeployment(ctx, tx, actor, org, app, request.SecretVersions); err != nil {
			return err
		}
		if err := validateRevisionSecrets(ctx, tx, org, app, request.SecretVersions); err != nil {
			return err
		}
		op, err = scanManagedDeployment(tx.QueryRow(ctx, `
INSERT INTO app_managed_deployments
 (operation_id,org_id,app,app_id,idempotency_key,request_hash,actor_kind,actor_id,revision_id,
  baseline_revision_id,state,reason,committed,deadline)
VALUES ($1,$2,$3,$4,$5,$6,$7,$8,'',$9,'running','awaiting_source',false,clock_timestamp()+$10::interval)
RETURNING `+managedDeployColumns, newOrgID("mdp_"), org, app, appID, key, requestHash, actor.kind, actor.id, baseline, pgInterval(time.Hour)))
		if err != nil {
			return err
		}
		manifest, err := json.Marshal(request.Source)
		if err != nil {
			return err
		}
		if request.SecretVersions == nil {
			request.SecretVersions = []string{}
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_build_sources(operation_id,manifest,source_sha256,spec,secret_versions) VALUES($1,$2,$3,$4,$5)`,
			op.ID, manifest, sourceDigest, request.Spec, request.SecretVersions)
		if err != nil {
			return err
		}
		if hosted {
			if _, err := tx.Exec(ctx, "UPDATE app_build_sources SET hosted=true WHERE operation_id=$1", op.ID); err != nil {
				return err
			}
		}
		if request.BuildConfigSHA256 != "" {
			if _, err := tx.Exec(ctx, "UPDATE app_build_sources SET build_config_sha256=$2 WHERE operation_id=$1", op.ID, request.BuildConfigSHA256); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_build_targets(app,org_id,operation_id,expected_app_id,expected_state,baseline_revision_id)
VALUES($1,$2,$3,$4,$5,$6)`, app, org, op.ID, appID, state, baseline)
		if err != nil {
			return err
		}
		op.SourceSHA256 = sourceDigest
		return auditOrg(ctx, tx, org, actor, "managed_deployment.source_registered", op.ID)
	})
	return op.OrgManagedDeployment, err
}

func reconcileBuildSource(ctx context.Context, tx pgx.Tx, org string, archived bool, op managedDeployment) error {
	if _, err := lockBuildTarget(ctx, tx, op.App); err != nil {
		return err
	}
	matches, err := buildTargetMatches(ctx, tx, org, op.ID)
	if err != nil {
		return err
	}
	reason := ""
	switch {
	case archived || !matches:
		reason = "target_changed"
	case op.expired:
		reason = "source_deadline"
	default:
		_, err = managedDeployActor(ctx, tx, org, op)
		if errors.Is(err, ErrForbidden) || errors.Is(err, ErrNotFound) {
			reason = "actor_scope_changed"
		} else if err != nil {
			return err
		}
	}
	if reason != "" {
		_, err = finishManagedDeployment(ctx, tx, op, "failed", reason, "", false)
		return err
	}
	_, err = tx.Exec(ctx, "UPDATE app_managed_deployments SET next_check_at=clock_timestamp()+interval '1 second' WHERE operation_id=$1", op.ID)
	return err
}

func buildTargetMatches(ctx context.Context, tx pgx.Tx, org, operation string) (bool, error) {
	var matches bool
	err := tx.QueryRow(ctx, `
SELECT EXISTS(
 SELECT 1 FROM app_build_targets t LEFT JOIN app_registry g ON g.app=t.app
 LEFT JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=g.app
 WHERE t.operation_id=$1 AND t.org_id=$2
 AND COALESCE(g.tenant_id,$2)=$2 AND COALESCE(g.app_id,'')=t.expected_app_id
 AND COALESCE(g.state,'')=t.expected_state
 AND COALESCE(s.active_revision_id,'')=t.baseline_revision_id
 AND (t.expected_state='deleted' OR s.delete_requested_at IS NULL)
 AND (s.desired_revision_id IS NULL OR s.desired_revision_id=s.active_revision_id)
)`, operation, org).Scan(&matches)
	return matches, err
}
