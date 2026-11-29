package appdir

import (
	"context"
	"errors"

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
	if !appspec.ValidName(app) {
		return ErrInvalid
	}
	return s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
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
		return auditOrg(ctx, tx, org, actor, registryPushAuditAction, app)
	})
}
