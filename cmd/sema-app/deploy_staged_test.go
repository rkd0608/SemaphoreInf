package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// stagedFake is the deploy fake plus the deployments API, with scripted status read errors.
type stagedFake struct {
	*fakeDeploySteps
	statusErr func(poll int) error
	secrets   map[string][]string
	// runningDigest is the running revision's spec digest; runningIsPut makes it the digest
	// of the spec the deploy sent, as when nothing changed.
	runningDigest string
	runningIsPut  bool
	keys          []string
	stagedRefs    []string
	stageState    []string // the state each stage call returns; empty means "staged"
	opStates      func(poll int) (state string, ready bool)
	promoteErr    func(n int) error
	promotes      int
	opPolls       int
}

func (f *stagedFake) appStatus(ctx context.Context, org, app string) (deployedStatus, error) {
	status, _ := f.fakeDeploySteps.appStatus(ctx, org, app)
	if f.statusErr != nil {
		if err := f.statusErr(f.polls); err != nil {
			return deployedStatus{}, err
		}
	}
	return status, nil
}

func (f *stagedFake) revision(_ context.Context, _, _, revision string) (appdir.OrgRevision, error) {
	f.calls = append(f.calls, "secrets:"+revision)
	digest := f.runningDigest
	if f.runningIsPut {
		parsed, err := appspec.Parse(f.putSpec)
		if err != nil {
			return appdir.OrgRevision{}, err
		}
		if digest, err = parsed.Digest(); err != nil {
			return appdir.OrgRevision{}, err
		}
	}
	return appdir.OrgRevision{ID: revision, SecretVersions: f.secrets[revision], SpecSHA256: digest}, nil
}

func (f *stagedFake) stageDeployment(_ context.Context, _, _, key string, spec, _ []byte, artifactID string, refs []string) (appdir.OrgDeployment, error) {
	f.calls = append(f.calls, "stage")
	f.keys = append(f.keys, key)
	f.stagedRefs, f.putSpec, f.putArtifact = refs, spec, artifactID
	state := "staged"
	if n := len(f.keys) - 1; n < len(f.stageState) && f.stageState[n] != "" {
		state = f.stageState[n]
	}
	return appdir.OrgDeployment{ID: fmt.Sprintf("dep_%d", len(f.keys)), RevisionID: "rev_2", State: state}, nil
}

func (f *stagedFake) deployment(_ context.Context, _, _, operation string) (appdir.OrgDeployment, error) {
	f.opPolls++
	state, ready := "staged", f.opPolls >= 2
	if f.opStates != nil {
		state, ready = f.opStates(f.opPolls)
	}
	return appdir.OrgDeployment{ID: operation, RevisionID: "rev_2", State: state, CandidateReady: ready}, nil
}

func (f *stagedFake) promoteDeployment(_ context.Context, _, _, operation string) (appdir.OrgDeployment, error) {
	f.promotes++
	f.calls = append(f.calls, "promote:"+operation)
	if f.promoteErr != nil {
		if err := f.promoteErr(f.promotes); err != nil {
			return appdir.OrgDeployment{}, err
		}
	}
	return appdir.OrgDeployment{ID: operation, RevisionID: "rev_2", State: "promoted"}, nil
}

func runningStatus() deployedStatus {
	return deployedStatus{OrgAppStatus: appdir.OrgAppStatus{App: "my-app", ActiveRevision: "rev_1", DesiredRevision: "rev_1", AvailableSlots: 1}}
}

func candidateStatus() deployedStatus {
	s := startingStatus("application_startup")
	s.AvailableSlots = 1 // the running release still serves
	return s
}

func stageRequired() error {
	return fmt.Errorf("%w: %w", errStageRequired, cliHTTPError{api: "organization API", status: http.StatusConflict, code: "stage_required"})
}

// A changed app.json on a running app is staged with the running release's secrets, promoted
// once its candidate has a ready replica, and waited on until it serves: one command.
func TestDeployStagesAndPromotesARunningApp(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), candidateStatus(), candidateStatus(), candidateStatus(), readyStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, secrets: map[string][]string{"rev_1": {"sv_a", "sv_b"}}}
	var out bytes.Buffer
	status, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &out)
	if err != nil {
		t.Fatalf("deploy: %v\n%s", err, out.String())
	}
	if !deployIsLive(status) || status.ActiveRevision != "rev_2" {
		t.Fatalf("status = %+v, want rev_2 live", status.OrgAppStatus)
	}
	if got := strings.Join(steps.calls, ","); got != "put,secrets:rev_1,stage,promote:dep_1" {
		t.Fatalf("steps = %s", got)
	}
	if strings.Join(steps.stagedRefs, ",") != "sv_a,sv_b" {
		t.Fatalf("staged secret versions = %v, want the running release's", steps.stagedRefs)
	}
	if want := stagedDeployKey("org_a", "my-app", steps.putSpec, nil, "", []string{"sv_a", "sv_b"}); steps.keys[0] != want || len(want) > 80 {
		t.Fatalf("idempotency key = %q, want %q (at most 80 bytes)", steps.keys[0], want)
	}
	for _, want := range []string{"Staged dep_1", "promoted dep_1", "my-app is live"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not mention %q:\n%s", want, out.String())
		}
	}
}

// The same release staged before and since cancelled is staged again under a new key.
func TestDeployRestagesAnEndedStagedDeployment(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), readyStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, stageState: []string{"cancelled"}, opStates: func(int) (string, bool) { return "staged", true }}
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(steps.keys) != 2 || !strings.HasPrefix(steps.keys[1], steps.keys[0]+"-") || len(steps.keys[1]) > 80 {
		t.Fatalf("keys = %v, want a second, suffixed key", steps.keys)
	}
}

// Deploying A, then B, then A again finds A's old deployment promoted but no longer running: it
// is staged again rather than reported live while B serves.
func TestDeployRestagesAnEarlierReleaseThatWasReplaced(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), runningStatus(), readyStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, stageState: []string{"promoted"}, opStates: func(int) (string, bool) { return "staged", true }}
	status, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if err != nil {
		t.Fatal(err)
	}
	if len(steps.keys) != 2 || !strings.HasPrefix(steps.keys[1], steps.keys[0]+"-") || steps.promotes != 1 {
		t.Fatalf("keys = %v promotes = %d, want a fresh stage that is promoted", steps.keys, steps.promotes)
	}
	if status.ActiveRevision != "rev_2" || base.polls < 3 {
		t.Fatalf("reported live on %+v after %d polls", status.OrgAppStatus, base.polls)
	}
}

// The running revision's old release is never reported live as the candidate.
func TestStagedCandidateIsLiveOnlyOnItsRevision(t *testing.T) {
	c := &stagedCandidate{revision: "rev_2", promoted: true}
	if c.isLive(runningStatus()) {
		t.Fatal("rev_1 serving counted as the candidate live")
	}
	if !c.isLive(readyStatus()) || !(*stagedCandidate)(nil).isLive(runningStatus()) {
		t.Fatal("live release not recognized")
	}
}

// An unchanged, digest-pinned app.json on an app with bound secret versions starts no rollout:
// the API asked for a stage only because deploy sends no secret versions.
func TestDeployLeavesAnUnchangedReleaseAlone(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), runningStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, secrets: map[string][]string{"rev_1": {"sv_a"}}, runningIsPut: true}
	var out bytes.Buffer
	status, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &out)
	if err != nil {
		t.Fatalf("deploy: %v\n%s", err, out.String())
	}
	if len(steps.keys) != 0 || steps.promotes != 0 || status.ActiveRevision != "rev_1" || !strings.Contains(out.String(), "nothing to stage") {
		t.Fatalf("keys = %v promotes = %d status = %+v\n%s", steps.keys, steps.promotes, status.OrgAppStatus, out.String())
	}
}

// A candidate that cannot start says how to drop the staged deployment.
func TestDeployCandidateFailureNamesTheCancelCommand(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	failed := candidateStatus()
	failed.DesiredRevision = "rev_2"
	failed.Runtime = &appdir.OrgAppRuntime{Revisions: []appdir.AppRevisionRuntime{{RevisionID: "rev_2", Preparation: "failed"}}}
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), failed}}
	steps := &stagedFake{fakeDeploySteps: base, opStates: func(int) (string, bool) { return "staged", false }}
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "sema-app deployment cancel --app my-app --operation dep_1") {
		t.Fatalf("err = %v", err)
	}
}

// A candidate replaced by another stage ends the wait and says the running release is unchanged.
func TestDeployStopsWhenTheStagedDeploymentIsReplaced(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), candidateStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, opStates: func(int) (string, bool) { return "superseded", false }}
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "superseded") || !strings.Contains(err.Error(), "running release is unchanged") || steps.promotes != 0 {
		t.Fatalf("err = %v promotes = %d", err, steps.promotes)
	}
}

// A ready replica that goes away before the promotion is waited for again, not an error.
func TestDeployWaitsAgainWhenTheCandidateIsNoLongerReady(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), candidateStatus(), candidateStatus(), candidateStatus(), readyStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, opStates: func(int) (string, bool) { return "staged", true }, promoteErr: func(n int) error {
		if n == 1 {
			return cliHTTPError{api: "organization API", status: http.StatusConflict, code: "candidate_unready"}
		}
		return nil
	}}
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{}); err != nil || steps.promotes != 2 {
		t.Fatalf("err = %v promotes = %d, want a second promotion", err, steps.promotes)
	}
}

// Timing out before promotion leaves the staged deployment and says how to promote it.
func TestDeployTimeoutNamesTheStagedDeployment(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	plan := testDeployPlan(t, dir)
	plan.timeout = 30 * time.Millisecond
	base := &fakeDeploySteps{putErr: stageRequired(), statuses: []deployedStatus{runningStatus(), candidateStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, opStates: func(int) (string, bool) { return "staged", false }}
	_, err := runDeployFlow(context.Background(), plan, steps, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "sema-app deployment promote --app my-app --operation dep_1") {
		t.Fatalf("err = %v", err)
	}
}

// A client that cannot stage keeps the old guidance.
func TestDeployWithoutStagingExplainsTheManualPath(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	steps := &fakeDeploySteps{putErr: stageRequired()}
	_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
	if cliExitCode(err) != 2 || !strings.Contains(err.Error(), "sema-app deployment stage --spec app.json") {
		t.Fatalf("err = %v", err)
	}
}

// An API restart mid-wait (unreachable, then 503s) is retried until the app is live, and the
// cause is shown once it persists.
func TestDeployWaitSurvivesAnAPIRestart(t *testing.T) {
	dir := writeDeployProject(t, nil, nil)
	starting := startingStatus("image_pull")
	base := &fakeDeploySteps{statuses: []deployedStatus{starting, starting, starting, starting, readyStatus()}}
	steps := &stagedFake{fakeDeploySteps: base, statusErr: func(poll int) error {
		switch {
		case poll <= 2:
			return errAPIUnreachable
		case poll <= 4:
			return cliHTTPError{api: "organization API", status: http.StatusServiceUnavailable, reason: "service temporarily unavailable"}
		}
		return nil
	}}
	var out bytes.Buffer
	if _, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &out); err != nil {
		t.Fatalf("deploy: %v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "could not reach the organization API") || !strings.Contains(out.String(), "HTTP 503") {
		t.Fatalf("the wait did not show why status reads failed:\n%s", out.String())
	}
}

// A refusal that cannot fix itself (signed out, app deleted) stops the wait instead of retrying
// forever.
func TestDeployWaitStopsOnAFinalStatusRefusal(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		dir := writeDeployProject(t, nil, nil)
		base := &fakeDeploySteps{statuses: []deployedStatus{startingStatus("image_pull")}}
		steps := &stagedFake{fakeDeploySteps: base, statusErr: func(int) error {
			return cliHTTPError{api: "organization API", status: status}
		}}
		_, err := runDeployFlow(context.Background(), testDeployPlan(t, dir), steps, &bytes.Buffer{})
		var refused cliHTTPError
		if !errors.As(err, &refused) || refused.status != status || base.polls != statusReadReportAfter || !strings.Contains(err.Error(), "continues on the server") {
			t.Fatalf("HTTP %d: err = %v after %d polls", status, err, base.polls)
		}
	}
}
