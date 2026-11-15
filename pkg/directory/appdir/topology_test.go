package appdir_test

// S4.2 proof (plan 13, ADR-060): a shared control plane in its own containers and two agents
// in separate containers with their own network addresses, talking only over a Docker network.
// Agents hold an agent token, never a database credential. Opt-in:
//   SEMA_S4_TOPOLOGY=1 go test ./pkg/directory/appdir -run TestS42 -v

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
)

const (
	topoTTL   = "3s"
	topoImage = "python@sha256:cce12316475d7d56d605f76e1d811d0dc4e7227f2d4afd29951521264f504ff8"
	topoBase  = "postgres:16-alpine"
)

type topology struct {
	t                       *testing.T
	run, network, label     string
	linuxBin, hostBin, rdir string
	dsnInternal, admin      string
	hostDSN                 string
	apiAddr, gwAddr, tenant string
	db                      *pgx.Conn
	agentTokens             map[string]string
}

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (p *topology) docker(args ...string) string {
	p.t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		p.t.Fatalf("docker %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func (p *topology) name(role string) string { return "s42-" + role + "-" + p.run }

func (p *topology) published(role, port string) string {
	out := p.docker("port", p.name(role), port+"/tcp")
	return strings.Fields(out)[0]
}

func (p *topology) wait(what string, d time.Duration, ok func() bool) {
	p.t.Helper()
	deadline := time.Now().Add(d)
	for !ok() {
		if time.Now().After(deadline) {
			p.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(300 * time.Millisecond)
	}
}

func (p *topology) count(sql string, args ...any) int {
	p.t.Helper()
	var n int
	if err := p.db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		p.t.Fatalf("%s: %v", sql, err)
	}
	return n
}

func (p *topology) settled() bool {
	return p.count(`SELECT count(*) FROM app_replicas WHERE state='ready'`) == 2 &&
		p.count(`SELECT count(*) FROM app_sessions WHERE state<>'ended'`) == 0 &&
		p.count(`SELECT count(*) FROM app_replicas WHERE state IN ('starting','draining','recycling')`) == 0
}

func (p *topology) usage(id string) (int, string) {
	var reason string
	_ = p.db.QueryRow(context.Background(), `SELECT reason FROM app_usage WHERE session_id=$1`, id).Scan(&reason)
	return p.count(`SELECT count(*) FROM app_usage WHERE session_id=$1`, id), reason
}

func (p *topology) invariants() {
	p.t.Helper()
	for what, sql := range map[string]string{
		"ended started session without usage": `SELECT count(*) FROM app_sessions s WHERE s.state='ended' AND s.started_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM app_usage u WHERE u.session_id=s.session_id)`,
		"held differs from open sessions":     `SELECT count(*) FROM app_replicas r WHERE r.state NOT IN ('lost','removed') AND r.held <> (SELECT count(*) FROM app_sessions s WHERE s.replica_id=r.replica_id AND s.state<>'ended')`,
		"open session on a lost replica":      `SELECT count(*) FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.state<>'ended' AND r.state IN ('lost','removed')`,
	} {
		if n := p.count(sql); n != 0 {
			p.t.Fatalf("invariant violated: %s (%d)", what, n)
		}
	}
}

// cli runs the host-side customer/operator CLI against the control plane's published API.
func (p *topology) cli(env []string, args ...string) map[string]any {
	p.t.Helper()
	cmd := exec.Command(p.hostBin, args...)
	cmd.Env = append(os.Environ(), append([]string{"SEMA_API_URL=http://" + p.apiAddr}, env...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		p.t.Fatalf("%v: %v\n%s", args, err, out)
	}
	var resp map[string]any
	if err := json.Unmarshal(out, &resp); err != nil {
		p.t.Fatalf("%v output: %s", args, out)
	}
	return resp["data"].(map[string]any)
}

func (p *topology) startAgent(id string) {
	p.t.Helper()
	p.docker("run", "-d", "--name", p.name(id), "--network", p.network, "--network-alias", id, "--label", p.label,
		"-v", p.linuxBin+":/sema-app:ro", "-v", p.rdir+":/r:ro", "-e", "SEMA_AGENT_TOKEN="+p.agentTokens[id],
		"--entrypoint", "/sema-app", topoImage,
		"agent", "--control-url", "http://cp:8090", "--id", id, "--advertise-host", id,
		"--container-receipt", "/r/receipt.json", "--ttl", topoTTL)
}

func (p *topology) open() (*websocket.Conn, string) {
	p.t.Helper()
	// Long enough to cover a queued session waiting for a scaled-up container (S4.3).
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	conn, id, err := dialKey(ctx, p.gwAddr, p.tenant)
	if err != nil {
		p.t.Fatalf("open session: %v", err)
	}
	if err := echo(conn, "hello-"+id); err != nil {
		p.t.Fatalf("echo: %v", err)
	}
	p.wait("connected", 5*time.Second, func() bool {
		return p.count(`SELECT count(*) FROM app_sessions WHERE session_id=$1 AND state='connected'`, id) == 1
	})
	return conn, id
}

func (p *topology) agentOf(session string) string {
	var agent string
	if err := p.db.QueryRow(context.Background(), `SELECT r.agent_id FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.session_id=$1`, session).Scan(&agent); err != nil {
		p.t.Fatal(err)
	}
	return agent
}

func newTopology(t *testing.T) *topology {
	if os.Getenv("SEMA_S4_TOPOLOGY") != "1" {
		t.Skip("set SEMA_S4_TOPOLOGY=1 to run the S4.2 multi-container topology proof")
	}
	p := newControlPlane(t)
	data, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var spec map[string]any
	_ = json.Unmarshal(data, &spec)
	spec["scaling"] = map[string]any{"min_warm": 2, "max_replicas": 2}
	deployed := p.deploySpec(spec)
	receipt, _ := json.Marshal(map[string]string{"run_id": "s42-" + p.run, "container_id": "agent-container", "image": spec["image"].(string), "spec_sha256": deployed["spec_sha256"].(string)})
	if err := os.WriteFile(filepath.Join(p.rdir, "receipt.json"), receipt, 0o644); err != nil {
		t.Fatal(err)
	}
	admin := []string{"SEMA_APP_ADMIN_TOKEN=" + p.admin}
	for _, id := range []string{"agent-a", "agent-b"} {
		p.agentTokens[id] = p.cli(admin, "agent-token", "create", "--name", id)["token"].(string)
	}
	p.startAgent("agent-a")
	p.startAgent("agent-b")
	p.wait("two replicas on two agents", 90*time.Second, func() bool {
		return p.settled() && p.count(`SELECT count(DISTINCT agent_id)::int FROM app_replicas WHERE state='ready'`) == 2
	})
	return p
}

// deploySpec deploys an echo spec variant through the customer CLI and returns the API data.
func (p *topology) deploySpec(spec map[string]any) map[string]any {
	p.t.Helper()
	path := filepath.Join(p.t.TempDir(), "echo.json")
	data, _ := json.Marshal(spec)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		p.t.Fatal(err)
	}
	return p.cli([]string{"SEMA_API_KEY=" + p.tenant}, "app", "deploy", "--spec", path)
}

// newControlPlane starts the network, database, API and gateway containers and a tenant.
func newControlPlane(t *testing.T, gatewayArgs ...string) *topology {
	p := &topology{t: t, run: randHex(4), admin: "s42-admin-" + randHex(16), agentTokens: map[string]string{}}
	p.network, p.label = "s42-net-"+p.run, "semaphore.s42="+p.run
	dir := t.TempDir()
	p.linuxBin, p.hostBin, p.rdir = filepath.Join(dir, "sema-app-linux"), filepath.Join(dir, "sema-app"), filepath.Join(dir, "r")
	build := exec.Command("go", "build", "-o", p.linuxBin, "../../../cmd/sema-app")
	build.Env = append(os.Environ(), "GOOS=linux", "GOARCH=arm64", "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("linux build: %v\n%s", err, out)
	}
	if out, err := exec.Command("go", "build", "-o", p.hostBin, "../../../cmd/sema-app").CombinedOutput(); err != nil {
		t.Fatalf("host build: %v\n%s", err, out)
	}
	if err := os.MkdirAll(p.rdir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ids, _ := exec.Command("docker", "ps", "-aq", "--filter", "label="+p.label).Output()
		for _, id := range strings.Fields(string(ids)) {
			_ = exec.Command("docker", "unpause", id).Run()
			if t.Failed() {
				logs, _ := exec.Command("docker", "logs", "--tail", "40", id).CombinedOutput()
				name, _ := exec.Command("docker", "inspect", "--format", "{{.Name}}", id).Output()
				t.Logf("---- %s ----\n%s", strings.TrimSpace(string(name)), logs)
			}
			_ = exec.Command("docker", "rm", "-f", id).Run()
		}
		_ = exec.Command("docker", "network", "rm", p.network).Run()
		if p.db != nil {
			_ = p.db.Close(context.Background())
		}
	})
	p.docker("network", "create", "--label", p.label, p.network)
	pw := randHex(12)
	p.docker("run", "-d", "--name", p.name("db"), "--network", p.network, "--network-alias", "db", "--label", p.label,
		"-e", "POSTGRES_USER=sema", "-e", "POSTGRES_PASSWORD="+pw, "-e", "POSTGRES_DB=sema", "-p", "127.0.0.1::5432", topoBase)
	p.wait("database", 60*time.Second, func() bool {
		return exec.Command("docker", "exec", p.name("db"), "pg_isready", "-U", "sema", "-d", "sema", "-h", "127.0.0.1").Run() == nil
	})
	p.dsnInternal = "postgres://sema:" + pw + "@db:5432/sema?sslmode=disable"
	migrations, _ := filepath.Abs("../../../infra/migrations")
	cp := []string{
		"--network", p.network, "--label", p.label, "-v", p.linuxBin + ":/sema-app:ro", "-v", migrations + ":/migrations:ro",
		"-e", "SEMA_APP_DSN=" + p.dsnInternal, "-e", "SEMA_APP_ADMIN_TOKEN=" + p.admin, "--entrypoint", "/sema-app",
	}
	p.docker(append(append([]string{"run", "--rm"}, cp...), topoBase, "migrate", "--migrations",
		"/migrations/0004_app_directory.sql,/migrations/0005_app_registry.sql,/migrations/0006_app_allocations.sql,/migrations/0007_agent_tokens.sql,/migrations/0008_app_waiters.sql,/migrations/0009_allocation_endpoint.sql,/migrations/0031_allocation_intent.sql,/migrations/0032_allocation_children.sql,/migrations/0033_worker_stop_receipts.sql,/migrations/0034_org_fleet_limits.sql,/migrations/0037_webrtc_attachments.sql")...)
	p.docker(append(append([]string{"run", "-d", "--name", p.name("cp"), "--network-alias", "cp", "-p", "127.0.0.1::8090"}, cp...), topoBase, "api", "--listen", "0.0.0.0:8090")...)
	gw := append(append([]string{"run", "-d", "--name", p.name("gw"), "--network-alias", "gw", "-p", "127.0.0.1::8080"}, cp...), topoBase, "durable-gateway", "--id", "gw1", "--listen", "0.0.0.0:8080", "--ttl", topoTTL)
	p.docker(append(gw, gatewayArgs...)...)
	p.apiAddr, p.gwAddr = p.published("cp", "8090"), p.published("gw", "8080")
	var err error
	p.hostDSN = "postgres://sema:" + pw + "@" + p.published("db", "5432") + "/sema?sslmode=disable"
	if p.db, err = pgx.Connect(context.Background(), p.hostDSN); err != nil {
		t.Fatal(err)
	}
	p.wait("api", 30*time.Second, func() bool {
		resp, err := http.Get("http://" + p.apiAddr + "/v1/apps")
		if err == nil {
			_ = resp.Body.Close()
		}
		return err == nil
	})
	admin := []string{"SEMA_APP_ADMIN_TOKEN=" + p.admin}
	p.tenant = p.cli(admin, "tenant", "create", "--name", "acme")["key"].(string)
	return p
}

func TestS42SharedControlPlaneAcrossIndependentlyAddressedAgents(t *testing.T) {
	p := newTopology(t)

	t.Run("concurrent sessions pin to replicas on different agents", func(t *testing.T) {
		a, aid := p.open()
		b, bid := p.open()
		if p.agentOf(aid) == p.agentOf(bid) {
			t.Fatal("two concurrent single-session sessions landed on one agent")
		}
		for _, c := range []*websocket.Conn{a, b} {
			_ = c.Close(websocket.StatusNormalClosure, "done")
		}
		p.wait("usage for both", 15*time.Second, func() bool {
			n1, _ := p.usage(aid)
			n2, _ := p.usage(bid)
			return n1 == 1 && n2 == 1
		})
		p.wait("settled", 90*time.Second, p.settled)
		p.invariants()
	})

	t.Run("agent tokens are scoped and nothing in an agent holds a database credential", func(t *testing.T) {
		body := strings.NewReader(`{"id":"agent-b","address":"agent-b","ttl_ms":3000}`)
		req, _ := http.NewRequest(http.MethodPost, "http://"+p.apiAddr+"/v1/agent/join", body)
		req.Header.Set("Authorization", "Bearer "+p.agentTokens["agent-a"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("agent-a's token joined as agent-b: %s", resp.Status)
		}
		for _, id := range []string{"agent-a", "agent-b"} {
			env := p.docker("exec", p.name(id), "env")
			if strings.Contains(env, "SEMA_APP_DSN") || strings.Contains(env, "postgres://") {
				t.Fatalf("%s holds a database credential", id)
			}
			// The model process must not see the agent token or any SEMA_* variable.
			model := p.docker("exec", p.name(id), "python", "-c",
				`import glob
for d in glob.glob("/proc/[0-9]*"):
    try:
        cmd=open(d+"/cmdline","rb").read().split(b"\0")
        if b"-u" in cmd and b"-c" in cmd:
            env=open(d+"/environ","rb").read().split(b"\0")
            print("model", sum(1 for e in env if e.startswith(b"SEMA_")))
    except OSError:
        pass`)
			if !strings.Contains(model, "model 0") || strings.Contains(model, "model 1") {
				t.Fatalf("%s model process environment check: %q", id, model)
			}
		}
	})

	t.Run("killing an agent ends its session explicitly and a replacement rejoins", func(t *testing.T) {
		conn, id := p.open()
		victim := p.agentOf(id)
		p.docker("kill", p.name(victim))
		if !closedWithin(conn, 20*time.Second) {
			t.Fatal("client not closed after its agent was lost")
		}
		// The model dies with its agent's container, so the gateway usually sees the upstream drop
		// first (upstream_disconnected); otherwise the control-plane sweep ends it (replica_lost).
		// Either is an explicit end; it must be metered exactly once.
		p.wait("explicit end, metered once", 20*time.Second, func() bool {
			n, r := p.usage(id)
			return n == 1 && (r == "upstream_disconnected" || r == "replica_lost")
		})
		p.wait("dead agent's replica fenced as lost", 30*time.Second, func() bool {
			return p.count(`SELECT count(*) FROM app_replicas WHERE agent_id=$1 AND state='lost'`, victim) >= 1
		})
		p.docker("rm", "-f", p.name(victim))
		p.startAgent(victim)
		p.wait("replacement agent serving", 90*time.Second, func() bool {
			return p.settled() && p.count(`SELECT count(*) FROM app_replicas WHERE state='ready' AND agent_id=$1`, victim) == 1
		})
		p.invariants()
	})

	t.Run("gateway crash mid-session is settled by its restart", func(t *testing.T) {
		conn, id := p.open()
		p.docker("kill", p.name("gw"))
		if !closedWithin(conn, 5*time.Second) {
			t.Fatal("client survived its gateway")
		}
		p.docker("start", p.name("gw"))
		p.gwAddr = p.published("gw", "8080")
		p.wait("gateway_lost usage", 20*time.Second, func() bool { n, r := p.usage(id); return n == 1 && r == "gateway_lost" })
		p.wait("settled", 90*time.Second, p.settled)
		next, nid := p.open()
		_ = next.Close(websocket.StatusNormalClosure, "done")
		p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(nid); return n == 1 })
		p.wait("settled", 90*time.Second, p.settled)
		p.invariants()
	})

	t.Run("brief database pause does not disturb live sessions", func(t *testing.T) {
		conn, id := p.open()
		epochs := p.count(`SELECT sum(epoch)::int FROM app_members`)
		p.docker("pause", p.name("db"))
		err := echo(conn, "during-pause")
		p.docker("unpause", p.name("db"))
		if err != nil {
			t.Fatalf("live session broke during a brief pause: %v", err)
		}
		if got := p.count(`SELECT sum(epoch)::int FROM app_members`); got != epochs {
			t.Fatalf("a member was fenced by a brief pause (%d -> %d)", epochs, got)
		}
		_ = conn.Close(websocket.StatusNormalClosure, "done")
		p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(id); return n == 1 })
		p.wait("settled", 90*time.Second, p.settled)
		p.invariants()
	})

	t.Run("control-plane API outage fences agents explicitly and the fleet recovers", func(t *testing.T) {
		conn, id := p.open()
		p.docker("stop", "-t", "2", p.name("cp"))
		if !closedWithin(conn, 30*time.Second) {
			t.Fatal("session survived its agent losing the authority")
		}
		p.docker("start", p.name("cp"))
		p.apiAddr = p.published("cp", "8090")
		p.wait("exactly one usage row", 30*time.Second, func() bool { n, _ := p.usage(id); return n == 1 })
		p.wait("fleet recovered", 120*time.Second, p.settled)
		next, nid := p.open()
		_ = next.Close(websocket.StatusNormalClosure, "done")
		p.wait("usage", 15*time.Second, func() bool { n, _ := p.usage(nid); return n == 1 })
		if n, _ := p.usage(id); n != 1 {
			t.Fatalf("outage session billed %d times", n)
		}
		p.invariants()
	})

	t.Run("delete retires every replica across agents", func(t *testing.T) {
		p.cli([]string{"SEMA_API_KEY=" + p.tenant}, "app", "delete", "--name", "echo")
		p.wait("all replicas retired", 60*time.Second, func() bool {
			return p.count(`SELECT count(*) FROM app_replicas WHERE state IN ('starting','ready','draining','recycling')`) == 0
		})
		for _, id := range []string{"agent-a", "agent-b"} {
			out, _ := exec.Command("docker", "exec", p.name(id), "python", "-c",
				`import socket; s=socket.socket(); print(s.connect_ex(("127.0.0.1", 8765)))`).CombinedOutput()
			if strings.TrimSpace(string(out)) == "0" {
				t.Fatalf("%s still runs the model after delete", id)
			}
		}
		p.invariants()
		fmt.Println("S4.2 topology run", p.run, "complete")
	})
}
