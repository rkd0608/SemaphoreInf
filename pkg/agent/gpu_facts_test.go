package agent

import (
	"context"
	"errors"
	"testing"
)

func TestSMCountByProductAndCapability(t *testing.T) {
	for _, tc := range []struct {
		name, cap string
		want      int
	}{
		{"NVIDIA H100 80GB HBM3", "9.0", 132},
		{"NVIDIA H100 PCIe", "9.0", 114},
		{" NVIDIA L4 ", "8.9", 58},
		{"NVIDIA A10G", "8.6", 80},
		{"NVIDIA H100 80GB HBM3", "8.0", 0}, // capability disagrees: unknown, never a guess
		{"NVIDIA H100 80GB HBM3", "", 0},
		{"NVIDIA Future GPU", "12.0", 0},
	} {
		if got := SMCount(tc.name, tc.cap); got != tc.want {
			t.Errorf("SMCount(%q, %q) = %d, want %d", tc.name, tc.cap, got, tc.want)
		}
	}
}

func TestParseComputeCapQuery(t *testing.T) {
	out := []byte("GPU-00000000-1234-1234-1234-123456789abc, 9.0\nGPU-00000001-1234-1234-1234-123456789abc, 9.0\n" +
		"0, NVIDIA H100, 1\nGPU-bad, 9.0\nGPU-00000002-1234-1234-1234-123456789abc, [N/A]\n")
	caps := ParseComputeCapQuery(out)
	if len(caps) != 2 || caps["GPU-00000000-1234-1234-1234-123456789abc"] != "9.0" {
		t.Fatalf("caps %v", caps)
	}
	if len(ParseComputeCapQuery(nil)) != 0 {
		t.Fatal("empty output must read nothing")
	}
}

func TestSampleFillsGPUFacts(t *testing.T) {
	readings := []GPUReading{
		{Name: "NVIDIA H100 80GB HBM3", UUID: "GPU-00000000-1234-1234-1234-123456789abc"},
		{Name: "NVIDIA H100 80GB HBM3", UUID: "GPU-00000001-1234-1234-1234-123456789abc"},
	}
	withGPUFacts(readings, map[string]string{"GPU-00000000-1234-1234-1234-123456789abc": "9.0"})
	if readings[0].ComputeCap != "9.0" || readings[0].SMCount != 132 {
		t.Fatalf("first %+v", readings[0])
	}
	if readings[1].ComputeCap != "" || readings[1].SMCount != 0 {
		t.Fatalf("an unread device must stay unknown: %+v", readings[1])
	}
}

func TestHostComputeCapsCachesAndRetries(t *testing.T) {
	old := capsQuery
	t.Cleanup(func() { capsQuery = old })
	calls := 0
	capsQuery = func(context.Context, string) ([]byte, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("no field")
		}
		return []byte("GPU-00000000-1234-1234-1234-123456789abc, 9.0\n"), nil
	}
	const tool = "/fake/nvidia-smi-caps"
	if hostComputeCaps(context.Background(), tool) != nil {
		t.Fatal("failed read must report nothing")
	}
	if hostComputeCaps(context.Background(), tool) != nil || calls != 1 {
		t.Fatal("failed read must not be retried at once")
	}
	capsMu.Lock()
	delete(capsMissed, tool)
	capsMu.Unlock()
	if got := hostComputeCaps(context.Background(), tool); got["GPU-00000000-1234-1234-1234-123456789abc"] != "9.0" {
		t.Fatalf("caps %v", got)
	}
	_ = hostComputeCaps(context.Background(), tool)
	if calls != 2 {
		t.Fatalf("a good read must be cached, calls=%d", calls)
	}
}
