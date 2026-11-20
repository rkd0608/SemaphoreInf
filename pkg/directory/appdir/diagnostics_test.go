package appdir

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/diagnostics"
)

func TestBoundedReplicaLogRedactsBeforeStoring(t *testing.T) {
	secret := "sg_" + strings.Repeat("cd", 32)
	got := boundedReplicaLog("boot ok\nAuthorization: Bearer " + secret + "\npassword=hunter2\x00")
	if strings.Contains(got, secret) || strings.Contains(got, "hunter2") || strings.Contains(got, "\x00") {
		t.Fatalf("stored tail keeps a credential or NUL: %q", got)
	}
	if !strings.Contains(got, "boot ok") || !strings.Contains(got, diagnostics.Redacted) {
		t.Fatalf("tail lost its content: %q", got)
	}
}

// OPS-03: an organization app's output is stored only after an authorized opt-in, only for
// its retention, redacted, and purged when it expires or is turned off.
func TestPgAppOutputIsOptInRedactedAndRetained(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, "output-owner", "output-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "output")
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
	m, err := dir.Join(ctx, KindAgent, "output-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: "out", Host: "127.0.0.1", Port: 9877}); err != nil || !ok {
		t.Fatalf("claim: %t, %v", ok, err)
	}
	logs := func() []ReplicaLog {
		t.Helper()
		out, err := s.OrgAppLogs(ctx, key, org.ID, spec.Name)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	stored := func() int {
		t.Helper()
		var n int
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM app_replica_logs WHERE replica_id='out'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	secret := "svc_" + strings.Repeat("ef", 32)

	// Not opted in: nothing is stored, whoever writes it.
	if err := dir.PutLogs(ctx, m, "out", "before opt-in "+secret); err != nil {
		t.Fatal(err)
	}
	if stored() != 0 || len(logs()) != 0 {
		t.Fatal("output stored before the app opted in")
	}
	if setting, err := s.OrgAppOutput(ctx, key, org.ID, spec.Name); err != nil || setting.RetentionHours != 0 {
		t.Fatalf("default setting %+v %v", setting, err)
	}
	for _, hours := range []int{-1, 721} {
		if _, err := s.SetOrgAppOutput(ctx, key, org.ID, spec.Name, hours); !errors.Is(err, ErrInvalid) {
			t.Fatalf("retention %d accepted: %v", hours, err)
		}
	}
	reader, err := s.IssueOrgServiceKey(ctx, key, org.ID, "log-reader", []string{OrgReadLogs}, 3600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetOrgAppOutput(ctx, reader.Token, org.ID, spec.Name, 24); !errors.Is(err, ErrForbidden) {
		t.Fatalf("a logs:read key turned output on: %v", err)
	}

	// Opted in for 24 hours: stored redacted, readable, audited.
	if setting, err := s.SetOrgAppOutput(ctx, key, org.ID, spec.Name, 24); err != nil || setting.RetentionHours != 24 {
		t.Fatalf("opt in: %+v %v", setting, err)
	}
	if err := dir.PutLogs(ctx, m, "out", "serving with "+secret); err != nil {
		t.Fatal(err)
	}
	got := logs()
	if len(got) != 1 || strings.Contains(got[0].Tail, secret) || !strings.Contains(got[0].Tail, "serving with svc_"+diagnostics.Redacted) {
		t.Fatalf("opted-in output: %+v", got)
	}
	if out, err := s.OrgAppLogs(ctx, reader.Token, org.ID, spec.Name); err != nil || len(out) != 1 {
		t.Fatalf("logs:read key reads output: %v %v", out, err)
	}
	events, err := s.OrgAudit(ctx, key, org.ID)
	if err != nil {
		t.Fatal(err)
	}
	audited := false
	for _, e := range events {
		audited = audited || e.Action == "app_output.retention"
	}
	if !audited {
		t.Fatalf("opt-in not audited: %+v", events)
	}

	// Past its retention: hidden at once, deleted by the purge.
	f := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	f(`UPDATE app_replica_logs SET updated_at=now()-interval '25 hours' WHERE replica_id='out'`)
	if len(logs()) != 0 {
		t.Fatal("expired output still readable")
	}
	if n, err := s.PurgeAppOutput(ctx); err != nil || n != 1 || stored() != 0 {
		t.Fatalf("purge removed %d (%v), %d left", n, err, stored())
	}

	// Turned off: existing output deleted immediately and nothing more stored.
	if err := dir.PutLogs(ctx, m, "out", "again"); err != nil || stored() != 1 {
		t.Fatalf("output after re-shipping: %d %v", stored(), err)
	}
	if setting, err := s.SetOrgAppOutput(ctx, key, org.ID, spec.Name, 0); err != nil || setting.RetentionHours != 0 {
		t.Fatalf("opt out: %+v %v", setting, err)
	}
	if stored() != 0 {
		t.Fatal("output kept after opting out")
	}
	if err := dir.PutLogs(ctx, m, "out", "after opt-out"); err != nil || stored() != 0 {
		t.Fatalf("output stored after opting out: %d %v", stored(), err)
	}
}

// The controller purges expired app output on its own schedule.
func TestPgRunScalerPurgesExpiredAppOutput(t *testing.T) {
	f := newPreparedFleet(t)
	if _, err := f.s.SetOrgAppOutput(f.ctx, f.key, f.org, fleetApp, 1); err != nil {
		t.Fatal(err)
	}
	f.scale(ScaleReport{Allocated: 1})
	f.scale(ScaleReport{})
	var allocation string
	for _, ids := range f.open() {
		allocation = ids[0]
	}
	m := startReplica(f, allocation, "purged")
	if err := f.s.PutLogs(f.ctx, m, "purged", "kept for an hour"); err != nil {
		t.Fatal(err)
	}
	f.exec(`UPDATE app_replica_logs SET updated_at=now()-interval '2 hours' WHERE replica_id='purged'`)
	cfg := f.cfg
	cfg.Tick, cfg.OutputPurgeEvery = 20*time.Millisecond, 20*time.Millisecond
	ctx, cancel := context.WithTimeout(f.ctx, 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunScaler(ctx, cfg) }()
	for {
		var n int
		if err := f.s.pool.QueryRow(f.ctx, `SELECT count(*) FROM app_replica_logs WHERE replica_id='purged'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			break
		}
		if ctx.Err() != nil {
			t.Fatal("expired output was never purged")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestRecycleFailureReasonIsAFixedCode(t *testing.T) {
	for err, want := range map[error]string{
		appcontrol.ErrStartupProcessExited:          "process_exited",
		appcontrol.ErrStartupHealthTimeout:          "startup_timeout",
		context.DeadlineExceeded:                    "startup_timeout",
		context.Canceled:                            "recycle_cancelled",
		errors.New("device memory did not return"):  "recycle_failed",
		fmt.Errorf("wrapped: %w", context.Canceled): "recycle_cancelled",
	} {
		if got := recycleFailureReason(err); got != want || !validRecycleReason(got) {
			t.Fatalf("%v -> %q, want %q", err, got, want)
		}
	}
	if validRecycleReason("anything the app printed") {
		t.Fatal("free text accepted as a recycle reason")
	}
}

// The text view keeps platform events and untrusted app output apart and escapes the output.
func TestAppDiagnosticsTextSeparatesAndEscapesOutput(t *testing.T) {
	at := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	d := AppDiagnostics{
		App: "echo", OutputRetentionHours: 0,
		Events: []DiagnosticEvent{{At: at, Revision: "rev_1", Allocation: "alloc_1", Replica: "r1", Generation: 2, Kind: "state", Name: "recycling"}},
		Failures: []DiagnosticFailure{{
			Kind: "recycle", Revision: "rev_1", Replica: "r1", Generation: 2, Phase: "device_baseline",
			Reason: "recycle_failed", At: at, Output: "boom\x1b[2J\x1b]0;title\x07\u202edone",
		}},
	}
	text := d.Text()
	for _, want := range []string{
		"app echo", "app output collection: off", "recycling", "rev_1", "alloc_1",
		"recycle failure", "device_baseline", "recycle_failed", "untrusted app output", `\x1b`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text view missing %q:\n%s", want, text)
		}
	}
	for _, raw := range []string{"\x1b", "\x07", "\u202e"} {
		if strings.Contains(text, raw) {
			t.Fatalf("text view passed %q through", raw)
		}
	}
}

// failingReplica fails every restart with err.
type failingReplica struct{ err error }

func (r failingReplica) Ready() bool                   { return true }
func (r failingReplica) Endpoint() string              { return "http://127.0.0.1:1" }
func (r failingReplica) Recycle(context.Context) error { return r.err }
func (r failingReplica) Restart(context.Context) error { return r.err }
func (r failingReplica) Start(context.Context) error   { return nil }
func (r failingReplica) Close(context.Context) error   { return nil }

// reportingDirectory records transitions and recycle failure reports.
type reportingDirectory struct {
	AgentDirectory
	transitions []string
	reports     []RecycleFailureWrite
}

func (d *reportingDirectory) Transition(_ context.Context, _ Member, _, from, to string) error {
	d.transitions = append(d.transitions, from+">"+to)
	return nil
}

func (d *reportingDirectory) RecordRecycleFailure(_ context.Context, _ Member, _ string, w RecycleFailureWrite) error {
	d.reports = append(d.reports, w)
	return nil
}

// A failed recycle is reported once, with a fixed reason and the replica's output tail; the
// report itself ends the replica, so no separate failed transition is sent.
func TestRecycleSlotReportsTheFailure(t *testing.T) {
	dir := &reportingDirectory{}
	run := &agentRun{
		cfg: AgentConfig{
			Directory: dir, Logger: slog.New(slog.DiscardHandler),
			Logs: func(context.Context, appcontrol.ManagedReplica) (string, error) { return "last words", nil },
		},
		member: Member{ID: "agent", Epoch: 1},
		slots:  []agentSlot{{id: "r1", replica: failingReplica{err: appcontrol.ErrStartupHealthTimeout}}},
	}
	run.recycleSlot(context.Background(), 0, Replica{})
	if len(dir.reports) != 1 || dir.reports[0].Reason != "startup_timeout" || dir.reports[0].Tail != "last words" {
		t.Fatalf("recycle failure report: %+v", dir.reports)
	}
	if len(dir.transitions) != 1 || dir.transitions[0] != "draining>recycling" {
		t.Fatalf("transitions: %v", dir.transitions)
	}
}

// OPS-03 slice 2: the tenant diagnostics view shows an organization app's platform events
// (fixed codes, keyed by revision, replica and generation) and its startup and recycle
// failures, with app output separate and redacted; recycle failure reports are guarded like
// startup reports.
func TestPgAppDiagnosticsShowEventsAndFailures(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, "diag-owner", "diag-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, "diagnostics")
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
	deployed, err := s.DeployOrgApp(ctx, key, org.ID, spec.Name, raw, digest, nil)
	if err != nil {
		t.Fatal(err)
	}
	revision := deployed.ActiveRevision
	dir := LocalRolloutDirectory{Store: s, App: spec.Name}
	m, err := dir.Join(ctx, KindAgent, "diag-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	claim := func(id string, port int) {
		t.Helper()
		if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: id, Host: "127.0.0.1", Port: port}); err != nil || !ok {
			t.Fatalf("claim %s: %t %v", id, ok, err)
		}
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// A replica that serves one session, then fails its recycle at the device baseline.
	claim("first", 9878)
	if err := dir.RecordStartupPhase(ctx, m, "first", appcontrol.StartupApplication); err != nil {
		t.Fatal(err)
	}
	if err := dir.Transition(ctx, m, "first", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE app_replicas SET gateway_path_generation=generation WHERE replica_id='first'`)
	exec(`UPDATE app_replicas SET held=1 WHERE replica_id='first'`)
	exec(`UPDATE app_replicas SET held=0 WHERE replica_id='first'`)
	if err := dir.RecordRecycleFailure(ctx, m, "first", RecycleFailureWrite{Reason: "recycle_failed"}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("a recycle failure was stored outside a recycle: %v", err)
	}
	for _, step := range [][2]string{{StateReady, StateDraining}, {StateDraining, StateRecycling}} {
		if err := dir.Transition(ctx, m, "first", step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, phase := range []appcontrol.StartupPhase{appcontrol.RecycleStop, appcontrol.RecycleBaseline} {
		if err := dir.RecordRecyclePhase(ctx, m, "first", phase); err != nil {
			t.Fatal(err)
		}
	}
	if err := dir.RecordRecycleFailure(ctx, m, "first", RecycleFailureWrite{Reason: "anything the app printed"}); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("a free-text recycle reason was stored: %v", err)
	}
	stale := m
	stale.Epoch--
	if err := dir.RecordRecycleFailure(ctx, stale, "first", RecycleFailureWrite{Reason: "recycle_failed"}); err == nil {
		t.Fatal("a superseded epoch recorded a recycle failure")
	}
	secret := "svc_" + strings.Repeat("9a", 32)
	if err := dir.RecordRecycleFailure(ctx, m, "first", RecycleFailureWrite{Reason: "recycle_failed", Tail: "gpu busy " + secret}); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := s.pool.QueryRow(ctx, `SELECT state FROM app_replicas WHERE replica_id='first'`).Scan(&state); err != nil || state != StateFailed {
		t.Fatalf("recycle failure left the replica %q (%v)", state, err)
	}
	// A failed replica is removed before its slot is reused; its report stays with it.
	remove := func(id string) {
		t.Helper()
		if err := dir.Transition(ctx, m, id, StateFailed, StateRemoved); err != nil {
			t.Fatal(err)
		}
	}
	remove("first")
	// A second replica that fails to start, and a third whose recycle fails without a report.
	claim("second", 9879)
	if err := dir.RecordStartupFailure(ctx, m, "second", StartupFailureWrite{Phase: appcontrol.StartupPull, Reason: "startup_timeout", Tail: "pull stalled"}); err != nil {
		t.Fatal(err)
	}
	remove("second")
	claim("third", 9880)
	if err := dir.Transition(ctx, m, "third", StateStarting, StateReady); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{StateReady, StateDraining}, {StateDraining, StateRecycling}, {StateRecycling, StateFailed}} {
		if err := dir.Transition(ctx, m, "third", step[0], step[1]); err != nil {
			t.Fatal(err)
		}
	}

	d, err := s.OrgAppDiagnostics(ctx, key, org.ID, spec.Name)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for i, e := range d.Events {
		if i > 0 && e.At.Before(d.Events[i-1].At) {
			t.Fatal("events are not in time order")
		}
		if e.Revision != revision {
			t.Fatalf("event of another revision: %+v", e)
		}
		if e.Replica == "first" {
			seen[e.Kind+":"+e.Name] = true
		}
	}
	for _, want := range []string{
		"state:starting", "phase:application_startup", "state:ready", "gateway_path:healthy",
		"session:held", "state:draining", "state:recycling", "phase:device_baseline", "state:failed",
	} {
		if !seen[want] {
			t.Fatalf("missing event %s in %+v", want, d.Events)
		}
	}
	failures := map[string]DiagnosticFailure{}
	for _, f := range d.Failures {
		failures[f.Replica] = f
	}
	if f := failures["first"]; f.Kind != "recycle" || f.Phase != string(appcontrol.RecycleBaseline) || f.Reason != "recycle_failed" ||
		f.Generation != 1 || f.Revision != revision || strings.Contains(f.Output, secret) || !strings.Contains(f.Output, "gpu busy") {
		t.Fatalf("recycle failure: %+v", f)
	}
	if f := failures["second"]; f.Kind != "startup" || f.Phase != string(appcontrol.StartupPull) || f.Reason != "startup_timeout" || f.Output != "pull stalled" {
		t.Fatalf("startup failure: %+v", f)
	}
	if f := failures["third"]; f.Kind != "recycle" || f.Reason != "recycle_failed" {
		t.Fatalf("an unreported recycle failure lost its reason: %+v", f)
	}
	// Another organization's owner sees nothing of it.
	otherKey, _, err := s.IssueLocalIdentity(ctx, "diag-other", "diag-other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.OrgAppDiagnostics(ctx, otherKey, org.ID, spec.Name); !errors.Is(err, ErrNotFound) {
		t.Fatalf("another organization read diagnostics: %v", err)
	}
}
