package loadtest

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"

	"github.com/coder/websocket"
)

const maxFixtureBytes = 64 << 10

type fixtureFrame struct {
	kind websocket.MessageType
	data []byte
}

type fixtureExchange struct {
	send, expect fixtureFrame
}

// WebSocketFixture describes a bounded ordered set of exact request/response exchanges.
type WebSocketFixture struct {
	exchanges []fixtureExchange
}

type FixtureResult struct {
	Status    string `json:"status"`
	Exchanges int    `json:"exchanges"`
	SessionID string `json:"session_id,omitempty"`
}

func LoadWebSocketFixture(path string) (WebSocketFixture, error) {
	file, err := os.Open(path)
	if err != nil {
		return WebSocketFixture{}, err
	}
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(io.LimitReader(file, maxFixtureBytes+1))
	if err != nil {
		return WebSocketFixture{}, err
	}
	if len(data) > maxFixtureBytes {
		return WebSocketFixture{}, errors.New("fixture must be at most 64 KiB")
	}
	var raw struct {
		Exchanges []struct {
			Send   Message `json:"send"`
			Expect Message `json:"expect"`
		} `json:"exchanges"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&raw); err != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		return WebSocketFixture{}, errors.New("fixture must contain one JSON object with exchanges")
	}
	if len(raw.Exchanges) == 0 || len(raw.Exchanges) > 32 {
		return WebSocketFixture{}, errors.New("fixture must contain 1-32 exchanges")
	}
	var fixture WebSocketFixture
	for i, step := range raw.Exchanges {
		send, err := fixtureMessage(step.Send)
		if err != nil {
			return WebSocketFixture{}, fmt.Errorf("fixture exchange %d send: %w", i+1, err)
		}
		expect, err := fixtureMessage(step.Expect)
		if err != nil {
			return WebSocketFixture{}, fmt.Errorf("fixture exchange %d expect: %w", i+1, err)
		}
		fixture.exchanges = append(fixture.exchanges, fixtureExchange{send: send, expect: expect})
	}
	return fixture, nil
}

func fixtureMessage(message Message) (fixtureFrame, error) {
	binary, data, err := message.payload()
	if err != nil {
		return fixtureFrame{}, errors.New("provide exactly one nonempty text or valid base64 payload")
	}
	kind := websocket.MessageText
	if binary {
		kind = websocket.MessageBinary
	}
	return fixtureFrame{kind: kind, data: data}, nil
}

// Run sends one message at a time and requires its exact response before advancing.
// Errors describe the failed step without including peer-controlled response bodies.
func (f WebSocketFixture) Run(ctx context.Context, client *http.Client, endpoint, token string) (FixtureResult, error) {
	if len(f.exchanges) == 0 {
		return FixtureResult{}, errors.New("fixture has no exchanges")
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	conn, resp, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{
		HTTPClient: &noRedirect,
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		if resp != nil {
			return FixtureResult{}, fmt.Errorf("WebSocket upgrade returned HTTP %d", resp.StatusCode)
		}
		if ctx.Err() != nil {
			return FixtureResult{}, ctx.Err()
		}
		return FixtureResult{}, errors.New("could not connect to the WebSocket session endpoint")
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(maxFixtureBytes)
	for i, step := range f.exchanges {
		if err := conn.Write(ctx, step.send.kind, step.send.data); err != nil {
			return FixtureResult{}, fixtureIOError(ctx, i+1, "send failed")
		}
		kind, data, err := conn.Read(ctx)
		if err != nil {
			return FixtureResult{}, fixtureIOError(ctx, i+1, "expected response was not received")
		}
		if kind != step.expect.kind || !bytes.Equal(data, step.expect.data) {
			return FixtureResult{}, fmt.Errorf("fixture exchange %d response type or bytes differed", i+1)
		}
	}
	result := FixtureResult{Status: "pass", Exchanges: len(f.exchanges)}
	id := resp.Header.Get("X-Semaphore-Session-ID")
	if len(id) == 32 {
		if _, err := hex.DecodeString(id); err == nil {
			result.SessionID = id
		}
	}
	return result, nil
}

func fixtureIOError(ctx context.Context, step int, message string) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("fixture exchange %d %s: %w", step, message, err)
	}
	return fmt.Errorf("fixture exchange %d %s", step, message)
}
