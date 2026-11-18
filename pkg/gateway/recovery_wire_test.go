package gateway

import (
	"encoding/json"
	"testing"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func TestRecoveryWireUsesBoundSessionAndTypedAcknowledgments(t *testing.T) {
	env, lane, err := ParseClientFrame("bound", []byte(`{"type":"session.resume","session_id":"forged","lease_epoch":999,"resume_token":"token","last_acked_seq":42}`))
	if err != nil {
		t.Fatal(err)
	}
	if lane != LaneControlAck || env.SessionId != "bound" || env.LeaseEpoch != 0 || env.GetResumeRequest().SessionId != "bound" || env.GetResumeRequest().LastAckedSeq != 42 {
		t.Fatal("client supplied authority escaped the wire boundary", env)
	}
	ack, ackLane, err := ParseClientFrame("bound", []byte(`{"type":"playback.ack","session_id":"forged","chunk_start_seq":11,"chunk_end_seq":13,"played_through_clock_ns":300}`))
	if err != nil {
		t.Fatal(err)
	}
	if ackLane != LaneControlAck || ack.SessionId != "bound" || ack.GetPlaybackAck().ChunkStartSeq != 11 || ack.GetPlaybackAck().ChunkEndSeq != 13 || ack.GetPlaybackAck().PlayedThroughClockNs != 300 {
		t.Fatal("lost playback frontier", ack)
	}
	if _, err := EmitClientJSON(ack); err == nil {
		t.Fatal("client acknowledgment echoed as platform authority")
	}
	for _, bad := range []string{``, `broken`, `{}`, `{"type":"session.resume","last_acked_seq":-1}`, `{"type":"playback.ack","chunk_end_seq":"13"}`} {
		if _, _, err := ParseClientFrame("bound", []byte(bad)); err == nil {
			t.Fatalf("malformed recovery message accepted: %s", bad)
		}
	}
}

func TestRecoveryWireReportsHonestLossReasons(t *testing.T) {
	reasons := map[sessionpb.StateLossReason]string{
		sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED:             "unspecified",
		sessionpb.StateLossReason_STATE_LOSS_REASON_STATE_UNRECOVERABLE:     "state_unrecoverable",
		sessionpb.StateLossReason_STATE_LOSS_REASON_REGION_LOST:             "region_lost",
		sessionpb.StateLossReason_STATE_LOSS_REASON_CHECKPOINT_CORRUPT:      "checkpoint_corrupt",
		sessionpb.StateLossReason_STATE_LOSS_REASON_SCHEMA_MIGRATION_FAILED: "schema_migration_failed",
		sessionpb.StateLossReason_STATE_LOSS_REASON_ENGINE_EVICTED:          "engine_evicted",
	}
	for reason, name := range reasons {
		wire, err := EmitClientJSON(&sessionpb.Envelope{PlatformEvent: &sessionpb.Envelope_StateLost{StateLost: &sessionpb.StateLost{Reason: reason, Detail: "no verified snapshot"}}})
		if err != nil {
			t.Fatal(err)
		}
		var decoded map[string]string
		if err := json.Unmarshal(wire, &decoded); err != nil {
			t.Fatal(err)
		}
		if decoded["type"] != "session.state_lost" || decoded["reason"] != name || decoded["detail"] != "no verified snapshot" {
			t.Fatal("lost recovery reason", decoded)
		}
	}
}
