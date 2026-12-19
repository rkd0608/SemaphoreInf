package gateway

import (
	"bufio"
	"context"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

// TestGlassToGlassVP8ThroughGatewayWebRTC is the Plan 40 A2 local acceptance: headless Chrome,
// driven by the ADR-076 load probe (pkg/loadtest), admits a WebRTC session through the real
// gateway proxy, signals through it to a Semafore runtime that encodes a stamped world stream
// to VP8 (sdk/crates/semafore-server/examples/glass_world.rs), decodes the VP8 track and reads
// each frame's burned-in clock: glass-to-glass latency on one machine's clock.
//
// Build the runtime with `cargo build --release -p semafore-server --features webrtc,video
// --example glass_world` and set SEMAFORE_GLASS_WORLD to the binary (and SEMA_TEST_CHROME to
// Chrome if it is not in the default place).
func TestGlassToGlassVP8ThroughGatewayWebRTC(t *testing.T) {
	binary := os.Getenv("SEMAFORE_GLASS_WORLD")
	if binary == "" {
		t.Skip("set SEMAFORE_GLASS_WORLD to the glass_world example binary to run")
	}
	chrome := os.Getenv("SEMA_TEST_CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	runtime := startGlassWorld(t, binary, freeUDPPort(t))
	authority := &webrtcAuthority{
		testAppAuthority: &testAppAuthority{endpoint: runtime + "/signal", idle: time.Minute, max: 2 * time.Minute},
		// Local run: no TURN; Chrome reaches the runtime's ICE-lite host candidate directly.
		ice: appcontrol.ICEConfiguration{ICEServers: []appcontrol.ICEServer{}},
	}
	listen := freeLoopbackTCP(t)
	_, server := handshakeProxy(t, authority.testAppAuthority, func(c *AppProxyConfig) {
		c.WebRTC = authority
		c.AllowedOrigins = []string{"http://" + listen}
	})

	hello := `{"v":"1.0","type":"runtime.hello","payload":{"versions":["1.0"],` +
		`"required":["text.control","world.stream"],"optional":[]}}`
	w := loadtest.Workload{
		App: "echo", Organization: "org", GatewayURL: server.URL, Transport: "webrtc",
		Sessions: 1, Concurrency: 1, SessionSeconds: 10, DialTimeoutS: 15,
		Probe: loadtest.Probe{
			Setup: []loadtest.Message{{Text: hello}}, CadenceMS: 1000, MaxGapMS: 500, GlassToGlass: true,
		},
	}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	issue := func(context.Context) (string, error) { return testGrant, nil }
	results, _, err := loadtest.ExecuteBrowser(ctx, w, issue, loadtest.BrowserOptions{Executable: chrome, Listen: listen})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 {
		t.Fatalf("%d results", len(results))
	}
	r := results[0]
	if r.Outcome != loadtest.OutcomeOK || r.Timing == nil || r.Timing.GlassToGlassP50MS == nil {
		t.Fatalf("glass probe: outcome %q reason %q timing %+v", r.Outcome, r.Reason, r.Timing)
	}
	g := r.Timing
	t.Logf("glass-to-glass over %d frames: p50 %.1f ms, p95 %.1f ms, p99 %.1f ms, max %.1f ms; counter gaps %d; "+
		"frame interval %.1f ms; first media %v after admission",
		g.GlassFrames, *g.GlassToGlassP50MS, *g.GlassToGlassP95MS, *g.GlassToGlassP99MS, *g.GlassToGlassMaxMS,
		g.GlassCounterGaps, deref(g.FrameIntervalMS), r.FirstMediaAt.Sub(r.AdmittedAt))
	// 10 s at 30 fps; allow for startup and a few frames replaced at the encoder slot.
	if g.GlassFrames < 240 || g.GlassCounterGaps > g.GlassFrames/20 {
		t.Fatalf("decoded %d stamped frames with %d gaps", g.GlassFrames, g.GlassCounterGaps)
	}
	// One machine, loopback: generation + encode + pacing + decode + display well under 250 ms.
	if *g.GlassToGlassP95MS <= 0 || *g.GlassToGlassP95MS > 250 {
		t.Fatalf("glass-to-glass p95 %.1f ms", *g.GlassToGlassP95MS)
	}
}

func deref(v *float64) float64 {
	if v == nil {
		return 0
	}
	return *v
}

// startGlassWorld runs the glass_world runtime on loopback and returns its HTTP origin.
func startGlassWorld(t *testing.T, binary string, icePort int) string {
	t.Helper()
	port := strings.TrimPrefix(freeLoopbackTCP(t), "127.0.0.1:")
	cmd := exec.Command(binary)
	cmd.Env = append(os.Environ(), "SEMAFORE_HOST=127.0.0.1", "PORT="+port,
		"SEMA_WEBRTC_ICE_UDP_PORT="+strconv.Itoa(icePort), "GLASS_WIDTH=1280", "GLASS_HEIGHT=720", "GLASS_FPS=30")
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	ready := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(stderr)
		for scanner.Scan() {
			line := scanner.Text()
			if origin, ok := strings.CutPrefix(line, "glass world on "); ok {
				ready <- origin
			}
		}
	}()
	select {
	case origin := <-ready:
		return origin
	case <-time.After(20 * time.Second):
		t.Fatal("glass world did not start")
	}
	return ""
}

func freeLoopbackTCP(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().String()
}
