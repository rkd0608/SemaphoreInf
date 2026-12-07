package gateway

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pion/webrtc/v4"
)

// sdkAgentScript serves an echo agent from the Semafore SDK (sdk/python) and prints its
// WebSocket URL. The runtime serves WebRTC signaling on /signal because the platform's
// launch variable SEMA_WEBRTC_ICE_UDP_PORT is set.
const sdkAgentScript = `
import sys, threading
import semafore as sf
from semafore.testing import serve_in_thread
agent = sf.Agent("gateway-webrtc", sf.models.echo())
with serve_in_thread(agent) as url:
    print(url, flush=True)
    sys.stdin.read()
`

// TestSDKRuntimeBehindGatewayWebRTC runs the real gateway in front of a real Semafore SDK
// runtime: admission over HTTP, signaling proxied by the gateway to the runtime's /signal,
// ICE straight to the runtime's ICE-lite UDP port, and the runtime protocol on the control
// data channel. Set SEMAFORE_SDK_PYTHON to the SDK's venv Python (make sdk-py-test) to run.
func TestSDKRuntimeBehindGatewayWebRTC(t *testing.T) {
	python := os.Getenv("SEMAFORE_SDK_PYTHON")
	if python == "" {
		t.Skip("set SEMAFORE_SDK_PYTHON to the Semafore SDK venv python to run")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	agentURL := startSDKAgent(t, python, freeUDPPort(t))
	signal := strings.Replace(strings.Replace(agentURL, "ws://", "http://", 1), "/agent", "/signal", 1)
	authority := &webrtcAuthority{testAppAuthority: &testAppAuthority{endpoint: signal, idle: time.Minute, max: time.Minute}}
	server := webrtcProxy(t, authority)

	res := createRequest(t, server, "", http.Header{"Authorization": {"Bearer " + testGrant}, "Origin": {"http://app.test"}})
	if res.StatusCode != http.StatusCreated {
		t.Fatalf("admission status %d", res.StatusCode)
	}
	var admitted webrtcSessionResponse
	if err := json.NewDecoder(res.Body).Decode(&admitted); err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()

	wsURL := strings.Replace(server.URL, "http://", "ws://", 1) + admitted.SignalingURL
	// The attach ticket is a browser credential: it travels as a subprotocol with an Origin.
	sig, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": {"http://app.test"}},
		Subprotocols: []string{"sema-attach." + admitted.AttachTicket},
	})
	if err != nil {
		t.Fatalf("signaling through the gateway: %v", err)
	}
	defer func() { _ = sig.CloseNow() }()

	peer, err := webrtc.NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	ordered := true
	control, err := peer.CreateDataChannel("control", &webrtc.DataChannelInit{Ordered: &ordered})
	if err != nil {
		t.Fatal(err)
	}
	opened := make(chan struct{})
	frames := make(chan map[string]any, 64)
	control.OnOpen(func() { close(opened) })
	control.OnMessage(func(msg webrtc.DataChannelMessage) {
		var frame map[string]any
		if msg.IsString && json.Unmarshal(msg.Data, &frame) == nil {
			frames <- frame
		}
	})

	offer, err := peer.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(peer)
	if err := peer.SetLocalDescription(offer); err != nil {
		t.Fatal(err)
	}
	<-gathered
	if err := writeJSON(ctx, sig, map[string]string{"type": "offer", "sdp": peer.LocalDescription().SDP}); err != nil {
		t.Fatal(err)
	}
	var answer struct{ Type, SDP string }
	if err := readJSON(ctx, sig, &answer); err != nil || answer.Type != "answer" {
		t.Fatalf("answer through the gateway: %+v %v", answer, err)
	}
	if err := peer.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: answer.SDP}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-opened:
	case <-ctx.Done():
		t.Fatal("control channel never opened")
	}

	hello := `{"v":"1.0","type":"runtime.hello","payload":{"versions":["1.0"],"required":["text.control"],"optional":[]}}`
	if err := control.SendText(hello); err != nil {
		t.Fatal(err)
	}
	welcome := nextFrame(ctx, t, frames, "runtime.welcome")
	session, _ := welcome["session_id"].(string)
	epoch, _ := welcome["attachment_epoch"].(float64)
	turn := map[string]any{"v": "1.0", "type": "observation.submit", "session_id": session, "attachment_epoch": epoch,
		"payload": map[string]any{"track_id": "user", "track_seq": 1, "captured_at": 0, "data": map[string]any{"kind": "text", "text": "through the gateway"}}}
	data, _ := json.Marshal(turn)
	if err := control.SendText(string(data)); err != nil {
		t.Fatal(err)
	}
	var reply strings.Builder
	for !strings.Contains(reply.String(), "through the gateway") {
		delta := nextFrame(ctx, t, frames, "output.delta")
		payload, _ := delta["payload"].(map[string]any)
		text, _ := payload["text"].(string)
		reply.WriteString(text)
	}

	// Closing signaling ends the attachment and releases the slot.
	_ = sig.Close(websocket.StatusNormalClosure, "")
	deadline := time.Now().Add(5 * time.Second)
	for {
		authority.testAppAuthority.mu.Lock()
		released := authority.releases
		authority.testAppAuthority.mu.Unlock()
		if released == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("slot not released after signaling closed (%d releases)", released)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if creates, attaches := authority.counts(); creates != 1 || attaches != 1 {
		t.Fatalf("creates %d attaches %d", creates, attaches)
	}
}

func startSDKAgent(t *testing.T, python string, icePort int) string {
	t.Helper()
	cmd := exec.Command(python, "-c", sdkAgentScript)
	cmd.Env = append(os.Environ(), "SEMA_WEBRTC_ICE_UDP_PORT="+strconv.Itoa(icePort))
	cmd.Stderr = os.Stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	line := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stdout)
		if scanner.Scan() {
			line <- strings.TrimSpace(scanner.Text())
		}
	}()
	select {
	case url := <-line:
		return url
	case <-time.After(20 * time.Second):
		t.Fatal("SDK agent did not start")
	}
	return ""
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	return conn.LocalAddr().(*net.UDPAddr).Port
}

func writeJSON(ctx context.Context, c *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return c.Write(ctx, websocket.MessageText, data)
}

func readJSON(ctx context.Context, c *websocket.Conn, v any) error {
	_, data, err := c.Read(ctx)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, v)
}

func nextFrame(ctx context.Context, t *testing.T, frames <-chan map[string]any, kind string) map[string]any {
	t.Helper()
	for {
		select {
		case f := <-frames:
			if f["type"] == kind {
				return f
			}
		case <-ctx.Done():
			t.Fatalf("no %s frame", kind)
		}
	}
}
