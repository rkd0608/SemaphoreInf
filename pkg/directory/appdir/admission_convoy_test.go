package appdir

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Plan 25 D0: a replica row locked by a concurrent admitter is busy, not full. Admission waits
// for it briefly and is admitted, instead of queueing a waiter behind a 100 ms poll.
func TestPgLockedReplicaIsBusyNotFull(t *testing.T) {
	ctx := t.Context()
	f := newHarnessFixture(t, ctx, 1, 2)
	g := f.gateway(t, ctx, f.processStore(t, ctx, 10, nil), "convoy-gw", time.Minute)
	// Record every waiter ever inserted, even one deleted again before the test looks.
	if _, err := f.admin.pool.Exec(ctx, `
CREATE TABLE waiter_inserts (waiter_id TEXT);
CREATE FUNCTION log_waiter_insert() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN INSERT INTO waiter_inserts VALUES (NEW.waiter_id); RETURN NEW; END $$;
CREATE TRIGGER log_waiter_insert AFTER INSERT ON app_waiters FOR EACH ROW EXECUTE FUNCTION log_waiter_insert();`); err != nil {
		t.Fatal(err)
	}

	// Another transaction holds the only replica row, as an admitter between pick and commit.
	holder, err := f.admin.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, `SELECT 1 FROM app_replicas WHERE replica_id=$1 FOR UPDATE`, f.replicas[0]); err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		_ = holder.Rollback(context.WithoutCancel(ctx))
	}()

	token, err := f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	call, cancel := context.WithTimeout(appcontrol.WithMaxWait(ctx, 2*time.Second), 3*time.Second)
	defer cancel()
	began := time.Now()
	lease, err := g.AcquireGrant(call, token, f.app)
	if err != nil {
		t.Fatalf("admission while the replica row was only locked: %v", err)
	}
	if took := time.Since(began); took > 500*time.Millisecond {
		t.Fatalf("admission took %v: it queued instead of waiting for the lock", took)
	}
	var waiters int
	if err := f.admin.pool.QueryRow(ctx, `SELECT count(*) FROM waiter_inserts`).Scan(&waiters); err != nil || waiters != 0 {
		t.Fatalf("a busy (not full) replica queued %d waiter rows: %v", waiters, err)
	}
	if err := g.Release(ctx, lease, "closed", false); err != nil {
		t.Fatal(err)
	}
}

// Plan 25 D0: a new arrival waits behind older waiters only while capacity is scarce.
func TestPgFirstComeFirstServedOnlyWhenScarce(t *testing.T) {
	ctx := t.Context()
	f := newHarnessFixture(t, ctx, 1, 2)
	g := f.gateway(t, ctx, f.processStore(t, ctx, 10, nil), "fifo-gw", time.Minute)

	// One older grant is already waiting in line.
	older, err := f.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.admin.pool.Exec(ctx, `
INSERT INTO app_waiters (waiter_id,app,gateway_id,expires_at,grant_hash,reason)
VALUES ('w_older',$1,'fifo-gw',clock_timestamp()+interval '1 minute',$2,'capacity')`, f.app, hashKey(older)); err != nil {
		t.Fatal(err)
	}
	admit := func() error {
		token, err := f.grant(ctx)
		if err != nil {
			t.Fatal(err)
		}
		call, cancel := context.WithTimeout(appcontrol.WithMaxWait(ctx, 300*time.Millisecond), time.Second)
		defer cancel()
		lease, err := g.AcquireGrant(call, token, f.app)
		if err == nil {
			_ = g.Release(ctx, lease, "closed", false)
		}
		return err
	}

	// Two free slots, one waiter ahead: serving the newcomer still leaves the waiter a slot.
	if err := admit(); err != nil {
		t.Fatalf("2 free slots and 1 waiter ahead, newcomer refused: %v", err)
	}
	// One free slot, one waiter ahead: the slot is the waiter's.
	if _, err := f.admin.pool.Exec(ctx, `UPDATE app_replicas SET capacity=1 WHERE app=$1`, f.app); err != nil {
		t.Fatal(err)
	}
	var refusal *appcontrol.CapacityRefusal
	if err := admit(); !errors.As(err, &refusal) {
		t.Fatalf("1 free slot and 1 waiter ahead, newcomer was not kept in line: %v", err)
	}
}
