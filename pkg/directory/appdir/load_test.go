package appdir_test

// S4.4 proof (plan 13, ADR-062): the real `sema-app load` harness against a controller-scaled
// fleet of contained agents. SEMA_S4_TOPOLOGY=1 go test ./pkg/directory/appdir -run TestS44 -v

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/loadtest"
)

func (p *topology) runLoad(t *testing.T, workload map[string]any) (loadtest.Report, string) {
	t.Helper()
	dir := t.TempDir()
	wpath, rpath := filepath.Join(dir, "workload.json"), filepath.Join(dir, "report.json")
	data, _ := json.Marshal(workload)
	if err := os.WriteFile(wpath, data, 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(p.hostBin, "load", "--workload", wpath, "--out", rpath, "--settle", "30s")
	cmd.Env = append(os.Environ(), "SEMA_API_URL=http://"+p.apiAddr, "SEMA_API_KEY="+p.tenant, "SEMA_APP_ADMIN_TOKEN="+p.admin)
	out, err := cmd.CombinedOutput()
	var rep loadtest.Report
	raw, rerr := os.ReadFile(rpath)
	if rerr != nil {
		t.Fatalf("no report (%v): %s", err, out)
	}
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	return rep, string(out)
}

func TestS44LoadHarnessAgainstScaledFleet(t *testing.T) {
	if os.Getenv("SEMA_S4_TOPOLOGY") != "1" {
		t.Skip("set SEMA_S4_TOPOLOGY=1 to run the S4.4 harness proof")
	}
	p := newControlPlane(t, "--queue-timeout", "3s")
	c := &controller{p: p, cluster: "s44-" + p.run, log: filepath.Join(t.TempDir(), "controller.log")}
	t.Cleanup(func() {
		if c.cmd != nil && c.cmd.ProcessState == nil {
			c.kill()
		}
		if t.Failed() {
			if data, err := os.ReadFile(c.log); err == nil {
				t.Logf("---- controller log ----\n%s", tail(string(data), 4000))
			}
		}
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label=semaphore.cluster="+c.cluster).Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
	})
	c.args = []string{
		"controller", "--id", "ctl", "--cluster", c.cluster, "--network", p.network,
		"--control-url", "http://cp:8090", "--agent-binary", p.linuxBin, "--work-dir", t.TempDir(),
		"--agent-ttl", topoTTL, "--ttl", "5s", "--idle-after", "6s", "--max-allocations", "3",
	}
	data, _ := os.ReadFile("../../../apps/examples/echo.json")
	var spec map[string]any
	_ = json.Unmarshal(data, &spec)
	spec["scaling"] = map[string]any{"min_warm": 1, "max_replicas": 3}
	spec["session"] = map[string]any{"idle_timeout_s": 600, "max_duration_s": 3600}
	p.deploySpec(spec)
	c.start()
	p.wait("warm floor", 90*time.Second, func() bool { return c.allocations("running") == 1 && c.containers() == 1 })

	workload := func(sessions int, seconds float64) map[string]any {
		return map[string]any{
			"app": "echo", "gateway_url": "ws://" + p.gwAddr + "/v1/apps/echo/sessions", "cluster": c.cluster,
			"sessions": sessions, "concurrency": sessions, "arrival_interval_ms": 0, "session_seconds": seconds,
			"dial_timeout_s": 15, "min_warm": 1,
			"probe": map[string]any{
				"setup": []any{}, "media": []any{map[string]string{"text": "frame"}},
				"cadence_ms": 200, "first_media": map[string]string{"text_contains": "frame"}, "max_gap_ms": 1500,
			},
			"prices": map[string]any{"gpu_hour_usd": 4.0, "control_plane_hour_usd": 0.5},
		}
	}

	t.Run("saturation: max_replicas served, excess refused, usage exactly once, cost computed", func(t *testing.T) {
		rep, out := p.runLoad(t, workload(6, 5))
		s := rep.Summary
		if s.Total != 6 || s.OK != 3 || s.Failures[loadtest.OutcomeRefused] != 3 {
			t.Fatalf("outcomes ok=%d failures=%v\n%s", s.OK, s.Failures, out)
		}
		if !rep.Usage.Clean || rep.Usage.Matched != 3 {
			t.Fatalf("usage not exactly-once: %+v", rep.Usage)
		}
		if rep.Cost == nil || rep.Cost.ReplicaHours <= 0 || rep.Cost.USDPerSuccessfulSessionMinute <= 0 || rep.Cost.WarmIdleUSDPerHour != 4 {
			t.Fatalf("cost %+v", rep.Cost)
		}
		if s.QueueWaitP95MS <= 0 || s.FirstMediaP50MS <= 0 || len(rep.WorkloadSHA256) != 64 {
			t.Fatalf("measurements missing: %+v", s)
		}
		t.Logf("saturation: %s", strings.TrimSpace(out))
	})

	// Retiring two excess allocations takes two passes through the controller's
	// default two-minute cooldown. Wait for the real policy before injecting loss.
	p.wait("scaled back to the warm floor", 5*time.Minute, func() bool { return c.allocations("running") == 1 })

	t.Run("an agent lost mid-session is attributed and still metered once", func(t *testing.T) {
		done := make(chan struct{})
		var rep loadtest.Report
		var out string
		go func() { defer close(done); rep, out = p.runLoad(t, workload(2, 8)) }()
		p.wait("both sessions connected", 30*time.Second, func() bool {
			return p.count(`SELECT count(*)::int FROM app_sessions WHERE state='connected'`) == 2
		})
		var victim string
		if err := p.db.QueryRow(t.Context(), `SELECT r.agent_id FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.state='connected' ORDER BY s.admitted_at LIMIT 1`).Scan(&victim); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("docker", "kill", victim).Run(); err != nil {
			t.Fatal(err)
		}
		<-done
		s := rep.Summary
		if s.OK != 1 || s.Failures[loadtest.OutcomeDisconnected] != 1 {
			t.Fatalf("outcomes ok=%d failures=%v\n%s", s.OK, s.Failures, out)
		}
		for _, r := range rep.Sessions {
			if r.Outcome == loadtest.OutcomeDisconnected && r.Reason == "" {
				t.Fatal("disconnect without a reason")
			}
		}
		if !rep.Usage.Clean || rep.Usage.Matched != 2 {
			t.Fatalf("lost session not metered exactly once: %+v", rep.Usage)
		}
		t.Logf("agent loss: %s", strings.TrimSpace(out))
	})

	t.Run("harness and fleet clean up", func(t *testing.T) {
		if n := p.count(`SELECT count(*)::int FROM app_sessions WHERE state<>'ended'`); n != 0 {
			t.Fatalf("%d sessions left open by the harness", n)
		}
		if n := p.count(`SELECT count(*)::int FROM app_waiters WHERE expires_at > now()`); n != 0 {
			t.Fatalf("%d waiters left", n)
		}
		p.cli([]string{"SEMA_API_KEY=" + p.tenant}, "app", "delete", "--name", "echo")
		p.wait("all released", 90*time.Second, func() bool { return c.containers() == 0 })
		c.stop()
		p.invariants()
	})
}
