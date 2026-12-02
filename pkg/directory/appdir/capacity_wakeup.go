package appdir

import (
	"context"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// One local head owns retries for an app. Later waiters retain their place and
// deadlines without issuing independent admission transactions (Plan 25 D4).
type capacityQueue struct {
	entries    []*capacityWaiter
	wake       chan struct{}
	outlookMu  sync.Mutex
	outlook    AdmissionOutlook
	outlookErr error
	checked    time.Time
	refreshed  time.Time
}
type capacityWaiter struct {
	app   string
	queue *capacityQueue
	turn  chan struct{}
	id    string
	until time.Time
	ctx   context.Context
	epoch int64
}

func (g *Gateway) joinCapacityQueue(app string) *capacityWaiter {
	g.capacityMu.Lock()
	defer g.capacityMu.Unlock()
	if g.capacityQueues == nil {
		g.capacityQueues = make(map[string]*capacityQueue)
	}
	q := g.capacityQueues[app]
	if q == nil {
		q = &capacityQueue{wake: make(chan struct{}, 1)}
		g.capacityQueues[app] = q
	}
	e := &capacityWaiter{app: app, queue: q, turn: make(chan struct{})}
	q.entries = append(q.entries, e)
	if len(q.entries) == 1 {
		close(e.turn)
	}
	return e
}
func (g *Gateway) leaveCapacityQueue(e *capacityWaiter) {
	if e == nil {
		return
	}
	g.capacityMu.Lock()
	defer g.capacityMu.Unlock()
	q := e.queue
	for i, candidate := range q.entries {
		if candidate == e {
			q.entries = append(q.entries[:i], q.entries[i+1:]...)
			if len(q.entries) == 0 {
				delete(g.capacityQueues, e.app)
			} else if i == 0 {
				close(q.entries[0].turn)
			}
			return
		}
	}
}
func (g *Gateway) wakeCapacity(app string) {
	g.capacityMu.Lock()
	defer g.capacityMu.Unlock()
	for name, q := range g.capacityQueues {
		if app == "" || name == app {
			select {
			case q.wake <- struct{}{}:
			default:
			}
		}
	}
}
func (w *admissionWait) sharedOutlook(ctx context.Context) (AdmissionOutlook, error) {
	if w.capacity == nil {
		return w.g.cfg.Store.AdmissionOutlook(ctx, w.app)
	}
	q := w.capacity.queue
	q.outlookMu.Lock()
	defer q.outlookMu.Unlock()
	if time.Since(q.checked) < outlookEvery {
		return q.outlook, q.outlookErr
	}
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := w.g.cfg.Store.AdmissionOutlook(call, w.app)
	q.outlook, q.outlookErr, q.checked = out, err, time.Now()
	return out, err
}
func (w *admissionWait) ensureCapacityQueue(ctx context.Context) {
	if w.capacity == nil {
		w.capacity = w.g.joinCapacityQueue(w.app)
		member, _ := w.g.current()
		w.g.capacityMu.Lock()
		w.capacity.id, w.capacity.ctx, w.capacity.epoch = w.durableID, ctx, member.Epoch
		for _, bound := range []time.Time{w.deadline, w.ceiling} {
			if !bound.IsZero() && (w.capacity.until.IsZero() || bound.Before(w.capacity.until)) {
				w.capacity.until = bound
			}
		}
		if bound, ok := ctx.Deadline(); ok && (w.capacity.until.IsZero() || bound.Before(w.capacity.until)) {
			w.capacity.until = bound
		}
		w.g.capacityMu.Unlock()
	}
	w.g.capacityMu.Lock()
	w.capacity.id = w.durableID
	w.g.capacityMu.Unlock()
}

// Refresh active requests in one statement, rather than one full admission per
// waiter. A fenced epoch cannot extend demand, and canceled requests are omitted.
func (w *admissionWait) refreshCapacityQueue(ctx context.Context) {
	q := w.capacity.queue
	if time.Since(q.refreshed) < admissionWaiterWindow/3 {
		return
	}
	member, ok := w.g.current()
	if !ok {
		return
	}
	ids := []string{}
	until := []time.Time{}
	now := time.Now()
	w.g.capacityMu.Lock()
	for _, e := range q.entries {
		if e.id != "" && e.ctx != nil && e.ctx.Err() == nil {
			end := now.Add(admissionWaiterWindow)
			if !e.until.IsZero() {
				end = minTime(end, e.until)
			}
			if end.After(now) {
				ids = append(ids, e.id)
				until = append(until, end)
			}
		}
	}
	w.g.capacityMu.Unlock()
	call, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, err := w.g.cfg.Store.pool.Exec(call, `UPDATE app_waiters w SET expires_at=v.until
FROM unnest($1::text[],$2::timestamptz[]) AS v(id,until)
WHERE w.waiter_id=v.id AND w.gateway_id=$3 AND EXISTS (
 SELECT 1 FROM app_members WHERE member_id=$3 AND epoch=$4 AND expires_at>clock_timestamp())`, ids, until, member.ID, member.Epoch)
	if err == nil {
		q.refreshed = now
	}
}
func (w *admissionWait) capacityEpochChanged() bool {
	member, ok := w.g.current()
	if ok && member.Epoch != w.capacity.epoch {
		w.capacity.epoch = member.Epoch
		return true
	}
	return false
}
func (w *admissionWait) pauseCapacity(ctx context.Context, quota bool) error {
	w.ensureCapacityQueue(ctx)
	e := w.capacity
	// Non-head waiters only evaluate deadlines and the shared outlook. They never
	// race the head for a single capacity notification or a database admission.
	for {
		if w.capacityEpochChanged() {
			return nil
		}
		if err := w.expired(); err != nil {
			return err
		}
		select {
		case <-e.turn:
			goto head
		default:
		}
		timer := time.NewTimer(w.capacityDelay(500 * time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-e.turn:
			timer.Stop()
			goto head
		case <-timer.C:
		}
		if !quota {
			if err := w.observe(ctx); err != nil {
				return err
			}
		}
	}
head:
	for {
		if w.capacityEpochChanged() {
			return nil
		}
		w.refreshCapacityQueue(ctx)
		if err := w.expired(); err != nil {
			return err
		}
		if !quota {
			call, cancel := context.WithTimeout(ctx, 2*time.Second)
			var free bool
			err := w.g.cfg.Store.pool.QueryRow(call, `SELECT EXISTS (SELECT 1 FROM app_replicas r JOIN app_registry a ON a.app=r.app AND a.spec_sha256=r.spec_sha256 AND a.state='active' JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch AND ag.expires_at>clock_timestamp() LEFT JOIN app_org_revision_state v ON v.app=a.app AND v.org_id=a.tenant_id WHERE r.app=$1 AND r.state='ready' AND r.held<r.capacity AND `+replicaAdmittable+` AND `+replicaIngressReady+` AND (v.app IS NULL OR r.org_revision_id=v.active_revision_id))`, w.app).Scan(&free)
			cancel()
			if err == nil && free {
				return nil
			}
		}
		timer := time.NewTimer(w.capacityDelay(time.Second + time.Duration(rand.IntN(1000))*time.Millisecond))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-e.queue.wake:
			timer.Stop()
		case <-timer.C:
		}
		if quota {
			return w.expired()
		}
		if err := w.observe(ctx); err != nil {
			return err
		}
	}
}
func (w *admissionWait) capacityDelay(fallback time.Duration) time.Duration {
	for _, bound := range []time.Time{w.deadline, w.ceiling} {
		if !bound.IsZero() {
			fallback = min(fallback, max(time.Until(bound), time.Millisecond))
		}
	}
	return fallback
}

// LISTEN owns a direct connection built from the liveness configuration. It
// never occupies an admission or renewal pool slot. A disconnect wakes all
// heads after reconnect; slow per-app safety checks cover missed notifications.
func (g *Gateway) capacityListen(ctx context.Context) {
	for ctx.Err() == nil {
		call, cancel := context.WithTimeout(ctx, 5*time.Second)
		config := g.cfg.Store.renewalPool().Config().ConnConfig.Copy()
		config.RuntimeParams["application_name"] = "sema-capacity-listener:" + g.cfg.ID
		conn, err := pgx.ConnectConfig(call, config)
		if err == nil {
			_, err = conn.Exec(call, "LISTEN app_capacity")
		}
		cancel()
		if err == nil {
			g.capacityListening.Store(true)
			g.wakeCapacity("")
			for ctx.Err() == nil {
				n, e := conn.WaitForNotification(ctx)
				if e != nil {
					break
				}
				g.wakeCapacity(n.Payload)
			}
		}
		g.capacityListening.Store(false)
		if conn != nil {
			closeCtx, stop := context.WithTimeout(context.Background(), time.Second)
			_ = conn.Close(closeCtx)
			stop()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Second):
		}
	}
}
