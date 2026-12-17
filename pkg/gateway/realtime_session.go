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

	lease    appcontrol.Lease
	cancel   context.CancelFunc
	done     chan struct{}
	end      chan string
	client   chan struct{}
	upstream chan time.Time
	urgent   chan struct{}
	shutdown chan time.Duration
	first    sync.Once
	sequence atomic.Int64
	sends    sync.WaitGroup
}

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
	s.urgent = make(chan struct{}, 1)
	s.shutdown = make(chan time.Duration, 1)
	s.done = make(chan struct{})
	run, cancel := context.WithCancel(context.WithoutCancel(ctx))
	s.cancel = cancel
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
	s.sends.Wait()
	s.rp.untrack(s)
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

func (s *realtimeSession) urgentDrain() {
	select {
	case s.urgent <- struct{}{}:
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
		s.rp.proxy.sendControl(context.Background(), s.lease, s.controlToken, msg, max(left, controlMaxWindow))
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
	var billableFrom time.Time
	lowSent, cutAt := false, time.Time{}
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
			if !s.metered || !billableFrom.IsZero() {
				continue
			}
			billableFrom = at
			call, done := context.WithTimeout(ctx, cfg.BillingTimeout)
			err := s.rp.cfg.Billing.Start(call, s.lease.SessionID, at)
			done()
			if err != nil {
				cfg.Logger.Error("realtime billing start not recorded", "session", s.lease.SessionID, "error", err)
			}
			decide(s.admission)
			accrual = time.NewTicker(cfg.AccrualInterval)
			accrualC = accrual.C
		case <-accrualC:
			cum := int64(time.Since(billableFrom) / time.Second)
			call, done := context.WithTimeout(ctx, cfg.BillingTimeout)
			account, err := s.rp.cfg.Billing.Accrue(call, s.lease.SessionID, cum)
			done()
			if err != nil {
				// The last decision stands; the next tick charges the whole difference.
				cfg.Logger.Warn("realtime accrual failed", "session", s.lease.SessionID, "cum_seconds", cum, "error", err)
				continue
			}
			decide(account)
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
		case <-s.urgent:
			if drain != nil {
				continue
			}
			left := min(cfg.DrainNotice, time.Until(maxEnd))
			drain = time.NewTimer(left)
			s.control(realtime.ControlGoingAway, realtime.ReasonDrain, left)
		case left := <-s.shutdown:
			s.control(realtime.ControlGoingAway, realtime.ReasonGatewayShutdown, min(left, time.Until(maxEnd)))
		}
	}
}

// settle makes the final charge after the release is recorded. Safe on nil.
func (s *realtimeSession) settle(ctx context.Context) {
	if s == nil || !s.admitted {
		return
	}
	if _, err := s.rp.cfg.Billing.Settle(ctx, s.lease.SessionID); err != nil {
		// The directory's session-end path settles from the same record (ADR-151 §11.5).
		s.rp.cfg.Logger.Error("realtime settlement deferred to the directory", "session", s.lease.SessionID, "error", err)
	}
}
