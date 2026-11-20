package appdir

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// checkQueueLimit runs under the organization share lock so the policy cannot change.
// Queue writers serialize across apps and gateways only when at least one cap applies.
func checkQueueLimit(ctx context.Context, tx pgx.Tx, org, app, grantHash string) error {
	var orgLimit, appLimit int
	if err := tx.QueryRow(ctx, `
SELECT COALESCE(max(max_queued) FILTER (WHERE app=''),0),
       COALESCE(max(max_queued) FILTER (WHERE app=$2),0)
FROM app_org_session_limits WHERE org_id=$1 AND app IN ('',$2)`, org, app).Scan(&orgLimit, &appLimit); err != nil {
		return err
	}
	if orgLimit == 0 && appLimit == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "org-queue/"+org); err != nil {
		return err
	}
	var orgQueued, appQueued int
	var alreadyQueued bool
	if err := tx.QueryRow(ctx, `
SELECT count(*),count(*) FILTER (WHERE w.app=$2),COALESCE(bool_or(w.grant_hash=$3),false)
FROM app_waiters w JOIN app_registry r ON r.app=w.app
WHERE r.tenant_id=$1 AND ($4 OR w.app=$2) AND w.expires_at>statement_timestamp()`,
		org, app, grantHash, orgLimit > 0).Scan(&orgQueued, &appQueued, &alreadyQueued); err != nil {
		return err
	}
	if !alreadyQueued && ((orgLimit > 0 && orgQueued >= orgLimit) || (appLimit > 0 && appQueued >= appLimit)) {
		return appcontrol.ErrQueueFull
	}
	return nil
}
