package appdir

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestStartTimingsCarryEnginePhasesAndCacheOutcome(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 9, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	events := []ReplicaEvent{
		{Kind: timelineState, Name: StateStarting, At: at(0)},
		{Kind: timelinePhase, Name: string(appcontrol.StartupCache), At: at(0)},
		{Kind: timelineStartupCache, Name: StartupCacheOutcomeMiss, At: at(2)},
		{Kind: timelinePhase, Name: string(appcontrol.StartupCreate), At: at(2)},
		{Kind: timelinePhase, Name: string(appcontrol.StartupApplication), At: at(5)},
		{Kind: timelinePhase, Name: "engine_import", At: at(6)},
		{Kind: timelinePhase, Name: "engine_compile", At: at(16)},
		{Kind: timelinePhase, Name: string(appcontrol.StartupApplication), At: at(46)},
		{Kind: timelineState, Name: StateReady, At: at(47)},
		{Kind: timelineGatewayPath, Name: timelineHealthy, At: at(48)},
		{Kind: timelineStartupCache, Name: StartupCacheOutcomeTaken, At: at(120)},
	}
	starts := startTimings(events)
	if len(starts) != 1 {
		t.Fatalf("starts %+v", starts)
	}
	s := starts[0]
	if s.StartupCache != StartupCacheOutcomeTaken || s.Outcome != StartAdmittable {
		t.Fatalf("start %+v", s)
	}
	names := []string{}
	for _, step := range s.Steps {
		names = append(names, step.Name)
	}
	want := "startup_cache,container_creation,application_startup,engine_import,engine_compile,application_startup"
	if strings.Join(names[:6], ",") != want {
		t.Fatalf("steps %v", names)
	}
	if *s.Steps[4].Seconds != 30 {
		t.Fatalf("compile took %v", *s.Steps[4].Seconds)
	}
	tl := startTimeline([]AllocationEvent{{Name: LaunchIntent, At: at(-100)}}, &s, 0)
	if tl.StartupCache != StartupCacheOutcomeTaken {
		t.Fatalf("timeline outcome %q", tl.StartupCache)
	}
}

func TestStartupReportsAcceptStandardEnginePhasesOnly(t *testing.T) {
	for _, ok := range []appcontrol.StartupPhase{appcontrol.StartupCache, "engine_weights", "engine_cache_miss", appcontrol.StartupApplication} {
		if !validStartupReport(ok, "") {
			t.Errorf("refused %q", ok)
		}
	}
	for _, bad := range []appcontrol.StartupPhase{"engine_custom", "engine_", "compile", "engine_WEIGHTS"} {
		if validStartupReport(bad, "") {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestStartupCacheRecordValidation(t *testing.T) {
	good := StartupCacheRecord{Key: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64), ArchiveBytes: 10,
		ContentBytes: 20, Files: 2, ManifestSHA256: strings.Repeat("c", 64)}
	if err := good.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*StartupCacheRecord){
		"key":      func(r *StartupCacheRecord) { r.Key = "x" },
		"archive":  func(r *StartupCacheRecord) { r.ArchiveSHA256 = strings.Repeat("B", 64) },
		"empty":    func(r *StartupCacheRecord) { r.ArchiveBytes = 0 },
		"too big":  func(r *StartupCacheRecord) { r.ContentBytes = maxStartupCacheBytes + 1 },
		"files":    func(r *StartupCacheRecord) { r.Files = -1 },
		"manifest": func(r *StartupCacheRecord) { r.ManifestSHA256 = "" },
	} {
		r := good
		mutate(&r)
		if err := r.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestGPUSampleAcceptsFactsAndRefusesBadOnes(t *testing.T) {
	g := GPUReading{Index: 0, Name: "NVIDIA H100 80GB HBM3", MemTotalMiB: 81559, ComputeCap: "9.0", SMCount: 132}
	if err := validGPUSample([]GPUReading{g}); err != nil {
		t.Fatal(err)
	}
	for _, mutate := range []func(*GPUReading){
		func(r *GPUReading) { r.ComputeCap = "sm_90" },
		func(r *GPUReading) { r.SMCount = -1 },
		func(r *GPUReading) { r.SMCount = 5000 },
	} {
		r := g
		mutate(&r)
		if err := validGPUSample([]GPUReading{r}); !errors.Is(err, ErrInvalid) {
			t.Errorf("accepted %+v", r)
		}
	}
}
