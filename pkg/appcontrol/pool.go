package appcontrol

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// ManagedReplica extends admission's runtime view with allocation lifetime.
type ManagedReplica interface {
	Replica
	Start(context.Context) error
	Close(context.Context) error
}

// ReplicaFactory constructs an unstarted replica for a stable allocation index.
// It must return any partially allocated owner with an error, never hide it.
type ReplicaFactory func(context.Context, int) (ManagedReplica, error)

// Start warms the configured floor before returning. With min_warm=0, the first
// queued session triggers a cold start. No lifecycle worker runs from New alone.
func (c *Controller) Start(ctx context.Context) error {
	c.mu.Lock()
	if c.closed || c.cfg.Lifetime.Err() != nil {
		c.mu.Unlock()
		return ErrClosed
	}
	if c.cfg.Factory == nil {
		c.mu.Unlock()
		return errors.New("app pool: replica factory required")
	}
	if !c.poolStarted {
		c.poolStarted = true
		c.manager.Add(1)
		go c.runPool()
	}
	c.mu.Unlock()
	for {
		c.mu.Lock()
		ready, failed := 0, false
		for _, s := range c.slots {
			if s.failed {
				failed = true
			}
			if s.replica != nil && !s.starting && !s.removing && !s.failed && !s.draining && !s.recycling && s.replica.Ready() {
				ready++
			}
		}
		changed := c.changed
		closed := c.closed
		c.mu.Unlock()
		if failed {
			return errors.New("app pool: warm start failed; allocation retained for cleanup")
		}
		if closed {
			return ErrClosed
		}
		if ready >= c.cfg.Spec.Scaling.MinWarm {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-c.cfg.Lifetime.Done():
			return ErrClosed
		case <-changed:
		}
	}
}

func (c *Controller) runPool() {
	defer c.manager.Done()
	ticker := time.NewTicker(c.cfg.ReconcileInterval)
	defer ticker.Stop()
	for {
		c.mu.Lock()
		if c.closed || c.cfg.Lifetime.Err() != nil {
			c.mu.Unlock()
			return
		}
		c.reconcilePoolLocked()
		changed := c.changed
		c.mu.Unlock()
		select {
		case <-c.cfg.Lifetime.Done():
			return
		case <-changed:
		case <-ticker.C:
		}
	}
}

// Stable fixed slots keep live receipt indices unchanged during scale-down.
// All reservations happen under the admission mutex, before asynchronous work.
func (c *Controller) reconcilePoolLocked() {
	owned, future, free, pending, ready := 0, 0, 0, 0, 0
	for i := range c.slots {
		s := &c.slots[i]
		if s.starting {
			owned++
			future++
			pending += c.cfg.Spec.Capacity()
			continue
		}
		if s.replica == nil {
			if s.failed {
				return
			}
			continue
		}
		owned++
		// Do not allocate over an uncertain start/release/usage/removal.
		if s.failed {
			return
		}
		if s.removing {
			continue
		}
		future++
		if s.recycling || s.draining {
			continue
		}
		if !s.replica.Ready() {
			s.failed = true
			c.notify()
			return
		}
		ready++
		free += c.cfg.Spec.Capacity() - s.held
	}
	// Starting replicas promise capacity, but are never themselves admitted.
	for owned < c.cfg.Spec.Scaling.MaxReplicas && (future < c.cfg.Spec.Scaling.MinWarm || c.waiting > free+pending) {
		index := -1
		for i := range c.slots {
			s := &c.slots[i]
			if s.replica == nil && !s.starting && !s.failed {
				index = i
				break
			}
		}
		if index < 0 {
			break
		}
		s := &c.slots[index]
		s.starting = true
		s.generation++
		s.idleSince = time.Time{}
		c.ops.Add(1)
		go c.startSlot(index)
		owned++
		future++
		pending += c.cfg.Spec.Capacity()
	}
	// Keep loaded replicas at the floor; never scale down with demand queued.
	if c.waiting != 0 {
		return
	}
	now := time.Now()
	for i := len(c.slots) - 1; i >= 0 && ready > c.cfg.Spec.Scaling.MinWarm; i-- {
		s := &c.slots[i]
		if s.replica == nil || s.starting || s.removing || s.failed || s.draining || s.recycling || s.held != 0 || s.idleSince.IsZero() || now.Sub(s.idleSince) < c.cfg.IdleTimeout {
			continue
		}
		s.removing = true
		c.ops.Add(1)
		go c.removeSlot(i)
		ready--
	}
}

func (c *Controller) startSlot(index int) {
	defer c.ops.Done()
	ctx, cancel := context.WithTimeout(c.cfg.Lifetime, time.Duration(c.cfg.Spec.Health.StartupTimeoutS)*time.Second)
	defer cancel()
	replica, err := c.cfg.Factory(ctx, index)
	// Publish ownership before any runtime start, including a factory's partial result.
	c.mu.Lock()
	c.slots[index].replica = replica
	c.mu.Unlock()
	if err == nil && replica == nil {
		err = errors.New("app pool: factory returned no replica")
	}
	if err == nil {
		err = replica.Start(ctx)
	}
	if err == nil && !replica.Ready() {
		err = errors.New("app pool: start returned without readiness")
	}
	c.mu.Lock()
	s := &c.slots[index]
	s.starting = false
	if err != nil {
		s.failed = true
	} else {
		s.idleSince = time.Now()
	}
	c.notify()
	c.mu.Unlock()
}

func (c *Controller) removeSlot(index int) {
	defer c.ops.Done()
	c.mu.Lock()
	replica := c.slots[index].replica.(ManagedReplica)
	c.mu.Unlock()
	ctx, cancel := context.WithTimeout(c.cfg.Lifetime, 90*time.Second)
	defer cancel()
	err := replica.Close(ctx)
	c.mu.Lock()
	s := &c.slots[index]
	s.removing = false
	if err != nil {
		s.failed = true
	} else {
		s.replica = nil
		s.idleSince = time.Time{}
		s.draining = false
	}
	c.notify()
	c.mu.Unlock()
}

// Ready means the warm floor is satisfied and no allocation is quarantined.
func (c *Controller) Ready() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.cfg.Lifetime.Err() != nil || !c.poolStarted {
		return false
	}
	ready := 0
	for _, s := range c.slots {
		if s.failed {
			return false
		}
		if s.replica != nil && !s.starting && !s.removing && !s.draining && !s.recycling && s.replica.Ready() {
			ready++
		}
	}
	return ready >= c.cfg.Spec.Scaling.MinWarm
}

// Close stops admission and lifecycle workers, then reaps every owned allocation.
// It refuses to terminate a live admitted connection; close the gateway first.
// Ended sessions with failed usage remain quarantined records, not live traffic.
func (c *Controller) Close(ctx context.Context) error {
	c.closeMu.Lock()
	defer c.closeMu.Unlock()
	c.mu.Lock()
	c.closed = true
	c.cancel()
	c.notify()
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { c.manager.Wait(); c.ops.Wait(); close(done) }()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-done:
	}
	c.mu.Lock()
	for _, s := range c.sessions {
		if s.ended == nil {
			c.mu.Unlock()
			return errors.New("app pool: live sessions must drain before close")
		}
	}
	var owned []struct {
		index   int
		replica ManagedReplica
	}
	for i := range c.slots {
		if r, ok := c.slots[i].replica.(ManagedReplica); ok {
			owned = append(owned, struct {
				index   int
				replica ManagedReplica
			}{i, r})
		}
	}
	c.mu.Unlock()
	var result error
	c.mu.Lock()
	unsettled := len(c.sessions)
	c.mu.Unlock()
	if unsettled > 0 {
		result = fmt.Errorf("app pool: %d ended sessions still have unconfirmed usage", unsettled)
	}
	for _, owner := range owned {
		if err := owner.replica.Close(ctx); err != nil {
			result = errors.Join(result, fmt.Errorf("app pool slot %d cleanup: %w", owner.index, err))
			continue
		}
		c.mu.Lock()
		c.slots[owner.index].replica = nil
		c.mu.Unlock()
	}
	return result
}
