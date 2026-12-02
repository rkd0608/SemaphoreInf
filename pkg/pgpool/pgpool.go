// Package pgpool builds the platform's PostgreSQL pools so that losing the database, as in a
// Multi-AZ failover, costs about as long as the outage itself (ADR-116).
//
// With pgx defaults a connection to a primary that went away gets no reply and no reset: a
// query waits for TCP to give up (about 15 minutes on Linux) and holds its pool slot, and once
// every slot is held each new request waits too. R5 on staging, 2026-11-22: a 40 s RDS
// failover left the API unavailable for the rest of the run.
package pgpool

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const (
	// ConnectTimeout bounds each new connection, TCP and TLS included.
	ConnectTimeout = 5 * time.Second
	// PingTimeout bounds the liveness ping of a connection taken from the pool after it sat idle.
	PingTimeout = 3 * time.Second
	// HealthCheckPeriod is the longest gap between checks of idle connections.
	HealthCheckPeriod = 15 * time.Second
	// MaxConnLifetime retires connections, so the pool follows the database endpoint's DNS.
	MaxConnLifetime = 30 * time.Minute
	// MinMaxConns is the smallest pool size unless the DSN sets pool_max_conns.
	MinMaxConns = 10
	// UserTimeout drops a connection whose sent data stays unacknowledged this long (Linux).
	UserTimeout = 15 * time.Second
	// Keepalive probes find a connection that waits for a reply that will never come.
	keepAliveIdle     = 10 * time.Second
	keepAliveInterval = 5 * time.Second
	keepAliveCount    = 3
	// pingAfterIdle is how long a connection may sit idle before it is pinged on acquire.
	pingAfterIdle = time.Second
)

// Config parses dsn and bounds every wait on an unreachable database. Settings the DSN makes
// stricter (a shorter connect_timeout or health check, an explicit pool_max_conns) are kept.
func Config(dsn string) (*pgxpool.Config, error) {
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		// pgx's parse errors can quote the DSN, password included; report only the cause.
		var parse interface{ Unwrap() error }
		if errors.As(err, &parse) && parse.Unwrap() != nil && !strings.Contains(parse.Unwrap().Error(), "@") {
			return nil, fmt.Errorf("pgpool: invalid database DSN: %w", parse.Unwrap())
		}
		return nil, errors.New("pgpool: invalid database DSN")
	}
	cc := cfg.ConnConfig
	// Bound abandoned service transactions on every connection, including the
	// dedicated renewal pools. An explicit DSN setting is preserved.
	if cc.RuntimeParams["idle_in_transaction_session_timeout"] == "" {
		cc.RuntimeParams["idle_in_transaction_session_timeout"] = "5000"
	}
	if cc.ConnectTimeout <= 0 || cc.ConnectTimeout > ConnectTimeout {
		cc.ConnectTimeout = ConnectTimeout
	}
	dialer := &net.Dialer{
		Timeout: cc.ConnectTimeout,
		KeepAliveConfig: net.KeepAliveConfig{
			Enable:   true,
			Idle:     keepAliveIdle,
			Interval: keepAliveInterval,
			Count:    keepAliveCount,
		},
		Control: userTimeout(UserTimeout),
	}
	cc.DialFunc = dialer.DialContext
	cfg.PingTimeout = PingTimeout // used by pgx's own ping if a caller replaces New's hooks
	if cfg.HealthCheckPeriod <= 0 || cfg.HealthCheckPeriod > HealthCheckPeriod {
		cfg.HealthCheckPeriod = HealthCheckPeriod
	}
	if cfg.MaxConnLifetime <= 0 || cfg.MaxConnLifetime > MaxConnLifetime {
		cfg.MaxConnLifetime = MaxConnLifetime
	}
	if !strings.Contains(dsn, "pool_max_conns") && cfg.MaxConns < MinMaxConns {
		cfg.MaxConns = MinMaxConns
	}
	return cfg, nil
}

// New builds a pool from dsn with Config's bounds. It does not connect; callers ping.
//
// A connection idle for over a second is pinged before use, within PingTimeout. A failed ping
// resets the whole pool: when the database went away every idle connection is dead, and
// pinging them one by one would cost each caller PingTimeout per connection.
func New(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	return NewSized(ctx, dsn, 0)
}

// NewSized is New with at most maxConns connections when maxConns is positive, for a small
// dedicated pool such as lease renewal's (plan 25 D3). It opens no connection until used.
func NewSized(ctx context.Context, dsn string, maxConns int32) (*pgxpool.Pool, error) {
	cfg, err := Config(dsn)
	if err != nil {
		return nil, err
	}
	if maxConns > 0 {
		cfg.MaxConns, cfg.MinConns = maxConns, 0
	}
	var (
		created  atomic.Pointer[pgxpool.Pool]
		released sync.Map // *pgx.Conn -> time.Time of its last release
	)
	cfg.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
	cfg.AfterRelease = func(conn *pgx.Conn) bool {
		released.Store(conn, time.Now())
		return true
	}
	cfg.BeforeClose = func(conn *pgx.Conn) { released.Delete(conn) }
	cfg.PrepareConn = func(ctx context.Context, conn *pgx.Conn) (bool, error) {
		at, ok := released.Load(conn)
		if !ok || time.Since(at.(time.Time)) < pingAfterIdle {
			return true, nil
		}
		ping, cancel := context.WithTimeout(ctx, PingTimeout)
		defer cancel()
		if err := conn.Ping(ping); err != nil {
			if ctx.Err() == nil {
				if pool := created.Load(); pool != nil {
					go pool.Reset()
				}
			}
			return false, nil
		}
		return true, nil
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("pgpool: create pool: %w", err)
	}
	created.Store(pool)
	return pool, nil
}
