package snapshot

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestSMIProcesses(t *testing.T) {
	f := newFakeRunner()
	f.outputs["nvidia-smi --query-compute-apps=pid"] = "4321\n4400\n9999\n"
	s := SMIProcesses{GPUs: []string{"GPU-1", "GPU-2"}, Runner: f}
	got, err := s.CUDAPids(context.Background(), []int{50, 4321, 4400})
	if err != nil || !slices.Equal(got, []int{4321, 4400}) {
		t.Fatalf("cuda pids %v %v", got, err)
	}
	if call := f.joined()[0]; call != "nvidia-smi --query-compute-apps=pid --format=csv,noheader --id=GPU-1,GPU-2" {
		t.Errorf("call %q", call)
	}
	f.outputs["nvidia-smi --query-compute-apps=pid"] = "[N/A]\n"
	if _, err := s.CUDAPids(context.Background(), []int{1}); err == nil {
		t.Error("unparsable pid accepted")
	}
	f.errs["nvidia-smi --query-compute-apps=pid"] = errors.New("smi failed")
	if _, err := s.CUDAPids(context.Background(), []int{1}); err == nil {
		t.Error("nvidia-smi failure ignored")
	}
}

func TestParseNsPid(t *testing.T) {
	status := "Name:\tpython3\nTgid:\t4321\nNSpid:\t4321\t7\nNSpgid:\t4321\t1\n"
	if got, err := ParseNsPid([]byte(status)); err != nil || got != 7 {
		t.Errorf("nested: %d %v", got, err)
	}
	if got, err := ParseNsPid([]byte("NSpid:\t88\n")); err != nil || got != 88 {
		t.Errorf("host namespace: %d %v", got, err)
	}
	for _, bad := range []string{"Name:\tx\n", "NSpid:\n", "NSpid:\tabc\n"} {
		if _, err := ParseNsPid([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, err := ProcNsPid(-5); err == nil {
		t.Error("absent pid accepted")
	}
}

func TestManualRestoreNeedsEveryCUDAProcess(t *testing.T) {
	r := newRig(t, GPUModeManual)
	r.checkpoint(t)
	r.rt.restorePidsFor = []int{60, 5321} // the engine core (ns 400) did not come back
	_, err := r.s.Restore(context.Background(), restoreReq("r1"))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonGPURestore {
		t.Fatalf("err %v", err)
	}
}
