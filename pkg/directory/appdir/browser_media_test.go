package appdir

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

// mediaLabel marks every container this acceptance creates, for confirmed cleanup.
const mediaLabel = "core03e-media"

type browserReport struct {
	OK                   bool   `json:"ok"`
	Error                string `json:"error"`
	Mode                 string `json:"mode"`
	CreateStatus         int    `json:"createStatus"`
	Session              string `json:"session"`
	Policy               string `json:"policy"`
	OfferRelayCandidates int    `json:"offerRelayCandidates"`
	OfferHostCandidates  int    `json:"offerHostCandidates"`
	FirstColor           string `json:"firstColor"`
	SecondColor          string `json:"secondColor"`
	Path                 *struct {
		Local, RelayProtocol, URL, Remote, RemoteAddress string
	} `json:"path"`
	Quiet struct {
		SignalingOpen bool            `json:"signalingOpen"`
		Closed        json.RawMessage `json:"closed"`
		FramesDuring  int             `json:"framesDuring"`
	} `json:"quiet"`
	FramesAfterEnd int      `json:"framesAfterEnd"`
	Steps          []string `json:"steps"`
	Replacement    string   `json:"replacement"`
	ResumeStatuses []int    `json:"resumeStatuses"`
	FreshSession   string   `json:"freshSession"`
	FreshPath      *struct {
		RemoteAddress string
	} `json:"freshPath"`
}

// TestPgBrowserWebRTCMediaThroughTheScopedRelay is the local CORE-03e acceptance: a real
// Chrome receives decoded video from a CPU fixture container through the platform's
// relay-only TURN path, changes it with a control, survives quiet signaling, and loses media
// when the session ends. It runs direct and behind the egress-isolated forwarder, and once
// over TURN with TLS only (the fallback when client UDP is blocked).
func TestPgBrowserWebRTCMediaThroughTheScopedRelay(t *testing.T) {
	if os.Getenv("SEMA_TEST_BROWSER") != "1" || os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_BROWSER=1 and SEMA_TEST_DOCKER=1 for the real-browser media acceptance")
	}
	chrome := os.Getenv("SEMA_TEST_CHROME")
	if chrome == "" {
		chrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
	}
	image := buildMediaFixture(t)
	for _, c := range []struct {
		name    string
		isolate bool
		mode    string
	}{{"direct-udp", false, "udp"}, {"isolated-udp", true, "udp"}, {"isolated-tls", true, "tls"}} {
		t.Run(c.name, func(t *testing.T) { runBrowserMedia(t, chrome, image, c.isolate, c.mode) })
	}
}

func runBrowserMedia(t *testing.T, chrome, image string, isolate bool, mode string) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	const idle = 5 // the spec minimum
	spec := mediaSpec(t, image, idle)
	hostPort, hostUDP := freeTCPPort(t), freeUDPPortFor(t)
	replica, err := agent.NewAppReplica(spec, agent.AppReplicaOptions{
		HostPort: hostPort, IsolateEgress: isolate, Labels: map[string]string{"semaphore.verification": mediaLabel},
		ICE: &agent.ICEBinding{AdvertisedAddress: "127.0.0.1", HostUDPPort: hostUDP},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closing, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		if err := replica.Close(closing); err != nil {
			t.Errorf("close fixture: %v", err)
		}
	})
	if err := replica.Start(ctx); err != nil || !replica.Ready() {
		t.Fatalf("start fixture: %v", err)
	}

	s, org, issuer, owner := mediaOrg(t, ctx, spec)
	member, err := s.Join(ctx, KindAgent, "media-agent", "127.0.0.1", 3*time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: spec.Name}
	_, row, ok, err := dir.ClaimSlot(ctx, member, SlotClaim{ReplicaID: "media-replica", Host: "127.0.0.1", Port: hostPort, ICEPort: hostUDP})
	if err != nil || !ok {
		t.Fatalf("claim: %t %v", ok, err)
	}
	if err := dir.Transition(ctx, member, row.ID, StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}

	relay, control := mediaRelay(t)
	page, results := mediaPage(t, func(ctx context.Context) (string, error) {
		grant, err := s.IssueSessionGrant(ctx, issuer, org, spec.Name, 600)
		return grant.Token, err
	}, func(ctx context.Context, id string) (OrgSessionEnd, error) {
		return s.RequestOrgSessionEnd(ctx, owner, org, spec.Name, id)
	})
	g, err := NewGateway(ctx, GatewayConfig{Store: s, ID: "media-gateway", TTL: time.Minute, Tick: 100 * time.Millisecond, SessionGrants: true, Relays: TURNRelays{Relays: []RelayControl{control}}})
	if err != nil {
		t.Fatal(err)
	}
	runDone := make(chan struct{})
	go func() { defer close(runDone); _ = g.Run(ctx) }()
	defer func() { cancel(); <-runDone }()
	origins := []string{page.URL}
	var loadListen string
	if !isolate && os.Getenv("SEMA_TEST_APP_BINARY") != "" {
		loadListen = net.JoinHostPort("127.0.0.1", strconv.Itoa(freeTCPPort(t)))
		origins = append(origins, "http://"+loadListen)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: g, Authenticator: g, GrantAuthority: g, WebRTC: g, AllowedOrigins: origins})
	if err != nil {
		t.Fatal(err)
	}
	gatewayServer := httptest.NewServer(proxy)
	t.Cleanup(func() {
		closing, done := context.WithTimeout(context.Background(), 5*time.Second)
		defer done()
		_ = proxy.Close(closing)
		gatewayServer.Close()
	})
	fragment := url.Values{"gateway": {gatewayServer.URL}, "app": {spec.Name}, "mode": {mode}, "idle_ms": {strconv.Itoa(idle * 1000)}}
	report := runChrome(t, ctx, chrome, page.URL+"/#"+fragment.Encode(), results)
	t.Logf("browser report: %+v path=%+v", report, report.Path)

	if !report.OK || report.CreateStatus != http.StatusCreated || report.Policy != "relay" {
		t.Fatalf("browser run failed: %+v", report)
	}
	if report.OfferRelayCandidates == 0 || report.OfferHostCandidates != 0 {
		t.Fatalf("browser offered non-relay candidates: relay=%d host=%d", report.OfferRelayCandidates, report.OfferHostCandidates)
	}
	if report.FirstColor != "red" || report.SecondColor != "blue" {
		t.Fatalf("decoded video did not follow the control: %q then %q", report.FirstColor, report.SecondColor)
	}
	// The selected local candidate is the session relay: Chrome reports relayProtocol and the
	// TURN URL only for relay-based candidates. Docker port mapping rewrites the relay source
	// address the worker sees, so the worker answer can name an address Chrome did not gather
	// and Chrome labels the same relay-based candidate peer-reflexive.
	wantProtocol := map[string]string{"udp": "udp", "tls": "tls"}[mode]
	wantURL := map[string]string{"udp": "turn:", "tls": "turns:"}[mode]
	if report.Path == nil || (report.Path.Local != "relay" && report.Path.Local != "prflx") ||
		report.Path.RelayProtocol != wantProtocol || !strings.HasPrefix(report.Path.URL, wantURL) ||
		report.Path.RemoteAddress != "127.0.0.1:"+strconv.Itoa(hostUDP) {
		t.Fatalf("selected path %+v, want a %s relay to the worker", report.Path, wantProtocol)
	}
	if !report.Quiet.SignalingOpen || report.Quiet.FramesDuring < 2*idle*5 {
		t.Fatalf("quiet signaling with live media: %+v", report.Quiet)
	}
	if report.FramesAfterEnd > 2 {
		t.Fatalf("media kept flowing after the session ended: %d frames", report.FramesAfterEnd)
	}
	stats, ok := relay.Stats(report.Session)
	if !ok || !stats.Closed || stats.PeerBytesIn == 0 || stats.PeerBytesOut == 0 {
		t.Fatalf("relay after the session: %+v %t", stats, ok)
	}
	var usage, revoked int
	var reason string
	if err := s.pool.QueryRow(ctx, `
SELECT (SELECT count(*) FROM app_usage WHERE session_id=$1),
       (SELECT count(*) FROM app_webrtc_attachments WHERE session_id=$1 AND relay_revoked_at IS NOT NULL),
       COALESCE((SELECT end_reason FROM app_sessions WHERE session_id=$1),'')`, report.Session).Scan(&usage, &revoked, &reason); err != nil {
		t.Fatal(err)
	}
	if usage != 1 || revoked != 1 || reason == "" {
		t.Fatalf("settlement: usage=%d revoked=%d reason=%q", usage, revoked, reason)
	}
	if !isolate {
		fragment.Set("reference", "1")
		reference := runChrome(t, ctx, chrome, page.URL+"/#"+fragment.Encode(), results)
		t.Logf("reference browser report: %+v", reference)
		if !reference.OK || reference.FirstColor != "red" || reference.SecondColor != "blue" ||
			!appcontrol.ValidSessionID(reference.Replacement) || reference.Replacement == reference.Session ||
			strings.Join(reference.Steps, ",") != "ready,disconnected/ended_by_org,reconnecting,state_lost/new_session,ready" {
			t.Fatalf("reference lifecycle: %+v", reference)
		}
		stats, ok := relay.Stats(reference.Session)
		if !ok || !stats.Closed || stats.PeerBytesIn == 0 || stats.PeerBytesOut == 0 {
			t.Fatalf("reference relay closure: %+v %t", stats, ok)
		}
		if loadListen != "" {
			testBrowserLoadCLI(t, ctx, s, relay, org, owner, issuer, spec.Name, gatewayServer.URL, chrome, loadListen)
		}
	}
}

// buildMediaFixture compiles the fixture for the Docker host and builds a local image that the
// containerd image store can run by digest.
func buildMediaFixture(t *testing.T) string {
	t.Helper()
	arch, err := exec.Command("docker", "info", "--format", "{{.Architecture}}").Output()
	if err != nil {
		t.Fatal(err)
	}
	goarch := map[string]string{"aarch64": "arm64", "arm64": "arm64", "x86_64": "amd64", "amd64": "amd64"}[strings.TrimSpace(string(arch))]
	if goarch == "" {
		t.Fatalf("unsupported Docker architecture %q", arch)
	}
	dir := t.TempDir()
	build := exec.Command("go", "build", "-trimpath", "-o", filepath.Join(dir, "webrtc-media"), "../../../apps/fixtures/webrtc-media")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+goarch, "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build fixture: %v %s", err, out)
	}
	dockerfile := "FROM scratch\nCOPY webrtc-media /webrtc-media\nLABEL semaphore.verification=" + mediaLabel + "\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("docker", "build", "-q", "-t", "sema-webrtc-media:test", dir).CombinedOutput(); err != nil {
		t.Fatalf("docker build: %v %s", err, out)
	}
	ref, err := exec.Command("docker", "image", "inspect", "--format", "{{index .RepoDigests 0}}", "sema-webrtc-media:test").Output()
	if err != nil || !strings.Contains(string(ref), "@sha256:") {
		t.Fatalf("fixture image has no digest reference (needs the containerd image store): %q %v", ref, err)
	}
	return strings.TrimSpace(string(ref))
}

func mediaSpec(t *testing.T, image string, idle int) appspec.Spec {
	t.Helper()
	raw := fmt.Sprintf(`{
  "name": "media", "image": %q, "command": ["/webrtc-media"], "port": 8080, "path": "/signal",
  "protocol": "webrtc", "webrtc": {"ice_udp_port": 40000},
  "health": {"path": "/health", "startup_timeout_s": 30}, "gpu": {"type": "", "count": 0},
  "sessions_per_replica": 1, "session": {"idle_timeout_s": %d, "max_duration_s": 120},
  "recycle": "reuse", "scaling": {"min_warm": 1, "max_replicas": 1}, "env": ["PORT=8080", "MEDIA_OUTLIVES_SIGNALING=1"]
}`, image, idle)
	spec, err := ParseLocalOrgSpec("media", []byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	return spec
}

func mediaOrg(t *testing.T, ctx context.Context, spec appspec.Spec) (*Store, string, string, string) {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	if err := s.Migrate(ctx, "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0023_app_session_duration_policy.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.IssueLocalIdentity(ctx, "media-owner", "media-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "media-org")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, spec.Name, "media-issuer", 600)
	if err != nil {
		t.Fatal(err)
	}
	return s, org.ID, key.Token, owner
}

// mediaRelay runs the platform relay on loopback with a self-signed certificate for TURN over
// TLS (Chrome runs with --ignore-certificate-errors for it).
func mediaRelay(t *testing.T) (*turnrelay.Relay, *turnrelay.Client) {
	t.Helper()
	base := freeRelayPorts(t, 2)
	relay, err := turnrelay.New(turnrelay.Config{
		PublicHost: "127.0.0.1", ListenIP: netip.MustParseAddr("127.0.0.1"), RelayIP: netip.MustParseAddr("127.0.0.1"),
		PortMin: base, PortMax: base + 1, TLS: loopbackCert(t),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = relay.Close() })
	token := strings.Repeat("m", 40)
	handler, err := turnrelay.ControlHandler(relay, token)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := turnrelay.NewClient(server.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	return relay, client
}

func mediaPage(t *testing.T, grant func(context.Context) (string, error), end func(context.Context, string) (OrgSessionEnd, error)) (*httptest.Server, chan browserReport) {
	t.Helper()
	html, err := os.ReadFile("testdata/webrtc_media.html")
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan browserReport, 1)
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(html)
		case r.Method == http.MethodGet && (r.URL.Path == "/session.mjs" || r.URL.Path == "/fixture.mjs"):
			w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
			http.ServeFile(w, r, "../../../apps/clients/webrtc"+r.URL.Path)
		case r.Method == http.MethodPost && r.URL.Path == "/grant":
			token, err := grant(r.Context())
			if err != nil {
				http.Error(w, "fixture grant failed", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			_, _ = io.WriteString(w, token)
		case r.Method == http.MethodPost && r.URL.Path == "/end":
			id, _ := io.ReadAll(io.LimitReader(r.Body, 33))
			receipt, err := end(r.Context(), string(id))
			if err != nil {
				http.Error(w, "fixture end failed", http.StatusServiceUnavailable)
				return
			}
			w.Header().Set("Cache-Control", "no-store")
			_ = json.NewEncoder(w).Encode(receipt)
		case r.Method == http.MethodPost && r.URL.Path == "/result":
			var report browserReport
			data, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
			if err := json.Unmarshal(data, &report); err != nil {
				report.Error = "unreadable report: " + string(data)
			}
			select {
			case results <- report:
			default:
			}
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(page.Close)
	return page, results
}

func runChrome(t *testing.T, ctx context.Context, chrome, target string, results chan browserReport) browserReport {
	t.Helper()
	cmd := exec.CommandContext(ctx, chrome, "--headless=new", "--no-first-run", "--no-default-browser-check",
		"--user-data-dir="+t.TempDir(), "--autoplay-policy=no-user-gesture-required", "--ignore-certificate-errors",
		"--disable-gpu", "--mute-audio", target)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	select {
	case report := <-results:
		return report
	case <-ctx.Done():
		t.Fatal("browser reported nothing")
		return browserReport{}
	}
}

func freeTCPPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = l.Close() }()
	return l.Addr().(*net.TCPAddr).Port
}

func freeUDPPortFor(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = c.Close() }()
	return c.LocalAddr().(*net.UDPAddr).Port
}

// freeRelayPorts finds n consecutive loopback ports free for both UDP and TCP.
func freeRelayPorts(t *testing.T, n int) int {
	t.Helper()
	for attempt := 0; attempt < 50; attempt++ {
		base := freeUDPPortFor(t)
		ok := base+n <= 65535
		for p := base; p < base+n && ok; p++ {
			u, err1 := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: p})
			l, err2 := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
			ok = err1 == nil && err2 == nil
			if u != nil {
				_ = u.Close()
			}
			if l != nil {
				_ = l.Close()
			}
		}
		if ok {
			return base
		}
	}
	t.Fatal("no free relay port run")
	return 0
}

func loopbackCert(t *testing.T) *tls.Config {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
}
