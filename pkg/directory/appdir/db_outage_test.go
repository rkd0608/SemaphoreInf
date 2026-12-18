package appdir

import (
	"context"
	"errors"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// cutProxy forwards TCP to Postgres until cut, which closes every connection and refuses new
// ones until restored: the database as a gateway sees it during a failover.
type cutProxy struct {
	addr, target string
	listener     net.Listener
	mu           sync.Mutex
	cut          bool
	conns        []net.Conn
}

func newCutProxy(t *testing.T, target string) *cutProxy {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &cutProxy{addr: l.Addr().String(), target: target, listener: l}
	go p.serve()
	t.Cleanup(func() { _ = l.Close(); p.setCut(true) })
	return p
}

func (p *cutProxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		down := p.cut
		p.mu.Unlock()
		if down {
			_ = client.Close()
			continue
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		p.mu.Lock()
		p.conns = append(p.conns, client, server)
		p.mu.Unlock()
		go func() { _, _ = io.Copy(server, client); _ = server.Close() }()
		go func() { _, _ = io.Copy(client, server); _ = client.Close() }()
	}
}

func (p *cutProxy) setCut(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = down
	if down {
		for _, c := range p.conns {
			_ = c.Close()
		}
		p.conns = nil
	}
}

// cutStore is a gateway process's store reaching Postgres through proxy.
func (f *harnessFixture) cutStore(t *testing.T, ctx context.Context, proxy *cutProxy) *Store {
	t.Helper()
	host, port, err := net.SplitHostPort(proxy.addr)
	if err != nil {
		t.Fatal(err)
	}
	n, _ := strconv.Atoi(port)
	config := f.admin.pool.Config()
	config.MaxConns, config.MinConns = 6, 0
	config.ConnConfig.Host, config.ConnConfig.Port, config.ConnConfig.Fallbacks = host, uint16(n), nil
	config.ConnConfig.ConnectTimeout = 500 * time.Millisecond
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	livenessConfig := config.Copy()
	livenessConfig.MaxConns = livenessConns
	liveness, err := pgxpool.NewWithConfig(ctx, livenessConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(liveness.Close)
	return &Store{pool: pool, liveness: liveness, functionAdmission: f.admin.functionAdmission}
}

func TestRenewalVerdict(t *testing.T) {
	ttl, grace := 10*time.Second, 3*time.Minute
	down := errors.New("connection refused")
	cases := []struct {
		name   string
		err    error
		since  time.Duration
		grace  time.Duration
		fence  bool
		reason string
	}{
		{"renewed", nil, 0, grace, false, ""},
		{"fenced", ErrFenced, time.Second, grace, true, "authority_lost"},
		{"short outage", down, 30 * time.Second, grace, false, ""},
		{"outage past grace", down, grace, grace, true, EndDatabaseUnreachable},
		{"no grace: today's TTL", down, ttl, 0, true, "authority_lost"},
		{"no grace within TTL", down, time.Second, 0, false, ""},
	}
	for _, c := range cases {
		fence, reason := renewalVerdict(c.err, c.since, ttl, c.grace)
		if fence != c.fence || reason != c.reason {
			t.Errorf("%s: got %v %q, want %v %q", c.name, fence, reason, c.fence, c.reason)
		}
	}
}

// Store level: a lease that lapsed within the grace revives on renewal and its sessions are
// not swept; past the grace it is fenced and swept, billed to its last renewal; an epoch
// superseded by a rejoin is fenced whatever the grace.
func TestPgMemberOutageGrace(t *testing.T) {
	f := newHarnessFixture(t, t.Context(), 1, 4)
	ctx := t.Context()
	f.admin.SetMemberOutageGrace(time.Minute)
	g := f.gateway(t, ctx, f.admin, "grace-gw", 10*time.Second)
	token, err := f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := g.AcquireGrant(ctx, token, f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, lease); err != nil {
		t.Fatal(err)
	}
	member, _ := g.current()
	lapse := func(ago string) {
		t.Helper()
		if _, err := f.admin.pool.Exec(ctx, `UPDATE app_members SET renewed_at=now()-$2::interval-interval '10 seconds', expires_at=now()-$2::interval WHERE member_id=$1`, member.ID, ago); err != nil {
			t.Fatal(err)
		}
	}
	state := func() (string, string) {
		var s, r string
		if err := f.admin.pool.QueryRow(ctx, `SELECT state, COALESCE(end_reason,'') FROM app_sessions WHERE session_id=$1`, lease.SessionID).Scan(&s, &r); err != nil {
			t.Fatal(err)
		}
		return s, r
	}

	lapse("20 seconds")
	if _, err := f.admin.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if s, _ := state(); s == "ended" {
		t.Fatal("a lease within the outage grace was swept")
	}
	if err := f.admin.Renew(ctx, member); err != nil {
		t.Fatalf("renewal within the grace: %v", err)
	}

	lapse("2 minutes")
	if err := f.admin.Renew(ctx, member); !errors.Is(err, ErrFenced) {
		t.Fatalf("renewal past the grace: %v", err)
	}
	if _, err := f.admin.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if s, r := state(); s != "ended" || r != "gateway_lost" {
		t.Fatalf("past the grace: %s %s", s, r)
	}
	var billedToRenewal bool
	if err := f.admin.pool.QueryRow(ctx, `SELECT s.ended_at = GREATEST(COALESCE(s.started_at, s.admitted_at), m.renewed_at) FROM app_sessions s JOIN app_members m ON m.member_id=s.gateway_id WHERE s.session_id=$1`, lease.SessionID).Scan(&billedToRenewal); err != nil {
		t.Fatal(err)
	}
	if !billedToRenewal {
		t.Fatal("a swept session was not billed to its gateway's last renewal")
	}

	// A rejoin supersedes the epoch: the old member is fenced even within the grace.
	if _, err := f.admin.Join(ctx, KindGateway, member.ID, "127.0.0.1", 10*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := f.admin.Renew(ctx, member); !errors.Is(err, ErrFenced) {
		t.Fatalf("superseded epoch: %v", err)
	}
}

// End to end (hardening item 21): the database goes away under a running gateway for longer
// than its lease but less than the grace. Live sessions survive, admission resumes when it
// returns, and nothing is ended or charged twice. Past the grace, sessions close as
// database_unreachable.
func TestPgGatewayRidesADatabaseOutage(t *testing.T) {
	for _, c := range []struct {
		name     string
		grace    time.Duration
		down     time.Duration
		survives bool
	}{
		{"shorter than the grace", 10 * time.Second, 3 * time.Second, true},
		{"longer than the grace", 2 * time.Second, 5 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newHarnessFixture(t, t.Context(), 1, 4)
			ctx := t.Context()
			proxy := newCutProxy(t, f.pgTarget())
			store := f.cutStore(t, ctx, proxy)
			store.SetMemberOutageGrace(c.grace)
			f.admin.SetMemberOutageGrace(c.grace)
			g, err := NewGateway(ctx, GatewayConfig{Store: store, ID: "outage-gw", TTL: time.Second, Tick: 100 * time.Millisecond, SessionGrants: true, ScaleReaction: time.Hour})
			if err != nil {
				t.Fatal(err)
			}
			token, err := f.grant(ctx)
			if err != nil {
				t.Fatal(err)
			}
			lease, err := g.AcquireGrant(ctx, token, f.app)
			if err != nil {
				t.Fatal(err)
			}
			if err := g.Connected(ctx, lease); err != nil {
				t.Fatal(err)
			}
			watched, stopWatch := g.Watch(ctx, lease)
			defer stopWatch()
			run, stop := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() { defer close(done); _ = g.Run(run) }()
			defer func() { stop(); <-done }()

			proxy.setCut(true)
			time.Sleep(c.down)
			proxy.setCut(false)
			time.Sleep(time.Second) // a few renewals

			if c.survives {
				if watched.Err() != nil {
					t.Fatalf("session closed during a short outage: %v", context.Cause(watched))
				}
				if _, err := f.admin.Sweep(ctx); err != nil {
					t.Fatal(err)
				}
				var state string
				if err := f.admin.pool.QueryRow(ctx, `SELECT state FROM app_sessions WHERE session_id=$1`, lease.SessionID).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if state == "ended" {
					t.Fatal("the session was swept after a short outage")
				}
				next, err := f.grant(ctx)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.AcquireGrant(ctx, next, f.app); err != nil {
					t.Fatalf("admission did not recover: %v", err)
				}
				if err := g.Release(ctx, lease, "closed", true); err != nil {
					t.Fatal(err)
				}
				var usage int
				if err := f.admin.pool.QueryRow(ctx, `SELECT count(*) FROM app_usage WHERE session_id=$1`, lease.SessionID).Scan(&usage); err != nil {
					t.Fatal(err)
				}
				if usage != 1 {
					t.Fatalf("usage rows %d, want exactly 1", usage)
				}
				return
			}
			select {
			case <-watched.Done():
			case <-time.After(5 * time.Second):
				t.Fatal("session kept running past the grace")
			}
			var ended appcontrol.SessionEnded
			if !errors.As(context.Cause(watched), &ended) || ended.Reason != EndDatabaseUnreachable {
				t.Fatalf("end cause %v, want %s", context.Cause(watched), EndDatabaseUnreachable)
			}
		})
	}
}

func TestMemberOutageGraceFromEnv(t *testing.T) {
	for raw, want := range map[string]time.Duration{"": DefaultMemberOutageGrace, "0": 0, "90s": 90 * time.Second} {
		got, err := MemberOutageGraceFromEnv(func(string) string { return raw })
		if err != nil || got != want {
			t.Fatalf("%q: %v %v", raw, got, err)
		}
	}
	for _, raw := range []string{"soon", "-1s", "1h"} {
		if _, err := MemberOutageGraceFromEnv(func(string) string { return raw }); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}

// A clean stop settles at once even with an outage grace, and a renewal still in flight
// cannot revive the member that left (database review, 2026-12-17).
func TestPgLeaveSettlesDespiteOutageGrace(t *testing.T) {
	f := newHarnessFixture(t, t.Context(), 1, 4)
	ctx := t.Context()
	f.admin.SetMemberOutageGrace(time.Minute)
	g := f.gateway(t, ctx, f.admin, "leave-gw", 10*time.Second)
	token, err := f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := g.AcquireGrant(ctx, token, f.app)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Connected(ctx, lease); err != nil {
		t.Fatal(err)
	}
	member, _ := g.current()
	if err := f.admin.Leave(ctx, member); err != nil {
		t.Fatal(err)
	}
	var state string
	if err := f.admin.pool.QueryRow(ctx, `SELECT state FROM app_sessions WHERE session_id=$1`, lease.SessionID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != "ended" {
		t.Fatalf("leave did not settle the session: %s", state)
	}
	if err := f.admin.Renew(ctx, member); !errors.Is(err, ErrFenced) {
		t.Fatalf("a left member renewed: %v", err)
	}
}
