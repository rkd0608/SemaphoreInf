package loadtest

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

func explicitWorkload() Workload {
	w := workload("ws://127.0.0.1")
	w.Sessions, w.Concurrency, w.SessionSeconds, w.ArrivalIntervalMS = 2, 1, 0, 0
	w.Arrivals = []Arrival{{OffsetMS: 0, DurationMS: 30000}, {OffsetMS: 100, DurationMS: 180000}}
	return w
}

func TestExplicitArrivalValidationAndTransportPlans(t *testing.T) {
	w := explicitWorkload()
	if err := w.Validate(); err != nil {
		t.Fatal(err)
	}
	want := w.plan()
	for _, transport := range []string{"websocket", "http_stream", "webrtc"} {
		w := explicitWorkload()
		w.Transport = transport
		switch transport {
		case "http_stream":
			w.GatewayURL = "https://example.test"
			w.Probe = Probe{Request: &Message{Text: "{}"}, FirstMedia: FirstMedia{TextContains: "data:"}}
		case "webrtc":
			w.GatewayURL, w.Organization = "https://example.test", "org"
			w.Probe = Probe{Media: []Message{{Text: "red"}}, CadenceMS: 20}
		}
		if err := w.Validate(); err != nil || !reflect.DeepEqual(w.plan(), want) {
			t.Fatalf("%s changed offered work: %v", transport, err)
		}
	}
	for name, mutate := range map[string]func(*Workload){
		"profile":       func(w *Workload) { w.Profile = &Profile{Arrival: "fixed"} },
		"interval":      func(w *Workload) { w.ArrivalIntervalMS = 1 },
		"length":        func(w *Workload) { w.SessionSeconds = 1 },
		"empty":         func(w *Workload) { w.Arrivals = []Arrival{} },
		"missing":       func(w *Workload) { w.Arrivals = w.Arrivals[:1] },
		"negative":      func(w *Workload) { w.Arrivals[0].OffsetMS = -1 },
		"unordered":     func(w *Workload) { w.Arrivals[0].OffsetMS = 101 },
		"zero duration": func(w *Workload) { w.Arrivals[0].DurationMS = 0 },
		"unbounded":     func(w *Workload) { w.Arrivals[1].DurationMS = 24 * 3600 * 1000 },
		"overflow":      func(w *Workload) { w.Arrivals[1].OffsetMS = 1<<63 - 1 },
	} {
		t.Run(name, func(t *testing.T) {
			w := explicitWorkload()
			mutate(&w)
			if w.Validate() == nil {
				t.Fatal("accepted an ambiguous or unbounded schedule")
			}
		})
	}
}

func TestExplicitArrivalsNeverStretchUnderBackpressure(t *testing.T) {
	w := explicitWorkload()
	w.Arrivals[1].OffsetMS = 0
	results, gen := runSchedule(t.Context(), w, func(ctx context.Context, r Result, duration time.Duration, action behavior) Result {
		if duration != 30*time.Second || action != serveSession {
			t.Error("changed offered length or behavior")
		}
		waitUntil(ctx, time.Now().Add(20*time.Millisecond))
		return r.finish(OutcomeOK, "")
	})
	if len(results) != 2 || results[1].Outcome != OutcomeGeneratorLimited || gen.SkippedArrivals != 1 || !gen.GeneratorBound ||
		!results[0].ScheduledAt.Equal(results[1].ScheduledAt) || results[1].PlannedSeconds != 180 || gen.ArrivalSamples != 1 {
		t.Fatalf("offered work was hidden or delayed: %+v %+v", results, gen)
	}
	report := Build(w, "workload", time.Now(), time.Now(), results, nil, nil)
	if report.ArrivalSHA256 != w.ArrivalSHA256() {
		t.Fatal("report lost schedule identity")
	}
}

func TestExplicitArrivalCancellationAndLateness(t *testing.T) {
	w := explicitWorkload()
	w.Arrivals[1].OffsetMS = 3600000
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	rows, _ := runSchedule(ctx, w, func(_ context.Context, r Result, _ time.Duration, _ behavior) Result {
		cancel()
		return r.finish(OutcomeOK, "")
	})
	if rows[1].Outcome != OutcomeCancelled || rows[1].ArrivalLatenessMS != nil {
		t.Fatal("cancelled arrival looked executed")
	}
	delay := 11.0
	stats := generatorStats([]Result{{ArrivalLatenessMS: &delay}}, nil)
	if stats.ArrivalLatenessP99 != 11 || stats.ArrivalSamples != 1 || !stats.GeneratorBound {
		t.Fatal("late arrivals were not reported")
	}
	w = workload("ws://127.0.0.1")
	w.Sessions, w.Concurrency = 1, 1
	rows, gen := runSchedule(t.Context(), w, func(_ context.Context, r Result, _ time.Duration, _ behavior) Result { return r.finish(OutcomeOK, "") })
	if rows[0].ArrivalLatenessMS != nil || gen.ArrivalSamples != 0 || w.ArrivalSHA256() != "" {
		t.Fatal("legacy slot waiting was mislabeled as open-loop lateness")
	}
}

func TestExplicitArrivalCanonicalHash(t *testing.T) {
	w := explicitWorkload()
	data, _ := json.Marshal(w.Arrivals)
	if string(data) != `[{"offset_ms":0,"duration_ms":30000},{"offset_ms":100,"duration_ms":180000}]` || len(w.ArrivalSHA256()) != 64 {
		t.Fatal("changed canonical schedule encoding")
	}
	sha := w.ArrivalSHA256()
	w.MinWarm++
	if sha != w.ArrivalSHA256() {
		t.Fatal("capacity setting changed offered work hash")
	}
	w.Arrivals[1].DurationMS++
	if sha == w.ArrivalSHA256() {
		t.Fatal("changed offered work kept the same hash")
	}
}

func TestExplicitArrivalBrowserReplyRetainsGeneratorEvidence(t *testing.T) {
	delay := 12.5
	r := Result{Index: 1, Attempt: 1, PlannedSeconds: 30, ArrivalLatenessMS: &delay, ScheduledAt: time.Now()}
	got := applyBrowserReply(r, browserReply{Result: Result{Outcome: OutcomeOK}})
	if got.ArrivalLatenessMS == nil || *got.ArrivalLatenessMS != delay || got.PlannedSeconds != 30 || !got.ScheduledAt.Equal(r.ScheduledAt) {
		t.Fatal("browser reply lost frozen schedule or generator lateness")
	}
}

// Plan 31 M0: every attempt, including ones that never started, is handed to OnResult as it
// finishes, one at a time, so a run that dies before its report still leaves evidence.
func TestScheduleReportsEachAttemptAsItFinishes(t *testing.T) {
	w := explicitWorkload()
	w.Arrivals[1].OffsetMS = 0
	var seen []Result
	inside := 0
	w.OnResult = func(r Result) {
		inside++
		if inside != 1 {
			t.Error("OnResult ran concurrently")
		}
		seen = append(seen, r)
		inside--
	}
	results, _ := runSchedule(t.Context(), w, func(ctx context.Context, r Result, _ time.Duration, _ behavior) Result {
		waitUntil(ctx, time.Now().Add(20*time.Millisecond))
		return r.finish(OutcomeOK, "")
	})
	if len(seen) != len(results) || len(seen) != 2 {
		t.Fatalf("reported %d of %d attempts", len(seen), len(results))
	}
	outcomes := map[string]int{}
	for _, r := range seen {
		outcomes[r.Outcome]++
	}
	if outcomes[OutcomeOK] != 1 || outcomes[OutcomeGeneratorLimited] != 1 {
		t.Fatalf("reported outcomes %v", outcomes)
	}
}
