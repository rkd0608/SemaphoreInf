// The reference WebSocket client exchanges an opaque text message with an echo app.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

type event struct {
	State     string `json:"state"`
	SessionID string `json:"session_id,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func main() {
	endpoint := flag.String("url", "", "gateway WebSocket session URL")
	message := flag.String("message", "hello", "text to send to the echo app")
	once := flag.Bool("once", false, "close after the expected echo")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	emit := json.NewEncoder(os.Stdout)
	grant := os.Getenv("SEMA_SESSION_GRANT")
	state, err := run(ctx, *endpoint, grant, *message, *once, false, emit)
	if replacement := os.Getenv("SEMA_RECONNECT_GRANT"); err == nil && ctx.Err() == nil && replacement != "" &&
		(state.State == sessionclient.StateLost || state.Reason == "connection_lost" || state.Reason == "gateway_shutdown") {
		if replacement == grant {
			err = errors.New("reconnection requires a fresh session grant")
		} else if err = emit.Encode(event{State: sessionclient.Reconnecting}); err == nil {
			state, err = run(ctx, *endpoint, replacement, *message, *once, true, emit)
		}
	}
	if *once && err == nil && state.State != "" {
		err = errors.New("session disconnected before the expected echo")
	}
	if err != nil && ctx.Err() == nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, endpoint, grant, message string, once, replacing bool, emit *json.Encoder) (event, error) {
	setup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, id, err := sessionclient.DialWebSocket(setup, endpoint, grant)
	if err != nil {
		return event{}, err
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(64 << 10)
	if replacing {
		if err := emit.Encode(event{State: sessionclient.StateLost, SessionID: id, Reason: "new_session"}); err != nil {
			return event{}, err
		}
	}
	if err := emit.Encode(event{State: sessionclient.Ready, SessionID: id}); err != nil {
		return event{}, err
	}
	err = conn.Write(setup, websocket.MessageText, []byte(message))
	var kind websocket.MessageType
	var response []byte
	if err == nil {
		kind, response, err = conn.Read(setup)
	}
	if err == nil {
		if kind != websocket.MessageText || string(response) != message {
			return event{}, errors.New("echo response type or bytes differed")
		}
		if err := emit.Encode(event{State: "echo_received", SessionID: id}); err != nil {
			return event{}, err
		}
		if once {
			if err := conn.Close(websocket.StatusNormalClosure, ""); err != nil {
				return event{}, errors.New("could not confirm WebSocket close")
			}
			return event{}, nil
		}
		for err == nil {
			_, _, err = conn.Read(ctx)
		}
	}
	state, reason := sessionclient.CloseOutcome(err)
	ended := event{State: state, SessionID: id, Reason: reason}
	return ended, emit.Encode(ended)
}
