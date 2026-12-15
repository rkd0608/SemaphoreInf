package appdir

import (
	"errors"
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func timelineAt(base time.Time, rows ...any) []ReplicaEvent {
	var out []ReplicaEvent
	for i := 0; i < len(rows); i += 4 {
		out = append(out, ReplicaEvent{
			Generation: int64(rows[i].(int)), Kind: rows[i+1].(string), Name: rows[i+2].(string),
			At: base.Add(time.Duration(rows[i+3].(int)) * time.Second),
		})
	}
	return out
}

func requireStep(t *testing.T, start ReplicaStart, i int, name string, seconds float64) {
	t.Helper()
	if len(start.Steps) <= i {
		t.Fatalf("start has %d steps, want step %d %q", len(start.Steps), i, name)
	}
	got := start.Steps[i]
	if got.Name != name || got.Seconds == nil || *got.Seconds != seconds {
		t.Fatalf("step %d = %+v, want %s for %.0fs", i, got, name, seconds)
	}
}

func TestStartTimingsColdStartThenRecycle(t *testing.T) {
	base := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	starts := startTimings(timelineAt(base,
		1, timelineState, StateStarting, 0,
		1, timelinePhase, "spec_validation", 0,
		1, timelinePhase, "image_pull", 1,
		1, timelinePhase, "application_startup", 41,
		1, timelineState, StateReady, 101,
		1, timelineGatewayPath, timelineHealthy, 103,
		1, timelineSession, timelineHeld, 163,
		1, timelineState, StateDraining, 463,
		1, timelineState, StateRecycling, 464,
		2, timelineState, StateReady, 494,
		2, timelineGatewayPath, timelineHealthy, 495,
	))
	if len(starts) != 2 {
		t.Fatalf("got %d starts, want a cold start and a recycle: %+v", len(starts), starts)
	}
	cold := starts[0]
	if cold.Kind != StartCold || cold.Generation != 1 || cold.Outcome != StartAdmittable || !cold.StartedAt.Equal(base) {
		t.Fatalf("cold start = %+v", cold)
	}
	requireStep(t, cold, 0, "spec_validation", 1)
	requireStep(t, cold, 1, "image_pull", 40)
	requireStep(t, cold, 2, "application_startup", 60)
	requireStep(t, cold, 3, StepGatewayProbe, 2)
	if cold.ReadySeconds == nil || *cold.ReadySeconds != 101 || cold.AdmittableSeconds == nil || *cold.AdmittableSeconds != 103 {
		t.Fatalf("cold totals = %+v", cold)
	}
	if cold.IdleSeconds == nil || *cold.IdleSeconds != 60 {
		t.Fatalf("warm idle before the first session = %v, want 60s", cold.IdleSeconds)
	}
	recycle := starts[1]
	if recycle.Kind != StartRecycle || recycle.Generation != 2 || recycle.Outcome != StartAdmittable {
		t.Fatalf("recycle = %+v", recycle)
	}
	requireStep(t, recycle, 0, StepRecycle, 30)
	requireStep(t, recycle, 1, StepGatewayProbe, 1)
	if *recycle.ReadySeconds != 30 || *recycle.AdmittableSeconds != 31 || recycle.IdleSeconds != nil {
		t.Fatalf("recycle totals = %+v", recycle)
	}
}

func TestStartTimingsKeepFailedAndOpenStarts(t *testing.T) {
	base := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	failed := startTimings(timelineAt(base,
		1, timelineState, StateStarting, 0,
		1, timelinePhase, "spec_validation", 0,
		1, timelinePhase, "image_pull", 2,
		1, timelineState, StateFailed, 32,
	))
	if len(failed) != 1 || failed[0].Outcome != StateFailed || failed[0].ReadySeconds != nil || failed[0].AdmittableSeconds != nil {
		t.Fatalf("failed start = %+v", failed)
	}
	requireStep(t, failed[0], 1, "image_pull", 30)

	open := startTimings(timelineAt(base,
		1, timelineState, StateStarting, 0,
		1, timelinePhase, "spec_validation", 0,
		1, timelinePhase, "image_pull", 2,
	))
	if len(open) != 1 || open[0].Outcome != StartInProgress || len(open[0].Steps) != 2 {
		t.Fatalf("open start = %+v", open)
	}
	if last := open[0].Steps[1]; last.Name != "image_pull" || last.Seconds != nil {
		t.Fatalf("an unfinished phase reported a duration: %+v", last)
	}

	// Without a gateway path (a local replica) the start ends at ready.
	local := startTimings(timelineAt(base,
		1, timelineState, StateStarting, 0,
		1, timelinePhase, "application_startup", 0,
		1, timelineState, StateReady, 5,
		1, timelineSession, timelineHeld, 9,
	))
	if len(local) != 1 || local[0].Outcome != StateReady || *local[0].ReadySeconds != 5 || local[0].AdmittableSeconds != nil || *local[0].IdleSeconds != 4 {
		t.Fatalf("local start = %+v", local)
	}
	if len(startTimings(nil)) != 0 {
		t.Fatal("an empty timeline produced a start")
	}
}

// The directory itself appends the timeline, so every writer is covered and a superseded or
// failed start keeps what it reached.
func TestPgReplicaTimelineRecordsStartRecycleAndFailure(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, "timeline-owner", "timeline-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "timeline")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec("echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, key, org.ID, spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: spec.Name}
	m, err := dir.Join(ctx, KindAgent, "timeline-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: "timed", Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
		t.Fatalf("claim: %t, %v", ok, err)
	}
	for _, phase := range []appcontrol.StartupPhase{appcontrol.StartupPull, appcontrol.StartupPull, appcontrol.StartupApplication, appcontrol.StartupWarmup} {
		if err := dir.RecordStartupPhase(ctx, m, "timed", phase); err != nil {
			t.Fatal(err)
		}
	}
	if err := dir.Transition(ctx, m, "timed", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	// A passed gateway probe and the first held session are written by the gateway. A failed
	// probe and a second session on the same generation add nothing.
	for _, update := range []string{
		`gateway_path_checked_at=clock_timestamp(),gateway_path_failure='unreachable'`,
		`gateway_path_generation=generation,gateway_path_failure=NULL`,
		`held=1`, `held=0`,
	} {
		if _, err := s.pool.Exec(ctx, `UPDATE app_replicas SET `+update+` WHERE replica_id='timed'`); err != nil {
			t.Fatalf("%s: %v", update, err)
		}
	}
	if err := dir.RecordRecyclePhase(ctx, m, "timed", appcontrol.RecycleStop); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("a recycle step was recorded outside a recycle: %v", err)
	}
	for _, step := range [][2]string{{StateReady, StateDraining}, {StateDraining, StateRecycling}} {
		if err := dir.Transition(ctx, m, "timed", step[0], step[1]); err != nil {
			t.Fatalf("%s->%s: %v", step[0], step[1], err)
		}
	}
	if err := dir.RecordRecyclePhase(ctx, m, "timed", "free text"); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("an unknown recycle step was stored: %v", err)
	}
	stale := m
	stale.Epoch--
	if err := dir.RecordRecyclePhase(ctx, stale, "timed", appcontrol.RecycleStop); err == nil {
		t.Fatal("a superseded epoch wrote a recycle step")
	}
	if err := s.Migrate(ctx, "../../../infra/migrations/0078_release_evidence.sql"); err != nil {
		t.Fatal(err)
	}
	evidence := appcontrol.ReleaseEvidence{
		ResidueMiB: map[string]int{"0": 12},
		Wait:       appcontrol.BaselineWait{Passes: 3, MemoryPasses: 1, ProcessPasses: 1, SampleMs: 18, ProcessListMs: 3, TotalMs: 150, PollMs: 50, Accepted: true},
	}
	for range 2 {
		if err := dir.RecordReleaseEvidence(ctx, m, "timed", 1, evidence); err != nil {
			t.Fatal(err)
		}
	}
	different := evidence
	different.Wait.TotalMs++
	if err := dir.RecordReleaseEvidence(ctx, m, "timed", 1, different); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("a different replay overwrote release evidence: %v", err)
	}
	if err := dir.RecordReleaseEvidence(ctx, stale, "timed", 1, evidence); err == nil {
		t.Fatal("a stale worker wrote release evidence")
	}
	if err := dir.RecordReleaseEvidence(ctx, m, "timed", 2, evidence); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("future generation release: %v", err)
	}
	for _, phase := range []appcontrol.StartupPhase{appcontrol.RecycleStop, appcontrol.RecycleReplace, appcontrol.StartupApplication, appcontrol.StartupWarmup} {
		if err := dir.RecordRecyclePhase(ctx, m, "timed", phase); err != nil {
			t.Fatal(err)
		}
	}
	if err := dir.Transition(ctx, m, "timed", StateRecycling, StateReady); err != nil {
		t.Fatal(err)
	}
	if err := dir.RecordReleaseEvidence(ctx, m, "timed", 1, evidence); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("late release: %v", err)
	}
	timelines, err := s.replicaTimelines(ctx, []string{"timed"})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range timelines["timed"] {
		got = append(got, e.Kind+":"+e.Name)
	}
	want := []string{
		"state:starting", "phase:spec_validation", "phase:image_pull", "phase:application_startup", "phase:application_warmup",
		"state:ready", "gateway_path:healthy", "session:held", "state:draining", "state:recycling",
		"release:device_release", "phase:app_stop", "phase:container_replacement", "phase:application_startup", "phase:application_warmup", "state:ready",
	}
	startsWithRelease := startTimings(timelines["timed"])
	if len(startsWithRelease) != 2 || startsWithRelease[0].ReleaseEvidence != nil || startsWithRelease[1].ReleaseEvidence == nil ||
		startsWithRelease[1].ReleaseEvidence.ResidueMiB["0"] != 12 || startsWithRelease[1].ReleaseEvidence.Wait.Passes != 3 {
		t.Fatalf("release evidence not associated with its recycle: %+v", startsWithRelease)
	}
	if len(got) != len(want) {
		t.Fatalf("timeline = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("timeline = %v, want %v", got, want)
		}
	}
	events := timelines["timed"]
	if events[0].Generation != 1 || events[len(events)-1].Generation != 2 {
		t.Fatalf("generations = %d..%d, want 1..2", events[0].Generation, events[len(events)-1].Generation)
	}
	for i := 1; i < len(events); i++ {
		if events[i].At.Before(events[i-1].At) {
			t.Fatalf("timeline went backwards at %d: %v", i, events)
		}
	}
	starts := startTimings(events)
	if len(starts) != 2 || starts[0].Kind != StartCold || starts[0].Outcome != StartAdmittable || starts[0].IdleSeconds == nil ||
		starts[1].Kind != StartRecycle || starts[1].Generation != 2 || starts[1].Outcome != StateReady {
		t.Fatalf("starts = %+v", starts)
	}

	// A failed start keeps the phases it reached. The slot is freed first.
	if err := dir.Transition(ctx, m, "timed", StateReady, StateRemoved); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: "broken", Host: "127.0.0.1", Port: 9877}); err != nil || !ok {
		t.Fatalf("second claim: %t, %v", ok, err)
	}
	if err := dir.RecordStartupPhase(ctx, m, "broken", appcontrol.StartupPull); err != nil {
		t.Fatal(err)
	}
	if err := dir.RecordStartupFailure(ctx, m, "broken", StartupFailureWrite{Phase: appcontrol.StartupPull, Reason: "phase_failed"}); err != nil {
		t.Fatal(err)
	}
	timelines, err = s.replicaTimelines(ctx, []string{"broken"})
	if err != nil {
		t.Fatal(err)
	}
	broken := startTimings(timelines["broken"])
	if len(broken) != 1 || broken[0].Outcome != StateFailed || len(broken[0].Steps) != 2 || broken[0].Steps[1].Name != "image_pull" || broken[0].Steps[1].Seconds == nil {
		t.Fatalf("failed start = %+v", broken)
	}
}

func TestStartTimingsSplitAReportedRecycle(t *testing.T) {
	base := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	starts := startTimings(timelineAt(base,
		1, timelineState, StateRecycling, 0,
		1, timelinePhase, string(appcontrol.RecycleStop), 0,
		1, timelinePhase, string(appcontrol.RecycleReplace), 1,
		1, timelinePhase, string(appcontrol.StartupApplication), 2,
		2, timelineState, StateReady, 5,
		2, timelineGatewayPath, timelineHealthy, 6,
	))
	if len(starts) != 1 || starts[0].Kind != StartRecycle || len(starts[0].Steps) != 4 {
		t.Fatalf("recycle = %+v", starts)
	}
	requireStep(t, starts[0], 0, string(appcontrol.RecycleStop), 1)
	requireStep(t, starts[0], 1, string(appcontrol.RecycleReplace), 1)
	requireStep(t, starts[0], 2, string(appcontrol.StartupApplication), 3)
	requireStep(t, starts[0], 3, StepGatewayProbe, 1)
}

func TestLaunchTimingsOrderMilestonesFromIntent(t *testing.T) {
	base := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return base.Add(time.Duration(s) * time.Second) }
	claimed, admittable := at(95), at(140)
	launch := launchTimings([]AllocationEvent{
		{Name: LaunchIntent, At: at(0)},
		{Name: LaunchProviderRunning, At: at(40)},
		{Name: LaunchChallengeIssued, At: at(70)},
		{Name: LaunchCredentialRedeemed, At: at(71)},
		{Name: LaunchAgentJoined, At: at(72)},
		{Name: LaunchArtifactGrants, At: at(73)},
		{Name: LaunchArtifactVerified, At: at(93)},
		// A later epoch repeats the join; only the first launch is timed.
		{Name: LaunchAgentJoined, At: at(500)},
		{Name: LaunchArtifactVerified, At: at(520)},
	}, &claimed, &admittable)
	if launch == nil || !launch.StartedAt.Equal(base) || len(launch.Milestones) != 8 {
		t.Fatalf("launch = %+v", launch)
	}
	want := []struct {
		name        string
		since, step float64
	}{
		{LaunchProviderRunning, 40, 40},
		{LaunchChallengeIssued, 70, 30},
		{LaunchCredentialRedeemed, 71, 1},
		{LaunchAgentJoined, 72, 1},
		{LaunchArtifactGrants, 73, 1},
		{LaunchArtifactVerified, 93, 20},
		{LaunchReplicaClaimed, 95, 2},
		{LaunchAdmittable, 140, 45},
	}
	for i, w := range want {
		got := launch.Milestones[i]
		if got.Name != w.name || got.SinceIntentSeconds != w.since || got.StepSeconds != w.step {
			t.Fatalf("milestone %d = %+v, want %+v", i, got, w)
		}
	}
	if launch.AdmittableSeconds == nil || *launch.AdmittableSeconds != 140 {
		t.Fatalf("launch total = %v", launch.AdmittableSeconds)
	}
	partial := launchTimings([]AllocationEvent{{Name: LaunchIntent, At: at(0)}, {Name: LaunchProviderRunning, At: at(40)}}, nil, nil)
	if partial == nil || len(partial.Milestones) != 1 || partial.AdmittableSeconds != nil {
		t.Fatalf("partial launch = %+v", partial)
	}
	if launchTimings(nil, nil, nil) != nil {
		t.Fatal("a launch was reported without an intent")
	}
}

// M2: a GPU worker's recycle reports device_processes after device_baseline, so the device
// release splits into memory release and compute-process exit in the start record.
func TestStartTimingsRecycleSplitsTheDeviceRelease(t *testing.T) {
	if !validRecyclePhase(appcontrol.RecycleProcesses) {
		t.Fatal("device_processes is not an accepted recycle step")
	}
	base := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	starts := startTimings(timelineAt(base,
		1, timelineState, StateStarting, 0,
		1, timelinePhase, "application_startup", 0,
		1, timelineState, StateReady, 10,
		1, timelineState, StateRecycling, 20,
		1, timelinePhase, string(appcontrol.RecycleStop), 20,
		1, timelinePhase, string(appcontrol.RecycleBaseline), 21,
		1, timelinePhase, string(appcontrol.RecycleProcesses), 24,
		1, timelinePhase, string(appcontrol.StartupApplication), 26,
		2, timelineState, StateReady, 31,
	))
	if len(starts) != 2 {
		t.Fatalf("got %d starts: %+v", len(starts), starts)
	}
	recycle := starts[1]
	requireStep(t, recycle, 0, string(appcontrol.RecycleStop), 1)
	requireStep(t, recycle, 1, string(appcontrol.RecycleBaseline), 3)
	requireStep(t, recycle, 2, string(appcontrol.RecycleProcesses), 2)
	requireStep(t, recycle, 3, string(appcontrol.StartupApplication), 5)
}

func TestStartTimingsSeparateModelWarmup(t *testing.T) {
	base := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	starts := startTimings(timelineAt(base,
		1, timelineState, StateStarting, 0,
		1, timelinePhase, string(appcontrol.StartupApplication), 0,
		1, timelinePhase, string(appcontrol.StartupWarmup), 3,
		1, timelineState, StateReady, 8,
	))
	if len(starts) != 1 {
		t.Fatalf("unexpected starts: %+v", starts)
	}
	requireStep(t, starts[0], 0, string(appcontrol.StartupApplication), 3)
	requireStep(t, starts[0], 1, string(appcontrol.StartupWarmup), 5)
}
