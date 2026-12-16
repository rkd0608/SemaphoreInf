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

// pass reads once, reports what is new or still unaccepted, then returns to service the GPUs an
// operator cleared. Reporting comes first in the same loop, so a fault the host saw is in the
// record before the host confirms a clear.
func (h *healthReporter) pass(ctx context.Context) {
	faults, err := h.c.Health(ctx)
	if err != nil {
		h.observe("", "gpu_health", errors.New("GPU health reading incomplete"))
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.report(ctx, faults)
	if err == nil {
		h.clear(ctx, faults)
	}
}

func (h *healthReporter) report(ctx context.Context, faults []appdir.HostDeviceFault) {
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

// clear returns to service each GPU an operator cleared that is not faulting now. It waits while
// any report is unconfirmed. A clearing GPU that faults now is reported again, which quarantines
// it again. The host forgets its own record before it confirms, so the control plane never holds
// a GPU healthy that this host would still excuse from cleanup.
func (h *healthReporter) clear(ctx context.Context, faults []appdir.HostDeviceFault) {
	control, ok := h.c.Control.(DeviceClearControl)
	if !ok || h.c.ForgetFaults == nil || len(h.pending) > 0 {
		return
	}
	call, stop := context.WithTimeout(ctx, h.c.Poll)
	defer stop()
	asked, err := control.DeviceClears(call)
	if err != nil {
		h.observe("", "gpu_clear", errors.New("GPU clear requests unreadable; retrying"))
		return
	}
	now := map[string]string{}
	for _, f := range faults {
		now[f.UUID] = f.Reason
	}
	var ready []string
	for _, uuid := range asked {
		if reason, faulting := now[uuid]; faulting {
			delete(h.reported, uuid)
			h.pending[uuid] = reason
			continue
		}
		ready = append(ready, uuid)
	}
	if len(ready) == 0 {
		return
	}
	if err := h.c.ForgetFaults(ready); err != nil {
		h.observe("", "gpu_clear", errors.New("GPU fault record not updated; clear not confirmed"))
		return
	}
	for _, uuid := range ready {
		delete(h.reported, uuid)
	}
	if _, err := control.ConfirmDeviceClears(call, ready); err != nil {
		h.observe("", "gpu_clear", errors.New("GPU clear unconfirmed; retrying"))
	}
}

var _ DeviceClearControl = (*appapi.HostClient)(nil)

// refused is the control plane rejecting the request itself (400), not an outage.
func refused(err error) bool {
	var api *appapi.HostAPIError
	return errors.As(err, &api) && api.Status == 400
}
