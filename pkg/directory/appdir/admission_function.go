package appdir

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// SetAdmissionMode selects the opt-in versioned function for organization session grants.
// WebRTC attachments and resident sessions keep Go until separately qualified.
// Call before serving. The default remains Go, including legacy non-grant admissions.
func (s *Store) SetAdmissionMode(mode string) error {
	switch mode {
	case "", "go":
		s.functionAdmission = false
	case "function":
		s.functionAdmission = true
	default:
		return errors.New("appdir: admission must be go or function")
	}
	return nil
}

func (s *Store) admitFunction(ctx context.Context, m Member, tenant, app, spec string, claim *grantClaim, a Admission) (Admission, error) {
	limits := s.admissionTimeouts()
	batch := &pgx.Batch{}
	// statement_timeout must be installed BEFORE the function's query begins. Setting it
	// inside an already executing SELECT does not bound that SELECT. SendBatch runs both
	// statements in one implicit transaction, with no speculative client-side COMMIT.
	batch.Queue("SELECT set_config('lock_timeout',$1,true),set_config('statement_timeout',$2,true)", pgDuration(limits.Lock), pgDuration(limits.Statement))
	resume := ""
	if claim.resident {
		resume = hashKey(claim.resumeGrant)
	}
	var presented *time.Time
	if !claim.presentedAt.IsZero() {
		presented = &claim.presentedAt
	}
	if claim.realtime {
		// Only v2 knows realtime client secrets (migration 0109); ordinary grants keep v1.
		batch.Queue(`SELECT * FROM sema_admit_v2($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,true)`, m.ID, m.Epoch, tenant, app, spec, claim.hash, claim.requestID, a.SessionID, presented, time.Until(claim.queueUntil).Seconds(), claim.resident, resume)
	} else {
		batch.Queue(`SELECT * FROM sema_admit_v1($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, m.ID, m.Epoch, tenant, app, spec, claim.hash, claim.requestID, a.SessionID, presented, time.Until(claim.queueUntil).Seconds(), claim.resident, resume)
	}
	results := s.pool.SendBatch(ctx, batch)
	_, err := results.Exec()
	var outcome string
	var session, replica, endpoint, ingress, ice *string
	var generation *int64
	var duration int
	var prefix, pick, writes float64
	var serverPresented time.Time
	if err == nil {
		err = results.QueryRow().Scan(&outcome, &session, &replica, &endpoint, &generation, &ingress, &ice, &duration, &prefix, &pick, &writes, &serverPresented)
	}
	// Close consumes the transaction's final result, including an ambiguous commit error.
	if closed := results.Close(); err == nil {
		err = closed
	}
	if err != nil {
		if ctx.Err() == nil {
			recovery, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			if s.committedGrantClaim(recovery, m, claim, a) {
				// Re-read this version's persisted duration and replica, never another request's claim.
				var request string
				recovered := s.pool.QueryRow(recovery, `SELECT g.admission_request,g.admission_max_duration_s,r.replica_id,r.endpoint,r.generation,COALESCE(r.ingress_identity,''),COALESCE(r.ice_address,'') FROM app_session_grants g JOIN app_sessions se ON se.session_id=g.session_id JOIN app_replicas r ON r.replica_id=se.replica_id WHERE g.token_hash=$1 AND se.session_id=$2`, claim.hash, a.SessionID).Scan(&request, &duration, &a.ReplicaID, &a.Endpoint, &a.Generation, &a.IngressIdentity, &a.ICEAddress)
				if recovered == nil && request == claim.requestID {
					claim.maxDuration = time.Duration(duration) * time.Second
					return a, nil
				}
			}
		}
		return Admission{}, classifyAdmissionError(ctx, err)
	}
	claim.presentedAt = serverPresented
	appcontrol.RecordAdmissionFunctionStages(ctx, time.Duration(prefix*float64(time.Millisecond)), time.Duration(pick*float64(time.Millisecond)), time.Duration(writes*float64(time.Millisecond)))
	switch outcome {
	case "admitted":
		if session == nil || replica == nil || endpoint == nil || generation == nil || ingress == nil || ice == nil || duration < 1 {
			return Admission{}, errors.New("appdir: invalid admission function response")
		}
		a.SessionID, a.ReplicaID, a.Endpoint, a.Generation, a.IngressIdentity, a.ICEAddress = *session, *replica, *endpoint, *generation, *ingress, *ice
		claim.maxDuration = time.Duration(duration) * time.Second
		return a, nil
	case "fenced":
		return Admission{}, ErrFenced
	case "unavailable":
		return Admission{}, errAppUnavailable
	case "revision_changed":
		return Admission{}, errRevisionChanged
	case "paused":
		return Admission{}, appcontrol.ErrAppPaused
	case "suspended":
		return Admission{}, appcontrol.ErrAppSuspended
	case "grant_invalid":
		return Admission{}, appcontrol.ErrSessionGrant
	case "wait_capacity":
		return Admission{}, ErrNoCapacity
	case "wait_quota":
		return Admission{}, appcontrol.ErrSessionQuota
	case "queue_full":
		return Admission{}, appcontrol.ErrQueueFull
	case "replicas_busy":
		return Admission{}, errReplicasBusy
	default:
		return Admission{}, fmt.Errorf("appdir: unknown admission function outcome %q", outcome)
	}
}
