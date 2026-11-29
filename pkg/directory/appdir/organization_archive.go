package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

var ErrOrgArchiving = errors.New("appdir: organization archive has started")

type OrgArchive struct {
	OrgID              string     `json:"org_id"`
	Phase              string     `json:"phase"`
	RequestedAt        *time.Time `json:"requested_at,omitempty"`
	ArchivedAt         *time.Time `json:"archived_at,omitempty"`
	OpenSessions       int        `json:"open_sessions"`
	UnreleasedReplicas int        `json:"unreleased_replicas"`
	OpenAllocations    int        `json:"open_allocations"`
}

const orgArchiveResources = `
CROSS JOIN LATERAL (
  SELECT (SELECT count(*) FROM app_sessions s WHERE s.tenant_id=o.org_id AND s.state<>'ended') AS sessions,
         (SELECT count(*) FROM app_replicas r JOIN app_registry g USING (app)
          WHERE g.tenant_id=o.org_id AND (r.state<>'removed' OR r.held<>0)) AS replicas,
         (SELECT count(*) FROM app_allocations a JOIN app_registry g USING (app)
          WHERE g.tenant_id=o.org_id AND a.state IN ('intent','unknown','running','terminating')) AS allocations
) resources`

func readOrgArchive(ctx context.Context, tx pgx.Tx, org string) (OrgArchive, error) {
	status := OrgArchive{OrgID: org}
	err := tx.QueryRow(ctx, `
SELECT o.archive_requested_at,o.archived_at,resources.sessions,resources.replicas,resources.allocations
FROM app_organizations o `+orgArchiveResources+` WHERE o.org_id=$1`, org).Scan(&status.RequestedAt, &status.ArchivedAt,
		&status.OpenSessions, &status.UnreleasedReplicas, &status.OpenAllocations)
	if err != nil {
		return OrgArchive{}, err
	}
	switch {
	case status.ArchivedAt != nil:
		status.Phase = "archived"
	case status.RequestedAt == nil:
		status.Phase = "active"
	case status.OpenSessions > 0:
		status.Phase = "draining"
	case status.UnreleasedReplicas > 0 || status.OpenAllocations > 0:
		status.Phase = "cleanup_pending"
	default:
		status.Phase = "archiving"
	}
	return status, nil
}

func (s *Store) OrgArchiveStatus(ctx context.Context, token, org string) (OrgArchive, error) {
	var result OrgArchive
	err := s.orgTx(ctx, token, org, orgArchive, false, func(tx pgx.Tx, _ orgActor) error {
		var err error
		result, err = readOrgArchive(ctx, tx, org)
		return err
	})
	return result, err
}

// ArchiveOrganization starts suspension under the same registry locks used by local
// placement and admission. The request can be retried without starting a second drain.
func (s *Store) ArchiveOrganization(ctx context.Context, token, org string) (OrgArchive, error) {
	var result OrgArchive
	err := s.orgTx(ctx, token, org, orgArchive, true, func(tx pgx.Tx, actor orgActor) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_organizations SET archive_requested_at=clock_timestamp()
WHERE org_id=$1 AND archive_requested_at IS NULL`, org)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if err := startOrgDrain(ctx, tx, org); err != nil {
				return err
			}
			if err := auditOrg(ctx, tx, org, actor, "organization.archive_requested", org); err != nil {
				return err
			}
		}
		result, err = readOrgArchive(ctx, tx, org)
		if err != nil || result.Phase != "archiving" {
			return err
		}
		if err := finalizeOrgArchive(ctx, tx, org); err != nil {
			return err
		}
		result, err = readOrgArchive(ctx, tx, org)
		return err
	})
	return result, err
}

func startOrgDrain(ctx context.Context, tx pgx.Tx, org string) error {
	if _, err := tx.Exec(ctx, `SELECT app FROM app_registry WHERE tenant_id=$1 ORDER BY app FOR UPDATE`, org); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_revision_state SET admission_mode='suspended',desired_revision_id=active_revision_id WHERE org_id=$1`, org); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_deployment_operations SET state='cancelled',updated_at=now() WHERE org_id=$1 AND state='staged'`, org); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM app_waiters w USING app_registry g WHERE w.app=g.app AND g.tenant_id=$1`, org)
	return err
}

func finalizeOrgArchive(ctx context.Context, tx pgx.Tx, org string) error {
	if _, err := tx.Exec(ctx, `UPDATE app_registry SET state='deleted',updated_at=now() WHERE tenant_id=$1 AND state='active'`, org); err != nil {
		return err
	}
	// The archive retires every app the way an app delete does (Plan 26 J3c), so the repository
	// sweeper removes their platform-registry repositories too.
	if _, err := tx.Exec(ctx, `
UPDATE app_org_revision_state
SET delete_requested_at=COALESCE(delete_requested_at,clock_timestamp()),deleted_at=clock_timestamp()
WHERE org_id=$1 AND deleted_at IS NULL`, org); err != nil {
		return err
	}
	apps, err := tx.Query(ctx, `SELECT app FROM app_registry WHERE tenant_id=$1`, org)
	if err != nil {
		return err
	}
	names, err := pgx.CollectRows(apps, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, app := range names {
		if err := retireOrgApp(ctx, tx, org, app); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE app_organizations SET archived_at=clock_timestamp() WHERE org_id=$1`, org); err != nil {
		return err
	}
	return auditOrg(ctx, tx, org, orgActor{kind: "system", id: "organization-archive"}, "organization.archived", org)
}

// ReconcileOrgArchives completes drained archives even when the initiating client has gone.
func (s *Store) ReconcileOrgArchives(ctx context.Context) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
SELECT o.org_id FROM app_organizations o `+orgArchiveResources+`
WHERE o.archive_requested_at IS NOT NULL AND o.archived_at IS NULL
  AND resources.sessions=0 AND resources.replicas=0 AND resources.allocations=0
ORDER BY o.archive_requested_at,o.org_id LIMIT 32 FOR UPDATE OF o SKIP LOCKED`)
	if err != nil {
		return err
	}
	orgs, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	for _, org := range orgs {
		if err := finalizeOrgArchive(ctx, tx, org); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
