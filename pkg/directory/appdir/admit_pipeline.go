package appdir

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Plan 24 A4: admission runs the same statements, in the same order and with the same locks,
// as when each was sent alone. Independent statements now travel as pipelined batches, so a
// warm granted admission is a handful of round trips instead of one per statement. Each
// statement in a batch still executes separately on the server (its own READ COMMITTED
// snapshot, taken after the locks before it). That matters for the held-session count, which
// must see sessions committed by a concurrent admitter it waited for on the limits lock.
// The replica pick stays a statement of its own: it takes a SKIP LOCKED row lock, which must
// never be taken speculatively.

const (
	// FOR KEY SHARE, not FOR SHARE (plan 25 D3, 2026-11-29): it still blocks a rejoin, which
	// locks the row FOR UPDATE, but not lease renewal, a non-key UPDATE that only extends the
	// lease. With FOR SHARE, a steady stream of admissions starved renewal on the row lock.
	sqlMemberLive = `
SELECT epoch=$2 AND expires_at > now() FROM app_members WHERE member_id=$1 FOR KEY SHARE`
	sqlOrgShare = "SELECT org_id FROM app_organizations WHERE org_id=$1 FOR SHARE"
	sqlRegistry = `
SELECT spec_sha256 FROM app_registry WHERE app=$1 AND tenant_id=$2 AND state='active' FOR SHARE`
	sqlRevisionState = `
SELECT active_revision_id,admission_mode FROM app_org_revision_state WHERE org_id=$1 AND app=$2`
	// The issuer share lock serializes redemption with revocation. The second column marks a
	// catalog session: a realtime grant paid by an org other than the app's owner.
	sqlLockGrant = `
SELECT g.max_duration_s, COALESCE(g.payer_org_id<>g.org_id,false)
FROM app_session_grants g JOIN app_org_service_keys k ON ` + grantIssuerJoinSQL5 + `
WHERE g.token_hash=$1 AND g.org_id=$2 AND g.app=$3 AND g.audience='app-websocket'
  AND g.session_id IS NULL AND g.expires_at>$4
  AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
FOR UPDATE OF g FOR SHARE OF k`
	// Duration caps, read under the organization share lock. Quota rows are locked in
	// org-then-app order before the holds are counted, so competing admissions are visible.
	sqlGrantLimits = `
WITH quota AS MATERIALIZED (
    SELECT app,max_held FROM app_org_session_limits WHERE org_id=$1 AND app IN ('',$2)
      AND max_held IS NOT NULL ORDER BY app FOR UPDATE
)
SELECT COALESCE((SELECT max_held FROM quota WHERE app=''),0),
       COALESCE((SELECT max_held FROM quota WHERE app=$2),0),
       COALESCE((SELECT min(max_duration_s) FROM app_org_session_limits WHERE org_id=$1 AND app IN ('',$2)),86400)`
	// Counted only when a limit exists, as before; it is a separate statement so its snapshot
	// follows the limits lock above.
	sqlGrantHeld = `
SELECT count(*),count(*) FILTER (WHERE app=$2) FROM app_sessions
WHERE tenant_id=$1 AND state<>'ended'
  AND EXISTS (SELECT 1 FROM app_org_session_limits WHERE org_id=$1 AND app IN ('',$2) AND max_held IS NOT NULL)`
	// Live waiters for app that arrived before this grant's own waiter, or before now when the
	// grant is not yet waiting.
	sqlOlderWaiters = `
SELECT count(*) FROM app_waiters w
WHERE w.app=$1 AND w.expires_at>clock_timestamp() AND w.grant_hash IS NOT NULL AND w.grant_hash<>$2
  AND w.created_at < COALESCE((SELECT created_at FROM app_waiters WHERE grant_hash=$2 AND expires_at>clock_timestamp()),
                              clock_timestamp())`
	sqlHoldReplica   = `UPDATE app_replicas SET held = held + 1, updated_at=now() WHERE replica_id=$1`
	sqlInsertSession = `
INSERT INTO app_sessions (session_id, tenant_id, app, replica_id, generation, gateway_id, gateway_epoch, state, admitted_at, upstream_touched, attachment_epoch, resume_hash)
VALUES ($1,$2,$3,$4,$5,$6,$7,'admitted',clock_timestamp(),false,CASE WHEN $8<>'' THEN 1 END,NULLIF($8,''))`
	sqlGrantMembersLive = `
SELECT gateway.expires_at>clock_timestamp() AND agent.expires_at>clock_timestamp()
FROM app_members gateway, app_replicas r JOIN app_members agent ON agent.member_id=r.agent_id AND agent.epoch=r.agent_epoch
WHERE gateway.member_id=$1 AND gateway.epoch=$2 AND r.replica_id=$3`
	sqlConsumeGrant = `
UPDATE app_session_grants g SET session_id=$2
FROM app_org_service_keys k
WHERE g.token_hash=$1 AND g.session_id IS NULL AND g.expires_at>$3
  AND k.key_id=` + grantIssuerKey4 + ` AND k.expires_at>clock_timestamp() AND k.revoked_at IS NULL`
	sqlSessionRevision = `
UPDATE app_sessions s SET org_revision_id=$2, allocation_id=(
    SELECT al.allocation_id FROM app_allocations al JOIN app_replicas r ON r.agent_id=al.allocation_id
    WHERE r.replica_id=s.replica_id AND al.app=s.app AND al.spec_sha256=r.spec_sha256 AND al.state='running'
)
WHERE s.session_id=$1`
	sqlDeleteGrantWaiter = "DELETE FROM app_waiters WHERE grant_hash=$1"
)

// admitPrefix is what the pre-pick statements decided.
type admitPrefix struct {
	revision string
	filter   string
	args     []any
	// quota: the organization's session limit is reached.
	quota bool
	// waitersAhead: live grant waiters for the app that arrived first.
	waitersAhead int
	// quotaRoom: sessions the organization's limits still allow, or -1 with no limit.
	quotaRoom int
}

// readBatch runs read over a sent batch and always closes it, keeping the first error.
func readBatch(ctx context.Context, tx pgx.Tx, b *pgx.Batch, read func(pgx.BatchResults) error) error {
	br := tx.SendBatch(ctx, b)
	err := read(br)
	if cerr := br.Close(); err == nil {
		err = cerr
	}
	return err
}

// runAdmitPrefix fences the gateway and runs every check before the replica pick in one
// round trip: the member lease, the organization share lock, the registry and revision state,
// the grant lock, the session limits, the held count and the waiter line.
func runAdmitPrefix(ctx context.Context, tx pgx.Tx, m Member, tenant, app, specSHA256 string, registry, orgApp bool, claim *grantClaim, limits AdmissionTimeouts) (admitPrefix, error) {
	p := admitPrefix{args: []any{app, specSHA256}}
	b := &pgx.Batch{}
	// Plan 25 D2: the transaction's own time limits, in the same round trip as the fence.
	b.Queue("SELECT set_config('lock_timeout',$1,true),set_config('statement_timeout',$2,true)", pgDuration(limits.Lock), pgDuration(limits.Statement))
	b.Queue(sqlMemberLive, m.ID, m.Epoch)
	if claim != nil {
		// Serialize session policy updates and issuer revocation with grant admission.
		b.Queue(sqlOrgShare, tenant)
	}
	if registry {
		b.Queue(sqlRegistry, app, tenant)
		if orgApp {
			b.Queue(sqlRevisionState, tenant, app)
		}
	}
	if claim != nil {
		b.Queue(sqlLockGrant, claim.hash, tenant, app, claim.presentedAt, claim.realtime)
		b.Queue(sqlGrantLimits, tenant, app)
		b.Queue(sqlGrantHeld, tenant, app)
		b.Queue(sqlOlderWaiters, app, claim.hash)
	}
	err := readBatch(ctx, tx, b, func(br pgx.BatchResults) error {
		if _, err := br.Exec(); err != nil {
			return err
		}
		var ok bool
		err := br.QueryRow().Scan(&ok)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !ok) {
			return ErrFenced
		}
		if err != nil {
			return err
		}
		if claim != nil {
			var id string
			if err := scanRequired(br, appcontrol.ErrSessionGrant, &id); err != nil {
				return err
			}
		}
		if registry {
			if err := p.readRegistry(br, specSHA256, orgApp); err != nil {
				return err
			}
		}
		if claim != nil && claim.resident {
			p.filter += " AND r.ingress_identity IS NOT NULL"
		}
		if claim != nil {
			return p.readGrant(br, claim)
		}
		return nil
	})
	return p, err
}

func scanRequired(br pgx.BatchResults, missing error, dest ...any) error {
	err := br.QueryRow().Scan(dest...)
	if errors.Is(err, pgx.ErrNoRows) {
		return missing
	}
	return err
}

func (p *admitPrefix) readRegistry(br pgx.BatchResults, specSHA256 string, orgApp bool) error {
	var digest string
	if err := scanRequired(br, errAppUnavailable, &digest); err != nil {
		return err
	}
	if orgApp {
		var mode string
		if err := scanRequired(br, errAppUnavailable, &p.revision, &mode); err != nil {
			return err
		}
		switch mode {
		case "paused":
			return appcontrol.ErrAppPaused
		case "suspended":
			return appcontrol.ErrAppSuspended
		}
		// A replica behind a mutual TLS ingress is admittable only after a gateway has
		// probed its health path through that route at the current generation.
		p.filter = " AND r.org_revision_id=$3 AND " + replicaIngressReady
		p.args = append(p.args, p.revision)
	}
	if digest != specSHA256 {
		return errRevisionChanged
	}
	return nil
}

func (p *admitPrefix) readGrant(br pgx.BatchResults, claim *grantClaim) error {
	var seconds int
	var catalog bool
	if err := scanRequired(br, appcontrol.ErrSessionGrant, &seconds, &catalog); err != nil {
		return err
	}
	claim.maxDuration = time.Duration(seconds) * time.Second
	var orgLimit, appLimit, duration, orgHeld, appHeld int
	if err := br.QueryRow().Scan(&orgLimit, &appLimit, &duration); err != nil {
		return err
	}
	if err := br.QueryRow().Scan(&orgHeld, &appHeld); err != nil {
		return err
	}
	if catalog {
		// A catalog session is capped per payer (SessionBilling) and by the replicas, not by
		// the owner org's own session and duration limits.
		orgLimit, appLimit = 0, 0
	} else {
		claim.maxDuration = min(claim.maxDuration, time.Duration(duration)*time.Second)
	}
	p.quota = (orgLimit > 0 && orgHeld >= orgLimit) || (appLimit > 0 && appHeld >= appLimit)
	p.quotaRoom = quotaRoom(orgLimit, orgHeld, appLimit, appHeld)
	return br.QueryRow().Scan(&p.waitersAhead)
}

// quotaRoom is how many more sessions the organization and app limits allow (a limit of 0 is
// no limit), or -1 when neither is set.
func quotaRoom(orgLimit, orgHeld, appLimit, appHeld int) int {
	room := -1
	for _, l := range [][2]int{{orgLimit, orgHeld}, {appLimit, appHeld}} {
		if l[0] <= 0 {
			continue
		}
		if left := max(l[0]-l[1], 0); room < 0 || left < room {
			room = left
		}
	}
	return room
}

// sqlFreeSlots counts unheld slots on admittable replicas, without locks. The filter and
// arguments are the replica pick's own, so it counts exactly what the pick could take.
const sqlFreeSlots = `
SELECT COALESCE(sum(r.capacity - r.held),0)
FROM app_replicas r
JOIN app_members ag ON ag.member_id = r.agent_id AND ag.epoch = r.agent_epoch AND ag.expires_at > clock_timestamp()
WHERE r.app=$1 AND r.spec_sha256=$2 AND r.state='ready' AND r.held < r.capacity AND ` + replicaAdmittable

// behindWaiters decides first come, first served (plan 25 D0): a new arrival waits behind
// older waiters only while admission is scarce, that is, when the places left do not exceed the
// waiters ahead. With more places than waiters, every waiter can still be served, so taking one
// does not overtake anybody. The places left are the free slots, and also the organization's
// quota room: with two free slots but room for one more session, the one place belongs to the
// oldest waiter (M2, 2026-11-29). byQuota says the quota, not capacity, is what is scarce, so
// the wait is not counted as demand for workers.
func (p *admitPrefix) behindWaiters(ctx context.Context, tx pgx.Tx) (behind, byQuota bool, err error) {
	if p.waitersAhead == 0 {
		return false, false, nil
	}
	if p.quotaRoom >= 0 && p.quotaRoom <= p.waitersAhead {
		return true, true, nil
	}
	var free int
	if err := tx.QueryRow(ctx, sqlFreeSlots+p.filter, p.args...).Scan(&free); err != nil {
		return false, false, err
	}
	return free <= p.waitersAhead, false, nil
}

// replicaPickLockTimeout bounds the waiting pick: an admitter holds a replica row only from
// its pick to its commit, a few milliseconds.
const replicaPickLockTimeout = "200ms"

// errReplicasBusy: every free slot's replica row stayed locked past replicaPickLockTimeout.
// Capacity exists, so the gateway retries soon instead of queueing a waiter.
var errReplicasBusy = errors.New("appdir: admittable replicas are busy")

// pickWaiting is the fallback when the SKIP LOCKED pick found no row (plan 25 D0). A locked
// candidate is being admitted to, not full: this pick waits for its lock (bounded), and
// PostgreSQL then re-checks held < capacity on the committed row, moving on to the next
// candidate if it filled up. With no free slot at all it returns no row at once. The agent
// member keeps SKIP LOCKED, as in the first pick.
func pickWaiting(ctx context.Context, tx pgx.Tx, a *Admission, restoreLock time.Duration, ingressColumn, filter, lock string, args ...any) error {
	b := &pgx.Batch{}
	b.Queue("SELECT set_config('lock_timeout',$1,true)", replicaPickLockTimeout)
	b.Queue(sqlPickReplica(ingressColumn, filter, lock), args...)
	// Back to the admission's own lock limit (plan 25 D2), not to none.
	b.Queue("SELECT set_config('lock_timeout',$1,true)", pgDuration(restoreLock))
	err := readBatch(ctx, tx, b, func(br pgx.BatchResults) error {
		if _, err := br.Exec(); err != nil {
			return err
		}
		if err := br.QueryRow().Scan(&a.ReplicaID, &a.Endpoint, &a.Generation, &a.IngressIdentity, &a.ICEAddress); err != nil {
			return err
		}
		_, err := br.Exec()
		return err
	})
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "55P03" { // lock_not_available
		return errReplicasBusy
	}
	return err
}

// runAdmitWrites holds the picked replica's slot and records the session, and for a grant
// consumes it, in one round trip.
func runAdmitWrites(ctx context.Context, tx pgx.Tx, m Member, claim *grantClaim, a Admission, tenant, app, revision string) error {
	var resumeHash string
	if claim != nil && claim.resident {
		resumeHash = hashKey(claim.resumeGrant)
	}
	b := &pgx.Batch{}
	b.Queue(sqlHoldReplica, a.ReplicaID)
	b.Queue(sqlInsertSession, a.SessionID, tenant, app, a.ReplicaID, a.Generation, m.ID, m.Epoch, resumeHash)
	if claim != nil {
		b.Queue(sqlGrantMembersLive, m.ID, m.Epoch, a.ReplicaID)
		b.Queue(sqlConsumeGrant, claim.hash, a.SessionID, claim.presentedAt, claim.realtime)
		b.Queue(sqlSessionRevision, a.SessionID, revision)
		b.Queue(sqlDeleteGrantWaiter, claim.hash)
	}
	return readBatch(ctx, tx, b, func(br pgx.BatchResults) error {
		for range 2 {
			if _, err := br.Exec(); err != nil {
				return err
			}
		}
		if claim == nil {
			return nil
		}
		var live bool
		err := br.QueryRow().Scan(&live)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !live) {
			return ErrFenced
		}
		if err != nil {
			return err
		}
		tag, err := br.Exec()
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return appcontrol.ErrSessionGrant
		}
		for range 2 {
			if _, err := br.Exec(); err != nil {
				return err
			}
		}
		return nil
	})
}
