package gateway

import (
	"context"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

// HandleResume authorizes, CAS-bumps preserving runner identity, rebinds, then replays output.
func (h *Hub) HandleResume(ctx context.Context, id string, sink ClientSink, req *sessionpb.ResumeRequest) {
	if req.GetSessionId() != id || h.cfg.AuthorizeResume == nil || (h.cfg.RebindRunner == nil && h.cfg.ManagedResume == nil) {
		_ = h.send(ctx, sink, takenOver(id, "resume unavailable or unauthorized"))
		return
	}
	if err := h.cfg.AuthorizeResume(ctx, id, req.GetResumeToken()); err != nil {
		_ = h.send(ctx, sink, takenOver(id, "resume unauthorized"))
		return
	}
	if !h.allowTenantResume(ctx, id) {
		_ = h.send(ctx, sink, takenOver(id, "tenant resume rate limited"))
		return
	}
	st := h.stateFor(id)
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.sourceFailed {
		_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED, "runner stream gap; resident resume unavailable"))
		return
	}
	now := time.Now()
	recent := st.resumeTimes[:0]
	for _, t := range st.resumeTimes {
		if now.Sub(t) < time.Minute {
			recent = append(recent, t)
		}
	}
	st.resumeTimes = recent
	if len(recent) >= 10 {
		_ = h.send(ctx, sink, takenOver(id, "resume rate limited"))
		return
	}
	st.resumeTimes = append(st.resumeTimes, now)
	ack := req.GetLastAckedSeq()
	if ack < st.replayFloor || ack > st.stamp.seq.Load() {
		_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_STATE_UNRECOVERABLE, "replay cursor unavailable; no silent gap"))
		return
	}
	cur, err := h.ledger.Current(ctx, id)
	if err != nil {
		_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED, err.Error()))
		return
	}
	if cur.ExpiredAt(now) {
		_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_STATE_UNRECOVERABLE, "runner lease expired; recovery requires placement"))
		return
	}
	var next directory.Epoch
	if h.cfg.ManagedResume != nil {
		next, err = h.cfg.ManagedResume(ctx, id, cur)
		if healthy, ok := st.link.(interface{ Err() error }); ok && healthy.Err() != nil {
			err = healthy.Err()
		}

		if err != nil {
			st.sink = nil
			_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED, "managed resume handoff incomplete; retry resume or close"))
			return
		}
	} else {
		next, err = h.ledger.TryBump(ctx, id, cur.Epoch, directory.ReasonClientResume, cur.OwnerAgent, cur.OwnerRunner, now)
		if err != nil {
			_ = h.send(ctx, sink, takenOver(id, "resume lost ownership race"))
			return
		}
		if err = h.cfg.RebindRunner(ctx, next); err != nil {
			st.epoch = next.Epoch
			st.sink = nil
			_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_STATE_UNRECOVERABLE, err.Error()))
			return
		}
	}
	if next.SessionID != id || next.OwnerRunner != cur.OwnerRunner || next.OwnerAgent != cur.OwnerAgent || next.Epoch < cur.Epoch || next.ExpiredAt(time.Now()) {
		st.sink = nil
		_ = h.send(ctx, sink, stateLost(id, sessionpb.StateLossReason_STATE_LOSS_REASON_STATE_UNRECOVERABLE, "invalid resume authority"))
		return
	}
	st.epoch = next.Epoch
	previous := st.sink
	st.sink = sink
	if previous != nil && previous != sink {
		_ = h.send(ctx, previous, takenOver(id, "another client resumed the session"))
	}
	accepted := &sessionpb.Envelope{
		SessionId: id, LeaseEpoch: next.Epoch, Kind: EventResumed,
		PlatformEvent: &sessionpb.Envelope_ResumeAccepted{ResumeAccepted: &sessionpb.ResumeAccepted{
			LeaseEpoch: next.Epoch, ResumeFromSeq: ack + 1, SessionClockBaseNs: st.stamp.lastc.Load(),
		}},
	}
	if err := h.send(ctx, sink, accepted); err != nil {
		st.sink = nil
		return
	}
	cancelledAudio := false
	for _, old := range st.replay {
		if old.Kind == "response.output_audio.delta" {
			cancelledAudio = true
		}
		if old.Seq <= ack {
			continue
		}
		// Redelivery retains seq and clock, with the newly confirmed ownership identity.
		replay := proto.Clone(old).(*sessionpb.Envelope)
		replay.LeaseEpoch = next.Epoch
		if old.Kind == "response.output_audio.delta" {
			replay.Kind = "response.done"
			replay.PayloadJson = []byte(`{"status":"cancelled","reason":"resume_unplayed_output"}`)
		}
		if err := h.send(ctx, sink, replay); err != nil {
			st.sink = nil
			return
		}
	}
	if cancelledAudio {
		seq, clock := st.stamp.mint()
		_ = h.send(ctx, sink, &sessionpb.Envelope{
			SessionId: id, LeaseEpoch: next.Epoch,
			Kind: "response.done", Seq: seq, SessionClockNs: clock,
			PayloadJson: []byte(`{"status":"cancelled","reason":"resume_unplayed_output"}`),
		})
	}
}

func stateLost(id string, reason sessionpb.StateLossReason, detail string) *sessionpb.Envelope {
	return &sessionpb.Envelope{SessionId: id, Kind: EventStateLost, PlatformEvent: &sessionpb.Envelope_StateLost{StateLost: &sessionpb.StateLost{Reason: reason, Detail: detail}}}
}

func takenOver(id, detail string) *sessionpb.Envelope {
	return &sessionpb.Envelope{SessionId: id, Kind: EventTakenOver, PlatformEvent: &sessionpb.Envelope_SessionTakenOver{SessionTakenOver: &sessionpb.SessionTakenOver{Detail: detail}}}
}
