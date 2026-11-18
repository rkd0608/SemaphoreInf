package appdir_test

// S2 proof (plan 12, ADR-057): real sema-app processes, real Docker echo containers and the
// real dev Postgres, killed and paused mid-session. Opt-in because it pauses the shared dev
// database: SEMA_S2_CHAOS=1 SEMA_TEST_PG=<dsn> go test ./pkg/directory/appdir -run TestS2 -v

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"
)

const (
	chaosTTL       = 3 * time.Second
	chaosAdmin     = "s3-admin-token-0123456789abcdef0123456789"
	chaosAPI       = "127.0.0.1:18090"
	chaosGatewayA  = "127.0.0.1:18080"
	chaosGatewayB  = "127.0.0.1:18081"
	chaosEchoSpec  = "../../../apps/examples/echo.json"
	chaosMigration = "../../../infra/migrations/0004_app_directory.sql,../../../infra/migrations/0005_app_registry.sql,../../../infra/migrations/0037_webrtc_attachments.sql,../../../infra/migrations/0048_org_session_end.sql,../../../infra/migrations/0049_resident_session_detach.sql,../../../infra/migrations/0050_resident_webrtc_relays.sql"
)

// sessionKey is the tenant key the customer flow issued; clients connect with it.
var sessionKey string

type cluster struct {
	t        *testing.T
	bin, dsn string
	logs     string
	db       *pgx.Conn
	procs    map[string]*exec.Cmd
	pg       string
	// lastDeploy is the API response of the most recent deploy.
	lastDeploy string
}

func newCluster(t *testing.T) *cluster {
	base := os.Getenv("SEMA_TEST_PG")
	if os.Getenv("SEMA_S2_CHAOS") != "1" || base == "" {
		t.Skip("set SEMA_S2_CHAOS=1 and SEMA_TEST_PG to run the S2 process chaos proof")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("s2chaos_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	c := &cluster{t: t, dsn: base + sep + "search_path=" + schema, logs: t.TempDir(), procs: map[string]*exec.Cmd{}, pg: os.Getenv("SEMA_TEST_PG_CONTAINER")}
	if c.pg == "" {
		c.pg = "semaphore-dev-postgres-1"
	}
	c.bin = filepath.Join(t.TempDir(), "sema-app")
	if out, err := exec.Command("go", "build", "-o", c.bin, "../../../cmd/sema-app").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := c.cmd("migrate", "--migrations", chaosMigration).CombinedOutput(); err != nil {
		t.Fatalf("migrate: %v\n%s", err, out)
	}
	if c.db, err = pgx.Connect(ctx, c.dsn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command("docker", "unpause", c.pg).Run()
		for name := range c.procs {
			c.stop(name)
		}
		for _, agent := range []string{"s2-a1", "s2-a2"} {
			_ = exec.Command("sh", "-c", "docker ps -aq --filter label=semaphore.agent="+agent+" | xargs -r docker rm -f").Run()
		}
		_ = c.db.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
		if t.Failed() {
			for name := range map[string]bool{"s2-a1": true, "s2-a2": true, "g1": true, "g2": true, "api": true} {
				if data, err := os.ReadFile(filepath.Join(c.logs, name+".log")); err == nil {
					t.Logf("---- %s log tail ----\n%s", name, tail(string(data), 3000))
				}
			}
		}
	})
	return c
}

func tail(s string, n int) string {
	if len(s) > n {
		return s[len(s)-n:]
	}
	return s
}

func (c *cluster) cmd(args ...string) *exec.Cmd {
	cmd := exec.Command(c.bin, args...)
	cmd.Env = append(os.Environ(), "SEMA_APP_DSN="+c.dsn, "SEMA_APP_ADMIN_TOKEN="+chaosAdmin, "SEMA_API_URL=http://"+chaosAPI, "SEMA_API_KEY="+sessionKey)
	return cmd
}

func (c *cluster) start(name string, args ...string) {
	c.t.Helper()
	log, err := os.OpenFile(filepath.Join(c.logs, name+".log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		c.t.Fatal(err)
	}
	cmd := c.cmd(args...)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		c.t.Fatal(err)
	}
	c.procs[name] = cmd
}

// client runs a customer CLI command (sema-app app|tenant ...) with the given tenant key.
func (c *cluster) client(key string, args ...string) (string, error) {
	cmd := c.cmd(args...)
	cmd.Env = append(cmd.Env, "SEMA_API_KEY="+key)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// createTenant issues a tenant key through the operator API.
func (c *cluster) createTenant(name string) string {
	c.t.Helper()
	out, err := c.client("", "tenant", "create", "--name", name)
	if err != nil {
		c.t.Fatalf("tenant create: %v\n%s", err, out)
	}
	var resp struct {
		Data struct {
			Key string `json:"key"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil || resp.Data.Key == "" {
		c.t.Fatalf("tenant create output: %v\n%s", err, out)
	}
	return resp.Data.Key
}

// deploy writes the echo spec with overrides and deploys it through the customer CLI.
func (c *cluster) deploy(key string, overrides map[string]any) {
	c.t.Helper()
	data, err := os.ReadFile(chaosEchoSpec)
	if err != nil {
		c.t.Fatal(err)
	}
	var spec map[string]any
	if err := json.Unmarshal(data, &spec); err != nil {
		c.t.Fatal(err)
	}
	for k, v := range overrides {
		spec[k] = v
	}
	path := filepath.Join(c.t.TempDir(), "echo.json")
	data, _ = json.Marshal(spec)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		c.t.Fatal(err)
	}
	out, err := c.client(key, "app", "deploy", "--spec", path)
	if err != nil {
		c.t.Fatalf("deploy: %v\n%s", err, out)
	}
	c.lastDeploy = out
}

func (c *cluster) agent(name string, port int) {
	c.start(name, "agent", "--id", name, "--base-port", fmt.Sprint(port), "--slots", "1", "--ttl", chaosTTL.String())
}

func (c *cluster) gateway(name, listen string) {
	c.start(name, "durable-gateway", "--id", name, "--listen", listen, "--ttl", chaosTTL.String())
}

func (c *cluster) signal(name string, sig syscall.Signal) {
	c.t.Helper()
	if err := c.procs[name].Process.Signal(sig); err != nil {
		c.t.Fatalf("signal %s: %v", name, err)
	}
	if sig == syscall.SIGKILL {
		_ = c.procs[name].Wait()
		delete(c.procs, name)
	}
}

func (c *cluster) stop(name string) {
	cmd, ok := c.procs[name]
	if !ok {
		return
	}
	_ = cmd.Process.Signal(syscall.SIGCONT)
	_ = cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
	delete(c.procs, name)
}

func (c *cluster) waitFor(what string, timeout time.Duration, cond func() bool) {
	c.t.Helper()
	deadline := time.Now().Add(timeout)
	for !cond() {
		if time.Now().After(deadline) {
			c.t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

func (c *cluster) count(sql string, args ...any) int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(context.Background(), sql, args...).Scan(&n); err != nil {
		c.t.Fatalf("query %q: %v", sql, err)
	}
	return n
}

// settled means no open session and no replica in transition: the fleet is idle and admitting.
func (c *cluster) settled() bool {
	return c.ready() == 2 &&
		c.count(`SELECT count(*) FROM app_sessions WHERE state<>'ended'`) == 0 &&
		c.count(`SELECT count(*) FROM app_replicas WHERE state IN ('starting','draining','recycling')`) == 0
}

// closeAndSettle closes a client, waits for its usage row, then for the fleet to settle.
func (c *cluster) closeAndSettle(conn *websocket.Conn, id string) {
	c.t.Helper()
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	c.waitFor("usage row for "+id, 15*time.Second, func() bool { n, _ := c.usage(id); return n == 1 })
	c.waitFor("fleet settled", 90*time.Second, c.settled)
}

func (c *cluster) ready() int {
	return c.count(`SELECT count(*) FROM app_replicas WHERE state='ready'`)
}

func (c *cluster) usage(session string) (int, string) {
	var reason string
	_ = c.db.QueryRow(context.Background(), `SELECT reason FROM app_usage WHERE session_id=$1`, session).Scan(&reason)
	return c.count(`SELECT count(*) FROM app_usage WHERE session_id=$1`, session), reason
}

func labelled(t *testing.T, agent string) []string {
	out, err := exec.Command("docker", "ps", "-aq", "--no-trunc", "--filter", "label=semaphore.agent="+agent).Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.Fields(string(out))
}

// invariants hold after every scenario: exactly-once usage, consistent held counts, no
// over-admission and no container that the directory does not account for.
func (c *cluster) invariants() {
	c.t.Helper()
	checks := map[string]string{
		"ended started session without usage": `SELECT count(*) FROM app_sessions s WHERE s.state='ended' AND s.started_at IS NOT NULL AND NOT EXISTS (SELECT 1 FROM app_usage u WHERE u.session_id=s.session_id)`,
		"usage for a never-started session":   `SELECT count(*) FROM app_usage u JOIN app_sessions s USING (session_id) WHERE s.started_at IS NULL`,
		"held differs from open sessions":     `SELECT count(*) FROM app_replicas r WHERE r.state NOT IN ('lost','removed') AND r.held <> (SELECT count(*) FROM app_sessions s WHERE s.replica_id=r.replica_id AND s.state<>'ended')`,
		"open session on a lost replica":      `SELECT count(*) FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.state<>'ended' AND r.state IN ('lost','removed')`,
	}
	for what, sql := range checks {
		if n := c.count(sql); n != 0 {
			c.t.Fatalf("invariant violated: %s (%d)", what, n)
		}
	}
}

func dial(ctx context.Context, address string) (*websocket.Conn, string, error) {
	return dialKey(ctx, address, sessionKey)
}

func dialKey(ctx context.Context, address, key string) (*websocket.Conn, string, error) {
	conn, resp, err := websocket.Dial(ctx, "ws://"+address+"/v1/apps/echo/sessions", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + key}}})
	if err != nil {
		return nil, "", err
	}
	return conn, resp.Header.Get("X-Semaphore-Session-ID"), nil
}

func (c *cluster) open(address string) (*websocket.Conn, string) {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, id, err := dial(ctx, address)
	if err != nil {
		c.t.Fatalf("open session via %s: %v", address, err)
	}
	if err := echo(conn, "hello-"+id); err != nil {
		c.t.Fatalf("echo: %v", err)
	}
	c.waitFor("session connected", 5*time.Second, func() bool {
		return c.count(`SELECT count(*) FROM app_sessions WHERE session_id=$1 AND state='connected'`, id) == 1
	})
	return conn, id
}

func echo(conn *websocket.Conn, msg string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := conn.Write(ctx, websocket.MessageText, []byte(msg)); err != nil {
		return err
	}
	_, data, err := conn.Read(ctx)
	if err == nil && string(data) != msg {
		err = fmt.Errorf("echo mismatch %q", data)
	}
	return err
}

// closedWithin reports whether the server side closed the client within d.
func closedWithin(conn *websocket.Conn, d time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	_, _, err := conn.Read(ctx)
	return err != nil && ctx.Err() == nil
}

func TestS2DurableControlPlaneSurvivesCrashes(t *testing.T) {
	c := newCluster(t)
	c.start("api", "api", "--listen", chaosAPI)
	c.waitFor("deploy api", 20*time.Second, func() bool {
		resp, err := http.Get("http://" + chaosAPI + "/v1/apps")
		if err == nil {
			_ = resp.Body.Close()
		}
		return err == nil
	})
	sessionKey = c.createTenant("acme")
	warm := map[string]any{"scaling": map[string]any{"min_warm": 2, "max_replicas": 2}}
	c.deploy(sessionKey, warm)
	c.agent("s2-a1", 19100)
	c.agent("s2-a2", 19200)
	c.gateway("g1", chaosGatewayA)
	c.waitFor("two ready replicas", 90*time.Second, c.settled)

	t.Run("normal session is billed once and recycles", func(t *testing.T) {
		conn, id := c.open(chaosGatewayA)
		_ = conn.Close(websocket.StatusNormalClosure, "done")
		c.waitFor("usage row", 10*time.Second, func() bool { n, _ := c.usage(id); return n == 1 })
		if _, reason := c.usage(id); reason != "closed" {
			t.Fatalf("reason %q", reason)
		}
		c.waitFor("fleet settled", 90*time.Second, c.settled)
		if c.count(`SELECT count(*) FROM app_replicas WHERE generation>1`) != 1 {
			t.Fatal("the touched replica was not recycled to a new generation")
		}
		c.invariants()
	})

	t.Run("capacity is never exceeded across concurrent clients", func(t *testing.T) {
		type result struct {
			conn *websocket.Conn
			err  error
		}
		results := make(chan result, 6)
		for i := 0; i < 6; i++ {
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
				defer cancel()
				conn, _, err := dial(ctx, chaosGatewayA)
				results <- result{conn, err}
			}()
		}
		var conns []*websocket.Conn
		for i := 0; i < 6; i++ {
			if r := <-results; r.err == nil {
				conns = append(conns, r.conn)
			}
		}
		if len(conns) != 2 {
			t.Fatalf("admitted %d sessions onto 2 single-session replicas", len(conns))
		}
		for _, conn := range conns {
			_ = conn.Close(websocket.StatusNormalClosure, "done")
		}
		c.waitFor("fleet settled", 90*time.Second, c.settled)
		c.invariants()
	})

	t.Run("gateway killed mid-session", func(t *testing.T) {
		conn, id := c.open(chaosGatewayA)
		c.signal("g1", syscall.SIGKILL)
		if !closedWithin(conn, 5*time.Second) {
			t.Fatal("client connection survived its gateway")
		}
		c.gateway("g1", chaosGatewayA)
		c.waitFor("gateway_lost usage", 20*time.Second, func() bool { n, r := c.usage(id); return n == 1 && r == "gateway_lost" })
		c.waitFor("touched replica recycled", 60*time.Second, func() bool { return c.ready() == 2 })
		c.waitFor("fleet settled", 90*time.Second, c.settled)
		next, nextID := c.open(chaosGatewayA)
		c.closeAndSettle(next, nextID)
		c.invariants()
	})

	t.Run("agent killed mid-session; orphan reaped on restart", func(t *testing.T) {
		conn, id := c.open(chaosGatewayA)
		var victim string
		if err := c.db.QueryRow(context.Background(), `SELECT r.agent_id FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.session_id=$1`, id).Scan(&victim); err != nil {
			t.Fatal(err)
		}
		survivor := map[string]string{"s2-a1": "s2-a2", "s2-a2": "s2-a1"}[victim]
		orphans := labelled(t, victim)
		c.signal(victim, syscall.SIGKILL)
		if !closedWithin(conn, 4*chaosTTL) {
			t.Fatal("client was not closed after its replica's agent was lost")
		}
		c.waitFor("replica_lost usage", 10*time.Second, func() bool { n, r := c.usage(id); return n == 1 && r == "replica_lost" })
		if left := labelled(t, victim); len(left) == 0 {
			t.Fatal("expected the killed agent's container to outlive it before reaping")
		}
		c.waitFor("survivor ready", 60*time.Second, func() bool {
			return c.count(`SELECT count(*) FROM app_replicas WHERE agent_id=$1 AND state='ready'`, survivor) == 1
		})
		other, otherID := c.open(chaosGatewayA)
		if c.count(`SELECT count(*) FROM app_sessions s JOIN app_replicas r USING (replica_id) WHERE s.state<>'ended' AND r.agent_id=$1`, survivor) != 1 {
			t.Fatal("session during the outage did not land on the surviving agent")
		}
		_ = other.Close(websocket.StatusNormalClosure, "done")
		c.waitFor("usage for the outage session", 15*time.Second, func() bool { n, _ := c.usage(otherID); return n == 1 })
		c.agent(victim, map[string]int{"s2-a1": 19100, "s2-a2": 19200}[victim])
		c.waitFor("restarted agent ready", 90*time.Second, c.settled)
		left := labelled(t, victim)
		for _, old := range orphans {
			for _, now := range left {
				if old == now {
					t.Fatalf("orphan container %s survived the agent restart", old[:12])
				}
			}
		}
		if len(left) != 1 {
			t.Fatalf("agent %s owns %d containers, want 1", victim, len(left))
		}
		c.invariants()
	})

	t.Run("short database pause does not disturb live sessions", func(t *testing.T) {
		conn, id := c.open(chaosGatewayA)
		epochs := c.count(`SELECT sum(epoch)::int FROM app_members`)
		if out, err := exec.Command("docker", "pause", c.pg).CombinedOutput(); err != nil {
			t.Fatalf("pause: %v %s", err, out)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		_, _, admitErr := dial(ctx, chaosGatewayA)
		cancel()
		if err := echo(conn, "during-pause"); err != nil {
			t.Fatalf("live session broke during a short pause: %v", err)
		}
		if out, err := exec.Command("docker", "unpause", c.pg).CombinedOutput(); err != nil {
			t.Fatalf("unpause: %v %s", err, out)
		}
		if admitErr == nil {
			t.Fatal("admitted a session while the directory was unreachable")
		}
		time.Sleep(chaosTTL)
		if err := echo(conn, "after-pause"); err != nil {
			t.Fatalf("live session broke after a short pause: %v", err)
		}
		if got := c.count(`SELECT sum(epoch)::int FROM app_members`); got != epochs {
			t.Fatalf("a member was fenced by a short pause (epochs %d -> %d)", epochs, got)
		}
		c.closeAndSettle(conn, id)
		c.invariants()
	})

	t.Run("long database pause ends sessions explicitly and recovers", func(t *testing.T) {
		conn, id := c.open(chaosGatewayA)
		if out, err := exec.Command("docker", "pause", c.pg).CombinedOutput(); err != nil {
			t.Fatalf("pause: %v %s", err, out)
		}
		closed := closedWithin(conn, 3*chaosTTL)
		if out, err := exec.Command("docker", "unpause", c.pg).CombinedOutput(); err != nil {
			t.Fatalf("unpause: %v %s", err, out)
		}
		if !closed {
			t.Fatal("gateway kept serving after its lease lapsed")
		}
		c.waitFor("exactly one usage row", 60*time.Second, func() bool { n, _ := c.usage(id); return n == 1 })
		c.waitFor("fleet recovered", 120*time.Second, c.settled)
		next, nextID := c.open(chaosGatewayA)
		c.closeAndSettle(next, nextID)
		if n, _ := c.usage(id); n != 1 {
			t.Fatalf("usage rows %d", n)
		}
		c.invariants()
	})

	t.Run("stalled gateway is fenced and cannot bill twice", func(t *testing.T) {
		c.gateway("g2", chaosGatewayB)
		conn, id := c.open(chaosGatewayA)
		c.signal("g1", syscall.SIGSTOP)
		c.waitFor("stalled gateway's session swept", 6*chaosTTL, func() bool { n, r := c.usage(id); return n == 1 && r == "gateway_lost" })
		_ = conn.CloseNow()
		c.signal("g1", syscall.SIGCONT)
		c.waitFor("fleet settled", 90*time.Second, c.settled)
		c.waitFor("g1 serves again after rejoining", 30*time.Second, func() bool {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			next, nextID, err := dial(ctx, chaosGatewayA)
			if err != nil {
				return false
			}
			c.closeAndSettle(next, nextID)
			return true
		})
		if n, r := c.usage(id); n != 1 || r != "gateway_lost" {
			t.Fatalf("zombie gateway changed billing: %d %q", n, r)
		}
		c.invariants()
	})

	t.Run("logs, status and usage are visible through the API", func(t *testing.T) {
		c.waitFor("log tails shipped", 30*time.Second, func() bool {
			out, err := c.client(sessionKey, "app", "logs", "--name", "echo")
			return err == nil && strings.Contains(out, "replica_id")
		})
		if out, err := c.client(sessionKey, "app", "usage"); err != nil || !strings.Contains(out, `"app": "echo"`) {
			t.Fatalf("usage: %v\n%s", err, out)
		}
		if out, err := c.client(sessionKey, "app", "status", "--name", "echo"); err != nil || !strings.Contains(out, `"ready": 2`) {
			t.Fatalf("status: %v\n%s", err, out)
		}
	})

	t.Run("another tenant can neither see nor connect to the app", func(t *testing.T) {
		rival := c.createTenant("rival")
		if out, err := c.client(rival, "app", "status", "--name", "echo"); err == nil {
			t.Fatalf("rival read the app:\n%s", out)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if conn, _, err := dialKey(ctx, chaosGatewayA, rival); err == nil {
			_ = conn.CloseNow()
			t.Fatal("rival key opened a session on another tenant's app")
		}
		if conn, _, err := dialKey(ctx, chaosGatewayA, "sk_not-a-real-key-0000000000"); err == nil {
			_ = conn.CloseNow()
			t.Fatal("an unknown key opened a session")
		}
		c.invariants()
	})

	t.Run("redeploy rolls the fleet to the new version", func(t *testing.T) {
		var before string
		if err := c.db.QueryRow(context.Background(), `SELECT spec_sha256 FROM app_registry WHERE app='echo'`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		c.deploy(sessionKey, map[string]any{"scaling": map[string]any{"min_warm": 2, "max_replicas": 2}, "session": map[string]any{"idle_timeout_s": 31, "max_duration_s": 3600}})
		var after string
		var version int
		if err := c.db.QueryRow(context.Background(), `SELECT spec_sha256, version FROM app_registry WHERE app='echo'`).Scan(&after, &version); err != nil {
			t.Fatal(err)
		}
		if after == before || version != 2 {
			t.Fatalf("redeploy did not create a new version (%d)", version)
		}
		c.waitFor("fleet on the new version", 120*time.Second, func() bool {
			return c.count(`SELECT count(*) FROM app_replicas WHERE spec_sha256=$1 AND state='ready'`, after) == 2 &&
				c.count(`SELECT count(*) FROM app_replicas WHERE spec_sha256=$1 AND state NOT IN ('removed','lost','failed')`, before) == 0
		})
		conn, id := c.open(chaosGatewayA)
		c.closeAndSettle(conn, id)
		c.invariants()
	})

	t.Run("delete stops new sessions and retires every replica", func(t *testing.T) {
		if out, err := c.client(sessionKey, "app", "delete", "--name", "echo"); err != nil {
			t.Fatalf("delete: %v\n%s", err, out)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if conn, _, err := dial(ctx, chaosGatewayA); err == nil {
			_ = conn.CloseNow()
			t.Fatal("a deleted app admitted a session")
		}
		c.waitFor("every replica retired", 60*time.Second, func() bool {
			return c.count(`SELECT count(*) FROM app_replicas WHERE state IN ('starting','ready','draining','recycling')`) == 0 &&
				len(labelled(t, "s2-a1")) == 0 && len(labelled(t, "s2-a2")) == 0
		})
		c.invariants()
	})

	t.Run("clean shutdown leaves no containers and no open sessions", func(t *testing.T) {
		for _, name := range []string{"g1", "g2", "s2-a1", "s2-a2"} {
			c.stop(name)
		}
		for _, agent := range []string{"s2-a1", "s2-a2"} {
			if left := labelled(t, agent); len(left) != 0 {
				t.Fatalf("%s left %d containers", agent, len(left))
			}
		}
		if n := c.count(`SELECT count(*) FROM app_sessions WHERE state<>'ended'`); n != 0 {
			t.Fatalf("%d sessions left open", n)
		}
		c.invariants()
	})
}
