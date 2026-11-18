package gateway

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

// Client-facing event vocabulary (ADR-013 §1: OpenAI-Realtime-aligned; platform extensions
// use the typed kinds — NO third vocabulary is invented client-side). The protobuf file is
// the source of truth; the JSON mapping table is merge-gate evidence and MUST stay in
// lock-step with the decode/encode functions in this file.
const (
	// Inbound (client → platform).
	EventClientResume  = "session.resume"            // OpenAI has no resume verb; minimal platform extension (JOURNAL AMB-1).
	EventPlaybackAck   = "playback.ack"              // client→gateway→runner, ADR-011 ledger bind.
	EventAudioAppend   = "input_audio_buffer.append" // canonical opaque chunk (mapping example).
	EventHeartbeatPing = "ping"                      // keepalive class — drop first under pressure.
	// Outbound (platform → client).
	EventResumed   = "session.resumed"    // ResumeAccepted{lease_epoch,resume_from_seq,session_clock_base_ns}
	EventStateLost = "session.state_lost" // StateLost{reason,detail} — reason strings per plan 02 §6.
	EventTakenOver = "session.taken_over" // SessionTakenOver{detail} — CH-29 last-resume-wins.
)

const heartbeatSuffix = ".heartbeat" // keepalive media kinds: "<name>.heartbeat"

// headJSON is the minimal carve every inbound frame is decoded into first: one small struct;
// the raw bytes stay the opaque payload — the hot path does ONE head scan (plan 05 §6).
type headJSON struct {
	Type string `json:"type"`
}

// resumeTail is the vendor tail of session.resume.
type resumeTail struct {
	ResumeToken  string `json:"resume_token"`
	LastAckedSeq uint64 `json:"last_acked_seq"`
}

// playbackTail is the vendor tail of playback.ack; the ledger keys
// (chunk_start_seq, chunk_end_seq, played_through_clock_ns) — ADR-011.
type playbackTail struct {
	ChunkStartSeq        uint64 `json:"chunk_start_seq"`
	ChunkEndSeq          uint64 `json:"chunk_end_seq"`
	PlayedThroughClockNs uint64 `json:"played_through_clock_ns"`
}

// ParseClientFrame converts one raw client JSON frame into its typed Envelope form per the
// mapping table. Opaque (media/text) events keep their FULL bytes as payload_json (ADR-013
// §3: "client chunk bytes stay opaque"); typed platform verbs decode into the oneof. The
// lane is the inbound drop class (plan 02 §11).
func ParseClientFrame(sessionID string, raw []byte) (*sessionpb.Envelope, Lane, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, LaneDelta, fmt.Errorf("gateway: empty client frame")
	}
	var head headJSON
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, LaneDelta, fmt.Errorf("gateway: client frame head: %w", err)
	}
	switch head.Type {
	case "session.event_ack", "session.close", "close_session", "close", "audio.playback_ack", "response.output_audio.delta":
		return nil, LaneDelta, fmt.Errorf("gateway: engine control is supervisor-owned")
	case "":
		return nil, LaneDelta, fmt.Errorf("gateway: client frame missing %q field", "type")
	case EventPlaybackAck:
		env, round := decodePlaybackAck(sessionID, raw)
		return env, LaneControlAck, round
	case EventClientResume:
		env, round := decodeResumeRequest(sessionID, raw)
		return env, LaneControlAck, round
	default:
		return opaqueFrame(sessionID, head.Type, raw), classifyIn(head.Type), nil
	}
}

// decodeResumeRequest extracts the vendor tail of session.resume into the typed oneof.
// Type mismatches are honest protocol errors (fail fast with reason, plan 06 §1.5).
func decodeResumeRequest(sessionID string, raw []byte) (*sessionpb.Envelope, error) {
	var tail resumeTail
	if err := json.Unmarshal(raw, &tail); err != nil {
		return nil, fmt.Errorf("gateway: session.resume tail: %w", err)
	}
	return &sessionpb.Envelope{
		SessionId: sessionID,
		Kind:      EventClientResume,
		PlatformEvent: &sessionpb.Envelope_ResumeRequest{
			ResumeRequest: &sessionpb.ResumeRequest{
				SessionId:    sessionID,
				ResumeToken:  tail.ResumeToken,
				LastAckedSeq: tail.LastAckedSeq,
			},
		},
	}, nil
}

// decodePlaybackAck extracts playback.ack into the typed oneof.
func decodePlaybackAck(sessionID string, raw []byte) (*sessionpb.Envelope, error) {
	var tail playbackTail
	if err := json.Unmarshal(raw, &tail); err != nil {
		return nil, fmt.Errorf("gateway: playback.ack tail: %w", err)
	}
	return &sessionpb.Envelope{
		SessionId: sessionID,
		Kind:      EventPlaybackAck,
		PlatformEvent: &sessionpb.Envelope_PlaybackAck{
			PlaybackAck: &sessionpb.PlaybackAck{
				ChunkStartSeq:        tail.ChunkStartSeq,
				ChunkEndSeq:          tail.ChunkEndSeq,
				PlayedThroughClockNs: tail.PlayedThroughClockNs,
			},
		},
	}, nil
}

// opaqueFrame carries vendor/media bytes verbatim — the gateway mints only the typed wall
// and never interprets payload semantics (plan 02 §5 analogue: turn_epoch is relayed,
// never interpreted).
func opaqueFrame(sessionID, kind string, raw []byte) *sessionpb.Envelope {
	return &sessionpb.Envelope{
		SessionId:   sessionID,
		Kind:        kind,
		PayloadJson: bytes.Clone(raw), // the caller's frame buffer is recycled per read (ws.go)
	}
}

// classifyIn is the single inbound drop-class decision (plan 02 §11): playback.ack and
// resume are the protected class; keepalives sacrifice first; all media/content is best-effort.
func classifyIn(kind string) Lane {
	switch kind {
	case "session.update", "session.close", "input_audio_buffer.commit", "input_audio_buffer.clear", "response.cancel":
		return LaneControlAck
	}
	lk := strings.ToLower(kind)
	if lk == EventHeartbeatPing || strings.HasSuffix(lk, heartbeatSuffix) {
		return LaneHeartbeat
	}
	return LaneDelta
}

// Outbound JSON shells — ADR-013 §1: the vendor JSON is MINTED FROM the typed Envelope; the
// field names below are the contract the py/ts SDKs generate against (README table).
type resumedJSON struct {
	Type               string `json:"type"`
	LeaseEpoch         uint64 `json:"lease_epoch"`
	ResumeFromSeq      uint64 `json:"resume_from_seq"`
	SessionClockBaseNS uint64 `json:"session_clock_base_ns"`
}

type stateLostJSON struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
	Detail string `json:"detail"`
}

type takenOverJSON struct {
	Type   string `json:"type"`
	Detail string `json:"detail"`
}

// stateLostReasonJSON renders typed StateLossReason enums as plan 02 §6 reason codes.
func stateLostReasonJSON(r sessionpb.StateLossReason) string {
	switch r {
	case sessionpb.StateLossReason_STATE_LOSS_REASON_STATE_UNRECOVERABLE:
		return "state_unrecoverable"
	case sessionpb.StateLossReason_STATE_LOSS_REASON_REGION_LOST:
		return "region_lost"
	case sessionpb.StateLossReason_STATE_LOSS_REASON_CHECKPOINT_CORRUPT:
		return "checkpoint_corrupt"
	case sessionpb.StateLossReason_STATE_LOSS_REASON_SCHEMA_MIGRATION_FAILED:
		return "schema_migration_failed"
	case sessionpb.StateLossReason_STATE_LOSS_REASON_ENGINE_EVICTED:
		return "engine_evicted"
	default:
		return "unspecified"
	}
}

// EmitClientJSON mints the vendor JSON from a typed Envelope (release-gate function; sink
// impls in ws.go must go through it so code ↔ README↔proto can never desynchronize).
func EmitClientJSON(env *sessionpb.Envelope) ([]byte, error) {
	switch pe := env.GetPlatformEvent().(type) {
	case *sessionpb.Envelope_ResumeAccepted:
		ra := pe.ResumeAccepted
		return json.Marshal(resumedJSON{
			Type:               EventResumed,
			LeaseEpoch:         ra.GetLeaseEpoch(),
			ResumeFromSeq:      ra.GetResumeFromSeq(),
			SessionClockBaseNS: ra.GetSessionClockBaseNs(),
		})
	case *sessionpb.Envelope_StateLost:
		sl := pe.StateLost
		return json.Marshal(stateLostJSON{
			Type:   EventStateLost,
			Reason: stateLostReasonJSON(sl.GetReason()),
			Detail: sl.GetDetail(),
		})
	case *sessionpb.Envelope_SessionTakenOver:
		return json.Marshal(takenOverJSON{Type: EventTakenOver, Detail: pe.SessionTakenOver.GetDetail()})
	case nil:
		return emitOpaque(env)
	default:
		return nil, fmt.Errorf("gateway: envelope kind %q carries client→platform payload; not client-bound", env.GetKind())
	}
}

// emitOpaque merges the kind into the payload fields without re-interpreting anything:
// {"type":kind, ...payload fields}. If the payload cannot parse (defensive), the raw bytes
// survive as payload_json (base64) — runner bytes are never silently dropped.
func emitOpaque(env *sessionpb.Envelope) ([]byte, error) {
	var fields map[string]any
	if err := json.Unmarshal(env.GetPayloadJson(), &fields); err != nil {
		return json.Marshal(map[string]any{
			"type":         env.GetKind(),
			"payload_json": base64.StdEncoding.EncodeToString(env.GetPayloadJson()),
		})
	}
	if fields == nil {
		fields = make(map[string]any)
	}
	fields["type"] = env.GetKind()
	fields["session_id"] = env.GetSessionId()
	fields["lease_epoch"] = env.GetLeaseEpoch()
	fields["seq"] = env.GetSeq()
	fields["session_clock_ns"] = env.GetSessionClockNs()
	return json.Marshal(fields)
}
