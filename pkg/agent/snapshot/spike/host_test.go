package spike

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

const testImage = "registry.example/semafore/vllm@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
const testGPU = "GPU-11111111-2222-3333-4444-555555555555"

// hostRunner fakes the host tools the Host calls: docker, runc, tar, mount, nvidia-smi.
type hostRunner struct {
	mu      sync.Mutex
	calls   []string
	markers map[string]bool
	smiPids string
	// status is what `cat /proc/1/status` prints inside a runsc sandbox.
	status string
	// driver is the host driver nvidia-smi reports; default 595.112.13.
	driver string
}

func (r *hostRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	line := strings.Join(append([]string{name}, args...), " ")
	r.calls = append(r.calls, line)
	switch {
	case name == "docker" && args[0] == "create":
		return []byte("cafe\n"), nil
	case name == "docker" && args[0] == "image":
		return []byte(`{"Entrypoint":["vllm","serve"],"Cmd":["/weights"],"Env":["PATH=/usr/bin"],"WorkingDir":"/app"}`), nil
	case name == "runc" && args[0] == "spec":
		return nil, os.WriteFile(filepath.Join(args[2], "config.json"), []byte(`{"ociVersion":"1.2.1","process":{},"linux":{"namespaces":[{"type":"pid"},{"type":"network"},{"type":"ipc"},{"type":"uts"},{"type":"mount"},{"type":"cgroup"}]}}`), 0o600)
	case name == "runsc" && slices.Contains(args, "--version"):
		return []byte("runsc version release-20261214.0\n"), nil
	case name == "runsc" && slices.Contains(args, "ps"):
		return []byte(`[{"PID":1},{"PID":7}]`), nil
	case name == "runsc" && slices.Contains(args, "exec") && slices.Contains(args, "nvidia-smi"):
		return []byte("1\n7\n"), nil
	case name == "runsc" && slices.Contains(args, "exec") && slices.Contains(args, "/proc/1/status"):
		return []byte(r.status), nil
	case (name == "runc" || name == "runsc") && slices.Contains(args, "exec"):
		cmd := args[len(args)-1]
		switch {
		case strings.Contains(cmd, "torch"):
			return []byte("132\n"), nil
		case strings.HasPrefix(cmd, "echo session > "):
			r.markers[strings.TrimPrefix(cmd, "echo session > ")] = true
			return nil, nil
		case strings.HasPrefix(cmd, "if [ -e "):
			p := strings.Fields(cmd)[3]
			if r.markers[p] {
				return []byte("present\n"), nil
			}
			return []byte("absent\n"), nil
		}
	case name == "runc" && slices.Contains(args, "ps"):
		return []byte("[100, 200, 300]"), nil
	case (name == "runc" || name == "runsc") && slices.Contains(args, "delete"):
		return nil, errors.New("runc delete: container does not exist")
	case name == "nvidia-smi" && len(args) > 0 && args[0] == "--query-compute-apps=pid":
		return []byte(r.smiPids), nil
	case name == "nvidia-smi" && len(args) == 0:
		return []byte("| NVIDIA-SMI 595.112.13   Driver Version: 595.112.13   CUDA Version: 13.2 |"), nil
	case name == "nvidia-smi" && args[0] == "--query-gpu=name,compute_cap,uuid,driver_version":
		driver := r.driver
		if driver == "" {
			driver = "595.112.13"
		}
		return []byte("NVIDIA H100 80GB HBM3, 9.0, GPU-1, " + driver + "\n"), nil
	case name == "nvidia-smi" && args[0] == "--query-gpu=memory.used":
		return []byte("512\n"), nil
	}
	return nil, nil
}

func (r *hostRunner) RunLogged(ctx context.Context, _ string, name string, args ...string) error {
	_, err := r.Run(ctx, name, args...)
	return err
}

// fakeVLLM serves /health and /v1/completions on a fixed port of the loopback.
func fakeVLLM(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			w.WriteHeader(http.StatusOK)
		case "/v1/completions":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["model"] != "qwen" {
				http.Error(w, "unknown model", http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"choices": []map[string]any{{"text": "Paris seed=" + strconv.Itoa(int(body["seed"].(float64)))}}})
		}
	})}}
	srv.Start()
	t.Cleanup(srv.Close)
	return ln.Addr().(*net.TCPAddr).Port
}

func newTestHost(t *testing.T, port int) (*Host, *hostRunner) {
	t.Helper()
	t.Setenv(snapshot.FlagEnv, "1")
	root := t.TempDir()
	cdi := filepath.Join(root, "nvidia.yaml")
	if err := os.WriteFile(cdi, []byte("cdiVersion: 0.5.0\nkind: nvidia.com/gpu\ndevices:\n- name: "+testGPU+"\n  containerEdits:\n    env: [NVIDIA_VISIBLE_DEVICES=void]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &hostRunner{markers: map[string]bool{}, smiPids: "200\n300\n999\n"}
	h, err := NewHost(HostConfig{
		Image: testImage, Org: "semafore", App: "spike", Revision: "r1", GPUUUID: testGPU, Model: "qwen",
		Port: port, WorkRoot: filepath.Join(root, "work"), CDIPath: cdi,
		Mounts: []snapshot.Mount{{Source: "/weights/qwen", Dest: "/weights", ReadOnly: true}},
	}, r)
	if err != nil {
		t.Fatal(err)
	}
	return h, r
}

func TestNewHostRefusals(t *testing.T) {
	t.Setenv(snapshot.FlagEnv, "")
	if _, err := NewHost(HostConfig{}, &hostRunner{}); !errors.Is(err, snapshot.ErrDisabled) {
		t.Errorf("flag off: %v", err)
	}
	t.Setenv(snapshot.FlagEnv, "1")
	good := HostConfig{Image: testImage, GPUUUID: testGPU, Model: "m", WorkRoot: "/var/lib/x"}
	for name, mutate := range map[string]func(*HostConfig){
		"tag image":     func(c *HostConfig) { c.Image = "vllm/vllm-openai:latest" },
		"gpu index":     func(c *HostConfig) { c.GPUUUID = "0" },
		"no model":      func(c *HostConfig) { c.Model = "" },
		"relative root": func(c *HostConfig) { c.WorkRoot = "work" },
	} {
		c := good
		mutate(&c)
		if _, err := NewHost(c, &hostRunner{}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	h, err := NewHost(good, &hostRunner{})
	if err != nil || h.cfg.Port != 8000 || h.cfg.Mode != snapshot.GPUModePlugin || h.cfg.CDIPath != "/etc/cdi/nvidia.yaml" {
		t.Errorf("defaults: %+v %v", h, err)
	}
}

func TestHostSetupAndDriver(t *testing.T) {
	ctx := context.Background()
	port := fakeVLLM(t)
	h, r := newTestHost(t, port)
	if err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	id := h.Identity()
	if id.ImageDigest != "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef" || !strings.HasPrefix(id.RevisionConfigDigest, "sha256:") {
		t.Errorf("identity %+v", id)
	}
	var spec struct {
		Process struct {
			Args []string `json:"args"`
			Env  []string `json:"env"`
		} `json:"process"`
		Annotations map[string]string `json:"annotations"`
	}
	if err := json.Unmarshal(h.layer.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(spec.Process.Args, []string{"vllm", "serve", "/weights"}) ||
		!slices.Contains(spec.Process.Env, "VLLM_SERVER_DEV_MODE=1") || !slices.Contains(spec.Process.Env, "NVIDIA_VISIBLE_DEVICES=void") ||
		!strings.HasSuffix(spec.Annotations["org.criu.config"], "criu.conf") {
		t.Errorf("spec %+v", spec)
	}
	conf, err := os.ReadFile(filepath.Join(h.cfg.WorkRoot, "criu.conf"))
	if err != nil || strings.Contains(string(conf), "libdir") {
		t.Errorf("plugin-mode CRIU config %q %v", conf, err)
	}
	inst, err := h.FreshStart(ctx, "fresh-ref")
	if err != nil {
		t.Fatal(err)
	}
	if h.facts.SMCounts[testGPU] != 132 {
		t.Errorf("SM count probe: %v", h.facts.SMCounts)
	}
	out, err := h.Generate(ctx, inst, Prompt{Text: "France", MaxTokens: 4, Seed: 7})
	if err != nil || out != "Paris seed=7" {
		t.Errorf("generate %q %v", out, err)
	}
	n, err := h.Processes(ctx, inst)
	if err != nil || n != 2 {
		t.Errorf("processes %d %v", n, err)
	}
	if has, err := h.HasMarker(ctx, inst, "ref"); err != nil || has {
		t.Errorf("marker before write: %v %v", has, err)
	}
	if err := h.WriteMarker(ctx, inst, "ref"); err != nil {
		t.Fatal(err)
	}
	if has, err := h.HasMarker(ctx, inst, "ref"); err != nil || !has {
		t.Errorf("marker after write: %v %v", has, err)
	}
	if err := h.WriteMarker(ctx, inst, "../etc"); err == nil {
		t.Error("unsafe marker accepted")
	}
	if mem, err := h.GPUMemoryUsedMiB(ctx); err != nil || mem != 512 {
		t.Errorf("gpu memory %d %v", mem, err)
	}
	if err := h.Stop(ctx, inst); err != nil {
		t.Errorf("stop of a gone container: %v", err)
	}
	if err := h.DropCaches(ctx); err != nil {
		t.Fatal(err)
	}
	calls := strings.Join(r.calls, "\n")
	for _, want := range []string{
		"docker create --platform linux/amd64 " + testImage,
		"docker export --output",
		"docker rm --force cafe",
		"mount -t overlay overlay",
		"run --detach --bundle " + filepath.Join(h.cfg.WorkRoot, "containers", "fresh-ref", "bundle"),
		"nvidia-smi --query-compute-apps=pid --format=csv,noheader --id=" + testGPU,
		"sh -c sync && echo 3 > /proc/sys/vm/drop_caches",
	} {
		if !strings.Contains(calls, want) {
			t.Errorf("missing call %q in\n%s", want, calls)
		}
	}
	// A second setup reuses the unpacked image.
	before := len(r.calls)
	if err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(r.calls[before:], "\n"), "docker export") {
		t.Error("setup exported the image twice")
	}
}

func TestHostRestoreFallsBackWithoutSnapshot(t *testing.T) {
	ctx := context.Background()
	h, _ := newTestHost(t, fakeVLLM(t))
	h.cfg.SMCount = 132
	h.facts.SMCounts[testGPU] = 132
	if err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	// FactsReader reads nvidia-smi through the fake, which prints no GPU: host facts fail.
	_, _, err := h.Restore(ctx, "restore-01")
	var fb *snapshot.FallbackError
	if !errors.As(err, &fb) || fb.Reason != snapshot.ReasonHostFacts {
		t.Fatalf("restore without facts: %v", err)
	}
}

func TestReadAll(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	rate, err := readAll(dir, []snapshot.FileEntry{{Path: "a"}})
	if err != nil || rate <= 0 {
		t.Errorf("rate %v %v", rate, err)
	}
	if _, err := readAll(dir, nil); err == nil {
		t.Error("empty read accepted")
	}
	if _, err := readAll(dir, []snapshot.FileEntry{{Path: "missing"}}); err == nil {
		t.Error("missing file accepted")
	}
}
