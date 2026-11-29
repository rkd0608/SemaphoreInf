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
