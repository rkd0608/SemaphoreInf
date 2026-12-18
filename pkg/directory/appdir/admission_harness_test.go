package appdir

// Plan 25 item 1: the admission safety harness. It measures today's admission under pressure
// before any redesign. The tests are heavy and run only when asked:
//
//	SEMA_ADMISSION_HARNESS=1 SEMA_TEST_PG=<dsn> go test ./pkg/directory/appdir -run 'TestPgHarness' -v
//
// Optional: SEMA_HARNESS_OUT=<dir> writes each test's results as JSON; SEMA_HARNESS_SCALE
// multiplies durations and client counts (default 1).

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"math"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func requireHarness(t *testing.T) {
	t.Helper()
	if os.Getenv("SEMA_ADMISSION_HARNESS") != "1" {
		t.Skip("set SEMA_ADMISSION_HARNESS=1 (and SEMA_TEST_PG) to run the plan 25 admission harness")
	}
}

// harnessScale multiplies harness durations and client counts.
func harnessScale() float64 {
	if v, err := strconv.ParseFloat(os.Getenv("SEMA_HARNESS_SCALE"), 64); err == nil && v > 0 {
		return v
	}
	return 1
}

func scaled(d time.Duration) time.Duration { return time.Duration(float64(d) * harnessScale()) }
func scaledN(n int) int                    { return max(1, int(math.Round(float64(n)*harnessScale()))) }

// harnessFixture is one organization app with replicas on one agent, plus an admin store that
// mints grants and inspects state without touching any gateway's pool.
type harnessFixture struct {
	admin    *Store
	org, app string
	issuer   string
	owner    string
	replicas []string
}

func newHarnessFixture(t *testing.T, ctx context.Context, replicas, capacity int) *harnessFixture {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	if os.Getenv("SEMA_D4_ENABLE") == "1" {
		if err := s.Migrate(ctx, "../../../infra/migrations/0080_capacity_notifications.sql"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Migrate(ctx, "../../../infra/migrations/0017_app_session_grants.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0023_app_session_duration_policy.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := s.IssueLocalIdentity(ctx, "harness-owner", "harness-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, owner, "harness-org")
	if err != nil {
		t.Fatal(err)
	}
	const app = "echo"
	_, raw := echoSpecAs(t, "websocket", nil)
	spec, err := ParseLocalOrgSpec(app, raw)
	if err != nil {
		t.Fatal(err)
	}
	if raw, err = json.Marshal(spec); err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org.ID, app, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	key, err := s.IssueOrgAppSessionKey(ctx, owner, org.ID, app, "harness-issuer", 3600)
	if err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: app}
	f := &harnessFixture{admin: s, org: org.ID, app: app, issuer: key.Token, owner: owner}
	for i := range replicas {
		// One worker per replica, as in production.
		agent, err := s.Join(ctx, KindAgent, "harness-agent-"+strconv.Itoa(i), "localhost", time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		id := "harness-replica-" + strconv.Itoa(i)
		if i == 0 {
			// The first replica goes through the real local rollout path.
			_, replica, ok, err := dir.ClaimSlot(ctx, agent, SlotClaim{ReplicaID: id, Host: "127.0.0.1", Port: 20000})
			if err != nil || !ok {
				t.Fatalf("claim replica: %t %v", ok, err)
			}
			if err := dir.Transition(ctx, agent, replica.ID, StateStarting, StateReady); err != nil {
				t.Fatal(err)
			}
		} else {
			// A rollout holds one replica per revision, so further serving replicas of the same
			// revision are cloned from the first, each on its own live agent.
			if _, err := s.pool.Exec(ctx, `
INSERT INTO app_replicas (replica_id,app,spec_sha256,agent_id,agent_epoch,endpoint,capacity,restart_after_session,state,org_revision_id)
SELECT $1,app,spec_sha256,$2,$3,'http://127.0.0.1:'||(20000+$4)||'/echo',capacity,restart_after_session,'ready',org_revision_id
FROM app_replicas WHERE replica_id=$5`, id, agent.ID, agent.Epoch, i, f.replicas[0]); err != nil {
				t.Fatalf("clone replica %d: %v", i, err)
			}
		}
		f.replicas = append(f.replicas, id)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=$1 WHERE app=$2`, capacity, app); err != nil {
		t.Fatal(err)
	}
	return f
}

// grant mints a session grant on the admin store.
func (f *harnessFixture) grant(ctx context.Context) (string, error) {
	g, err := f.admin.IssueSessionGrant(ctx, f.issuer, f.org, f.app, 600)
	return g.Token, err
}

// processStore is a separate pool, as each gateway process has its own. maxConns mirrors the
// production pool (ADR-116: 10). A non-nil proxy routes it through injected network latency.
func (f *harnessFixture) processStore(t *testing.T, ctx context.Context, maxConns int32, proxy *delayProxy) *Store {
	t.Helper()
	config := f.admin.pool.Config()
	config.MaxConns = maxConns
	config.MinConns = 0
	if proxy != nil {
		host, port, err := net.SplitHostPort(proxy.addr)
		if err != nil {
			t.Fatal(err)
		}
		p, _ := strconv.Atoi(port)
		config.ConnConfig.Host, config.ConnConfig.Port = host, uint16(p)
		config.ConnConfig.Fallbacks = nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	// As Open does in production: lease renewal has its own small pool (plan 25 D3).
	livenessConfig := config.Copy()
	livenessConfig.MaxConns = livenessConns
	liveness, err := pgxpool.NewWithConfig(ctx, livenessConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(liveness.Close)
	return &Store{pool: pool, liveness: liveness, functionAdmission: f.admin.functionAdmission}
}

func (f *harnessFixture) gateway(t *testing.T, ctx context.Context, store *Store, id string, ttl time.Duration) *Gateway {
	t.Helper()
	// SEMA_HARNESS_ADMISSION_CONCURRENCY overrides the gateway's admission limit (plan 25 D3),
	// for an A/B against the default (the pool size minus 2).
	concurrency, _ := strconv.Atoi(os.Getenv("SEMA_HARNESS_ADMISSION_CONCURRENCY"))
	g, err := NewGateway(ctx, GatewayConfig{Store: store, ID: id, TTL: ttl, SessionGrants: true, ScaleReaction: time.Hour,
		AdmissionConcurrency: concurrency, CapacityWakeups: os.Getenv("SEMA_D4_ENABLE") == "1"})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// invariants is one consistent snapshot of the admission invariants (plan 25 P1, P2).
type invariants struct {
	OverCapacity   int `json:"over_capacity"`   // replicas with held > capacity
	HeldMismatch   int `json:"held_mismatch"`   // replicas whose held differs from their live sessions
	LiveSessions   int `json:"live_sessions"`   // the org's sessions not ended
	GrantsReused   int `json:"grants_reused"`   // sessions claimed by more than one grant
	GrantlessLive  int `json:"grantless_live"`  // live sessions with no grant (all harness sessions are granted)
	OrphanedGrants int `json:"orphaned_grants"` // grants pointing at a session that does not exist
	LiveWaiters    int `json:"live_waiters"`    // clients in line
	FreeSlots      int `json:"free_slots"`      // unheld capacity on ready replicas
}

func (f *harnessFixture) snapshot(ctx context.Context) (invariants, error) {
	var v invariants
	err := f.admin.pool.QueryRow(ctx, `
SELECT
  (SELECT count(*) FROM app_replicas WHERE app=$2 AND held > capacity),
  (SELECT count(*) FROM app_replicas r WHERE r.app=$2 AND r.held <>
     (SELECT count(*) FROM app_sessions s WHERE s.replica_id=r.replica_id AND s.state<>'ended')),
  (SELECT count(*) FROM app_sessions WHERE tenant_id=$1 AND state<>'ended'),
  (SELECT count(*) FROM (SELECT session_id FROM app_session_grants WHERE session_id IS NOT NULL
                         GROUP BY session_id HAVING count(*) > 1) x),
  (SELECT count(*) FROM app_sessions s WHERE s.tenant_id=$1 AND s.state<>'ended'
     AND NOT EXISTS (SELECT 1 FROM app_session_grants g WHERE g.session_id=s.session_id)),
  (SELECT count(*) FROM app_session_grants g WHERE g.org_id=$1 AND g.session_id IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM app_sessions s WHERE s.session_id=g.session_id)),
  (SELECT count(*) FROM app_waiters WHERE app=$2 AND expires_at>clock_timestamp()),
  (SELECT COALESCE(sum(capacity-held),0) FROM app_replicas WHERE app=$2 AND state='ready')`,
		f.org, f.app).Scan(&v.OverCapacity, &v.HeldMismatch, &v.LiveSessions, &v.GrantsReused, &v.GrantlessLive, &v.OrphanedGrants,
		&v.LiveWaiters, &v.FreeSlots)
	return v, err
}

// latencies collects durations safely across goroutines.
type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) add(d time.Duration) {
	l.mu.Lock()
	l.d = append(l.d, d)
	l.mu.Unlock()
}

// summary is a latency distribution in milliseconds.
type summary struct {
	N   int     `json:"n"`
	P50 float64 `json:"p50_ms"`
	P95 float64 `json:"p95_ms"`
	P99 float64 `json:"p99_ms"`
	Max float64 `json:"max_ms"`
}

func (l *latencies) summary() summary {
	l.mu.Lock()
	d := slices.Clone(l.d)
	l.mu.Unlock()
	if len(d) == 0 {
		return summary{}
	}
	slices.Sort(d)
	at := func(q float64) float64 {
		i := min(len(d)-1, int(math.Ceil(q*float64(len(d))))-1)
		return float64(d[max(0, i)].Microseconds()) / 1000
	}
	return summary{N: len(d), P50: at(0.50), P95: at(0.95), P99: at(0.99), Max: float64(d[len(d)-1].Microseconds()) / 1000}
}

// dbTransactions reads committed plus rolled-back transactions in this database.
func (f *harnessFixture) dbTransactions(ctx context.Context) (int64, error) {
	var n int64
	err := f.admin.pool.QueryRow(ctx, `
SELECT xact_commit + xact_rollback FROM pg_stat_database WHERE datname=current_database()`).Scan(&n)
	return n, err
}

// waitEvents samples what server backends are waiting on, every interval, until ctx ends.
func (f *harnessFixture) waitEvents(ctx context.Context, every time.Duration) func() map[string]int {
	var mu sync.Mutex
	counts := map[string]int{}
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(every)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			rows, err := f.admin.pool.Query(ctx, `
SELECT wait_event_type || ':' || wait_event, count(*) FROM pg_stat_activity
WHERE datname=current_database() AND state='active' AND wait_event IS NOT NULL AND pid<>pg_backend_pid()
GROUP BY 1`)
			if err != nil {
				continue
			}
			for rows.Next() {
				var name string
				var n int
				if rows.Scan(&name, &n) == nil {
					mu.Lock()
					counts[name] += n
					mu.Unlock()
				}
			}
			rows.Close()
		}
	}()
	return func() map[string]int {
		<-done
		mu.Lock()
		defer mu.Unlock()
		return counts
	}
}

// writeResult stores a test's results under SEMA_HARNESS_OUT when set.
func writeResult(t *testing.T, name string, result any) {
	t.Helper()
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s result:\n%s", name, data)
	dir := os.Getenv("SEMA_HARNESS_OUT")
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".json"), append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// delayProxy forwards TCP to target, holding every chunk for oneWay in each direction. Delay
// is latency, not a throughput cap: chunks are queued with their arrival time and released in
// order once oneWay has passed.
type delayProxy struct {
	addr     string
	listener net.Listener
	oneWay   time.Duration
	target   string
	wg       sync.WaitGroup
}

func newDelayProxy(t *testing.T, target string, oneWay time.Duration) *delayProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &delayProxy{addr: listener.Addr().String(), listener: listener, oneWay: oneWay, target: target}
	p.wg.Add(1)
	go p.serve()
	t.Cleanup(func() {
		_ = listener.Close()
		p.wg.Wait()
	})
	return p
}

func (p *delayProxy) serve() {
	defer p.wg.Done()
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.wg.Add(2)
		go p.pipe(client, server)
		go p.pipe(server, client)
	}
}

type chunk struct {
	data []byte
	at   time.Time
}

func (p *delayProxy) pipe(from, to net.Conn) {
	defer p.wg.Done()
	queue := make(chan chunk, 1024)
	go func() {
		defer close(queue)
		buf := make([]byte, 32<<10)
		for {
			n, err := from.Read(buf)
			if n > 0 {
				queue <- chunk{data: append([]byte(nil), buf[:n]...), at: time.Now()}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range queue {
		if wait := time.Until(c.at.Add(p.oneWay)); wait > 0 {
			time.Sleep(wait)
		}
		if _, err := to.Write(c.data); err != nil {
			break
		}
	}
	_ = to.Close()
	_ = from.Close()
	for range queue { // drain the reader after a write failure
	}
}

// pgTarget is the database address the admin pool dials.
func (f *harnessFixture) pgTarget() string {
	c := f.admin.pool.Config().ConnConfig
	return net.JoinHostPort(c.Host, strconv.Itoa(int(c.Port)))
}

// outcome classifies an admission result into a fixed, countable kind.
func outcome(err error) string {
	var capacity *appcontrol.CapacityRefusal
	switch {
	case err == nil:
		return "admitted"
	case errors.As(err, &capacity):
		return "refused_capacity"
	case errors.Is(err, appcontrol.ErrSessionQuota):
		return "refused_quota"
	case errors.Is(err, appcontrol.ErrQueueFull):
		return "refused_queue_full"
	case errors.Is(err, appcontrol.ErrOverloaded):
		return "refused_overloaded"
	case errors.Is(err, appcontrol.ErrSessionGrant):
		return "refused_grant"
	case errors.Is(err, ErrFenced):
		return "fenced"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "client_deadline"
	default:
		return "error"
	}
}

// counter counts outcomes across goroutines; it keeps one example message per error kind.
type counter struct {
	mu       sync.Mutex
	counts   map[string]int
	examples map[string]string
}

func newCounter() *counter { return &counter{counts: map[string]int{}, examples: map[string]string{}} }

func (c *counter) add(err error) {
	kind := outcome(err)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.counts[kind]++
	if err != nil && c.examples[kind] == "" {
		c.examples[kind] = err.Error()
	}
}

func (c *counter) snapshot() (map[string]int, map[string]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.counts), maps.Clone(c.examples)
}
