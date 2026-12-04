package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

type message struct {
	Type       string `json:"type"`
	Turn       int    `json:"turn,omitempty"`
	Generation string `json:"generation,omitempty"`
	Revision   string `json:"revision,omitempty"`
	Catalog    string `json:"catalog_sha256,omitempty"`
}

func dispatchHandler(tones catalog, revision, generation string) http.Handler {
	var busy atomic.Bool
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ready\n"))
	})
	mux.HandleFunc("GET /call", func(w http.ResponseWriter, r *http.Request) {
		// The platform's grant must be consumed at the gateway.
		if r.Header.Get("Authorization") != "" {
			http.Error(w, "unexpected authorization at app", http.StatusBadRequest)
			return
		}
		// Protect the fixed one-slot direct control as well as the hosted app.
		if !busy.CompareAndSwap(false, true) {
			w.Header().Set("Retry-After", "1")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"capacity_busy","retry_after_seconds":1}`))
			return
		}
		defer busy.Store(false)
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(1024)
		ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
		defer cancel()
		serveCall(ctx, conn, tones, message{
			Type: "ready", Revision: revision, Generation: generation, Catalog: tones.digest,
		})
	})
	return mux
}

func serveCall(ctx context.Context, conn *websocket.Conn, tones catalog, ready message) {
	if err := writeMessage(ctx, conn, ready); err != nil {
		return
	}
	var route string
	for turn := 1; turn <= 2*maxRounds; turn++ {
		command, err := receiveTurn(ctx, conn, tones, turn)
		if err != nil {
			if websocket.CloseStatus(err) < 0 && ctx.Err() == nil {
				_ = conn.Close(websocket.StatusPolicyViolation, "invalid turn")
			}
			return
		}
		var reply string
		switch {
		case turn%2 == 1 && (command == "east" || command == "west"):
			route = command
			reply = route + "_selected"
		case turn%2 == 0 && command == "confirm":
			reply = route + "_dispatched"
		default:
			_ = conn.Close(websocket.StatusPolicyViolation, "unexpected command for turn")
			return
		}
		if err := writeMessage(ctx, conn, message{Type: "reply", Turn: turn}); err != nil {
			return
		}
		for frame := range replyFrames {
			if frame > 0 && !wait(ctx, frameTime) {
				return
			}
			if err := conn.Write(ctx, websocket.MessageBinary, tones.tones[reply]); err != nil {
				return
			}
		}
		if err := writeMessage(ctx, conn, message{Type: "reply_end", Turn: turn}); err != nil {
			return
		}
	}
	// Each connection has a bounded number of turns. The caller decides when to hang up.
	if _, _, err := conn.Read(ctx); err == nil {
		_ = conn.Close(websocket.StatusPolicyViolation, "call dialogue is complete")
	}
}

func receiveTurn(ctx context.Context, conn *websocket.Conn, tones catalog, turn int) (string, error) {
	pcm := make([]byte, 0, inputFrames*frameBytes)
	for range inputFrames {
		kind, payload, err := conn.Read(ctx)
		if err != nil {
			return "", err
		}
		if kind != websocket.MessageBinary || len(payload) != frameBytes {
			return "", errors.New("invalid PCM frame")
		}
		pcm = append(pcm, payload...)
	}
	if err := expectMessage(ctx, conn, "turn_end", turn); err != nil {
		return "", err
	}
	return tones.command(pcm), nil
}

func writeMessage(ctx context.Context, conn *websocket.Conn, msg message) error {
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, raw)
}

func receiveMessage(ctx context.Context, conn *websocket.Conn) (message, error) {
	var msg message
	kind, raw, err := conn.Read(ctx)
	if err != nil {
		return msg, err
	}
	if kind != websocket.MessageText || decodeJSON(raw, &msg) != nil {
		return msg, errors.New("invalid control frame")
	}
	return msg, nil
}

func expectMessage(ctx context.Context, conn *websocket.Conn, kind string, turn int) error {
	msg, err := receiveMessage(ctx, conn)
	if err != nil {
		return err
	}
	if msg != (message{Type: kind, Turn: turn}) {
		return errors.New("unexpected control frame")
	}
	return nil
}

func wait(ctx context.Context, duration time.Duration) bool {
	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-timer.C:
		return true
	case <-ctx.Done():
		return false
	}
}
