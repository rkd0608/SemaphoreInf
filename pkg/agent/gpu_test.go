package agent

import (
	"context"
	"errors"
	"testing"
)

func TestParseGPUQueryReadsEveryDevice(t *testing.T) {
	out := []byte("0, NVIDIA H100 80GB HBM3, 87, 61234, 81559, 64, 512.33\n1, NVIDIA H100 80GB HBM3, 3, 512, 81559, 41, [N/A]\n")
	got, err := ParseGPUQuery(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("devices %d", len(got))
	}
	a := got[0]
	if a.Index != 0 || a.Name != "NVIDIA H100 80GB HBM3" || a.UtilPct != 87 || a.MemUsedMiB != 61234 || a.MemTotalMiB != 81559 || a.TempC == nil || *a.TempC != 64 || a.PowerW == nil || *a.PowerW != 512.33 {
		t.Fatalf("first device %+v", a)
	}
	if got[1].PowerW != nil {
		t.Fatal("an unsupported reading must stay absent, not zero")
	}
}

func TestParseGPUQueryRefusesWhatItCannotRead(t *testing.T) {
	for name, out := range map[string]string{
		"few fields":      "0, H100, 87\n",
		"bad util":        "0, H100, lots, 1, 2, 3, 4\n",
		"util over 100":   "0, H100, 101, 1, 2, 3, 4\n",
		"used past total": "0, H100, 50, 9, 2, 3, 4\n",
		"empty":           "",
	} {
		if _, err := ParseGPUQuery([]byte(out)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	many := ""
	for range MaxGPUs + 1 {
		many += "0, H100, 1, 1, 2, 3, 4\n"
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
