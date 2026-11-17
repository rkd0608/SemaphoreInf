package appdir

import (
	"context"
	"time"
)

// Failed starts: a dedicated worker that ended without ever having had a replica, released as
// dead or exited on its own. Repeated
// failed starts usually share one cause (a broken image, enrollment or network path), so each
// revision backs off between replacements and stops after a bound instead of relaunching
// forever. A worker that produces a replica resets the count. A new revision starts afresh.
const (
	maxDeadStarts       = 3
	deadStartBackoffMin = 30 * time.Second
	deadStartBackoffMax = 10 * time.Minute
)

// deadStartBackoff is the wait before the next start after n consecutive dead starts.
func deadStartBackoff(n int) time.Duration {
	if n <= 0 {
		return 0
	}
	wait := deadStartBackoffMin
	for range n - 1 {
		if wait >= deadStartBackoffMax {
			break
		}
		wait *= 2
	}
	return min(wait, deadStartBackoffMax)
}

// failedStartCondition matches a worker that ran and ended without ever having a replica:
// released as dead by the controller, or exited on its own (such as a refused enrollment), seen
// as terminating or terminated with no release reason, since every controller release records one. A
// create concluded absent never ran; provider create failures are counted separately. Workers
// an operator, staleness or idleness released on purpose do not count.
const failedStartCondition = `NOT EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=x.allocation_id)
  AND (x.release_reason='dead' OR (x.release_reason='' AND x.state IN ('terminating','terminated')))`

// deadStarts counts the revision's consecutive failed starts, those created after its newest
// worker that had a replica, and how long ago the latest ended, by database time.
func (a *Allocator) deadStarts(ctx context.Context, revision string) (int, time.Duration, error) {
	var count int
	var since float64
	err := a.cfg.Store.pool.QueryRow(ctx, `
WITH served AS (
  SELECT max(x.created_at) AS at FROM app_allocations x
  WHERE x.cluster=$1 AND x.org_revision_id=$2
    AND EXISTS (SELECT 1 FROM app_replicas r WHERE r.agent_id=x.allocation_id))
SELECT count(*)::int, COALESCE(EXTRACT(EPOCH FROM now()-max(COALESCE(x.released_at, x.updated_at))), 0)::float8
FROM app_allocations x, served
WHERE x.cluster=$1 AND x.org_revision_id=$2 AND `+failedStartCondition+`
  AND (served.at IS NULL OR x.created_at > served.at)`, a.cfg.Cluster, revision).Scan(&count, &since)
	return count, time.Duration(since * float64(time.Second)), err
}

// deferDeadStart reports whether revision must not start a worker this pass, and counts why.
func (a *Allocator) deferDeadStart(ctx context.Context, revision string, report *ScaleReport) (bool, error) {
	count, since, err := a.deadStarts(ctx, revision)
	switch {
	case err != nil:
		return true, err
	case count >= maxDeadStarts:
		report.StartsHalted++
		return true, nil
	case since < deadStartBackoff(count):
		report.StartBackoff++
		return true, nil
	}
	return false, nil
}
