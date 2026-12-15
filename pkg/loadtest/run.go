package loadtest

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/sessionclient"
)

const (
	OutcomeOK               = "ok"
	OutcomeRefused          = "refused"
	OutcomeConnectError     = "connect_error"
	OutcomeNoMedia          = "no_media"
	OutcomeMediaStall       = "media_stall"
	OutcomeDisconnected     = "disconnected"
	OutcomeAbandoned        = "planned_abandon"
	OutcomePlannedDrop      = "planned_drop"
	OutcomeGeneratorLimited = "generator_limited"
	OutcomeCancelled        = "cancelled"
)

// CapacityRefusal is one capacity refusal as the client saw it (ADR-090).
type CapacityRefusal struct {
	At           time.Time `json:"at"`
	Status       int       `json:"status"`
	Code         string    `json:"code,omitempty"`
	RetryAfterMS int64     `json:"retry_after_ms,omitempty"`
}

// Result is one transport attempt. A fresh reconnect has the same index and a new attempt number.
type Result struct {
	Index   int `json:"index"`
	Attempt int `json:"attempt"`
	// CapacityRetries counts capacity refusals retried after their Retry-After (ADR-090).
	CapacityRetries int `json:"capacity_retries,omitempty"`
	// CapacityRefusals lists each capacity refusal the client received, in order.
	CapacityRefusals []CapacityRefusal `json:"capacity_refusals,omitempty"`
	// EdgeRetries counts upgrades refused before any session existed and retried at once with a
	// fresh grant (ADR-095).
	EdgeRetries int `json:"edge_retries,omitempty"`
	// AdmissionStatus is the HTTP status of a refused browser admission, when the page could
	// read it.
	AdmissionStatus int `json:"admission_status,omitempty"`
	// RetryAfterMS is a capacity refusal's suggested wait, reported by the browser client.
	RetryAfterMS  int64  `json:"retry_after_ms,omitempty"`
	SessionID     string `json:"session_id,omitempty"`
	ReplacementOf string `json:"replacement_of,omitempty"`
	StateLost     bool   `json:"state_lost,omitempty"`
	Outcome       string `json:"outcome"`
	Reason        string `json:"reason,omitempty"`
	// CloseStatus preserves the peer's WebSocket close code for fault qualification;
	// -1 means no close frame was received. It is recorded for disconnected trials.
	CloseStatus       int       `json:"close_status,omitempty"`
	ScheduledAt       time.Time `json:"scheduled_at,omitzero"`
	RequestedAt       time.Time `json:"requested_at,omitzero"`
	AdmittedAt        time.Time `json:"admitted_at,omitzero"`
	UpgradedAt        time.Time `json:"upgraded_at,omitzero"`
	PeerReadyAt       time.Time `json:"peer_ready_at,omitzero"`
	FirstInputAt      time.Time `json:"first_input_at,omitzero"`
	FirstMediaAt      time.Time `json:"first_media_at,omitzero"`
	ServiceEndedAt    time.Time `json:"service_ended_at,omitzero"`
	EndedAt           time.Time `json:"ended_at"`
	QueueWaitMS       float64   `json:"queue_wait_ms"`
	FirstMediaMS      float64   `json:"first_media_ms"`
	FirstUsefulMS     float64   `json:"first_useful_ms"`
	Sent              int       `json:"sent"`
	Received          int       `json:"received"`
	MaxGapMS          float64   `json:"max_gap_ms"`
	PlannedSeconds    float64   `json:"planned_seconds"`
	HealthySeconds    float64   `json:"healthy_seconds"`
	MissedSendTicks   int       `json:"missed_send_ticks,omitempty"`
	ControlChanges    int       `json:"decoded_color_changes,omitempty"`
	DecodedColors     []string  `json:"decoded_colors,omitempty"`
	ICECandidateType  string    `json:"ice_local_candidate_type,omitempty"`
	ICERelayProtocol  string    `json:"ice_relay_protocol,omitempty"`
	ExpectUnconnected bool      `json:"expect_unconnected,omitempty"`
	AttachDelayMS     int       `json:"requested_attach_delay_ms,omitempty"`
	ArrivalLatenessMS *float64  `json:"arrival_lateness_ms,omitempty"`
	Timing            *Timing   `json:"timing,omitempty"`
	// ServerSetupMS is the gateway's Server-Timing setup stages for this session, in
	// milliseconds, when the gateway answers with them (plan 24 A1).
	ServerSetupMS map[string]float64 `json:"server_setup_ms,omitempty"`
	sendLateness  *lateness
}

func (r Result) finish(outcome, reason string) Result {
	r.Outcome, r.Reason, r.EndedAt = outcome, reason, time.Now()
	return r
}

// Run preserves the legacy tenant workload entry point.
func Run(ctx context.Context, w Workload, key string) []Result {
	results, _ := Execute(ctx, w, key, nil)
	return results
}

func ms(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func dialLoadSocket(ctx context.Context, w Workload, key string, issue GrantIssuer) (*websocket.Conn, string, http.Header, error) {
	if issue != nil {
		return sessionclient.DialWebSocketHeader(ctx, w.GatewayURL, key)
	}
	client := *http.DefaultClient
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	authorization := ""
	if key != "" {
		authorization = "Bearer " + key
	}
	conn, response, err := websocket.Dial(ctx, w.GatewayURL, &websocket.DialOptions{
		HTTPClient: &client, HTTPHeader: sessionclient.AdmissionHeaders(ctx, authorization),
	})
	if err == nil {
		return conn, response.Header.Get("X-Semaphore-Session-ID"), response.Header, nil
	}
	if response != nil {
		return nil, "", nil, sessionclient.RefusalFrom(response)
	}
	if ctx.Err() != nil {
		return nil, "", nil, ctx.Err()
	}
	return nil, "", nil, errors.New("WebSocket connection failed")
}

// dialAttempt is one admission dial's outcome: the admitted session, how to release the
// transport without using it further, and the refusal error when it failed.
type dialAttempt struct {
	session string
	release func()
	err     error
	// setup is the gateway's reported setup stages for the admitted session, when it answers
	// with them (plan 24 A1).
	setup map[string]float64
}

// admissionDial performs one dial with the given one-use credential.
type admissionDial func(ctx context.Context, credential string) dialAttempt

// attemptAdmission dials with the session admission contract (ADR-095, ADR-090): each attempt
// spends its own grant, an edge refusal before any session existed retries at once with a
// fresh grant, and a capacity refusal retries after its Retry-After while the dial deadline
// allows. ok is false when the returned result already carries the failure; the credential is
// the one the admitted session spent.
func attemptAdmission(ctx context.Context, w Workload, key string, issue GrantIssuer, r Result, dial admissionDial) (Result, dialAttempt, string, bool) {
	edge := sessionclient.DefaultUpgradeRetry()
	var firstEdgeRefusal time.Time
	for {
		// A one-use grant is spent by a refused attempt, so each attempt issues its own.
		credential := key
		if issue != nil {
			var err error
			if credential, err = issue(ctx); err != nil {
				return r.finish(OutcomeConnectError, "session grant issuance failed"), dialAttempt{}, "", false
			}
		}
		attempt := dial(ctx, credential)
		if attempt.err == nil {
			return r, attempt, credential, true
		}
		var upgrade sessionclient.UpgradeError
		if !w.NoEdgeRetry && sessionclient.TransientRefusal(attempt.err) {
			// No session exists for this refusal (ADR-095): retry at once with a fresh grant.
			if firstEdgeRefusal.IsZero() {
				firstEdgeRefusal = time.Now()
			}
			_ = errors.As(attempt.err, &upgrade)
			deadline, _ := ctx.Deadline()
			if wait, ok := edge.Next(r.EdgeRetries, time.Since(firstEdgeRefusal), upgrade.RetryAfter, time.Until(deadline)); ok {
				r.EdgeRetries++
				select {
				case <-ctx.Done():
					return r.finish(OutcomeRefused, fmt.Sprintf("HTTP %d", upgrade.Status)), dialAttempt{}, "", false
				case <-time.After(wait):
				}
				continue
			}
			// The quick retries are spent: this is not a capacity refusal to wait out.
			return r.finish(OutcomeRefused, fmt.Sprintf("HTTP %d", upgrade.Status)), dialAttempt{}, "", false
		}
		if !errors.As(attempt.err, &upgrade) || (upgrade.Status != http.StatusServiceUnavailable && upgrade.Status != http.StatusTooManyRequests) {
			return r.finish(OutcomeConnectError, attempt.err.Error()), dialAttempt{}, "", false
		}
		r.CapacityRefusals = append(r.CapacityRefusals, CapacityRefusal{
			At: time.Now(), Status: upgrade.Status, Code: upgrade.Code, RetryAfterMS: upgrade.RetryAfter.Milliseconds(),
		})
		// Retry a capacity refusal after its Retry-After, while the dial deadline allows.
		deadline, _ := ctx.Deadline()
		if upgrade.RetryAfter <= 0 || time.Until(deadline) <= upgrade.RetryAfter {
			reason := fmt.Sprintf("HTTP %d", upgrade.Status)
			if upgrade.Code != "" {
				reason += " " + upgrade.Code
			}
			return r.finish(OutcomeRefused, reason), dialAttempt{}, "", false
		}
		r.CapacityRetries++
		select {
		case <-ctx.Done():
			return r.finish(OutcomeRefused, fmt.Sprintf("HTTP %d", upgrade.Status)), dialAttempt{}, "", false
		case <-time.After(upgrade.RetryAfter):
		}
	}
}

func webSocketAttempt(ctx context.Context, w Workload, key string, issue GrantIssuer, r Result, duration time.Duration, action behavior) Result {
	dial, cancel := context.WithTimeout(ctx, time.Duration(w.DialTimeoutS)*time.Second)
	defer cancel()
	r.RequestedAt = time.Now()
	var conn *websocket.Conn
	var id string
	r, attempt, credential, ok := attemptAdmission(dial, w, key, issue, r, func(ctx context.Context, oneUse string) dialAttempt {
		c, session, header, err := dialLoadSocket(ctx, w, oneUse, issue)
		if err != nil {
			return dialAttempt{err: err}
		}
		conn, id = c, session
		return dialAttempt{session: session, release: func() { _ = c.CloseNow() }, setup: parseServerSetup(header)}
	})
	if !ok {
		return r
	}
	cancel()
	defer func() { _ = conn.CloseNow() }()
	r.UpgradedAt, r.SessionID = time.Now(), id
	r.ServerSetupMS = attempt.setup
	if credential != "" {
		r.AdmittedAt = r.UpgradedAt
		r.QueueWaitMS = ms(r.UpgradedAt.Sub(r.RequestedAt))
	}
	if action == abandonSession {
		r.ServiceEndedAt = time.Now()
		_ = conn.Close(websocket.StatusNormalClosure, "planned load abandonment")
		return r.finish(OutcomeAbandoned, "client closed before sending probe input")
	}

	conn.SetReadLimit(64 << 20)
	prefix, _ := hex.DecodeString(w.Probe.FirstMedia.BinaryPrefixHex)
	step := time.Duration(w.Probe.CadenceMS) * time.Millisecond
	maxGap := time.Duration(w.Probe.MaxGapMS) * time.Millisecond
	serviceDeadline := r.UpgradedAt.Add(duration)
	var mu sync.Mutex
	var readErr error
	var lastUseful time.Time
	var echoSentAt time.Time
	var echoPayload []byte
	var echoKind websocket.MessageType
	if w.Probe.EchoTiming {
		r.Timing = new(Timing)
	}
	serviceStop := serviceDeadline
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for {
			kind, data, err := conn.Read(ctx)
			now := time.Now()
			mu.Lock()
			if err != nil {
				readErr = err
				mu.Unlock()
				return
			}
			if !now.After(serviceStop) {
				r.Received++
				if !echoSentAt.IsZero() && r.Timing.MatchedEchoMS == nil && kind == echoKind && bytes.Equal(data, echoPayload) {
					sample := ms(now.Sub(echoSentAt))
					r.Timing.MatchedEchoMS = &sample
				}
				if !r.FirstInputAt.IsZero() && matches(kind, data, prefix, w.Probe.FirstMedia.TextContains) {
					if lastUseful.IsZero() {
						r.FirstMediaAt = now
						r.FirstUsefulMS = max(0, ms(now.Sub(r.FirstInputAt)))
						r.FirstMediaMS = ms(now.Sub(r.UpgradedAt))
					} else {
						gap := now.Sub(lastUseful)
						r.MaxGapMS = max(r.MaxGapMS, ms(gap))
						if maxGap == 0 || gap <= maxGap {
							r.HealthySeconds += gap.Seconds()
						}
					}
					lastUseful = now
				}
			}
			mu.Unlock()
		}
	}()

	var pingDone chan *float64
	var stopPing context.CancelFunc
	if w.Probe.EchoTiming {
		var ping context.Context
		ping, stopPing = context.WithDeadline(ctx, minTime(time.Now().Add(time.Second), serviceDeadline))
		pingDone = make(chan *float64, 1)
		go func() {
			at := time.Now()
			var sample *float64
			if conn.Ping(ping) == nil {
				value := ms(time.Since(at))
				sample = &value
			}
			pingDone <- sample
		}()
	}
	send := func(m Message, media bool) error {
		binary, data, _ := m.payload()
		kind := websocket.MessageText
		if binary {
			kind = websocket.MessageBinary
		}
		call, cancel := context.WithDeadline(ctx, minTime(time.Now().Add(10*time.Second), serviceDeadline))
		defer cancel()
		mu.Lock()
		if media && w.Probe.EchoTiming && echoSentAt.IsZero() {
			// The first exact echo is unambiguous even if setup or untagged frames
			// match the workload's generic useful-output marker.
			data = append(data, ":"+rand.Text()...)
			echoKind, echoPayload, echoSentAt = kind, data, time.Now()
		}
		if r.FirstInputAt.IsZero() {
			r.FirstInputAt = time.Now()
		}
		mu.Unlock()
		err := conn.Write(call, kind, data)
		if err == nil {
			r.Sent++
		}
		return err
	}
	var sendErr error
	for _, m := range w.Probe.Setup {
		if sendErr = send(m, false); sendErr != nil {
			break
		}
	}
	hist := new(lateness)
	next := r.UpgradedAt.Add(step)
	for i := 0; sendErr == nil && next.Before(serviceDeadline); i++ {
		timer := time.NewTimer(max(0, time.Until(next)))
		select {
		case <-readDone:
			sendErr = errors.New("peer closed during load")
		case <-ctx.Done():
			sendErr = ctx.Err()
		case <-timer.C:
			now := time.Now()
			if !now.Before(serviceDeadline) {
				recordMissedSends(hist, &r, next, serviceDeadline, now, step)
			} else {
				// Count missed ticks and issue only the most recent due send.
				missed := int(now.Sub(next) / step)
				recordMissedSends(hist, &r, next, next.Add(time.Duration(missed)*step), now, step)
				next = next.Add(time.Duration(missed) * step)
				hist.record(now.Sub(next), 1)
				sendErr = send(w.Probe.Media[i%len(w.Probe.Media)], true)
			}
		}
		timer.Stop()
		if !time.Now().Before(serviceDeadline) && sendErr == nil {
			break
		}
		next = next.Add(step)
	}

	// A final partial cadence is part of the trial. Wait through it, unless the
	// peer already closed. The service timing excludes the close handshake.
	if sendErr == nil && time.Now().Before(serviceDeadline) {
		timer := time.NewTimer(time.Until(serviceDeadline))
		select {
		case <-readDone:
			sendErr = errors.New("peer closed during load")
		case <-ctx.Done():
			sendErr = ctx.Err()
		case <-timer.C:
		}
		timer.Stop()
	}
	r.ServiceEndedAt = minTime(time.Now(), serviceDeadline)
	mu.Lock()
	serviceStop = r.ServiceEndedAt
	mu.Unlock()
	if stopPing != nil {
		stopPing()
	}
	if action == dropSession {
		_ = conn.CloseNow()
	} else {
		_ = conn.Close(websocket.StatusNormalClosure, "load session complete")
	}
	<-readDone
	if pingDone != nil {
		r.Timing.WebSocketPeerRTTMS = <-pingDone
	}
	r.sendLateness = hist
	if !lastUseful.IsZero() && serviceStop.After(lastUseful) {
		gap := serviceStop.Sub(lastUseful)
		r.MaxGapMS = max(r.MaxGapMS, ms(gap))
		if maxGap == 0 || gap <= maxGap {
			r.HealthySeconds += gap.Seconds()
		}
	}

	switch {
	case sendErr != nil:
		r.CloseStatus = int(websocket.CloseStatus(readErr))
		_, reason := sessionclient.CloseOutcome(readErr)
		return r.finish(OutcomeDisconnected, reason)
	case r.FirstMediaAt.IsZero():
		return r.finish(OutcomeNoMedia, "no frame matched first_media after input")
	case maxGap > 0 && r.MaxGapMS > float64(w.Probe.MaxGapMS):
		return r.finish(OutcomeMediaStall, "useful media gap exceeded max_gap_ms")
	case action == dropSession:
		r.PlannedSeconds = duration.Seconds()
		return r.finish(OutcomePlannedDrop, "client dropped transport before fresh reconnect")
	default:
		return r.finish(OutcomeOK, "")
	}
}

// Count scheduled sends that were skipped while the generator was late. Aggregate all
// delays above the histogram's ceiling without visiting every overdue tick.
func recordMissedSends(hist *lateness, r *Result, next, end, now time.Time, cadence time.Duration) {
	if !next.Before(end) {
		return
	}
	n := int((end.Sub(next)-1)/cadence) + 1
	bulk := 0
	if delay := now.Sub(next); delay >= time.Second {
		bulk = min(n, int((delay-time.Second)/cadence)+1)
	}
	hist.record(time.Second, bulk)
	for i := bulk; i < n; i++ {
		hist.record(now.Sub(next.Add(time.Duration(i)*cadence)), 1)
	}
	r.MissedSendTicks += n
}

func matches(kind websocket.MessageType, data, prefix []byte, text string) bool {
	if len(prefix) > 0 {
		return kind == websocket.MessageBinary && bytes.HasPrefix(data, prefix)
	}
	return kind == websocket.MessageText && strings.Contains(string(data), text)
}

// matchesChunk reports whether one streamed answer chunk counts as useful output.
func matchesChunk(data []byte, prefix []byte, text string) bool {
	if len(prefix) > 0 {
		return bytes.HasPrefix(data, prefix)
	}
	return strings.Contains(string(data), text)
}

// streamHeaderWait bounds the wait for a streaming answer's headers only when the dial has no
// deadline; with one, the dial deadline is the bound.
var streamHeaderWait = 10 * time.Second

// streamDial opens one streaming request. The request lives on requestCtx — an admitted
// stream must survive the dial phase's deadline — while headerTimeout bounds the wait for
// the app's answer, as the WebSocket handshake deadline bounds its dial.
func streamDial(requestCtx context.Context, w Workload, credential, contentType string, body []byte, headerTimeout time.Duration) (*http.Response, string, error) {
	u, err := url.Parse(w.GatewayURL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		(u.Scheme != "https" && (u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback())) {
		return nil, "", errors.New("gateway must use https or numeric loopback http")
	}
	request, err := http.NewRequestWithContext(requestCtx, http.MethodPost, u.String(), bytes.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	authorization := "Bearer " + credential
	if w.directArm {
		authorization = "" // the raw container knows nothing of the platform
	}
	request.Header = sessionclient.AdmissionHeaders(requestCtx, authorization)
	request.Header.Set("Content-Type", contentType)
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return nil, "", errors.New("streaming load requires an HTTP transport with header timeout support")
	}
	transport := base.Clone()
	transport.ResponseHeaderTimeout = max(headerTimeout, time.Millisecond)
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport:     transport,
	}
	defer client.CloseIdleConnections()
	response, err := client.Do(request)
	if err != nil {
		if requestCtx.Err() != nil {
			return nil, "", requestCtx.Err()
		}
		return nil, "", errors.New("could not reach the streaming session endpoint")
	}
	if w.directArm {
		if response.StatusCode < 200 || response.StatusCode > 299 {
			_ = response.Body.Close()
			return nil, "", fmt.Errorf("the direct streaming endpoint answered HTTP %d", response.StatusCode)
		}
		return response, "", nil
	}
	id := response.Header.Get("X-Semaphore-Session-ID")
	if !appcontrol.ValidSessionID(id) {
		// The platform refused before the app answered; an app answer always names its session.
		refused := sessionclient.RefusalFrom(response)
		if refused.Status == 0 {
			return nil, "", errors.New("the gateway returned no session and no refusal")
		}
		return nil, "", refused
	}
	return response, id, nil
}

// httpStreamAttempt runs one admitted streaming HTTP request as a load session (CORE-03f):
// it sends the probe's one request, reads the answer's chunks until the planned seconds or the
// stream's own end, and records first-chunk and gap observations without parsing bytes.
func httpStreamAttempt(ctx context.Context, w Workload, key string, issue GrantIssuer, r Result, duration time.Duration, action behavior) Result {
	dial, cancel := context.WithTimeout(ctx, time.Duration(w.DialTimeoutS)*time.Second)
	defer cancel()
	r.RequestedAt = time.Now()
	binary, body, err := w.Probe.Request.payload()
	if err != nil {
		return r.finish(OutcomeConnectError, err.Error())
	}
	contentType := "application/octet-stream"
	if !binary {
		contentType = "application/json"
	}
	// The streaming request must outlive the dial deadline: it lives on its own context,
	// cancelled when the attempt ends, while the response-header wait is bounded per dial.
	requestCtx, requestCancel := context.WithCancel(ctx)
	defer requestCancel()
	var response *http.Response
	// sentAt is the admitted attempt's request send: time to first token starts there.
	var sentAt time.Time
	r, attempt, credential, ok := attemptAdmission(dial, w, key, issue, r, func(dctx context.Context, oneUse string) dialAttempt {
		sentAt = time.Now()
		// The gateway holds an admitted request while the app (re)starts, up to the max-wait
		// this client sends (AdmissionHeaders), so the answer may come late: wait for it until
		// the dial deadline, as the WebSocket handshake does. A fixed cap abandoned requests
		// the gateway then admitted, leaving unattributed usage (plan-23 bench-llm-recycle).
		headerTimeout := streamHeaderWait
		if deadline, has := dctx.Deadline(); has {
			headerTimeout = time.Until(deadline)
		}
		answer, session, err := streamDial(requestCtx, w, oneUse, contentType, body, headerTimeout)
		if err != nil {
			return dialAttempt{err: err}
		}
		response = answer
		return dialAttempt{session: session, release: func() { _ = answer.Body.Close() }, setup: parseServerSetup(answer.Header)}
	})
	if !ok {
		return r
	}
	cancel()
	defer attempt.release()
	r.UpgradedAt, r.SessionID = time.Now(), attempt.session
	r.ServerSetupMS = attempt.setup
	if credential != "" {
		r.AdmittedAt = r.UpgradedAt
		r.QueueWaitMS = ms(r.UpgradedAt.Sub(r.RequestedAt))
	}
	if action == abandonSession {
		r.ServiceEndedAt = time.Now()
		return r.finish(OutcomeAbandoned, "client closed before reading the stream")
	}
	// The request is the session's one input, sent at sentAt; the answer's chunks are its
	// media. An HTTP server may send its headers with the first chunk (vLLM does), so timing
	// from the headers read ~0.02 ms first media (Plan 31 M0 curves): time from the send.
	r.FirstInputAt = sentAt
	r.Sent = 1
	prefix, _ := hex.DecodeString(w.Probe.FirstMedia.BinaryPrefixHex)
	contains := w.Probe.FirstMedia.TextContains
	maxGap := time.Duration(w.Probe.MaxGapMS) * time.Millisecond
	serviceDeadline := r.UpgradedAt.Add(duration)
	var events sseCounter
	if w.Probe.StreamTiming {
		r.Timing = new(Timing)
	}
	type readChunk struct {
		data []byte
		err  error
	}
	reads := make(chan readChunk, 1)
	go func() {
		buffer := make([]byte, 32*1024)
		for {
			n, err := response.Body.Read(buffer)
			var data []byte
			if n > 0 {
				data = make([]byte, n)
				copy(data, buffer[:n])
			}
			reads <- readChunk{data: data, err: err}
			if err != nil {
				return
			}
		}
	}()
	var lastUseful time.Time
	var readErr error
	serviceTimer := time.NewTimer(duration)
	defer serviceTimer.Stop()
	for {
		select {
		case c := <-reads:
			now := time.Now()
			if len(c.data) > 0 && !now.After(serviceDeadline) {
				r.Received++
				if r.Timing != nil {
					events.feed(c.data, now)
				}
				if matchesChunk(c.data, prefix, contains) {
					if lastUseful.IsZero() {
						if r.Timing != nil {
							ttft := ms(now.Sub(sentAt))
							r.Timing.TTFTMS = &ttft
						}
						r.FirstMediaAt = now
						r.FirstUsefulMS = max(0, ms(now.Sub(r.FirstInputAt)))
						r.FirstMediaMS = ms(now.Sub(sentAt))
					} else {
						gap := now.Sub(lastUseful)
						r.MaxGapMS = max(r.MaxGapMS, ms(gap))
						if maxGap == 0 || gap <= maxGap {
							r.HealthySeconds += gap.Seconds()
						}
					}
					lastUseful = now
				}
			}
			if c.err == nil {
				continue
			}
			readErr = c.err
			r.ServiceEndedAt = minTime(now, serviceDeadline)
		case <-serviceTimer.C:
			r.ServiceEndedAt = minTime(time.Now(), serviceDeadline)
		case <-ctx.Done():
			r.ServiceEndedAt = minTime(time.Now(), serviceDeadline)
			readErr = ctx.Err()
		}
		break
	}
	// Closing the body ends a stalled upstream read and finishes the reader goroutine.
	_ = response.Body.Close()
	if r.Timing != nil {
		r.Timing.StreamEvents, r.Timing.StreamEventsPerS = events.events, events.rate()
		r.Timing.StreamSpanMS = events.spanMS()
	}
	if !lastUseful.IsZero() && r.ServiceEndedAt.After(lastUseful) {
		gap := r.ServiceEndedAt.Sub(lastUseful)
		r.MaxGapMS = max(r.MaxGapMS, ms(gap))
		if maxGap == 0 || gap <= maxGap {
			r.HealthySeconds += gap.Seconds()
		}
	}
	r.EndedAt = time.Now()
	switch {
	case errors.Is(readErr, context.Canceled):
		return r.finish(OutcomeCancelled, "run cancelled during the stream")
	case readErr != nil && !errors.Is(readErr, io.EOF):
		return r.finish(OutcomeDisconnected, "the stream ended unexpectedly")
	case r.FirstMediaAt.IsZero():
		return r.finish(OutcomeNoMedia, "no answer chunk matched first_media")
	case maxGap > 0 && r.MaxGapMS > float64(w.Probe.MaxGapMS):
		return r.finish(OutcomeMediaStall, "useful media gap exceeded max_gap_ms")
	}
	return r.finish(OutcomeOK, "")
}
