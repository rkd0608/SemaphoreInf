package appdir

import (
	"fmt"
	"slices"
)

// errHostPortTaken is the one reservation shortfall worth retrying on the same host: another
// reservation took the chosen port between the read and the reservation. A shortfall of GPUs,
// CPU, memory or disk is ErrNoCapacity alone, and the next host is tried instead.
var errHostPortTaken = fmt.Errorf("%w: host port taken", ErrNoCapacity)

// Host choice for a GPU set (Plan 38 M3). Sets never span hosts. A set goes to the ready host
// with the fewest free GPUs that still fits it (best fit), so whole hosts stay whole for large
// sets. Held reservations for waiting large sets were tried and rejected: in the mixed-demand
// simulation (gpu_placement_test.go) they stranded more 8-GPU sets than best fit alone and
// refused thousands of smaller requests while room existed. Revisit with real demand traces.

type hostCandidate struct {
	id    string
	epoch int64
	order int // creation order among the pool's ready hosts
	free  int // free GPUs
}

// rankHosts returns the hosts a request for n GPUs should try, best fit first, ties in creation
// order. CPU requests (n == 0) try every host in creation order.
func rankHosts(hosts []hostCandidate, n int) []hostCandidate {
	if n == 0 {
		return slices.Clone(hosts)
	}
	var out []hostCandidate
	for _, h := range hosts {
		if h.free >= n {
			out = append(out, h)
		}
	}
	slices.SortStableFunc(out, func(a, b hostCandidate) int {
		if a.free != b.free {
			return a.free - b.free
		}
		return a.order - b.order
	})
	return out
}
