package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// Drain and replace a worker (P22-C1, ADR-110). A drain is the compact release mark ADR-073
// already honours: no new admission, and the controller releases once the last session ends. A
// replace records one pending row that adds one to desired capacity; the controller starts the
// extra worker through the normal scaler, and once an extra admittable worker of the same
// revision exists it drains the old one. Both are organization-authorized and audited.

// WorkerReplacement is one replace request's durable state.
type WorkerReplacement struct {
	ID          string     `json:"replacement_id"`
	Worker      string     `json:"worker_id"`
	App         string     `json:"app"`
	Revision    string     `json:"revision_id"`
	State       string     `json:"state"`
	RequestedBy string     `json:"requested_by,omitempty"`
	RequestedAt time.Time  `json:"requested_at"`
	DoneAt      *time.Time `json:"done_at,omitempty"`
	// Mode is "surge" (a new worker starts before the old one drains) or "in_place" (the old
	// worker drains first and a new one is allocated after it).
	Mode string `json:"mode,omitempty"`
	// Notice says what the caller should expect, such as a gap in service.
	Notice string `json:"notice,omitempty"`
}

const (
	replacementPending = "pending"
	replacementDone    = "done"
	maxReplacementPass = 50

	replaceSurge   = "surge"
	replaceInPlace = "in_place"

	// inPlaceReconcileWindow bounds how old a pending replacement of a serving worker may be for
	// the controller to finish it in place on its own. An older request (for example one left
	// pending before in-place replacement existed) never drains a serving worker unasked: the
	// operator repeats `app replace` to apply it.
	inPlaceReconcileWindow = 15 * time.Minute

	noticeInPlaceIdle = "The worker serves no ready replica, so it is retired now and a new worker is allocated after it."
	noticeInPlaceGap  = "scaling.max_replicas leaves no room for a second worker, so this worker drains first and a new one is allocated after it: expect a gap in service until the new worker is ready."
)

// ErrReplaceGapUnconfirmed is a replace that would drain a serving worker before a new one exists
// (scaling.max_replicas is full) without the caller confirming the gap in service.
var ErrReplaceGapUnconfirmed = errors.New("appdir: replacing this worker leaves a gap in service; confirm with allow_gap")

// replacePlan decides how one worker is replaced. A worker with no ready or starting replica is
// replaced in place: there is nothing to keep serving while a new one starts. A starting replica
// counts as serving (hardening 2026-12-17): it is about to take traffic, and draining it in place
// lost a worker that a rollout or scale-up was waiting for. A serving worker surges
// unless scaling.max_replicas leaves no room for one more worker beside those that existed when
// the replacement was requested (worker included); then it too is replaced in place, with a gap. Without this a
// max_replicas 1 app waited forever for a surge worker the scaler could never start.
func replacePlan(ctx context.Context, tx pgx.Tx, org, app, revision, worker string, requested time.Time) (mode, notice string, err error) {
	var serving bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_replicas WHERE agent_id=$1 AND app=$2
 AND org_revision_id=$3 AND state IN ('starting','ready','draining','recycling'))`, worker, app, revision).Scan(&serving); err != nil {
		return "", "", err
	}
	if !serving {
		return replaceInPlace, noticeInPlaceIdle, nil
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT spec FROM app_org_revisions WHERE org_id=$1 AND app=$2 AND revision_id=$3`, org, app, revision).Scan(&raw); err != nil {
		return "", "", err
	}
	spec, err := appspec.Parse(raw)
	if err != nil {
		return "", "", err
	}
	var existing int
	// Other pending replacements are not counted: each frees its worker's room as it finishes.
	if err := tx.QueryRow(ctx, `
SELECT count(*)::int FROM app_allocations WHERE org_id=$1 AND app=$2 AND org_revision_id=$3
 AND created_at<$4 AND release_requested_at IS NULL AND state IN ('intent','running','unknown')`,
		org, app, revision, requested).Scan(&existing); err != nil {
		return "", "", err
	}
	if existing >= spec.Scaling.MaxReplicas {
		return replaceInPlace, noticeInPlaceGap, nil
	}
	return replaceSurge, "", nil
}

// DrainOrgWorker stops new admissions on one organization worker without ending its sessions.
func (s *Store) DrainOrgWorker(ctx context.Context, token, org, app, worker string) (WorkerRelease, error) {
	var receipt WorkerRelease
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		return drainWorker(ctx, tx, org, scoped, worker, ReleaseOperator, actor, &receipt)
	})
	return receipt, err
}

// drainWorker marks the allocation and every routable replica of it for release.
func drainWorker(ctx context.Context, tx pgx.Tx, org, app, worker, reason string, actor orgActor, receipt *WorkerRelease) error {
	var state string
	var requestedAt *time.Time
	err := tx.QueryRow(ctx, `
SELECT state, release_requested_at FROM app_allocations
WHERE allocation_id=$1 AND org_id=$2 AND ($3='' OR app=$3) FOR UPDATE`, worker, org, app).
		Scan(&state, &requestedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	receipt.Allocation = worker
	if requestedAt != nil {
		receipt.RequestedAt = *requestedAt
		return nil
	}
	if state != AllocRunning && state != AllocIntent && state != AllocUnknown {
		return ErrStateConflict
	}
	if err := tx.QueryRow(ctx, `
UPDATE app_allocations SET release_requested_at=clock_timestamp(), release_reason=$2, updated_at=now()
WHERE allocation_id=$1 RETURNING release_requested_at`, worker, reason).Scan(&receipt.RequestedAt); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
UPDATE app_replicas SET state=CASE WHEN held=0 THEN 'retiring' ELSE 'draining' END, updated_at=now()
WHERE agent_id=$1 AND org_revision_id IS NOT NULL AND state IN ('starting','ready','draining','recycling')`, worker); err != nil {
		return err
	}
	return auditOrg(ctx, tx, org, actor, "worker.release_requested", worker)
}

// ReplaceOrgWorker asks for a new worker before the old one is drained.
// A replace that would leave a gap in service (scaling.max_replicas full, so the serving worker
// drains before its successor exists) is refused with ErrReplaceGapUnconfirmed unless allowGap.
func (s *Store) ReplaceOrgWorker(ctx context.Context, token, org, app, worker string, allowGap bool) (WorkerReplacement, error) {
	var out WorkerReplacement
	err := s.orgTx(ctx, token, org, OrgWriteDeploy, true, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		var state, revision, resolvedApp string
		var requestedAt *time.Time
		err = tx.QueryRow(ctx, `
SELECT a.state, COALESCE(a.org_revision_id,''), a.release_requested_at, a.app
FROM app_allocations a
WHERE a.allocation_id=$1 AND a.org_id=$2 AND ($3='' OR a.app=$3) FOR UPDATE`, worker, org, scoped).
			Scan(&state, &revision, &requestedAt, &resolvedApp)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if state != AllocRunning || requestedAt != nil {
			return ErrStateConflict
		}
		var active string
		if err := tx.QueryRow(ctx, `SELECT active_revision_id FROM app_org_revision_state WHERE org_id=$1 AND app=$2`,
			org, resolvedApp).Scan(&active); err != nil {
			return err
		}
		if revision == "" || revision != active {
			// Only the serving revision is replaced; a candidate is promoted or cancelled.
			return ErrStateConflict
		}
		// Idempotent: a pending replacement for this worker is returned as it is.
		err = tx.QueryRow(ctx, `
SELECT replacement_id, app, revision_id, state, requested_by, requested_at, done_at
FROM app_worker_replacements WHERE worker_id=$1 AND state='pending'`, worker).
			Scan(&out.ID, &out.App, &out.Revision, &out.State, &out.RequestedBy, &out.RequestedAt, &out.DoneAt)
		if err == nil {
			out.Worker, out.Mode = worker, replaceSurge
			// Repeating the request applies it even when the pending row is too old for the
			// controller to finish in place on its own. Room is counted as of the original request,
			// so a surge worker that request already started never counts against it.
			mode, notice, err := replacePlan(ctx, tx, org, resolvedApp, revision, worker, out.RequestedAt)
			if err != nil || mode != replaceInPlace {
				return err
			}
			if notice == noticeInPlaceGap && !allowGap {
				return ErrReplaceGapUnconfirmed
			}
			if err := tx.QueryRow(ctx, `UPDATE app_worker_replacements SET state='done',done_at=clock_timestamp()
 WHERE replacement_id=$1 RETURNING state, done_at`, out.ID).Scan(&out.State, &out.DoneAt); err != nil {
				return err
			}
			out.Mode, out.Notice = mode, notice
			var receipt WorkerRelease
			return drainWorker(ctx, tx, org, resolvedApp, worker, ReleaseReplace, actor, &receipt)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return err
		}
		mode, notice, err := replacePlan(ctx, tx, org, resolvedApp, revision, worker, now)
		if err != nil {
			return err
		}
		if notice == noticeInPlaceGap && !allowGap {
			return ErrReplaceGapUnconfirmed
		}
		out = WorkerReplacement{ID: newOrgID("rpl_"), Worker: worker, App: resolvedApp, Revision: revision, State: replacementPending,
			RequestedBy: actor.id, Mode: mode, Notice: notice}
		if mode == replaceInPlace {
			out.State = replacementDone
		}
		if err := tx.QueryRow(ctx, `
INSERT INTO app_worker_replacements (replacement_id, org_id, app, revision_id, worker_id, requested_by, state, done_at)
VALUES ($1,$2,$3,$4,$5,$6,$7,CASE WHEN $7='done' THEN clock_timestamp() END) RETURNING requested_at, done_at`,
			out.ID, org, resolvedApp, revision, worker, actor.id, out.State).Scan(&out.RequestedAt, &out.DoneAt); err != nil {
			return err
		}
		if err := auditOrg(ctx, tx, org, actor, "worker.replace_requested", worker); err != nil {
			return err
		}
		if mode == replaceInPlace {
			// The scaler allocates the new worker once this one is released.
			var receipt WorkerRelease
			return drainWorker(ctx, tx, org, resolvedApp, worker, ReleaseReplace, actor, &receipt)
		}
		return nil
	})
	return out, err
}

// OrgWorkerReplacement returns the latest replacement recorded for one worker.
func (s *Store) OrgWorkerReplacement(ctx context.Context, token, org, app, worker string) (WorkerReplacement, error) {
	var out WorkerReplacement
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('app_worker_replacements') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return out, ErrNotFound
	}
	err := s.orgTx(ctx, token, org, OrgReadApps, false, func(tx pgx.Tx, actor orgActor) error {
		scoped, err := actor.scopedApp(app)
		if err != nil {
			return err
		}
		out.Worker = worker
		err = tx.QueryRow(ctx, `
SELECT replacement_id, app, revision_id, state, requested_by, requested_at, done_at,
 CASE WHEN state='done' AND replacement_allocation_id IS NULL THEN 'in_place' ELSE 'surge' END
FROM app_worker_replacements WHERE org_id=$1 AND worker_id=$2 AND ($3='' OR app=$3)
ORDER BY requested_at DESC LIMIT 1`, org, worker, scoped).
			Scan(&out.ID, &out.App, &out.Revision, &out.State, &out.RequestedBy, &out.RequestedAt, &out.DoneAt, &out.Mode)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return out, err
}

// pendingReplacements counts pending replacements by organization, app and revision.
func (s *Store) pendingReplacements(ctx context.Context) (map[string]int, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('app_worker_replacements') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
SELECT org_id, app, revision_id, count(*)::int FROM app_worker_replacements
WHERE state='pending' GROUP BY org_id, app, revision_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var org, app, revision string
		var n int
		if err := rows.Scan(&org, &app, &revision, &n); err != nil {
			return nil, err
		}
		out[replacementKey(org, app, revision)] = n
	}
	return out, rows.Err()
}

func replacementKey(org, app, revision string) string {
	return org + "\x00" + app + "\x00" + revision
}

// ReconcileReplacements drains a replaced worker once an extra admittable worker of the same
// revision exists. Safe from every controller: the pending row is claimed before the drain.
func (s *Store) ReconcileReplacements(ctx context.Context) (int, error) {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('app_worker_replacements') IS NOT NULL`).Scan(&exists); err != nil || !exists {
		return 0, err
	}
	rows, err := s.pool.Query(ctx, `
SELECT replacement_id, org_id, app, revision_id, worker_id FROM app_worker_replacements
WHERE state='pending' ORDER BY requested_at LIMIT $1`, maxReplacementPass)
	if err != nil {
		return 0, err
	}
	type pending struct{ id, org, app, revision, worker string }
	items := []pending{}
	for rows.Next() {
		var p pending
		if err := rows.Scan(&p.id, &p.org, &p.app, &p.revision, &p.worker); err != nil {
			rows.Close()
			return 0, err
		}
		items = append(items, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	replaced := 0
	for _, p := range items {
		done, err := s.finishReplacement(ctx, p.id, p.org, p.app, p.worker)
		if err != nil {
			return replaced, err
		}
		if done {
			replaced++
		}
	}
	return replaced, nil
}

func (s *Store) finishReplacement(ctx context.Context, id, org, app, worker string) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize with organization deployment/capacity writers and other reconcilers.
	var exists string
	if err := tx.QueryRow(ctx, "SELECT org_id FROM app_organizations WHERE org_id=$1 FOR UPDATE", org).Scan(&exists); err != nil {
		return false, err
	}
	var revision string
	var requested time.Time
	err = tx.QueryRow(ctx, `SELECT revision_id,requested_at FROM app_worker_replacements WHERE replacement_id=$1 AND org_id=$2 AND app=$3 AND worker_id=$4 AND state='pending' FOR UPDATE`, id, org, app, worker).Scan(&revision, &requested)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// A replacement that can never surge (the worker stopped serving, or max_replicas has no
	// room) is finished in place: drain now, and the scaler allocates after the release. A stale
	// request for a serving worker is left pending until the operator repeats it.
	mode, notice, err := replacePlan(ctx, tx, org, app, revision, worker, requested)
	if err != nil {
		return false, err
	}
	// A serving worker is drained unasked only for a recent request.
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return false, err
	}
	// A gap in service needs the operator's confirmation (allow_gap), which a pending row does not
	// carry; only a recent request is finished with a gap, as before, for rows recorded before
	// confirmation existed.
	staleGap := notice == noticeInPlaceGap && now.Sub(requested) > inPlaceReconcileWindow
	if mode == replaceInPlace && !staleGap {
		if _, err := tx.Exec(ctx, `UPDATE app_worker_replacements SET state='done',done_at=clock_timestamp() WHERE replacement_id=$1`, id); err != nil {
			return false, err
		}
		var receipt WorkerRelease
		if err := drainWorker(ctx, tx, org, app, worker, ReleaseReplace,
			orgActor{kind: "operator", id: "controller"}, &receipt); err != nil && !errors.Is(err, ErrStateConflict) {
			return false, err
		}
		return true, tx.Commit(ctx)
	}
	var replacement string
	// Existing workers and allocations admitted before this request cannot satisfy it.
	// Never spend a worker that is itself awaiting replacement, or reuse a completed binding.
	err = tx.QueryRow(ctx, `SELECT a.allocation_id FROM app_allocations a
 WHERE a.org_id=$1 AND a.app=$2 AND a.org_revision_id=$3 AND a.allocation_id<>$4
 AND a.created_at>=$5 AND a.state='running' AND a.release_requested_at IS NULL
 AND EXISTS(SELECT 1 FROM app_replicas r WHERE r.agent_id=a.allocation_id AND r.app=a.app AND r.org_revision_id=a.org_revision_id
 AND r.state='ready' AND r.gateway_path_generation=r.generation)
 AND NOT EXISTS(SELECT 1 FROM app_worker_replacements p WHERE p.replacement_allocation_id=a.allocation_id OR (p.worker_id=a.allocation_id AND p.state='pending'))
 ORDER BY a.created_at,a.allocation_id LIMIT 1 FOR UPDATE OF a SKIP LOCKED`, org, app, revision, worker, requested).Scan(&replacement)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := tx.Exec(ctx, `UPDATE app_worker_replacements SET state='done',done_at=clock_timestamp(),replacement_allocation_id=$2 WHERE replacement_id=$1`, id, replacement); err != nil {
		return false, err
	}
	var receipt WorkerRelease
	if err := drainWorker(ctx, tx, org, app, worker, ReleaseReplace,
		orgActor{kind: "operator", id: "controller"}, &receipt); err != nil {
		return false, err
	}
	return true, tx.Commit(ctx)
}
