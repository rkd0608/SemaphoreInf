package appdir

import (
	"fmt"
	"slices"
	"testing"
	"time"
)

func gpuID(i int) string { return fmt.Sprintf("GPU-%08x-1234-1234-1234-123456789abc", i) }

// pcieTopology is a two-socket PCIe host: GPUs {0,1},{2,3},{4,5},{6,7} share a switch (PIX),
// each socket's four GPUs meet at the host bridge (PHB), and the sockets are joined by SYS.
func pcieTopology() *HostGPUTopology {
	t := &HostGPUTopology{Interconnect: "pcie", AllReduceBusGBps: 20}
	for i := 0; i < 8; i++ {
		t.Order = append(t.Order, gpuID(i))
		row := make([]string, 8)
		for j := range row {
			switch {
			case i == j:
				row[j] = "X"
			case i/2 == j/2:
				row[j] = "PIX"
			case i/4 == j/4:
				row[j] = "PHB"
			default:
				row[j] = "SYS"
			}
		}
		t.Links = append(t.Links, row)
	}
	return t
}

func ids(idx ...int) []string {
	out := make([]string, len(idx))
	for i, v := range idx {
		out[i] = gpuID(v)
	}
	return out
}

func TestGPUSetChoiceKeepsSetsTightAndTheRestUsable(t *testing.T) {
	topo := pcieTopology()
	all := ids(0, 1, 2, 3, 4, 5, 6, 7)
	for _, c := range []struct {
		name string
		free []string
		n    int
		want []string
	}{
		{"pair from an empty host", all, 2, ids(0, 1)},
		{"pair avoids a broken switch", ids(1, 2, 3, 4, 5, 6, 7), 2, ids(2, 3)},
		{"one GPU takes the broken pair's partner", ids(1, 2, 3, 4, 5, 6, 7), 1, ids(1)},
		{"four stay on one socket", all, 4, ids(0, 1, 2, 3)},
		{"four take the whole free socket", ids(0, 2, 4, 5, 6, 7), 4, ids(4, 5, 6, 7)},
		{"eight is the whole host", all, 8, all},
	} {
		got, ok := chooseGPUSet(c.free, c.n, topo)
		if !ok || !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v %v, want %v", c.name, got, ok, c.want)
		}
	}
	if _, ok := chooseGPUSet(ids(0, 1, 2), 4, topo); ok {
		t.Fatal("a set larger than the free GPUs was chosen")
	}
}

// Without topology (one-GPU or legacy hosts) and on NVSwitch (every pair equal) the choice is
// the first free GPUs in device order: deterministic and as good as any other.
func TestGPUSetChoiceWithoutDistinctLinks(t *testing.T) {
	free := ids(5, 1, 3)
	if got, ok := chooseGPUSet(free, 2, nil); !ok || !slices.Equal(got, ids(1, 3)) {
		t.Fatal(got, ok)
	}
	mesh := pcieTopology()
	mesh.Interconnect = "nvswitch"
	for i := range mesh.Links {
		for j := range mesh.Links[i] {
			if i != j {
				mesh.Links[i][j] = "NV18"
			}
		}
	}
	if got, ok := chooseGPUSet(ids(7, 2, 4, 6), 2, mesh); !ok || !slices.Equal(got, ids(2, 4)) {
		t.Fatal(got, ok)
	}
}

// A device the topology does not name is never chosen: the enrolled order is authoritative.
func TestGPUSetChoiceIgnoresDevicesOutsideTheTopology(t *testing.T) {
	free := append(ids(0, 1), gpuID(42))
	got, ok := chooseGPUSet(free, 2, pcieTopology())
	if !ok || !slices.Equal(got, ids(0, 1)) {
		t.Fatal(got, ok)
	}
	if _, ok := chooseGPUSet(append(ids(0), gpuID(42)), 2, pcieTopology()); ok {
		t.Fatal("an unknown device completed a set")
	}
}

// Plan 38 M3: reservation takes a set the enrolled topology says is tight, not the first free
// UUIDs. On the two-socket PCIe fixture, 2-GPU replicas fill switch pairs, never splitting one.
func TestPgReservationUsesTheEnrolledTopology(t *testing.T) {
	// nvidia-smi index order need not follow UUID order: here switch pairs are UUIDs {0,2},
	// {4,6}, {1,3} and {5,7}, so taking the first free UUIDs would cross sockets.
	topo := pcieTopology()
	topo.Order = ids(0, 2, 4, 6, 1, 3, 5, 7)
	f, _, _, _ := enrollHostFixtureWith(t, 2, topo)
	want := [][]string{ids(0, 2), ids(4, 6), ids(1, 3), ids(5, 7)}
	got := map[string]bool{}
	for range want {
		a, err := f.allocate()
		if err != nil || a.State != AllocRunning {
			t.Fatal(a, err)
		}
		set := f.assignment(t, a.ID).Devices
		slices.Sort(set)
		got[fmt.Sprint(set)] = true
	}
	for _, w := range want {
		if !got[fmt.Sprint(w)] {
			t.Fatalf("pairs %v, want every switch pair %v", got, want)
		}
	}
}

// Set choice runs inside the reservation transaction under the host lock, so its exhaustive
// scoring must stay fast on the largest host the platform admits (16 GPUs, agent.MaxGPUs).
func TestGPUSetChoiceIsBoundedOnSixteenGPUs(t *testing.T) {
	topo := &HostGPUTopology{Interconnect: "pcie", AllReduceBusGBps: 20}
	for i := 0; i < 16; i++ {
		topo.Order = append(topo.Order, gpuID(i))
		row := make([]string, 16)
		for j := range row {
			switch {
			case i == j:
				row[j] = "X"
			case i/2 == j/2:
				row[j] = "PIX"
			case i/8 == j/8:
				row[j] = "NODE"
			default:
				row[j] = "SYS"
			}
		}
		topo.Links = append(topo.Links, row)
	}
	for _, n := range []int{1, 2, 4, 8} {
		began := time.Now()
		if _, ok := chooseGPUSet(topo.Order, n, topo); !ok {
			t.Fatal(n)
		}
		if took := time.Since(began); took > 250*time.Millisecond {
			t.Fatalf("choosing %d of 16 GPUs took %s", n, took)
		} else {
			t.Logf("%d of 16 GPUs: %s", n, took)
		}
	}
}
