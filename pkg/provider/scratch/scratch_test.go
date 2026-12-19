package scratch

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestRequiredGiBCountsImageExpansionCacheCopiesReserveAndHeadroom(t *testing.T) {
	for name, tc := range map[string]struct {
		bytes RevisionBytes
		want  int64
	}{
		// (0 + 0 + 0 + 0 + 30 GiB reserve) * 1.25 = 37.5 -> 38.
		"empty revision keeps the system reserve": {RevisionBytes{}, 38},
		// (1 + 16*3 + 0 + 30) * 1.25 = 98.75 -> 99.
		"small GPU model with default estimates": {Estimate(1*GiB, true), 99},
		// (70.5 GB = 65.66 GiB + 48 + 30) * 1.25 = 179.6 -> 180.
		"Qwen3-Omni BF16 weights": {Estimate(70_500_000_000, true), 180},
		// A declared 10 GiB startup cache counts three times: (1 + 48 + 30 + 30) * 1.25 = 136.25 -> 137.
		"declared startup cache": {RevisionBytes{Weights: 1 * GiB, ImageCompressed: 16 * GiB, StartupCache: 10 * GiB}, 137},
		// (0 + 2*3 + 0 + 30) * 1.25 = 45.
		"CPU app": {Estimate(0, false), 45},
		// App disk counts once: (0 + 0 + 0 + 8 + 30) * 1.25 = 47.5 -> 48.
		"declared app disk": {RevisionBytes{AppDisk: 8 * GiB}, 48},
		// A partial GiB rounds up, never down.
		"one byte over": {RevisionBytes{Weights: 1}, 38},
	} {
		if got := tc.bytes.RequiredGiB(); got != tc.want {
			t.Errorf("%s: RequiredGiB = %d, want %d", name, got, tc.want)
		}
	}
}

func TestRevisionBytesRefusesNegativeOrUnboundedSizes(t *testing.T) {
	for name, b := range map[string]RevisionBytes{
		"negative weights": {Weights: -1},
		"negative image":   {ImageCompressed: -1},
		"negative cache":   {StartupCache: -1},
		"negative app":     {AppDisk: -1},
		"absurd weights":   {Weights: maxRevisionBytes + 1},
	} {
		if err := b.Validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := Estimate(appspec.MaxArtifactBytes, true).Validate(); err != nil {
		t.Fatalf("the largest valid artifact bundle must be plannable: %v", err)
	}
}

func TestFromSpecSumsArtifactsAndAppDisk(t *testing.T) {
	spec := appspec.Spec{
		GPU:       appspec.GPU{Type: "H100", Count: 1},
		Artifacts: &appspec.ArtifactManifest{Files: []appspec.ArtifactFile{{Size: 3 * GiB}, {Size: 2 * GiB}}},
		Resources: &appspec.Resources{DiskBytes: 4 * GiB},
	}
	got := FromSpec(spec)
	want := RevisionBytes{Weights: 5 * GiB, ImageCompressed: DefaultGPUImageCompressedBytes, AppDisk: 4 * GiB}
	if got != want {
		t.Fatalf("FromSpec = %+v, want %+v", got, want)
	}
	// A startup cache counts only when the revision declares one, at its own limit.
	spec.Startup = &appspec.Startup{Cache: &appspec.StartupCache{}}
	if got := FromSpec(spec); got.StartupCache != appspec.DefaultStartupCacheBytes {
		t.Fatalf("default cache limit: %+v", got)
	}
	spec.Startup.Cache.MaxBytes = 3 * GiB
	// (5 + 48 + 3*3 + 4 + 30) * 1.25 = 120, against 109 without the cache.
	if got := FromSpec(spec); got.StartupCache != 3*GiB || got.RequiredGiB() != 120 {
		t.Fatalf("declared cache limit: %+v (%d GiB)", got, got.RequiredGiB())
	}
	if cpu := FromSpec(appspec.Spec{}); cpu != Estimate(0, false) {
		t.Fatalf("CPU spec = %+v", cpu)
	}
}

func TestNebiusTierScalesPerUnitWithinMinAndCap(t *testing.T) {
	tier := NebiusNVMeTier(465, 0)
	if err := tier.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		tier  Tier
		bytes RevisionBytes
		want  Plan
	}{
		// Every revision valid today fits in the current 465 GiB floor, so nothing changes.
		"small model stays on the 465 GiB floor": {tier, Estimate(1*GiB, true),
			Plan{Kind: NetworkDisk, SizeGiB: 465, RequiredGiB: 99, ReadMiBps: 550, WriteMiBps: 410, ThroughputMiBps: 410, Fits: true}},
		"largest artifact bundle still fits the floor": {tier, Estimate(appspec.MaxArtifactBytes, true),
			Plan{Kind: NetworkDisk, SizeGiB: 465, RequiredGiB: 258, ReadMiBps: 550, WriteMiBps: 410, ThroughputMiBps: 410, Fits: true}},
		// 500 GiB weights: (500+48+30)*1.25 = 722.5 -> 723 -> 8 units = 744 GiB.
		"large revision rounds up to whole 93 GiB units": {tier, Estimate(500*GiB, true),
			Plan{Kind: NetworkDisk, SizeGiB: 744, RequiredGiB: 723, ReadMiBps: 880, WriteMiBps: 656, ThroughputMiBps: 656, Fits: true}},
		// 3 TiB of weights cannot fit under the 2,325 GiB cap: capped and flagged.
		"oversized revision is capped and does not fit": {tier, Estimate(3072*GiB, true),
			Plan{Kind: NetworkDisk, SizeGiB: 2325, RequiredGiB: 3938, ReadMiBps: 2048, WriteMiBps: 2048, ThroughputMiBps: 2048, Fits: false}},
		// Target fill: 80 GiB of weights + 16 = 96 GiB = 98,304 MiB in 60 s needs 1,639 MiB/s
		// write -> 20 units (1,640 MiB/s) = 1,860 GiB.
		"target fill time sizes for throughput": {withFill(tier, 60), Estimate(80*GiB, true),
			Plan{Kind: NetworkDisk, SizeGiB: 1860, RequiredGiB: 198, ReadMiBps: 2048, WriteMiBps: 1640, ThroughputMiBps: 1640, Fits: true}},
		// A target the cap cannot meet takes the cap, never more.
		"unreachable target fill stops at the cap": {withFill(tier, 10), Estimate(80*GiB, true),
			Plan{Kind: NetworkDisk, SizeGiB: 2325, RequiredGiB: 198, ReadMiBps: 2048, WriteMiBps: 2048, ThroughputMiBps: 2048, Fits: true}},
		// An explicit lower cap (e.g. a quota decision) is honoured.
		"explicit cap": {NebiusNVMeTier(465, 930), Estimate(1024*GiB, true),
			Plan{Kind: NetworkDisk, SizeGiB: 930, RequiredGiB: 1378, ReadMiBps: 1100, WriteMiBps: 820, ThroughputMiBps: 820, Fits: false}},
	} {
		got, err := ScratchPlan(tc.tier, tc.bytes)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got != tc.want {
			t.Errorf("%s:\n got %+v\nwant %+v", name, got, tc.want)
		}
		if got.SizeGiB%NebiusNVMeUnitGiB != 0 {
			t.Errorf("%s: %d GiB is not a whole number of Nebius units", name, got.SizeGiB)
		}
	}
}

func TestLocalNVMeIsPreferredWhenItHoldsTheRevision(t *testing.T) {
	tier := GP3Tier(200, 4096, 1000)
	tier.LocalNVMeGiB = 232
	got, err := ScratchPlan(tier, Estimate(1*GiB, true))
	if err != nil {
		t.Fatal(err)
	}
	if got != (Plan{Kind: LocalNVMe, SizeGiB: 232, RequiredGiB: 99, Fits: true}) {
		t.Fatalf("local plan = %+v", got)
	}
	// Too small for the revision: fall back to the network disk sized by bytes.
	got, err = ScratchPlan(tier, Estimate(220*GiB, true))
	if err != nil {
		t.Fatal(err)
	}
	if got != (Plan{Kind: NetworkDisk, SizeGiB: 373, RequiredGiB: 373, ReadMiBps: 1000, WriteMiBps: 1000, ThroughputMiBps: 1000, Fits: true}) {
		t.Fatalf("fallback plan = %+v", got)
	}
	// A declared local throughput is reported.
	tier.LocalNVMeMiBps = 1500
	if got, _ = ScratchPlan(tier, Estimate(1*GiB, true)); got.ThroughputMiBps != 1500 || got.ReadMiBps != 1500 {
		t.Fatalf("local throughput = %+v", got)
	}
}

func TestGP3TierIsFixedThroughputAndGiBGranular(t *testing.T) {
	got, err := NetworkPlan(GP3Tier(30, 4096, 250), Estimate(0, false))
	if err != nil {
		t.Fatal(err)
	}
	if got != (Plan{Kind: NetworkDisk, SizeGiB: 45, RequiredGiB: 45, ReadMiBps: 250, WriteMiBps: 250, ThroughputMiBps: 250, Fits: true}) {
		t.Fatalf("gp3 plan = %+v", got)
	}
}

func TestTierValidation(t *testing.T) {
	good := NebiusNVMeTier(465, 0)
	for name, mutate := range map[string]func(*Tier){
		"zero unit":            func(t *Tier) { t.UnitGiB = 0 },
		"min below one":        func(t *Tier) { t.MinGiB = 0 },
		"min off unit":         func(t *Tier) { t.MinGiB = 466 },
		"max below min":        func(t *Tier) { t.MaxGiB = 372 },
		"max off unit":         func(t *Tier) { t.MaxGiB = 2326 },
		"negative rate":        func(t *Tier) { t.ReadMiBpsPerUnit = -1 },
		"fixed and scaling":    func(t *Tier) { t.FixedMiBps = 100 },
		"negative local":       func(t *Tier) { t.LocalNVMeGiB = -1 },
		"negative local rate":  func(t *Tier) { t.LocalNVMeMiBps = -1 },
		"fill without scaling": func(t *Tier) { t.TargetFillSeconds = 60; t.WriteMiBpsPerUnit = 0 },
		"fill too long":        func(t *Tier) { t.TargetFillSeconds = MaxTargetFillSeconds + 1 },
		"negative fill":        func(t *Tier) { t.TargetFillSeconds = -1 },
	} {
		tier := good
		mutate(&tier)
		if err := tier.Validate(); err == nil {
			t.Errorf("%s: accepted %+v", name, tier)
		}
		if _, err := ScratchPlan(tier, RevisionBytes{}); err == nil {
			t.Errorf("%s: planned with an invalid tier", name)
		}
	}
	if _, err := ScratchPlan(good, RevisionBytes{Weights: -1}); err == nil {
		t.Fatal("planned negative bytes")
	}
}

func TestConfigValidationAndJSON(t *testing.T) {
	var c Config
	if err := json.Unmarshal([]byte(`{"local_nvme_gib":232,"min_gib":200,"max_gib":4096,"target_fill_seconds":60}`), &c); err != nil {
		t.Fatal(err)
	}
	if c != (Config{LocalNVMeGiB: 232, MinGiB: 200, MaxGiB: 4096, TargetFillSeconds: 60}) {
		t.Fatalf("decoded %+v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, bad := range map[string]Config{
		"negative local": {LocalNVMeGiB: -1},
		"negative min":   {MinGiB: -1},
		"max below min":  {MinGiB: 200, MaxGiB: 100},
		"fill too long":  {TargetFillSeconds: MaxTargetFillSeconds + 1},
	} {
		if err := bad.Validate(); err == nil || !strings.HasPrefix(err.Error(), "scratch:") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	if raw, _ := json.Marshal(Config{}); string(raw) != "{}" {
		t.Fatalf("an empty config must encode as {} so profiles without it are unchanged, got %s", raw)
	}
}

func withFill(t Tier, seconds int64) Tier {
	t.TargetFillSeconds = seconds
	return t
}
