package appdir

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Crash-loop guard (ADR-144). A revision whose app failed start-up the same way several times
// in a short window, and that has never served, will not start: retrying it on the same worker
// or on a fresh GPU machine only spends money (2026-12-16: a CUDA 13 image on CUDA 12 workers
// exited 14 times and was given two H100s). Once the bound is reached the revision's start-up is
// marked failed: no worker claims a replica of it, the controller allocates nothing for it and
// releases its workers. Another revision, such as the one still serving, is never touched.
//
// Only the app's own deterministic failures count: it exited, or never became healthy, while
// starting. Image pulls, weight checks, secret delivery, mounts, cancelled starts and lost
// workers depend on the machine, the network or the provider and never count. A revision that
// has had a ready replica is never failed by the guard, and a mark is lifted as soon as one of
// its replicas becomes ready. A new revision (stage or rollback) starts with no mark; deploying
// the identical release again lifts the mark of the active revision.

// StartGuardPolicy bounds the identical start-up failures a revision may have.
type StartGuardPolicy struct {
	// Failures is how many identical failures fail the revision's start-up; 0 turns the guard off.
	Failures int
	// Window is how recent those failures must be.
	Window time.Duration
}

// DefaultStartGuardPolicy fails a revision after 3 identical start-up failures in 30 minutes.
var DefaultStartGuardPolicy = StartGuardPolicy{Failures: 3, Window: 30 * time.Minute}

const (
	maxStartGuardFailures = 100
	minStartGuardWindow   = time.Minute
	maxStartGuardWindow   = 24 * time.Hour
)

// StartGuardPolicyFromEnv reads SEMA_START_GUARD_FAILURES (0 turns the guard off) and
// SEMA_START_GUARD_WINDOW (a Go duration); an unset value keeps the default.
func StartGuardPolicyFromEnv(getenv func(string) string) (StartGuardPolicy, error) {
	p := DefaultStartGuardPolicy
	if raw := getenv("SEMA_START_GUARD_FAILURES"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 || n > maxStartGuardFailures {
			return p, fmt.Errorf("SEMA_START_GUARD_FAILURES must be a whole number from 0 to %d", maxStartGuardFailures)
		}
		p.Failures = n
	}
	if raw := getenv("SEMA_START_GUARD_WINDOW"); raw != "" {
		d, err := time.ParseDuration(raw)
		if err != nil || d < minStartGuardWindow || d > maxStartGuardWindow {
			return p, fmt.Errorf("SEMA_START_GUARD_WINDOW must be a duration from %s to %s", minStartGuardWindow, maxStartGuardWindow)
		}
		p.Window = d
	}
	return p, nil
}

// SetStartGuardPolicy changes the crash-loop guard for later checks.
func (s *Store) SetStartGuardPolicy(p StartGuardPolicy) { s.startGuard = &p }

func (s *Store) startGuardPolicy() StartGuardPolicy {
	if s.startGuard == nil {
		return DefaultStartGuardPolicy
	}
	return *s.startGuard
}

// RevisionStartFailure is a revision whose start-up the guard marked failed.
type RevisionStartFailure struct {
	Phase         string    `json:"phase"`
	Reason        string    `json:"reason"`
	Failures      int       `json:"failures"`
	WindowSeconds int       `json:"window_seconds"`
	ReplicaID     string    `json:"replica_id"`
	FailedAt      time.Time `json:"failed_at"`
	// Message says what happened in words, for the CLI and console.
	Message string `json:"message"`
}

// startGuardMessage is the one-line explanation of a failed start-up.
func startGuardMessage(phase, reason string, failures int) string {
	what := "the app failed during start-up"
	switch reason {
	case "process_exited":
		what = "app exited during start-up"
	case "startup_timeout":
		what = "app did not become healthy within its startup timeout"
	}
	if phase == string(appcontrol.StartupWarmup) {
		what += " warmup"
	}
	return fmt.Sprintf("revision failed: %s %d times", what, failures)
}

// startGuardCounted is the SQL condition for a replica failure the guard counts.
const startGuardCounted = `r.org_start_phase IN ('` + string(appcontrol.StartupApplication) + `','` + string(appcontrol.StartupWarmup) + `')
  AND r.org_start_reason IN ('process_exited','startup_timeout')`

// startGuardServed is true when the revision $1 has, or once had, a ready replica.
const startGuardServed = `EXISTS (SELECT 1 FROM app_replicas r WHERE r.org_revision_id=$1
  AND (r.state IN ('ready','draining','recycling') OR EXISTS (
    SELECT 1 FROM app_replica_timeline t WHERE t.replica_id=r.replica_id AND t.kind='state' AND t.name='ready')))`

// startGuardInstalled reports whether this directory has the guard's tables.
func startGuardInstalled(ctx context.Context, tx pgx.Tx) (bool, error) {
	var ok bool
	err := tx.QueryRow(ctx, `SELECT to_regclass('app_revision_start_guards') IS NOT NULL
  AND to_regclass('app_replica_timeline') IS NOT NULL`).Scan(&ok)
	return ok, err
}

// checkStartGuard returns the revision's open start-up failure, first recording one when the
// policy's bound has been reached, and lifting an open one once the revision has served. Nil
// means the revision may start. An open mark holds whatever this process's policy says, so an
// API and a controller with different settings (or the guard turned off after a trip) never
// disagree about one revision: the policy only decides whether new marks are made, and a
// redeploy of the same release clears an old one.
func checkStartGuard(ctx context.Context, tx pgx.Tx, revision string, p StartGuardPolicy) (*RevisionStartFailure, error) {
	if revision == "" {
		return nil, nil
	}
	if ok, err := startGuardInstalled(ctx, tx); err != nil || !ok {
		return nil, err
	}
	var served bool
	if err := tx.QueryRow(ctx, `SELECT `+startGuardServed, revision).Scan(&served); err != nil {
		return nil, fmt.Errorf("appdir: start guard: %w", err)
	}
	if served {
		_, err := tx.Exec(ctx, `UPDATE app_revision_start_guards SET cleared_at=clock_timestamp(),clear_cause='served'
WHERE revision_id=$1 AND cleared_at IS NULL`, revision)
		return nil, err
	}
	if open, err := openStartGuard(ctx, tx, revision); err != nil || open != nil {
		return open, err
	}
	if p.Failures <= 0 || p.Window <= 0 {
		return nil, nil
	}
	var f RevisionStartFailure
	err := tx.QueryRow(ctx, `
SELECT r.org_start_phase,r.org_start_reason,count(*)::int,max(r.org_start_failed_at),
  (array_agg(r.replica_id ORDER BY r.org_start_failed_at DESC,r.replica_id DESC))[1]
FROM app_replicas r
WHERE r.org_revision_id=$1 AND r.org_start_failed_at IS NOT NULL
  AND r.org_start_failed_at > clock_timestamp()-make_interval(secs => $2::float8)
  AND r.org_start_failed_at > COALESCE((SELECT g.cleared_at FROM app_revision_start_guards g WHERE g.revision_id=$1),'-infinity')
  AND `+startGuardCounted+`
GROUP BY r.org_start_phase,r.org_start_reason HAVING count(*) >= $3
ORDER BY count(*) DESC,max(r.org_start_failed_at) DESC LIMIT 1`, revision, p.Window.Seconds(), p.Failures).
		Scan(&f.Phase, &f.Reason, &f.Failures, &f.FailedAt, &f.ReplicaID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("appdir: start guard: %w", err)
	}
	f.WindowSeconds = int(p.Window / time.Second)
	// The org and app come from the revision itself, never from the caller.
	if _, err := tx.Exec(ctx, `
INSERT INTO app_revision_start_guards (revision_id,org_id,app,phase,reason,failures,window_s,replica_id,failed_at)
SELECT v.revision_id,v.org_id,v.app,$2,$3,$4,$5,$6,clock_timestamp() FROM app_org_revisions v WHERE v.revision_id=$1
ON CONFLICT (revision_id) DO UPDATE SET phase=EXCLUDED.phase,reason=EXCLUDED.reason,failures=EXCLUDED.failures,
  window_s=EXCLUDED.window_s,replica_id=EXCLUDED.replica_id,failed_at=EXCLUDED.failed_at,cleared_at=NULL,clear_cause=NULL
WHERE app_revision_start_guards.cleared_at IS NOT NULL`,
		revision, f.Phase, f.Reason, f.Failures, f.WindowSeconds, f.ReplicaID); err != nil {
		return nil, fmt.Errorf("appdir: record failed start-up: %w", err)
	}
	return openStartGuard(ctx, tx, revision)
}

// openStartGuard reads the revision's open mark, without evaluating the policy.
func openStartGuard(ctx context.Context, tx pgx.Tx, revision string) (*RevisionStartFailure, error) {
	var f RevisionStartFailure
	err := tx.QueryRow(ctx, `
SELECT phase,reason,failures,window_s,replica_id,failed_at FROM app_revision_start_guards
WHERE revision_id=$1 AND cleared_at IS NULL`, revision).
		Scan(&f.Phase, &f.Reason, &f.Failures, &f.WindowSeconds, &f.ReplicaID, &f.FailedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("appdir: read failed start-up: %w", err)
	}
	f.Message = startGuardMessage(f.Phase, f.Reason, f.Failures)
	return &f, nil
}

// readStartGuard is the tenant-scoped read for status views: the open mark of the org's own
// revision, or nil. A revision that has served since shows no failure, even before the next
// claim or scale pass lifts the mark.
func readStartGuard(ctx context.Context, tx pgx.Tx, org, app, revision string) (*RevisionStartFailure, error) {
	if ok, err := startGuardInstalled(ctx, tx); err != nil || !ok {
		return nil, err
	}
	var owned bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM app_revision_start_guards
WHERE revision_id=$1 AND org_id=$2 AND app=$3 AND cleared_at IS NULL)
  AND NOT `+startGuardServed, revision, org, app).Scan(&owned); err != nil || !owned {
		return nil, err
	}
	return openStartGuard(ctx, tx, revision)
}

// clearStartGuardOnRedeploy lifts the open mark of the org app's active revision: the owner
// deployed the identical release again and asked for another try.
func clearStartGuardOnRedeploy(ctx context.Context, tx pgx.Tx, org, app string) (bool, error) {
	if ok, err := startGuardInstalled(ctx, tx); err != nil || !ok {
		return false, err
	}
	tag, err := tx.Exec(ctx, `
UPDATE app_revision_start_guards g SET cleared_at=clock_timestamp(),clear_cause='redeploy'
FROM app_org_revision_state s
WHERE s.org_id=$1 AND s.app=$2 AND g.revision_id=s.active_revision_id AND g.org_id=$1 AND g.app=$2
  AND g.cleared_at IS NULL`, org, app)
	return tag.RowsAffected() > 0, err
}

// deferFailedStart reports whether the revision's start-up has failed, so no worker starts for
// it this pass, and counts why.
func (a *Allocator) deferFailedStart(ctx context.Context, revision string, report *ScaleReport) (bool, error) {
	var failed *RevisionStartFailure
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		var err error
		failed, err = checkStartGuard(ctx, tx, revision, a.cfg.Store.startGuardPolicy())
		return err
	})
	switch {
	case err != nil:
		return true, err
	case failed != nil:
		report.StartFailedHalted++
		return true, nil
	}
	return false, nil
}

// startGuardReleasable is true for a worker of a revision whose start-up has failed, while the
// revision still has no ready replica. Its sessions, if any, still drain first.
const startGuardReleasable = `EXISTS (SELECT 1 FROM app_revision_start_guards f
  WHERE f.revision_id=x.org_revision_id AND f.org_id=x.org_id AND f.app=x.app AND f.cleared_at IS NULL
    AND NOT EXISTS (SELECT 1 FROM app_replicas r WHERE r.org_revision_id=f.revision_id
                    AND r.state IN ('ready','draining','recycling')))`
