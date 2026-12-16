package agent

import (
	"slices"
	"testing"
	"time"
)

// Plan 38 M1: a GPU container sees only its set, and CUDA numbers that set in PCI bus order
// (the order nvidia-smi and the platform's metrics use) unless the app chose an order itself.
func TestGPUEnvironmentPinsTheSetAndItsOrder(t *testing.T) {
	set := []string{"GPU-b", "GPU-a"}
	if got := gpuEnvironment(nil, set); !slices.Equal(got, []string{"NVIDIA_VISIBLE_DEVICES=GPU-b,GPU-a", "CUDA_DEVICE_ORDER=PCI_BUS_ID"}) {
		t.Fatal(got)
	}
	if got := gpuEnvironment([]string{"CUDA_DEVICE_ORDER=FASTEST_FIRST"}, set); !slices.Equal(got, []string{"NVIDIA_VISIBLE_DEVICES=GPU-b,GPU-a"}) {
		t.Fatal("the app's own device order was overridden", got)
	}
	if got := gpuEnvironment([]string{"NVIDIA_VISIBLE_DEVICES=all"}, nil); !slices.Equal(got, []string{"NVIDIA_VISIBLE_DEVICES=void"}) {
		t.Fatal("a CPU container must see no GPU", got)
	}
}

// Each rank of a multi-GPU app tears down its own CUDA context and NCCL communicator, so a
// set gets a longer SIGTERM grace than one GPU, still inside the recycle's stop allowance.
func TestStopGraceGrowsForAGPUSet(t *testing.T) {
	if stopGrace(0) != appStopGrace || stopGrace(1) != appStopGrace {
		t.Fatal("single-GPU and CPU grace changed")
	}
	if g := stopGrace(8); g <= appStopGrace || g > 30*time.Second {
		t.Fatal("multi-GPU grace", g)
	}
}

// docker stop waits the grace and then kills, so its call bound must exceed the grace.
func TestStopCallOutlastsItsGrace(t *testing.T) {
	r := &AppReplica{opts: AppReplicaOptions{GPUs: []string{"GPU-a", "GPU-b"}}}
	if limit := r.dockerCallLimit([]string{"stop", "--time", "15", "c"}); limit < stopGrace(2)+15*time.Second {
		t.Fatal("stop call bound", limit)
	}
	if limit := r.dockerCallLimit([]string{"inspect", "c"}); limit != 30*time.Second {
		t.Fatal("other runtime calls changed", limit)
	}
}
