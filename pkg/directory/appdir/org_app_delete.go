package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// OrgAppDeletion reports an organization app's delete (Plan 26 J3c). A request first drains:
// admission is suspended at once, live sessions finish, and workers stop. The app is marked
// deleted only after no session, replica or allocation of it remains, so "deleted" means
// confirmed retirement, not a request.
type OrgAppDeletion struct {
	App                string     `json:"app"`
	Phase              string     `json:"phase"` // active, draining, cleanup_pending, deleting, deleted
	RequestedAt        *time.Time `json:"requested_at,omitempty"`
	DeletedAt          *time.Time `json:"deleted_at,omitempty"`
	OpenSessions       int        `json:"open_sessions"`
	UnreleasedReplicas int        `json:"unreleased_replicas"`
	OpenAllocations    int        `json:"open_allocations"`
}

// OrgAppRef names one organization app.
type OrgAppRef struct {
	Org   string `json:"org"`
	App   string `json:"app"`
	AppID string `json:"app_id,omitempty"`
}

const orgAppDeleteResources = `
CROSS JOIN LATERAL (
  SELECT (SELECT count(*) FROM app_sessions s WHERE s.tenant_id=st.org_id AND s.app=st.app AND s.state<>'ended') AS sessions,
         (SELECT count(*) FROM app_replicas r WHERE r.app=st.app AND ` + replicaNeedsCleanup + `) AS replicas,
         (SELECT count(*) FROM app_allocations a WHERE a.app=st.app AND a.state IN ('intent','unknown','running','terminating')) AS allocations
) resources`

func readOrgAppDeletion(ctx context.Context, tx pgx.Tx, org, app string) (OrgAppDeletion, error) {
	status := OrgAppDeletion{App: app}
	err := tx.QueryRow(ctx, `
SELECT st.delete_requested_at,st.deleted_at,resources.sessions,resources.replicas,resources.allocations
FROM app_org_revision_state st `+orgAppDeleteResources+` WHERE st.org_id=$1 AND st.app=$2`, org, app).
		Scan(&status.RequestedAt, &status.DeletedAt, &status.OpenSessions, &status.UnreleasedReplicas, &status.OpenAllocations)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgAppDeletion{}, ErrNotFound
	}
	if err != nil {
		return OrgAppDeletion{}, err
	}
	switch {
	case status.DeletedAt != nil:
		status.Phase = "deleted"
	case status.RequestedAt == nil:
		status.Phase = "active"
	case status.OpenSessions > 0:
		status.Phase = "draining"
	case status.UnreleasedReplicas > 0 || status.OpenAllocations > 0:
		status.Phase = "cleanup_pending"
	default:
		status.Phase = "deleting"
	}
	return status, nil
}

// orgAppDeleteRequested reports whether a delete has started, for the actions it blocks.
func orgAppDeleteRequested(ctx context.Context, tx pgx.Tx, org, app string) (bool, error) {
	var requested bool
	err := tx.QueryRow(ctx, `SELECT delete_requested_at IS NOT NULL FROM app_org_revision_state WHERE org_id=$1 AND app=$2`, org, app).Scan(&requested)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return requested, err
}

// DeleteOrgApp starts or continues an app's delete. It needs organization management rights
// (owners and admins). Repeating the request is safe: it neither restarts the drain nor writes a
// second audit event, and it finishes the delete once nothing of the app remains.
func (s *Store) DeleteOrgApp(ctx context.Context, token, org, app string) (OrgAppDeletion, error) {
	var result OrgAppDeletion
	err := s.orgTx(ctx, token, org, orgManage, true, func(tx pgx.Tx, actor orgActor) error {
		var state string
		if err := tx.QueryRow(ctx, "SELECT state FROM app_registry WHERE tenant_id=$1 AND app=$2 FOR UPDATE", org, app).Scan(&state); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		tag, err := tx.Exec(ctx, `
UPDATE app_org_revision_state
SET delete_requested_at=clock_timestamp(),admission_mode='suspended',desired_revision_id=active_revision_id
WHERE org_id=$1 AND app=$2 AND delete_requested_at IS NULL AND deleted_at IS NULL`, org, app)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 1 {
			if _, err := tx.Exec(ctx, `
UPDATE app_org_deployment_operations SET state='cancelled',updated_at=now() WHERE org_id=$1 AND app=$2 AND state='staged'`, org, app); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM app_waiters WHERE app=$1`, app); err != nil {
				return err
			}
			if err := auditOrg(ctx, tx, org, actor, "app.delete_requested", app); err != nil {
				return err
			}
		}
		result, err = readOrgAppDeletion(ctx, tx, org, app)
		if err != nil || result.Phase != "deleting" {
			return err
		}
		if err := finalizeOrgAppDelete(ctx, tx, org, app); err != nil {
			return err
		}
		result, err = readOrgAppDeletion(ctx, tx, org, app)
		return err
	})
	return result, err
}

// OrgAppDeletionStatus reads an app's delete phase with ordinary app read rights.
func (s *Store) OrgAppDeletionStatus(ctx context.Context, token, org, app string) (OrgAppDeletion, error) {
	var result OrgAppDeletion
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, _ orgActor) error {
		var err error
		result, err = readOrgAppDeletion(ctx, tx, org, app)
		return err
	})
	return result, err
}

func finalizeOrgAppDelete(ctx context.Context, tx pgx.Tx, org, app string) error {
	if _, err := tx.Exec(ctx, `UPDATE app_registry SET state='deleted',updated_at=now() WHERE tenant_id=$1 AND app=$2 AND state='active'`, org, app); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_org_revision_state SET deleted_at=clock_timestamp() WHERE org_id=$1 AND app=$2 AND deleted_at IS NULL`, org, app); err != nil {
		return err
	}
	if err := retireOrgApp(ctx, tx, org, app); err != nil {
		return err
	}
	return auditOrg(ctx, tx, org, orgActor{kind: "system", id: "app-delete"}, "app.deleted", app)
}

// ReconcileOrgAppDeletions finishes drained deletes even after the requesting client has gone,
// and returns the apps it finished.
func (s *Store) ReconcileOrgAppDeletions(ctx context.Context) ([]OrgAppRef, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	rows, err := tx.Query(ctx, `
WITH locked_orgs AS MATERIALIZED (
  SELECT o.org_id FROM app_organizations o
  WHERE EXISTS (SELECT 1 FROM app_org_revision_state st WHERE st.org_id=o.org_id
    AND st.delete_requested_at IS NOT NULL AND st.deleted_at IS NULL)
  ORDER BY o.org_id LIMIT 32 FOR SHARE OF o SKIP LOCKED
)
SELECT st.org_id,st.app FROM app_org_revision_state st
JOIN locked_orgs o ON o.org_id=st.org_id
JOIN app_registry g ON g.tenant_id=st.org_id AND g.app=st.app `+orgAppDeleteResources+`
WHERE st.delete_requested_at IS NOT NULL AND st.deleted_at IS NULL
  AND resources.sessions=0 AND resources.replicas=0 AND resources.allocations=0
ORDER BY st.delete_requested_at,st.org_id,st.app LIMIT 32 FOR UPDATE OF g SKIP LOCKED`)
	if err != nil {
		return nil, err
	}
	done, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgAppRef, error) {
		var ref OrgAppRef
		return ref, row.Scan(&ref.Org, &ref.App)
	})
	if err != nil {
		return nil, err
	}
	for _, ref := range done {
		if err := finalizeOrgAppDelete(ctx, tx, ref.Org, ref.App); err != nil {
			return nil, err
		}
	}
	return done, tx.Commit(ctx)
}

// PendingRepositoryDeletions lists deleted apps whose platform repository is not yet removed.
func (s *Store) PendingRepositoryDeletions(ctx context.Context, limit int) ([]OrgAppRef, error) {
	rows, err := s.pool.Query(ctx, `
SELECT st.org_id,st.app,COALESCE(r.app_id,'') FROM app_org_revision_state st
JOIN app_registry r ON r.tenant_id=st.org_id AND r.app=st.app
WHERE st.deleted_at IS NOT NULL AND st.repository_deleted_at IS NULL ORDER BY st.deleted_at LIMIT $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgAppRef, error) {
		var ref OrgAppRef
		return ref, row.Scan(&ref.Org, &ref.App, &ref.AppID)
	})
}

// RemoveRetiredRepository runs cleanup for the listed incarnation at most once concurrently.
// The row stays locked through the provider call so a second sweeper cannot remove a repository
// after the first sweeper marks it gone and the name becomes reusable.
func (s *Store) RemoveRetiredRepository(ctx context.Context, ref OrgAppRef, remove func(context.Context, string, string) error) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Skip before taking the build-target lock: waiting here would bypass the
	// nonblocking cleanup guard below and retry removal if the active call fails.
	var org string
	err = tx.QueryRow(ctx, "SELECT org_id FROM app_organizations WHERE org_id=$1 FOR UPDATE SKIP LOCKED", ref.Org).Scan(&org)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := lockBuildTarget(ctx, tx, ref.App); err != nil {
		return err
	}
	if pending, err := registryAccessPending(ctx, tx, ref.App); err != nil || pending {
		return err
	}
	var pending bool
	err = tx.QueryRow(ctx, `
SELECT true FROM app_org_revision_state st
JOIN app_registry r ON r.tenant_id=st.org_id AND r.app=st.app
WHERE st.org_id=$1 AND st.app=$2 AND COALESCE(r.app_id,'')=$3
  AND st.deleted_at IS NOT NULL AND st.repository_deleted_at IS NULL
FOR UPDATE OF st SKIP LOCKED`, ref.Org, ref.App, ref.AppID).Scan(&pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if remove != nil {
		if err := remove(ctx, ref.Org, ref.App); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_org_revision_state SET repository_deleted_at=clock_timestamp()
WHERE org_id=$1 AND app=$2`, ref.Org, ref.App); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
