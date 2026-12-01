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

	"github.com/coder/websocket"
)

// fakeGateway admits up to capacity sessions and then behaves per mode.
func fakeGateway(t *testing.T, capacity int32, mode string) (string, *atomic.Int32) {
	t.Helper()
	var held, seq atomic.Int32
	var edgeRefusals atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// A balancer in front of a dead gateway: no session, no capacity code (ADR-095).
		if mode == "edge" && edgeRefusals.Add(1) <= 2 {
			http.Error(w, "bad gateway", http.StatusBadGateway)
			return
		}
		if held.Add(1) > capacity {
			held.Add(-1)
			// A gateway capacity refusal always names its reason (ADR-090).
			if mode == "retry_after" {
				w.Header().Set("Retry-After", "1")
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"ok":false,"error":"app capacity unavailable","code":"capacity_busy"}`))
			return
		}
		defer held.Add(-1)
		w.Header().Set("X-Semaphore-Session-ID", fmt.Sprintf("s%d", seq.Add(1)))
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer func() { _ = c.CloseNow() }()
		for n := 0; ; n++ {
			kind, data, err := c.Read(r.Context())
			if err != nil {
				return
			}
			switch {
			case mode == "silent":
				continue
			case mode == "close_after" && n == 2:
				_ = c.Close(websocket.StatusInternalError, "upstream went away")
				return
			case mode == "stall" && n > 1:
				continue // first media arrives, then the model goes quiet
			}
			_ = c.Write(r.Context(), kind, data)
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/apps/echo/sessions", &held
}

func workload(url string) Workload {
	return Workload{
		App: "echo", GatewayURL: url, Sessions: 3, Concurrency: 3, SessionSeconds: 0.6, DialTimeoutS: 5,
		Probe:  Probe{Media: []Message{{Base64: "AWF1ZGlv"}}, CadenceMS: 50, FirstMedia: FirstMedia{BinaryPrefixHex: "01"}, MaxGapMS: 300},
		Prices: Prices{GPUHourUSD: 4, ControlPlaneHourUSD: 0.5}, MinWarm: 1,
	}
}

func outcomes(rs []Result) map[string]int {
	m := map[string]int{}
	for _, r := range rs {
		m[r.Outcome]++
	}
	return m
}

func TestOverlappingSessionsAreMeasured(t *testing.T) {
	url, _ := fakeGateway(t, 10, "echo")
	rs := Run(context.Background(), workload(url), "key")
	if o := outcomes(rs); o[OutcomeOK] != 3 {
		t.Fatalf("outcomes %v", o)
	}
	for _, r := range rs {
		if r.SessionID == "" || r.FirstMediaMS <= 0 || r.Sent < 5 || r.Received < 5 || r.EndedAt.Before(r.UpgradedAt) {
			t.Fatalf("session not fully measured: %+v", r)
		}
	}
}

func TestQueueSaturationIsAttributedAsRefusal(t *testing.T) {
	url, _ := fakeGateway(t, 2, "echo")
	w := workload(url)
	w.Sessions, w.Concurrency = 4, 4
	rs := Run(context.Background(), w, "key")
	if o := outcomes(rs); o[OutcomeOK] != 2 || o[OutcomeRefused] != 2 {
		t.Fatalf("outcomes %v", o)
	}
	for _, r := range rs {
		if r.Outcome == OutcomeRefused && (r.SessionID != "" || !strings.Contains(r.Reason, "503")) {
			t.Fatalf("refusal not attributed: %+v", r)
		}
	}
}

func TestFailuresAreAttributed(t *testing.T) {
	for mode, want := range map[string]string{"close_after": OutcomeDisconnected, "silent": OutcomeNoMedia, "stall": OutcomeMediaStall} {
		url, _ := fakeGateway(t, 10, mode)
		w := workload(url)
		w.Sessions, w.Concurrency = 1, 1
		r := Run(context.Background(), w, "key")[0]
		if r.Outcome != want || r.Reason == "" {
			t.Fatalf("%s: got %s (%q), want %s", mode, r.Outcome, r.Reason, want)
		}
		if mode == "close_after" && r.CloseStatus != int(websocket.StatusInternalError) {
			t.Fatalf("lost the peer's actual close status: %+v", r)
		}
	}
	w := workload("ws://127.0.0.1:1/v1/apps/echo/sessions")
	w.Sessions, w.Concurrency, w.DialTimeoutS = 1, 1, 1
	if r := Run(context.Background(), w, "key")[0]; r.Outcome != OutcomeConnectError {
		t.Fatalf("unreachable gateway: %s", r.Outcome)
	}
}

func TestUsageReconciliationFindsMissingDuplicateAndUnattributed(t *testing.T) {
	start := time.Now()
	end := start.Add(time.Minute)
	results := []Result{
		{SessionID: "a", Outcome: OutcomeOK},
		{SessionID: "b", Outcome: OutcomeOK},
		{SessionID: "c", Outcome: OutcomeDisconnected},
		{Outcome: OutcomeRefused},
	}
	at := start.Add(time.Second)
	clean := []UsageRow{{SessionID: "a", App: "echo", SessionMinutes: 1, StartedAt: at}, {SessionID: "b", App: "echo", SessionMinutes: 2, StartedAt: at}, {SessionID: "c", App: "echo", SessionMinutes: 0.5, StartedAt: at}}
	if rep := Build(workload("ws://x"), "h", start, end, results, clean, nil); !rep.Usage.Clean || rep.Usage.Matched != 3 {
		t.Fatalf("clean usage judged dirty: %+v", rep.Usage)
	}
	dirty := []UsageRow{clean[0], clean[0], {SessionID: "zzz", App: "echo", StartedAt: at}, {SessionID: "other-app", App: "x", StartedAt: at}}
	rep := Build(workload("ws://x"), "h", start, end, results, dirty, nil)
	if rep.Usage.Clean || len(rep.Usage.Duplicate) != 1 || len(rep.Usage.Missing) != 2 || len(rep.Usage.Unattributed) != 1 {
		t.Fatalf("reconciliation missed a fault: %+v", rep.Usage)
	}
}

func TestCostKeepsIdleAndFailedCapacityInTheDenominator(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(time.Hour)
	results := []Result{{SessionID: "a", Outcome: OutcomeOK}, {SessionID: "b", Outcome: OutcomeDisconnected}}
	usage := []UsageRow{{SessionID: "a", App: "echo", SessionMinutes: 30, StartedAt: start}, {SessionID: "b", App: "echo", SessionMinutes: 10, StartedAt: start}}
	allocs := []Allocation{
		{App: "echo", State: "running", CreatedAt: start.Add(-time.Hour)},                                                 // warm all hour: 1h
		{App: "echo", State: "terminated", CreatedAt: start.Add(30 * time.Minute), UpdatedAt: end.Add(-15 * time.Minute)}, // 0.25h
		{App: "other", State: "running", CreatedAt: start},
	}
	rep := Build(workload("ws://x"), "h", start, end, results, usage, allocs)
	c := rep.Cost
	if c == nil || c.ReplicaHours != 1.25 || c.SuccessfulSessionMinutes != 30 {
		t.Fatalf("cost inputs %+v", c)
	}
	if want := (1.25*4 + 1*0.5) / 30; c.USDPerSuccessfulSessionMinute != want || c.WarmIdleUSDPerHour != 4 {
		t.Fatalf("cost %+v want per-minute %v", c, want)
	}
	if rep.Summary.SuccessRate != 0.5 || rep.Summary.Failures[OutcomeDisconnected] != 1 {
		t.Fatalf("summary %+v", rep.Summary)
	}
}

func TestWorkloadIsValidatedAndHashed(t *testing.T) {
	dir := t.TempDir()
	good := `{"app":"echo","gateway_url":"ws://g/v1/apps/echo/sessions","cluster":"c","sessions":2,"concurrency":1,"arrival_interval_ms":0,"session_seconds":1,"dial_timeout_s":5,"min_warm":1,"probe":{"setup":[],"media":[{"text":"hi"}],"cadence_ms":100,"first_media":{"text_contains":"hi"},"max_gap_ms":0},"prices":{"gpu_hour_usd":1,"control_plane_hour_usd":0}}`
	path := filepath.Join(dir, "w.json")
	_ = os.WriteFile(path, []byte(good), 0o600)
	if _, sha, err := Load(path); err != nil || len(sha) != 64 {
		t.Fatalf("valid workload refused: %v", err)
	}
	for _, bad := range []string{
		strings.Replace(good, `"text_contains":"hi"`, `"text_contains":"hi","binary_prefix_hex":"01"`, 1),
		strings.Replace(good, `"sessions":2`, `"sessions":0`, 1),
		strings.Replace(good, `"cadence_ms":100`, `"cadence_ms":100,"surprise":1`, 1),
	} {
		_ = os.WriteFile(path, []byte(bad), 0o600)
		if _, _, err := Load(path); err == nil {
			t.Fatalf("invalid workload accepted: %s", bad)
		}
	}
}

// ADR-090: a capacity refusal that names a retry time is retried within the dial deadline, as
// a production client would; one without it is reported as a refusal.
func TestCapacityRefusalsAreRetriedAfterTheirRetryAfter(t *testing.T) {
	url, _ := fakeGateway(t, 2, "retry_after")
	w := workload(url)
	w.Sessions, w.Concurrency = 4, 4
	rs := Run(context.Background(), w, "key")
	if o := outcomes(rs); o[OutcomeOK] != 4 {
		t.Fatalf("outcomes %v", o)
	}
	retried := 0
	for _, r := range rs {
		if r.CapacityRetries > 0 {
			retried++
			if r.QueueWaitMS < 900 {
				t.Fatalf("retried session queue wait %.0f ms does not include the Retry-After wait", r.QueueWaitMS)
			}
			if len(r.CapacityRefusals) != r.CapacityRetries || r.CapacityRefusals[0].Status != 503 || r.CapacityRefusals[0].RetryAfterMS < 1000 || r.CapacityRefusals[0].At.Before(r.RequestedAt) {
				t.Fatalf("capacity refusals not recorded one per retry with status and estimate: %+v", r.CapacityRefusals)
			}
		}
	}
	if retried != 2 {
		t.Fatalf("%d sessions retried, want 2", retried)
	}
}

// A session refused after admission is known to the client by the id in the refusal, and its
// zero-minute unconnected record matches it rather than counting as unattributed.
func TestUsageReconciliationMatchesRefusalAfterAdmission(t *testing.T) {
	start := time.Now()
	end := start.Add(time.Minute)
	at := start.Add(time.Second)
	results := []Result{{SessionID: "r", Outcome: OutcomeRefused, ExpectUnconnected: true}}
	usage := []UsageRow{{SessionID: "r", App: "echo", StartedAt: at, EndedAt: at, Unconnected: true}}
	rep := Build(workload("ws://x"), "h", start, end, results, usage, nil)
	if !rep.Usage.Clean || rep.Usage.Matched != 1 {
		t.Fatalf("refusal after admission not matched: %+v", rep.Usage)
	}
	if rep.Summary.Admission.Samples != 0 {
		t.Fatalf("a refused session's zero wait counted as an admission: %+v", rep.Summary.Admission)
	}
}

// ADR-095: an upgrade refused before any session existed is retried at once with a fresh
// credential, and counted apart from capacity retries.
func TestEdgeRefusalsAreRetriedQuickly(t *testing.T) {
	url, _ := fakeGateway(t, 4, "edge")
	w := workload(url)
	w.Sessions, w.Concurrency = 1, 1
	rs := Run(context.Background(), w, "key")
	if len(rs) != 1 || rs[0].Outcome != OutcomeOK || rs[0].EdgeRetries != 2 || rs[0].CapacityRetries != 0 {
		t.Fatalf("results %+v", rs)
	}
}

// A comparison run can turn the ADR-095 retry off to reproduce the behaviour before it.
func TestEdgeRetriesCanBeTurnedOffForComparison(t *testing.T) {
	url, _ := fakeGateway(t, 4, "edge")
	w := workload(url)
	w.Sessions, w.Concurrency, w.NoEdgeRetry = 1, 1, true
	rs := Run(context.Background(), w, "key")
	if len(rs) != 1 || rs[0].Outcome != OutcomeConnectError || rs[0].EdgeRetries != 0 || !strings.Contains(rs[0].Reason, "502") {
		t.Fatalf("results %+v", rs)
	}
}
