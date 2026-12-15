package loadtest

import (
	"net/http"
	"testing"
)

func TestParseServerSetupKeepsOnlyTheGatewaysKnownStages(t *testing.T) {
	header := http.Header{"Server-Timing": {
		"app;dur=7, sema-admission;dur=25.5;desc=x",
		"sema-upstream;desc=\"y\";dur=40.125, sema-unknown;dur=1, sema-tls;dur=-1, sema-total;dur=abc, sema-connect",
	}}
	got := parseServerSetup(header)
	want := map[string]float64{"admission": 25.5, "upstream": 40.125}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for stage, ms := range want {
		if got[stage] != ms {
			t.Fatalf("%s: got %v, want %v", stage, got[stage], ms)
		}
	}
	if parseServerSetup(http.Header{}) != nil || parseServerSetup(http.Header{"Server-Timing": {"app;dur=1"}}) != nil {
		t.Fatal("no gateway stages must parse to nil")
	}
}

func TestSummarizeTimingReportsEachSetupStage(t *testing.T) {
	results := []Result{
		{ServerSetupMS: map[string]float64{"admission": 10, "total": 50}},
		{ServerSetupMS: map[string]float64{"admission": 30, "total": 70}},
		{},
	}
	summary := summarizeTiming(results)
	if summary == nil || len(summary.ServerSetup) != 2 {
		t.Fatalf("summary: %+v", summary)
	}
	if d := summary.ServerSetup["admission"]; d.Samples != 2 || d.Max != 30 {
		t.Fatalf("admission distribution: %+v", d)
	}
	if summarizeTiming([]Result{{}}) != nil {
		t.Fatal("no samples must summarize to nil")
	}
}

func TestParseAdmissionAttemptTimings(t *testing.T) {
	got := parseServerSetup(http.Header{"Server-Timing": {"sema-admission;dur=6300, sema-admission_db;dur=30, sema-admission_attempt_max;dur=12"}})
	if got["admission"] != 6300 || got["admission_db"] != 30 || got["admission_attempt_max"] != 12 {
		t.Fatal(got)
	}
}
