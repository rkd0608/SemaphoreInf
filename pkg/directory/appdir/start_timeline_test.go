package appdir

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func seconds(v float64) *float64 { return &v }

func TestStartTimelineShowsEachPhaseAndThePullBesideTheWeights(t *testing.T) {
	intent := time.Date(2026, 12, 17, 6, 7, 46, 0, time.UTC)
	at := func(s int) time.Time { return intent.Add(time.Duration(s) * time.Second) }
	events := []AllocationEvent{
		{Name: LaunchIntent, At: at(0)},
		{Name: LaunchAgentJoined, At: at(102)},
		{Name: LaunchArtifactGrants, At: at(102)},
		{Name: LaunchImagePullStarted, At: at(103)},
		{Name: LaunchArtifactVerified, At: at(150)},
		{Name: LaunchImagePulled, At: at(170)},
		{Name: LaunchAgentJoined, At: at(400)}, // a later rejoin does not move the boot
	}
	first := &ReplicaStart{
		Kind: StartCold, StartedAt: at(151),
		Steps: []StartStep{
			{Name: string(appcontrol.StartupPull), Seconds: seconds(19)},
			{Name: string(appcontrol.StartupCreate), Seconds: seconds(5)},
			{Name: string(appcontrol.StartupApplication), Seconds: seconds(60)},
		},
		ReadySeconds: seconds(84), AdmittableSeconds: seconds(85),
	}
	got := startTimeline(events, first, 17_500_000_000)
	if got == nil || !got.StartedAt.Equal(intent) {
		t.Fatalf("timeline %+v", got)
	}
	want := []struct {
		name        string
		start, took float64
		bytes       int64
	}{
		{PhaseMachineBoot, 0, 102, 0},
		{PhaseWeights, 102, 48, 17_500_000_000},
		{PhaseImagePull, 103, 67, 0},
		{PhaseImagePullWait, 151, 19, 0},
		{string(appcontrol.StartupCreate), 170, 5, 0},
		{string(appcontrol.StartupApplication), 175, 60, 0},
	}
	if len(got.Phases) != len(want) {
		t.Fatalf("phases %+v", got.Phases)
	}
	for i, w := range want {
		p := got.Phases[i]
		if p.Name != w.name || p.StartSeconds != w.start || p.Seconds == nil || *p.Seconds != w.took || p.Bytes != w.bytes || p.Failed {
			t.Errorf("phase %d = %+v (seconds %v), want %+v", i, p, p.Seconds, w)
		}
	}
	if got.ReadySeconds == nil || *got.ReadySeconds != 235 || got.AdmittableSeconds == nil || *got.AdmittableSeconds != 236 {
		t.Fatalf("ready %v admittable %v", got.ReadySeconds, got.AdmittableSeconds)
	}
	if _, err := json.Marshal(got); err != nil {
		t.Fatal(err)
	}
}

func TestStartTimelineWhileStartingAndAfterAFailedPrefetch(t *testing.T) {
	intent := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return intent.Add(time.Duration(s) * time.Second) }

	if startTimeline([]AllocationEvent{{Name: LaunchAgentJoined, At: at(1)}}, nil, 0) != nil {
		t.Fatal("timeline without an intent")
	}
	// Still booting: the boot phase is open.
	booting := startTimeline([]AllocationEvent{{Name: LaunchIntent, At: at(0)}}, nil, 0)
	if len(booting.Phases) != 1 || booting.Phases[0].Seconds != nil {
		t.Fatalf("booting %+v", booting.Phases)
	}
	// A failed prefetch is marked, and the replica's own pull keeps its name.
	failed := startTimeline([]AllocationEvent{
		{Name: LaunchIntent, At: at(0)}, {Name: LaunchAgentJoined, At: at(60)},
		{Name: LaunchImagePullStarted, At: at(61)}, {Name: LaunchImagePullFailed, At: at(90)},
	}, nil, 0)
	if p := failed.Phases[1]; p.Name != PhaseImagePull || !p.Failed || p.Seconds == nil || *p.Seconds != 29 {
		t.Fatalf("failed prefetch %+v", p)
	}
	// After a failed prefetch the replica pulled the image itself: its step is a pull, not a wait.
	refetched := startTimeline([]AllocationEvent{
		{Name: LaunchIntent, At: at(0)}, {Name: LaunchImagePullStarted, At: at(61)}, {Name: LaunchImagePullFailed, At: at(90)},
	}, &ReplicaStart{Kind: StartCold, StartedAt: at(100), Steps: []StartStep{{Name: string(appcontrol.StartupPull), Seconds: seconds(300)}}}, 0)
	if last := refetched.Phases[len(refetched.Phases)-1]; last.Name != string(appcontrol.StartupPull) {
		t.Fatalf("replica pull after a failed prefetch named %q", last.Name)
	}
	// Without a prefetch, the replica pull is the image pull; an unfinished step ends the list.
	plain := startTimeline([]AllocationEvent{{Name: LaunchIntent, At: at(0)}, {Name: LaunchAgentJoined, At: at(60)}},
		&ReplicaStart{Kind: StartCold, StartedAt: at(61), Steps: []StartStep{
			{Name: string(appcontrol.StartupPull), Seconds: seconds(500)},
			{Name: string(appcontrol.StartupCreate)},
			{Name: string(appcontrol.StartupApplication), Seconds: seconds(1)},
		}}, 0)
	if len(plain.Phases) != 3 || plain.Phases[1].Name != string(appcontrol.StartupPull) || plain.Phases[2].Seconds != nil || plain.ReadySeconds != nil {
		t.Fatalf("plain %+v", plain.Phases)
	}
}
