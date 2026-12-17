package appdir

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func functionFixture(t *testing.T) *webrtcFixture {
	t.Helper()
	f := newWebRTCFixture(t, t.Context(), "websocket", nil)
	if err := f.s.Migrate(t.Context(), "../../../infra/migrations/0097_function_admission.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0109_admit_v2_realtime_grants.sql"); err != nil {
		t.Fatal(err)
	}
	if err := f.s.SetAdmissionMode("function"); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestPgFunctionAdmissionRoundTripsAndIdempotentClaim(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=8 WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	tracer := &roundTripTracer{}
	cfg := f.s.pool.Config()
	cfg.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	store := &Store{pool: pool, functionAdmission: true}
	g, err := NewGateway(ctx, GatewayConfig{Store: store, ID: "function-roundtrips", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.AcquireGrant(ctx, f.grant(t, ctx), f.app); err != nil {
		t.Fatal(err)
	}
	token := f.grant(t, ctx)
	tracer.start()
	lease, err := g.AcquireGrant(ctx, token, f.app)
	trips, statements := tracer.stop()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("function warm admission: %d round trips, %d statements", trips, statements)
	if trips > 1 {
		t.Fatal("function admission used too many round trips", trips)
	}
	if _, err := f.b.AcquireGrant(ctx, token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatal("grant reused across gateway", err)
	}
	token = f.grant(t, ctx)
	claim, err := f.a.grantClaim(ctx, token, f.app)
	if err != nil {
		t.Fatal(err)
	}
	claim.queueUntil = time.Now().Add(time.Minute)
	rec, _, err := f.a.cachedServingApp(ctx, f.org, f.app)
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, claim)
	if err != nil || second.SessionID != first.SessionID {
		t.Fatal("idempotent repeat", first, second, err)
	}
	other := *claim
	other.requestID = "another-request"
	if _, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, &other); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatal("another request recovered grant", err)
	}
	var count, held int
	if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM app_sessions WHERE session_id IN ($1,$2)`, first.SessionID, lease.SessionID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if err := f.s.pool.QueryRow(ctx, `SELECT held FROM app_replicas WHERE replica_id=$1`, f.replica).Scan(&held); err != nil {
		t.Fatal(err)
	}
	if count != 2 || held != 3 {
		t.Fatal("duplicate or missing hold", count, held)
	}
	if err := f.s.Migrate(ctx, "../../../infra/migrations/0097_function_admission.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0109_admit_v2_realtime_grants.sql"); err != nil {
		t.Fatal("migration not replayable", err)
	}
}

func TestPgFunctionAdmissionQuotaContentionAndRollback(t *testing.T) {
	for _, mode := range []string{"go", "function", "mixed"} {
		t.Run(mode, func(t *testing.T) {
			f := functionFixture(t)
			ctx := t.Context()
			if mode == "mixed" {
				copy := *f.s
				copy.functionAdmission = false
				f.b.cfg.Store = &copy
			} else {
				f.s.SetAdmissionMode(mode)
			}
			if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=8 WHERE replica_id=$1`, f.replica); err != nil {
				t.Fatal(err)
			}
			if err := f.s.SetOrgSessionLimit(ctx, f.org, "", 2); err != nil {
				t.Fatal(err)
			}
			const n = 12
			grants := make([]string, n)
			for i := range grants {
				grants[i] = f.grant(t, ctx)
			}
			var wg sync.WaitGroup
			outcomes := make(chan error, n)
			for i := range grants {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					call, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
					defer cancel()
					g := f.a
					if i%2 == 1 {
						g = f.b
					}
					_, err := g.AcquireGrant(call, grants[i], f.app)
					outcomes <- err
				}(i)
			}
			wg.Wait()
			close(outcomes)
			ok := 0
			for err := range outcomes {
				if err == nil {
					ok++
				}
			}
			var held, live int
			if err := f.s.pool.QueryRow(ctx, `SELECT held FROM app_replicas WHERE replica_id=$1`, f.replica).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM app_sessions WHERE tenant_id=$1 AND state<>'ended'`, f.org).Scan(&live); err != nil {
				t.Fatal(err)
			}
			if ok != 2 || held != 2 || live != 2 {
				t.Fatal("quota over-admission or leaked hold", ok, held, live)
			}
		})
	}
	// Force the final grant-consume check to fail after the slot/session writes. The SQL
	// function must roll those speculative writes back, even though its result is a refusal.
	f := functionFixture(t)
	ctx := t.Context()
	if _, err := f.s.pool.Exec(ctx, `CREATE FUNCTION refuse_claim() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$; CREATE TRIGGER refuse_claim BEFORE UPDATE OF session_id ON app_session_grants FOR EACH ROW EXECUTE FUNCTION refuse_claim()`); err != nil {
		t.Fatal(err)
	}
	token := f.grant(t, ctx)
	if _, err := f.a.AcquireGrant(ctx, token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
		t.Fatal("post-write check did not refuse", err)
	}
	var holds, count int
	if err := f.s.pool.QueryRow(ctx, `SELECT held FROM app_replicas WHERE replica_id=$1`, f.replica).Scan(&holds); err != nil {
		t.Fatal(err)
	}
	if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM app_sessions`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if holds != 0 || count != 0 {
		t.Fatal("failed check committed speculative writes", holds, count)
	}
}

func TestPgFunctionAdmissionTimeoutsAndPolicyRefusals(t *testing.T) {
	for _, mode := range []string{"go", "function"} {
		t.Run(mode, func(t *testing.T) {
			f := functionFixture(t)
			ctx := t.Context()
			f.s.SetAdmissionMode(mode)
			f.s.SetAdmissionTimeouts(AdmissionTimeouts{Lock: 100 * time.Millisecond, Statement: 250 * time.Millisecond})
			token := f.grant(t, ctx)
			held, err := f.s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = held.Exec(ctx, `SELECT 1 FROM app_members WHERE member_id=$1 FOR UPDATE`, f.a.member.ID); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			_, err = f.a.AcquireGrant(ctx, token, f.app)
			if !errors.Is(err, appcontrol.ErrOverloaded) || time.Since(started) > time.Second {
				t.Fatal("unbounded lock stall", err, time.Since(started))
			}
			_ = held.Rollback(ctx)
			// A sleeping trigger proves statement_timeout applies to the running function query.
			if _, err = f.s.pool.Exec(ctx, `CREATE FUNCTION stall_insert() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN PERFORM pg_sleep(1); RETURN NEW; END $$; CREATE TRIGGER stall_insert BEFORE INSERT ON app_sessions FOR EACH ROW EXECUTE FUNCTION stall_insert()`); err != nil {
				t.Fatal(err)
			}
			started = time.Now()
			_, err = f.a.AcquireGrant(ctx, token, f.app)
			if !errors.Is(err, appcontrol.ErrOverloaded) || time.Since(started) > time.Second {
				t.Fatal("statement timeout not enforced", err, time.Since(started))
			}
			if _, err = f.s.pool.Exec(ctx, `DROP TRIGGER stall_insert ON app_sessions`); err != nil {
				t.Fatal(err)
			}
			var setting string
			if err = f.s.pool.QueryRow(ctx, `SHOW statement_timeout`).Scan(&setting); err != nil || setting != "0" {
				t.Fatal("timeout leaked", setting, err)
			}
			for _, state := range []string{"paused", "suspended"} {
				if _, err = f.s.pool.Exec(ctx, `UPDATE app_org_revision_state SET admission_mode=$1 WHERE org_id=$2 AND app=$3`, state, f.org, f.app); err != nil {
					t.Fatal(err)
				}
				_, err = f.a.AcquireGrant(ctx, token, f.app)
				if err == nil || !strings.Contains(err.Error(), state[:5]) {
					t.Fatal("policy ignored", state, err)
				}
			}
		})
	}
}

func TestPgFunctionAdmissionFairnessAndRevocation(t *testing.T) {
	for _, mode := range []string{"go", "function"} {
		t.Run(mode, func(t *testing.T) {
			f := functionFixture(t)
			ctx := t.Context()
			f.s.SetAdmissionMode(mode)
			// Use the directory calls directly so the two waiters can be deterministically ordered.
			occupied, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app)
			if err != nil {
				t.Fatal(err)
			}
			rec, _, err := f.a.cachedServingApp(ctx, f.org, f.app)
			if err != nil {
				t.Fatal(err)
			}
			old, err := f.a.grantClaim(ctx, f.grant(t, ctx), f.app)
			if err != nil {
				t.Fatal(err)
			}
			old.queueUntil = time.Now().Add(time.Minute)
			if _, err = f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, old); !errors.Is(err, ErrNoCapacity) {
				t.Fatal("capacity did not queue", err)
			}
			if err = f.a.Release(ctx, occupied, "client_disconnected", false); err != nil {
				t.Fatal(err)
			}
			// No payload touched the old slot: restore a ready reuse fixture after failed setup.
			if _, err = f.s.pool.Exec(ctx, `UPDATE app_replicas SET state='ready',held=0 WHERE replica_id=$1`, f.replica); err != nil {
				t.Fatal(err)
			}
			newer, err := f.b.grantClaim(ctx, f.grant(t, ctx), f.app)
			if err != nil {
				t.Fatal(err)
			}
			newer.queueUntil = time.Now().Add(time.Minute)
			if _, err = f.s.admit(ctx, f.b.member, f.org, f.app, rec.SpecSHA256, true, newer); !errors.Is(err, ErrNoCapacity) {
				t.Fatal("overtook older waiter", err)
			}
			admitted, err := f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, old)
			if err != nil {
				t.Fatal("oldest waiter not admitted", err)
			}
			if admitted.SessionID == "" {
				t.Fatal("missing admitted ID")
			}
			// Issuer revocation is checked even when the grant was resolved before revocation.
			if _, err = f.s.pool.Exec(ctx, `UPDATE app_org_service_keys SET revoked_at=clock_timestamp() WHERE key_id=(SELECT issuer_id FROM app_session_grants WHERE token_hash=$1)`, newer.hash); err != nil {
				t.Fatal(err)
			}
			if _, err = f.s.admit(ctx, f.b.member, f.org, f.app, rec.SpecSHA256, true, newer); !errors.Is(err, appcontrol.ErrSessionGrant) {
				t.Fatal("revoked issuer used", err)
			}
		})
	}
}

func TestPgFunctionAdmissionInjectedLatencyComparison(t *testing.T) {
	f := newHarnessFixture(t, t.Context(), 1, 256)
	ctx := t.Context()
	if err := f.admin.Migrate(ctx, "../../../infra/migrations/0097_function_admission.sql", "../../../infra/migrations/0108_realtime_grants.sql", "../../../infra/migrations/0109_admit_v2_realtime_grants.sql"); err != nil {
		t.Fatal(err)
	}
	proxy := newDelayProxy(t, f.pgTarget(), 650*time.Microsecond)
	goStore := f.processStore(t, ctx, 10, proxy)
	sqlStore := f.processStore(t, ctx, 10, proxy)
	sqlStore.SetAdmissionMode("function")
	goGW := f.gateway(t, ctx, goStore, "compare-go", time.Hour)
	sqlGW := f.gateway(t, ctx, sqlStore, "compare-function", time.Hour)
	measured := measureRTT(ctx, t, goStore)
	for _, g := range []*Gateway{goGW, sqlGW} {
		token, err := f.grant(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = g.AcquireGrant(ctx, token, f.app); err != nil {
			t.Fatal(err)
		}
	}
	var goTimes, sqlTimes latencies
	for range 50 {
		for i, g := range []*Gateway{goGW, sqlGW} {
			token, err := f.grant(ctx)
			if err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if _, err = g.AcquireGrant(ctx, token, f.app); err != nil {
				t.Fatal(err)
			}
			if i == 0 {
				goTimes.add(time.Since(start))
			} else {
				sqlTimes.add(time.Since(start))
			}
		}
	}
	a, b := goTimes.summary(), sqlTimes.summary()
	snapshot, err := f.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.OverCapacity != 0 || snapshot.HeldMismatch != 0 || snapshot.GrantsReused != 0 {
		t.Fatal("comparison violated invariants", snapshot)
	}
	t.Logf("injected-latency comparison (local CPU, c=1, 50 each): RTT=%+v Go=%+v function=%+v", measured, a, b)
	// Do not turn a noisy laptop percentile into a hosted gate; round-trip tests enforce
	// the structural improvement and this log preserves the actual latency observations.
}

func TestPgFunctionAdmissionWarmGrantValidationAndQueueLimit(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	if _, err := f.a.AcquireGrant(ctx, f.grant(t, ctx), f.app); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"not-a-grant", "sg_" + strings.Repeat("0", 64)} {
		if _, err := f.a.AcquireGrant(ctx, token, f.app); !errors.Is(err, appcontrol.ErrSessionGrant) {
			t.Fatal("warm cache bypassed grant validation", err)
		}
	}
	maxQueued := 1
	if err := f.s.UpdateOrgAdmissionLimits(ctx, f.org, f.app, nil, nil, &maxQueued); err != nil {
		t.Fatal(err)
	}
	rec, _, err := f.a.cachedServingApp(ctx, f.org, f.app)
	if err != nil {
		t.Fatal(err)
	}
	first, err := f.a.grantClaim(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	first.queueUntil = time.Now().Add(time.Minute)
	if _, err = f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, first); !errors.Is(err, ErrNoCapacity) {
		t.Fatal(err)
	}
	second, err := f.b.grantClaim(ctx, f.grant(t, ctx), f.app)
	if err != nil {
		t.Fatal(err)
	}
	second.queueUntil = time.Now().Add(time.Minute)
	if _, err = f.s.admit(ctx, f.b.member, f.org, f.app, rec.SpecSHA256, true, second); !errors.Is(err, appcontrol.ErrQueueFull) {
		t.Fatal("queue cap bypassed", err)
	}
	// An existing waiter can refresh even at the queue cap.
	if _, err = f.s.admit(ctx, f.a.member, f.org, f.app, rec.SpecSHA256, true, first); !errors.Is(err, ErrNoCapacity) {
		t.Fatal("existing waiter lost its place", err)
	}
	stale := f.a.member
	stale.Epoch++
	if _, err = f.s.admit(ctx, stale, f.org, f.app, rec.SpecSHA256, true, first); !errors.Is(err, ErrFenced) {
		t.Fatal("stale gateway admitted", err)
	}
}

func TestPgFunctionAdmissionUsefulOutputCarriesAttemptTimings(t *testing.T) {
	f := functionFixture(t)
	ctx := t.Context()
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: f.a, Authenticator: f.a, GrantAuthority: f.a, ServerTiming: true})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	defer proxy.Close(ctx)
	token := f.grant(t, ctx)
	c, response, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + token}}})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	timing := response.Header.Get("Server-Timing")
	for _, stage := range []string{"sema-admission;dur=", "sema-admission_db;dur=", "sema-admission_attempt_max;dur=", "sema-admission_prefix;dur=", "sema-admission_pick;dur=", "sema-admission_writes;dur="} {
		if !strings.Contains(timing, stage) {
			t.Fatal("missing directory measurement", stage, timing)
		}
	}
	if err = c.Write(ctx, websocket.MessageText, []byte("useful echo")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := c.Read(ctx); err != nil || string(data) != "useful echo" {
		t.Fatal("useful output failed", string(data), err)
	}
}
