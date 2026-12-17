package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appstarter "github.com/semaphoreinf/platform/apps"
	"github.com/semaphoreinf/platform/cmd/sema-app/term"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

var screenNow = time.Date(2026, 12, 16, 18, 0, 0, 0, time.UTC)

func envelope(t *testing.T, data any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"ok": true, "data": data})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func ptr[T any](v T) *T { return &v }

func at(d time.Duration) *time.Time { v := screenNow.Add(-d); return &v }

// screenFixtures are replies in the server's own types, one per screen state worth seeing.
func screenFixtures() []struct {
	name, screen string
	data         any
} {
	serving := appdir.OrgAppStatus{App: "my-app", ActiveRevision: "rev_13a9f0c2d4e5", DesiredRevision: "rev_13a9f0c2d4e5",
		TrafficPhase: "serving", OpenSessions: 1, ReadyReplicas: 2, AvailableSlots: 3, SessionPath: "/v1/orgs/org_3f9a/apps/my-app/session",
		Spec: &appdir.AppSpecSummary{Protocol: "websocket", Recycle: "reuse", SessionsPerReplica: 2, MinWarm: 1, MaxReplicas: 4, GPU: appspec.GPU{Type: "L40S", Count: 1}}}
	deploying := appdir.OrgAppStatus{App: "voice-agent", ActiveRevision: "rev_08", DesiredRevision: "rev_09", TrafficPhase: "serving",
		ReadyReplicas: 1, StartingReplicas: 1, Spec: &appdir.AppSpecSummary{MaxReplicas: 2}}
	suspended := appdir.OrgAppStatus{App: "world-demo", ActiveRevision: "rev_04", DesiredRevision: "rev_04", TrafficPhase: "suspended"}
	status := appdir.OrgApp{OrgAppStatus: serving,
		ResolvedImage: &appspec.ResolvedImage{Reference: "registry.semafore.app/acme/my-app@sha256:9f2c1b7e4d3a00112233445566778899aabbccddeeff00112233445566778899"},
		Runtime: &appdir.OrgAppRuntime{Replicas: []appdir.AppReplicaRuntime{
			{ReplicaID: "rep_8c1e5d2a9b", RevisionID: "rev_13a9f0c2d4e5", Phase: "ready", CapacitySlots: 2, HeldSlots: 1, AvailableSlots: 1, LaunchedAt: at(3*time.Hour + 12*time.Minute)},
			{ReplicaID: "rep_19ab77c0de", RevisionID: "rev_13a9f0c2d4e5", Phase: "ready", CapacitySlots: 2, AvailableSlots: 2, LaunchedAt: at(41 * time.Minute)},
		}}}
	failing := status
	failing.AvailableSlots = 0
	failing.Runtime = &appdir.OrgAppRuntime{
		Replicas:         []appdir.AppReplicaRuntime{{ReplicaID: "rep_02ff", RevisionID: "rev_14", Phase: "starting", StartupPhase: "application_startup", CapacitySlots: 2}},
		RecentFailures:   []appdir.DiagnosticFailure{{Replica: "rep_01aa", Reason: "health check returned 503", At: screenNow.Add(-4 * time.Minute)}},
		PlacementBlocked: &appdir.PlacementBlock{Reason: "no provider offers L40S in this region", Since: screenNow.Add(-10 * time.Minute)},
	}
	coldStart := status
	coldStart.Runtime = &appdir.OrgAppRuntime{Replicas: status.Runtime.Replicas, Allocations: []appdir.AppAllocationRuntime{
		{AllocationID: "alloc_old", Start: &appdir.StartTimeline{StartedAt: screenNow.Add(-26 * time.Hour), Phases: []appdir.TimelinePhase{{Name: appdir.PhaseMachineBoot, Seconds: ptr(90.0)}}}},
		{AllocationID: "alloc_8c1e5d2a9b77", Start: &appdir.StartTimeline{StartedAt: screenNow.Add(-10 * time.Minute), AdmittableSeconds: ptr(262.4), ReadySeconds: ptr(261.0), Phases: []appdir.TimelinePhase{
			{Name: appdir.PhaseMachineBoot, Seconds: ptr(101.8)},
			{Name: appdir.PhaseWeights, StartSeconds: 101.8, Seconds: ptr(48.2), Bytes: 17_500_000_000},
			{Name: appdir.PhaseImagePull, StartSeconds: 102.3, Seconds: ptr(71.0)},
			{Name: appdir.PhaseImagePullWait, StartSeconds: 150.4, Seconds: ptr(22.9)},
			{Name: "artifact_verification", StartSeconds: 173.3, Seconds: ptr(3.4)},
			{Name: "container_creation", StartSeconds: 176.7, Seconds: ptr(0.6)},
			{Name: "application_startup", StartSeconds: 177.3, Seconds: ptr(83.7)},
		}}},
	}}
	stillStarting := status
	stillStarting.Runtime = &appdir.OrgAppRuntime{Allocations: []appdir.AppAllocationRuntime{
		{AllocationID: "alloc_02ff", Start: &appdir.StartTimeline{StartedAt: screenNow.Add(-3 * time.Minute), Phases: []appdir.TimelinePhase{
			{Name: appdir.PhaseMachineBoot, Seconds: ptr(64.0)},
			{Name: appdir.PhaseWeights, StartSeconds: 64},
			{Name: appdir.PhaseImagePull, StartSeconds: 65, Seconds: ptr(12.0), Failed: true},
		}}},
	}}
	staged := appdir.OrgDeployment{ID: "op_51c0aa77e2", App: "my-app", RevisionID: "rev_14b2", State: "staged", CandidateReady: true,
		Image: "r/acme/my-app@sha256:77ae1c2b3d4e5f60718293a4b5c6d7e8f9a0b1c2d3e4f5a6b7c8d9e0f1a2b3c4", CreatedAt: screenNow.Add(-2 * time.Minute), UpdatedAt: screenNow.Add(-1 * time.Minute)}
	promoted := appdir.OrgDeployment{ID: "op_19ff", App: "my-app", RevisionID: "rev_13a9", State: "promoted", Image: staged.Image, CreatedAt: screenNow.Add(-26 * time.Hour), UpdatedAt: screenNow.Add(-26 * time.Hour)}
	failed := staged
	failed.CandidateReady = false
	failed.StartupFailure = &appdir.StartupFailure{ReplicaID: "rep_02ff", Phase: "application_startup", Reason: "process exited with code 1", FailedAt: screenNow.Add(-30 * time.Second)}
	return []struct {
		name, screen string
		data         any
	}{
		{"app_list", "app list", appdir.OrgAppPage{Apps: []appdir.OrgAppStatus{serving, deploying, suspended}, NextAfter: "world-demo"}},
		{"app_list_empty", "app list", appdir.OrgAppPage{Apps: []appdir.OrgAppStatus{}}},
		{"app_status", "app status", status},
		{"app_status_failing", "app status", failing},
		{"app_status_cold_start", "app status", coldStart},
		{"app_status_still_starting", "app status", stillStarting},
		{"deployment_list", "deployment list", []appdir.OrgDeployment{staged, promoted}},
		{"deployment_ready", "deployment status", staged},
		{"deployment_failed", "deployment status", failed},
		{"usage_totals", "app usage", appdir.OrgUsagePage{Apps: []appdir.UsageTotal{{App: "my-app", Sessions: 702, SessionMinutes: 3204.4}, {App: "voice-agent", Sessions: 3, SessionMinutes: 2.5}}}},
		{"usage_report", "app usage", appdir.OrgUsageReport{From: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), App: "my-app",
			SessionCount: 4, SessionMinutes: 31.5, UnconnectedCount: 1, Sessions: []appdir.OrgUsageSession{
				{EndedAt: time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC), SessionMinutes: 12}, {EndedAt: time.Date(2026, 12, 10, 11, 0, 0, 0, time.UTC), SessionMinutes: 8},
				{EndedAt: time.Date(2026, 12, 12, 9, 0, 0, 0, time.UTC), SessionMinutes: 1.5}, {EndedAt: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC), SessionMinutes: 10}}}},
		{"usage_report_empty", "app usage", appdir.OrgUsageReport{From: time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC), Sessions: []appdir.OrgUsageSession{}}},
		{"diagnostics", "app diagnostics", appdir.AppDiagnostics{App: "my-app",
			Failures: []appdir.DiagnosticFailure{{Kind: "startup", Replica: "rep_5d20aa", Phase: "application_startup", Reason: "health returned 503 for 4m0s", At: screenNow.Add(-4 * time.Minute)},
				{Kind: "recycle", Replica: "rep_77", Phase: "device_baseline", Reason: "GPU memory did not return to idle", At: screenNow.Add(-time.Hour)}},
			Events: []appdir.DiagnosticEvent{{At: screenNow.Add(-5 * time.Minute), Replica: "rep_5d20aa", Kind: "state", Name: "starting"}}}},
		{"diagnostics_clean", "app diagnostics", appdir.AppDiagnostics{App: "my-app"}},
		{"replica_logs", "app logs", []appdir.ReplicaLog{{ReplicaID: "rep_8c1e", State: "ready", Tail: "loading model\nlistening on :8080\n", UpdatedAt: screenNow.Add(-2 * time.Minute)}}},
		{"session_grant", "session grant", appdir.SessionGrant{Token: "sg_8f3Kq2Lm9VxT4bNcW7hY", ExpiresAt: screenNow.Add(60 * time.Second), MaxDuration: 600}},
		{"session_end_settled", "session end", appdir.OrgSessionEnd{SessionID: "7f3a0011223344556677889900aabbcc", Phase: "ended", RequestedAt: at(5 * time.Second), EndedAt: at(4 * time.Second), EndReason: "ended_by_org", SessionMinutes: ptr(4.2)}},
		{"session_end_unconnected", "session end", appdir.OrgSessionEnd{SessionID: "7f3a0011223344556677889900aabbcc", Phase: "ended", RequestedAt: at(5 * time.Second), EndedAt: at(4 * time.Second), EndReason: "ended_by_org"}},
		{"session_end_ending", "session end", appdir.OrgSessionEnd{SessionID: "7f3a0011223344556677889900aabbcc", Phase: "ending", RequestedAt: at(time.Second)}},
		{"org_list", "org list", []appdir.Organization{{ID: "org_3f9a", Name: "acme", Role: "owner", State: "active"}, {ID: "org_77b1", Name: "acme-labs", Role: "viewer", State: "archived"}}},
		{"org_create", "org create", appdir.Organization{ID: "org_3f9a", Name: "acme", Role: "owner", State: "active"}},
		{"members", "org members", []appdir.OrgMember{{Subject: "usr_01", Email: "you@example.com", Role: "owner"}, {Subject: "usr_02", Email: "sam@example.com", Role: "admin"}}},
		{"audit", "org audit", []appdir.OrgAuditEvent{
			{ActorKind: "human", ActorID: "usr_01", ActorLabel: "you@example.com", Action: "app.deployed", Target: "my-app", CreatedAt: screenNow.Add(-80 * time.Minute), Result: "succeeded"},
			{ActorKind: "service_key", ActorID: "key_5b1e", ActorLabel: "ci", Action: "registry.push_authorized", Target: "voice-agent", CreatedAt: screenNow.Add(-3 * time.Hour), Result: "succeeded"},
			{ActorKind: "system", ActorID: "app-delete", Action: "app.deleted", Target: "old-backend", CreatedAt: screenNow.Add(-50 * time.Hour), Result: "succeeded"},
			{ActorKind: "human", ActorID: "usr_02", ActorLabel: "sam@example.com", Action: "key.revoked", Target: "key_9", CreatedAt: screenNow.Add(-51 * time.Hour), Result: "denied"}}},
		{"archive_pending", "org archive-status", appdir.OrgArchive{OrgID: "org_3f9a", Phase: "archiving", RequestedAt: at(time.Minute), OpenSessions: 2}},
		{"key_list", "org-key list", []appdir.OrgServiceKey{
			{ID: "key_5b1e", Name: "backend", Scopes: []string{"apps:read", "deploy:write"}, ExpiresAt: screenNow.Add(23 * time.Hour), LastUsedAt: at(2 * time.Minute)},
			{ID: "key_77aa", Name: "ender", App: "my-app", Scopes: []string{"sessions:end"}, ExpiresAt: screenNow.Add(29 * 24 * time.Hour)},
			{ID: "key_0001", Name: "old", Scopes: []string{"apps:read"}, ExpiresAt: screenNow.Add(time.Hour), RevokedAt: at(time.Hour)}}},
		{"key_create", "org-key create", appdir.OrgServiceKey{ID: "key_5b1e", Name: "backend", Scopes: []string{"apps:read", "deploy:write"}, ExpiresAt: screenNow.Add(24 * time.Hour), Token: "svc_example_screen_fixture"}},
		{"secret_create", "org-secret create", appdir.OrgSecretVersion{ID: "sv_19c4", App: "my-app", Name: "HF_TOKEN", CreatedAt: screenNow}},
		{"invite_create", "invite create", appdir.OrgInvite{ID: "inv_51", Token: "inv_tok_abc123", ExpiresAt: screenNow.Add(7 * 24 * time.Hour)}},
		{"app_pause", "app pause", appdir.OrgApp{OrgAppStatus: appdir.OrgAppStatus{App: "my-app", ActiveRevision: "rev_13", DesiredRevision: "rev_13", TrafficPhase: "paused", OpenSessions: 1}}},
		{"app_drain", "app drain", appdir.WorkerRelease{Allocation: "alloc_8c1e5d2a9b77", RequestedAt: screenNow}},
		{"app_replace", "app replace", appdir.WorkerReplacement{ID: "wr_51", Worker: "alloc_8c1e", App: "my-app", Revision: "rev_13", State: "pending", RequestedAt: screenNow}},
		{"revision", "deployment revision", appdir.OrgRevision{ID: "rev_13a9", App: "my-app", SpecSHA256: "0123456789abcdef0123", CreatedAt: screenNow.Add(-50 * time.Hour),
			ResolvedImage: &appspec.ResolvedImage{Reference: staged.Image, Platform: "linux/amd64"}, SecretVersions: []string{"sv_1"},
			Artifacts: &appspec.ArtifactManifest{MountPath: "/weights", Files: []appspec.ArtifactFile{{Path: "a", Size: 2 << 30}, {Path: "b", Size: 512 << 20}}}}},
	}
}

func TestScreensGolden(t *testing.T) {
	inUTC(t)
	modes := map[string]term.Mode{
		"nocolor": {Interactive: true, Unicode: true},
		"color":   {Interactive: true, Color: true, Unicode: true},
		"ascii":   {Interactive: true},
	}
	for _, f := range screenFixtures() {
		var all strings.Builder
		for _, name := range []string{"nocolor", "ascii", "color"} {
			got, ok := renderScreen(f.screen, modes[name], envelope(t, f.data), screenNow)
			if !ok {
				t.Fatalf("%s: screen declined its own reply type", f.name)
			}
			for _, line := range strings.Split(strings.TrimSuffix(got, "\n"), "\n") {
				if n := term.Visible(line); n > term.Width {
					t.Errorf("%s/%s: line is %d columns: %q", f.name, name, n, line)
				}
				if name == "ascii" {
					for _, r := range line {
						if r > 0x7e {
							t.Errorf("%s/ascii: non-ASCII %q in %q", f.name, r, line)
							break
						}
					}
				}
			}
			all.WriteString("== " + name + "\n" + got)
		}
		path := filepath.Join("testdata", "screens", f.name+".golden")
		if *updateGolden {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(all.String()), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("%v (run with -update-golden)", err)
		}
		if all.String() != string(want) {
			t.Errorf("%s differs from %s:\n%s", f.name, path, all.String())
		}
	}
}

// Screens never draw for a pipe, an error reply or data they do not recognise: the caller
// prints the JSON exactly as before.
func TestScreensDeclineAndFallBack(t *testing.T) {
	tty := term.Mode{Interactive: true, Unicode: true}
	for name, tc := range map[string]struct {
		mode  term.Mode
		reply string
	}{
		"piped":        {term.Plain, `{"ok":true,"data":{"apps":[]}}`},
		"error":        {tty, `{"ok":false,"error":"nope"}`},
		"wrong shape":  {tty, `{"ok":true,"data":[1,2]}`},
		"not json":     {tty, `plain`},
		"unknown verb": {tty, `{"ok":true,"data":{}}`},
	} {
		screen := "app list"
		if name == "unknown verb" {
			screen = "app nonsense"
		}
		if out, ok := renderScreen(screen, tc.mode, []byte(tc.reply), screenNow); ok {
			t.Errorf("%s: drew %q", name, out)
		}
	}
	var out strings.Builder
	if err := printReply(&out, "app list", []byte(`{"ok":true,"data":{"apps":[]}}`)); err != nil {
		t.Fatal(err)
	}
	if out.String() != "{\n  \"ok\": true,\n  \"data\": {\n    \"apps\": []\n  }\n}\n" {
		t.Fatalf("a non-terminal writer must get the indented JSON, got %q", out.String())
	}
}

func TestRelativeTimes(t *testing.T) {
	for _, tc := range []struct {
		got, want string
	}{
		{ago(screenNow.Add(-30*time.Second), screenNow), "just now"},
		{ago(screenNow.Add(-4*time.Minute), screenNow), "4 min ago"},
		{ago(screenNow.Add(-time.Hour), screenNow), "1 hour ago"},
		{ago(screenNow.Add(-30*time.Hour), screenNow), "yesterday"},
		{ago(time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC), screenNow), "Dec 2"},
		{ago(time.Date(2025, 12, 2, 9, 0, 0, 0, time.UTC), screenNow), "Dec 2 2025"},
		{ago(time.Time{}, screenNow), ""},
		{until(screenNow.Add(23*time.Hour), screenNow), "in 23 hours"},
		{until(screenNow.Add(-time.Second), screenNow), "expired"},
		{until(screenNow.Add(45*time.Second), screenNow), "in 45s"},
		{until(screenNow.Add(90*time.Hour), screenNow), "in 3 days"},
		{uptime(screenNow.Add(-(3*time.Hour + 12*time.Minute)), screenNow), "3h 12m"},
		{uptime(screenNow.Add(-50*time.Hour), screenNow), "2d 2h"},
		{thousands(1234567), "1,234,567"},
		{minutes(3204.4), "3,204 min"},
		{minutes(2.25), "2.2 min"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestStyledLogLines(t *testing.T) {
	inUTC(t)
	m := term.Mode{Interactive: true, Unicode: true}
	at := time.Date(2026, 12, 16, 16, 41, 2, 0, time.UTC)
	for _, tc := range []struct {
		line followLine
		want string
	}{
		{followLine{At: at, Stream: "stdout", Text: "listening on :8080\n"}, "16:41:02  rep_8c1e5d          listening on :8080"},
		{followLine{At: at, Stream: "stdout", Text: "session start", SessionID: "7f3a0011223344556677889900aabbcc"}, "16:41:02  rep_8c1e5d 7f3a0011 session start"},
		{followLine{At: at, Stream: "stderr", Text: "boom \x1b]0;owned\x07\x1b[2J"}, "16:41:02  rep_8c1e5d          boom �]0;owned��[2J"},
		{followLine{At: at, Stream: "platform", Text: "replica.state.ready"}, "16:41:02  ── rep_8c1e5d replica.state.ready ──"},
	} {
		if got := styledLogLine(m, "rep_8c1e5d2a9b", tc.line); got != tc.want {
			t.Errorf("got  %q\nwant %q", got, tc.want)
		}
	}
	colour := term.Mode{Interactive: true, Color: true, Unicode: true}
	if a, b := styledLogLine(colour, "rep_a", followLine{At: at, Text: "x"}), styledLogLine(colour, "rep_a", followLine{At: at, Text: "y"}); a[:40] != b[:40] {
		t.Error("one worker must keep one colour")
	}
}

func TestLoginPromptAndWhoami(t *testing.T) {
	m := term.Mode{Interactive: true, Unicode: true}
	var out strings.Builder
	printLoginPrompt(m, &out, "https://console.semafore.app/cli/authorize", "KQ7M-4XRT", true)
	for _, want := range []string{"■ Sign in to Semafore console.semafore.app", "Your code   K Q 7 M  ·  4 X R T", "› Opened console.semafore.app in your browser."} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("prompt lacks %q:\n%s", want, out.String())
		}
	}
	out.Reset()
	printLoginPrompt(m, &out, "https://console.semafore.app/cli/authorize", "KQ7M-4XRT", false)
	if !strings.Contains(out.String(), "› Open https://console.semafore.app/cli/authorize") {
		t.Errorf("no-browser prompt must give the whole link:\n%s", out.String())
	}
	card := whoamiCard(m, "https://api.semafore.app", "you@example.com", "usr_01", "org_3f9a")
	for _, want := range []string{"■ you@example.com", "Origin      api.semafore.app", "Org         org_3f9a", "switch organization"} {
		if !strings.Contains(card, want) {
			t.Errorf("whoami lacks %q:\n%s", want, card)
		}
	}
}

func TestAuthSessionsScreen(t *testing.T) {
	used := screenNow.Add(-3 * time.Minute)
	lines := sessionsScreen(term.Mode{Interactive: true}, "https://api.semafore.app", []hostedSessionRow{
		{ID: "hs_aaaa", Kind: "cli", Label: "darwin/arm64", LastUsedAt: &used, ExpiresAt: screenNow.Add(20 * 24 * time.Hour), Current: true},
		{ID: "hs_bbbb", Kind: "web", ExpiresAt: screenNow.Add(2 * time.Hour)},
	}, screenNow)
	got := strings.Join(lines, "\n")
	for _, want := range []string{"# Your sessions api.semafore.app - 2 sessions", "*   hs_aaaa   darwin/arm64   cli    3 min ago", "hs_bbbb   -              web    never       in 2 hours", "> sema-app auth sessions revoke ID"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
}

func TestInitScreenAndStarterQuestion(t *testing.T) {
	m := term.Mode{Interactive: true, Unicode: true}
	files, err := appstarter.Echo("my-app", appstarter.Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(initScreen(m, "my-app", "echo", files), "\n")
	for _, want := range []string{"✓ Created my-app/  echo starter · 8 files", "├─ app.json", "image, protocol, health and scaling", "└─ fixture.json", "› cd my-app && sema-app run"} {
		if !strings.Contains(got, want) {
			t.Errorf("init screen lacks %q:\n%s", want, got)
		}
	}
	for answer, want := range map[string]string{"\n": "echo", "2\n": "llm", "llm\n": "llm", "1": "echo"} {
		var out strings.Builder
		if picked, err := askStarter(m, strings.NewReader(answer), &out); err != nil || picked != want {
			t.Errorf("answer %q: %q %v", answer, picked, err)
		}
	}
	if _, err := askStarter(m, strings.NewReader("rust\n"), io.Discard); cliExitCode(err) != 2 {
		t.Errorf("unknown starter: %v", err)
	}
	if _, err := askStarter(m, strings.NewReader(""), io.Discard); cliExitCode(err) != 2 {
		t.Errorf("no answer: %v", err)
	}
}

type readyAfter struct{ calls, after int }

func (r *readyAfter) Start(context.Context) error   { return nil }
func (r *readyAfter) Close(context.Context) error   { return nil }
func (r *readyAfter) Ready() bool                   { r.calls++; return r.calls > r.after }
func (r *readyAfter) Endpoint() string              { return "" }
func (r *readyAfter) Recycle(context.Context) error { return nil }

// run says Ready only when the real control handler reports it, with the run's own token.
func TestRunWaitsForTheControlAddressToReportReady(t *testing.T) {
	replica := &readyAfter{after: 2}
	server := httptest.NewServer(controlHandler(replica, "tok"))
	defer server.Close()
	control := strings.TrimPrefix(server.URL, "http://")
	if ready, err := localReady(context.Background(), server.Client(), control, "wrong"); err == nil || ready {
		t.Fatalf("a wrong token must not read as ready: %v %v", ready, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := waitLocalReady(ctx, server.Client(), control, "tok"); err != nil || replica.calls != 3 {
		t.Fatalf("ready after %d polls: %v", replica.calls, err)
	}
	var out strings.Builder
	view := &runView{m: term.Mode{Interactive: true, Unicode: true}, out: &out, name: "my-app"}
	if err := view.build("sema-local/my-app:dev", func(log io.Writer) error {
		_, _ = io.WriteString(log, "#5 [1/2] FROM python\n#5 CACHED\n#6 [2/2] COPY server.py /app/\n#6 DONE 0.1s\n")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "sema-local/my-app:dev · 2 steps, 1 cached") {
		t.Errorf("build line: %q", out.String())
	}
	out.Reset()
	failed := errors.New("the Dockerfile did not build")
	if err := view.build("t", func(log io.Writer) error { _, _ = io.WriteString(log, "#7 ERROR: pip failed\n"); return failed }); err != failed || !strings.Contains(out.String(), "#7 ERROR: pip failed") {
		t.Errorf("a failed build must show its log's end: %v %q", err, out.String())
	}
	var plain *runView
	if err := plain.build("t", func(log io.Writer) error {
		if log != nil {
			t.Error("a nil view must forward the build log as before")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorScreen(t *testing.T) {
	checks := []doctorCheck{
		{"binary", "pass", "dev darwin/arm64"},
		{"docker", "pass", "linux/arm64 daemon is reachable. Running linux/amd64 images requires emulation"},
		{"port", "warn", "127.0.0.1:8080 is in use; sema-app run will use a free port instead"},
		{"gpu", "skip", "use --gpu to check NVIDIA device visibility"},
		{"hosted-api", "fail", "could not reach the hosted HTTPS API. Check DNS, TLS, and ingress"},
	}
	got := strings.Join(doctorScreen(term.Mode{Interactive: true}, checks), "\n")
	for _, want := range []string{
		"+ sema-app     dev darwin/arm64",
		"+ Docker       linux/arm64 daemon is reachable\n                 Running linux/amd64 images requires emulation",
		"! Port         127.0.0.1:8080 is in use\n                 sema-app run will use a free port instead",
		"- GPU          use --gpu to check NVIDIA device visibility",
		"x Hosted API   could not reach the hosted HTTPS API\n                 Check DNS, TLS, and ingress",
		"2 passed - 1 warned - 1 failed - 1 skipped",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("doctor lacks %q:\n%s", want, got)
		}
	}
}

func TestCompletionSetupAndScript(t *testing.T) {
	for _, shell := range []string{"bash", "zsh", "fish"} {
		got := strings.Join(completionSetup(term.Mode{Interactive: true, Unicode: true}, shell), "\n")
		if !strings.Contains(got, "sema-app completion "+shell) || !strings.Contains(got, "■ completion "+shell) {
			t.Errorf("%s setup:\n%s", shell, got)
		}
		var script strings.Builder
		if err := writeCLICompletion(&script, shell); err != nil || !strings.HasPrefix(script.String(), "# sema-app ") {
			t.Errorf("%s: piped output must stay the script: %v %.40q", shell, err, script.String())
		}
	}
}

func TestValidateScreenPointsAtTheLine(t *testing.T) {
	files, err := appstarter.Echo("my-app", appstarter.Options{})
	if err != nil {
		t.Fatal(err)
	}
	good := files[0].Data
	m := term.Mode{Interactive: true}
	show := func(data []byte) string {
		spec, err := appspec.Parse(data)
		return strings.Join(validateScreen(m, "app.json", data, spec, err), "\n")
	}
	if got := show(bytes.Replace(good, []byte(`"startup_timeout_s": `), []byte(`"startup_timeout_s": "10m", "x_": `), 1)); !strings.Contains(got, "health.startup_timeout_s must be a number, not a string") {
		t.Errorf("type message:\n%s", got)
	}
	if got := show(good); !strings.Contains(got, "+ Valid my-app  websocket") || !strings.Contains(got, "spec sha256 ") {
		t.Errorf("valid spec:\n%s", got)
	}
	cases := []struct{ name, from, to, want string }{
		{"wrong type", `"startup_timeout_s": `, `"startup_timeout_s": "10m", "x_": `, `"startup_timeout_s": "10m"`},
		{"unknown field", `"name": `, `"nmae": "x", "name": `, `"nmae": "x"`},
	}
	for _, c := range cases {
		bad := bytes.Replace(good, []byte(c.from), []byte(c.to), 1)
		if bytes.Equal(bad, good) {
			t.Fatalf("%s: the starter spec has no %q", c.name, c.from)
		}
		got := show(bad)
		lines := strings.Split(got, "\n")
		var at int
		for i, l := range lines {
			if strings.Contains(l, c.want) {
				at = i
			}
		}
		if at == 0 || !strings.Contains(lines[at-1], "x line ") || !strings.Contains(lines[at+1], "^") {
			t.Errorf("%s: no pointer at %q:\n%s", c.name, c.want, got)
			continue
		}
		// The caret sits under the start of the offending text.
		if caret, value := strings.Index(lines[at+1], "^"), strings.Index(lines[at], c.want[len(c.want)-5:]); c.name == "wrong type" && caret != value || c.name == "unknown field" && caret != strings.Index(lines[at], c.want[:1]) {
			t.Errorf("%s: caret misplaced:\n%s", c.name, got)
		}
	}
	if got := show([]byte("{\n  \"name\": \"a\",,\n}")); !strings.Contains(got, "x line 2") {
		t.Errorf("syntax error:\n%s", got)
	}
}

// inUTC shows clock times in UTC for one test. TZ alone is not enough: Go reads the
// local zone once, and an earlier test may already have loaded the machine's.
func inUTC(t *testing.T) {
	t.Helper()
	saved := time.Local
	time.Local = time.UTC
	t.Cleanup(func() { time.Local = saved })
}

func TestImportViewFollowsTheJob(t *testing.T) {
	var out strings.Builder
	v := &importView{m: term.Mode{Interactive: true, Unicode: true}, out: &out, total: 9_000_000_000, files: 5, start: screenNow}
	job := appdir.ArtifactImport{ID: "imp_8a2d", State: "running", DownloadedBytes: 3_000_000_000, ReusedBytes: 1_000_000_000}
	if got := v.label(job); got != "Copying · 4.00 GB of 9.00 GB · imp_8a2d" {
		t.Errorf("label %q", got)
	}
	var none *importView
	none.update(job) // a plain run has no view; polling must not panic
	v.started(job)
	job.State, job.ArtifactID, job.Attempt = "succeeded", "sha256:"+strings.Repeat("ab", 32), 2
	if err := v.finish(job, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Ctrl-C stops watching; the import keeps going.", "3.00 GB downloaded · 1.00 GB already stored", "2 attempts", "› sema-app artifact import-status --job imp_8a2d"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("lacks %q:\n%s", want, out.String())
		}
	}
}

func TestRemoteDeployLines(t *testing.T) {
	m := term.Mode{Interactive: true, Unicode: true}
	op := appdir.OrgManagedDeployment{ID: "mdp_51", App: "my-app", State: "running", Reason: "building_image", BuildState: "running", BuildJobID: "bj_9",
		PreparationReason: "copying_weights", PreparationAttempts: 2, CreatedAt: screenNow.Add(-4 * time.Minute), Deadline: screenNow.Add(26 * time.Minute)}
	got := strings.Join(operationLines(m, op, screenNow), "\n")
	for _, want := range []string{"■ deploy-operation my-app · mdp_51", "● running  building image", "Build       running bj_9", "Weights     copying_weights · attempt 2 of 3", "Started     4 min ago", "› sema-app deploy-operation wait --app my-app --operation mdp_51"} {
		if !strings.Contains(got, want) {
			t.Errorf("operation lacks %q:\n%s", want, got)
		}
	}
	op.State, op.Reason = "succeeded", "live"
	if got := strings.Join(operationLines(m, op, screenNow), "\n"); strings.Contains(got, "wait --app") || strings.Contains(got, "Deadline") {
		t.Errorf("a finished operation has nothing to wait for:\n%s", got)
	}
	started := strings.Join(remoteStartedLines(m, "my-app", "mdp_51", ".sema/deploy.json", "sema-app deploy-operation wait --org org_a --app my-app --operation mdp_51"), "\n")
	if !strings.Contains(started, "Operation   mdp_51") || !strings.Contains(started, "› sema-app deploy-operation wait --org org_a") {
		t.Errorf("started:\n%s", started)
	}
	var out strings.Builder
	printBuildLog(dimWriter{m: term.Mode{Interactive: true, Color: true}, out: &out}, []byte("#5 DONE\x1b]0;x\x07\n"))
	if strings.Contains(out.String(), "\x1b]") || strings.Contains(out.String(), "\x07") || !strings.Contains(out.String(), "#5 DONE") {
		t.Errorf("build log must stay sanitised when dimmed: %q", out.String())
	}
}

func TestUploadStatusLines(t *testing.T) {
	m := term.Mode{Interactive: true, Unicode: true}
	file := func(path string, size, offset int64) appartifact.UploadFile {
		return appartifact.UploadFile{ArtifactFile: appspec.ArtifactFile{Path: path, Size: size}, Offset: offset}
	}
	partial := appartifact.UploadStatus{ID: "sha256:aa", Files: []appartifact.UploadFile{file("config.json", 2_000, 2_000), file("model.safetensors", 4_000_000_000, 1_000_000_000)}}
	got := strings.Join(uploadStatusLines(m, partial, 0), "\n")
	for _, want := range []string{"● Bundle", "1.00 GB of 4.00 GB stored", "config.json", "✓ all", "▰▰▱▱▱▱▱▱▱▱", "to resume"} {
		if !strings.Contains(got, want) {
			t.Errorf("partial lacks %q:\n%s", want, got)
		}
	}
	partial.Complete = true
	partial.Files[1].Offset = 4_000_000_000
	if got := strings.Join(uploadStatusLines(m, partial, 3*time.Second), "\n"); !strings.Contains(got, "complete · 4.00 GB verified") || strings.Contains(got, "resume") {
		t.Errorf("complete:\n%s", got)
	}
}
