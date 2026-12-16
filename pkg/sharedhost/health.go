package sharedhost

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// healthReporter reads GPU faults and reports each one until the control plane accepts it
// (Plan 38 M4). A failed read is a collector outage, never evidence about a GPU.
type healthReporter struct {
	c        Config
	observe  func(string, string, error)
	mu       sync.Mutex
	pending  map[string]string // UUID → reason, not yet accepted
	reported map[string]bool
}

func newHealthReporter(c Config, observe func(string, string, error)) *healthReporter {
	return &healthReporter{c: c, observe: observe, pending: map[string]string{}, reported: map[string]bool{}}
}

func (h *healthReporter) run(ctx context.Context) {
	ticker := time.NewTicker(h.c.HealthEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			call, stop := context.WithTimeout(ctx, h.c.HealthEvery)
			h.pass(call)
			stop()
		}
	}
}

// pass reads once and reports what is new or still unaccepted.
func (h *healthReporter) pass(ctx context.Context) {
	faults, err := h.c.Health(ctx)
	if err != nil {
		h.observe("", "gpu_health", errors.New("GPU health reading incomplete"))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, f := range faults {
		if !h.reported[f.UUID] {
			if _, ok := h.pending[f.UUID]; !ok {
				h.pending[f.UUID] = f.Reason
			}
		}
	}
	if len(h.pending) == 0 {
		return
	}
	report := make([]appdir.HostDeviceFault, 0, len(h.pending))
	for uuid, reason := range h.pending {
		report = append(report, appdir.HostDeviceFault{UUID: uuid, Reason: reason})
	}
	slices.SortFunc(report, func(a, b appdir.HostDeviceFault) int { return strings.Compare(a.UUID, b.UUID) })
	batches := [][]appdir.HostDeviceFault{report}
	if err := h.send(ctx, report); refused(err) && len(report) > 1 {
		// One refused GPU must not block the rest: report each on its own.
		batches = batches[:0]
		for _, f := range report {
			batches = append(batches, []appdir.HostDeviceFault{f})
		}
	} else {
		h.settle(report, err)
		return
	}
	for _, one := range batches {
		h.settle(one, h.send(ctx, one))
	}
}

func (h *healthReporter) send(ctx context.Context, faults []appdir.HostDeviceFault) error {
	call, stop := context.WithTimeout(ctx, h.c.Poll)
	defer stop()
	return h.c.Control.ReportDeviceFaults(call, faults)
}

// settle records an outcome: accepted faults are done; a refused one is dropped, because it
// will never be accepted; anything else stays pending and is sent again.
func (h *healthReporter) settle(faults []appdir.HostDeviceFault, err error) {
	switch {
	case err == nil:
	case refused(err):
		h.observe("", "gpu_fault_report", errors.New("GPU fault report refused; dropped"))
	default:
		h.observe("", "gpu_fault_report", errors.New("GPU fault report unconfirmed; retrying"))
		return
	}
	for _, f := range faults {
		h.reported[f.UUID] = true
		delete(h.pending, f.UUID)
	}
}

// refused is the control plane rejecting the request itself (400), not an outage.
func refused(err error) bool {
	var api *appapi.HostAPIError
	return errors.As(err, &api) && api.Status == 400
}
