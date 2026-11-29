package appdir

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/diagnostics"
)

// ErrInvalid reports a request with an out-of-range value.
var ErrInvalid = errors.New("appdir: invalid value")

// MaxAppOutputRetentionHours bounds how long opted-in app output is kept (30 days).
const MaxAppOutputRetentionHours = 720

// AppOutputSetting is an organization app's opt-in for storing its output. Zero means off:
// no output is stored (ADR-067).
type AppOutputSetting struct {
	App            string `json:"app"`
	RetentionHours int    `json:"retention_hours"`
}

// OrgAppOutput reads the app's output setting (logs:read).
func (s *Store) OrgAppOutput(ctx context.Context, token, org, app string) (AppOutputSetting, error) {
	setting := AppOutputSetting{App: app}
	err := s.orgTx(ctx, token, org, OrgReadLogs, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		if err := requireOrgApp(ctx, tx, org, scoped); err != nil {
			return err
		}
		err = tx.QueryRow(ctx, `SELECT retention_hours FROM app_org_app_output WHERE org_id=$1 AND app=$2`, org, scoped).
			Scan(&setting.RetentionHours)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return setting, err
}

// SetOrgAppOutput turns output collection on for hours (1-720) or off (0), with deploy:write
// authority, audited. Turning it off deletes the app's stored output at once.
func (s *Store) SetOrgAppOutput(ctx context.Context, token, org, app string, hours int) (AppOutputSetting, error) {
	if hours < 0 || hours > MaxAppOutputRetentionHours {
		return AppOutputSetting{}, fmt.Errorf("%w: retention_hours must be 0-%d", ErrInvalid, MaxAppOutputRetentionHours)
	}
	setting := AppOutputSetting{App: app, RetentionHours: hours}
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		if err := requireOrgApp(ctx, tx, org, scoped); err != nil {
			return err
		}
		if hours == 0 {
			if _, err := tx.Exec(ctx, `DELETE FROM app_org_app_output WHERE org_id=$1 AND app=$2`, org, scoped); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `
DELETE FROM app_replica_logs l USING app_replicas r JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
WHERE l.replica_id = r.replica_id AND v.org_id = $1 AND v.app = $2`, org, scoped); err != nil {
				return err
			}
			// Followed output goes too (ADR-103), leaving a watermark for followers behind it.
			if _, err := tx.Exec(ctx, `
WITH gone AS (DELETE FROM app_log_batches WHERE org_id=$1 AND app=$2 RETURNING xid)
INSERT INTO app_stream_pruned (stream, pruned_xid) SELECT 'logs', max(xid) FROM gone HAVING max(xid) IS NOT NULL
ON CONFLICT (stream) DO UPDATE SET pruned_xid = GREATEST(app_stream_pruned.pruned_xid, EXCLUDED.pruned_xid)`, org, scoped); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `
INSERT INTO app_org_app_output (org_id, app, retention_hours) VALUES ($1, $2, $3)
ON CONFLICT (org_id, app) DO UPDATE SET retention_hours = EXCLUDED.retention_hours, updated_at = now()`, org, scoped, hours); err != nil {
			return err
		}
		return auditOrg(ctx, tx, org, actor, "app_output.retention", scoped+":"+strconv.Itoa(hours)+"h")
	})
	return setting, err
}

// PurgeAppOutput deletes organization app output past its retention or whose app opted out.
// A directory without migration 0039 has nothing to purge.
func (s *Store) PurgeAppOutput(ctx context.Context) (int, error) {
	var present bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regproc('app_purge_app_output') IS NOT NULL`).Scan(&present); err != nil || !present {
		return 0, err
	}
	var purged int
	err := s.pool.QueryRow(ctx, `SELECT app_purge_app_output()`).Scan(&purged)
	return purged, err
}

// RecycleFailureWrite reports a failed recycle: a fixed reason and the app's last output. The
// step reached is the one the worker last recorded (ADR-067).
type RecycleFailureWrite struct {
	Reason string `json:"reason"`
	Tail   string `json:"tail,omitempty"`
}

// RecycleFailureReporter stores a failed recycle's report together with its failed state.
type RecycleFailureReporter interface {
	RecordRecycleFailure(context.Context, Member, string, RecycleFailureWrite) error
}

func validRecycleReason(reason string) bool {
	switch reason {
	case "process_exited", "startup_timeout", "recycle_cancelled", "recycle_failed":
		return true
	}
	return false
}

// recycleFailureReason maps a recycle error to a fixed code; the step reached says where.
func recycleFailureReason(err error) string {
	switch {
	case errors.Is(err, appcontrol.ErrStartupProcessExited):
		return "process_exited"
	case errors.Is(err, appcontrol.ErrStartupHealthTimeout), errors.Is(err, context.DeadlineExceeded):
		return "startup_timeout"
	case errors.Is(err, context.Canceled):
		return "recycle_cancelled"
	}
	return "recycle_failed"
}

// recordRecycleFailure ends the member's own recycling replica as failed with its report.
func recordRecycleFailure(ctx context.Context, tx pgx.Tx, m Member, id string, report RecycleFailureWrite) error {
	if !validRecycleReason(report.Reason) {
		return ErrStateConflict
	}
	tag, err := tx.Exec(ctx, `
UPDATE app_replicas SET state='failed', updated_at=now(), org_recycle_failed_at=clock_timestamp(),
 org_recycle_failed_phase=org_recycle_phase, org_recycle_reason=$4, org_recycle_tail=NULLIF($5,'')
WHERE replica_id=$1 AND agent_id=$2 AND agent_epoch=$3 AND state='recycling' AND org_revision_id IS NOT NULL`,
		id, m.ID, m.Epoch, report.Reason, boundedReplicaLog(report.Tail))
	if err != nil {
		return fmt.Errorf("appdir: record recycle failure: %w", err)
	}
	if tag.RowsAffected() != 1 {
		return ErrStateConflict
	}
	return nil
}

// RecordRecycleFailure stores a local replica's failed recycle.
func (d LocalRolloutDirectory) RecordRecycleFailure(ctx context.Context, m Member, id string, report RecycleFailureWrite) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error { return recordRecycleFailure(ctx, tx, m, id, report) })
}

// RecordRecycleFailure stores a prepared worker's failed recycle.
func (d PreparedWorkerDirectory) RecordRecycleFailure(ctx context.Context, m Member, id string, report RecycleFailureWrite) error {
	return d.inTx(ctx, m, func(tx pgx.Tx) error { return recordRecycleFailure(ctx, tx, m, id, report) })
}

// DiagnosticEvent is one platform event of an organization app: fixed codes only, keyed by
// revision, allocation (dedicated workers), replica and generation.
type DiagnosticEvent struct {
	At         time.Time `json:"at"`
	Revision   string    `json:"revision"`
	Allocation string    `json:"allocation,omitempty"`
	Replica    string    `json:"replica,omitempty"`
	Generation int64     `json:"generation,omitempty"`
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
}

// DiagnosticFailure is a failed start or recycle. Output is the app's own untrusted, redacted
// output, kept apart from the platform's fields.
type DiagnosticFailure struct {
	Kind       string    `json:"kind"`
	Revision   string    `json:"revision"`
	Replica    string    `json:"replica"`
	Generation int64     `json:"generation"`
	Phase      string    `json:"phase"`
	Reason     string    `json:"reason"`
	At         time.Time `json:"at"`
	Output     string    `json:"untrusted_app_output,omitempty"`
	Allocation string    `json:"allocation,omitempty"`
}

// AppDiagnostics is an organization app's diagnostics view (OPS-03).
type AppDiagnostics struct {
	App                  string              `json:"app"`
	OutputRetentionHours int                 `json:"output_retention_hours"`
	Events               []DiagnosticEvent   `json:"events"`
	Failures             []DiagnosticFailure `json:"failures"`
}

const (
	maxDiagnosticEvents   = 200
	maxDiagnosticFailures = 20
)

// OrgAppDiagnostics returns the app's most recent platform events (oldest first) and failure
// reports (newest first), with logs:read authority.
func (s *Store) OrgAppDiagnostics(ctx context.Context, token, org, app string) (AppDiagnostics, error) {
	d := AppDiagnostics{App: app, Events: []DiagnosticEvent{}, Failures: []DiagnosticFailure{}}
	err := s.orgTx(ctx, token, org, OrgReadLogs, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		if err := requireOrgApp(ctx, tx, org, scoped); err != nil {
			return err
		}
		d.App = scoped
		if err := tx.QueryRow(ctx, `SELECT COALESCE((SELECT retention_hours FROM app_org_app_output WHERE org_id=$1 AND app=$2), 0)`,
			org, scoped).Scan(&d.OutputRetentionHours); err != nil {
			return err
		}
		if d.Events, err = diagnosticEvents(ctx, tx, org, scoped); err != nil {
			return err
		}
		d.Failures, err = diagnosticFailures(ctx, tx, org, scoped, true)
		return err
	})
	return d, err
}

func diagnosticEvents(ctx context.Context, tx pgx.Tx, org, app string) ([]DiagnosticEvent, error) {
	queries := []string{`
SELECT t.at, r.org_revision_id, COALESCE(x.allocation_id, ''), r.replica_id, t.generation, t.kind, t.name
FROM app_replica_timeline t
JOIN app_replicas r ON r.replica_id = t.replica_id
JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
LEFT JOIN app_allocations x ON x.allocation_id = r.agent_id
WHERE v.org_id = $1 AND v.app = $2 AND v.created_at>=` + incarnationStart("$1", "$2") + ` ORDER BY t.seq DESC LIMIT $3`}
	var hasLaunch bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass('app_allocation_timeline') IS NOT NULL`).Scan(&hasLaunch); err != nil {
		return nil, err
	}
	if hasLaunch {
		queries = append(queries, `
SELECT t.at, x.org_revision_id, x.allocation_id, '', 0::bigint, 'allocation', t.name
FROM app_allocation_timeline t
JOIN app_allocations x ON x.allocation_id = t.allocation_id
JOIN app_org_revisions v ON v.revision_id = x.org_revision_id
WHERE v.org_id = $1 AND v.app = $2 AND v.created_at>=`+incarnationStart("$1", "$2")+` ORDER BY t.seq DESC LIMIT $3`)
	}
	var events []DiagnosticEvent
	for _, q := range queries {
		rows, err := tx.Query(ctx, q, org, app, maxDiagnosticEvents)
		if err != nil {
			return nil, err
		}
		got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DiagnosticEvent])
		if err != nil {
			return nil, err
		}
		events = append(events, got...)
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].At.After(events[j].At) })
	if len(events) > maxDiagnosticEvents {
		events = events[:maxDiagnosticEvents]
	}
	slices.Reverse(events)
	if events == nil {
		events = []DiagnosticEvent{}
	}
	return events, nil
}

func diagnosticFailures(ctx context.Context, tx pgx.Tx, org, app string, withOutput bool) ([]DiagnosticFailure, error) {
	// Dedicated-worker failures need revision-bound allocations (migration 0027). A directory
	// without them has only local replicas, so it reports start and recycle failures alone.
	var dedicated bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns
WHERE table_schema = current_schema() AND table_name = 'app_allocations' AND column_name = 'org_revision_id')`).Scan(&dedicated); err != nil {
		return nil, err
	}
	workers := ""
	if dedicated {
		workers = workerFailures
	}
	rows, err := tx.Query(ctx, `
SELECT kind, revision, replica, generation, phase, reason, at, output, allocation FROM (
  SELECT 'startup' AS kind, r.org_revision_id AS revision, r.replica_id AS replica, r.generation,
         COALESCE(r.org_start_phase, '') AS phase, COALESCE(r.org_start_reason, '') AS reason,
         r.org_start_failed_at AS at, CASE WHEN $4 THEN COALESCE(r.org_start_tail, '') ELSE '' END AS output,
         '' AS allocation
  FROM app_replicas r JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
  WHERE v.org_id = $1 AND v.app = $2 AND r.org_start_failed_at IS NOT NULL
  UNION ALL
  SELECT 'recycle', r.org_revision_id, r.replica_id, r.generation,
         COALESCE(r.org_recycle_failed_phase, ''), COALESCE(r.org_recycle_reason, ''),
         r.org_recycle_failed_at, CASE WHEN $4 THEN COALESCE(r.org_recycle_tail, '') ELSE '' END, ''
  FROM app_replicas r JOIN app_org_revisions v ON v.revision_id = r.org_revision_id
  WHERE v.org_id = $1 AND v.app = $2 AND r.org_recycle_failed_at IS NOT NULL
`+workers+`) f ORDER BY at DESC, replica, allocation LIMIT $3`, org, app, maxDiagnosticFailures, withOutput)
	if err != nil {
		return nil, err
	}
	failures, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DiagnosticFailure])
	if err != nil {
		return nil, err
	}
	for i := range failures {
		failures[i].Output = diagnostics.Redact(failures[i].Output) // stored before redaction existed
	}
	if failures == nil {
		failures = []DiagnosticFailure{}
	}
	return failures, nil
}

// workerFailures adds dedicated workers that ended without ever having had a replica:
// never_ready when released as dead, exited_before_ready when they ended on their own.
const workerFailures = `  UNION ALL
  SELECT 'worker', x.org_revision_id, '', 0, 'provisioning',
         CASE WHEN x.release_reason = 'dead' THEN 'never_ready' ELSE 'exited_before_ready' END,
         COALESCE(x.released_at, x.updated_at), '', x.allocation_id
  FROM app_allocations x
  WHERE x.org_id = $1 AND x.app = $2 AND x.org_revision_id IS NOT NULL AND ` + failedStartCondition + `
`

// Text renders the view as plain text: platform events and failures first, each failure's app
// output after it, marked untrusted and escaped so it cannot rewrite the reader's terminal.
func (d AppDiagnostics) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "app %s\n", d.App)
	if d.OutputRetentionHours == 0 {
		b.WriteString("app output collection: off\n")
	} else {
		fmt.Fprintf(&b, "app output collection: kept %d hours\n", d.OutputRetentionHours)
	}
	fmt.Fprintf(&b, "\nplatform events (%d, oldest first):\n", len(d.Events))
	for _, e := range d.Events {
		fmt.Fprintf(&b, "  %s  revision %s", e.At.UTC().Format(time.RFC3339Nano), e.Revision)
		if e.Allocation != "" {
			fmt.Fprintf(&b, "  allocation %s", e.Allocation)
		}
		if e.Replica != "" {
			fmt.Fprintf(&b, "  replica %s  generation %d", e.Replica, e.Generation)
		}
		fmt.Fprintf(&b, "  %s %s\n", e.Kind, e.Name)
	}
	fmt.Fprintf(&b, "\nfailures (%d, newest first):\n", len(d.Failures))
	for _, f := range d.Failures {
		if f.Allocation != "" {
			fmt.Fprintf(&b, "  %s  %s failure  revision %s  allocation %s  step %s  reason %s\n",
				f.At.UTC().Format(time.RFC3339Nano), f.Kind, f.Revision, f.Allocation, f.Phase, f.Reason)
		} else {
			fmt.Fprintf(&b, "  %s  %s failure  revision %s  replica %s  generation %d  step %s  reason %s\n",
				f.At.UTC().Format(time.RFC3339Nano), f.Kind, f.Revision, f.Replica, f.Generation, f.Phase, f.Reason)
		}
		if f.Output != "" {
			b.WriteString("    untrusted app output:\n")
			for _, line := range strings.Split(strings.TrimRight(f.Output, "\n"), "\n") {
				b.WriteString("    | " + line + "\n")
			}
		}
	}
	return diagnostics.PlainText(b.String())
}
