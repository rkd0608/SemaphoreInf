package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	maxOrgUsageWindow = 31 * 24 * time.Hour
	maxOrgUsageRows   = 1000
	orgUsageTimeout   = 5 * time.Second
)

var (
	ErrUsageWindowInvalid  = errors.New("appdir: usage report requires a nonempty UTC window of at most 31 days at microsecond precision")
	ErrUsageReportTooLarge = errors.New("appdir: usage report exceeds 1000 sessions")
)

type OrgUsageReport struct {
	From           time.Time         `json:"from"`
	To             time.Time         `json:"to"`
	App            string            `json:"app,omitempty"`
	SessionCount   int               `json:"session_count"`
	SessionMinutes float64           `json:"session_minutes"`
	Sessions       []OrgUsageSession `json:"sessions"`
	// UnconnectedCount and Unconnected report admissions that never connected in the same
	// window: diagnostics with zero minutes, never part of the totals (OPS-01).
	UnconnectedCount int                   `json:"unconnected_count"`
	Unconnected      []OrgUsageUnconnected `json:"unconnected"`
}

// OrgUsageSession is one settled session: the organization, app, revision and replica it ran
// on, when it connected and ended, why, and its billed minutes.
type OrgUsageSession struct {
	SessionID      string    `json:"session_id"`
	OrgID          string    `json:"org_id"`
	App            string    `json:"app"`
	Revision       string    `json:"revision_id"`
	ReplicaID      string    `json:"replica_id"`
	StartedAt      time.Time `json:"started_at"`
	EndedAt        time.Time `json:"ended_at"`
	EndReason      string    `json:"end_reason"`
	SessionMinutes float64   `json:"session_minutes"`
	// AppID is the app incarnation the session ran under (ADR-121).
	AppID string `json:"app_id"`
}

// OrgUsageUnconnected is an admission that ended before connecting: no usage is billed.
type OrgUsageUnconnected struct {
	SessionID      string    `json:"session_id"`
	OrgID          string    `json:"org_id"`
	App            string    `json:"app"`
	Revision       string    `json:"revision_id"`
	ReplicaID      string    `json:"replica_id"`
	AdmittedAt     time.Time `json:"admitted_at"`
	EndedAt        time.Time `json:"ended_at"`
	EndReason      string    `json:"end_reason"`
	SessionMinutes float64   `json:"session_minutes"`
	AppID          string    `json:"app_id"`
}

// OrgUsageWindow reports settled sessions by their end time in [from, to).
// One ordered read supplies both the detail and its totals, including for CSV export.
func (s *Store) OrgUsageWindow(ctx context.Context, token, org, app string, from, to time.Time) (OrgUsageReport, error) {
	if from.IsZero() || to.IsZero() || !from.Before(to) || to.Sub(from) > maxOrgUsageWindow ||
		from.Nanosecond()%1000 != 0 || to.Nanosecond()%1000 != 0 {
		return OrgUsageReport{}, ErrUsageWindowInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, orgUsageTimeout)
	defer cancel()
	report := OrgUsageReport{From: from.UTC(), To: to.UTC(), App: app}
	err := s.orgTx(ctx, token, org, OrgReadUsage, false, func(tx pgx.Tx, actor orgActor) error {
		app, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		report.App = app
		if app != "" {
			if err := requireOrgApp(ctx, tx, org, app); err != nil {
				return err
			}
		}
		rows, err := tx.Query(ctx, `
SELECT u.session_id,u.tenant_id,u.app,COALESCE(r.org_revision_id,''),u.replica_id,u.started_at,u.ended_at,u.reason,u.session_minutes,
       `+historyAppID("u.tenant_id", "u.app", "u.started_at")+`
FROM app_usage u JOIN app_org_revision_state a ON a.org_id=u.tenant_id AND a.app=u.app
LEFT JOIN app_replicas r ON r.replica_id=u.replica_id
WHERE u.tenant_id=$1 AND u.ended_at>=$2 AND u.ended_at<$3 AND ($4='' OR (u.app=$4 AND u.started_at>=`+incarnationStart("$1", "$4")+`))
ORDER BY u.ended_at,u.session_id LIMIT $5`, org, report.From, report.To, app, maxOrgUsageRows+1)
		if err != nil {
			return err
		}
		sessions, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OrgUsageSession])
		if err != nil {
			return err
		}
		if len(sessions) > maxOrgUsageRows {
			return ErrUsageReportTooLarge
		}
		for i := range sessions {
			sessions[i].StartedAt = sessions[i].StartedAt.UTC()
			sessions[i].EndedAt = sessions[i].EndedAt.UTC()
			report.SessionMinutes += sessions[i].SessionMinutes
		}
		report.SessionCount, report.Sessions = len(sessions), sessions
		rows, err = tx.Query(ctx, `
SELECT s.session_id,s.tenant_id,s.app,COALESCE(r.org_revision_id,''),s.replica_id,s.admitted_at,s.ended_at,COALESCE(s.end_reason,''),0::float8,
       `+historyAppID("s.tenant_id", "s.app", "s.admitted_at")+`
FROM app_sessions s JOIN app_org_revision_state a ON a.org_id=s.tenant_id AND a.app=s.app
LEFT JOIN app_replicas r ON r.replica_id=s.replica_id
WHERE s.tenant_id=$1 AND s.state='ended' AND s.started_at IS NULL AND s.ended_at>=$2 AND s.ended_at<$3 AND ($4='' OR (s.app=$4 AND s.admitted_at>=`+incarnationStart("$1", "$4")+`))
ORDER BY s.ended_at,s.session_id LIMIT $5`, org, report.From, report.To, app, maxOrgUsageRows+1)
		if err != nil {
			return err
		}
		unconnected, err := pgx.CollectRows(rows, pgx.RowToStructByPos[OrgUsageUnconnected])
		if err != nil {
			return err
		}
		if len(unconnected) > maxOrgUsageRows {
			return ErrUsageReportTooLarge
		}
		for i := range unconnected {
			unconnected[i].AdmittedAt = unconnected[i].AdmittedAt.UTC()
			unconnected[i].EndedAt = unconnected[i].EndedAt.UTC()
		}
		if unconnected == nil {
			unconnected = []OrgUsageUnconnected{}
		}
		report.UnconnectedCount, report.Unconnected = len(unconnected), unconnected
		return nil
	})
	if err != nil {
		return OrgUsageReport{}, err
	}
	return report, nil
}
