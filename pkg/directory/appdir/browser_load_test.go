package appdir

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
	"time"

	"github.com/semaphoreinf/platform/pkg/loadtest"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

func testBrowserLoadCLI(t *testing.T, ctx context.Context, store *Store, relay *turnrelay.Relay,
	org, owner, issuer, app, gatewayURL, chrome, listen string,
) {
	t.Helper()
	usageKey, err := store.IssueOrgAppReadKey(ctx, owner, org, app, "browser fixture usage", []string{OrgReadUsage}, 600)
	if err != nil {
		t.Fatal(err)
	}
	api := http.NewServeMux()
	api.HandleFunc("POST /v1/orgs/"+org+"/apps/"+app+"/session-grants", func(w http.ResponseWriter, r *http.Request) {
		grant, err := store.IssueSessionGrant(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), org, app, 600)
		browserLoadReply(w, grant, err)
	})
	api.HandleFunc("GET /v1/orgs/"+org+"/usage/report", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		from, _ := time.Parse(time.RFC3339Nano, q.Get("from"))
		to, _ := time.Parse(time.RFC3339Nano, q.Get("to"))
		result, err := store.OrgUsageWindow(r.Context(), strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), org, q.Get("app"), from, to)
		browserLoadReply(w, result, err)
	})
	server := httptest.NewServer(api)
	defer server.Close()

	w := loadtest.Workload{
		App: app, Organization: org, GatewayURL: gatewayURL, Transport: "webrtc",
		Sessions: 1, Concurrency: 1, SessionSeconds: 3, DialTimeoutS: 15,
		Probe: loadtest.Probe{Media: []loadtest.Message{{Text: "blue"}, {Text: "red"}}, CadenceMS: 250, MaxGapMS: 900},
	}
	run := func(profile *loadtest.Profile) loadtest.Report {
		t.Helper()
		w.Profile = profile
		dir := t.TempDir()
		input, output := filepath.Join(dir, "workload.json"), filepath.Join(dir, "report.json")
		data, err := json.Marshal(w)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(input, data, 0o600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, os.Getenv("SEMA_TEST_APP_BINARY"), "load", "--workload", input, "--out", output,
			"--settle", "45s", "--browser", chrome, "--browser-listen", listen)
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+server.URL, "SEMA_API_KEY="+usageKey.Token, "SEMA_LOAD_SESSION_KEY="+issuer)
		log, err := cmd.CombinedOutput()
		raw, readErr := os.ReadFile(output)
		if err != nil || readErr != nil {
			t.Fatalf("compiled browser load: %v, report: %v\n%s\n%s", err, readErr, log, raw)
		}
		for _, private := range []string{usageKey.Token, issuer, "sg_", "wa_"} {
			if strings.Contains(string(raw), private) || strings.Contains(string(log), private) {
				t.Fatal("browser load emitted a credential")
			}
		}
		var report loadtest.Report
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		return report
	}

	reconnect := run(&loadtest.Profile{Arrival: "fixed", ReconnectPercent: 100, ReconnectDelayMS: 450})
	if len(reconnect.Sessions) != 2 || reconnect.Summary.PlannedDrops != 1 || reconnect.Summary.OK != 1 ||
		reconnect.Summary.StateLosses != 1 || reconnect.Summary.FirstUseful.Samples != 2 ||
		reconnect.Summary.SignalingAttach.Samples != 2 || reconnect.Usage.Matched != 2 || !reconnect.Usage.Clean ||
		reconnect.Generator.SendSamples == 0 {
		t.Fatalf("WebRTC load reconnect: %+v", reconnect)
	}
	if timing := reconnect.Timing; timing == nil || timing.ICEPairRTT.Samples != 2 ||
		timing.FrameInterval.Samples != 2 || timing.ReconnectUseful.Samples != 1 ||
		timing.WebSocketPeerRTT.Samples != 0 || timing.MatchedEcho.Samples != 0 {
		t.Fatalf("browser timing mixed transport phases or lost samples: %+v", timing)
	}
	for _, session := range reconnect.Sessions {
		stats, ok := relay.Stats(session.SessionID)
		if session.ControlChanges <= 0 || session.Received < 3 || !ok || stats.PeerBytesIn == 0 || stats.PeerBytesOut == 0 {
			t.Fatalf("WebRTC load did not decode controlled video through TURN: %+v, %+v", session, stats)
		}
		if (session.ICECandidateType != "relay" && session.ICECandidateType != "prflx") ||
			session.ICERelayProtocol != "udp" || len(session.DecodedColors) != 2 {
			t.Fatalf("load report did not prove decoded red/blue media over TURN: %+v", session)
		}
	}
	abandon := run(&loadtest.Profile{Arrival: "fixed", AbandonPercent: 100})
	if len(abandon.Sessions) != 1 || abandon.Summary.PlannedAbandons != 1 || abandon.Summary.SignalingAttach.Samples != 0 ||
		abandon.Usage.Matched != 1 || !abandon.Usage.Clean || abandon.Usage.EndReasons[abandon.Sessions[0].SessionID] != "attach_timeout" {
		t.Fatalf("WebRTC load abandonment: %+v", abandon)
	}
	w.DialTimeoutS = 40
	late := run(&loadtest.Profile{Arrival: "fixed", LateAttachPercent: 100, Seed: 15})
	if len(late.Sessions) != 1 || late.Summary.OK != 1 || late.Summary.SignalingAttach.Samples != 1 ||
		!late.Usage.Clean || late.Usage.Matched != 1 || late.Sessions[0].AttachDelayMS < 25000 ||
		late.Summary.SignalingAttach.P99 < float64(late.Sessions[0].AttachDelayMS)-2 {
		t.Fatalf("WebRTC late attachment: %+v", late)
	}
	t.Log("compiled browser load decoded controlled video, reconciled fresh reconnect, waited for unmetered abandonment and measured late attachment")
}

func browserLoadReply(w http.ResponseWriter, data any, err error) {
	w.Header().Set("Content-Type", "application/json")
	if err != nil {
		w.WriteHeader(http.StatusForbidden)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": err == nil, "data": data})
}
