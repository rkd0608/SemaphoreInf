package main

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// startLogSteps adds the startup-log read a signed-in CLI has.
type startLogSteps struct {
	*fakeDeploySteps
	log      appdir.StartupFailureLog
	revision string
}

func (s *startLogSteps) startupLog(_ context.Context, _, _, revision string) (appdir.StartupFailureLog, error) {
	s.revision = revision
	return s.log, nil
}

func failedStart() *appdir.RevisionStartFailure {
	return &appdir.RevisionStartFailure{Phase: "application_startup", Reason: "process_exited", Failures: 3, WindowSeconds: 1800,
		ReplicaID: "rep_3", FailedAt: time.Unix(100, 0), Message: "revision failed: app exited during start-up 3 times"}
}

// ADR-144: the deploy stops at once on a failed start-up, says why and what to do, and shows
// the end of the app's own output with terminal controls removed.
func TestDeployStopsOnFailedStartAndShowsTheAppOutput(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	failed := startingStatus("")
	failed.Runtime.Revisions = []appdir.AppRevisionRuntime{
		{RevisionID: "rev_1", Active: true, Readiness: "ready"},
		{RevisionID: "rev_2", Desired: true, Readiness: "start_failed", StartFailed: failedStart()},
	}
	tail := strings.Repeat("loading\n", 30) + "\x1b[31mRuntimeError: CUDA driver too old\x1b[0m\n"
	steps := &startLogSteps{fakeDeploySteps: &fakeDeploySteps{statuses: []deployedStatus{failed}}, log: appdir.StartupFailureLog{Tail: tail}}
	var out bytes.Buffer
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &out)
	if err == nil || !strings.Contains(err.Error(), "revision failed: app exited during start-up 3 times") ||
		!strings.Contains(err.Error(), "deploy again") {
		t.Fatalf("err = %v, want the failed start-up and what to do", err)
	}
	if steps.revision != "rev_2" || !strings.Contains(out.String(), "RuntimeError: CUDA driver too old") ||
		strings.Contains(out.String(), "\x1b[31m") || strings.Count(out.String(), "| loading") != startFailureTailLines-1 {
		t.Fatalf("output tail for %q:\n%s", steps.revision, out.String())
	}
	if steps.polls != 1 {
		t.Fatalf("kept polling a failed revision: %d polls", steps.polls)
	}
}

func TestDeployBlockIgnoresAnOlderRevisionsFailedStart(t *testing.T) {
	var status deployedStatus
	status.DesiredRevision = "rev_2"
	status.Runtime = &appdir.OrgAppRuntime{Revisions: []appdir.AppRevisionRuntime{
		{RevisionID: "rev_1", StartFailed: failedStart()}, {RevisionID: "rev_2", Readiness: "starting"},
	}}
	if block := deployBlock(status); block != "" {
		t.Fatalf("an older revision's failed start blocked the new one: %q", block)
	}
}

func TestDeploymentScreensShowAFailedStart(t *testing.T) {
	now := time.Unix(400, 0)
	op := appdir.OrgDeployment{ID: "dep_1", App: "vision", RevisionID: "rev_2", State: "staged", StartFailed: failedStart()}
	data, _ := json.Marshal(op)
	lines, ok := deploymentScreen(term.Mode{}, data, now)
	text := strings.Join(lines, "\n")
	if !ok || !strings.Contains(text, "Revision failed: app exited during start-up 3 times") ||
		!strings.Contains(text, "start failed") || !strings.Contains(text, "no new workers start") ||
		!strings.Contains(text, "sema-app deployment stage") || !strings.Contains(text, "diagnostics --name vision") {
		t.Fatalf("deployment screen:\n%s", text)
	}
	rev := appdir.OrgRevision{ID: "rev_2", App: "vision", StartFailed: failedStart()}
	data, _ = json.Marshal(rev)
	lines, ok = revisionScreen(term.Mode{}, data, now)
	if text := strings.Join(lines, "\n"); !ok || !strings.Contains(text, "application startup (process_exited)") {
		t.Fatalf("revision screen:\n%s", text)
	}
}
