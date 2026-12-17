package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fixedHealth struct {
	h   appdir.HealthSummary
	err error
}

func (f fixedHealth) HealthSummary(context.Context, time.Duration, time.Duration) (appdir.HealthSummary, error) {
	return f.h, f.err
}

// The alarm metric filters match this line's message and read its numeric fields as JSON.
func TestHealthSummaryLineMatchesTheAlarmFilters(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	logHealthSummary(context.Background(), fixedHealth{h: appdir.HealthSummary{GPUAllocations: 3, GPUAllocationsUnready: 1, OldestUnreadyMinutes: 42, ReplicaStarts: 5, ReplicaStartFailures: 2}}, log)
	var line map[string]any
	if err := json.Unmarshal(out.Bytes(), &line); err != nil {
		t.Fatalf("not one JSON line: %v %q", err, out.String())
	}
	if line["level"] != "INFO" || line["msg"] != healthSummaryMessage {
		t.Fatalf("line = %v", line)
	}
	for field, want := range map[string]float64{
		"gpu_allocations": 3, "gpu_allocations_unready": 1, "oldest_unready_minutes": 42,
		"replica_starts": 5, "replica_start_failures": 2, "unready_after_minutes": 20, "start_window_minutes": 15,
	} {
		if got, ok := line[field].(float64); !ok || got != want {
			t.Errorf("%s = %v, want the number %v", field, line[field], want)
		}
	}
	out.Reset()
	logHealthSummary(context.Background(), fixedHealth{err: errors.New("database unavailable")}, log)
	if err := json.Unmarshal(out.Bytes(), &line); err != nil || line["level"] != "WARN" || line["msg"] == healthSummaryMessage {
		t.Fatalf("a failed reading must not look like a summary: %q", out.String())
	}
}
