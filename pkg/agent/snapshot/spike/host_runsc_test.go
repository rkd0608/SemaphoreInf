package spike

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/semaphoreinf/platform/pkg/agent/hardening"
	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

const hardenedStatus = "Uid:\t65532\t65532\t65532\t65532\nGid:\t65532\t65532\t65532\t65532\n" +
	"CapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\n" +
	"NoNewPrivs:\t1\nSeccomp:\t2\n"

func newHardenedHost(t *testing.T, runtime string, mutate func(*HostConfig)) (*Host, *hostRunner) {
	t.Helper()
	t.Setenv(snapshot.FlagEnv, "1")
	root := t.TempDir()
	cdi := filepath.Join(root, "nvidia.yaml")
	if err := os.WriteFile(cdi, []byte("cdiVersion: 0.5.0\nkind: nvidia.com/gpu\ndevices:\n- name: "+testGPU+"\n  containerEdits:\n    env: [NVIDIA_VISIBLE_DEVICES=void]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := HostConfig{
		Image: testImage, Org: "acme", App: "spike", Revision: "r1", GPUUUID: testGPU, Model: "qwen",
		Port: fakeVLLM(t), WorkRoot: filepath.Join(root, "work"), CDIPath: cdi, Runtime: runtime, Harden: true,
		Mounts: []snapshot.Mount{
			{Source: "/weights/qwen", Dest: "/weights", ReadOnly: true},
			{Source: "/scratch/cache", Dest: "/var/cache/semafore"},
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	r := &hostRunner{markers: map[string]bool{}, smiPids: "200\n300\n", status: hardenedStatus}
	h, err := NewHost(cfg, r)
	if err != nil {
		t.Fatal(err)
	}
	return h, r
}

func TestRunscHostSetupAndDriver(t *testing.T) {
	ctx := context.Background()
	h, r := newHardenedHost(t, RuntimeRunsc, nil)
	if h.cfg.Mode != snapshot.GPUModeRunsc || h.facts.Runsc == nil {
		t.Fatalf("runsc host mode %s facts %+v", h.cfg.Mode, h.facts)
	}
	if err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Process struct {
			User struct {
				UID uint32 `json:"uid"`
			} `json:"user"`
			Env []string `json:"env"`
		} `json:"process"`
		Root        struct{ Readonly bool } `json:"root"`
		Mounts      []struct{ Destination, Source string }
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(h.layer.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Process.User.UID != hardening.DefaultUID || !spec.Root.Readonly || !slices.Contains(spec.Process.Env, "HOME=/tmp") {
		t.Errorf("hardened spec %+v", spec)
	}
	if spec.Annotations["org.criu.config"] != "" {
		t.Error("runsc bundle carries a CRIU config")
	}
	if !slices.ContainsFunc(spec.Mounts, func(m struct{ Destination, Source string }) bool {
		return m.Destination == cudaCheckpointInContainer && m.Source == "/usr/local/bin/cuda-checkpoint"
	}) {
		t.Errorf("cuda-checkpoint not mounted: %+v", spec.Mounts)
	}
	if _, err := os.Stat(filepath.Join(h.cfg.WorkRoot, "criu.conf")); err == nil {
		t.Error("runsc setup wrote a CRIU config")
	}
	inst, err := h.FreshStart(ctx, "fresh-ref")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := h.Processes(ctx, inst); err != nil || n != 2 {
		t.Errorf("sandbox CUDA processes %d %v", n, err)
	}
	if problems, err := h.CheckProfile(ctx, inst); err != nil || len(problems) != 0 {
		t.Errorf("hardened sandbox flagged: %v %v", problems, err)
	}
	r.status = "Uid:\t0\t0\t0\t0\nGid:\t0\t0\t0\t0\nCapEff:\t00000000a80425fb\nNoNewPrivs:\t0\nSeccomp:\t0\n"
	if problems, _ := h.CheckProfile(ctx, inst); len(problems) < 4 {
		t.Errorf("root sandbox not flagged: %v", problems)
	}
	if err := h.WriteMarker(ctx, inst, "ref"); err != nil {
		t.Fatal(err)
	}
	if has, err := h.HasMarker(ctx, inst, "ref"); err != nil || !has {
		t.Errorf("marker %v %v", has, err)
	}
	if err := h.Stop(ctx, inst); err != nil {
		t.Errorf("stop: %v", err)
	}
	calls := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"runsc --root " + filepath.Join(h.cfg.WorkRoot, "runsc") + " --platform systrap --nvproxy=true --overlay2=none --nvproxy-driver-version=595.112.07 --oci-seccomp",
		"run --detach --bundle",
		"apparmor_parser -r -W " + filepath.Join(h.cfg.WorkRoot, "apparmor", "semafore-hardened"),
		"delete --force fresh-ref",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing call %q in\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "runc --root") {
		t.Error("runsc host called runc to run a container")
	}
}

func TestHostRuntimeRefusals(t *testing.T) {
	t.Setenv(snapshot.FlagEnv, "1")
	good := HostConfig{Image: testImage, GPUUUID: testGPU, Model: "m", WorkRoot: "/var/lib/x"}
	for name, mutate := range map[string]func(*HostConfig){
		"unknown runtime":     func(c *HostConfig) { c.Runtime = "kata" },
		"manual under runsc":  func(c *HostConfig) { c.Runtime = RuntimeRunsc; c.Mode = snapshot.GPUModeManual },
		"runsc mode for runc": func(c *HostConfig) { c.Mode = snapshot.GPUModeRunsc },
	} {
		c := good
		mutate(&c)
		if _, err := NewHost(c, &hostRunner{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	h, err := NewHost(HostConfig{Image: testImage, GPUUUID: testGPU, Model: "m", WorkRoot: "/var/lib/x", Harden: true}, &hostRunner{})
	if err != nil || h.cfg.MemoryBytes != 160<<30 || h.cfg.PIDs != 32768 || h.cfg.TmpfsMB != 16<<10 {
		t.Errorf("hardening defaults %+v %v", h.cfg, err)
	}
}

func TestHardenedSetupRefusesRootEngine(t *testing.T) {
	h, _ := newHardenedHost(t, RuntimeRunc, func(c *HostConfig) { c.RequiresRoot = true })
	err := h.Setup(context.Background())
	if hardening.ReasonOf(err) != hardening.ReasonRequiresRoot {
		t.Fatalf("root-requiring engine: %v", err)
	}
}

// runcHostFS is a host root with three hardened runc processes (runc ps prints 100, 200, 300).
func runcHostFS() fstest.MapFS {
	m := fstest.MapFS{}
	dev := fs.ModeDevice | fs.ModeCharDevice | 0o666
	for _, pid := range []string{"100", "200", "300"} {
		proc := "proc/" + pid
		m[proc+"/status"] = &fstest.MapFile{Data: []byte(hardenedStatus)}
		m[proc+"/attr/apparmor/current"] = &fstest.MapFile{Data: []byte("semafore-hardened (enforce)\n")}
		m[proc+"/mountinfo"] = &fstest.MapFile{Data: []byte("1 0 0:1 / / ro - overlay overlay rw\n2 1 0:2 / /tmp rw - tmpfs tmpfs rw\n3 1 8:1 /c /var/cache/semafore rw - ext4 /dev/sda1 rw\n")}
		m[proc+"/root/dev/null"] = &fstest.MapFile{Mode: dev}
		m[proc+"/cgroup"] = &fstest.MapFile{Data: []byte("0::/spike\n")}
	}
	m["sys/fs/cgroup/spike/pids.max"] = &fstest.MapFile{Data: []byte("32768\n")}
	m["sys/fs/cgroup/spike/memory.max"] = &fstest.MapFile{Data: []byte("171798691840\n")}
	m["sys/fs/cgroup/spike/memory.swap.max"] = &fstest.MapFile{Data: []byte("0\n")}
	return m
}

func TestRuncHostChecksEveryProcess(t *testing.T) {
	ctx := context.Background()
	h, _ := newHardenedHost(t, RuntimeRunc, nil)
	if err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if problems := hardening.CheckSpec(h.layer.Spec, *h.profile); len(problems) != 0 {
		t.Fatalf("hardened runc bundle fails CheckSpec: %v", problems)
	}
	host := runcHostFS()
	h.hostFS = host
	inst := Instance{ID: "restore-01"}
	if problems, err := h.CheckProfile(ctx, inst); err != nil || len(problems) != 0 {
		t.Fatalf("hardened processes flagged: %v %v", problems, err)
	}
	host["proc/300/status"] = &fstest.MapFile{Data: []byte(strings.Replace(hardenedStatus, "NoNewPrivs:\t1", "NoNewPrivs:\t0", 1))}
	problems, err := h.CheckProfile(ctx, inst)
	if err != nil || len(problems) != 1 || !strings.HasPrefix(problems[0], "pid 300: no-new-privileges") {
		t.Errorf("one bad process: %v %v", problems, err)
	}
	unhardened, _ := newTestHost(t, fakeVLLM(t))
	if problems, err := unhardened.CheckProfile(ctx, inst); problems != nil || err != nil {
		t.Errorf("unhardened host checked a profile: %v %v", problems, err)
	}
}

func TestRunscHostNvproxyDriverPolicy(t *testing.T) {
	ctx := context.Background()
	h, r := newHardenedHost(t, RuntimeRunsc, nil)
	r.driver = "580.196.11"
	if err := h.Setup(ctx); err == nil || !strings.Contains(err.Error(), snapshot.ReasonNvproxyDriver) {
		t.Fatalf("unapproved driver: %v", err)
	}
	h, r = newHardenedHost(t, RuntimeRunsc, func(c *HostConfig) { c.NvproxyOverride = true })
	r.driver = "580.196.11"
	if err := h.Setup(ctx); err != nil || h.runsc.NvproxyDriverVersion != "" || !h.nvproxy.Overridden {
		t.Fatalf("override: %v %+v", err, h.nvproxy)
	}
	h, r = newHardenedHost(t, RuntimeRunsc, nil)
	r.driver = "595.112.07"
	if err := h.Setup(ctx); err != nil || h.runsc.NvproxyDriverVersion != "" || h.nvproxy.ABI != "595.112.07" {
		t.Fatalf("native 07: %v %+v", err, h.nvproxy)
	}
}
