package loadtest

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// streamGateway is a streaming admission stub: it answers with the platform's session header
// and streams per mode, through the same route shape the real gateway serves.
func streamGateway(t *testing.T, capacity int32, mode string) (string, *atomic.Int32) {
	t.Helper()
	var held, seq atomic.Int32
	var edgeRefusals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" {
			http.Error(w, "credential required", http.StatusUnauthorized)
			return
		}
		// A balancer in front of a dead gateway: no session, no capacity code (ADR-095).
		if mode == "edge" && edgeRefusals.Add(1) <= 2 {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		if held.Add(1) > capacity {
			held.Add(-1)
			w.Header().Set("Retry-After", "1")
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false,"error":"app capacity unavailable","code":"capacity_busy"}`))
			return
		}
		defer held.Add(-1)
		w.Header().Set("X-Semaphore-Session-ID", fmt.Sprintf("%032x", seq.Add(1)))
		w.WriteHeader(http.StatusOK)
		flush := func() {
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
		}
		flush()
		switch mode {
		case "tokens", "edge":
			for range 3 {
				_, _ = w.Write([]byte(`{"token":"hi"}`))
				flush()
				time.Sleep(40 * time.Millisecond)
			}
		case "sse":
			// An OpenAI-style server-sent event stream: one data event per token, then [DONE].
			for range 5 {
				_, _ = w.Write([]byte("data: {\"token\":\"hi\"}\n\n"))
				flush()
				time.Sleep(20 * time.Millisecond)
			}
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			flush()
		case "endless":
			for {
				if _, err := w.Write([]byte(`{"token":"hi"}`)); err != nil {
					return
				}
				flush()
				time.Sleep(20 * time.Millisecond)
			}
		case "silent":
			<-r.Context().Done() // headers arrive, the model never answers a byte
		case "cut":
			_, _ = w.Write([]byte(`{"token":"hi"}`))
			flush()
			// Abort without the chunked terminator: the app died mid-stream.
			panic(http.ErrAbortHandler)
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/v1/apps/echo/stream", &held
}

func streamWorkload(url string) Workload {
	return Workload{
		App: "echo", Transport: "http_stream", GatewayURL: url, Sessions: 3, Concurrency: 3,
		SessionSeconds: 0.6, DialTimeoutS: 5, MinWarm: 1,
		Probe:  Probe{Request: &Message{Text: `{"prompt":"hi"}`}, FirstMedia: FirstMedia{TextContains: "hi"}, MaxGapMS: 300},
		Prices: Prices{GPUHourUSD: 4, ControlPlaneHourUSD: 0.5},
	}
}

func TestStreamingWorkloadIsValidated(t *testing.T) {
	good := `{"app":"echo","transport":"http_stream","gateway_url":"http://127.0.0.1:9/v1/apps/echo/stream","cluster":"c","sessions":2,"concurrency":1,"arrival_interval_ms":0,"session_seconds":1,"dial_timeout_s":5,"min_warm":1,"probe":{"request":{"text":"hi"},"first_media":{"text_contains":"hi"},"max_gap_ms":100},"prices":{"gpu_hour_usd":1,"control_plane_hour_usd":0}}`
	dir := t.TempDir()
	path := filepath.Join(dir, "w.json")
	_ = os.WriteFile(path, []byte(good), 0o600)
	if _, sha, err := Load(path); err != nil || len(sha) != 64 {
		t.Fatalf("valid http_stream workload refused: %v", err)
	}
	for name, bad := range map[string]string{
		"ws scheme":     strings.Replace(good, "http://127.0.0.1:9", "ws://127.0.0.1:9", 1),
		"no request":    strings.Replace(good, `"request":{"text":"hi"},`, "", 1),
		"media present": strings.Replace(good, `"request":{"text":"hi"}`, `"request":{"text":"hi"},"media":[{"text":"hi"}]`, 1),
		"cadence":       strings.Replace(good, `"request":{"text":"hi"}`, `"request":{"text":"hi"},"cadence_ms":100`, 1),
		"profile":       strings.Replace(good, `"min_warm":1`, `"min_warm":1,"profile":{"length":[1,1],"reconnect_delay_ms":10}`, 1),
		"two matchers":  strings.Replace(good, `"text_contains":"hi"`, `"text_contains":"hi","binary_prefix_hex":"01"`, 1),
	} {
		_ = os.WriteFile(path, []byte(bad), 0o600)
		if _, _, err := Load(path); err == nil {
			t.Fatalf("invalid http_stream workload accepted (%s)", name)
		}
	}
	// A request on a WebSocket workload is refused.
	_ = os.WriteFile(path, []byte(strings.Replace(good, `"transport":"http_stream"`, "", 1)), 0o600)
	if _, _, err := Load(path); err == nil {
		t.Fatal("request accepted on a WebSocket workload")
	}
}

func TestStreamingSessionsMatchChunksAndSettle(t *testing.T) {
	url, held := streamGateway(t, 10, "tokens")
	w := streamWorkload(url)
	rs, generator := ExecuteStream(context.Background(), w, "key", nil)
	if o := outcomes(rs); o[OutcomeOK] != 3 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
	for _, r := range rs {
		if r.SessionID == "" || r.Sent != 1 || r.Received < 1 || r.FirstMediaMS <= 0 || r.FirstUsefulMS < 0 {
			t.Fatalf("session observation: %+v", r)
		}
		if r.HealthySeconds <= 0 {
			t.Fatalf("healthy seconds: %+v", r)
		}
	}
	if held.Load() != 0 {
		t.Fatalf("sessions left held: %d", held.Load())
	}
	if generator.SendSamples != 0 {
		t.Fatalf("the generator counted sends for one-shot requests: %+v", generator)
	}
}

func TestStreamingSessionWithNoMatchingChunkReportsNoMedia(t *testing.T) {
	url, _ := streamGateway(t, 10, "tokens")
	w := streamWorkload(url)
	w.Probe.FirstMedia = FirstMedia{TextContains: "never-sent"}
	w.Sessions, w.Concurrency = 1, 1
	rs, _ := ExecuteStream(context.Background(), w, "key", nil)
	if o := outcomes(rs); o[OutcomeNoMedia] != 1 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
}

func TestStreamingSessionEndsByThePlannedSeconds(t *testing.T) {
	url, _ := streamGateway(t, 10, "endless")
	w := streamWorkload(url)
	w.Sessions, w.Concurrency, w.SessionSeconds = 1, 1, 0.4
	rs, _ := ExecuteStream(context.Background(), w, "key", nil)
	if o := outcomes(rs); o[OutcomeOK] != 1 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
	r := rs[0]
	if !r.ServiceEndedAt.After(r.UpgradedAt) || r.Received < 2 {
		t.Fatalf("endless stream not held to its seconds: %+v", r)
	}
}

func TestStreamingSilenceBeforeAnyByteIsNoMedia(t *testing.T) {
	url, _ := streamGateway(t, 10, "silent")
	w := streamWorkload(url)
	w.Sessions, w.Concurrency, w.SessionSeconds = 1, 1, 0.4
	rs, _ := ExecuteStream(context.Background(), w, "key", nil)
	if o := outcomes(rs); o[OutcomeNoMedia] != 1 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
}

func TestStreamingAppDyingMidStreamIsDisconnected(t *testing.T) {
	url, _ := streamGateway(t, 10, "cut")
	w := streamWorkload(url)
	w.Sessions, w.Concurrency = 1, 1
	rs, _ := ExecuteStream(context.Background(), w, "key", nil)
	if o := outcomes(rs); o[OutcomeDisconnected] != 1 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
}

func TestStreamingRefusalsRetryLikeWebSocketSessions(t *testing.T) {
	// An edge refusal before any session is retried at once with a fresh grant (ADR-095).
	url, _ := streamGateway(t, 10, "edge")
	w := streamWorkload(url)
	w.Sessions, w.Concurrency = 1, 1
	issue := func(context.Context) (string, error) { return "sg_" + strings.Repeat("ab", 32), nil }
	rs, _ := ExecuteStream(context.Background(), w, "", issue)
	if len(rs) != 1 || rs[0].Outcome != OutcomeOK || rs[0].EdgeRetries != 2 || rs[0].CapacityRetries != 0 {
		t.Fatalf("edge retry results: %+v", rs)
	}
	// A capacity refusal that names a retry time is retried within the dial deadline (ADR-090).
	capacityURL, _ := streamGateway(t, 1, "tokens")
	capacity := streamWorkload(capacityURL)
	capacity.Sessions, capacity.Concurrency, capacity.SessionSeconds = 2, 2, 0.2
	rs, _ = ExecuteStream(context.Background(), capacity, "key", nil)
	if o := outcomes(rs); o[OutcomeOK] != 2 {
		t.Fatalf("outcomes %v: %+v", o, rs)
	}
	retried := 0
	for _, r := range rs {
		if r.CapacityRetries > 0 {
			retried++
			if len(r.CapacityRefusals) != r.CapacityRetries || r.CapacityRefusals[0].Status != 503 {
				t.Fatalf("capacity refusal not recorded: %+v", r.CapacityRefusals)
			}
			if r.QueueWaitMS < 900 {
				t.Fatalf("retried session queue wait %.0f ms does not include the Retry-After wait", r.QueueWaitMS)
			}
		}
	}
	if retried != 1 {
		t.Fatalf("%d sessions retried, want 1", retried)
	}
}

// Plan 31 M0 curves: vLLM sends its response headers together with the first token, so first
// media timed from the headers read ~0.02 ms. It is timed from the request's send instead.
func TestStreamFirstMediaCountsFromTheRequestSend(t *testing.T) {
	const think = 60 * time.Millisecond
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(think) // the model works before the first token and the headers leave together
		w.Header().Set("X-Semaphore-Session-ID", fmt.Sprintf("%032x", 1))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"token":"hi"}`))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
	}))
	defer srv.Close()
	w := streamWorkload(srv.URL)
	w.Sessions, w.Concurrency = 1, 1
	rs, _ := ExecuteStream(context.Background(), w, "key", nil)
	if len(rs) != 1 || rs[0].Outcome != OutcomeOK {
		t.Fatalf("result %+v", rs)
	}
	if got := rs[0].FirstMediaMS; got < float64(think.Milliseconds())*0.9 {
		t.Fatalf("first media %.3f ms, want at least the %v before the first token", got, think)
	}
}
