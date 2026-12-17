package gateway

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// startR2Adapter runs Plan 39 R2's realtime adapter (semafore-engines) as the app, when
// SEMA_TEST_REALTIME_ADAPTER names its semafore-realtime executable. It requires the
// gateway's claims, as production does.
func startR2Adapter(t *testing.T, engine string, extra ...string) string {
	t.Helper()
	bin := os.Getenv("SEMA_TEST_REALTIME_ADAPTER")
	if bin == "" {
		t.Skip("SEMA_TEST_REALTIME_ADAPTER (the semafore-realtime executable) not set")
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	args := append([]string{"serve", "--engine", engine, "--host", "127.0.0.1", "--port", fmt.Sprint(port), "--require-claims", "--realtime-factor", "0"}, extra...)
	cmd := exec.Command(bin, args...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	deadline := time.Now().Add(20 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 200*time.Millisecond)
		if err == nil {
			_ = conn.Close()
			return base
		}
		if time.Now().After(deadline) {
			t.Fatalf("adapter did not listen: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

type r2Event struct {
	Type    string          `json:"type"`
	Session json.RawMessage `json:"session"`
	Error   *struct {
		Code string `json:"code"`
	} `json:"error"`
}

func readEvent(t *testing.T, c *websocket.Conn) r2Event {
	t.Helper()
	_, data := readFrame(t, c)
	var ev r2Event
	if err := json.Unmarshal(data, &ev); err != nil {
		t.Fatalf("event %q: %v", data, err)
	}
	return ev
}

// The gateway's claims open a session on R2's adapter, the preset of a client secret applies
// and a locked field cannot be changed, and an urgent drain reaches it as a control message
// and ends the session as drain.
func TestRealtimeEndToEndWithR2Adapter(t *testing.T) {
	base := startR2Adapter(t, "fake-turn")
	f := newRTFixture(t, func(cfg *RealtimeConfig) { withGrants(cfg); cfg.DrainNotice = 300 * time.Millisecond })
	f.authority.mu.Lock()
	f.authority.endpoint = base + "/v1/realtime"
	f.authority.mu.Unlock()

	// An API key session: the adapter accepts the claims and opens with session.created.
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if ev := readEvent(t, c); ev.Type != "session.created" {
		t.Fatalf("first event %q", ev.Type)
	}
	if err := c.Write(context.Background(), websocket.MessageText, []byte(`{"type":"session.update","session":{"instructions":"short"}}`)); err != nil {
		t.Fatal(err)
	}
	if ev := readEvent(t, c); ev.Type != "session.updated" {
		t.Fatalf("after update %q", ev.Type)
	}
	_ = c.Close(websocket.StatusNormalClosure, "")

	// A client secret: the preset applies and locked instructions cannot be changed.
	minted := f.mint(t, rtKey, `{"session": {"model": "qwen/qwen3-omni", "instructions": "from the server"}, "x_semafore": {"locked": ["instructions"]}}`)
	if minted.status != http.StatusCreated {
		t.Fatalf("mint %d %s", minted.status, minted.rawBody)
	}
	b := f.mustDial(t, "", http.Header{"Origin": {"http://app.test"}}, "realtime", "openai-insecure-api-key."+minted.body.Value)
	created := readEvent(t, b)
	if created.Type != "session.created" {
		t.Fatalf("first event %q", created.Type)
	}
	var session struct {
		Instructions string `json:"instructions"`
	}
	_ = json.Unmarshal(created.Session, &session)
	if session.Instructions != "from the server" {
		t.Fatalf("preset not applied: %s", created.Session)
	}
	if err := b.Write(context.Background(), websocket.MessageText, []byte(`{"type":"session.update","session":{"instructions":"from the browser"}}`)); err != nil {
		t.Fatal(err)
	}
	if ev := readEvent(t, b); ev.Type != "error" || ev.Error == nil {
		t.Fatalf("locked update answered %q", ev.Type)
	}

	// An urgent drain: going_away reaches the adapter, then the gateway ends the session.
	if n := f.realtime.UrgentDrain(rtCatalogApp, ""); n != 1 {
		t.Fatalf("drained %d sessions", n)
	}
	if code, reason := readClose(t, b, 10*time.Second); code != websocket.StatusGoingAway || reason != "drain" {
		t.Fatalf("closed %d %q", code, reason)
	}
}
