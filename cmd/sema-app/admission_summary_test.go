package main

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fakeAdmissionCounts struct {
	counts   appdir.AdmissionCounts
	accruals int64
	starts   int64
}

func (f *fakeAdmissionCounts) AdmissionCounts() appdir.AdmissionCounts { return f.counts }
func (f *fakeAdmissionCounts) AccrualFailures() int64                  { return f.accruals }
func (f *fakeAdmissionCounts) StartsUnrecorded() int64                 { return f.starts }

// The summary logs per-interval deltas and the capacity refusal ratio in percent; the field
// names are the CloudWatch metric filters' interface.
func TestAdmissionSummaryLogsDeltasAndRefusalRatio(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	src := &fakeAdmissionCounts{counts: appdir.AdmissionCounts{Admitted: 10, CapacityRefused: 2}}
	s := admissionSummary{gateway: src, accruals: src}
	s.log(log) // first pass sets the baseline
	src.counts = appdir.AdmissionCounts{Admitted: 13, CapacityRefused: 3 + 2, OtherRefused: 1, BreakerOpened: 1, FailoverRetries: 4}
	src.accruals, src.starts = 7, 2
	buf.Reset()
	s.log(log)
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err, buf.String())
	}
	want := map[string]float64{
		"admitted": 3, "capacity_refused": 3, "other_refused": 1, "breaker_opened": 1,
		"failover_retries": 4, "accrual_failures": 7, "capacity_refusal_pct": 50,
		"billing_start_unrecorded": 2,
	}
	if line["msg"] != admissionSummaryMessage {
		t.Fatalf("msg %v", line["msg"])
	}
	for k, v := range want {
		if line[k] != v {
			t.Fatalf("%s = %v, want %v (%s)", k, line[k], v, buf.String())
		}
	}
}

// No admissions in the interval answers a zero ratio rather than dividing by zero.
func TestAdmissionSummaryIdleIntervalIsZero(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	s := admissionSummary{gateway: &fakeAdmissionCounts{}}
	s.log(log)
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["capacity_refusal_pct"] != float64(0) || line["accrual_failures"] != float64(0) {
		t.Fatalf("%s", buf.String())
	}
}
