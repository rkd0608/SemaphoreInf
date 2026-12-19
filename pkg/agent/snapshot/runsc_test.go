package snapshot

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func testRunsc(r Runner) Runsc {
	return Runsc{Root: "/run/semafore-snapshot/runsc", Runner: r, CUDACheckpointPath: "/opt/semafore/bin/cuda-checkpoint", OCISeccomp: true}
}

func TestRunscArgv(t *testing.T) {
	r := testRunsc(nil)
	cp, err := r.CheckpointArgs("src", CheckpointOpts{ImageDir: "/store/s/criu", WorkDir: "/w"})
	if err != nil {
		t.Fatal(err)
	}
	want := "--root /run/semafore-snapshot/runsc --platform systrap --nvproxy=true --overlay2=none --oci-seccomp checkpoint --image-path /store/s/criu --cuda-checkpoint-path /opt/semafore/bin/cuda-checkpoint --compression=none src"
	if got := strings.Join(cp, " "); got != want {
		t.Errorf("checkpoint argv\n got %s\nwant %s", got, want)
	}
	r.NvproxyDriverVersion = "595.112.07"
	r.DebugLogDir = "/var/log/runsc"
	cp, _ = r.CheckpointArgs("src", CheckpointOpts{ImageDir: "/i", LeaveRunning: true})
	joined := strings.Join(cp, " ")
	for _, s := range []string{"--nvproxy-driver-version=595.112.07", "--debug --debug-log=/var/log/runsc/", "--leave-running src"} {
		if !strings.Contains(joined, s) {
			t.Errorf("missing %q in %s", s, joined)
		}
	}
	rs, err := r.RestoreArgs("r1", RestoreOpts{ImageDir: "/i", Bundle: "/b", PidFile: "/w/init.pid"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(strings.Join(rs, " "), "restore --image-path /i --bundle /b --detach --direct-io=auto --pid-file /w/init.pid r1") {
		t.Errorf("restore argv %v", rs)
	}

	for name, bad := range map[string]Runsc{
		"no root":       {CUDACheckpointPath: "/x"},
		"relative root": {Root: "runsc", CUDACheckpointPath: "/x"},
		"bad abi":       {Root: "/r", CUDACheckpointPath: "/x", NvproxyDriverVersion: "595; rm -rf /"},
		"no cuda path":  {Root: "/r"},
		"relative cuda": {Root: "/r", CUDACheckpointPath: "bin/cuda-checkpoint"},
	} {
		if _, err := bad.CheckpointArgs("src", CheckpointOpts{ImageDir: "/i"}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if _, err := (Runsc{Root: "/r", NvproxyDriverVersion: "latest"}).RestoreArgs("r1", RestoreOpts{}); err != nil {
		t.Errorf("latest ABI refused: %v", err)
	}
}

func TestRunscCalls(t *testing.T) {
	f := newFakeRunner()
	f.outputs["runsc --platform"] = `[{"ID":"src","PID":1,"Cmd":"vllm"},{"ID":"src","PID":7,"Cmd":"python3"}]`
	r := testRunsc(f)
	ctx := context.Background()
	if err := r.Start(ctx, "src", "/b", "/l", "/p"); err != nil {
		t.Fatal(err)
	}
	pids, err := r.Pids(ctx, "src")
	if err != nil || !slices.Equal(pids, []int{1, 7}) {
		t.Errorf("pids %v %v", pids, err)
	}
	if _, err := r.Exec(ctx, "src", "nvidia-smi"); err != nil {
		t.Fatal(err)
	}
	if err := r.Checkpoint(ctx, "src", CheckpointOpts{ImageDir: "/i", WorkDir: "/w"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Restore(ctx, "r1", RestoreOpts{ImageDir: "/i", Bundle: "/b", WorkDir: "/w"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	var subs []string
	for _, c := range f.calls {
		i := slices.Index(c, "--oci-seccomp")
		subs = append(subs, c[i+1])
	}
	if !slices.Equal(subs, []string{"run", "ps", "exec", "checkpoint", "restore", "delete"}) {
		t.Errorf("subcommands %v", subs)
	}
	if !slices.Contains(f.calls[5], "--force") {
		t.Error("delete without --force")
	}
	for _, bad := range []string{"", "a/b", "../x"} {
		if err := r.Start(ctx, bad, "/b", "/l", "/p"); err == nil {
			t.Errorf("id %q accepted", bad)
		}
		if _, err := r.Pids(ctx, bad); err == nil {
			t.Errorf("pids id %q accepted", bad)
		}
		if _, err := r.Exec(ctx, bad); err == nil {
			t.Errorf("exec id %q accepted", bad)
		}
		if err := r.Delete(ctx, bad); err == nil {
			t.Errorf("delete id %q accepted", bad)
		}
		if err := r.Checkpoint(ctx, bad, CheckpointOpts{}); err == nil {
			t.Errorf("checkpoint id %q accepted", bad)
		}
		if err := r.Restore(ctx, bad, RestoreOpts{}); err == nil {
			t.Errorf("restore id %q accepted", bad)
		}
	}
	f.outputs["runsc --platform"] = "not json"
	if _, err := r.Pids(ctx, "src"); err == nil {
		t.Error("bad ps output accepted")
	}

	f.outputs["runsc --version"] = "runsc version release-20261214.0\nspec: 1.1.0\n"
	if v, err := r.Version(ctx); err != nil || v != "release-20261214.0" {
		t.Errorf("version %q %v", v, err)
	}
	f.outputs["runsc --version"] = "runsc version 0.0.0\n"
	if _, err := r.Version(ctx); err == nil {
		t.Error("unparseable version accepted")
	}
	f.errs["runsc --version"] = errors.New("not installed")
	if _, err := r.Version(ctx); err == nil {
		t.Error("missing runsc accepted")
	}
}

func runscFacts() HostFacts {
	h := h100Facts()
	h.CRIU, h.CudaCheckpoint = "", ""
	h.Runtime, h.Runsc, h.NvproxyABI = RuntimeRunsc, "release-20261214.0", "595.112.07"
	return h
}

func TestRunscKeyAndCompatibility(t *testing.T) {
	id := testIdentity()
	runcKey, err := Key(id, h100Facts(), GPUModePlugin)
	if err != nil {
		t.Fatal(err)
	}
	runscKey, err := Key(id, runscFacts(), GPUModeRunsc)
	if err != nil {
		t.Fatal(err)
	}
	if runcKey == runscKey {
		t.Error("runc and runsc snapshots share a key")
	}
	noABI := runscFacts()
	noABI.NvproxyABI = ""
	if _, err := Key(id, noABI, GPUModeRunsc); err == nil {
		t.Error("runsc facts without an ABI keyed")
	}
	m := Manifest{Schema: ManifestSchema, Identity: id, Host: runscFacts(), GPUMode: GPUModeRunsc}
	if r := m.Compatible(id, runscFacts(), GPUModeRunsc); r != "" {
		t.Errorf("same host: %s", r)
	}
	for want, mutate := range map[string]func(*HostFacts){
		ReasonRuntime:    func(h *HostFacts) { h.Runtime = "" },
		ReasonNvproxyABI: func(h *HostFacts) { h.NvproxyABI = "595.112.13" },
		ReasonTool:       func(h *HostFacts) { h.Runsc = "release-20261207.4" },
		ReasonDriver:     func(h *HostFacts) { h.Driver = "580.126.20" },
	} {
		h := runscFacts()
		mutate(&h)
		if got := m.Compatible(id, h, GPUModeRunsc); got != want {
			t.Errorf("want %s, got %q", want, got)
		}
	}
	// CRIU versions do not matter to a gVisor snapshot.
	h := runscFacts()
	h.CRIU = "4.4"
	if got := m.Compatible(id, h, GPUModeRunsc); got != "" {
		t.Errorf("criu version mattered for runsc: %s", got)
	}
}

func TestFactsReaderRunsc(t *testing.T) {
	f := newFakeRunner()
	f.outputs["nvidia-smi --query-gpu=name,compute_cap,uuid,driver_version"] = "NVIDIA H100 80GB HBM3, 9.0, GPU-1, 595.112.07\n"
	f.outputs["nvidia-smi"] = "| NVIDIA-SMI 595.112.07   Driver Version: 595.112.07   CUDA Version: 13.2 |"
	f.outputs["runsc --version"] = "runsc version release-20261214.0\n"
	rs := testRunsc(f)
	reader := FactsReader{Runner: f, SMCounts: map[string]int{"GPU-1": 132}, Runsc: &rs}
	facts, err := reader.Read(context.Background(), []string{"GPU-1"})
	if err != nil {
		t.Fatal(err)
	}
	if facts.Runtime != RuntimeRunsc || facts.Runsc != "release-20261214.0" || facts.NvproxyABI != "595.112.07" || facts.CRIU != "" {
		t.Errorf("facts %+v", facts)
	}
	rs.NvproxyDriverVersion = "595.112.07"
	f.outputs["nvidia-smi --query-gpu=name,compute_cap,uuid,driver_version"] = "NVIDIA H100 80GB HBM3, 9.0, GPU-1, 595.112.13\n"
	facts, err = reader.Read(context.Background(), []string{"GPU-1"})
	if err != nil || facts.NvproxyABI != "595.112.07" || facts.Driver != "595.112.13" {
		t.Errorf("forced ABI facts %+v %v", facts, err)
	}
	f.errs["runsc --version"] = errors.New("missing")
	if _, err := reader.Read(context.Background(), []string{"GPU-1"}); err == nil {
		t.Error("facts without runsc accepted")
	}
}

func TestSnapshotterRunscMode(t *testing.T) {
	r := newRig(t, GPUModeRunsc)
	r.facts.facts = runscFacts()
	m := r.checkpoint(t)
	if m.GPUMode != GPUModeRunsc || m.Phases["runsc_checkpoint"] <= 0 || m.Phases["criu_dump"] != 0 {
		t.Errorf("manifest %+v", m)
	}
	if len(r.gpu.ops) != 0 {
		t.Errorf("host ran cuda-checkpoint on a runsc container: %v", r.gpu.ops)
	}
	res, err := r.s.Restore(context.Background(), restoreReq("r1"))
	if err != nil || res.Phases["runsc_restore"] <= 0 {
		t.Fatalf("restore %+v %v", res, err)
	}
	// A runc host cannot restore it: the runtime is part of the key, so it is a miss.
	r.facts.facts = h100Facts()
	r.s.Mode = GPUModePlugin
	if _, err := r.s.Restore(context.Background(), restoreReq("r2")); !isReason(err, ReasonNoSnapshot) {
		t.Errorf("runc host restored a runsc snapshot: %v", err)
	}
	// Mode and facts must agree.
	r2 := newRig(t, GPUModeRunsc)
	if _, err := r2.s.Checkpoint(context.Background(), CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}}); err == nil {
		t.Error("runsc mode with runc facts accepted")
	}
}

func isReason(err error, reason string) bool {
	var fb *FallbackError
	return errors.As(err, &fb) && fb.Reason == reason
}
