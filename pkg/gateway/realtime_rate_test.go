package gateway

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/realtime/realtimetest"
)

// memLimiter is a shared token bucket store in memory: no refill, so a burst is the whole
// allowance, which keeps the tests exact.
type memLimiter struct {
	mu   sync.Mutex
	used map[string]int
	keys []string
	fail error
}

func (m *memLimiter) TakeRateToken(_ context.Context, bucket string, _, burst int) (bool, time.Duration, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail != nil {
		return false, 0, m.fail
	}
	if m.used == nil {
		m.used = map[string]int{}
	}
	m.keys = append(m.keys, bucket)
	if m.used[bucket] >= burst {
		return false, 3 * time.Second, nil
	}
	m.used[bucket]++
	return true, 0, nil
}

// An organization over its shared session rate is refused 429 rate_limit_exceeded with the
// limiter's Retry-After; the raw key never names a bucket.
func TestRealtimeSharedOrgSessionRate(t *testing.T) {
	lim := &memLimiter{}
	f := newRTFixture(t, func(c *RealtimeConfig) {
		c.RateLimiter, c.OrgSessionsPerMinute, c.OrgSessionBurst = lim, 60, 1
	})
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	defer c.CloseNow()
	_, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	if err == nil {
		t.Fatal("second session admitted past the org rate")
	}
	status, code, _ := rtErrorBody(t, resp)
	if status != http.StatusTooManyRequests || code != "rate_limit_exceeded" || resp.Header.Get("Retry-After") != "3" {
		t.Fatalf("%d %s retry %q", status, code, resp.Header.Get("Retry-After"))
	}
	for _, k := range lim.keys {
		if k == "session:key:"+rtKey {
			t.Fatal("raw key used as a bucket name")
		}
	}
}

// The per-key rate counts each credential on its own.
func TestRealtimeSharedKeySessionRate(t *testing.T) {
	lim := &memLimiter{}
	f := newRTFixture(t, func(c *RealtimeConfig) {
		c.RateLimiter, c.KeySessionsPerMinute, c.KeySessionBurst = lim, 60, 1
	})
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	defer c.CloseNow()
	if _, resp, err := f.dial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey)); err == nil {
		t.Fatal("admitted past the key rate")
	} else if status, code, _ := rtErrorBody(t, resp); status != 429 || code != "rate_limit_exceeded" {
		t.Fatalf("%d %s", status, code)
	}
}

// Mints spend the org's mint bucket.
func TestRealtimeSharedMintRate(t *testing.T) {
	lim := &memLimiter{}
	f := newRTFixture(t, func(c *RealtimeConfig) {
		withGrants(c)
		c.RateLimiter, c.OrgMintsPerMinute, c.OrgMintBurst = lim, 60, 1
	})
	body := `{"session": {"type": "realtime", "model": "qwen/qwen3-omni"}}`
	if got := f.mint(t, rtKey, body); got.status != http.StatusCreated {
		t.Fatalf("first mint %d %s", got.status, got.rawBody)
	}
	if got := f.mint(t, rtKey, body); got.status != http.StatusTooManyRequests || got.code != "rate_limit_exceeded" {
		t.Fatalf("second mint %d %s", got.status, got.rawBody)
	}
}

// A limiter that cannot answer lets the session through.
func TestRealtimeSharedRateFailsOpen(t *testing.T) {
	lim := &memLimiter{fail: errors.New("db down")}
	f := newRTFixture(t, func(c *RealtimeConfig) {
		c.RateLimiter, c.OrgSessionsPerMinute, c.OrgSessionBurst = lim, 60, 1
	})
	c := f.mustDial(t, "?model=qwen/qwen3-omni", keyHeader(rtKey))
	c.CloseNow()
}

// A rate without a burst or a limiter is a configuration error.
func TestRealtimeSharedRateConfigValidated(t *testing.T) {
	for _, tweak := range []func(*RealtimeConfig){
		func(c *RealtimeConfig) { c.OrgSessionsPerMinute = 10 },
		func(c *RealtimeConfig) { c.RateLimiter, c.KeySessionsPerMinute = &memLimiter{}, 10 },
		func(c *RealtimeConfig) { c.RateLimiter, c.OrgMintBurst = &memLimiter{}, -1 },
	} {
		cfg := RealtimeConfig{Proxy: &AppProxy{}, Credentials: &rtCredentials{}, Resolver: &realtimetest.Resolver{}}
		tweak(&cfg)
		if _, err := NewRealtimeProxy(cfg); err == nil || !strings.Contains(err.Error(), "shared rate") {
			t.Fatalf("bad shared rate: %v", err)
		}
	}
}
