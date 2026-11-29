package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestDeploymentTracePersistsStageFailureWithoutErrorContents(t *testing.T) {
	dir := t.TempDir()
	var diag bytes.Buffer
	trace := newDeployTrace(dir, "", &diag)
	done := trace.phase("artifact_upload")
	time.Sleep(time.Millisecond)
	done(errors.New("private source credentials must never appear in a report"))
	raw, err := os.ReadFile(trace.path)
	if err != nil {
		t.Fatal(err)
	}
	var report deployTrace
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Phases) != 1 || report.Phases[0].Outcome != "failed" ||
		report.Phases[0].Seconds == nil || *report.Phases[0].Seconds <= 0 ||
		bytes.Contains(raw, []byte("private source")) {
		t.Fatalf("failure report: %s", raw)
	}
	info, err := os.Stat(trace.path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("report permissions: %v %v", info, err)
	}
}

func TestDeploymentTraceRecordsReadinessSeparatelyFromUsefulOutput(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	plan, err := loadDeployPlan(dir, deployOptions{org: "org_trace", timeout: time.Second, poll: time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	plan.trace = newDeployTrace(dir, filepath.Join(dir, "report.json"), &bytes.Buffer{})
	steps := &fakeDeploySteps{statuses: []deployedStatus{startingStatus("application_startup"), readyStatus()}}
	if _, err := runDeployFlow(context.Background(), plan, steps, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if plan.trace.ReadySeconds == nil || plan.trace.Revision == "" || len(plan.trace.Phases) != 2 {
		t.Fatalf("trace missing readiness: %+v", plan.trace)
	}
	// The fixture reports readiness only. No workload output was observed.
	raw, err := os.ReadFile(plan.trace.path)
	if err != nil || bytes.Contains(raw, []byte("useful_output_seconds")) {
		t.Fatalf("readiness reported as useful output: %s %v", raw, err)
	}
}
