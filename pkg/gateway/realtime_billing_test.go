package gateway

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/realtime"
)

// A Start the ledger refused is retried at the next accrual, so the session is still charged.
func TestRealtimeBillingStartIsRetried(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = 150 * time.Millisecond })
	f.billing.FailStarts = 1
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	keepTalking(c)
	readFrame(t, c)
	id := fmt.Sprintf("%032x", 1)
	rtWaitFor(t, func() bool {
		from, _, ok := f.billing.Session(id)
		return ok && !from.IsZero()
	})
}

// A strict-regime session whose ledger stays down is ended with notice rather than run
// unchecked against its prepaid hold.
func TestRealtimeStrictSessionFailsClosedWhenTheLedgerIsDown(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = 100 * time.Millisecond })
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtStrictKey))
	keepTalking(c)
	readFrame(t, c)
	f.billing.SetFail(errors.New("ledger down"))
	f.adapter.waitControl(t, realtime.ControlGoingAway, realtime.ReasonInsufficientCredit)
	if code, reason := readClose(t, c, 5*time.Second); code != websocket.StatusPolicyViolation || reason != realtime.ReasonInsufficientCredit {
		t.Fatalf("close %d %q", code, reason)
	}
}

// A paying session keeps running through a ledger outage (bounded by max_duration).
func TestRealtimePayingSessionSurvivesALedgerOutage(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = 100 * time.Millisecond })
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	keepTalking(c)
	readFrame(t, c)
	f.billing.SetFail(errors.New("ledger down"))
	time.Sleep(600 * time.Millisecond)
	f.billing.SetFail(nil)
	readFrame(t, c) // still open: the echo still answers
}

// A Start the ledger refused is retried within seconds, not only at the next accrual, so a
// gateway crash soon after the first frame still leaves the start recorded (hardening C10).
func TestRealtimeBillingStartIsRetriedBeforeTheNextAccrual(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = time.Hour })
	f.billing.FailStarts = 1
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	keepTalking(c)
	readFrame(t, c)
	id := fmt.Sprintf("%032x", 1)
	rtWaitFor(t, func() bool {
		from, _, ok := f.billing.Session(id)
		return ok && !from.IsZero()
	})
}

// With a cap, a paying session whose accruals keep failing is ended as billing_unavailable
// instead of running on unbilled (hardening C9).
func TestRealtimePayingSessionEndsAfterTheAccrualFailureCap(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) {
		c.AccrualInterval = 50 * time.Millisecond
		c.PaidAccrualFailureCap, c.PaidAccrualFailureWindow = 3, 100*time.Millisecond
	})
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	keepTalking(c)
	readFrame(t, c)
	f.billing.SetFail(errors.New("ledger down"))
	if code, reason := readClose(t, c, 5*time.Second); code != websocket.StatusTryAgainLater || reason != realtime.ReasonBillingUnavailable {
		t.Fatalf("close %d %q", code, reason)
	}
	if f.realtime.AccrualFailures() < 3 {
		t.Fatalf("accrual failures counted %d", f.realtime.AccrualFailures())
	}
}

// With a tolerance, a strict session rides out accrual failures shorter than it (a database
// failover) instead of being cut after three failed ticks.
func TestRealtimeStrictSessionToleratesAShortLedgerOutage(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) {
		c.AccrualInterval = 50 * time.Millisecond
		c.StrictAccrualTolerance = 2 * time.Second
	})
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtStrictKey))
	keepTalking(c)
	readFrame(t, c)
	f.billing.SetFail(errors.New("failover"))
	time.Sleep(400 * time.Millisecond) // eight failed ticks, well past three
	f.billing.SetFail(nil)
	readFrame(t, c) // still open
}

// A billing admission that failed without a typed refusal may have committed: the gateway
// releases the session and settles it so no hold or live count is left behind.
func TestRealtimeAmbiguousBillingAdmissionIsSettled(t *testing.T) {
	f := newRTFixture(t, nil)
	f.billing.SetFail(errors.New("connection reset"))
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err == nil {
		t.Fatal("connected without a billing admission")
	}
	if status, code, _ := rtErrorBody(t, resp); status != 503 || code != "server_error" {
		t.Fatalf("%d %s", status, code)
	}
	id := fmt.Sprintf("%032x", 1)
	if r := f.waitRelease(t); r != "handshake_failed" {
		t.Fatalf("release %q", r)
	}
	if !f.billing.Settled(id) {
		t.Fatal("the session was not settled")
	}
}

// An app that cannot be reached after admission is answered in OpenAI's error shape, and the
// metered session is settled after its release.
func TestRealtimeUnreachableAppAnswersInOpenAIShape(t *testing.T) {
	f := newRTFixture(t, nil)
	f.authority.mu.Lock()
	f.authority.endpoint = "http://127.0.0.1:1/v1/realtime"
	f.authority.mu.Unlock()
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err == nil {
		t.Fatal("connected to an unreachable app")
	}
	status, code, _ := rtErrorBody(t, resp)
	if status != 502 || code != "server_error" || resp.Header.Get("Retry-After") != "1" {
		t.Fatalf("%d %s retry %q", status, code, resp.Header.Get("Retry-After"))
	}
}

// A session whose billing start never lands is counted when it ends (it goes uncharged:
// the accepted gap), so the admission summary can report it.
func TestRealtimeUnrecordedStartIsCounted(t *testing.T) {
	f := newRTFixture(t, func(c *RealtimeConfig) { c.AccrualInterval = time.Hour })
	f.billing.FailStarts = 1 << 20
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	readFrame(t, c)
	_ = c.Close(websocket.StatusNormalClosure, "")
	rtWaitFor(t, func() bool { return f.realtime.StartsUnrecorded() == 1 })
}
