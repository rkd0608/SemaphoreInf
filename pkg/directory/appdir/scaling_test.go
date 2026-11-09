package appdir_test

// S4.3 proof (plan 13, ADR-061): a real controller process scales contained-agent containers
// to session demand through the S4.1 allocator, against the S4.2 control-plane containers.
//   SEMA_S4_TOPOLOGY=1 go test ./pkg/directory/appdir -run TestS43 -v

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type controller struct {
	p       *topology
	cluster string
	cmd     *exec.Cmd
	args    []string
	log     string
}

func (c *controller) start() {
	c.p.t.Helper()
	log, err := os.OpenFile(c.log, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		c.p.t.Fatal(err)
	}
	c.cmd = exec.Command(c.p.hostBin, c.args...)
	c.cmd.Env = append(os.Environ(), "SEMA_APP_DSN="+c.p.hostDSN)
	c.cmd.Stdout, c.cmd.Stderr = log, log
	if err := c.cmd.Start(); err != nil {
		c.p.t.Fatal(err)
	}
}

func (c *controller) kill() {
	_ = c.cmd.Process.Signal(syscall.SIGKILL)
	_, _ = c.cmd.Process.Wait()
}

func (c *controller) stop() {
	_ = c.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _, _ = c.cmd.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		c.kill()
	}
}

// allocations counts this cluster's ledger rows in the given states.
func (c *controller) allocations(states ...string) int {
	return c.p.count(`SELECT count(*)::int FROM app_allocations WHERE cluster=$1 AND state = ANY($2) AND NOT orphan`, c.cluster, states)
}

func (c *controller) containers() int {
	out, _ := exec.Command("docker", "ps", "-q", "--filter", "label=semaphore.cluster="+c.cluster).Output()
	return len(strings.Fields(string(out)))
}

func TestS43SessionDemandScaling(t *testing.T) {
	if os.Getenv("SEMA_S4_TOPOLOGY") != "1" {
		t.Skip("set SEMA_S4_TOPOLOGY=1 to run the S4.3 scaling proof")
	}
	p := newControlPlane(t, "--queue-timeout", "20s")
	c := &controller{p: p, cluster: "s43-" + p.run, log: filepath.Join(t.TempDir(), "controller.log")}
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

	data, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	_ = json.Unmarshal(data, &spec)
	spec["scaling"] = map[string]any{"min_warm": 1, "max_replicas": 3}
	// Session A stays open but quiet across several scenarios; a 30 s idle limit (echo's default)
	// would end it by design, which is not what the scale-down check is about.
	spec["session"] = map[string]any{"idle_timeout_s": 600, "max_duration_s": 3600}
	p.deploySpec(spec)
	c.start()

	ready := func() int { return p.count(`SELECT count(*)::int FROM app_replicas WHERE state='ready'`) }
	p.wait("warm floor: one ready replica", 90*time.Second, func() bool {
		return ready() == 1 && c.allocations("running") == 1 && c.containers() == 1
	})

	var a *websocket.Conn
	var aid string
	t.Run("queued demand adds capacity within the queue timeout", func(t *testing.T) {
		a, aid = p.open()
		start := time.Now()
		b, bid := p.open() // no free slot: this session waits while the controller scales up
		waited := time.Since(start)
		if p.agentOf(aid) == p.agentOf(bid) {
			t.Fatal("second session shared a single-session replica")
		}
		if c.allocations("running") != 2 {
			t.Fatalf("allocations %d after scale-up, want 2", c.allocations("running"))
		}
		t.Logf("queued session admitted after %s (includes container start)", waited.Round(100*time.Millisecond))
		_ = b.Close(websocket.StatusNormalClosure, "done")
		p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(bid); return n == 1 })
	})

	t.Run("max_replicas holds and excess demand is refused after the queue timeout", func(t *testing.T) {
		b, bid := p.open() // may reuse the recycled second replica or scale to a third
		cc, cid := p.open()
		var peak int
		var mu sync.Mutex
		stop := make(chan struct{})
		go func() {
			for {
				select {
				case <-stop:
					return
				case <-time.After(200 * time.Millisecond):
					n := c.allocations("intent", "running", "unknown", "terminating")
					mu.Lock()
					peak = max(peak, n)
					mu.Unlock()
				}
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		start := time.Now()
		_, _, refused := dialKey(ctx, p.gwAddr, p.tenant)
		cancel()
		close(stop)
		if refused == nil {
			t.Fatal("a fourth single-session client was admitted with max_replicas=3")
		}
		if waited := time.Since(start); waited < 15*time.Second {
			t.Fatalf("refused after %s, before the declared 20s queue timeout", waited)
		}
		mu.Lock()
		defer mu.Unlock()
		if peak > 3 {
			t.Fatalf("allocations peaked at %d over max_replicas=3", peak)
		}
		if n := p.count(`SELECT count(*)::int FROM app_waiters WHERE expires_at > now()`); n != 0 {
			t.Fatalf("%d waiters left after the refusal", n)
		}
		for _, x := range []struct {
			conn *websocket.Conn
			id   string
		}{{b, bid}, {cc, cid}} {
			_ = x.conn.Close(websocket.StatusNormalClosure, "done")
			p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(x.id); return n == 1 })
		}
	})

	t.Run("idle surplus is removed while a live session keeps its replica", func(t *testing.T) {
		keeper := p.agentOf(aid)
		p.wait("scaled down to the live session's replica", 90*time.Second, func() bool {
			return c.allocations("running") == 1 && c.containers() == 1
		})
		if err := echo(a, "still-alive"); err != nil {
			t.Fatalf("live session broke during scale-down: %v", err)
		}
		if p.count(`SELECT count(*)::int FROM app_allocations WHERE allocation_id=$1 AND state='running'`, keeper) != 1 {
			t.Fatal("scale-down released the allocation holding the live session")
		}
		_ = a.Close(websocket.StatusNormalClosure, "done")
		p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(aid); return n == 1 })
		p.wait("warm floor kept", 60*time.Second, func() bool { return ready() == 1 && c.allocations("running") == 1 })
		p.invariants()
	})

	t.Run("controller crash during scale-up leaves no forgotten allocation", func(t *testing.T) {
		x, xid := p.open()
		dialed := make(chan error, 1)
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			conn, _, err := dialKey(ctx, p.gwAddr, p.tenant)
			if err == nil {
				_ = echo(conn, "after-restart")
				_ = conn.Close(websocket.StatusNormalClosure, "done")
			}
			dialed <- err
		}()
		p.wait("scale-up started", 20*time.Second, func() bool { return c.allocations("intent", "running", "unknown") >= 2 })
		c.kill()
		time.Sleep(2 * time.Second)
		c.start() // new epoch: resumes from the ledger
		if err := <-dialed; err != nil {
			t.Fatalf("waiting session not served across a controller restart: %v", err)
		}
		_ = x.Close(websocket.StatusNormalClosure, "done")
		p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(xid); return n == 1 })
		p.wait("ledger and provider agree", 90*time.Second, func() bool {
			return c.allocations("running") == c.containers() && c.allocations("intent", "unknown") == 0
		})
		p.invariants()
	})

	t.Run("delete releases every allocation and container", func(t *testing.T) {
		p.cli([]string{"SEMA_API_KEY=" + p.tenant}, "app", "delete", "--name", "echo")
		p.wait("all released", 90*time.Second, func() bool {
			return c.allocations("intent", "running", "unknown", "terminating") == 0 && c.containers() == 0
		})
		c.stop()
		if n := p.count(`SELECT count(*)::int FROM app_agent_tokens WHERE revoked_at IS NULL`); n != 0 {
			t.Fatalf("%d agent tokens still live after every allocation was released", n)
		}
		p.invariants()
	})
}
