package gateway

// Client WS terminus (plan 02 §7 `WS /v1/realtime/{session}`, now served at
// LegacyRealtimeRoute; ADR-013 §1 outer wall).
//
// Library choice: github.com/coder/websocket — maintained, context-native (every Read/Write
// honors ctx: required by the plan 08 §3 hygiene rule "context in every I/O path"), and the
// direct successor of nhooyr.io/websocket. The MinimumVersion row of the plan 08 rulebook
// ("no deprecated APIs") applies to libraries, not just stdlib calls — coder/websocket is the
// non-deprecated endpoint of that lineage. Rationale lives here and in pkg/gateway/README.md.

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

// LegacyRealtimeRoute is the terminus's route. It moved from /v1/realtime/{session} so that
// path can serve the OpenAI-shaped front door (ADR-151 §12).
const LegacyRealtimeRoute = "/v1/legacy-realtime/{session}"

// Wire boundary knobs (application close codes must sit in 4xxx; upgrades are plain).
const (
	maxClientFrame     = 1 << 20 // 1 MiB — opaque chunks stay well under; abuse fails closed
	sinkWriteTimeout   = 5 * time.Second
	connCloseOperation = 5 * time.Second

	closeMalformedJSON = websocket.StatusCode(4420) // frame failed the mapping table parse
	closeUnarmed       = websocket.StatusCode(4429) // session never bound to an epoch here
)

// Terminus is the WS HTTP handler. Hub carries all state; the terminus only translates.
type Terminus struct {
	hub *Hub
	log *slog.Logger
}

// NewTerminus wires the handler. Logger is mandatory-injected (no global slog).
func NewTerminus(hub *Hub, log *slog.Logger) *Terminus {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Terminus{hub: hub, log: log}
}

// ServeHTTP upgrades one connection and runs its read loop.
// Attach order (CH-02/CH-03/CH-29 care): attach slot BEFORE any runner frames can be sighted,
// refuse a busy-but-unresumed connection, then let the frames drive resume.
func (t *Terminus) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("session")
	if sessionID == "" {
		http.Error(w, `{"type":"error","detail":"missing session id"}`, http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	stop := context.AfterFunc(t.hub.ctx, cancel)
	defer stop()
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		t.log.DebugContext(ctx, "ws upgrade failed", "session", sessionID, "err", err.Error())
		return
	}
	conn.SetReadLimit(maxClientFrame)

	sink := &connSink{conn: conn}
	if err := t.hub.Prime(ctx, sessionID); err != nil {
		t.sinkWarn(sink, stateLost(sessionID, sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED, err.Error()))
		t.exitNow(conn, closeUnarmed, "unknown or expired session")
		return
	}
	st := t.hub.stateFor(sessionID)
	// An occupied slot is left intact. A second connection can only send an authorized resume.
	resumeOnly := false
	if t.hub.cfg.ResumeOnly != nil {
		var err error
		resumeOnly, err = t.hub.cfg.ResumeOnly(ctx, sessionID)
		if err != nil {
			t.exitNow(conn, closeUnarmed, "session authority unavailable")
			return
		}
		// A reconnect after streamed events must establish a replay cursor before input.
		resumeOnly = resumeOnly || st.stamp.seq.Load() > 0
	}
	if !resumeOnly {
		t.hub.attachClient(st, sink)
	}
	if _, err := t.hub.BindLink(sessionID); err != nil {
		t.hub.detachClient(st, sink)
		t.sinkWarn(sink, stateLost(sessionID, sessionpb.StateLossReason_STATE_LOSS_REASON_UNSPECIFIED, "runner attachment unavailable; recovery required"))
		t.exitNow(conn, closeUnarmed, "runner link unavailable")
		return
	}
	defer t.teardown(ctx, sessionID, sink, conn)
	t.readLoop(ctx, sessionID, sink, conn)
}

// readLoop: one JSON frame per Read; the wire contract is text-JSON only (OpenAI-Realtime
// alignment, ADR-013 §1). Every parse failure closes with 4420 (fail fast with reason).
func (t *Terminus) readLoop(ctx context.Context, sessionID string, sink *connSink, conn *websocket.Conn) {
	for {
		mt, data, err := conn.Read(ctx)
		if err != nil {
			return // normal failures: ctx done / closed conn
		}
		if mt != websocket.MessageText {
			t.exitNow(conn, closeMalformedJSON, "binary frames rejected: JSON wire only")
			return
		}
		if err := t.dispatchClient(ctx, sessionID, sink, data); err != nil {
			t.exitNow(conn, closeMalformedJSON, fmt.Sprintf("malformed client frame: %s", err.Error()))
			return
		}
	}
}

// dispatchClient parses ONE frame per the mapping table and routes it: handshake-worthy
// platform verbs (session.resume) bypass the relay buffer; everything else relays.
func (t *Terminus) dispatchClient(ctx context.Context, sessionID string, sink *connSink, raw []byte) error {
	env, lane, err := ParseClientFrame(sessionID, raw)
	if err != nil {
		return err
	}
	switch p := env.GetPlatformEvent().(type) {
	case *sessionpb.Envelope_ResumeRequest:
		t.hub.HandleResume(ctx, sessionID, sink, p.ResumeRequest)
		return nil
	case *sessionpb.Envelope_PlaybackAck:
		return t.hub.ingestClient(sessionID, sink, env, lane) // typed relay — ADR-013 §4
	case nil:
		return t.hub.ingestClient(sessionID, sink, env, lane) // opaque chunk / heartbeat — §3
	default:
		return fmt.Errorf("client vehicles may not carry %s payloads", env.GetKind())
	}
}

// teardown: detach only if this sink is the slot's CURRENT one — a takeover-displaced conn
// detach must never clobber the winner (attachMu makes the compare linear).
func (t *Terminus) teardown(ctx context.Context, sessionID string, sink *connSink, conn *websocket.Conn) {
	t.hub.detachClient(t.hub.stateFor(sessionID), sink)
	t.exitNow(conn, websocket.StatusNormalClosure, "connection closed")
}

// exitNow closes with an app-code + reason (bounded handshake time; errors logged, never fatal).
func (t *Terminus) exitNow(conn *websocket.Conn, code websocket.StatusCode, reason string) {
	cctx, cancel := context.WithTimeout(context.Background(), connCloseOperation)
	defer cancel()
	if err := conn.Close(code, reason); err != nil {
		t.log.DebugContext(cctx, "ws close error", "err", err.Error())
	}
}

// sinkWarn sends an honest control event to a sink from the endpoint path (same timeout law
// as hub.sendControl; dedup there would overreach into a private lock — keep local here).
func (t *Terminus) sinkWarn(sink *connSink, env *sessionpb.Envelope) {
	ctx, cancel := context.WithTimeout(context.Background(), sinkWriteTimeout)
	defer cancel()
	_ = sink.Send(ctx, env) // best-effort: if the conn is dead, the redloop will tell us
}

// connSink implements ClientSink over coder/websocket: vendor JSON minted per ADR-013 §1.
type connSink struct {
	conn *websocket.Conn
}

// Send converts the typed Envelope via EmitClientJSON (single mint point) and writes it
// bounded-time. The library threads conn writes through its own mutex, sealing races.
func (s *connSink) Send(ctx context.Context, env *sessionpb.Envelope) error {
	b, err := EmitClientJSON(env)
	if err != nil {
		return fmt.Errorf("gateway: vendor json mint: %w", err)
	}
	sendCtx, cancel := context.WithTimeout(ctx, sinkWriteTimeout)
	defer cancel()
	return s.conn.Write(sendCtx, websocket.MessageText, b)
}
