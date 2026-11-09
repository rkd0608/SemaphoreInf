package appdir

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// GatewayConfig configures the durable admission authority for one gateway process. It
// serves every app in the registry (ADR-058); nothing about an app is configured here.
type GatewayConfig struct {
	Store        *Store
	ID, Address  string
	TTL, Tick    time.Duration
	QueueTimeout time.Duration
	Logger       *slog.Logger
}

type gatewaySession struct {
	member Member
	cancel context.CancelCauseFunc
}

// Gateway implements the proxy's AppAuthority against the durable directory. Session
// liveness is the gateway's lease: if it cannot renew in time, it closes every client itself.
type Gateway struct {
	cfg      GatewayConfig
	mu       sync.Mutex
	member   Member
	fenced   bool
	sessions map[string]*gatewaySession
	keys     map[string]cachedKey
}

type cachedKey struct {
	tenant  string
	expires time.Time
}

// keyCacheTTL bounds how long a revoked key can still open sessions on this gateway.
const keyCacheTTL = 5 * time.Second

// Authenticate resolves a tenant key, cached briefly.
func (g *Gateway) Authenticate(ctx context.Context, key string) (string, error) {
	h := hashKey(key)
	g.mu.Lock()
	if c, ok := g.keys[h]; ok && time.Now().Before(c.expires) {
		g.mu.Unlock()
		return c.tenant, nil
	}
	g.mu.Unlock()
	tenant, err := g.cfg.Store.TenantForKey(ctx, key)
	if err != nil {
		return "", err
	}
	g.mu.Lock()
	if len(g.keys) > 10000 {
		g.keys = map[string]cachedKey{}
	}
	g.keys[h] = cachedKey{tenant: tenant, expires: time.Now().Add(keyCacheTTL)}
	g.mu.Unlock()
	return tenant, nil
}

// NewGateway joins with a new epoch, which settles anything a crashed predecessor held.
func NewGateway(ctx context.Context, cfg GatewayConfig) (*Gateway, error) {
	if cfg.Store == nil || cfg.TTL <= 0 || cfg.ID == "" {
		return nil, errors.New("appdir gateway: invalid config")
	}
	if cfg.Tick <= 0 {
		cfg.Tick = cfg.TTL / 4
	}
	if cfg.QueueTimeout <= 0 {
		cfg.QueueTimeout = 2 * time.Second
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	member, err := cfg.Store.Join(ctx, KindGateway, cfg.ID, cfg.Address, cfg.TTL)
	if err != nil {
		return nil, fmt.Errorf("appdir gateway: join: %w", err)
	}
	return &Gateway{cfg: cfg, member: member, sessions: map[string]*gatewaySession{}, keys: map[string]cachedKey{}}, nil
}

func (g *Gateway) current() (Member, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.member, !g.fenced
}

// Acquire admits onto the app's current digest. An app the tenant does not own, or a deleted
// one, is reported as unknown so its existence never leaks across tenants.
func (g *Gateway) Acquire(ctx context.Context, tenant, app string) (appcontrol.Lease, error) {
	rec, err := g.cfg.Store.App(ctx, app)
	if errors.Is(err, ErrNotFound) || (err == nil && (rec.State != "active" || rec.TenantID != tenant)) {
		return appcontrol.Lease{}, appcontrol.ErrUnknownApp
	}
	if err != nil {
		return appcontrol.Lease{}, fmt.Errorf("app authority unavailable: %w", err)
	}
	spec, err := appspec.Parse(rec.Spec)
	if err != nil {
		return appcontrol.Lease{}, fmt.Errorf("app registry record invalid: %w", err)
	}
	if spec.Protocol != "websocket" {
		return appcontrol.Lease{}, appcontrol.ErrUnsupportedProtocol
	}
	deadline := time.Now().Add(g.cfg.QueueTimeout)
	waiter := ""
	defer func() {
		if waiter != "" {
			cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = g.cfg.Store.RemoveWaiter(cleanup, waiter)
		}
	}()
	for {
		member, ok := g.current()
		var a Admission
		err := ErrFenced
		if ok {
			a, err = g.cfg.Store.Admit(ctx, member, tenant, app, rec.SpecSHA256)
		}
		if err == nil {
			g.mu.Lock()
			g.sessions[a.SessionID] = &gatewaySession{member: member}
			g.mu.Unlock()
			return appcontrol.Lease{
				SessionID: a.SessionID, TenantID: tenant, App: app,
				ReplicaID: fmt.Sprintf("%s:%d", a.ReplicaID, a.Generation), Endpoint: a.Endpoint,
				IdleTimeout: time.Duration(spec.Session.IdleTimeoutS) * time.Second,
				MaxDuration: time.Duration(spec.Session.MaxDurationS) * time.Second,
			}, nil
		}
		if !errors.Is(err, ErrNoCapacity) && !errors.Is(err, ErrFenced) {
			return appcontrol.Lease{}, fmt.Errorf("app authority unavailable: %w", err)
		}
		if time.Now().After(deadline) {
			return appcontrol.Lease{}, appcontrol.ErrCapacity
		}
		// Record demand once, so the scaler can add capacity while this session waits.
		if waiter == "" && ok && errors.Is(err, ErrNoCapacity) {
			if id, werr := g.cfg.Store.AddWaiter(ctx, member, app, g.cfg.QueueTimeout+5*time.Second); werr == nil {
				waiter = id
			}
		}
		select {
		case <-ctx.Done():
			return appcontrol.Lease{}, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (g *Gateway) session(id string) (*gatewaySession, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	s, ok := g.sessions[id]
	return s, ok
}

// Connected starts the usage clock.
func (g *Gateway) Connected(ctx context.Context, lease appcontrol.Lease) error {
	s, ok := g.session(lease.SessionID)
	if !ok {
		return ErrFenced
	}
	return g.cfg.Store.Connected(ctx, s.member, lease.SessionID)
}

// Release ends the session exactly once in the directory.
func (g *Gateway) Release(ctx context.Context, lease appcontrol.Lease, reason string, touched bool) error {
	s, ok := g.session(lease.SessionID)
	if !ok {
		return nil
	}
	err := g.cfg.Store.Release(ctx, s.member, lease.SessionID, reason, touched)
	g.mu.Lock()
	delete(g.sessions, lease.SessionID)
	g.mu.Unlock()
	return err
}

// Watch derives the relay context; the directory can end it with an explicit reason.
func (g *Gateway) Watch(ctx context.Context, lease appcontrol.Lease) (context.Context, context.CancelFunc) {
	watched, cancel := context.WithCancelCause(ctx)
	g.mu.Lock()
	if s, ok := g.sessions[lease.SessionID]; ok {
		s.cancel = cancel
	}
	fenced := g.fenced
	g.mu.Unlock()
	if fenced {
		cancel(appcontrol.SessionEnded{Reason: "authority_lost"})
	}
	return watched, func() { cancel(nil) }
}

// Run renews the lease, sweeps, and closes sessions the directory ended. Past the lease
// deadline it closes all of its clients (self-fencing), then rejoins with a new epoch.
func (g *Gateway) Run(ctx context.Context) error {
	ticker := time.NewTicker(g.cfg.Tick)
	defer ticker.Stop()
	lastOK := time.Now()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		member, ok := g.current()
		if !ok {
			g.rejoin(ctx)
			lastOK = time.Now()
			continue
		}
		call, cancel := context.WithTimeout(ctx, g.cfg.TTL/3)
		err := g.cfg.Store.Renew(call, member)
		cancel()
		switch {
		case err == nil:
			lastOK = time.Now()
		case errors.Is(err, ErrFenced) || time.Since(lastOK) >= g.cfg.TTL:
			g.cfg.Logger.Error("gateway lease lost; closing its sessions", "epoch", member.Epoch, "error", err)
			g.fence()
			continue
		default:
			g.cfg.Logger.Warn("gateway lease renewal failed; retrying within lease", "error", err)
			continue
		}
		if _, err := g.cfg.Store.Sweep(ctx); err != nil && ctx.Err() == nil {
			g.cfg.Logger.Warn("sweep failed", "error", err)
		}
		g.closeEnded(ctx, member)
	}
}

func (g *Gateway) fence() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fenced = true
	for _, s := range g.sessions {
		if s.cancel != nil {
			s.cancel(appcontrol.SessionEnded{Reason: "authority_lost"})
		}
	}
}

func (g *Gateway) rejoin(ctx context.Context) {
	member, err := g.cfg.Store.Join(ctx, KindGateway, g.cfg.ID, g.cfg.Address, g.cfg.TTL)
	if err != nil {
		g.cfg.Logger.Warn("gateway rejoin failed", "error", err)
		return
	}
	g.mu.Lock()
	g.member, g.fenced = member, false
	g.mu.Unlock()
	g.cfg.Logger.Info("gateway rejoined", "epoch", member.Epoch)
}

func (g *Gateway) closeEnded(ctx context.Context, member Member) {
	g.mu.Lock()
	ids := make([]string, 0, len(g.sessions))
	for id, s := range g.sessions {
		if s.member.Epoch == member.Epoch {
			ids = append(ids, id)
		}
	}
	g.mu.Unlock()
	ended, err := g.cfg.Store.Ended(ctx, member, ids)
	if err != nil {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for id, reason := range ended {
		if s, ok := g.sessions[id]; ok && s.cancel != nil {
			s.cancel(appcontrol.SessionEnded{Reason: reason})
		}
	}
}

// Leave releases the lease at once after the proxy has drained, so a sweep settles leftovers.
func (g *Gateway) Leave(ctx context.Context) error {
	member, ok := g.current()
	if !ok {
		return nil
	}
	return g.cfg.Store.Leave(ctx, member)
}
