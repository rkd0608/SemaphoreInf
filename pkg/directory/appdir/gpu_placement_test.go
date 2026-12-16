package appdir

import (
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"math/rand"
	"slices"
	"testing"
	"time"
)

func hostIDs(c []hostCandidate) []string {
	out := make([]string, len(c))
	for i, h := range c {
		out[i] = h.id
	}
	return out
}

// Plan 38 M3: a set goes to the host it fills most (best fit), so empty hosts stay whole for
// large sets.
func TestHostRankingIsBestFit(t *testing.T) {
	hosts := []hostCandidate{{id: "a", order: 0, free: 8}, {id: "b", order: 1, free: 2}, {id: "c", order: 2, free: 4}, {id: "d", order: 3, free: 1}, {id: "e", order: 4, free: 2}}
	if got := hostIDs(rankHosts(hosts, 2)); !slices.Equal(got, []string{"b", "e", "c", "a"}) {
		t.Fatal("2-GPU order", got)
	}
	if got := hostIDs(rankHosts(hosts, 8)); !slices.Equal(got, []string{"a"}) {
		t.Fatal("8-GPU order", got)
	}
	// CPU replicas use no GPUs: every host, in creation order.
	if got := hostIDs(rankHosts(hosts, 0)); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatal("CPU order", got)
	}
}

// Mixed 1/2/4/8 demand on six simulated 8-GPU hosts (two-socket PCIe topology), 20 seeds of
// 4000 arrivals and departures: every placed set stays inside one host and is as tight as that
// host's free GPUs allow; no request is refused while a host fits it; and best fit refuses
// fewer 8-GPU sets than first fit while 8 GPUs are free in total (2026-12-16: 1921 vs 2161).
func TestMixedDemandSimulationDoesNotStrandLargeSets(t *testing.T) {
	total := map[bool][2]int{}
	for _, bestFit := range []bool{false, true} {
		for seed := int64(1); seed <= 20; seed++ {
			a, b := simulatePlacement(t, bestFit, seed)
			total[bestFit] = [2]int{total[bestFit][0] + a, total[bestFit][1] + b}
		}
		t.Logf("best fit %v: 8-GPU sets refused while 8 GPUs were free in total %d", bestFit, total[bestFit][0])
	}
	if total[true][1] != 0 || total[false][1] != 0 {
		t.Fatal("a request was refused while a host fitted it", total)
	}
	if total[true][0] >= total[false][0] {
		t.Fatalf("best fit stranded %d large sets, first fit %d", total[true][0], total[false][0])
	}
}

type simHost struct {
	id   string
	free []string
}

func simulatePlacement(t *testing.T, bestFit bool, seed int64) (int, int) {
	t.Helper()
	topo := pcieTopology()
	rng := rand.New(rand.NewSource(seed))
	hosts := make([]*simHost, 6)
	for i := range hosts {
		hosts[i] = &simHost{id: string(rune('a' + i)), free: slices.Clone(topo.Order)}
	}
	type placed struct {
		host *simHost
		set  []string
	}
	var live []placed
	stranded, refusedSmall := 0, 0
	sizes := []int{1, 1, 2, 2, 4, 8}
	for step := 0; step < 4000; step++ {
		if len(live) > 0 && rng.Intn(100) < 45 {
			k := rng.Intn(len(live))
			p := live[k]
			p.host.free = append(p.host.free, p.set...)
			live = append(live[:k], live[k+1:]...)
			continue
		}
		n := sizes[rng.Intn(len(sizes))]
		var cands []hostCandidate
		total := 0
		for i, h := range hosts {
			cands = append(cands, hostCandidate{id: h.id, order: i, free: len(h.free)})
			total += len(h.free)
		}
		var order []hostCandidate
		if bestFit {
			order = rankHosts(cands, n)
		} else {
			for _, c := range cands {
				if c.free >= n {
					order = append(order, c)
				}
			}
		}
		done := false
		for _, c := range order {
			h := hosts[c.order]
			set, ok := chooseGPUSet(h.free, n, topo)
			if !ok {
				continue
			}
			if got, want := (setMetrics{links: topo.Links}).worst(indexes(topo, set)), bestPossible(topo, h.free, n); got != want {
				t.Fatalf("set %v on %s has farthest link %d, the host allowed %d", set, h.id, got, want)
			}
			h.free = slices.DeleteFunc(h.free, func(d string) bool { return slices.Contains(set, d) })
			live = append(live, placed{h, set})
			done = true
			break
		}
		if !done {
			if n == 8 && total >= 8 {
				stranded++
			}
			if slices.ContainsFunc(cands, func(c hostCandidate) bool { return c.free >= n }) {
				refusedSmall++
			}
		}
	}
	return stranded, refusedSmall
}

func indexes(topo *HostGPUTopology, set []string) []int {
	out := make([]int, len(set))
	for i, d := range set {
		out[i] = slices.Index(topo.Order, d)
	}
	return out
}

func bestPossible(topo *HostGPUTopology, free []string, n int) int {
	m := setMetrics{links: topo.Links}
	best := -1
	forEachSubset(indexes(topo, free), n, func(set []int) {
		if w := m.worst(set); best < 0 || w < best {
			best = w
		}
	})
	return best
}

// enrollExtraHost creates and enrolls a second host with gpus GPUs in the fixture's pool and
// organization. Its devices are distinct from the fixture host's.
func enrollExtraHost(t *testing.T, f *hostFixture, id string, gpus int) {
	t.Helper()
	spec := f.host
	spec.ID, spec.GPUs = id, gpus
	if _, err := f.s.CreateHostIntent(f.ctx, f.alloc.member, spec, HostLimits{2, 16, 2000}); err != nil {
		t.Fatal(err)
	}
	if err := f.s.MarkHostCreateIssued(f.ctx, f.alloc.member, id); err != nil {
		t.Fatal(err)
	}
	if err := f.s.ObserveHostCreated(f.ctx, f.alloc.member, id, "vm-"+id, "operation-"+id); err != nil {
		t.Fatal(err)
	}
	report := HostInventory{LaunchConfigSHA256: spec.LaunchConfigSHA256, GPUType: spec.GPUType, AgentSHA256: spec.AgentSHA256, RuntimeProfileSHA256: spec.RuntimeProfileSHA256, Resources: spec.Resources, IdleMemoryMiB: map[string]int{}}
	for i := 0; i < gpus; i++ {
		d := fmt.Sprintf("GPU-%08x-5678-5678-5678-123456789abc", i)
		report.Devices = append(report.Devices, d)
		report.IdleMemoryMiB[d] = 0
	}
	if gpus > 1 {
		mesh := meshTopology(gpus, "NV18")
		mesh.Order = slices.Clone(report.Devices)
		report.Topology = mesh
	}
	public, _, _ := ed25519.GenerateKey(nil)
	target, err := f.s.HostClaimTarget(f.ctx, id, base64.RawURLEncoding.EncodeToString(public), report)
	if err != nil {
		t.Fatal(err)
	}
	q, err := f.s.NewHostChallenge(f.ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.RedeemHostChallenge(f.ctx, q, HostIdentity{Ref: q.Ref, Profile: q.Profile, Placement: q.Placement, PrivateHost: "10.0.0.9"}, report, newOrgID(HostTokenPrefix), time.Minute); err != nil {
		t.Fatal(err)
	}
}

// Plan 38 M3: through the real host pool, a 2-GPU set goes to the host it fills (a 2-GPU host)
// rather than the first-created 8-GPU host, which stays whole; then sets fill the large host.
func TestPgHostPoolPlacesSetsBestFit(t *testing.T) {
	f, _, _, _ := enrollHostFixtureWith(t, 2, meshTopology(8, "NV18"))
	enrollExtraHost(t, f, "host-two", 2)
	pool, err := NewHostPoolProvider(f.s, HostPoolConfig{Pool: f.host.Pool, Provider: f.host.Provider, PhysicalProfile: f.host.Profile, Placement: f.host.Placement, GPUType: f.host.GPUType, DefaultResources: HostResources{1000, 1 << 30, 10 << 30}, PortStart: 24000, PortEnd: 24063})
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.BindController(f.ctx, f.alloc.member); err != nil {
		t.Fatal(err)
	}
	f.alloc.cfg.Provider = pool
	hostOf := func() string {
		a, err := f.allocate()
		if err != nil || a.State != AllocRunning {
			t.Fatal(a, err)
		}
		var host string
		if err := f.s.pool.QueryRow(f.ctx, `SELECT host_id FROM app_host_assignments WHERE allocation_id=$1`, a.ID).Scan(&host); err != nil {
			t.Fatal(err)
		}
		return host
	}
	if h := hostOf(); h != "host-two" {
		t.Fatal("first 2-GPU set went to", h, "and broke the whole 8-GPU host")
	}
	for i := 0; i < 4; i++ {
		if h := hostOf(); h != f.host.ID {
			t.Fatal("set", i, "went to", h)
		}
	}
	if a, err := f.allocate(); err != nil || a.State != AllocFailed {
		t.Fatal("a full pool placed another set", a, err)
	}
}
