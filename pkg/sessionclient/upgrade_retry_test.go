package sessionclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

func TestTransientRefusalOnlyWhenNoSessionExists(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"balancer 502", UpgradeError{Status: http.StatusBadGateway}, true},
		{"draining 503", UpgradeError{Status: http.StatusServiceUnavailable, RetryAfter: time.Second}, true},
		{"admitted then refused", UpgradeError{Status: http.StatusServiceUnavailable, SessionID: strings.Repeat("a", 32)}, false},
		{"capacity refusal", UpgradeError{Status: http.StatusServiceUnavailable, Code: appcontrol.CapacityBusy}, false},
		{"queue full", UpgradeError{Status: http.StatusTooManyRequests}, false},
		{"state lost", UpgradeError{Status: http.StatusGone}, false},
		{"unauthorized", UpgradeError{Status: http.StatusUnauthorized}, false},
		{"not an upgrade refusal", errors.New("dns"), false},
	}
	for _, c := range cases {
		if got := TransientRefusal(c.err); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func TestUpgradeRetryScheduleIsJitteredAndBounded(t *testing.T) {
	for _, jitter := range []float64{0, 0.5, 0.999} {
		p := UpgradeRetry{Tries: 3, Budget: 5 * time.Second, Base: 300 * time.Millisecond, rand: func() float64 { return jitter }}
		var total time.Duration
		retries := 0
		for {
			d, ok := p.Next(retries, total, 0, 0)
			if !ok {
				break
			}
			if d < 150*time.Millisecond {
				t.Fatalf("jitter %v retry %d: delay %v under half the base", jitter, retries, d)
			}
			total += d
			retries++
		}
		if retries == 0 || retries > 3 || total > 5*time.Second {
			t.Fatalf("jitter %v: %d retries over %v", jitter, retries, total)
		}
	}
	p := DefaultUpgradeRetry()
	// A caller's deadline closer than the next delay ends the retries.
	if _, ok := p.Next(0, 0, 0, 100*time.Millisecond); ok {
		t.Fatal("retried past the caller's deadline")
	}
	// A Retry-After longer than the delay is honored when it fits, final when it does not.
	if d, ok := p.Next(0, 0, 2*time.Second, time.Minute); !ok || d != 2*time.Second {
		t.Fatalf("Retry-After 2s: %v %v", d, ok)
	}
	if _, ok := p.Next(0, 0, 20*time.Second, time.Minute); ok {
		t.Fatal("Retry-After beyond the budget retried")
	}
}

// edge refuses the first refusals upgrades the way a balancer in front of a dead gateway
// does, then serves an echo app. It records each grant it saw.
type edge struct {
	mu       sync.Mutex
	refusals int
	status   int
	session  string
	grants   []string
}

func (e *edge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	e.mu.Lock()
	e.grants = append(e.grants, r.Header.Get("Authorization"))
	refuse := len(e.grants) <= e.refusals
	e.mu.Unlock()
	if refuse {
		if e.session != "" {
			w.Header().Set("X-Semaphore-Session-ID", e.session)
		}
		http.Error(w, "bad gateway", e.status)
		return
	}
	w.Header().Set("X-Semaphore-Session-ID", strings.Repeat("c", 32))
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func grants() func(context.Context) (string, error) {
	var mu sync.Mutex
	n := 0
	return func(context.Context) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		n++
		return appcontrol.SessionGrantPrefix + strings.Repeat(string(rune('0'+n)), 64), nil
	}
}

func TestDialWebSocketRetryingUsesAFreshGrantEachTry(t *testing.T) {
	e := &edge{refusals: 2, status: http.StatusBadGateway}
	server := httptest.NewServer(e)
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	conn, id, retries, err := DialWebSocketRetrying(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", grants())
	if err != nil {
		t.Fatal(err)
	}
	_ = conn.CloseNow()
	if id != strings.Repeat("c", 32) || retries != 2 {
		t.Fatalf("id %q retries %d", id, retries)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	seen := map[string]bool{}
	for _, g := range e.grants {
		if seen[g] {
			t.Fatalf("grant reused: %v", e.grants)
		}
		seen[g] = true
	}
}

func TestDialWebSocketRetryingStopsOnARefusalThatNamesASession(t *testing.T) {
	e := &edge{refusals: 5, status: http.StatusServiceUnavailable, session: strings.Repeat("d", 32)}
	server := httptest.NewServer(e)
	defer server.Close()
	_, _, retries, err := DialWebSocketRetrying(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", grants())
	var refused UpgradeError
	if !errors.As(err, &refused) || refused.SessionID != strings.Repeat("d", 32) || retries != 0 {
		t.Fatalf("refusal %+v retries %d err %v", refused, retries, err)
	}
}

func TestDialWebSocketRetryingGivesUpWithinItsBudget(t *testing.T) {
	e := &edge{refusals: 100, status: http.StatusBadGateway}
	server := httptest.NewServer(e)
	defer server.Close()
	started := time.Now()
	_, _, retries, err := DialWebSocketRetrying(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", grants())
	if !TransientRefusal(err) || retries < 1 || retries > 10 {
		t.Fatalf("retries %d err %v", retries, err)
	}
	if elapsed := time.Since(started); elapsed > 16*time.Second {
		t.Fatalf("gave up after %v", elapsed)
	}
}

// M0 held a gateway down for 8s. Every jitter extreme must still schedule a probe
// after that window, while a Retry-After and the caller's shorter deadline remain binding.
func TestDefaultUpgradeRetrySurvivesEightSecondEdgeOutage(t *testing.T) {
	for _, jitter := range []float64{0, 0.5, 0.999} {
		p := DefaultUpgradeRetry()
		p.rand = func() float64 { return jitter }
		spent := time.Duration(0)
		attempts := 0
		for ; spent < 8*time.Second; attempts++ {
			wait, ok := p.Next(attempts, spent, 0, 30*time.Second-spent)
			if !ok {
				t.Fatalf("jitter %v gave up after %v, %d tries", jitter, spent, attempts)
			}
			if wait > 2*time.Second {
				t.Fatal("uncapped backoff", wait)
			}
			spent += wait
		}
		if spent > p.Budget || attempts > p.Tries {
			t.Fatal("unbounded retry", spent, attempts)
		}
	}
}

func TestDialWebSocketRetryingRecoversAfterEightSecondOutage(t *testing.T) {
	started := time.Now()
	var mu sync.Mutex
	seen := map[string]bool{}
	duplicate := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		token := r.Header.Get("Authorization")
		duplicate = duplicate || seen[token]
		seen[token] = true
		mu.Unlock()
		if time.Since(started) < 8*time.Second {
			http.Error(w, "temporarily no healthy target", 502)
			return
		}
		w.Header().Set("X-Semaphore-Session-ID", strings.Repeat("e", 32))
		c, err := websocket.Accept(w, r, nil)
		if err == nil {
			_ = c.CloseNow()
		}
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
	defer cancel()
	c, id, retries, err := DialWebSocketRetrying(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", grants())
	if err != nil {
		t.Fatal(err)
	}
	_ = c.CloseNow()
	mu.Lock()
	defer mu.Unlock()
	if id != strings.Repeat("e", 32) || retries < 1 || duplicate {
		t.Fatal("unsafe recovery", id, retries, duplicate)
	}
}
