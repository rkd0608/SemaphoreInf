package directory

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/checkpoint"
)

func checkpointLedger(t *testing.T) (*PgLedger, checkpoint.Owner, checkpoint.Record) {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG required")
	}
	ctx := context.Background()
	pool, l, cleanup := newTestPg(t, ctx, dsn)
	t.Cleanup(cleanup)
	p := l.(*PgLedger)
	if _, err := pool.Exec(ctx, sessionFixtureSQL, "checkpoint-session"); err != nil {
		t.Fatal(err)
	}
	e, err := p.TryBump(ctx, "checkpoint-session", 0, ReasonSessionCreate, "agent", "runner", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	o := checkpoint.Owner{TenantID: "test-tenant", SessionID: e.SessionID, AgentID: e.OwnerAgent, RunnerID: e.OwnerRunner, LeaseEpoch: e.Epoch}
	id := strings.Repeat("a", 32)
	r := checkpoint.Record{ID: id, Scope: checkpoint.Scope{TenantID: o.TenantID, SessionID: o.SessionID, Pins: checkpoint.Pins{ModelRevision: "test-model@rev0", EngineRevision: "fake@1", ProfileRevision: "profile@1", SchemaVersion: 1}, LeaseEpoch: 1, StateEpoch: 1, SourceSeq: 7}, BlobKey: "checkpoints/" + id + "/state", ManifestKey: "checkpoints/" + id + "/manifest", BlobSHA256: strings.Repeat("b", 64), ManifestSHA256: strings.Repeat("c", 64), BlobSize: 100, ManifestSize: 100, KeyID: "test-key", WrappedKey: []byte("wrapped")}
	return p, o, r
}

func TestPgCheckpointPublicationAndOwnership(t *testing.T) {
	ctx := context.Background()
	p, o, r := checkpointLedger(t)
	if err := p.PublishCheckpoint(ctx, o, r); err != nil {
		t.Fatal(err)
	}
	if err := p.PublishCheckpoint(ctx, o, r); !errors.Is(err, checkpoint.ErrStale) {
		t.Fatal(err)
	}
	r.Scope.StateEpoch++
	r.Scope.SourceSeq--
	if err := p.PublishCheckpoint(ctx, o, r); !errors.Is(err, checkpoint.ErrStale) {
		t.Fatal(err)
	}
	r.Scope.SourceSeq += 2
	if err := p.PublishCheckpoint(ctx, o, r); err != nil {
		t.Fatal(err)
	}
	records, err := p.LatestCheckpoints(ctx, o, 2)
	if err != nil || len(records) != 2 || records[0].Scope.StateEpoch != 2 {
		t.Fatal(records, err)
	}
	if _, err := p.TryBump(ctx, o.SessionID, 1, ReasonReassign, "agent-b", "runner-b", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckCheckpointOwner(ctx, o); !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal(err)
	}
	r.Scope.StateEpoch++
	if err := p.PublishCheckpoint(ctx, o, r); !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal(err)
	}
	if _, err := p.LatestCheckpoints(ctx, o, 2); !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal(err)
	}
	o.LeaseEpoch = 2
	o.AgentID = "agent-b"
	o.RunnerID = "runner-b"
	records, err = p.LatestCheckpoints(ctx, o, 2)
	if err != nil || len(records) != 2 || records[0].Scope.LeaseEpoch != 1 {
		t.Fatal(records, err)
	}
	r.Scope.LeaseEpoch = 2
	if err := p.PublishCheckpoint(ctx, o, r); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `UPDATE sessions SET model_revision='changed' WHERE id=$1`, o.SessionID); err != nil {
		t.Fatal(err)
	}
	if _, err := p.LatestCheckpoints(ctx, o, 2); !errors.Is(err, checkpoint.ErrIncompatible) {
		t.Fatal("restored stale model revision", err)
	}
}

func TestPgCheckpointRejectionsAndRollback(t *testing.T) {
	ctx := context.Background()
	p, o, r := checkpointLedger(t)
	for _, mutate := range []func(*checkpoint.Owner){
		func(o *checkpoint.Owner) { o.TenantID = "foreign" }, func(o *checkpoint.Owner) { o.SessionID = "missing" },
		func(o *checkpoint.Owner) { o.AgentID = "foreign" }, func(o *checkpoint.Owner) { o.RunnerID = "foreign" }, func(o *checkpoint.Owner) { o.LeaseEpoch = 2 },
	} {
		bad := o
		mutate(&bad)
		if err := p.CheckCheckpointOwner(ctx, bad); !errors.Is(err, checkpoint.ErrFenced) {
			t.Fatal(err)
		}
	}
	if err := p.CheckCheckpointOwner(ctx, checkpoint.Owner{}); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	if err := p.PublishCheckpoint(ctx, o, checkpoint.Record{}); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	if _, err := p.LatestCheckpoints(ctx, o, 3); !errors.Is(err, checkpoint.ErrInvalid) {
		t.Fatal(err)
	}
	bad := r
	bad.Scope.Pins.ModelRevision = "changed"
	if err := p.PublishCheckpoint(ctx, o, bad); !errors.Is(err, checkpoint.ErrIncompatible) {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `ALTER TABLE session_checkpoints ADD CONSTRAINT checkpoint_fault CHECK (source_seq <> 7)`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = p.pool.Exec(ctx, `ALTER TABLE session_checkpoints DROP CONSTRAINT IF EXISTS checkpoint_fault`)
	}()
	if err := p.PublishCheckpoint(ctx, o, r); err == nil {
		t.Fatal("injected write succeeded")
	}
	records, err := p.LatestCheckpoints(ctx, o, 2)
	if err != nil || len(records) != 0 {
		t.Fatal("failed publication became visible", err)
	}
	if _, err := p.pool.Exec(ctx, `ALTER TABLE session_checkpoints DROP CONSTRAINT checkpoint_fault`); err != nil {
		t.Fatal(err)
	}
	if err := p.PublishCheckpoint(ctx, o, r); err != nil {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `UPDATE session_checkpoints SET record='"corrupt"'::jsonb`); err != nil {
		t.Fatal(err)
	}
	if _, err := p.LatestCheckpoints(ctx, o, 2); err == nil {
		t.Fatal("malformed index accepted")
	}
	for _, status := range []string{"DRAINING", "CLOSED", "LOST", "EXPIRED", "RESERVED"} {
		if _, err := p.pool.Exec(ctx, `UPDATE sessions SET status=$1 WHERE id=$2`, status, o.SessionID); err != nil {
			t.Fatal(err)
		}
		if err := p.CheckCheckpointOwner(ctx, o); !errors.Is(err, checkpoint.ErrFenced) {
			t.Fatal(status, err)
		}
	}
	if _, err := p.pool.Exec(ctx, `UPDATE sessions SET status='ACTIVE'; UPDATE session_epochs SET expires_at=clock_timestamp()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckCheckpointOwner(ctx, o); !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal(err)
	}
	if _, err := p.pool.Exec(ctx, `DELETE FROM session_epochs`); err != nil {
		t.Fatal(err)
	}
	if err := p.CheckCheckpointOwner(ctx, o); !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal(err)
	}
}

func TestPgCheckpointSerializesWithOwnershipBump(t *testing.T) {
	ctx := context.Background()
	p, o, r := checkpointLedger(t)
	// Holding the session row lets the newer lease commit before the old publisher
	// can validate. This is the race an object-store latest-pointer cannot fence.
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `SELECT id FROM sessions WHERE id=$1 FOR UPDATE`, o.SessionID); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(1)
	result := make(chan error, 1)
	go func() { defer wg.Done(); result <- p.PublishCheckpoint(ctx, o, r) }()
	if _, err := tx.Exec(ctx, `INSERT INTO session_epochs SELECT session_id,2,'new-agent','new-runner','recover',clock_timestamp(),clock_timestamp()+interval '10 seconds' FROM session_epochs WHERE session_id=$1 AND lease_epoch=1`, o.SessionID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := <-result; !errors.Is(err, checkpoint.ErrFenced) {
		t.Fatal("old publisher won after ownership commit", err)
	}
	var count int
	if err := p.pool.QueryRow(ctx, `SELECT count(*) FROM session_checkpoints`).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
