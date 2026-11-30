package appdir

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestAdmissionBreakerOpensHalfOpensAndCloses(t *testing.T) {
	now := time.Unix(1000, 0)
	b := newAdmissionBreaker()
	b.now = func() time.Time { return now }
	failure := fmt.Errorf("%w: %w: %w", appcontrol.ErrOverloaded, errAdmissionTimedOut, errAdmissionSlowDatabase)
	ctx := context.Background()

	for i := range breakerThreshold - 1 {
		if ok, _ := b.allow(); !ok {
			t.Fatalf("refused after %d failures", i)
		}
		b.record(ctx, failure)
	}
	b.record(ctx, ErrNoCapacity) // an answer resets the count
	for range breakerThreshold {
		if ok, _ := b.allow(); !ok {
			t.Fatal("refused before the threshold")
		}
		b.record(ctx, failure)
	}
	ok, retryAt := b.allow()
	if ok || !retryAt.Equal(now.Add(breakerCooldown)) || !b.isOpen() {
		t.Fatalf("open breaker allowed a call: %v %v", ok, retryAt)
	}
	now = now.Add(breakerCooldown)
	if ok, _ := b.allow(); !ok {
		t.Fatal("no probe after the cooldown")
	}
	if ok, _ := b.allow(); ok {
		t.Fatal("a second call went through while the probe was out")
	}
	b.record(ctx, failure) // the probe failed: open again
	if ok, _ := b.allow(); ok || b.opened != 2 {
		t.Fatalf("failed probe did not reopen: opened %d", b.opened)
	}
	now = now.Add(breakerCooldown)
	if ok, _ := b.allow(); !ok {
		t.Fatal("no second probe")
	}
	b.record(ctx, nil)
	// A cancelled request neither opens nor closes the breaker.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	for range breakerThreshold + 1 {
		b.allow()
		b.record(gone, failure)
	}
	if b.isOpen() {
		t.Fatal("cancelled requests opened the breaker")
	}
	for range 3 {
		if ok, _ := b.allow(); !ok {
			t.Fatal("closed breaker refused")
		}
		b.record(ctx, nil)
	}
}

func TestDatabaseFailureSeparatesOutagesFromAnswers(t *testing.T) {
	for _, err := range []error{
		fmt.Errorf("%w: %w: %w", appcontrol.ErrOverloaded, errAdmissionTimedOut, errAdmissionSlowDatabase),
		&pgconn.PgError{Code: "08006"},
		&pgconn.PgError{Code: "57P01"},
		&pgconn.PgError{Code: "53300"},
	} {
		if !databaseFailure(err) {
			t.Errorf("%v not counted", err)
		}
	}
	for _, err := range []error{nil, fmt.Errorf("%w: %w: %w", appcontrol.ErrOverloaded, errAdmissionTimedOut, errAdmissionLockWait), context.DeadlineExceeded, ErrNoCapacity, appcontrol.ErrSessionQuota, ErrFenced, context.Canceled, &pgconn.PgError{Code: "23505"}, errors.New("other")} {
		if databaseFailure(err) {
			t.Errorf("%v counted as an outage", err)
		}
	}
}

func TestPgAdmissionBreakerRecoversAfterStatementStall(t *testing.T) {
	ctx := t.Context()
	fixture := newHarnessFixture(t, ctx, 1, 1)
	store := fixture.processStore(t, ctx, 10, nil)
	store.SetAdmissionTimeouts(AdmissionTimeouts{Statement: 150 * time.Millisecond})
	gateway := fixture.gateway(t, ctx, store, "breaker-stall", time.Minute)
	now := time.Now()
	gateway.breaker.now = func() time.Time { return now }

	// Stall only the replica update in this test's disposable schema. A statement timeout
	// contributes to the breaker, while the dedicated lock-stall test covers a hot row.
	if _, err := fixture.admin.pool.Exec(ctx, `
CREATE FUNCTION plan28_stall() RETURNS trigger LANGUAGE plpgsql AS $stall$
BEGIN
    PERFORM pg_sleep(1);
    RETURN NEW;
END;
$stall$;
CREATE TRIGGER plan28_stall BEFORE UPDATE OF held ON app_replicas
FOR EACH ROW EXECUTE FUNCTION plan28_stall()
`); err != nil {
		t.Fatal(err)
	}
	for i := range breakerThreshold {
		token, err := fixture.grant(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = gateway.AcquireGrant(ctx, token, fixture.app)
		if !errors.Is(err, appcontrol.ErrOverloaded) || !errors.Is(err, errAdmissionSlowDatabase) {
			t.Fatalf("admission %d: got %v, want typed database timeout", i, err)
		}
	}
	if !gateway.breaker.isOpen() {
		t.Fatal("database timeouts did not open the breaker")
	}
	if _, err := fixture.admin.pool.Exec(ctx, "DROP TRIGGER plan28_stall ON app_replicas"); err != nil {
		t.Fatal(err)
	}
	token, err := fixture.grant(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = gateway.AcquireGrant(ctx, token, fixture.app); !errors.Is(err, appcontrol.ErrOverloaded) ||
		errors.Is(err, errAdmissionTimedOut) {
		t.Fatalf("admission while open: got %v, want a breaker refusal after database recovery", err)
	}
	now = now.Add(breakerCooldown)
	for range 2 {
		lease, err := gateway.AcquireGrant(ctx, token, fixture.app)
		if err != nil {
			t.Fatalf("admission after cooldown: %v", err)
		}
		if err := gateway.Release(ctx, lease, "closed", false); err != nil {
			t.Fatal(err)
		}
		token, err = fixture.grant(ctx)
		if err != nil {
			t.Fatal(err)
		}
	}
	_, held, _ := replicaRow(t, fixture.admin, fixture.replicas[0])
	if gateway.breaker.isOpen() || held != 0 {
		t.Fatalf("after recovery: breaker open=%t, held=%d", gateway.breaker.isOpen(), held)
	}
	writeResult(t, "admission-breaker-recovery", map[string]any{
		"statement_timeouts": breakerThreshold, "breaker_refusals": 1,
		"recovered_admissions": 2, "final_held": held,
	})
}
