// Package sharedhost supervises allocation agents beneath one independently
// enrolled physical host. It does not provision or destroy provider resources.
package sharedhost

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type Control interface {
	Credential() appdir.HostCredential
	Renew(context.Context, time.Duration) error
	Commands(context.Context) ([]appdir.HostAssignment, error)
	Delegate(context.Context, appdir.HostAssignment) (appapi.HostDelegation, error)
	Released(context.Context, appdir.HostAssignment, appdir.HostCleanupResult) error
	ReportDeviceFaults(context.Context, []appdir.HostDeviceFault) error
}

// Runtime must stop its own allocation on cancellation. Cleanup observes actual
// container/auxiliary resource absence and GPU release, never merely process exit.
type Runtime interface {
	Run(context.Context, appapi.HostDelegation) error
	Cleanup(context.Context, appdir.HostAssignment) (appdir.HostCleanupResult, error)
}

type Config struct {
	Control                                Control
	Runtime                                Runtime
	TTL, Poll, CleanupTimeout, StopTimeout time.Duration
	MaxAssignments, ParallelStarts         int
	// Observe receives sanitized operation outcomes, never credentials or raw API bodies.
	Observe func(allocation, operation string, err error)
	// Health, when set, reads the host's faulted GPUs (Plan 38 M4). It runs once before the
	// first dispatch and then every HealthEvery, off the lease-owning loop. Each fault is
	// reported until the control plane accepts it, then never again.
	Health      func(context.Context) ([]appdir.HostDeviceFault, error)
	HealthEvery time.Duration
	// ForgetFaults, when set with a Control that offers DeviceClearControl, drops the host's own
	// record of GPUs an operator returned to service (Plan 38 M7), so cleanup stops excusing
	// them. It must be durable before it returns.
	ForgetFaults func([]string) error
}

// DeviceClearControl is the control plane's side of returning a GPU to service (Plan 38 M7).
type DeviceClearControl interface {
	DeviceClears(context.Context) ([]string, error)
	ConfirmDeviceClears(context.Context, []string) ([]string, error)
}

type execution struct {
	assignment appdir.HostAssignment
	cancel     context.CancelFunc
	done       chan struct{}
	cleaning   bool
}
type result struct {
	id                       string
	releaseAttempt, released bool
	err                      error
}

// Run reconstructs assignments from the durable host command ledger. A missing
// command never implies a stop or free capacity. Expired/uncertain host authority
// cancels all local agents; only an explicit fenced release can return resources.
func Run(ctx context.Context, c Config) error {
	if c.Health != nil && (c.HealthEvery < c.Poll || c.HealthEvery > 10*time.Minute) {
		return errors.New("invalid shared host health interval")
	}
	if c.Control == nil || c.Runtime == nil || c.TTL < time.Second || c.TTL > 5*time.Minute || c.Poll <= 0 || c.Poll > c.TTL/4 || c.CleanupTimeout <= 0 || c.CleanupTimeout > 10*time.Minute || c.StopTimeout <= 0 || c.StopTimeout > 5*time.Minute || c.MaxAssignments < 1 || c.MaxAssignments > 1024 || c.ParallelStarts < 1 || c.ParallelStarts > 16 {
		return errors.New("invalid shared host supervisor configuration")
	}
	parent := c.Control.Credential()
	if parent.Member.Kind != appdir.KindHost || parent.HostEpoch < 1 {
		return errors.New("host is not enrolled")
	}
	work, cancel := context.WithCancel(ctx)
	defer cancel()
	executions := map[string]*execution{}
	results := make(chan result, c.MaxAssignments)
	starts := make(chan struct{}, c.ParallelStarts)
	var wg sync.WaitGroup
	observe := func(id, op string, err error) {
		if c.Observe != nil {
			c.Observe(id, op, err)
		}
	}
	defer func() {
		cancel()
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(c.StopTimeout):
			observe("", "stop", errors.New("allocation stop remains unconfirmed"))
		}
	}()
	var deadlineMu sync.Mutex
	deadline := time.Now() // successful renewal is mandatory before first dispatch
	renew := func() error {
		started := time.Now()
		call, stop := context.WithTimeout(work, c.Poll)
		defer stop()
		if err := c.Control.Renew(call, c.TTL); err != nil {
			return err
		}
		deadlineMu.Lock()
		deadline = started.Add(c.TTL * 3 / 4)
		deadlineMu.Unlock()
		return nil
	}
	if err := renew(); err != nil {
		return err
	}
	if c.Health != nil {
		health := newHealthReporter(c, observe)
		first, stop := context.WithTimeout(work, c.Poll)
		health.pass(first) // before the first dispatch, bounded so the lease is renewed in time
		stop()
		wg.Add(1)
		go func() {
			defer wg.Done()
			health.run(work)
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		watch := time.NewTicker(c.Poll / 2)
		defer watch.Stop()
		for {
			select {
			case <-work.Done():
				return
			case <-watch.C:
				deadlineMu.Lock()
				expired := !time.Now().Before(deadline)
				deadlineMu.Unlock()
				if expired {
					cancel()
					return
				}
			}
		}
	}()
	ticker := time.NewTicker(c.Poll)
	defer ticker.Stop()
	for {
		// Poll and renew on each iteration; long image downloads and starts never run
		// on this lease-owning goroutine. Every individual control call is bounded.
		call, stop := context.WithTimeout(work, c.Poll)
		commands, err := c.Control.Commands(call)
		stop()
		if err != nil {
			observe("", "commands", errors.New("host dispatch unavailable"))
			var api *appapi.HostAPIError
			if errors.As(err, &api) && (api.Status == 401 || api.Status == 403) {
				return err
			}
		} else {
			if len(commands) > c.MaxAssignments {
				return errors.New("host assignment bound exceeded")
			}
			seen := map[string]bool{}
			for _, a := range commands {
				if seen[a.Allocation] || a.ValidateReservation() != nil || a.Host != parent.Member.ID || a.HostEpoch != parent.HostEpoch {
					return errors.New("invalid or stale host command")
				}
				seen[a.Allocation] = true
				e := executions[a.Allocation]
				if e != nil && !e.assignment.SameReservation(a) {
					return errors.New("assignment identity changed without release")
				}
				switch a.State {
				case "pending", "running":
					if e != nil {
						continue
					}
					if len(executions) >= c.MaxAssignments {
						return errors.New("host execution bound exceeded")
					}
					run, cancelRun := context.WithCancel(work)
					e = &execution{assignment: a, cancel: cancelRun, done: make(chan struct{})}
					executions[a.Allocation] = e
					wg.Add(1)
					go func(e *execution) {
						defer wg.Done()
						defer close(e.done)
						select {
						case starts <- struct{}{}:
						case <-run.Done():
							return
						}
						// Delegation is bounded separately. The semaphore limits concurrent
						// bootstrap attempts; Runtime releases it after the first ready callback.
						delegationCtx, stop := context.WithTimeout(run, c.Poll)
						d, err := c.Control.Delegate(delegationCtx, e.assignment)
						stop()
						if err == nil {
							_, err = appapi.ValidateHostDelegation(d, parent)
						}
						// Starts remain bounded through completion. Long-lived Run implementations
						// can use the separate Ready context hook to release their startup slot.
						var once sync.Once
						release := func() { once.Do(func() { <-starts }) }
						defer release()
						run = withReady(run, release)
						if err == nil {
							err = c.Runtime.Run(run, d)
						}
						if err != nil {
							select {
							case results <- result{id: e.assignment.Allocation, err: errors.New("allocation execution stopped; reservation retained")}:
							case <-work.Done():
							}
						}
					}(e)
				case "releasing":
					if e == nil {
						run, cancelRun := context.WithCancel(work)
						_ = run
						e = &execution{assignment: a, cancel: cancelRun, done: make(chan struct{})}
						close(e.done)
						executions[a.Allocation] = e
					}
					e.cancel()
					if e.cleaning {
						continue
					}
					e.cleaning = true
					wg.Add(1)
					go func(e *execution) {
						defer wg.Done()
						cleanCtx, stop := context.WithTimeout(work, c.CleanupTimeout)
						defer stop()
						var err error
						select {
						case <-e.done:
						case <-cleanCtx.Done():
							err = cleanCtx.Err()
						}
						if err == nil {
							var proof appdir.HostCleanupResult
							proof, err = c.Runtime.Cleanup(cleanCtx, e.assignment)
							if err == nil {
								if !proof.ContainerGone || !proof.AncillaryGone || !proof.NoGPUProcesses || !proof.GPUBaseline || proof.ContainerName != e.assignment.ContainerName {
									err = errors.New("incomplete cleanup proof")
								} else {
									err = c.Control.Released(cleanCtx, e.assignment, proof)
								}
							}
						}
						select {
						case results <- result{id: e.assignment.Allocation, releaseAttempt: true, released: err == nil, err: err}:
						case <-work.Done():
						}
					}(e)
				default:
					return fmt.Errorf("unsupported host assignment state")
				}
			}
		}
		select {
		case <-work.Done():
			if ctx.Err() != nil {
				return nil
			}
			return errors.New("host authority expired; allocations stopped")
		case r := <-results:
			e := executions[r.id]
			if e != nil {
				if r.releaseAttempt {
					e.cleaning = false
				}
				if r.released {
					delete(executions, r.id)
				}
			}
			if r.err != nil {
				observe(r.id, "allocation", errors.New("allocation operation unconfirmed; reservation retained"))
			}
		case <-ticker.C:
		}
		if err := renew(); err != nil {
			observe("", "renew", errors.New("host renewal unavailable"))
			var api *appapi.HostAPIError
			if (errors.As(err, &api) && (api.Status == 401 || api.Status == 403)) || work.Err() != nil {
				return errors.New("host authority expired; allocations stopped")
			}
		}
	}
}

type readyKey struct{}

func withReady(ctx context.Context, fn func()) context.Context {
	return context.WithValue(ctx, readyKey{}, fn)
}

// Ready is called by the trusted runtime after verified start/readiness. It is
// idempotent and only releases startup concurrency, never device reservations.
func Ready(ctx context.Context) {
	if fn, ok := ctx.Value(readyKey{}).(func()); ok {
		fn()
	}
}
