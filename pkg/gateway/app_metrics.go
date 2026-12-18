package gateway

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Transport label values. Labels carry fixed platform codes only (ADR-066): never an
// organization, app, revision, replica or session identifier.
const (
	transportWebSocket        = "websocket"
	transportResidentResume   = "websocket_resume"
	transportWebRTCCreate     = "webrtc_create"
	transportWebRTCSignaling  = "webrtc_signaling"
	transportWebRTCResume     = "webrtc_resume"
	transportHTTPStream       = "http_stream"
	outcomeAdmitted           = "admitted"
	outcomeOther              = "other"
	setupStageEndpoint        = "endpoint"
	setupStageIngress         = "ingress"
	setupStageAuthority       = "authority"
	setupStageDial            = "dial"
	setupStageAccept          = "accept"
	setupStageConnectedCommit = "connected"
	rerouteMoved              = "moved"
	rerouteNoReplica          = "no_replica"
	rerouteNoTime             = "no_time"
	rerouteRefused            = "refused"
)

var (
	latencyBuckets  = []float64{.005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10, 30, 60}
	durationBuckets = []float64{1, 5, 15, 30, 60, 120, 300, 600, 900, 1800, 3600, 7200}
)

// endReasons are the session end codes the gateway and the directory produce. Anything
// else is reported as "other" so the label stays bounded.
var endReasons = map[string]bool{
	"closed": true, "client_disconnected": true, "upstream_disconnected": true,
	"idle_timeout": true, "max_duration": true, "gateway_shutdown": true, "handshake_failed": true,
	"request_too_large": true, "authority_lost": true, "gateway_lost": true, "replica_lost": true,
	"attach_timeout": true, "relay_setup_failed": true, appcontrol.EndedByOrg: true,
	"billing_unavailable":              true,
	appcontrol.ResidentClientLost:      true,
	appcontrol.ResidentPlaybackInvalid: true,
}

func endReasonLabel(reason string) string {
	if endReasons[reason] {
		return reason
	}
	return outcomeOther
}

// admissionOutcome maps an admission result to a fixed code; unknown errors never leak
// their text into a label.
func admissionOutcome(err error) string {
	switch {
	case err == nil:
		return outcomeAdmitted
	case errors.Is(err, errUnauthorized), errors.Is(err, appcontrol.ErrSessionGrant):
		return "unauthorized"
	case errors.Is(err, appcontrol.ErrQueueFull):
		return "queue_full"
	case errors.Is(err, appcontrol.ErrOverloaded):
		return "overloaded"
	case errors.Is(err, appcontrol.ErrSessionQuota):
		return "session_quota"
	case errors.Is(err, appcontrol.ErrCapacity):
		return "capacity"
	case errors.Is(err, appcontrol.ErrUnknownApp):
		return "unknown_app"
	case errors.Is(err, appcontrol.ErrAppPaused):
		return "paused"
	case errors.Is(err, appcontrol.ErrAppSuspended):
		return "suspended"
	case errors.Is(err, appcontrol.ErrUnsupportedProtocol):
		return "unsupported_protocol"
	case errors.Is(err, appcontrol.ErrWrongTransport):
		return "wrong_transport"
	case errors.Is(err, appcontrol.ErrResidentNotDetached):
		return "resident_not_detached"
	case errors.Is(err, appcontrol.ErrResidentStateLost):
		return "resident_state_lost"
	case errors.Is(err, appcontrol.ErrRelayUnavailable):
		return "relay_unavailable"
	case errors.Is(err, appcontrol.ErrClosed):
		return "closed"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "timeout"
	}
	return "unavailable"
}

// requestRefusalOutcome labels a request refused before admission by its status.
func requestRefusalOutcome(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return "unauthorized"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusMethodNotAllowed, http.StatusNotFound:
		return "not_found"
	}
	return "bad_request"
}

// AppMetrics is the gateway's admission and session instrumentation (OPS-04, ADR-066).
// A nil *AppMetrics records nothing, so a proxy without metrics needs no branches.
type AppMetrics struct {
	admissions         *prometheus.CounterVec
	admissionSeconds   *prometheus.HistogramVec
	admitting          prometheus.Gauge
	setupFailures      *prometheus.CounterVec
	upstreamUpgrade    *prometheus.HistogramVec
	live               prometheus.Gauge
	ended              *prometheus.CounterVec
	firstAppMessage    prometheus.Histogram
	firstResponse      prometheus.Histogram
	maxAppGap          prometheus.Histogram
	duration           prometheus.Histogram
	releaseUnconfirmed prometheus.Counter
	reroutes           *prometheus.CounterVec
	suspects           *prometheus.CounterVec
	setupStages        *prometheus.HistogramVec
	upstreamConns      *prometheus.CounterVec
}

// NewAppMetrics registers the gateway metrics on reg.
func NewAppMetrics(reg prometheus.Registerer) (*AppMetrics, error) {
	m := &AppMetrics{
		admissions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_gateway_admissions_total",
			Help: "Session admission decisions by transport and fixed outcome code.",
		}, []string{"transport", "outcome"}),
		admissionSeconds: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_admission_seconds",
			Help:    "Time from a session request to its admission decision, including queue wait.",
			Buckets: latencyBuckets,
		}, []string{"transport", "result"}),
		admitting: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_gateway_admissions_in_progress",
			Help: "Session requests this gateway is admitting now, including those waiting in the admission queue.",
		}),
		setupFailures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_gateway_session_setup_failures_total",
			Help: "Admitted sessions that failed before relaying, by setup stage.",
		}, []string{"stage"}),
		upstreamUpgrade: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_upstream_upgrade_seconds",
			Help:    "Successful gateway-to-app WebSocket dial and upgrade, through worker ingress when selected.",
			Buckets: []float64{.0005, .001, .0025, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10},
		}, []string{"transport", "route"}),
		live: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "semaphore_gateway_live_sessions",
			Help: "Sessions currently relayed by this gateway.",
		}),
		ended: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_gateway_sessions_ended_total",
			Help: "Relayed sessions that ended, by fixed end reason.",
		}, []string{"reason"}),
		firstAppMessage: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_first_app_message_seconds",
			Help:    "Time from a connected session to the app's first message to the client.",
			Buckets: latencyBuckets,
		}),
		firstResponse: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_first_response_seconds",
			Help:    "Time from the client's first message to the app's next message (protocol-neutral; not a usefulness claim).",
			Buckets: latencyBuckets,
		}),
		maxAppGap: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_max_app_gap_seconds",
			Help:    "Per session, the longest gap between consecutive app-to-client messages (trailing silence excluded).",
			Buckets: latencyBuckets,
		}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_session_duration_seconds",
			Help:    "Connected duration of relayed sessions.",
			Buckets: durationBuckets,
		}),
		releaseUnconfirmed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "semaphore_gateway_release_unconfirmed_total",
			Help: "Session releases the authority did not confirm.",
		}),
		reroutes: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_gateway_session_reroutes_total",
			Help: "Attempts to move a never-connected session after a dial that never reached the app (ADR-093), by outcome.",
		}, []string{"outcome"}),
		suspects: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_gateway_replica_suspects_total",
			Help: "Replicas this gateway marked suspect after a dial that never reached the app (ADR-093), by reason.",
		}, []string{"reason"}),
		setupStages: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "semaphore_gateway_session_setup_seconds",
			Help:    "Per admitted session, the time of each setup stage (admission, fence, connect, tls, ingress_check, upstream, total).",
			Buckets: setupBuckets,
		}, []string{"transport", "stage"}),
		upstreamConns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "semaphore_gateway_upstream_connections_total",
			Help: "Upstream connections used for session setup, by whether an idle connection was reused.",
		}, []string{"transport", "connection"}),
	}
	for _, c := range []prometheus.Collector{
		m.admissions, m.admissionSeconds, m.admitting, m.setupFailures, m.upstreamUpgrade, m.live, m.ended,
		m.firstAppMessage, m.firstResponse, m.maxAppGap, m.duration, m.releaseUnconfirmed, m.reroutes, m.suspects,
		m.setupStages, m.upstreamConns,
	} {
		if err := reg.Register(c); err != nil {
			return nil, fmt.Errorf("gateway metrics: %w", err)
		}
	}
	return m, nil
}

func (m *AppMetrics) upgradedUpstream(transport string, boundIngress bool, elapsed time.Duration) {
	if m == nil {
		return
	}
	route := "app"
	if boundIngress {
		route = "worker_ingress"
	}
	m.upstreamUpgrade.WithLabelValues(transport, route).Observe(elapsed.Seconds())
}

// setupDone records one successful session setup's stages.
func (m *AppMetrics) setupDone(transport string, s *sessionSetup) {
	if m == nil || s == nil {
		return
	}
	stages, reused, gotConn := s.snapshot()
	for stage, d := range stages {
		m.setupStages.WithLabelValues(transport, stage).Observe(d.Seconds())
	}
	if gotConn {
		connection := "new"
		if reused {
			connection = "reused"
		}
		m.upstreamConns.WithLabelValues(transport, connection).Inc()
	}
}

// startAdmission marks one admission in progress and returns its start; admitted ends it.
func (m *AppMetrics) startAdmission() time.Time {
	if m != nil {
		m.admitting.Inc()
	}
	return time.Now()
}

// admitted records one admission decision and how long it took.
func (m *AppMetrics) admitted(transport string, err error, requested time.Time) {
	if m == nil {
		return
	}
	m.admitting.Dec()
	outcome := admissionOutcome(err)
	m.admissions.WithLabelValues(transport, outcome).Inc()
	result := "refused"
	if err == nil {
		result = outcomeAdmitted
	}
	m.admissionSeconds.WithLabelValues(transport, result).Observe(time.Since(requested).Seconds())
}

// refusedRequest records a request refused before admission (credential carrier, origin,
// method or body checks).
func (m *AppMetrics) refusedRequest(transport string, status int) {
	if m == nil {
		return
	}
	m.admissions.WithLabelValues(transport, requestRefusalOutcome(status)).Inc()
}

func (m *AppMetrics) setupFailed(stage string) {
	if m == nil {
		return
	}
	m.setupFailures.WithLabelValues(stage).Inc()
}

func (m *AppMetrics) reroute(outcome string) {
	if m == nil {
		return
	}
	m.reroutes.WithLabelValues(outcome).Inc()
}

func (m *AppMetrics) replicaSuspect(reason string) {
	if m == nil || !appcontrol.ValidSuspectReason(reason) {
		return
	}
	m.suspects.WithLabelValues(reason).Inc()
}

func (m *AppMetrics) unconfirmedRelease() {
	if m == nil {
		return
	}
	m.releaseUnconfirmed.Inc()
}

// sessionStarted marks a relayed session live and returns its timeline.
func (m *AppMetrics) sessionStarted() *relayTimeline {
	t := &relayTimeline{connected: time.Now()}
	if m != nil {
		m.live.Inc()
	}
	return t
}

// sessionEnded records a relayed session's end reason and timings and marks it no longer live.
func (m *AppMetrics) sessionEnded(reason string, t *relayTimeline) {
	if m == nil {
		return
	}
	m.ended.WithLabelValues(endReasonLabel(reason)).Inc()
	if t == nil {
		return
	}
	m.live.Dec()
	s := t.snapshot()
	m.duration.Observe(time.Since(t.connected).Seconds())
	if s.hasFirstApp {
		m.firstAppMessage.Observe(s.firstApp.Seconds())
	}
	if s.hasResponse {
		m.firstResponse.Observe(s.firstResponse.Seconds())
	}
	if s.appMessages > 1 {
		m.maxAppGap.Observe(s.maxGap.Seconds())
	}
}

// relayTimeline times one relayed session from message boundaries only, without reading
// payloads (model-agnostic, ADR-066).
type relayTimeline struct {
	connected time.Time
	// onFirstOutput, when set, is called once, outside the lock, with the first app message's
	// delay after connect.
	onFirstOutput func(time.Duration)

	mu          sync.Mutex
	firstClient time.Time
	firstApp    time.Time
	response    time.Time
	lastApp     time.Time
	maxGap      time.Duration
	appMessages int
	// A reply starts at the first client message after the app last spoke (ADR-107).
	replyStart  time.Time
	replies     int
	replyMS     []int
	clientSince bool // a client message arrived since the last app message
	maxStall    time.Duration
}

type timelineSnapshot struct {
	firstApp, firstResponse, maxGap time.Duration
	hasFirstApp, hasResponse        bool
	appMessages                     int
}

// clientMessage marks a client-to-app message starting now.
func (t *relayTimeline) clientMessage(now time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.firstClient.IsZero() {
		t.firstClient = now
	}
	if t.replyStart.IsZero() {
		t.replyStart = now
	}
	t.clientSince = true
}

// appMessage marks an app-to-client message starting now.
func (t *relayTimeline) appMessage(now time.Time) {
	if t == nil {
		return
	}
	t.mu.Lock()
	first := t.firstApp.IsZero()
	if first {
		t.firstApp = now
	}
	if t.response.IsZero() && !t.firstClient.IsZero() && !now.Before(t.firstClient) {
		t.response = now
	}
	if !t.lastApp.IsZero() {
		gap := now.Sub(t.lastApp)
		t.maxGap = max(t.maxGap, gap)
		if !t.clientSince {
			t.maxStall = max(t.maxStall, gap)
		}
	}
	if !t.replyStart.IsZero() && !now.Before(t.replyStart) {
		t.replies++
		if len(t.replyMS) < appcontrol.MaxRecordedReplies {
			t.replyMS = append(t.replyMS, millis(now.Sub(t.replyStart)))
		}
		t.replyStart = time.Time{}
	}
	t.clientSince = false
	t.lastApp = now
	t.appMessages++
	hook, delay := t.onFirstOutput, now.Sub(t.connected)
	t.mu.Unlock()
	if first && hook != nil {
		hook(delay)
	}
}

func millis(d time.Duration) int { return int(d.Round(time.Millisecond) / time.Millisecond) }

// timing is the session's measurement so far (ADR-107).
func (t *relayTimeline) timing(final bool) appcontrol.SessionTiming {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := appcontrol.SessionTiming{Replies: t.replies, ReplyMS: append([]int(nil), t.replyMS...), Final: final}
	if !t.firstApp.IsZero() {
		v := millis(t.firstApp.Sub(t.connected))
		out.FirstOutputMS = &v
	}
	if !t.response.IsZero() {
		v := millis(t.response.Sub(t.firstClient))
		out.FirstResponseMS = &v
	}
	if t.appMessages > 1 {
		v := millis(t.maxStall)
		out.MaxStallMS = &v
	}
	return out
}

func (t *relayTimeline) snapshot() timelineSnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := timelineSnapshot{maxGap: t.maxGap, appMessages: t.appMessages}
	if !t.firstApp.IsZero() {
		s.firstApp, s.hasFirstApp = t.firstApp.Sub(t.connected), true
	}
	if !t.response.IsZero() {
		s.firstResponse, s.hasResponse = t.response.Sub(t.firstClient), true
	}
	return s
}
