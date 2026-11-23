package appapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func testCompiledWebSocketLoad(t *testing.T, ctx context.Context, api http.Handler, binary, endpoint, org, app, issuer, usageKey string) {
	t.Helper()
	server := httptest.NewServer(api)
	defer server.Close()
	dir := t.TempDir()
	input, output := filepath.Join(dir, "workload.json"), filepath.Join(dir, "report.json")
	w := loadtest.Workload{
		App: app, Organization: org, GatewayURL: endpoint, Sessions: 2, Concurrency: 2,
		// Keep the refusal case: patience ends before the occupied slot or Retry-After.
		SessionSeconds: 1.2, ArrivalIntervalMS: 500, DialTimeoutS: 1,
		Profile: &loadtest.Profile{Arrival: "burst", Seed: 17, BurstSize: 2},
		Probe: loadtest.Probe{
			Media: []loadtest.Message{{Text: "ping"}}, CadenceMS: 50,
			FirstMedia: loadtest.FirstMedia{TextContains: "candidate:ping"}, MaxGapMS: 400,
		},
	}
	data, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "load", "--workload", input, "--out", output, "--settle", "5s")
	cmd.Env = append(os.Environ(), "SEMA_API_URL="+server.URL, "SEMA_API_KEY="+usageKey, "SEMA_LOAD_SESSION_KEY="+issuer)
	log, err := cmd.CombinedOutput()
	raw, readErr := os.ReadFile(output)
	if err != nil || readErr != nil {
		t.Fatalf("compiled WebSocket load: %v, report: %v\n%s\n%s", err, readErr, log, raw)
	}
	for _, private := range []string{usageKey, issuer, "sg_"} {
		if strings.Contains(string(raw), private) || strings.Contains(string(log), private) {
			t.Fatal("WebSocket load exposed a credential")
		}
	}
	var report loadtest.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	if s := report.Summary; s.OK != 1 || s.Failures[loadtest.OutcomeRefused] != 1 || s.DeniedMinutes != .02 ||
		s.FailedMinutes != 0 || s.FirstUseful.Samples != 1 || !report.Usage.Clean || report.Usage.Matched != 1 ||
		report.Generator.SendSamples == 0 || report.Generator.SkippedArrivals != 0 {
		t.Fatalf("WebSocket load burst: %+v", report)
	}
}
