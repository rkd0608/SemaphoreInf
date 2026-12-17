package agent

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
)

func TestParseGPUQueryReadsEveryDevice(t *testing.T) {
	out := []byte("0, NVIDIA H100 80GB HBM3, 87, 61234, 81559, 64, 512.33, GPU-00000000-1234-1234-1234-123456789abc\n1, NVIDIA H100 80GB HBM3, 3, 512, 81559, 41, [N/A], GPU-00000001-1234-1234-1234-123456789abc\n")
	got, err := ParseGPUQuery(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("devices %d", len(got))
	}
	a := got[0]
	if a.UUID != "GPU-00000000-1234-1234-1234-123456789abc" || a.Index != 0 || a.Name != "NVIDIA H100 80GB HBM3" || a.UtilPct != 87 || a.MemUsedMiB != 61234 || a.MemTotalMiB != 81559 || a.TempC == nil || *a.TempC != 64 || a.PowerW == nil || *a.PowerW != 512.33 {
		t.Fatalf("first device %+v", a)
	}
	if got[1].PowerW != nil {
		t.Fatal("an unsupported reading must stay absent, not zero")
	}
}

func TestParseGPUQueryRefusesWhatItCannotRead(t *testing.T) {
	for name, out := range map[string]string{
		"few fields":      "0, H100, 87\n",
		"no uuid":         "0, H100, 50, 1, 2, 3, 4\n",
		"bad uuid":        "0, H100, 50, 1, 2, 3, 4, gpu0\n",
		"bad util":        "0, H100, lots, 1, 2, 3, 4, " + healthGPU0 + "\n",
		"util over 100":   "0, H100, 101, 1, 2, 3, 4, " + healthGPU0 + "\n",
		"used past total": "0, H100, 50, 9, 2, 3, 4, " + healthGPU0 + "\n",
		"empty":           "",
	} {
		if _, err := ParseGPUQuery([]byte(out)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	many := ""
	for range MaxGPUs + 1 {
		many += "0, H100, 1, 1, 2, 3, 4, " + healthGPU0 + "\n"
	}
	if _, err := ParseGPUQuery([]byte(many)); err == nil {
		t.Error("accepted more devices than a worker can have")
	}
}

func TestSampleGPUsReportsAMissingTool(t *testing.T) {
	_, err := SampleGPUs(context.Background(), "/nonexistent/nvidia-smi")
	if err == nil || !errors.Is(err, ErrNoGPUTool) {
		t.Fatalf("err %v", err)
	}
}

// Plan 38 M4: on a shared host each replica reports only its own GPU set, by UUID.
func TestGPUSetReadingsKeepOnlyTheSet(t *testing.T) {
	all := []GPUReading{{Index: 0, UUID: healthGPU0}, {Index: 1, UUID: healthGPU1}, {Index: 2, UUID: healthGPU2}}
	got, err := SetReadings(all, []string{healthGPU2, healthGPU0})
	if err != nil || len(got) != 2 || got[0].UUID != healthGPU0 || got[1].UUID != healthGPU2 {
		t.Fatal(got, err)
	}
	if _, err := SetReadings(all, []string{"GPU-0000000f-1234-1234-1234-123456789abc"}); err == nil {
		t.Fatal("a set with no reading was reported")
	}
}

// The worker reports its driver and the newest CUDA it supports, read once from nvidia-smi -q,
// so a CUDA 13 image on a CUDA 12 driver is visible before it crash-loops.
func TestSampleGPUsReportsDriverAndCUDAVersion(t *testing.T) {
	dir := t.TempDir()
	calls := dir + "/calls"
	script := `#!/bin/sh
echo "$1" >> ` + calls + `
if [ "$1" = "-q" ]; then
  printf '==============NVSMI LOG==============\n\nTimestamp                                 : Wed Dec 16 2026\nDriver Version                            : 570.86.15\nCUDA Version                              : 12.8\n\nAttached GPUs                             : 1\n'
  exit 0
fi
echo "0, NVIDIA H100 80GB HBM3, 3, 512, 81559, 31, 70.1, GPU-0f0e0d0c-0b0a-0908-0706-050403020100"
`
	smi := dir + "/nvidia-smi"
	if err := os.WriteFile(smi, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		readings, err := SampleGPUs(t.Context(), smi)
		if err != nil {
			t.Fatal(err)
		}
		if len(readings) != 1 || readings[0].DriverVersion != "570.86.15" || readings[0].CUDAVersion != "12.8" {
			t.Fatalf("readings %+v", readings)
		}
	}
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "-q\n"); n != 1 {
		t.Fatalf("driver read %d times, want once", n)
	}
}

func TestParseDriverQueryIgnoresOtherFields(t *testing.T) {
	driver, cuda := ParseDriverQuery([]byte("Driver Version : 580.65.06\nCUDA Version : 13.0\n    VBIOS Version : 96.00.99.00.01\n"))
	if driver != "580.65.06" || cuda != "13.0" {
		t.Fatalf("got %q %q", driver, cuda)
	}
	if d, c := ParseDriverQuery([]byte("No devices were found\n")); d != "" || c != "" {
		t.Fatalf("invented %q %q", d, c)
	}
}

// A failed driver read is not repeated on every sample.
func TestDriverReadFailureBacksOff(t *testing.T) {
	dir := t.TempDir()
	calls := dir + "/calls"
	script := `#!/bin/sh
echo "$1" >> ` + calls + `
if [ "$1" = "-q" ]; then exit 3; fi
echo "0, NVIDIA H100 80GB HBM3, 3, 512, 81559, 31, 70.1, GPU-0f0e0d0c-0b0a-0908-0706-050403020101"
`
	smi := dir + "/nvidia-smi"
	if err := os.WriteFile(smi, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		readings, err := SampleGPUs(t.Context(), smi)
		if err != nil || len(readings) != 1 || readings[0].DriverVersion != "" {
			t.Fatalf("readings %+v %v", readings, err)
		}
	}
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(raw), "-q\n"); n != 1 {
		t.Fatalf("failed driver read tried %d times, want once", n)
	}
}
