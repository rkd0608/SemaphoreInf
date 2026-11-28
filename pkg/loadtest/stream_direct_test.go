package loadtest

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSSECounterCountsDataEventsAcrossChunkBoundaries(t *testing.T) {
	var c sseCounter
	t0 := time.Unix(0, 0)
	c.feed([]byte("data: {\"a\":1}\n\ndat"), t0)
	c.feed([]byte("a: {\"a\":2}\n\n: comment\n\ndata: [DONE]\n\n"), t0.Add(100*time.Millisecond))
	if c.events != 2 || !c.first.Equal(t0) || !c.last.Equal(t0.Add(100*time.Millisecond)) {
		t.Fatalf("events=%d first=%v last=%v", c.events, c.first, c.last)
	}
	if rate := c.rate(); rate == nil || *rate != 10 {
		t.Fatalf("rate = %v, want 10 events/s over the 100 ms between the first and last event", rate)
	}
	// Events coalesced into the first read carry no span of their own: excluded from the rate,
	// so an arm whose first read bundles several events is not credited with free tokens.
	var coalesced sseCounter
	coalesced.feed([]byte("data: a\n\ndata: b\n\n"), t0)
	coalesced.feed([]byte("data: c\n\n"), t0.Add(100*time.Millisecond))
	if rate := coalesced.rate(); coalesced.events != 3 || rate == nil || *rate != 10 {
		t.Fatalf("coalesced first read: events=%d rate=%v, want 3 and 10", coalesced.events, rate)
	}
	if span := coalesced.spanMS(); span == nil || *span != 100 {
		t.Fatalf("span = %v, want 100 ms", span)
	}
	var single sseCounter
	single.feed([]byte("data: x\r\n\r\n"), t0)
	if single.events != 1 || single.rate() != nil || single.spanMS() != nil {
		t.Fatalf("one event has no rate: %+v", single)
	}
}

func sseWorkload(url string) Workload {
	w := streamWorkload(url)
	w.Sessions, w.Concurrency, w.ArrivalIntervalMS = 3, 1, 50
	w.Probe.FirstMedia = FirstMedia{TextContains: "token"}
	w.Probe.StreamTiming = true
	return w
}

func TestStreamTimingRecordsTTFTAndEventRate(t *testing.T) {
	url, _ := streamGateway(t, 10, "sse")
	rs, _ := ExecuteStream(context.Background(), sseWorkload(url), "key", nil)
	if o := outcomes(rs); o[OutcomeOK] != 3 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
	for _, r := range rs {
		tm := r.Timing
		if tm == nil || tm.TTFTMS == nil || *tm.TTFTMS <= 0 || tm.StreamEvents != 5 ||
			tm.StreamEventsPerS == nil || *tm.StreamEventsPerS <= 0 || tm.StreamSpanMS == nil {
			t.Fatalf("stream timing: %+v", tm)
		}
	}
	summary := summarizeTiming(rs)
	if summary == nil || summary.TTFT.Samples != 3 || summary.StreamEventsPerS.Samples != 3 {
		t.Fatalf("summary: %+v", summary)
	}
}

func TestDirectStreamEndpointAdmitsRemoteHTTPSAndLoopbackHTTPOnly(t *testing.T) {
	gateway := "https://api.example.test/v1/apps/llm/stream/v1/completions"
	for _, tc := range []struct {
		url string
		ok  bool
	}{
		{"https://89.169.122.240:8000/v1/completions", true},
		{"http://127.0.0.1:8000/v1/completions", true},
		{"http://89.169.122.240:8000/v1/completions", false},
		{"https://u:p@raw.example.test/v1/completions", false},
		{"https://raw.example.test/v1/completions?x=1", false},
		{"wss://raw.example.test/v1/completions", false},
		{gateway, false},
	} {
		w := sseWorkload(gateway)
		w.DirectStreamURL = tc.url
		if err := w.Validate(); (err == nil) != tc.ok {
			t.Errorf("%s: valid=%v, want %v (%v)", tc.url, err == nil, tc.ok, err)
		}
	}
	w := sseWorkload(gateway)
	w.DirectStreamURL = "https://raw.example.test/v1/completions"
	w.Probe.StreamTiming = false
	if w.Validate() == nil {
		t.Fatal("a direct stream comparison without stream_timing was accepted")
	}
	// Pairing is by index on first attempts: a reconnect profile would mix in replacements.
	w = sseWorkload(gateway)
	w.DirectStreamURL = "https://raw.example.test/v1/completions"
	if err := w.validateDirectStream(); err != nil {
		t.Fatal(err)
	}
	w.Profile = &Profile{Arrival: "fixed", Seed: 1}
	if w.validateDirectStream() == nil {
		t.Fatal("a direct stream comparison with a profile was accepted")
	}
}

// The direct pass posts the same request to a raw TLS server that knows nothing of the
// platform: no credential is sent and no session header comes back.
func TestCompareDirectStreamPairsTTFTOverTLS(t *testing.T) {
	raw := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("the direct arm sent a platform credential")
		}
		w.WriteHeader(http.StatusOK)
		for range 5 {
			_, _ = w.Write([]byte("data: {\"token\":\"hi\"}\n\n"))
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
	}))
	t.Cleanup(raw.Close)
	previous := http.DefaultTransport
	transport := previous.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: raw.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = previous })

	url, _ := streamGateway(t, 10, "sse")
	w := sseWorkload(url)
	w.DirectStreamURL = raw.URL + "/v1/completions"
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	platform, generator := ExecuteStream(context.Background(), w, "key", nil)
	out := CompareDirectStream(context.Background(), w, platform, generator)
	if out == nil || out.GeneratorBound || len(out.DirectSessions) != 3 || len(out.TTFTDeltas) != 3 ||
		out.TTFTDeltaDistribution.Samples != 3 {
		t.Fatalf("comparison: %+v", out)
	}
	for _, r := range out.DirectSessions {
		if r.Outcome != OutcomeOK || r.SessionID != "" || r.QueueWaitMS != 0 || r.Timing.StreamEvents != 5 {
			t.Fatalf("direct session: %+v", r)
		}
	}
	if !strings.HasPrefix(w.GatewayURL, "http://127.0.0.1") {
		t.Fatal("the platform arm must stay on the gateway")
	}
	if CompareDirectStream(context.Background(), streamWorkload(url), platform, generator) != nil {
		t.Fatal("a workload without a direct stream URL produced a comparison")
	}
}

// A gateway holds a streaming request while the app restarts (restart_after_session), so the
// answer's headers can take longer than any fixed cap. The client must wait as long as its
// admission dial allows, as the WebSocket path does, not give up at a fixed 10 s.
func TestStreamingWaitsForHeadersUntilTheDialDeadline(t *testing.T) {
	previous := streamHeaderWait
	streamHeaderWait = 100 * time.Millisecond // the cap the fix removes, shrunk for the test
	t.Cleanup(func() { streamHeaderWait = previous })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(400 * time.Millisecond) // the restart the gateway waits out
		w.Header().Set("X-Semaphore-Session-ID", "0123456789abcdef0123456789abcdef")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"token\":\"hi\"}\n\n"))
	}))
	t.Cleanup(srv.Close)
	w := streamWorkload(srv.URL + "/v1/apps/echo/stream")
	w.Sessions, w.Concurrency, w.DialTimeoutS = 1, 1, 3
	rs, _ := ExecuteStream(context.Background(), w, "key", nil)
	if len(rs) != 1 || rs[0].Outcome != OutcomeOK {
		t.Fatalf("a held request was abandoned before its dial deadline: %+v", rs)
	}
	if rs[0].QueueWaitMS < 350 {
		t.Fatalf("queue wait %.0f ms does not include the held time", rs[0].QueueWaitMS)
	}
}
