package main

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/realtime"
)

// realtimeServices builds Plan 39 R4's model resolver and session billing for the /v1/realtime
// front door. It is nil until R4 registers it, so --realtime refuses to start rather than
// serve catalog sessions that nothing resolves or bills.
var realtimeServices func(*appdir.Store) (realtime.Resolver, realtime.SessionBilling, error)

var errRealtimeUnavailable = errors.New("--realtime needs the model resolver and session billing (Plan 39 R4), which this build does not include")

// newRealtimeFrontDoor builds the off-by-default /v1/realtime front door (ADR-151) over proxy.
// Client secrets are minted and redeemed through the directory's session grants.
func newRealtimeFrontDoor(store *appdir.Store, proxy *gateway.AppProxy) (*gateway.RealtimeProxy, error) {
	if realtimeServices == nil {
		return nil, errRealtimeUnavailable
	}
	resolver, billing, err := realtimeServices(store)
	if err != nil {
		return nil, fmt.Errorf("realtime services: %w", err)
	}
	creds := appdir.RealtimeCredentials{Store: store}
	cfg := gateway.RealtimeConfig{
		Proxy: proxy, Credentials: creds, Grants: creds, Resolver: resolver, Billing: billing, Readiness: creds,
	}
	// The per-network playground limit needs the client's address from the trusted load
	// balancer in front of the gateway (an ALB appends it to X-Forwarded-For). Unset, the
	// limit is off: every peer would be the balancer.
	if header := os.Getenv("SEMA_REALTIME_CLIENT_IP_HEADER"); header != "" {
		cfg.ClientIP = gateway.ForwardedClientIP(header)
	}
	// Browser access for the console's test mode when it is served from another origin.
	origins, err := gateway.ParseRealtimeCORSOrigins(os.Getenv("SEMA_REALTIME_CORS_ORIGINS"))
	if err != nil {
		return nil, fmt.Errorf("SEMA_REALTIME_CORS_ORIGINS: %w", err)
	}
	cfg.CORSOrigins = origins
	if err := realtimeAccrualPolicy(&cfg, os.Getenv); err != nil {
		return nil, err
	}
	if err := realtimeRateLimits(&cfg, store, os.Getenv); err != nil {
		return nil, err
	}
	// Optional R4 pieces, found on what realtimeServices returns: the start ledger (R4-catalog)
	// and the test-mode ledger (R4-billing). Without them cold models admit as capacity allows
	// and test sessions are unmetered.
	for _, part := range []any{resolver, billing} {
		if starts, ok := part.(realtime.StartRequests); ok && cfg.Starts == nil {
			cfg.Starts = starts
		}
	}
	if test, ok := billing.(interface {
		TestModeBilling() realtime.SessionBilling
	}); ok {
		cfg.TestBilling = test.TestModeBilling()
	}
	return gateway.NewRealtimeProxy(cfg)
}

// realtimeAccrualPolicy reads the accrual failure policy (hardening C9). Unset keeps today's:
// strict sessions are cut after three failed accruals, paying sessions run on.
//
//	SEMA_REALTIME_STRICT_ACCRUAL_TOLERANCE    how long a strict session's accruals may fail (e.g. 2m)
//	SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP    failed accruals in a row that end a paying session
//	SEMA_REALTIME_PAID_ACCRUAL_FAILURE_WINDOW and for at least this long (e.g. 5m)
func realtimeAccrualPolicy(cfg *gateway.RealtimeConfig, getenv func(string) string) error {
	durations := []struct {
		name  string
		value *time.Duration
	}{
		{"SEMA_REALTIME_STRICT_ACCRUAL_TOLERANCE", &cfg.StrictAccrualTolerance},
		{"SEMA_REALTIME_PAID_ACCRUAL_FAILURE_WINDOW", &cfg.PaidAccrualFailureWindow},
	}
	for _, d := range durations {
		raw := getenv(d.name)
		if raw == "" {
			continue
		}
		v, err := time.ParseDuration(raw)
		if err != nil || v < 0 || v > time.Hour {
			return fmt.Errorf("%s: want a duration from 0 to 1h, got %q", d.name, raw)
		}
		*d.value = v
	}
	if raw := getenv("SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 || v > 1000 {
			return fmt.Errorf("SEMA_REALTIME_PAID_ACCRUAL_FAILURE_CAP: want 0 to 1000, got %q", raw)
		}
		cfg.PaidAccrualFailureCap = v
	}
	return nil
}

// realtimeRateLimits reads the shared (Postgres, migration 0126) rate limits, each as
// "<per minute>/<burst>". Unset leaves that limit off, as today.
//
//	SEMA_REALTIME_ORG_SESSION_RATE  admissions per payer organization, e.g. 120/30
//	SEMA_REALTIME_KEY_SESSION_RATE  admissions per API key or grant, e.g. 60/10
//	SEMA_REALTIME_ORG_MINT_RATE     client-secret mints per organization, e.g. 600/100
func realtimeRateLimits(cfg *gateway.RealtimeConfig, limiter realtime.RateLimiter, getenv func(string) string) error {
	limits := []struct {
		name        string
		rate, burst *int
	}{
		{"SEMA_REALTIME_ORG_SESSION_RATE", &cfg.OrgSessionsPerMinute, &cfg.OrgSessionBurst},
		{"SEMA_REALTIME_KEY_SESSION_RATE", &cfg.KeySessionsPerMinute, &cfg.KeySessionBurst},
		{"SEMA_REALTIME_ORG_MINT_RATE", &cfg.OrgMintsPerMinute, &cfg.OrgMintBurst},
	}
	for _, l := range limits {
		raw := getenv(l.name)
		if raw == "" {
			continue
		}
		rate, burst, ok := strings.Cut(raw, "/")
		r, err1 := strconv.Atoi(rate)
		b, err2 := strconv.Atoi(burst)
		if !ok || err1 != nil || err2 != nil || r < 1 || r > 100_000 || b < 1 || b > 100_000 {
			return fmt.Errorf("%s: want <per minute>/<burst>, each 1-100000, got %q", l.name, raw)
		}
		*l.rate, *l.burst = r, b
		cfg.RateLimiter = limiter
	}
	return nil
}

// enableConsoleFunnel turns on the console's funnel beacon when SEMA_CONSOLE_FUNNEL=1 (off by
// default). Events go to the app_events outbox, which the telemetry shipper copies on.
func enableConsoleFunnel(server *appapi.Server, getenv func(string) string) error {
	if getenv("SEMA_CONSOLE_FUNNEL") != "1" {
		return nil
	}
	return server.EnableConsoleFunnel()
}

// enableRealtimePlayground turns on the console's playground secrets when
// SEMA_REALTIME_PLAYGROUND=1 (off by default). It needs the same R4 resolver as --realtime.
func enableRealtimePlayground(server *appapi.Server, store *appdir.Store, getenv func(string) string) error {
	if getenv("SEMA_REALTIME_PLAYGROUND") != "1" {
		return nil
	}
	if realtimeServices == nil {
		return errors.New("SEMA_REALTIME_PLAYGROUND needs the model resolver (Plan 39 R4), which this build does not include")
	}
	resolver, _, err := realtimeServices(store)
	if err != nil {
		return fmt.Errorf("realtime services: %w", err)
	}
	return server.EnableRealtimePlayground(appapi.RealtimePlayground{Resolver: resolver})
}

// realtimeRouter sends /v1/realtime paths to the front door and everything else to the app
// proxy, whose drain and idle the front door's sessions share.
type realtimeRouter struct {
	drainingProxy
	front http.Handler
}

func (h realtimeRouter) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if gateway.IsRealtimePath(r.URL.Path) {
		h.front.ServeHTTP(w, r)
		return
	}
	h.drainingProxy.ServeHTTP(w, r)
}
