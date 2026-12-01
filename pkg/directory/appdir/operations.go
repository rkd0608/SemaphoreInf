package appdir

import (
	"context"
	"errors"
	"net/url"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/diagnostics"
)

const orgAppStatusColumns = `g.app,g.version,g.spec_sha256,g.state,s.active_revision_id,s.desired_revision_id,
       s.admission_mode,
       CASE WHEN g.state='deleted' THEN 'deleted'
            WHEN s.admission_mode='suspended' AND counts.held>0 THEN 'draining'
            WHEN s.admission_mode='suspended' AND counts.unreleased>0 THEN 'cleanup_pending'
            WHEN s.admission_mode='suspended' THEN 'suspended'
            WHEN s.admission_mode='paused' THEN 'paused'
            WHEN counts.ready=0 THEN 'warming'
            ELSE 'serving' END,
       counts.held,counts.ready,counts.starting,
       CASE WHEN g.state='active' AND s.admission_mode='open' THEN counts.free_slots ELSE 0 END,
       COALESCE(g.app_id,'')`

const replicaIngressReady = "(r.ingress_identity IS NULL OR r.gateway_path_generation=r.generation)"

// Keep lost replicas pending until their own allocation has confirmed outer
// termination. Keep the lost row for session history and inner cleanup reporting.
const replicaNeedsCleanup = `(r.held<>0 OR (r.state<>'removed' AND NOT (
  r.state='lost' AND r.org_revision_id IS NOT NULL AND EXISTS (
    SELECT 1 FROM app_allocations a WHERE a.allocation_id=r.agent_id AND a.app=r.app
      AND a.spec_sha256=r.spec_sha256 AND NOT a.orphan AND a.state='terminated'
  )
)))`

const orgAppStatusFrom = `
FROM app_registry g
JOIN app_org_revision_state s ON s.org_id=g.tenant_id AND s.app=g.app
JOIN app_org_revisions v ON v.org_id=s.org_id AND v.app=s.app AND v.revision_id=s.active_revision_id
CROSS JOIN LATERAL (
  SELECT COALESCE(sum(r.held),0)::int AS held,count(*)::int AS unreleased,
         count(*) FILTER (WHERE eligible AND r.state='ready' AND ` + replicaIngressReady + `)::int AS ready,
         count(*) FILTER (WHERE eligible AND r.state IN ('starting','recycling'))::int AS starting,
         COALESCE(sum(r.capacity-r.held) FILTER (WHERE eligible AND r.state='ready' AND ` + replicaIngressReady + `),0)::int AS free_slots
  FROM app_replicas r LEFT JOIN app_members m ON m.member_id=r.agent_id AND m.epoch=r.agent_epoch
  CROSS JOIN LATERAL (SELECT r.org_revision_id=s.active_revision_id AND r.spec_sha256=g.spec_sha256
                         AND m.expires_at>statement_timestamp() AS eligible) active_replica
  WHERE r.app=s.app AND r.org_revision_id IS NOT NULL AND ` + replicaNeedsCleanup + `
) counts`

func (a *OrgAppStatus) scanFields() []any {
	return []any{
		&a.App, &a.Version, &a.SpecSHA256, &a.State, &a.ActiveRevision, &a.DesiredRevision, &a.AdmissionMode,
		&a.TrafficPhase, &a.OpenSessions, &a.ReadyReplicas, &a.StartingReplicas, &a.AvailableSlots, &a.AppID,
	}
}

func (a *OrgAppStatus) setSessionPath() {
	a.SessionPath = "/v1/apps/" + url.PathEscape(a.App) + "/sessions"
}

func readOrgApp(ctx context.Context, tx pgx.Tx, org, app string) (OrgApp, error) {
	var row OrgApp
	err := tx.QueryRow(ctx, "SELECT "+orgAppStatusColumns+",v.secret_versions,v.resolved_image "+orgAppStatusFrom+`
WHERE g.tenant_id=$1 AND g.app=$2`, org, app).Scan(append(row.scanFields(), &row.SecretVersions, &row.ResolvedImage)...)
	if errors.Is(err, pgx.ErrNoRows) {
		return OrgApp{}, ErrNotFound
	}
	if err == nil {
		row.setSessionPath()
	}
	return row, err
}

const orgOperationsPageSize = 100

type OrgAppPage struct {
	Apps      []OrgAppStatus `json:"apps"`
	NextAfter string         `json:"next_after,omitempty"`
}

func (s *Store) OrgApps(ctx context.Context, token, org, after string) (OrgAppPage, error) {
	var page OrgAppPage
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, _ orgActor) error {
		rows, err := tx.Query(ctx, "SELECT "+orgAppStatusColumns+orgAppStatusFrom+`
WHERE g.tenant_id=$1 AND g.app>$2 ORDER BY g.app LIMIT $3`, org, after, orgOperationsPageSize+1)
		if err != nil {
			return err
		}
		page.Apps, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (OrgAppStatus, error) {
			var app OrgAppStatus
			err := row.Scan(app.scanFields()...)
			app.setSessionPath()
			return app, err
		})
		if len(page.Apps) > orgOperationsPageSize {
			page.Apps = page.Apps[:orgOperationsPageSize]
			page.NextAfter = page.Apps[len(page.Apps)-1].App
		}
		return err
	})
	return page, err
}

func (s *Store) OrgAppLogs(ctx context.Context, token, org, app string) ([]ReplicaLog, error) {
	var logs []ReplicaLog
	err := s.orgTx(ctx, token, org, OrgReadLogs, false, func(tx pgx.Tx, actor orgActor) error {
		app, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		if err := requireOrgApp(ctx, tx, org, app); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT r.replica_id,r.state,l.tail,l.updated_at
FROM app_replica_logs l JOIN app_replicas r USING (replica_id)
JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
JOIN app_org_app_output o ON o.org_id=v.org_id AND o.app=v.app
WHERE v.org_id=$1 AND r.app=$2 AND v.created_at>=`+incarnationStart("$1", "$2")+`
  AND l.updated_at >= now() - make_interval(hours => o.retention_hours)
ORDER BY l.updated_at DESC,r.replica_id LIMIT 20`, org, app)
		if err != nil {
			return err
		}
		logs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[ReplicaLog])
		for i := range logs {
			logs[i].Tail = diagnostics.Redact(logs[i].Tail) // output stored before redaction existed
		}
		return err
	})
	return logs, err
}

func requireOrgApp(ctx context.Context, tx pgx.Tx, org, app string) error {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_org_revision_state WHERE org_id=$1 AND app=$2)`, org, app).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

type OrgUsagePage struct {
	Apps      []UsageTotal `json:"apps"`
	NextAfter string       `json:"next_after,omitempty"`
}

// OrgUsage returns lifetime totals from settled usage rows for each app, including zero-usage apps.
func (s *Store) OrgUsage(ctx context.Context, token, org, app, after string) (OrgUsagePage, error) {
	var page OrgUsagePage
	err := s.orgTx(ctx, token, org, OrgReadUsage, false, func(tx pgx.Tx, actor orgActor) error {
		app, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
SELECT a.app,count(u.session_id)::int,COALESCE(sum(u.session_minutes),0)
FROM (
  SELECT app FROM app_org_revision_state WHERE org_id=$1 AND app>$2 AND ($3='' OR app=$3)
  ORDER BY app LIMIT $4
) a LEFT JOIN app_usage u ON u.tenant_id=$1 AND u.app=a.app AND u.started_at>=`+incarnationStart("$1", "a.app")+`
GROUP BY a.app ORDER BY a.app`, org, after, app, orgOperationsPageSize+1)
		if err != nil {
			return err
		}
		page.Apps, err = pgx.CollectRows(rows, pgx.RowToStructByPos[UsageTotal])
		if err == nil && app != "" && len(page.Apps) == 0 {
			return ErrNotFound
		}
		if len(page.Apps) > orgOperationsPageSize {
			page.Apps = page.Apps[:orgOperationsPageSize]
			page.NextAfter = page.Apps[len(page.Apps)-1].App
		}
		return err
	})
	return page, err
}
