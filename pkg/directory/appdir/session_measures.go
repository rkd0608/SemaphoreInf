package appdir

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// maxMeasureMS bounds one measured duration (a day); anything larger is a clock fault.
const maxMeasureMS = 24 * 60 * 60 * 1000

// RecordTiming keeps the gateway's measurement of one of its own sessions (ADR-107). A partial
// measurement sets only the first output, once; the final one sets everything. Only the gateway
// epoch that holds the session may write it.
func (g *Gateway) RecordTiming(ctx context.Context, lease appcontrol.Lease, t appcontrol.SessionTiming) error {
	s, ok := g.session(lease.SessionID)
	if !ok || s.attachmentEpoch != lease.AttachmentEpoch {
		return ErrFenced
	}
	return g.cfg.Store.recordTiming(ctx, s.member, lease.SessionID, t)
}

func validTiming(t appcontrol.SessionTiming) error {
	for _, v := range []*int{t.FirstOutputMS, t.FirstResponseMS, t.MaxStallMS} {
		if v != nil && (*v < 0 || *v > maxMeasureMS) {
			return fmt.Errorf("%w: measured duration out of range", ErrInvalid)
		}
	}
	if t.Replies < 0 || len(t.ReplyMS) > appcontrol.MaxRecordedReplies || len(t.ReplyMS) > t.Replies {
		return fmt.Errorf("%w: reply count", ErrInvalid)
	}
	for _, v := range t.ReplyMS {
		if v < 0 || v > maxMeasureMS {
			return fmt.Errorf("%w: reply time out of range", ErrInvalid)
		}
	}
	return nil
}

// percentile is the nearest-rank percentile of sorted values (p in 0..100).
func percentile(sorted []int, p int) int {
	if len(sorted) == 0 {
		return 0
	}
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

func (s *Store) recordTiming(ctx context.Context, m Member, sessionID string, t appcontrol.SessionTiming) error {
	if err := validTiming(t); err != nil {
		return err
	}
	return s.inTx(ctx, m, func(tx pgx.Tx) error {
		if !t.Final {
			_, err := tx.Exec(ctx, `
UPDATE app_sessions SET first_output_ms=$4
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND first_output_ms IS NULL AND state<>'ended'`,
				sessionID, m.ID, m.Epoch, t.FirstOutputMS)
			return err
		}
		var p50, p95, worst *int
		var replies []byte
		if len(t.ReplyMS) > 0 {
			sorted := slices.Sorted(slices.Values(t.ReplyMS))
			a, b, c := percentile(sorted, 50), percentile(sorted, 95), sorted[len(sorted)-1]
			p50, p95, worst = &a, &b, &c
			var err error
			if replies, err = json.Marshal(t.ReplyMS); err != nil {
				return err
			}
		}
		_, err := tx.Exec(ctx, `
UPDATE app_sessions SET first_output_ms=COALESCE(first_output_ms, $4), first_response_ms=$5, replies=$6,
  reply_p50_ms=$7, reply_p95_ms=$8, reply_max_ms=$9, max_stall_ms=$10, reply_ms=$11
WHERE session_id=$1 AND gateway_id=$2 AND gateway_epoch=$3 AND state<>'ended'`,
			sessionID, m.ID, m.Epoch, t.FirstOutputMS, t.FirstResponseMS, t.Replies, p50, p95, worst, t.MaxStallMS, replies)
		return err
	})
}
