package appdir

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// GPU-set choice on one host (Plan 38 M3). A replica's set should be as tightly linked as the
// host allows, and taking it should leave the host able to serve the next large set. The
// enrolled topology (HostGPUTopology) ranks every pair; hosts have at most 16 GPUs and sets at
// most 8, so every candidate set is scored exactly rather than by heuristic.

// linkRank orders nvidia-smi topo -m cells from closest to farthest.
func linkRank(cell string) int {
	switch {
	case cell == "X":
		return 0
	case strings.HasPrefix(cell, "NV"):
		return 1
	case cell == "PIX":
		return 2
	case cell == "PXB":
		return 3
	case cell == "PHB":
		return 4
	case cell == "NODE":
		return 5
	case cell == "SYS":
		return 6
	}
	return 7
}

// chooseGPUSet picks n of the free devices. With no topology it takes the first n in UUID
// order. With topology it considers only devices the topology names and compares candidate
// sets by, in order:
//  1. the farthest link inside the set (tighter is better);
//  2. the farthest link inside the best set the rest could still form at the largest
//     power-of-two size it holds (what the host can still serve);
//  3. the sum of links inside the rest (keeps tight pairs together);
//  4. the sum of links inside the set;
//  5. device order.
func chooseGPUSet(free []string, n int, topo *HostGPUTopology) ([]string, bool) {
	if n < 1 || n > len(free) {
		return nil, false
	}
	if topo == nil {
		sorted := slices.Clone(free)
		slices.Sort(sorted)
		return sorted[:n], true
	}
	index := make(map[string]int, len(topo.Order))
	for i, d := range topo.Order {
		index[d] = i
	}
	var avail []int
	for _, d := range free {
		if i, ok := index[d]; ok && i < len(topo.Links) {
			avail = append(avail, i)
		}
	}
	slices.Sort(avail)
	if len(avail) < n {
		return nil, false
	}
	m := setMetrics{links: topo.Links}
	// Criterion 1 first: only sets as tight as the tightest possible are scored further.
	tightest := m.bestWorstOfSize(avail, n)
	var best []int
	var bestScore [4]int
	forEachSubset(avail, n, func(set []int) {
		if m.worst(set) != tightest {
			return
		}
		rest := without(avail, set)
		score := [4]int{tightest, m.bestWorst(rest), m.sum(rest), m.sum(set)}
		if best == nil || less(score, bestScore) {
			best, bestScore = slices.Clone(set), score
		}
	})
	out := make([]string, len(best))
	for i, d := range best {
		out[i] = topo.Order[d]
	}
	return out, true
}

type setMetrics struct{ links [][]string }

func (m setMetrics) worst(set []int) int {
	w := 0
	for i, a := range set {
		for _, b := range set[i+1:] {
			w = max(w, linkRank(m.links[a][b]))
		}
	}
	return w
}

func (m setMetrics) sum(set []int) int {
	s := 0
	for i, a := range set {
		for _, b := range set[i+1:] {
			s += linkRank(m.links[a][b])
		}
	}
	return s
}

// bestWorst is the tightest farthest-link the rest can offer for a set of the largest power
// of two it holds; an empty rest scores 0.
func (m setMetrics) bestWorst(rest []int) int {
	if len(rest) == 0 {
		return 0
	}
	size := 1
	for size*2 <= len(rest) {
		size *= 2
	}
	return m.bestWorstOfSize(rest, size)
}

// bestWorstOfSize is the tightest farthest-link of any size-element subset of items, found by
// branch and bound: a partial set already no tighter than the best found is abandoned.
func (m setMetrics) bestWorstOfSize(items []int, size int) int {
	if size <= 1 {
		return 0
	}
	best := linkRank("") + 1 // worse than any rank
	chosen := make([]int, 0, size)
	var walk func(start, worst int)
	walk = func(start, worst int) {
		if worst >= best {
			return
		}
		if len(chosen) == size {
			best = worst
			return
		}
		for i := start; i <= len(items)-(size-len(chosen)); i++ {
			w := worst
			for _, c := range chosen {
				w = max(w, linkRank(m.links[c][items[i]]))
			}
			chosen = append(chosen, items[i])
			walk(i+1, w)
			chosen = chosen[:len(chosen)-1]
		}
	}
	walk(0, 0)
	return best
}

// forEachSubset calls fn with every k-element subset of items, in lexicographic order. The
// slice passed to fn is reused between calls.
func forEachSubset(items []int, k int, fn func([]int)) {
	set := make([]int, k)
	var walk func(start, depth int)
	walk = func(start, depth int) {
		if depth == k {
			fn(set)
			return
		}
		for i := start; i <= len(items)-(k-depth); i++ {
			set[depth] = items[i]
			walk(i+1, depth+1)
		}
	}
	walk(0, 0)
}

func without(items, set []int) []int {
	out := make([]int, 0, len(items)-len(set))
	for _, v := range items {
		if !slices.Contains(set, v) {
			out = append(out, v)
		}
	}
	return out
}

func less(a, b [4]int) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] < b[i]
		}
	}
	return false
}

// chooseHostGPUs picks the replica's GPU set from the host's free devices, using the topology
// the host enrolled with at this epoch. A host without one (one GPU, or the trusted inventory
// path) gets the first free devices in UUID order. The caller holds the host row lock, so no
// other reservation on this host runs concurrently. Zero GPUs is an empty set.
func chooseHostGPUs(ctx context.Context, tx pgx.Tx, host string, epoch int64, n int) ([]string, error) {
	if n == 0 {
		return []string{}, nil
	}
	rows, err := tx.Query(ctx, `SELECT gpu_uuid FROM app_host_devices WHERE host_id=$1 AND allocation_id IS NULL AND health='healthy' ORDER BY gpu_uuid`, host)
	if err != nil {
		return nil, err
	}
	free, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	if len(free) < n {
		return nil, ErrNoCapacity
	}
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT inventory->'gpu_topology' FROM app_host_enrollment WHERE host_id=$1 AND host_epoch=$2 AND redeemed_at IS NOT NULL`, host, epoch).Scan(&raw)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	var topo *HostGPUTopology
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &topo); err != nil {
			return nil, err
		}
	}
	set, ok := chooseGPUSet(free, n, topo)
	if !ok {
		return nil, ErrNoCapacity
	}
	return set, nil
}
