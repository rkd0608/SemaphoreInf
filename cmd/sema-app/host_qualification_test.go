package main

import (
	"github.com/semaphoreinf/platform/pkg/appspec"
	"strings"
	"testing"
)

func TestRetainedHostQualificationStaysPendingAndPinsInputs(t *testing.T) {
	c := reviewedPoolFixture()
	r := &c.RetainedHosts[0]
	r.Profile.Machine.GPU = appspec.GPU{Type: "H100", Count: 1}
	r.Profile.Machine.Platform, r.Profile.Machine.Preset = "gpu-h100-sxm", "1gpu-16vcpu-200gb"
	r.Profile.Machine.GPUProfilePath = "/opt/semaphore/gpu.json"
	r.Profile.Machine.GPUProfileSHA256 = strings.Repeat("d", 64)
	r.Worker.GPUProfilePath = r.Profile.Machine.GPUProfilePath
	r.Worker.RuntimeProfileSHA256 = r.Profile.Machine.GPUProfileSHA256
	id, place := r.Profile.Identity()
	r.Worker.Profile = id
	r.Worker.Placement = place
	c.PhysicalProfile = id
	c.GPUType = "H100"
	r.Limits.GPUs = 1
	probe := appspec.Spec{GPU: appspec.GPU{Type: "H100", Count: 1}, Image: "probe@sha256:" + strings.Repeat("a", 64)}
	pins := map[string]string{"pool_config": strings.Repeat("a", 64), "probe_spec": strings.Repeat("b", 64), "agent_binary": r.Profile.Machine.AgentSHA256, "gpu_runtime_profile": r.Profile.Machine.GPUProfileSHA256}
	packet, err := prepareRetainedHostQualification(c, probe, pins)
	if err != nil {
		t.Fatal(err)
	}
	if packet.Status != "prepared_not_executed" || packet.PaidAuthorization != "not_granted" || len(packet.Cases) != 7 {
		t.Fatal("preparation promoted to qualification", packet)
	}
	for _, row := range packet.Cases {
		if row.Status != "pending" || len(row.RequiredEvidence) == 0 {
			t.Fatal("case lacks evidence contract", row)
		}
	}
	pins["agent_binary"] = strings.Repeat("f", 64)
	if _, err := prepareRetainedHostQualification(c, probe, pins); err == nil {
		t.Fatal("binary drift accepted")
	}
	pins["agent_binary"] = r.Profile.Machine.AgentSHA256
	probe.Image = "probe@sha256:short"
	if _, err := prepareRetainedHostQualification(c, probe, pins); err == nil {
		t.Fatal("unpinned probe accepted")
	}
	probe.Image = "probe@sha256:" + strings.Repeat("a", 64)
	probe.GPU.Type = "A100"
	if _, err := prepareRetainedHostQualification(c, probe, pins); err == nil {
		t.Fatal("different GPU accepted")
	}
}

func TestRetainedHostCommandsReachPublicEntry(t *testing.T) {
	for _, name := range []string{"nebius-host-bootstrap", "retained-host-qualification"} {
		if lookupCLICommand(name) == nil {
			t.Fatalf("%s absent from CLI registry", name)
		}
		err := run([]string{name, "--help"})
		if err != nil {
			t.Fatalf("%s help unreachable: %v", name, err)
		}
	}
}

// Plan 38 M2: a multi-GPU host is qualified with a probe that uses a GPU set, up to the host's
// GPUs and the per-replica maximum.
func TestRetainedHostQualificationTakesASetSizedProbe(t *testing.T) {
	c := reviewedPoolFixture()
	r := &c.RetainedHosts[0]
	r.Profile.Machine.GPU = appspec.GPU{Type: "H100", Count: 8}
	r.Profile.Machine.Platform, r.Profile.Machine.Preset = "gpu-h100-sxm", "8gpu-128vcpu-1600gb"
	r.Profile.Machine.GPUProfilePath = "/opt/semaphore/gpu.json"
	r.Profile.Machine.GPUProfileSHA256 = strings.Repeat("d", 64)
	r.Worker.GPUProfilePath = r.Profile.Machine.GPUProfilePath
	r.Worker.RuntimeProfileSHA256 = r.Profile.Machine.GPUProfileSHA256
	id, place := r.Profile.Identity()
	r.Worker.Profile, r.Worker.Placement = id, place
	c.PhysicalProfile, c.GPUType = id, "H100"
	r.Limits.GPUs = 8
	pins := map[string]string{"pool_config": strings.Repeat("a", 64), "probe_spec": strings.Repeat("b", 64), "agent_binary": r.Profile.Machine.AgentSHA256, "gpu_runtime_profile": r.Profile.Machine.GPUProfileSHA256}
	probe := appspec.Spec{GPU: appspec.GPU{Type: "H100", Count: 8}, Image: "probe@sha256:" + strings.Repeat("a", 64)}
	for _, n := range []int{1, 2, 4, 8} {
		probe.GPU.Count = n
		if _, err := prepareRetainedHostQualification(c, probe, pins); err != nil {
			t.Fatalf("%d-GPU probe on an 8-GPU host: %v", n, err)
		}
	}
	for _, n := range []int{0, 9} {
		probe.GPU.Count = n
		if _, err := prepareRetainedHostQualification(c, probe, pins); err == nil {
			t.Fatalf("%d-GPU probe accepted", n)
		}
	}
}
