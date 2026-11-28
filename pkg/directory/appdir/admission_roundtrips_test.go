package appdir

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// roundTripTracer counts client→server round trips: each statement sent on its own (BEGIN and
// COMMIT included) and each pipelined batch as one.
type roundTripTracer struct {
	mu         sync.Mutex
	counting   bool
	statements int
	batches    int
	queued     int
}

func (r *roundTripTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counting {
		r.statements++
	}
	return ctx
}

func (r *roundTripTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roundTripTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.counting {
		r.batches++
		r.queued += data.Batch.Len()
	}
	return ctx
}

func (r *roundTripTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (r *roundTripTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (r *roundTripTracer) start() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counting, r.statements, r.batches, r.queued = true, 0, 0, 0
}

func (r *roundTripTracer) stop() (roundTrips, statements int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.counting = false
	return r.statements + r.batches, r.statements + r.queued
}

// Plan 24 A4: a granted session's admission on a warm gateway is a handful of round trips to
// the directory, not one per statement. Every statement still runs, in the same order.
func TestPgGrantAdmissionRoundTrips(t *testing.T) {
	ctx := t.Context()
	f := newWebRTCFixture(t, ctx, "websocket", nil)
	if _, err := f.s.pool.Exec(ctx, `UPDATE app_replicas SET capacity=8 WHERE replica_id=$1`, f.replica); err != nil {
		t.Fatal(err)
	}
	tracer := &roundTripTracer{}
	config := f.s.pool.Config()
	config.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	g, err := NewGateway(ctx, GatewayConfig{Store: &Store{pool: pool}, ID: "roundtrip-gw", TTL: time.Minute, SessionGrants: true})
	if err != nil {
		t.Fatal(err)
	}
	// The first admission warms the gateway: prepared statements and the serving spec.
	if _, err := g.AcquireGrant(ctx, f.grant(t, ctx), f.app); err != nil {
		t.Fatal(err)
	}
	grant := f.grant(t, ctx)
	tracer.start()
	lease, err := g.AcquireGrant(ctx, grant, f.app)
	roundTrips, statements := tracer.stop()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("warm granted admission: %d round trips carrying %d statements", roundTrips, statements)
	if roundTrips > maxGrantAdmissionRoundTrips {
		t.Fatalf("warm granted admission took %d round trips, want at most %d", roundTrips, maxGrantAdmissionRoundTrips)
	}
	var state string
	if err := f.s.pool.QueryRow(ctx, `SELECT state FROM app_sessions WHERE session_id=$1`, lease.SessionID).Scan(&state); err != nil || state != "admitted" {
		t.Fatalf("admitted session row: %q %v", state, err)
	}
	var redeemed string
	if err := f.s.pool.QueryRow(ctx, `SELECT COALESCE(session_id,'') FROM app_session_grants WHERE token_hash=$1`, hashKey(grant)).Scan(&redeemed); err != nil || redeemed != lease.SessionID {
		t.Fatalf("grant not consumed by the session: %q %v", redeemed, err)
	}
	var waiters int
	if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM app_waiters`).Scan(&waiters); err != nil || waiters != 0 {
		t.Fatalf("an admitted grant left %d waiters: %v", waiters, err)
	}
}

// maxGrantAdmissionRoundTrips: grant lookup, BEGIN, the pre-pick batch, the replica pick, the
// post-pick batch, COMMIT.
const maxGrantAdmissionRoundTrips = 6
