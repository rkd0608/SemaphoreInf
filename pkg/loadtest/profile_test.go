package loadtest

import (
	"context"
	"errors"
	"math"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

func TestSeededPoissonLengthsAndBehaviors(t *testing.T) {
	w := workload("ws://127.0.0.1")
	w.Sessions = 10000
	w.ArrivalIntervalMS, w.SessionSeconds = 20, 0
	w.Profile = &Profile{
		Seed: 30, Arrival: "poisson", AbandonPercent: 5, ReconnectPercent: 3,
		Length: &LengthDistribution{Kind: "lognormal", MinSeconds: 5, MedianSeconds: 180, P90Seconds: 480, MaxSeconds: 900},
	}
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	plan := w.plan()
	if !reflect.DeepEqual(plan, w.plan()) {
		t.Fatal("the same seed drew a different plan")
	}
	v := make([]float64, len(plan))
	counts := map[behavior]int{}
	for i, p := range plan {
		if p.duration < 5*time.Second || p.duration > 15*time.Minute || (i > 0 && p.offset < plan[i-1].offset) {
			t.Fatalf("invalid duration or arrival at %d", i)
		}
		v[i] = p.duration.Seconds()
		counts[p.behavior]++
	}
	d := distribution(v)
	meanMS := ms(plan[len(plan)-1].offset) / float64(len(plan)-1)
	if math.Abs(meanMS-20) > 1 || math.Abs(d.P50-180) > 10 || math.Abs(d.P99-900) > 1 ||
		counts[abandonSession] < 400 || counts[dropSession] < 220 {
		t.Fatalf("unexpected seeded workload mean=%.1f lengths=%+v behaviors=%v", meanMS, d, counts)
	}
}

func TestProfileBurstReportsGeneratorLimitsWithoutDialling(t *testing.T) {
	w := workload("ws://127.0.0.1")
	w.Sessions, w.Concurrency, w.ArrivalIntervalMS = 4, 1, 120
	w.Profile = &Profile{Arrival: "burst", BurstSize: 2}
	var ran atomic.Int32
	records, gen := runSchedule(t.Context(), w, func(ctx context.Context, r Result, _ time.Duration, _ behavior) Result {
		ran.Add(1)
		waitUntil(ctx, time.Now().Add(50*time.Millisecond))
		return r.finish(OutcomeOK, "")
	})
	if ran.Load() != 2 || gen.SkippedArrivals != 2 || !gen.GeneratorBound ||
		records[0].ScheduledAt != records[1].ScheduledAt || records[2].ScheduledAt.Sub(records[0].ScheduledAt) != 120*time.Millisecond {
		t.Fatalf("burst offered %d attempts; stats %+v", ran.Load(), gen)
	}
}

func TestScheduleCancellationInterruptsFutureArrival(t *testing.T) {
	w := workload("ws://127.0.0.1")
	w.Sessions, w.Concurrency, w.ArrivalIntervalMS = 2, 1, 60000
	w.Profile = &Profile{Arrival: "fixed"}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	records, _ := runSchedule(ctx, w, func(_ context.Context, r Result, _ time.Duration, _ behavior) Result {
		cancel()
		return r.finish(OutcomeOK, "")
	})
	if records[1].Outcome != OutcomeCancelled {
		t.Fatal("did not cancel pending arrival")
	}
}

func TestWebSocketProfileAbandonsAndReconnects(t *testing.T) {
	url, _ := fakeGateway(t, 8, "echo")
	w := workload(url)
	w.Sessions, w.Concurrency = 1, 1
	w.Profile = &Profile{Arrival: "fixed", AbandonPercent: 100}
	records, _ := Execute(t.Context(), w, "key", nil)
	if len(records) != 1 || records[0].Outcome != OutcomeAbandoned || records[0].Sent != 0 {
		t.Fatalf("abandonment: %+v", records)
	}
	w.Profile = &Profile{Arrival: "fixed", ReconnectPercent: 100, ReconnectDelayMS: 20}
	records, _ = Execute(t.Context(), w, "key", nil)
	if len(records) != 2 || records[0].Outcome != OutcomePlannedDrop || records[1].Outcome != OutcomeOK ||
		!records[1].StateLost || records[1].ReplacementOf != records[0].SessionID || records[0].SessionID == records[1].SessionID ||
		records[0].PlannedSeconds+records[1].PlannedSeconds != w.SessionSeconds {
		t.Fatalf("reconnect: %+v", records)
	}
}

func TestFailedAndDeniedMinutesUseDifferentInputs(t *testing.T) {
	start := time.Now()
	end := start.Add(10 * time.Minute)
	r := []Result{
		{SessionID: "a", Outcome: OutcomeDisconnected, PlannedSeconds: 300, HealthySeconds: 120, FirstInputAt: start, FirstMediaAt: start, FirstUsefulMS: 90},
		{Outcome: OutcomeRefused, PlannedSeconds: 240},
		{SessionID: "b", Outcome: OutcomeAbandoned, PlannedSeconds: 240, ExpectUnconnected: true},
		{Outcome: OutcomeGeneratorLimited, PlannedSeconds: 300},
	}
	rows := []UsageRow{{SessionID: "a", App: "echo", Reason: "replica_lost"}, {SessionID: "b", App: "echo", Unconnected: true}}
	report := Build(workload("ws://127.0.0.1"), "hash", start, end, r, rows, nil)
	if s := report.Summary; s.FailedMinutes != 3 || s.DeniedMinutes != 4 || s.PlannedAbandons != 1 || s.Offered != 2 ||
		s.FirstUseful.P99 != 90 || s.FirstUseful.Samples != 1 || !report.Generator.GeneratorBound || !report.Usage.Clean {
		t.Fatalf("report: %+v", report)
	}
	rows[1].Unconnected = false
	report = Build(workload("ws://127.0.0.1"), "hash", start, end, r, rows, nil)
	if report.Usage.Clean || !reflect.DeepEqual(report.Usage.UnexpectedConnected, []string{"b"}) {
		t.Fatalf("metered abandoned WebRTC session: %+v", report.Usage)
	}
}

func TestGeneratorThresholdsIncludeMissedTicks(t *testing.T) {
	var h lateness
	h.record(0, 98)
	h.record(11*time.Millisecond, 1)
	h.record(2*time.Second, 1)
	r := []Result{{sendLateness: &h, MissedSendTicks: 1}}
	if g := generatorStats(r, nil); !g.GeneratorBound || g.SendLatenessP99 != 11 || g.MissedSendTicks != 1 {
		t.Fatalf("send health: %+v", g)
	}
	cpu := 71.0
	if g := generatorStats(nil, &cpu); !g.GeneratorBound {
		t.Fatalf("CPU saturation ignored: %+v", g)
	}
}

func TestFreshReconnectCannotReuseASettledIdentity(t *testing.T) {
	start := time.Now()
	records := []Result{{SessionID: "same", Outcome: OutcomePlannedDrop}, {SessionID: "same", Outcome: OutcomeOK}}
	rows := []UsageRow{{SessionID: "same", App: "echo"}}
	usage := Build(workload("ws://127.0.0.1"), "hash", start, start.Add(time.Second), records, rows, nil).Usage
	if usage.Clean || !reflect.DeepEqual(usage.DuplicateAttemptIDs, []string{"same"}) {
		t.Fatalf("replacement reused a settled session identity: %+v", usage)
	}
}

func TestDisconnectedGrantDoesNotLeakInReport(t *testing.T) {
	w := workload("ws://127.0.0.1")
	w.Sessions, w.Concurrency = 1, 1
	got, _ := Execute(t.Context(), w, "", func(context.Context) (string, error) {
		return "", errors.New("private fixture credential")
	})
	if got[0].Reason != "session grant issuance failed" {
		t.Fatal("grant failure was not redacted")
	}
}
