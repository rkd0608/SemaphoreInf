package appapi

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/loadtest"
)

// The opt-in prepared-worker rehearsal records only its own allocations/processes so the
// operator wrapper can independently confirm cleanup, including on test failure.
func registerCapacityWorker(t *testing.T, allocation string, pid int) {
	t.Helper()
	if os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" {
		return
	}
	dir := os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR")
	if dir == "" {
		t.Fatal("capacity rehearsal requires a private evidence directory")
	}
	file, err := os.OpenFile(filepath.Join(dir, "worker-resources.jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err := file.Chmod(0o600); err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(file).Encode(map[string]any{"allocation_id": allocation, "pid": pid}); err != nil {
		t.Fatal(err)
	}
}

type capacityLifecycleProbe struct {
	check         *preparedReadinessCheck
	dir, org, app string
	from, to      time.Time
	scope         map[string]string
	epoch         int64
}

func (c *preparedReadinessCheck) beginCapacityProbe(db *pgx.Conn, org, app, replica string) *capacityLifecycleProbe {
	t := c.t
	t.Helper()
	if os.Getenv("SEMA_TEST_CAPACITY_COLLECTOR") != "1" {
		return nil
	}
	dir, err := os.MkdirTemp(os.Getenv("SEMA_CAPACITY_EVIDENCE_DIR"), "prepared-capacity-")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := &capacityLifecycleProbe{check: c, dir: dir, org: org, app: app, from: time.Now().Add(-time.Minute), to: time.Now().Add(5 * time.Minute), scope: map[string]string{"organization": org, "app": app}}
	var appID, revision, digest string
	if err := db.QueryRow(c.ctx, `SELECT g.app_id,r.org_revision_id,r.spec_sha256,r.agent_epoch FROM app_registry g JOIN app_replicas r ON r.app=g.app WHERE g.tenant_id=$1 AND g.app=$2 AND r.replica_id=$3`, org, app, replica).Scan(&appID, &revision, &digest, &p.epoch); err != nil {
		t.Fatal(err)
	}
	p.scope["app_id"], p.scope["revision_id"], p.scope["spec_sha256"] = appID, revision, digest
	p.sample("before")
	// Deliberate separation makes this a positive lineage/clock-bound check, not a latency
	// benchmark. The test does not change any service default or infer readiness from speed.
	time.Sleep(50 * time.Millisecond)
	return p
}

func (p *capacityLifecycleProbe) python(args ...string) {
	t := p.check.t
	t.Helper()
	cmd := exec.CommandContext(p.check.ctx, "python3", append([]string{"../../infra/localstack/capacity_observations.py"}, args...)...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "SEMA_APP_ADMIN_TOKEN=" + admin}
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("capacity collector failed: %v\n%s", err, output)
	}
}

func (p *capacityLifecycleProbe) sample(name string) {
	p.python("sample", "--api", p.check.api.URL, "--org", p.org, "--app", p.app, "--from", p.from.UTC().Format(time.RFC3339Nano), "--to", p.to.UTC().Format(time.RFC3339Nano), "--out", filepath.Join(p.dir, name+".json"))
}

func (p *capacityLifecycleProbe) finish(db *pgx.Conn, session, replica string, generation int64, requested, admitted, echoed, ended time.Time) {
	if p == nil {
		return
	}
	t := p.check.t
	t.Helper()
	p.sample("after")
	read := func(name string) json.RawMessage {
		raw, err := os.ReadFile(filepath.Join(p.dir, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{admin, p.check.worker, preparedSecretValue} {
			if secret != "" && strings.Contains(string(raw), secret) {
				t.Fatal("capacity evidence contains a credential or runtime secret")
			}
		}
		return raw
	}
	input := map[string]any{
		"scope": p.scope, "samples": []json.RawMessage{read("before"), read("after")},
		"clock_policy": map[string]any{"max_drift_ppm": 100, "max_distance_ms": 180000, "max_wall_error_ms": 10},
		"load_report":  map[string]any{"started_at": requested.UTC(), "ended_at": ended.UTC(), "sessions": []loadtest.Result{{Index: 0, Attempt: 1, SessionID: session, Outcome: loadtest.OutcomeOK, ScheduledAt: requested.UTC(), RequestedAt: requested.UTC(), AdmittedAt: admitted.UTC(), EndedAt: ended.UTC(), Sent: 1, Received: 1}}},
	}
	raw, err := json.MarshalIndent(input, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	inputPath, outputPath := filepath.Join(p.dir, "join-input.json"), filepath.Join(p.dir, "joined.json")
	if err := os.WriteFile(inputPath, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inputPath, 0o600); err != nil {
		t.Fatal(err)
	}
	p.python("join", "--input", inputPath, "--out", outputPath)
	var out struct {
		Admitted int      `json:"admitted_samples"`
		Before   int      `json:"ready_before_request"`
		Unknown  int      `json:"unknown"`
		Rate     *float64 `json:"ready_before_request_rate"`
		Warm     *float64 `json:"warm_hit_rate"`
		Initial  struct {
			Ready int `json:"ready_idle_replicas"`
			Busy  int `json:"busy_replicas"`
		} `json:"observed_initial_capacity"`
		Sessions []struct {
			Replica    string `json:"replica_id"`
			Generation int64  `json:"generation"`
			Epoch      int64  `json:"agent_epoch"`
		} `json:"sessions"`
	}
	joined, err := os.ReadFile(outputPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(joined, &out); err != nil {
		t.Fatal(err)
	}
	if out.Admitted != 1 || out.Before != 1 || out.Unknown != 0 || out.Rate == nil || *out.Rate != 1 || out.Warm != nil || out.Initial.Ready != 1 || out.Initial.Busy != 0 || len(out.Sessions) != 1 || out.Sessions[0].Replica != replica || out.Sessions[0].Generation != generation || out.Sessions[0].Epoch != p.epoch {
		t.Fatalf("real prepared session did not retain its generation/readiness evidence: %s", joined)
	}
	for _, secret := range []string{admin, p.check.worker, preparedSecretValue} {
		if secret != "" && strings.Contains(string(joined), secret) {
			t.Fatal("joined evidence contains a credential or runtime secret")
		}
	}
	p.writeLifecycle(db, session, replica, generation, requested, admitted, echoed, ended)
	t.Logf("capacity collector joined settled session to generation %d after recycle; evidence: %s", generation, p.dir)
}

func (p *capacityLifecycleProbe) writeLifecycle(db *pgx.Conn, session, replica string, generation int64, requested, admitted, echoed, ended time.Time) {
	t := p.check.t
	t.Helper()
	var starts map[string][]appdir.ReplicaStart
	p.check.request(http.MethodGet, "/v1/worker-enrollment/"+p.check.allocation+"/starts", admin, nil, &starts, http.StatusOK)
	var usageRows int
	var sessionMinutes float64
	if err := db.QueryRow(p.check.ctx, `
SELECT count(*),COALESCE(sum(u.session_minutes),0)
FROM app_usage u JOIN app_sessions s USING (session_id)
WHERE s.session_id=$1 AND s.state='ended' AND s.generation=$2
  AND u.tenant_id=s.tenant_id AND u.app=s.app AND u.replica_id=s.replica_id
  AND u.started_at=s.started_at AND u.ended_at=s.ended_at AND u.reason=s.end_reason`,
		session, generation).Scan(&usageRows, &sessionMinutes); err != nil || usageRows != 1 || sessionMinutes <= 0 {
		t.Fatalf("prepared session usage did not reconcile: rows=%d minutes=%g error=%v", usageRows, sessionMinutes, err)
	}
	ms := func(duration time.Duration) float64 { return float64(duration) / float64(time.Millisecond) }
	result := map[string]any{
		"session_id": session, "replica_id": replica, "allocation_id": p.check.allocation,
		"generation": generation, "agent_epoch": p.epoch, "starts": starts[replica],
		"request_to_admission_ms":    ms(admitted.Sub(requested)),
		"request_to_first_useful_ms": ms(echoed.Sub(requested)),
		"request_to_close_ms":        ms(ended.Sub(requested)),
		"usage_rows":                 usageRows, "billed_session_minutes": sessionMinutes,
	}
	raw, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(p.dir, "lifecycle.json")
	if err := os.WriteFile(path, append(raw, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}
