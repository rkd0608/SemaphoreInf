// Package appcontrol admits black-box sessions by declared replica capacity.
// This reference authority is local to one process, not a distributed lease store.
package appcontrol

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const SessionGrantPrefix = "sg_"

var (
	ErrCapacity            = errors.New("app capacity unavailable")
	ErrQueueFull           = errors.New("app admission queue full")
	ErrUnknownApp          = errors.New("unknown app")
	ErrAppPaused           = errors.New("app admissions paused")
	ErrAppSuspended        = errors.New("app suspended")
	ErrClosed              = errors.New("app authority closed")
	ErrUnsupportedProtocol = errors.New("app transport not implemented by this gateway")
	ErrSessionGrant        = errors.New("invalid or unavailable session grant")
	ErrSessionQuota        = errors.New("session quota reached")
	// ErrOverloaded: the gateway sheds a new admission because its admission queue is full
	// (plan 25 D3). Nothing was admitted or queued; retry after the Retry-After delay.
	ErrOverloaded = errors.New("gateway overloaded")
)

type Replica interface {
	Ready() bool
	Endpoint() string
	Recycle(context.Context) error
	Restart(context.Context) error
}
type Lease struct {
	SessionID, TenantID, App, ReplicaID, Endpoint string
	IdleTimeout, MaxDuration                      time.Duration
	// Ingress, when set, requires a mutual TLS dial to exactly this worker incarnation.
	Ingress *IngressTarget
	// ICEAddress is the worker WebRTC ICE address (host:port, UDP), the only media relay peer.
	ICEAddress string
	// RelayID identifies a replacement WebRTC attachment's relay.
	RelayID string
	// AttachmentEpoch is set only for an opt-in resident session.
	AttachmentEpoch    int64
	ResumeGrant        string `json:"-"`
	ResidentExpiresAt  time.Time
	PlaybackAccounting bool
	PlaybackBoundary   *ResidentPlaybackBoundary `json:"-"`
}

// IngressTarget binds the gateway-to-worker hop to the admitted allocation epoch and replica
// generation. The worker's trusted ingress confirms the replica generation before forwarding.
type IngressTarget struct {
	Identity   string
	Replica    string
	Generation int64
}
type Usage struct {
	SessionID      string    `json:"session_id"`
	TenantID       string    `json:"tenant_id"`
	App            string    `json:"app"`
	ReplicaID      string    `json:"replica_id"`
	StartedAt      time.Time `json:"started_at"`
	EndedAt        time.Time `json:"ended_at"`
	SessionMinutes float64   `json:"session_minutes"`
	Reason         string    `json:"reason"`
}

// UsageSink must be idempotent by session ID. Failure holds capacity for reconciliation.
type (
	UsageSink func(context.Context, Usage) error
	Config    struct {
		Lifetime          context.Context
		Spec              appspec.Spec
		Replicas          []Replica
		Usage             UsageSink
		QueueTimeout      time.Duration
		QueueLimit        int
		Factory           ReplicaFactory
		IdleTimeout       time.Duration
		ReconcileInterval time.Duration
	}
)

type slot struct {
	replica                     Replica
	held                        int
	draining, recycling, failed bool
	generation                  uint64
	starting, removing          bool
	idleSince                   time.Time
}
type session struct {
	lease     Lease
	slot      int
	admitted  time.Time
	started   time.Time
	ended     *Usage
	releasing bool
	touched   bool
}
type Controller struct {
	mu                  sync.Mutex
	cfg                 Config
	slots               []slot
	sessions            map[string]*session
	changed             chan struct{}
	waiting             int
	closed, poolStarted bool
	cancel              context.CancelFunc
	ops                 sync.WaitGroup
	manager             sync.WaitGroup
	closeMu             sync.Mutex
}
type Snapshot struct {
	Held     int `json:"held_sessions"`
	Waiting  int `json:"queued_sessions"`
	Draining int `json:"draining_replicas"`
	Failed   int `json:"failed_replicas"`
	Owned    int `json:"owned_replicas"`
	Ready    int `json:"ready_replicas"`
	Starting int `json:"starting_replicas"`
	Removing int `json:"removing_replicas"`
}

func New(cfg Config) (*Controller, error) {
	if err := cfg.Spec.Validate(); err != nil {
		return nil, err
	}
	if (len(cfg.Replicas) == 0 && cfg.Factory == nil) || len(cfg.Replicas) > cfg.Spec.Scaling.MaxReplicas || cfg.Usage == nil || (cfg.Factory != nil && len(cfg.Replicas) > 0) {
		return nil, errors.New("app authority: replicas and usage sink required within scaling bound")
	}
	if cfg.Lifetime == nil {
		cfg.Lifetime = context.Background()
	}
	if cfg.QueueTimeout == 0 {
		cfg.QueueTimeout = 2 * time.Second
	}
	if cfg.QueueLimit == 0 {
		cfg.QueueLimit = 128
	}
	if cfg.QueueTimeout < 0 || cfg.QueueTimeout > 30*time.Second || cfg.QueueLimit < 1 {
		return nil, errors.New("app authority: invalid queue bounds")
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = time.Minute
	}
	if cfg.ReconcileInterval == 0 {
		cfg.ReconcileInterval = time.Second
	}
	if cfg.IdleTimeout < 0 || cfg.ReconcileInterval < 0 {
		return nil, errors.New("app authority: invalid pool timing")
	}
	lifetime, cancel := context.WithCancel(cfg.Lifetime)
	cfg.Lifetime = lifetime
	c := &Controller{cfg: cfg, cancel: cancel, sessions: make(map[string]*session), changed: make(chan struct{})}
	for _, r := range cfg.Replicas {
		if r == nil {
			cancel()
			return nil, errors.New("app authority: nil replica")
		}
		c.slots = append(c.slots, slot{replica: r})
	}
	if cfg.Factory != nil {
		c.slots = make([]slot, cfg.Spec.Scaling.MaxReplicas)
	}
	return c, nil
}

func (c *Controller) notify() { close(c.changed); c.changed = make(chan struct{}) }

func (c *Controller) Acquire(ctx context.Context, tenant, app string) (Lease, error) {
	if tenant == "" {
		return Lease{}, errors.New("app authority: tenant required")
	}
	if app != c.cfg.Spec.Name {
		return Lease{}, ErrUnknownApp
	}
	// One admitted session per WebSocket connection or per streaming HTTP request; WebRTC
	// needs the signaling and relay authority this local controller does not provide.
	if c.cfg.Spec.Protocol != "websocket" && c.cfg.Spec.Protocol != "http_stream" {
		return Lease{}, ErrUnsupportedProtocol
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.QueueTimeout)
	defer cancel()
	queued := false
	defer func() {
		if queued {
			c.mu.Lock()
			c.waiting--
			c.notify()
			c.mu.Unlock()
		}
	}()
	for {
		c.mu.Lock()
		if c.closed || c.cfg.Lifetime.Err() != nil {
			c.mu.Unlock()
			return Lease{}, ErrClosed
		}
		if ctx.Err() != nil {
			c.mu.Unlock()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return Lease{}, ErrCapacity
			}
			return Lease{}, ctx.Err()
		}
		for i := range c.slots {
			s := &c.slots[i]
			if s.replica == nil || s.starting || s.removing || s.failed || s.draining || s.recycling || s.held >= c.cfg.Spec.Capacity() || !s.replica.Ready() {
				continue
			}
			var id [16]byte
			if _, err := rand.Read(id[:]); err != nil {
				c.mu.Unlock()
				return Lease{}, err
			}
			lease := Lease{SessionID: hex.EncodeToString(id[:]), TenantID: tenant, App: app, ReplicaID: fmt.Sprintf("%d:%d", i, s.generation), Endpoint: s.replica.Endpoint(), IdleTimeout: time.Duration(c.cfg.Spec.Session.IdleTimeoutS) * time.Second, MaxDuration: time.Duration(c.cfg.Spec.Session.MaxDurationS) * time.Second}
			s.held++
			s.idleSince = time.Time{}
			if queued {
				c.waiting--
				queued = false
				c.notify()
			}
			c.sessions[lease.SessionID] = &session{lease: lease, slot: i, admitted: time.Now()}
			c.mu.Unlock()
			return lease, nil
		}
		if !queued {
			if c.waiting >= c.cfg.QueueLimit {
				c.mu.Unlock()
				return Lease{}, ErrQueueFull
			}
			c.waiting++
			queued = true
			c.notify()
		}
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
		case <-c.cfg.Lifetime.Done():
		}
	}
}

// Connected starts the usage clock only after both WebSocket handshakes succeed.
func (c *Controller) Connected(ctx context.Context, lease Lease) error {
	return c.ConnectedSince(ctx, lease, time.Now())
}

// ConnectedSince commits the usage clock now but starts it at since (for a streaming HTTP
// request, its dispatch to the replica), bounded to the session's admission and the present.
func (c *Controller) ConnectedSince(_ context.Context, lease Lease, since time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.sessions[lease.SessionID]
	if !ok || s.lease != lease || s.ended != nil {
		return errors.New("app authority: stale session")
	}
	if s.started.IsZero() {
		s.started = clampStart(since, s.admitted, time.Now())
	}
	return nil
}

// clampStart keeps a usage start inside [admitted, now].
func clampStart(since, admitted, now time.Time) time.Time {
	if since.After(now) {
		return now
	}
	if since.Before(admitted) {
		return admitted
	}
	return since
}

// Release closes an admission exactly once. Incomplete setup after possible upstream contact
// requires a restart even for apps that normally reuse a replica.
func (c *Controller) Release(ctx context.Context, lease Lease, reason string, touched bool) error {
	c.mu.Lock()
	s, ok := c.sessions[lease.SessionID]
	if !ok {
		c.mu.Unlock()
		return nil
	}
	if s.lease != lease || s.releasing {
		c.mu.Unlock()
		return errors.New("app authority: stale or concurrent release")
	}
	s.releasing = true
	s.touched = s.touched || touched
	entry := &c.slots[s.slot]
	if s.touched && (c.cfg.Spec.RestartAfterSession() || s.started.IsZero()) {
		entry.draining = true
	}
	if s.ended == nil {
		end := time.Now()
		minutes := 0.0
		if !s.started.IsZero() {
			minutes = end.Sub(s.started).Minutes()
		}
		s.ended = &Usage{SessionID: lease.SessionID, TenantID: lease.TenantID, App: lease.App, ReplicaID: lease.ReplicaID, StartedAt: s.started, EndedAt: end, SessionMinutes: minutes, Reason: reason}
	}
	usage := *s.ended
	record := !s.started.IsZero()
	c.mu.Unlock()
	var err error
	if record {
		err = c.cfg.Usage(ctx, usage)
	}
	c.mu.Lock()
	entry = &c.slots[s.slot]
	if err != nil {
		entry.failed = true
		s.releasing = false
		c.notify()
		c.mu.Unlock()
		return fmt.Errorf("app usage unconfirmed; capacity held: %w", err)
	}
	delete(c.sessions, lease.SessionID)
	entry.held--
	// Any sink failure quarantines the replica until explicit reconciliation.
	recycle := entry.held == 0 && entry.draining && !entry.failed && c.cfg.Lifetime.Err() == nil
	if recycle {
		entry.recycling = true
		c.ops.Add(1)
	} else if entry.held == 0 {
		entry.idleSince = time.Now()
	}
	c.notify()
	c.mu.Unlock()
	if recycle {
		return c.recycle(ctx, s.slot, true)
	}
	return nil
}

func (c *Controller) recycle(ctx context.Context, index int, restart bool) error {
	defer c.ops.Done()
	c.mu.Lock()
	replica := c.slots[index].replica
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.cfg.Spec.Health.StartupTimeoutS+90)*time.Second)
	defer cancel()
	stop := context.AfterFunc(c.cfg.Lifetime, cancel)
	defer stop()
	operation := replica.Recycle
	if restart {
		operation = replica.Restart
	}
	err := operation(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := &c.slots[index]
	entry.recycling = false
	if err != nil {
		entry.failed = true
	} else {
		entry.draining = false
		entry.generation++
		entry.idleSince = time.Now()
	}
	c.notify()
	return err
}

// RecycleIdle is the operator control path; it cannot interrupt an admitted session.
func (c *Controller) RecycleIdle(ctx context.Context) error {
	c.mu.Lock()
	if c.closed || c.cfg.Lifetime.Err() != nil {
		c.mu.Unlock()
		return ErrClosed
	}
	var indices []int
	for i := range c.slots {
		s := &c.slots[i]
		if s.starting || s.removing || s.held != 0 || s.recycling || s.failed {
			c.mu.Unlock()
			return errors.New("app replica busy or quarantined")
		}
		if s.replica != nil {
			indices = append(indices, i)
		}
	}
	if len(indices) == 0 {
		c.mu.Unlock()
		return errors.New("no warm replica to recycle")
	}
	for _, i := range indices {
		c.slots[i].draining = true
		c.slots[i].recycling = true
		c.ops.Add(1)
	}
	c.mu.Unlock()
	var result error
	for _, i := range indices {
		result = errors.Join(result, c.recycle(ctx, i, false))
	}
	return result
}

func (c *Controller) Snapshot() Snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := Snapshot{Waiting: c.waiting}
	for _, r := range c.slots {
		if r.replica != nil || r.starting {
			s.Owned++
		}
		if r.starting {
			s.Starting++
		}
		if r.removing {
			s.Removing++
		}
		if r.replica != nil && !r.starting && !r.removing && !r.failed && !r.draining && !r.recycling && r.replica.Ready() {
			s.Ready++
		}
		s.Held += r.held
		if r.draining || r.recycling {
			s.Draining++
		}
		if r.failed {
			s.Failed++
		}
	}
	return s
}

// SessionEnded is a context cause: an authority ended the session for Reason (for example
// replica_lost or authority_lost), so the proxy reports it instead of a generic shutdown.
type SessionEnded struct{ Reason string }

func (e SessionEnded) Error() string { return "app session ended: " + e.Reason }
