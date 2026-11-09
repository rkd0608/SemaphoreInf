package loadtest

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

// Outcomes. Every non-ok outcome carries a reason (ADR-062).
const (
	OutcomeOK           = "ok"
	OutcomeRefused      = "refused"
	OutcomeConnectError = "connect_error"
	OutcomeNoMedia      = "no_media"
	OutcomeMediaStall   = "media_stall"
	OutcomeDisconnected = "disconnected"
)

// Result is one session's measured lifecycle.
type Result struct {
	Index        int       `json:"index"`
	SessionID    string    `json:"session_id,omitempty"`
	Outcome      string    `json:"outcome"`
	Reason       string    `json:"reason,omitempty"`
	RequestedAt  time.Time `json:"requested_at"`
	UpgradedAt   time.Time `json:"upgraded_at,omitzero"`
	FirstMediaAt time.Time `json:"first_media_at,omitzero"`
	EndedAt      time.Time `json:"ended_at"`
	QueueWaitMS  float64   `json:"queue_wait_ms"`
	FirstMediaMS float64   `json:"first_media_ms"`
	Sent         int       `json:"sent"`
	Received     int       `json:"received"`
	MaxGapMS     float64   `json:"max_gap_ms"`
}

// Run executes the workload with bounded concurrency and a fixed arrival interval.
func Run(ctx context.Context, w Workload, key string) []Result {
	results := make([]Result, w.Sessions)
	slots := make(chan struct{}, w.Concurrency)
	var wg sync.WaitGroup
	for i := 0; i < w.Sessions; i++ {
		select {
		case <-ctx.Done():
			for j := i; j < w.Sessions; j++ {
				results[j] = Result{Index: j, Outcome: OutcomeConnectError, Reason: "run cancelled before start"}
			}
			wg.Wait()
			return results
		case slots <- struct{}{}:
		}
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			defer func() { <-slots }()
			results[i] = session(ctx, w, key, i)
		}(i)
		if w.ArrivalIntervalMS > 0 && i < w.Sessions-1 {
			time.Sleep(time.Duration(w.ArrivalIntervalMS) * time.Millisecond)
		}
	}
	wg.Wait()
	return results
}

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func session(ctx context.Context, w Workload, key string, index int) Result {
	r := Result{Index: index, RequestedAt: time.Now()}
	finish := func(outcome, reason string) Result {
		r.Outcome, r.Reason, r.EndedAt = outcome, reason, time.Now()
		return r
	}
	dial, cancel := context.WithTimeout(ctx, time.Duration(w.DialTimeoutS)*time.Second)
	conn, resp, err := websocket.Dial(dial, w.GatewayURL, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + key}}})
	cancel()
	if err != nil {
		if resp != nil && (resp.StatusCode == http.StatusServiceUnavailable || resp.StatusCode == http.StatusTooManyRequests) {
			return finish(OutcomeRefused, resp.Status)
		}
		return finish(OutcomeConnectError, err.Error())
	}
	defer func() { _ = conn.CloseNow() }()
	conn.SetReadLimit(64 << 20)
	r.UpgradedAt, r.SessionID = time.Now(), resp.Header.Get("X-Semaphore-Session-ID")
	r.QueueWaitMS = ms(r.UpgradedAt.Sub(r.RequestedAt))
	prefix, _ := hex.DecodeString(w.Probe.FirstMedia.BinaryPrefixHex)

	var mu sync.Mutex
	var readErr error
	var lastRecv time.Time
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		var last time.Time
		for {
			kind, data, err := conn.Read(ctx)
			now := time.Now()
			mu.Lock()
			if err != nil {
				readErr = err
				mu.Unlock()
				return
			}
			r.Received++
			if r.FirstMediaAt.IsZero() && matches(kind, data, prefix, w.Probe.FirstMedia.TextContains) {
				r.FirstMediaAt = now
				r.FirstMediaMS = ms(now.Sub(r.UpgradedAt))
			}
			if !r.FirstMediaAt.IsZero() && !last.IsZero() {
				r.MaxGapMS = max(r.MaxGapMS, ms(now.Sub(last)))
			}
			last, lastRecv = now, now
			mu.Unlock()
		}
	}()

	send := func(m Message) error {
		binary, data, _ := m.payload()
		kind := websocket.MessageText
		if binary {
			kind = websocket.MessageBinary
		}
		call, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		err := conn.Write(call, kind, data)
		if err == nil {
			mu.Lock()
			r.Sent++
			mu.Unlock()
		}
		return err
	}
	var sendErr error
	for _, m := range w.Probe.Setup {
		if sendErr = send(m); sendErr != nil {
			break
		}
	}
	deadline := r.UpgradedAt.Add(time.Duration(w.SessionSeconds * float64(time.Second)))
	ticker := time.NewTicker(time.Duration(w.Probe.CadenceMS) * time.Millisecond)
	defer ticker.Stop()
	for i := 0; sendErr == nil && time.Now().Before(deadline); i++ {
		select {
		case <-readDone:
			sendErr = errors.New("server closed the session")
		case <-ctx.Done():
			sendErr = ctx.Err()
		case <-ticker.C:
			sendErr = send(w.Probe.Media[i%len(w.Probe.Media)])
		}
	}
	sendingStopped := time.Now()
	_ = conn.Close(websocket.StatusNormalClosure, "load session complete")
	select {
	case <-readDone:
	case <-time.After(3 * time.Second):
	}
	mu.Lock()
	defer mu.Unlock()
	// Trailing silence counts: a model that stops sending before the session ends has stalled
	// even though no later frame arrives to close the gap.
	if !r.FirstMediaAt.IsZero() && sendingStopped.After(lastRecv) {
		r.MaxGapMS = max(r.MaxGapMS, ms(sendingStopped.Sub(lastRecv)))
	}
	early := sendErr != nil
	if early {
		reason := sendErr.Error()
		if readErr != nil && websocket.CloseStatus(readErr) != -1 {
			reason = "closed by peer: " + websocket.CloseStatus(readErr).String()
		}
		return finish(OutcomeDisconnected, reason)
	}
	if r.FirstMediaAt.IsZero() {
		return finish(OutcomeNoMedia, "no frame matched first_media")
	}
	if w.Probe.MaxGapMS > 0 && r.MaxGapMS > float64(w.Probe.MaxGapMS) {
		return finish(OutcomeMediaStall, "receive gap exceeded max_gap_ms")
	}
	return finish(OutcomeOK, "")
}

func matches(kind websocket.MessageType, data, prefix []byte, text string) bool {
	if len(prefix) > 0 {
		return kind == websocket.MessageBinary && bytes.HasPrefix(data, prefix)
	}
	return kind == websocket.MessageText && strings.Contains(string(data), text)
}
