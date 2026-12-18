package gateway

import (
	"context"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// realtimeSession is one /v1/realtime session's own clock (ADR-151 §8, §11): the first-event
// and client-direction idle timers, the going-away notices, the billing start mark and the 60 s
// accrual with its local credit decisions. It sees only that a message went in a direction at
// a time; it never reads one.
type realtimeSession struct {
	rp           *RealtimeProxy
	billing      realtime.SessionBilling // the payer's ledger, or the test ledger
	resolution   realtime.Resolution
	payer        string
	metered      bool
	maxSpend     int64
	admitted     bool // billing admitted this session; settle after release
	admission    realtime.Account
	claimsHeader string
	controlToken string
	// firstEvent bounds upgrade to the first client frame; zero disables it (/calls).
	firstEvent time.Duration
	idle       time.Duration
	// clientIdle: idle counts client frames only. /calls keeps the relay's own idle.
	clientIdle bool
	// playground sessions are shed first (§9a); shed is set, under rp.mu, once one is.
	playground bool
	shed       bool
	// test sessions pass the adapter's own pre-upgrade 402/429 (a simulated outcome).
	test    bool
	created time.Time
	// slot is the gate slot the session holds until it stops.
	slot *gateSlot

	lease    appcontrol.Lease
	cancel   context.CancelFunc
	done     chan struct{}
	end      chan string
	client   chan struct{}
	upstream chan time.Time
	urgent   chan time.Duration
	shutdown chan time.Duration
	first    sync.Once
	sequence atomic.Int64
	sends    sync.WaitGroup
	// controls carries control POSTs; stop cancels it after a short grace so a dead control
	// endpoint never holds the release (and the charge boundary).
	controls     context.Context
	stopControls context.CancelFunc

	// Written by run, read by settle after stop has joined run.
	billableFrom  time.Time
	startRecorded bool
}

const (
	// controlGrace is how long stop lets in-flight control messages (the ending notice) finish.
	controlGrace = 250 * time.Millisecond
	// strictAccrualFailures is how many accrual failures in a row end a strict-regime session:
	// its prepaid hold can no longer be checked, so it fails closed (paying sessions continue,
	// bounded by max_duration and charged at settle).
	strictAccrualFailures = 3
)

// upstreamHeaders are the claims and control token for the upstream dial (§9.1).
func (s *realtimeSession) upstreamHeaders() http.Header {
	return http.Header{realtime.ClaimsHeader: {s.claimsHeader}, realtime.ControlTokenHeader: {s.controlToken}}
}

// begin starts the session clock at the client upgrade and returns the relay's hooks.
func (s *realtimeSession) begin(ctx context.Context, lease appcontrol.Lease) *relayHooks {
	s.lease = lease
	s.end = make(chan string, 1)
	s.client = make(chan struct{}, 1)
	s.upstream = make(chan time.Time, 1)
	s.urgent = make(chan time.Duration, 1)
	s.shutdown = make(chan time.Duration, 1)
	s.done = make(chan struct{})
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
	s.controls, s.stopControls = context.WithCancel(context.WithoutCancel(ctx))
	if s.slot != nil {
		s.slot.kept.Store(true)
	}
	s.rp.track(s)
	go s.run(run)
	return &relayHooks{onFrame: s.frame, end: s.end, clientIdle: s.clientIdle, adapterReasons: true}
}

// stop ends the session clock and waits for it and its control messages.
func (s *realtimeSession) stop() {
	if s == nil || s.cancel == nil {
		return
	}
	s.cancel()
	<-s.done
	sent := make(chan struct{})
	go func() { s.sends.Wait(); close(sent) }()
	select {
	case <-sent:
	case <-time.After(controlGrace):
		s.stopControls()
		<-sent
	}
	s.stopControls()
	s.rp.untrack(s)
	s.slot.Release()
}

// frame notes a message start without blocking the relay.
func (s *realtimeSession) frame(side string) {
	if side == "client" {
		select {
		case s.client <- struct{}{}:
		default:
		}
		return
	}
	s.first.Do(func() { s.upstream <- time.Now() })
}

// billingStarted marks billable_from directly, for /calls: the SDP answer was returned.
func (s *realtimeSession) billingStarted(at time.Time) {
	s.first.Do(func() { s.upstream <- at })
}

func (s *realtimeSession) finish(reason string) {
	select {
	case s.end <- reason:
	default:
	}
}

func (s *realtimeSession) urgentDrain() { s.drainWithin(s.rp.cfg.DrainNotice) }

// drainWithin gives the session a going-away notice and ends it as drain after notice.
func (s *realtimeSession) drainWithin(notice time.Duration) {
	select {
	case s.urgent <- notice:
	default:
	}
}

func (s *realtimeSession) gatewayShutdown(notice time.Duration) {
	select {
	case s.shutdown <- notice:
	default:
	}
}

// control sends one advisory control message off the session clock.
func (s *realtimeSession) control(kind realtime.ControlType, reason string, left time.Duration) {
	msg := realtime.ControlMessage{
		MessageID: "c_" + strconv.FormatInt(s.sequence.Add(1), 10),
		SessionID: s.lease.SessionID, Type: kind, Reason: reason,
	}
	if kind != realtime.ControlEnding {
		ms := max(left, 0).Milliseconds()
		deadline := time.Now().Add(left).UTC().Truncate(time.Millisecond)
		msg.TimeLeftMS, msg.Deadline = &ms, &deadline
		if kind == realtime.ControlCreditsLow {
			msg.Deadline = nil
		}
	}
	s.sends.Add(1)
	go func() {
		defer s.sends.Done()
		s.rp.proxy.sendControl(s.controls, s.lease, s.controlToken, msg, max(left, controlMaxWindow))
	}()
}

func stopTimer(t *time.Timer) {
	if t != nil {
		t.Stop()
	}
}

// timerC is a timer's channel, or nil (never fires) for no timer.
func timerC(t *time.Timer) <-chan time.Time {
	if t == nil {
		return nil
	}
	return t.C
}

func (s *realtimeSession) run(ctx context.Context) {
	defer close(s.done)
	cfg := s.rp.cfg
	started := time.Now()
	maxEnd := started.Add(s.lease.MaxDuration)
	var firstEvent, idle, cut, drain, notice *time.Timer
	if s.firstEvent > 0 {
		firstEvent = time.NewTimer(s.firstEvent)
	}
	if s.clientIdle {
		idle = time.NewTimer(s.idle)
	}
	// Notice of max_duration: 60 s before, or at half when the session is under 2 minutes.
	lead := cfg.MaxDurationNotice
	if s.lease.MaxDuration < 2*cfg.MaxDurationNotice {
		lead = s.lease.MaxDuration / 2
	}
	notice = time.NewTimer(s.lease.MaxDuration - lead)
	defer func() {
		for _, t := range []*time.Timer{firstEvent, idle, cut, drain, notice} {
			stopTimer(t)
		}
	}()
	var accrual *time.Ticker
	var accrualC <-chan time.Time
	defer func() {
		if accrual != nil {
			accrual.Stop()
		}
	}()
	lowSent, cutAt, failures := false, time.Time{}, 0
	var failingSince time.Time
	// startRetry retries a billing start the ledger did not take, sooner than the next accrual
	// (hardening C10): until it lands, a gateway crash would leave the start unrecorded.
	var startRetry *time.Timer
	startBackoff := time.Second
	defer func() { stopTimer(startRetry) }()
	retryStart := func() {
		if s.startRecorded || s.billableFrom.IsZero() {
			return
		}
		stopTimer(startRetry)
		startRetry = time.NewTimer(startBackoff)
		startBackoff = min(2*startBackoff, cfg.AccrualInterval)
	}
	decide := func(account realtime.Account) {
		d := realtime.DecideCredit(realtime.CreditState{Account: account, PriceMicrosPerMinute: s.resolution.PriceMicrosPerMinute, MaxSpendMicros: s.maxSpend}, cfg.AccrualInterval)
		switch {
		case d.Low && !lowSent && !d.Cut:
			lowSent = true
			s.control(realtime.ControlCreditsLow, "", d.TimeLeft)
		case !d.Low:
			lowSent = false
		}
		if !d.Cut {
			if !cutAt.IsZero() {
				stopTimer(cut)
				cut, cutAt = nil, time.Time{}
			}
			return
		}
		at := time.Now().Add(d.TimeLeft)
		if !cutAt.IsZero() && !at.Before(cutAt) {
			return // an earlier cut is already armed and announced
		}
		stopTimer(cut)
		cut, cutAt = time.NewTimer(d.TimeLeft), at
		s.control(realtime.ControlGoingAway, realtime.ReasonInsufficientCredit, d.TimeLeft)
	}
	end := func(reason string) {
		s.control(realtime.ControlEnding, reason, 0)
		s.finish(reason)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.client:
			if firstEvent != nil {
				firstEvent.Stop()
				firstEvent = nil
			}
			if idle != nil {
				idle.Reset(s.idle)
			}
		case at := <-s.upstream:
			if !s.metered || !s.billableFrom.IsZero() {
				continue
			}
			s.billableFrom = at
			s.recordStart(ctx)
			retryStart()
			decide(s.admission)
			accrual = time.NewTicker(cfg.AccrualInterval)
			accrualC = accrual.C
		case <-accrualC:
			// Start is idempotent (first value wins): retried until the ledger has it.
			s.recordStart(ctx)
			cum := int64(time.Since(s.billableFrom) / time.Second)
			call, done := context.WithTimeout(ctx, cfg.BillingTimeout)
			account, err := s.billing.Accrue(call, s.lease.SessionID, cum)
			done()
			if err != nil {
				// The last decision stands; the next tick charges the whole difference.
				failures++
				if failingSince.IsZero() {
					failingSince = time.Now()
				}
				cfg.accrualFailures.Add(1)
				cfg.Logger.Warn("realtime accrual failed", "session", s.lease.SessionID, "cum_seconds", cum, "failures", failures, "error", err)
				switch {
				case s.admission.Regime == realtime.RegimeStrict && cutAt.IsZero() && strictAccrualExhausted(cfg, failures, failingSince):
					left := min(cfg.AccrualInterval, time.Until(maxEnd))
					cut, cutAt = time.NewTimer(left), time.Now().Add(left)
					s.control(realtime.ControlGoingAway, realtime.ReasonInsufficientCredit, left)
				case s.admission.Regime != realtime.RegimeStrict && paidAccrualExhausted(cfg, failures, failingSince):
					cfg.Logger.Error("realtime paying session ended: accruals kept failing", "session", s.lease.SessionID, "failures", failures)
					end(realtime.ReasonBillingUnavailable)
					return
				}
				continue
			}
			failures, failingSince = 0, time.Time{}
			decide(account)
		case <-timerC(startRetry):
			startRetry = nil
			s.recordStart(ctx)
			retryStart()
		case <-timerC(firstEvent):
			end(realtime.ReasonUnjoined)
			return
		case <-timerC(idle):
			end(realtime.ReasonIdleTimeout)
			return
		case <-timerC(cut):
			end(realtime.ReasonInsufficientCredit)
			return
		case <-timerC(drain):
			end(realtime.ReasonDrain)
			return
		case <-timerC(notice):
			s.control(realtime.ControlGoingAway, realtime.ReasonMaxDuration, time.Until(maxEnd))
		case notice := <-s.urgent:
			if drain != nil {
				continue
			}
			left := min(notice, time.Until(maxEnd))
			drain = time.NewTimer(left)
			s.control(realtime.ControlGoingAway, realtime.ReasonDrain, left)
		case left := <-s.shutdown:
			s.control(realtime.ControlGoingAway, realtime.ReasonGatewayShutdown, min(left, time.Until(maxEnd)))
		}
	}
}

// strictAccrualExhausted: a strict session's accruals failed for longer than the tolerance, or
// three times in a row when no tolerance is set (today's rule).
func strictAccrualExhausted(cfg RealtimeConfig, failures int, since time.Time) bool {
	if cfg.StrictAccrualTolerance > 0 {
		return time.Since(since) >= cfg.StrictAccrualTolerance
	}
	return failures >= strictAccrualFailures
}

// paidAccrualExhausted: a paying session's accruals failed the cap's number of times in a row
// and for at least its window. A zero cap never ends one.
func paidAccrualExhausted(cfg RealtimeConfig, failures int, since time.Time) bool {
	return cfg.PaidAccrualFailureCap > 0 && failures >= cfg.PaidAccrualFailureCap && time.Since(since) >= cfg.PaidAccrualFailureWindow
}

// recordStart records billable_from with the ledger until it succeeds once.
func (s *realtimeSession) recordStart(ctx context.Context) {
	if s.startRecorded || s.billableFrom.IsZero() {
		return
	}
	call, done := context.WithTimeout(ctx, s.rp.cfg.BillingTimeout)
	defer done()
	if err := s.billing.Start(call, s.lease.SessionID, s.billableFrom); err != nil {
		s.rp.cfg.Logger.Error("realtime billing start not recorded; retrying", "session", s.lease.SessionID, "error", err)
		return
	}
	s.startRecorded = true
}

// settle makes the final charge after the release is recorded. Safe on nil.
func (s *realtimeSession) settle(ctx context.Context) {
	if s == nil || !s.admitted {
		return
	}
	// A start the ledger never recorded would leave the session uncharged.
	s.recordStart(ctx)
	if !s.billableFrom.IsZero() && !s.startRecorded {
		// Accepted gap (orchestrator, 2026-12-17): it is not billed from connect time, but it
		// is counted in the admission summary and logged with the session.
		s.rp.cfg.startsUnrecorded.Add(1)
		s.rp.cfg.Logger.Error("realtime session ended with its billing start unrecorded; it will not be charged", "session", s.lease.SessionID)
	}
	if _, err := s.billing.Settle(ctx, s.lease.SessionID); err != nil {
		// The directory's session-end path settles from the same record (ADR-151 §11.5).
		s.rp.cfg.Logger.Error("realtime settlement deferred to the directory", "session", s.lease.SessionID, "error", err)
	}
}
