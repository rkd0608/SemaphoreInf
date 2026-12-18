package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/protocol/meteringpb"
	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

type captureSink struct {
	mu     sync.Mutex
	frames []*sessionpb.Envelope
}

func (s *captureSink) Send(_ context.Context, e *sessionpb.Envelope) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.frames = append(s.frames, proto.Clone(e).(*sessionpb.Envelope))
	return nil
}

func (s *captureSink) all() []*sessionpb.Envelope {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*sessionpb.Envelope{}, s.frames...)
}

func fixture(t *testing.T, cfg Config) (*Hub, *directory.MemLedger, *InMemMesh) {
	t.Helper()
	ledger := directory.NewMemLedger()
	if _, err := ledger.TryBump(context.Background(), "s", 0, directory.ReasonSessionCreate, "a", "r", time.Now()); err != nil {
		t.Fatal(err)
	}
	mesh := NewInMemMesh(256)
	h := NewHub(cfg, ledger, func(string) (RunnerLink, RunnerSource) { return mesh, mesh }, nil, nil)
	if err := h.Prime(context.Background(), "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.BindLink("s"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close(); mesh.Close() })
	return h, ledger, mesh
}

func TestBufferBoundedEvictionAndOrder(t *testing.T) {
	b := newSessionBuffer(2)
	m := &Metrics{}
	b.push(LaneHeartbeat, &sessionpb.Envelope{Seq: 1}, m)
	b.push(LaneDelta, &sessionpb.Envelope{Seq: 2}, m)
	b.push(LaneControlAck, &sessionpb.Envelope{Seq: 3}, m)
	if m.DropHeartbeat() != 1 || b.pop().Seq != 2 || b.pop().Seq != 3 || b.pop() != nil {
		t.Fatal("priority admission or ordered delivery broken")
	}
	for i := range 100 {
		b.push(LaneControlAck, &sessionpb.Envelope{Seq: uint64(i + 1)}, m)
	}
	n := 0
	for b.pop() != nil {
		n++
	}
	if n != 2 {
		t.Fatalf("unbounded buffer: %d", n)
	}
}

func TestAuthorityFencesForwardAndStaleOutput(t *testing.T) {
	h, l, _ := fixture(t, Config{})
	st := h.stateFor("s")
	sink := &captureSink{}
	h.attachClient(st, sink)
	for _, epoch := range []uint64{0, 2, 100} {
		if err := h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: epoch, Kind: "response.done"}); err != nil {
			t.Fatal(err)
		}
	}
	if len(sink.all()) != 0 || st.epoch != 1 {
		t.Fatal("runner invented ownership")
	}
	if _, err := l.TryBump(context.Background(), "s", 1, directory.ReasonReassign, "a", "r2", time.Now()); err != nil {
		t.Fatal(err)
	}
	_ = h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.done"})
	if len(sink.all()) != 0 || h.Metrics().StaleEpochElected() != 4 {
		t.Fatal("old ownership accepted")
	}
}

func TestResumeAuthorizationReplayAndTakeover(t *testing.T) {
	cfg := Config{AuthorizeResume: func(_ context.Context, _, token string) error {
		if token != "secret" {
			return errors.New("bad token")
		}
		return nil
	}, RebindRunner: func(_ context.Context, e directory.Epoch) error {
		if e.OwnerRunner != "r" {
			return errors.New("runner identity lost")
		}
		return nil
	}}
	h, l, _ := fixture(t, cfg)
	st := h.stateFor("s")
	old := &captureSink{}
	h.attachClient(st, old)
	for range 2 {
		if err := h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.done"}); err != nil {
			t.Fatal(err)
		}
	}
	winner := &captureSink{}
	h.HandleResume(context.Background(), "s", winner, &sessionpb.ResumeRequest{SessionId: "s", ResumeToken: "bad"})
	e, _ := l.Current(context.Background(), "s")
	if e.Epoch != 1 {
		t.Fatal("unauthorized bump")
	}
	h.HandleResume(context.Background(), "s", winner, &sessionpb.ResumeRequest{SessionId: "s", ResumeToken: "secret", LastAckedSeq: 1})
	got := winner.all()
	if len(got) != 3 || got[1].Kind != EventResumed || got[2].Seq != 2 {
		t.Fatalf("resume replay: %+v", got)
	}
	if old.all()[2].Kind != EventTakenOver {
		t.Fatal("old client not displaced")
	}
	if err := h.ingestClient("s", old, &sessionpb.Envelope{Kind: "session.update"}, LaneDelta); !errors.Is(err, errDisplaced) {
		t.Fatal("displaced client can write")
	}
	if err := h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 2, Kind: "response.done"}); err != nil {
		t.Fatal(err)
	}
	got = winner.all()
	if got[3].Seq != 3 || got[3].SessionClockNs <= got[2].SessionClockNs {
		t.Fatal("clock/sequence reset on resume")
	}
}

func TestMeteringFencedAndNotSentToClient(t *testing.T) {
	var got []*meteringpb.SessionProgress
	h, _, _ := fixture(t, Config{MeteringSink: func(_ context.Context, tick *meteringpb.SessionProgress) error { got = append(got, tick); return nil }})
	sink := &captureSink{}
	st := h.stateFor("s")
	h.attachClient(st, sink)
	tick := &meteringpb.SessionProgress{SessionId: "s", LeaseEpoch: 1, Kind: "active_seconds", SeqStart: 1, SeqEnd: 1, Value: 1}
	raw, _ := protojson.Marshal(tick)
	for _, ep := range []uint64{0, 1} {
		_ = h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: ep, Kind: "session_progress", PayloadJson: raw})
	}
	if len(got) != 1 || got[0].GatewayId == "" || len(sink.all()) != 0 {
		t.Fatal("metering fencing or routing failed")
	}
}

func TestWebSocketRelay(t *testing.T) {
	h, _, mesh := fixture(t, Config{})
	mux := http.NewServeMux()
	mux.Handle(LegacyRealtimeRoute, NewTerminus(h, slog.Default()))
	server := httptest.NewServer(mux)
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+server.URL[4:]+"/v1/legacy-realtime/s", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"input_audio_buffer.append","audio":"AA=="}`)); err != nil {
		t.Fatal(err)
	}
	env, err := mesh.RunNext(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if env.LeaseEpoch != 1 || env.Seq == 0 || env.SessionClockNs == 0 {
		t.Fatal("missing stamps")
	}
	if err := mesh.RunSend(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.done", PayloadJson: []byte(`{}`)}); err != nil {
		t.Fatal(err)
	}
	_, raw, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	if event["seq"] == nil || event["lease_epoch"] != float64(1) {
		t.Fatal("client cannot dedupe")
	}
}

func TestPythonRunnerIntegration(t *testing.T) {
	python := os.Getenv("SEMA_TEST_PYTHON")
	if python == "" {
		t.Skip("SEMA_TEST_PYTHON unset; make test-wave2 enables cross-language slice")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	env := append(os.Environ(), "PYTHONPATH="+root+"/protocol/python:"+root+"/adapters/src:"+root+"/runner/src")
	m, err := NewProcessMesh(ctx, python, []string{"-m", "semaphore_runner.testing", "--fake", "--session", "s", "--runner", "r", "--profile", root + "/adapters/profiles/fake_duplex.yaml", "--snapshots", t.TempDir()}, env)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	ledger := directory.NewMemLedger()
	lease, err := ledger.TryBump(ctx, "s", 0, directory.ReasonSessionCreate, "a", "r", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := m.ConfirmLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	h := NewHub(Config{AuthorizeResume: func(context.Context, string, string) error { return nil }, RebindRunner: m.ConfirmLease}, ledger, func(string) (RunnerLink, RunnerSource) { return m, m }, nil, nil)
	defer h.Close()
	if err := h.Prime(ctx, "s"); err != nil {
		t.Fatal(err)
	}
	if _, err := h.BindLink("s"); err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{}
	h.attachClient(h.stateFor("s"), sink)
	for _, raw := range []string{`{"type":"input_audio_buffer.append","audio":"AA=="}`, `{"type":"input_audio_buffer.commit"}`} {
		if err := h.HandleClientFrame("s", []byte(raw)); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	var audio *sessionpb.Envelope
wait:
	for {
		select {
		case <-deadline:
			t.Fatal("Python output never reached gateway")
		case <-ticker.C:
			for _, e := range sink.all() {
				if e.Kind == "response.output_audio.delta" {
					audio = e
					break wait
				}
			}
		}
	}
	ack := &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: EventPlaybackAck, PlatformEvent: &sessionpb.Envelope_PlaybackAck{PlaybackAck: &sessionpb.PlaybackAck{ChunkStartSeq: audio.Seq, ChunkEndSeq: audio.Seq, PlayedThroughClockNs: audio.SessionClockNs}}}
	if err := m.Send(ctx, ack); err != nil {
		t.Fatal(err)
	}
	winner := &captureSink{}
	h.HandleResume(ctx, "s", winner, &sessionpb.ResumeRequest{SessionId: "s", LastAckedSeq: audio.Seq})
	if winner.all()[0].Kind != EventResumed {
		t.Fatalf("resume failed: %+v", winner.all())
	}
}

func BenchmarkGatewayPerimeter(b *testing.B) {
	h := NewHub(Config{}, directory.NewMemLedger(), nil, nil, nil)
	defer h.Close()
	if _, err := h.DevCreateSession(context.Background(), "s"); err != nil {
		b.Fatal(err)
	}
	raw := []byte(`{"type":"input_audio_buffer.append","audio":"AA=="}`)
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		if err := h.HandleClientFrame("s", raw); err != nil {
			b.Fatal(err)
		}
	}
}

func TestPerimeterP99Budget(t *testing.T) {
	h := NewHub(Config{}, directory.NewMemLedger(), nil, nil, nil)
	defer h.Close()
	if _, err := h.DevCreateSession(context.Background(), "s"); err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"type":"input_audio_buffer.append","audio":"AA=="}`)
	samples := make([]time.Duration, 10000)
	for i := range samples {
		start := time.Now()
		if err := h.HandleClientFrame("s", raw); err != nil {
			t.Fatal(err)
		}
		samples[i] = time.Since(start)
	}
	sort.Slice(samples, func(i, j int) bool { return samples[i] < samples[j] })
	p99 := samples[len(samples)*99/100]
	t.Logf("local gateway perimeter p99=%s (small audio event)", p99)
	if p99 > time.Millisecond {
		t.Fatalf("perimeter p99 budget exceeded: %s", p99)
	}
}

func TestResumeDoesNotReplayUnheardAudio(t *testing.T) {
	h, _, _ := fixture(t, Config{AuthorizeResume: func(context.Context, string, string) error { return nil }, RebindRunner: func(context.Context, directory.Epoch) error { return nil }})
	st := h.stateFor("s")
	if err := h.deliver(context.Background(), st, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "response.output_audio.delta", PayloadJson: []byte(`{"delta":"AA=="}`)}); err != nil {
		t.Fatal(err)
	}
	sink := &captureSink{}
	h.HandleResume(context.Background(), "s", sink, &sessionpb.ResumeRequest{SessionId: "s"})
	frames := sink.all()
	if frames[0].Kind != EventResumed {
		t.Fatal("resume refused")
	}
	for _, e := range frames[1:] {
		if e.Kind == "response.output_audio.delta" || e.LeaseEpoch != 2 {
			t.Fatal("unheard audio or old ownership replayed")
		}
	}
}

func TestControlSaturationFailsWithoutLosingEarlierAck(t *testing.T) {
	b := newSessionBuffer(1)
	m := &Metrics{}
	if !b.push(LaneControlAck, &sessionpb.Envelope{Seq: 1}, m) {
		t.Fatal("first ack refused")
	}
	if b.push(LaneControlAck, &sessionpb.Envelope{Seq: 2}, m) {
		t.Fatal("protected saturation hidden")
	}
	if b.pop().Seq != 1 || m.DropControlAck() != 1 {
		t.Fatal("earlier ack was evicted")
	}
}

func TestRingAndRebindPrecedence(t *testing.T) {
	ring := NewRing([]string{"a", "b", "c"}, 128)
	for _, id := range []string{"one", "two", "three"} {
		if ring.Owner(id) == "" || ring.Owner(id) != NewRing([]string{"c", "b", "a"}, 128).Owner(id) {
			t.Fatal("unstable pin")
		}
	}
	if NewRing(nil, 1).Owner("s") != "" {
		t.Fatal("empty ring owner")
	}
	cases := []struct {
		self, ring, dir string
		want            RebindDecision
	}{
		{"a", "a", "", RebindAcceptSelf},
		{"a", "b", "a", RebindAdoptSelf},
		{"a", "a", "b", RebindDeferPeer},
		{"a", "", "", RebindRejectUnknown},
	}
	for _, c := range cases {
		if DecideRebind(c.self, c.ring, c.dir) != c.want {
			t.Fatal("directory did not take precedence")
		}
	}
}

type regressingClock struct{ ns uint64 }

func (c *regressingClock) NowMonotonicNS() uint64 {
	if c.ns > 0 {
		c.ns--
	}
	return c.ns
}

func TestSessionClockSurvivesRegressingSource(t *testing.T) {
	stamp := newStreamStamp(&regressingClock{ns: 100})
	var seq, clock uint64
	for range 1000 {
		s, c := stamp.mint()
		if s <= seq || c <= clock {
			t.Fatal("nonmonotonic session identity")
		}
		seq, clock = s, c
	}
}

func TestClosedMeshNeverAcceptsOutput(t *testing.T) {
	mesh := NewInMemMesh(10)
	mesh.Close()
	for range 100 {
		if mesh.Send(context.Background(), &sessionpb.Envelope{}) != ErrLinkClosed {
			t.Fatal("closed ingress accepted")
		}
		if mesh.RunSend(context.Background(), &sessionpb.Envelope{}) != ErrLinkClosed {
			t.Fatal("closed egress accepted")
		}
	}
}

func TestTenantResumeCapAcrossSessions(t *testing.T) {
	h := NewHub(Config{TenantForSession: func(context.Context, string) (string, error) { return "tenant", nil }}, directory.NewMemLedger(), nil, nil, nil)
	defer h.Close()
	for range 100 {
		if !h.allowTenantResume(context.Background(), "different-session") {
			t.Fatal("premature rate limit")
		}
	}
	if h.allowTenantResume(context.Background(), "another-session") {
		t.Fatal("tenant storm bypassed cap through another session")
	}
}
