package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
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
       COALESCE(g.app_id,''),g.spec`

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
		&a.activeSpec,
	}
}

// setSessionPath fills the fields derived from the scanned row: the session path and the
// summary of the serving spec.
func (a *OrgAppStatus) setSessionPath() {
	var spec struct {
		Protocol string `json:"protocol"`
		Path     string `json:"path"`
	}
	_ = json.Unmarshal(a.activeSpec, &spec)
	a.SessionPath = SessionRoute(a.App, spec.Protocol, spec.Path)
	a.Spec = summarizeSpec(a.activeSpec)
	a.activeSpec = nil
}

// SessionRoute is the gateway route clients open a session of app at, which depends on the
// app's protocol: a WebSocket upgrade, an HTTP request under the app's own path, or a WebRTC
// offer. An unknown or missing protocol gives the WebSocket route.
func SessionRoute(app, protocol, path string) string {
	base := "/v1/apps/" + url.PathEscape(app)
	switch protocol {
	case "http_stream":
		if !strings.HasPrefix(path, "/") {
			path = "/" + path
		}
		return base + "/stream" + path
	case "webrtc":
		return base + "/webrtc-sessions"
	default:
		return base + "/sessions"
	}
}

// summarizeSpec reads the serving settings people check on a status screen from the stored
// spec. A spec that does not decode yields no summary rather than zeros.
func summarizeSpec(raw []byte) *AppSpecSummary {
	if len(raw) == 0 {
		return nil
	}
	var spec appspec.Spec
	if json.Unmarshal(raw, &spec) != nil {
		return nil
	}
	return &AppSpecSummary{
		Protocol: spec.Protocol, Recycle: spec.Recycle, SessionsPerReplica: spec.SessionsPerReplica,
		MinWarm: spec.Scaling.MinWarm, MaxReplicas: spec.Scaling.MaxReplicas, GPU: spec.GPU,
		RealtimeAdapter: spec.Session.RealtimeAdapter,
	}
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
WITH tails AS (
	SELECT r.replica_id, r.state, l.tail, l.updated_at
	FROM app_replica_logs l JOIN app_replicas r USING (replica_id)
	JOIN app_org_revisions v ON v.revision_id=r.org_revision_id AND v.app=r.app
	WHERE v.org_id=$1 AND r.app=$2 AND v.created_at>=`+incarnationStart("$1", "$2")+`
	  AND l.updated_at >= now() - interval '30 days'
	ORDER BY l.updated_at DESC, r.replica_id LIMIT 20
), batches AS (
	SELECT b.replica_id, b.incarnation, b.lines, b.dropped, b.created_at
	FROM app_log_batches b JOIN app_org_revisions v ON v.revision_id=b.revision
	WHERE b.org_id=$1 AND b.app=$2 AND v.org_id=$1 AND v.app=$2
	  AND v.created_at>=`+incarnationStart("$1", "$2")+`
	  AND b.created_at >= now() - interval '30 days'
	  AND (b.incarnation LIKE 'platform:%' OR NOT EXISTS
	      (SELECT 1 FROM tails t WHERE t.replica_id=b.replica_id AND t.updated_at>=b.created_at))
	ORDER BY b.created_at DESC, b.batch_id DESC LIMIT 20
)
SELECT replica_id, state, tail, updated_at FROM tails
UNION ALL
SELECT b.replica_id, CASE WHEN b.incarnation LIKE 'platform:%' THEN 'platform' ELSE 'output' END,
       COALESCE((SELECT string_agg(line->>'text', E'\n' ORDER BY n)
           FROM jsonb_array_elements(b.lines) WITH ORDINALITY AS l(line,n)), '') ||
       CASE WHEN b.dropped > 0 THEN format(E'\n[%s lines dropped]', b.dropped) ELSE '' END, b.created_at
FROM batches b
ORDER BY updated_at DESC, replica_id`, org, app)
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
