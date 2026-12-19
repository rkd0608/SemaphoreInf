package loadtest

import (
	"encoding/json"
	"strings"
	"testing"
)

func glassWorkload() Workload {
	w := explicitWorkload()
	w.Transport = "webrtc"
	w.GatewayURL, w.Organization = "https://example.test", "org"
	w.Probe = Probe{
		Setup:        []Message{{Text: `{"v":"1.0","type":"runtime.hello"}`}},
		CadenceMS:    1000,
		MaxGapMS:     500,
		GlassToGlass: true,
	}
	return w
}

func TestGlassToGlassWorkloadValidation(t *testing.T) {
	if err := glassWorkload().Validate(); err != nil {
		t.Fatalf("a glass probe with setup and no media: %v", err)
	}
	for name, c := range map[string]struct {
		mutate func(*Workload)
		want   string
	}{
		"websocket":    {func(w *Workload) { w.Transport = "websocket"; w.GatewayURL = "wss://example.test/agent" }, "glass_to_glass is for WebRTC"},
		"binary setup": {func(w *Workload) { w.Probe.Setup = []Message{{Base64: "AA=="}} }, "text control frames"},
		"empty media":  {func(w *Workload) { w.Probe.Media = []Message{{}} }, "text control frames"},
		"echo":         {func(w *Workload) { w.Probe.EchoTiming = true }, "no first_media or echo_timing"},
		"no cadence":   {func(w *Workload) { w.Probe.CadenceMS = 0 }, ""},
		"plain media":  {func(w *Workload) { w.Probe.GlassToGlass = false }, ""},
	} {
		w := glassWorkload()
		c.mutate(&w)
		err := w.Validate()
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want an error containing %q", name, err, c.want)
		}
	}
}

func TestGlassJobCarriesSetupAndMode(t *testing.T) {
	job := browserJob{ID: 1, Controls: []string{}, Setup: []string{"hello"}, Glass: true}
	raw, err := json.Marshal(job)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["glass"] != true || len(fields["setup"].([]any)) != 1 {
		t.Fatalf("job JSON %s", raw)
	}
	plain, _ := json.Marshal(browserJob{ID: 2})
	if strings.Contains(string(plain), "glass") || strings.Contains(string(plain), "setup") {
		t.Fatalf("a colour-fixture job grew glass fields: %s", plain)
	}
}

func TestGlassTimingIsReportedAndSummarized(t *testing.T) {
	var reply browserReply
	raw := `{"id":3,"outcome":"ok","timing":{"glass_to_glass_p50_ms":41,"glass_to_glass_p95_ms":55,
		"glass_to_glass_p99_ms":60,"glass_to_glass_max_ms":72,"glass_frames":290,"glass_counter_gaps":2}}`
	if err := json.Unmarshal([]byte(raw), &reply); err != nil {
		t.Fatal(err)
	}
	timing := reply.Timing
	if timing == nil || *timing.GlassToGlassP50MS != 41 || *timing.GlassToGlassMaxMS != 72 ||
		timing.GlassFrames != 290 || timing.GlassCounterGaps != 2 {
		t.Fatalf("browser glass timing not decoded: %+v", timing)
	}
	other := 30.0
	results := []Result{reply.Result, {Timing: &Timing{GlassToGlassP50MS: &other, GlassToGlassP95MS: &other}}}
	summary := summarizeTiming(results)
	if summary == nil || summary.GlassToGlassP50.Samples != 2 || summary.GlassToGlassP50.Max != 41 ||
		summary.GlassToGlassP95.P50 != 30 {
		t.Fatalf("glass summary %+v", summary)
	}
}
