package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// runcTemplate is a trimmed `runc spec` output.
const runcTemplate = `{
  "ociVersion": "1.2.1",
  "process": {"terminal": true, "user": {"uid": 0, "gid": 0}, "args": ["sh"], "env": ["PATH=/usr/bin"], "cwd": "/",
    "capabilities": {"bounding": ["CAP_KILL"]}, "noNewPrivileges": true},
  "root": {"path": "rootfs", "readonly": true},
  "hostname": "runc",
  "mounts": [
    {"destination": "/proc", "type": "proc", "source": "proc"},
    {"destination": "/dev/shm", "type": "tmpfs", "source": "shm", "options": ["nosuid","noexec","nodev","mode=1777","size=65536k"]}
  ],
  "linux": {
    "resources": {"devices": [{"allow": false, "access": "rwm"}]},
    "namespaces": [{"type": "pid"}, {"type": "network"}, {"type": "ipc"}, {"type": "uts"}, {"type": "mount"}],
    "maskedPaths": ["/proc/kcore"]
  }
}`

const cdiYAML = `cdiVersion: 0.5.0
kind: nvidia.com/gpu
devices:
- name: "0"
  containerEdits:
    deviceNodes:
    - path: /dev/nvidia0
- name: GPU-11111111-2222-3333-4444-555555555555
  containerEdits:
    deviceNodes:
    - path: /dev/nvidia0
containerEdits:
  env:
  - NVIDIA_VISIBLE_DEVICES=void
  deviceNodes:
  - path: /dev/nvidiactl
  - path: /dev/nvidia-uvm
  hooks:
  - hookName: createContainer
    path: /usr/bin/nvidia-cdi-hook
    args: [nvidia-cdi-hook, update-ldcache, --folder, /usr/lib/x86_64-linux-gnu]
  mounts:
  - hostPath: /usr/lib/x86_64-linux-gnu/libcuda.so.595.112.13
    containerPath: /usr/lib/x86_64-linux-gnu/libcuda.so.595.112.13
    options: [ro, nosuid, nodev, bind]
`

func fakeStat(path string) (DeviceInfo, error) {
	switch path {
	case "/dev/nvidia0":
		return DeviceInfo{Type: "c", Major: 195, Minor: 0, FileMode: 0o666}, nil
	case "/dev/nvidiactl":
		return DeviceInfo{Type: "c", Major: 195, Minor: 255, FileMode: 0o666}, nil
	case "/dev/nvidia-uvm":
		return DeviceInfo{Type: "c", Major: 509, Minor: 0, FileMode: 0o666}, nil
	}
	return DeviceInfo{}, errors.New("no such device")
}

func TestResolveCDI(t *testing.T) {
	edits, err := ResolveCDI([]byte(cdiYAML), []string{"GPU-11111111-2222-3333-4444-555555555555"})
	if err != nil {
		t.Fatal(err)
	}
	if len(edits.DeviceNodes) != 3 || edits.DeviceNodes[2].Path != "/dev/nvidia0" || len(edits.Mounts) != 1 || len(edits.Hooks) != 1 {
		t.Fatalf("edits %+v", edits)
	}
	if _, err := ResolveCDI([]byte(cdiYAML), []string{"GPU-deadbeef"}); err == nil {
		t.Error("unknown device accepted")
	}
	if _, err := ResolveCDI([]byte("kind: other.com/x\n"), nil); err == nil {
		t.Error("wrong CDI kind accepted")
	}
	if _, err := ResolveCDI([]byte("{{{"), nil); err == nil {
		t.Error("broken YAML accepted")
	}
}

func TestBuildSpec(t *testing.T) {
	edits, err := ResolveCDI([]byte(cdiYAML), []string{"0"})
	if err != nil {
		t.Fatal(err)
	}
	data, err := BuildSpec([]byte(runcTemplate), SpecInput{
		Args: []string{"vllm", "serve", "/weights"}, Env: []string{"VLLM_SERVER_DEV_MODE=1"}, Cwd: "/app",
		Hostname: "snap", HostNetwork: true, ShmBytes: 16 << 30, NoFile: 1 << 20,
		Mounts:         []Mount{{Source: "/var/lib/semafore/weights/qwen", Dest: "/weights", ReadOnly: true}},
		CRIUConfigPath: "/etc/semafore-snapshot/criu.conf", CDI: edits, StatDevice: fakeStat,
	})
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Process struct {
			Terminal bool     `json:"terminal"`
			Args     []string `json:"args"`
			Env      []string `json:"env"`
			Cwd      string   `json:"cwd"`
			Caps     any      `json:"capabilities"`
		} `json:"process"`
		Root        map[string]any    `json:"root"`
		Hostname    string            `json:"hostname"`
		Annotations map[string]string `json:"annotations"`
		Mounts      []struct {
			Destination string   `json:"destination"`
			Source      string   `json:"source"`
			Options     []string `json:"options"`
		} `json:"mounts"`
		Hooks map[string][]map[string]any `json:"hooks"`
		Linux struct {
			Namespaces []map[string]string `json:"namespaces"`
			Devices    []map[string]any    `json:"devices"`
			Resources  struct {
				Devices []map[string]any `json:"devices"`
			} `json:"resources"`
			Masked []string `json:"maskedPaths"`
		} `json:"linux"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.Process.Terminal || !slices.Equal(spec.Process.Args, []string{"vllm", "serve", "/weights"}) || spec.Process.Cwd != "/app" {
		t.Errorf("process %+v", spec.Process)
	}
	if !slices.Contains(spec.Process.Env, "VLLM_SERVER_DEV_MODE=1") || !slices.Contains(spec.Process.Env, "NVIDIA_VISIBLE_DEVICES=void") {
		t.Errorf("env %v", spec.Process.Env)
	}
	if spec.Process.Caps == nil || len(spec.Linux.Masked) != 1 {
		t.Error("template fields were dropped")
	}
	if spec.Root["readonly"] != false || spec.Hostname != "snap" {
		t.Errorf("root %v hostname %q", spec.Root, spec.Hostname)
	}
	for _, ns := range spec.Linux.Namespaces {
		if ns["type"] == "network" {
			t.Error("host network kept a network namespace")
		}
	}
	if len(spec.Linux.Devices) != 3 || spec.Linux.Devices[2]["major"] != float64(195) || len(spec.Linux.Resources.Devices) != 4 {
		t.Errorf("devices %v allow %v", spec.Linux.Devices, spec.Linux.Resources.Devices)
	}
	if len(spec.Hooks["createContainer"]) != 1 {
		t.Errorf("hooks %v", spec.Hooks)
	}
	if spec.Annotations["org.criu.config"] != "/etc/semafore-snapshot/criu.conf" {
		t.Errorf("annotations %v", spec.Annotations)
	}
	var shm, weights, libcuda bool
	for _, m := range spec.Mounts {
		switch m.Destination {
		case "/dev/shm":
			shm = slices.Contains(m.Options, "size=17179869184")
		case "/weights":
			weights = m.Source == "/var/lib/semafore/weights/qwen" && slices.Contains(m.Options, "ro")
		case "/usr/lib/x86_64-linux-gnu/libcuda.so.595.112.13":
			libcuda = true
		}
	}
	if !shm || !weights || !libcuda {
		t.Errorf("mounts shm=%v weights=%v libcuda=%v", shm, weights, libcuda)
	}
	again, _ := BuildSpec([]byte(runcTemplate), SpecInput{
		Args: []string{"vllm", "serve", "/weights"}, Env: []string{"VLLM_SERVER_DEV_MODE=1"}, Cwd: "/app",
		Hostname: "snap", HostNetwork: true, ShmBytes: 16 << 30, NoFile: 1 << 20,
		Mounts:         []Mount{{Source: "/var/lib/semafore/weights/qwen", Dest: "/weights", ReadOnly: true}},
		CRIUConfigPath: "/etc/semafore-snapshot/criu.conf", CDI: edits, StatDevice: fakeStat,
	})
	if string(again) != string(data) {
		t.Error("the same input built a different spec; checkpoint and restore specs must match byte for byte")
	}
}

func TestBuildSpecRefusals(t *testing.T) {
	if _, err := BuildSpec([]byte(runcTemplate), SpecInput{}); err == nil {
		t.Error("spec without argv accepted")
	}
	if _, err := BuildSpec([]byte("nope"), SpecInput{Args: []string{"x"}}); err == nil {
		t.Error("broken template accepted")
	}
	if _, err := BuildSpec([]byte(runcTemplate), SpecInput{Args: []string{"x"}, Mounts: []Mount{{Source: "rel", Dest: "/x"}}}); err == nil {
		t.Error("relative mount accepted")
	}
	if _, err := BuildSpec([]byte(runcTemplate), SpecInput{Args: []string{"x"}, CDI: CDIEdits{DeviceNodes: []CDIDeviceNode{{Path: "/dev/nvidia0"}}}}); err == nil {
		t.Error("device nodes without stat accepted")
	}
	if _, err := BuildSpec([]byte(runcTemplate), SpecInput{Args: []string{"x"}, StatDevice: fakeStat, CDI: CDIEdits{DeviceNodes: []CDIDeviceNode{{Path: "/dev/missing"}}}}); err == nil {
		t.Error("missing device accepted")
	}
	if _, err := BuildSpec([]byte(runcTemplate), SpecInput{Args: []string{"x"}, CDI: CDIEdits{Hooks: []CDIHook{{HookName: "evil", Path: "/x"}}}}); err == nil {
		t.Error("unknown hook accepted")
	}
}

func TestOverlayLayer(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	f := newFakeRunner()
	o := OverlayLayer{Root: root, Lower: "/var/lib/semafore-snapshot/images/abc/rootfs", Spec: []byte(`{"ociVersion":"1.2.1"}`), Runner: f}
	bundle, err := o.Create(ctx, "src")
	if err != nil {
		t.Fatal(err)
	}
	if bundle != filepath.Join(root, "src", "bundle") {
		t.Errorf("bundle %s", bundle)
	}
	if data, err := os.ReadFile(filepath.Join(bundle, "config.json")); err != nil || string(data) != `{"ociVersion":"1.2.1"}` {
		t.Errorf("config %q %v", data, err)
	}
	if _, err := o.Create(ctx, "src"); err == nil {
		t.Error("second create over the same id accepted")
	}
	if err := o.Capture(ctx, "src", "/snap/rootfs-diff.tar"); err != nil {
		t.Fatal(err)
	}
	if _, err := o.Prepare(ctx, "r1", "/snap/rootfs-diff.tar"); err != nil {
		t.Fatal(err)
	}
	if err := o.Remove(ctx, "r1"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "r1")); !os.IsNotExist(err) {
		t.Error("remove left the container directory")
	}
	if err := o.Remove(ctx, "never"); err != nil {
		t.Errorf("removing an absent container: %v", err)
	}
	calls := f.joined()
	upper := filepath.Join(root, "src", "upper")
	wantMount := "mount -t overlay overlay -o lowerdir=/var/lib/semafore-snapshot/images/abc/rootfs,upperdir=" + upper +
		",workdir=" + filepath.Join(root, "src", "work") + " " + filepath.Join(root, "src", "bundle", "rootfs")
	for _, want := range []string{
		wantMount,
		"tar --create --xattrs --xattrs-include=* --numeric-owner --file /snap/rootfs-diff.tar --directory " + upper + " .",
		"tar --extract --preserve-permissions --xattrs --xattrs-include=* --numeric-owner --file /snap/rootfs-diff.tar --directory " + filepath.Join(root, "r1", "upper"),
		"umount " + filepath.Join(root, "r1", "bundle", "rootfs"),
	} {
		if !slices.Contains(calls, want) {
			t.Errorf("missing call\n%s\nin\n%s", want, strings.Join(calls, "\n"))
		}
	}
	bad := OverlayLayer{Root: root, Lower: "/a,b", Spec: []byte("{}"), Runner: f}
	if _, err := bad.Create(ctx, "x"); err == nil {
		t.Error("comma in lowerdir accepted")
	}
	if _, err := (OverlayLayer{Root: root, Runner: f}).Create(ctx, "y"); err == nil {
		t.Error("layer without lower or spec accepted")
	}
	if _, err := o.Create(ctx, "../escape"); err == nil {
		t.Error("escaping id accepted")
	}
}
