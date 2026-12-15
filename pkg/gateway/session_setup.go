package gateway

import (
	"context"
	"crypto/tls"
	"net/http"
	"net/http/httptrace"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// Session setup stages (plan 24 A1): where the time goes between a session request and the
// app's first answer. Fixed label values only (ADR-066).
const (
	// setupAdmission: the request reached the gateway → the authority admitted it.
	setupAdmission = "admission"
	// setupFence: the directory fence recorded before the upstream dial (BeginUpstream).
	setupFence = "fence"
	// setupConnect: the TCP connect to the app or the worker ingress (absent when reused).
	setupConnect = "connect"
	// setupTLS: the TLS handshake on that connection (absent when reused or plaintext).
	setupTLS = "tls"
	// setupIngressCheck: the worker ingress confirming its serving replica, as it reports.
	setupIngressCheck = "ingress_check"
	// setupUpstream: the upstream request written → its first response byte. It includes
	// the ingress check, the app's own time to answer and one network round trip, so
	// ingress_check is nested inside it: never add the two.
	setupUpstream = "upstream"
	// setupTotal: the request reached the gateway → the upstream answered, failed attempts
	// before a reroute included. It ends before the client upgrade is accepted.
	setupTotal = "total"
)

// setupStageOrder fixes the order stages are reported in.
var setupStageOrder = []string{
	setupAdmission, "admission_db", "admission_attempt_max", "admission_prefix", "admission_pick", "admission_writes", setupFence, setupConnect, setupTLS, setupIngressCheck, setupUpstream, setupTotal,
}

// setupBuckets resolve single milliseconds at the low end: the stages are a few ms each.
var setupBuckets = []float64{
	.0005, .001, .002, .003, .005, .0075, .01, .015, .02, .025, .03, .04, .05, .075, .1, .15, .25, .5, 1, 2.5, 5,
}

// sessionSetup times one session's setup. httptrace callbacks may arrive on other
// goroutines, so every field is guarded.
type sessionSetup struct {
	started time.Time

	mu           sync.Mutex
	stages       map[string]time.Duration
	connectStart time.Time
	tlsStart     time.Time
	wrote        time.Time
	reused       bool
	gotConn      bool
}

// newSessionSetup starts a setup timer at the moment the request reached the gateway.
func newSessionSetup(started time.Time) *sessionSetup {
	return &sessionSetup{started: started, stages: map[string]time.Duration{}}
}

func (s *sessionSetup) record(stage string, d time.Duration) {
	if s == nil || d < 0 {
		return
	}
	s.mu.Lock()
	s.stages[stage] = d
	s.mu.Unlock()
}

// admissionTrace keeps absent instrumentation distinct from a zero-duration attempt.
func (p *AppProxy) admissionTrace(ctx context.Context) (context.Context, *appcontrol.AdmissionTrace) {
	if !p.cfg.ServerTiming {
		return ctx, nil
	}
	return appcontrol.WithAdmissionTrace(ctx)
}
func (s *sessionSetup) recordAdmissionTrace(trace *appcontrol.AdmissionTrace) {
	for stage, d := range trace.FunctionStages() {
		s.record(stage, d)
	}
	attempts, total, maximum := trace.Snapshot()
	if attempts > 0 {
		s.record("admission_db", total)
		s.record("admission_attempt_max", maximum)
	}
}

// resetAttempt forgets the previous upstream attempt's per-connection stages, so a reroute
// reports only the attempt that answered. Admission and the running total are kept.
func (s *sessionSetup) resetAttempt() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, stage := range []string{setupFence, setupConnect, setupTLS, setupIngressCheck, setupUpstream} {
		delete(s.stages, stage)
	}
	s.connectStart, s.tlsStart, s.wrote = time.Time{}, time.Time{}, time.Time{}
	s.reused, s.gotConn = false, false
}

// trace times the upstream connection and request. Call resetAttempt before each attempt.
func (s *sessionSetup) trace() *httptrace.ClientTrace {
	if s == nil {
		return nil
	}
	now := time.Now
	return &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			s.mu.Lock()
			s.reused, s.gotConn = info.Reused, true
			s.mu.Unlock()
		},
		ConnectStart: func(string, string) {
			s.mu.Lock()
			if s.connectStart.IsZero() {
				s.connectStart = now()
			}
			s.mu.Unlock()
		},
		ConnectDone: func(_, _ string, err error) {
			s.mu.Lock()
			if err == nil && !s.connectStart.IsZero() {
				s.stages[setupConnect] = now().Sub(s.connectStart)
			}
			s.connectStart = time.Time{}
			s.mu.Unlock()
		},
		TLSHandshakeStart: func() {
			s.mu.Lock()
			s.tlsStart = now()
			s.mu.Unlock()
		},
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			s.mu.Lock()
			if err == nil && !s.tlsStart.IsZero() {
				s.stages[setupTLS] = now().Sub(s.tlsStart)
			}
			s.tlsStart = time.Time{}
			s.mu.Unlock()
		},
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			if info.Err != nil {
				return
			}
			s.mu.Lock()
			s.wrote = now()
			s.mu.Unlock()
		},
		GotFirstResponseByte: func() {
			s.mu.Lock()
			if !s.wrote.IsZero() {
				s.stages[setupUpstream] = now().Sub(s.wrote)
			}
			s.mu.Unlock()
		},
	}
}

// upstreamAnswered records the setup total and, for a worker-ingress route, the ingress's
// reported check time. A direct app route has no ingress, so its headers are never read as one.
func (s *sessionSetup) upstreamAnswered(header http.Header, viaIngress bool) {
	if s == nil {
		return
	}
	if checked, ok := ingress.CheckTime(header); ok && viaIngress {
		s.record(setupIngressCheck, checked)
	}
	s.record(setupTotal, time.Since(s.started))
}

// snapshot returns the recorded stages and whether the upstream connection was reused.
func (s *sessionSetup) snapshot() (map[string]time.Duration, bool, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]time.Duration, len(s.stages))
	for k, v := range s.stages {
		out[k] = v
	}
	return out, s.reused, s.gotConn
}

// ServerTimingPrefix namespaces the gateway's Server-Timing metric names, as X-Semaphore-
// does its headers: an app's own entries in this namespace never reach the client.
const ServerTimingPrefix = "sema-"

// serverTiming renders the stages as a Server-Timing header value (W3C Server Timing):
// namespaced metric names only, durations in milliseconds.
func (s *sessionSetup) serverTiming() string {
	if s == nil {
		return ""
	}
	stages, _, _ := s.snapshot()
	parts := make([]string, 0, len(stages))
	for _, stage := range setupStageOrder {
		if d, ok := stages[stage]; ok {
			parts = append(parts, ServerTimingPrefix+stage+";dur="+strconv.FormatFloat(float64(d.Microseconds())/1000, 'f', 3, 64))
		}
	}
	return strings.Join(parts, ", ")
}

// withoutPlatformServerTiming drops an app's Server-Timing entries in the platform's
// namespace. A value with no such entry is returned byte for byte; otherwise its other
// entries are kept in order. It returns nil when nothing is left.
func withoutPlatformServerTiming(values []string) []string {
	var out []string
	for _, value := range values {
		entries := splitServerTiming(value)
		var kept []string
		for _, entry := range entries {
			name, _, _ := strings.Cut(entry, ";")
			if entry != "" && !strings.HasPrefix(strings.ToLower(strings.TrimSpace(name)), ServerTimingPrefix) {
				kept = append(kept, entry)
			}
		}
		switch {
		case len(kept) == len(entries):
			out = append(out, value)
		case len(kept) > 0:
			out = append(out, strings.Join(kept, ", "))
		}
	}
	return out
}

// splitServerTiming splits a Server-Timing value at the commas between entries, never at a
// comma inside a quoted parameter such as desc="a, b".
func splitServerTiming(value string) []string {
	var (
		entries []string
		start   int
		quoted  bool
		escaped bool
	)
	for i := 0; i < len(value); i++ {
		switch c := value[i]; {
		case escaped:
			escaped = false
		case quoted && c == '\\':
			escaped = true
		case c == '"':
			quoted = !quoted
		case c == ',' && !quoted:
			entries = append(entries, strings.TrimSpace(value[start:i]))
			start = i + 1
		}
	}
	return append(entries, strings.TrimSpace(value[start:]))
}
