package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// ErrRegistryPushRateLimited refuses a push credential past the per-app rate (ADR-118).
var ErrRegistryPushRateLimited = errors.New("too many registry credential requests for this app; try again in a minute")

const (
	registryPushAuditAction = "registry.push_credential"
	registryPushPerMinute   = 10
)

// AuthorizeRegistryPush gates a platform-registry push credential for one organization app: it
// needs deploy:write, is audited, and is limited per app per minute. The app need not exist
// yet, because the first deploy pushes before the app is created.
func (s *Store) AuthorizeRegistryPush(ctx context.Context, token, org, app string) error {
	_, err := s.beginRegistryPush(ctx, token, org, app, false)
	return err
}

// RegistryAccess stores no credential. The maximum is retained when issuance is ambiguous.
type RegistryAccess struct {
	ID        string
	ExpiresAt time.Time
}

func (s *Store) BeginRegistryPush(ctx context.Context, token, org, app string) (RegistryAccess, error) {
	return s.beginRegistryPush(ctx, token, org, app, true)
}

func (s *Store) beginRegistryPush(ctx context.Context, token, org, app string, reserve bool) (RegistryAccess, error) {
	if !appspec.ValidName(app) {
		return RegistryAccess{}, ErrInvalid
	}
	var access RegistryAccess
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		if _, err := actor.scopedApp(app); err != nil {
			return err
		}
		if err := refuseReservedBuildTarget(ctx, tx, app); err != nil {
			return err
		}
		var cleanupPending bool
		if err := tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM app_org_revision_state WHERE org_id=$1 AND app=$2
              AND delete_requested_at IS NOT NULL AND repository_deleted_at IS NULL)`,
			org, app).Scan(&cleanupPending); err != nil {
			return err
		}
		if cleanupPending {
			return ErrOrgConflict
		}
		var recent int
		if err := tx.QueryRow(ctx, `
SELECT count(*)::int FROM app_org_audit
WHERE org_id=$1 AND action=$2 AND target=$3 AND created_at > now() - interval '1 minute'`,
			org, registryPushAuditAction, app).Scan(&recent); err != nil {
			return err
		}
		if recent >= registryPushPerMinute {
			return ErrRegistryPushRateLimited
		}
		var foreign bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_registry WHERE app=$1 AND tenant_id<>$2)", app, org).Scan(&foreign); err != nil {
			return err
		}
		if foreign {
			return ErrNotFound
		}
		if reserve {
			var installed bool
			if err := tx.QueryRow(ctx, "SELECT to_regclass('app_registry_access') IS NOT NULL").Scan(&installed); err != nil {
				return err
			}
			if installed {
				issued, err := reserveRegistryAccess(ctx, tx, org, app)
				if err != nil {
					return err
				}
				access = issued
			}
		}
		return auditOrg(ctx, tx, org, actor, registryPushAuditAction, app)
	})
	return access, err
}

func (s *Store) RecordRegistryPushExpiry(ctx context.Context, org, app, id string, expiry time.Time) error {
	if id == "" {
		return nil // partial schemas without the build-source feature
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SELECT org_id FROM app_organizations WHERE org_id=$1 FOR UPDATE", org); err != nil {
		return err
	}
	if _, err := lockBuildTarget(ctx, tx, app); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, "UPDATE app_registry_access SET expires_at=$4 WHERE access_id=$1 AND org_id=$2 AND app=$3", id, org, app, expiry)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrNotFound
	}
	return tx.Commit(ctx)
}

func registryAccessPending(ctx context.Context, tx pgx.Tx, app string) (bool, error) {
	var installed bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('app_registry_access') IS NOT NULL").Scan(&installed); err != nil || !installed {
		return false, err
	}
	var pending bool
	err := tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_registry_access WHERE app=$1 AND expires_at>clock_timestamp())", app).Scan(&pending)
	return pending, err
}

func reserveRegistryAccess(ctx context.Context, tx pgx.Tx, org, app string) (RegistryAccess, error) {
	access := RegistryAccess{ID: newOrgID("rga_")}
	err := tx.QueryRow(ctx, `
INSERT INTO app_registry_access(access_id,org_id,app,expires_at)
VALUES($1,$2,$3,clock_timestamp()+interval '24 hours') RETURNING expires_at`, access.ID, org, app).Scan(&access.ExpiresAt)
	return access, err
}
