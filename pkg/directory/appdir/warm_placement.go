package appdir

import (
	"context"
	"errors"
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"sync"
	"time"
)

// Warm-pool placement order (ADR-153 controller item 2, track C2 groundwork). A start goes
// first to a ready host that holds the revision's GPU snapshot, then to one that holds its
// files (image layers, weights, startup cache), then to any other ready host of the pool, and
// only then to a new VM through the pool's capacity requester. Within a tier the measured
// expected start time per placement decides, then best fit (Plan 38 M3), then creation order.
//
// It is off unless SEMAFORE_WARM_PLACEMENT=1 and a WarmPlacement with a holdings source is
// wired into the host pool; otherwise placement is rankHosts alone, exactly as before. The
// snapshot tier is further limited to revisions SnapshotAllowed accepts, which by the C1
// option analysis (docs/verification/coldstart-c1-userns-restore-options.md) is Semafore's own
// catalog engines only.

// WarmPlacementFlagEnv turns warm placement on.
const WarmPlacementFlagEnv = "SEMAFORE_WARM_PLACEMENT"

// WarmPlacementEnabledFromEnv reports whether the flag is set.
func WarmPlacementEnabledFromEnv() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(WarmPlacementFlagEnv)))
	return v == "1" || v == "true"
}

// PlacementKind is the tier a start lands in; it goes on the start timeline as start_mode.
type PlacementKind string

const (
	PlacementSnapshotHost PlacementKind = "snapshot_host" // restore a GPU snapshot on the host
	PlacementFileHost     PlacementKind = "file_host"     // fresh process, files already local
	PlacementColdHost     PlacementKind = "cold_host"     // ready host, files must be fetched
	PlacementNewVM        PlacementKind = "new_vm"        // acquire a VM; the last resort
)

var placementTier = map[PlacementKind]int{
	PlacementSnapshotHost: 0, PlacementFileHost: 1, PlacementColdHost: 2, PlacementNewVM: 3,
}

// HostHoldings is what a host's file cache reports for one revision.
type HostHoldings struct {
	Snapshot bool // a snapshot whose key matches this host's GPU facts
	Files    bool // image layers and weights (and the startup cache, when the revision has one)
}

// WarmHoldings answers which hosts hold a revision's artifacts. The agent's host file cache
// reports holdings; the controller keeps them (a later store, migration 0129 if one is needed).
type WarmHoldings interface {
	Holdings(ctx context.Context, org, revision string, hosts []string) (map[string]HostHoldings, error)
}

// StartEstimator returns a placement's measured expected start time, if enough samples exist.
type StartEstimator interface {
	ExpectedStart(revision, gpuType string, kind PlacementKind) (time.Duration, bool)
}

// DefaultExpectedStarts are used when no measurement exists: ADR-153's targets for an 8B-class
// model on H100 (warm snapshot ≤ 8 s, warm fresh process ≤ 45 s, fresh VM ≤ 4 min) plus a
// cold host that must fetch its files (the 2026-12-18 stage image tail was 240 s).
var DefaultExpectedStarts = map[PlacementKind]time.Duration{
	PlacementSnapshotHost: 8 * time.Second,
	PlacementFileHost:     45 * time.Second,
	PlacementColdHost:     150 * time.Second,
	PlacementNewVM:        240 * time.Second,
}

// WarmPlacement orders a pool's hosts for one start.
type WarmPlacement struct {
	Enabled   bool
	Holdings  WarmHoldings
	Estimates StartEstimator // optional; defaults apply without it
	// SnapshotAllowed limits the snapshot tier; nil allows none.
	SnapshotAllowed func(req CreateRequest) bool
	// HoldingsTimeout bounds the holdings lookup; zero means DefaultHoldingsTimeout.
	HoldingsTimeout time.Duration
}

// DefaultHoldingsTimeout bounds how long a start waits for host holdings before placing by
// best fit alone.
const DefaultHoldingsTimeout = 2 * time.Second

// WarmCandidate is one ranked placement.
type WarmCandidate struct {
	Host     hostCandidate
	Kind     PlacementKind
	Expected time.Duration
}

// WarmPlan is the ordered placement for one start, ending with the new-VM fallback.
type WarmPlan struct {
	Hosts       []WarmCandidate
	NewVM       time.Duration // expected start if no host fits
	HoldingsErr error         // holdings could not be read; the plan is best fit alone
}

// holdings asks for the hosts' holdings within the timeout. It returns at the deadline even
// if the lookup ignores its context; a late answer is dropped.
func (w *WarmPlacement) holdings(ctx context.Context, req CreateRequest, ids []string) (map[string]HostHoldings, error) {
	timeout := w.HoldingsTimeout
	if timeout <= 0 {
		timeout = DefaultHoldingsTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type answer struct {
		held map[string]HostHoldings
		err  error
	}
	ch := make(chan answer, 1)
	go func() {
		held, err := w.Holdings.Holdings(ctx, req.Organization, req.Revision, ids)
		ch <- answer{held, err}
	}()
	select {
	case a := <-ch:
		return a.held, a.err
	case <-ctx.Done():
		return nil, fmt.Errorf("warm placement: holdings lookup: %w", ctx.Err())
	}
}

func (w *WarmPlacement) active() bool { return w != nil && w.Enabled && w.Holdings != nil }

func (w *WarmPlacement) expected(revision, gpuType string, kind PlacementKind) time.Duration {
	if w.Estimates != nil {
		if d, ok := w.Estimates.ExpectedStart(revision, gpuType, kind); ok && d > 0 {
			return d
		}
	}
	return DefaultExpectedStarts[kind]
}

// Plan ranks the hosts that fit n GPUs. If holdings cannot be read the plan falls back to best
// fit with every host treated as cold, and records why: a holdings outage never blocks a start.
func (w *WarmPlacement) Plan(ctx context.Context, req CreateRequest, gpuType string, hosts []hostCandidate, n int) WarmPlan {
	fits := rankHosts(hosts, n)
	plan := WarmPlan{NewVM: w.expected(req.Revision, gpuType, PlacementNewVM)}
	var held map[string]HostHoldings
	if len(fits) > 0 {
		ids := make([]string, len(fits))
		for i, h := range fits {
			ids[i] = h.id
		}
		var err error
		held, err = w.holdings(ctx, req, ids)
		if err != nil {
			plan.HoldingsErr = err
			held = nil
		}
	}
	snapshotOK := w.SnapshotAllowed != nil && w.SnapshotAllowed(req)
	for _, h := range fits {
		kind := PlacementColdHost
		switch got := held[h.id]; {
		case got.Snapshot && snapshotOK:
			kind = PlacementSnapshotHost
		case got.Files || got.Snapshot:
			kind = PlacementFileHost
		}
		plan.Hosts = append(plan.Hosts, WarmCandidate{Host: h, Kind: kind, Expected: w.expected(req.Revision, gpuType, kind)})
	}
	// rankHosts already put best fit first; a stable sort keeps that order within equal keys.
	slices.SortStableFunc(plan.Hosts, func(a, b WarmCandidate) int {
		if ta, tb := placementTier[a.Kind], placementTier[b.Kind]; ta != tb {
			return ta - tb
		}
		return int(a.Expected - b.Expected)
	})
	return plan
}

// orderHosts is the host pool's seam: warm order when active, best fit otherwise.
func (w *WarmPlacement) orderHosts(ctx context.Context, req CreateRequest, gpuType string, hosts []hostCandidate, n int) []hostCandidate {
	if !w.active() {
		return rankHosts(hosts, n)
	}
	plan := w.Plan(ctx, req, gpuType, hosts, n)
	out := make([]hostCandidate, len(plan.Hosts))
	for i, c := range plan.Hosts {
		out[i] = c.Host
	}
	return out
}

// MeasuredStarts keeps recent start durations per revision, GPU type and placement kind and
// answers the p95 once MinSamples exist. It is in memory; a durable version would read the
// start timeline (track B's measured estimate keeps catalog p95 per revision and GPU class).
type MeasuredStarts struct {
	MinSamples int // default 5
	Window     int // samples kept per key; default 64

	mu      sync.Mutex
	samples map[measuredKey][]time.Duration
}

type measuredKey struct {
	revision, gpuType string
	kind              PlacementKind
}

// ErrBadSample refuses a start duration that cannot be real.
var ErrBadSample = errors.New("appdir: start sample must be positive and under a day")

// Record adds one measured start.
func (m *MeasuredStarts) Record(revision, gpuType string, kind PlacementKind, d time.Duration) error {
	if _, ok := placementTier[kind]; !ok || revision == "" || gpuType == "" {
		return ErrInvalid
	}
	if d <= 0 || d >= 24*time.Hour {
		return ErrBadSample
	}
	window := m.Window
	if window <= 0 {
		window = 64
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.samples == nil {
		m.samples = map[measuredKey][]time.Duration{}
	}
	k := measuredKey{revision, gpuType, kind}
	s := append(m.samples[k], d)
	if len(s) > window {
		s = s[len(s)-window:]
	}
	m.samples[k] = s
	return nil
}

// ExpectedStart implements StartEstimator: the nearest-rank p95 of the recent samples.
func (m *MeasuredStarts) ExpectedStart(revision, gpuType string, kind PlacementKind) (time.Duration, bool) {
	min := m.MinSamples
	if min <= 0 {
		min = 5
	}
	m.mu.Lock()
	s := slices.Clone(m.samples[measuredKey{revision, gpuType, kind}])
	m.mu.Unlock()
	if len(s) < min {
		return 0, false
	}
	slices.Sort(s)
	rank := int(math.Ceil(0.95 * float64(len(s))))
	return s[max(rank, 1)-1], true
}
