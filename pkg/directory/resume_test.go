package directory

import (
	"context"
	"errors"
	"math"
	"reflect"
	"sync"
	"testing"
	"time"
)

func TestPgManagedResumeCASAndCapacity(t *testing.T) {
	ctx := context.Background()
	p := activationLedger(t)
	now := time.Now()
	req := activationRequest("resume")
	if _, err := p.Activate(ctx, 0, req, activationProfiles(true), now); err != nil {
		t.Fatal(err)
	}
	if err := p.MarkActive(ctx, "resume", "tenant", req.OwnerRunner, 1, now); err != nil {
		t.Fatal(err)
	}
	before, err := p.Fleet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 12)
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := p.ResumeManaged(ctx, "tenant", "resume", 1, req.OwnerAgent, req.OwnerRunner, now)
			results <- err
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrStaleEpoch) {
			t.Fatal(err)
		}
	}
	if winners != 1 {
		t.Fatal("CAS winners", winners)
	}
	after, err := p.Fleet(ctx)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Fatal("resume changed capacity", after, err)
	}
	state, err := p.ManagedSession(ctx, "tenant", "resume")
	if err != nil || state.Status != "RECOVERING" || state.Intent.Receipt.Epoch.Epoch != 2 {
		t.Fatal(state, err)
	}
	if err = p.Release(ctx, "resume", "tenant", req.OwnerRunner, 1, true, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal("stale release", err)
	}
	if err = p.MarkActive(ctx, "resume", "tenant", req.OwnerRunner, 1, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal("stale ready", err)
	}
	if err = p.MarkActive(ctx, "resume", "tenant", req.OwnerRunner, 2, now); err != nil {
		t.Fatal(err)
	}
	if _, err = p.TryBump(ctx, "resume", 2, ReasonClientResume, req.OwnerAgent, req.OwnerRunner, now); !errors.Is(err, ErrManagedActivation) {
		t.Fatal(err)
	}
	if err = p.RequestClose(ctx, "tenant", "resume"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResumeManaged(ctx, "tenant", "resume", 2, req.OwnerAgent, req.OwnerRunner, now); !errors.Is(err, ErrNotOwner) {
		t.Fatal("closing session resumed", err)
	}
	if err = p.Release(ctx, "resume", "tenant", req.OwnerRunner, 2, true, now); err != nil {
		t.Fatal(err)
	}
}

func TestPgManagedResumeRejectionsAndRollback(t *testing.T) {
	ctx := context.Background()
	p := activationLedger(t)
	now := time.Now()
	req := activationRequest("resume-errors")
	if _, err := p.Activate(ctx, 0, req, activationProfiles(false), now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		tenant, id    string
		epoch         uint64
		agent, runner string
		at            time.Time
	}{
		{"tenant", "resume-errors", 0, "agent", req.OwnerRunner, now},
		{"tenant", "resume-errors", math.MaxInt64, "agent", req.OwnerRunner, now},
		{"tenant", "resume-errors", 1, "agent", req.OwnerRunner, time.Time{}},
		{"other", "resume-errors", 1, "agent", req.OwnerRunner, now},
		{"tenant", "missing", 1, "agent", req.OwnerRunner, now},
		{"tenant", "resume-errors", 2, "agent", req.OwnerRunner, now},
		{"tenant", "resume-errors", 1, "agent", req.OwnerRunner, now}, // not ready yet
	} {
		if _, err := p.ResumeManaged(ctx, tc.tenant, tc.id, tc.epoch, tc.agent, tc.runner, tc.at); err == nil {
			t.Fatal("invalid resume accepted", tc)
		}
	}
	if err := p.MarkActive(ctx, "resume-errors", "tenant", req.OwnerRunner, 1, now); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		agent, runner string
		at            time.Time
	}{{"wrong", req.OwnerRunner, now}, {"agent", "wrong", now}, {"agent", req.OwnerRunner, now.Add(time.Hour)}} {
		if _, err := p.ResumeManaged(ctx, "tenant", "resume-errors", 1, tc.agent, tc.runner, tc.at); err == nil {
			t.Fatal("wrong owner/expired resume")
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := p.ResumeManaged(cancelled, "tenant", "resume-errors", 1, "agent", req.OwnerRunner, now); err == nil {
		t.Fatal("cancelled resume")
	}
	if _, err := p.pool.Exec(ctx, `ALTER TABLE session_events ADD CONSTRAINT resume_test_failure CHECK (kind <> 'RECOVERING')`); err != nil {
		t.Fatal(err)
	}
	_, failure := p.ResumeManaged(ctx, "tenant", "resume-errors", 1, "agent", req.OwnerRunner, now)
	if _, err := p.pool.Exec(ctx, `ALTER TABLE session_events DROP CONSTRAINT resume_test_failure`); err != nil {
		t.Fatal(err)
	}
	if failure == nil {
		t.Fatal("expected audit write failure")
	}
	current, err := p.Current(ctx, "resume-errors")
	if err != nil || current.Epoch != 1 {
		t.Fatal("partial epoch commit", current, err)
	}
	state, err := p.ManagedSession(ctx, "tenant", "resume-errors")
	if err != nil || state.Status != "ACTIVE" || state.Intent.Receipt.Epoch.Epoch != 1 {
		t.Fatal("partial receipt/state commit", state, err)
	}
	// A syntactically valid but incompatible receipt is rejected, not repaired by cold start.
	var original []byte
	if err = p.pool.QueryRow(ctx, `SELECT activation_receipt FROM sessions WHERE id=$1`, "resume-errors").Scan(&original); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `UPDATE sessions SET activation_receipt='"bad"'::jsonb WHERE id=$1`, "resume-errors"); err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResumeManaged(ctx, "tenant", "resume-errors", 1, "agent", req.OwnerRunner, now); err == nil {
		t.Fatal("incompatible receipt resumed")
	}
	if _, err = p.pool.Exec(ctx, `UPDATE sessions SET activation_receipt=$2 WHERE id=$1`, "resume-errors", original); err != nil {
		t.Fatal(err)
	}
	if _, err = p.pool.Exec(ctx, `UPDATE activation_fleet SET snapshot=jsonb_set(snapshot,'{Reservations}','[]'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResumeManaged(ctx, "tenant", "resume-errors", 1, "agent", req.OwnerRunner, now); err == nil {
		t.Fatal("unreserved session resumed")
	}
	if _, err = p.pool.Exec(ctx, `DELETE FROM activation_fleet`); err != nil {
		t.Fatal(err)
	}
	if _, err = p.ResumeManaged(ctx, "tenant", "resume-errors", 1, "agent", req.OwnerRunner, now); err == nil {
		t.Fatal("missing fleet resumed")
	}
}
