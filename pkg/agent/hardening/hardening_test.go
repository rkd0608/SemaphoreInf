package hardening

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

func testProfile() Profile {
	return Profile{
		UID: DefaultUID, GID: DefaultGID, PIDs: 4096, MemoryBytes: 64 << 30, Arch: "amd64",
		WritableMounts: []string{"/var/cache/semafore"},
		Devices:        []string{"/dev/nvidiactl", "/dev/nvidia-uvm", "/dev/nvidia0"},
	}
}

// specTemplate is a trimmed `runc spec` plus what snapshot.BuildSpec adds.
const specTemplate = `{
  "ociVersion": "1.2.0",
  "process": {"user": {"uid": 0, "gid": 0}, "args": ["python3", "-m", "vllm"], "cwd": "/",
    "capabilities": {"bounding": ["CAP_KILL"], "effective": ["CAP_KILL"], "permitted": ["CAP_KILL"]},
    "noNewPrivileges": false},
  "root": {"path": "rootfs", "readonly": false},
  "mounts": [
    {"destination": "/proc", "type": "proc", "source": "proc"},
    {"destination": "/dev", "type": "tmpfs", "source": "tmpfs", "options": ["nosuid", "strictatime", "mode=755", "size=65536k"]},
    {"destination": "/sys", "type": "sysfs", "source": "sysfs", "options": ["nosuid", "noexec", "nodev", "ro"]},
    {"destination": "/dev/shm", "type": "tmpfs", "source": "shm", "options": ["nosuid", "noexec", "nodev", "mode=1777", "size=65536k"]},
    {"destination": "/models", "type": "bind", "source": "/srv/weights", "options": ["rbind", "ro"]},
    {"destination": "/var/cache/semafore", "type": "bind", "source": "/scratch/cache", "options": ["rbind", "rw"]}
  ],
  "linux": {
    "devices": [
      {"path": "/dev/nvidiactl", "type": "c", "major": 195, "minor": 255},
      {"path": "/dev/nvidia0", "type": "c", "major": 195, "minor": 0}
    ],
    "resources": {"devices": [{"allow": true, "access": "rwm"}]},
    "namespaces": [{"type": "pid"}, {"type": "ipc"}, {"type": "uts"}, {"type": "mount"}, {"type": "network"}]
  }
}`

func TestApplyOCIProducesAMatchingSpec(t *testing.T) {
	p := testProfile()
	out, err := ApplyOCI([]byte(specTemplate), p)
	if err != nil {
		t.Fatal(err)
	}
	if problems := CheckSpec(out, p); len(problems) != 0 {
		t.Fatalf("hardened spec fails its own check: %v", problems)
	}
	if problems := CheckSpec([]byte(specTemplate), p); len(problems) < 8 {
		t.Errorf("unhardened spec passed too many checks: %v", problems)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	rules := s["linux"].(map[string]any)["resources"].(map[string]any)["devices"].([]any)
	if len(rules) != 3 || rules[0].(map[string]any)["allow"] != false {
		t.Errorf("device cgroup rules %v", rules)
	}
	if s["process"].(map[string]any)["args"].([]any)[0] != "python3" {
		t.Error("unrelated spec fields were lost")
	}
	if _, ok := s["linux"].(map[string]any)["maskedPaths"]; !ok {
		t.Error("masked paths not set")
	}
}

func TestApplyOCIRefusals(t *testing.T) {
	p := testProfile()
	p.Devices = []string{"/dev/nvidiactl"}
	if _, err := ApplyOCI([]byte(specTemplate), p); ReasonOf(err) != ReasonDeviceNotGrant {
		t.Errorf("ungranted device: %v", err)
	}
	p = testProfile()
	p.WritableMounts = nil
	if _, err := ApplyOCI([]byte(specTemplate), p); ReasonOf(err) != ReasonInvalidProfile {
		t.Errorf("undeclared writable mount: %v", err)
	}
	p = testProfile()
	p.UID = 0
	if _, err := ApplyOCI([]byte(specTemplate), p); ReasonOf(err) != ReasonInvalidProfile {
		t.Errorf("root uid: %v", err)
	}
	if _, err := ApplyOCI([]byte("{"), testProfile()); err == nil {
		t.Error("bad JSON accepted")
	}
}

func TestValidate(t *testing.T) {
	for name, mutate := range map[string]func(*Profile){
		"no pids":       func(p *Profile) { p.PIDs = 0 },
		"no memory":     func(p *Profile) { p.MemoryBytes = 0 },
		"gid 0":         func(p *Profile) { p.GID = 0 },
		"arch":          func(p *Profile) { p.Arch = "s390x" },
		"apparmor name": func(p *Profile) { p.AppArmorProfile = "bad name" },
		"mount root":    func(p *Profile) { p.WritableMounts = []string{"/"} },
		"mount rel":     func(p *Profile) { p.WritableMounts = []string{"cache"} },
		"device":        func(p *Profile) { p.Devices = []string{"/dev/sda"} },
		"tmpfs":         func(p *Profile) { p.TmpfsMB = -1 },
	} {
		p := testProfile()
		mutate(&p)
		if ReasonOf(p.Validate()) != ReasonInvalidProfile {
			t.Errorf("%s accepted", name)
		}
	}
	if err := testProfile().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSeccompDerivedFromDockerDefault(t *testing.T) {
	for _, arch := range []string{"amd64", "arm64"} {
		p, err := Seccomp(arch)
		if err != nil {
			t.Fatal(err)
		}
		if p.DefaultAction != "SCMP_ACT_ERRNO" || *p.DefaultErrnoRet != 1 {
			t.Errorf("%s default %s", arch, p.DefaultAction)
		}
		allow := p.Syscalls[0].Names
		for _, needed := range []string{"read", "write", "mmap", "ioctl", "futex", "epoll_wait", "openat", "execve", "memfd_create"} {
			if !slices.Contains(allow, needed) {
				t.Errorf("%s: %s not allowed", arch, needed)
			}
		}
		for _, r := range p.Syscalls {
			if r.Action == "SCMP_ACT_ALLOW" {
				for _, n := range r.Names {
					if slices.Contains(dockerPtraceRule, n) {
						t.Errorf("%s allows %s", arch, n)
					}
					if slices.Contains(Denied, n) {
						t.Errorf("%s allows denied %s", arch, n)
					}
				}
			}
		}
		last := p.Syscalls[len(p.Syscalls)-1]
		if last.Action != "SCMP_ACT_ERRNO" || !slices.Equal(last.Names, Denied) {
			t.Errorf("no explicit deny rule: %+v", last)
		}
		for _, required := range []string{"io_uring_setup", "kexec_load", "bpf", "userfaultfd", "perf_event_open", "keyctl", "add_key", "mount"} {
			if !slices.Contains(Denied, required) {
				t.Errorf("%s not denied", required)
			}
		}
	}
	amd, _ := Seccomp("amd64")
	if !slices.Contains(amd.Syscalls[0].Names, "arch_prctl") {
		t.Error("amd64 lacks arch_prctl")
	}
	arm, _ := Seccomp("arm64")
	if slices.Contains(arm.Syscalls[0].Names, "arch_prctl") || !slices.Contains(arm.Syscalls[0].Names, "set_tls") {
		t.Error("arm64 arch rules wrong")
	}
	if len(dockerAllow) != 359 {
		t.Errorf("docker allowlist has %d names, want 359", len(dockerAllow))
	}
	if _, err := Seccomp("mips"); err == nil {
		t.Error("unknown arch accepted")
	}
	if err := checkSeccomp(SeccompProfile{DefaultAction: "SCMP_ACT_ALLOW"}); err == nil {
		t.Error("allow-by-default accepted")
	}
	if err := checkSeccomp(SeccompProfile{DefaultAction: "SCMP_ACT_ERRNO", Syscalls: []SeccompRule{{Names: []string{"bpf"}, Action: "SCMP_ACT_ALLOW"}}}); err == nil {
		t.Error("allowed bpf accepted")
	}
	data, err := SeccompJSON("amd64")
	if err != nil || !strings.Contains(string(data), `"SCMP_ARCH_X86_64"`) {
		t.Errorf("json %v", err)
	}
}

func TestResolveUser(t *testing.T) {
	passwd := []byte("root:x:0:0:root:/root:/bin/bash\nvllm:x:1000:1000::/home/vllm:/bin/sh\nnobody:x:65534:65534::/:/sbin/nologin\nsvc:x:2000:0::/:/bin/sh\n")
	group := []byte("root:x:0:\nvllm:x:1000:\nvideo:x:44:\n")
	cases := []struct {
		user     string
		uid, gid uint32
		reason   string
	}{
		{"", DefaultUID, DefaultGID, ""},
		{"root", DefaultUID, DefaultGID, ""},
		{"0:0", DefaultUID, DefaultGID, ""},
		{"vllm", 1000, 1000, ""},
		{"vllm:video", 1000, 44, ""},
		{"1000", 1000, 1000, ""},
		{"1234", 1234, 1234, ""},
		{"1234:55", 1234, 55, ""},
		{"svc", 2000, 2000, ""}, // primary group root is replaced by the uid
		{"ghost", 0, 0, ReasonUnknownUser},
		{"vllm:ghosts", 0, 0, ReasonUnknownUser},
	}
	for _, c := range cases {
		uid, gid, err := ResolveUser(c.user, passwd, group, false)
		if ReasonOf(err) != c.reason || uid != c.uid || gid != c.gid {
			t.Errorf("%q: %d:%d %v, want %d:%d %q", c.user, uid, gid, err, c.uid, c.gid, c.reason)
		}
	}
	if _, _, err := ResolveUser("vllm", passwd, group, true); ReasonOf(err) != ReasonRequiresRoot {
		t.Errorf("root-requiring engine: %v", err)
	}
	var r *Refusal
	_, _, err := ResolveUser("", nil, nil, true)
	if !errors.As(err, &r) || !strings.Contains(r.Error(), "must run as root") {
		t.Errorf("refusal text %v", err)
	}
	if ReasonOf(errors.New("x")) != "" {
		t.Error("plain error has a reason")
	}
}

func TestDockerArgsAndAppArmor(t *testing.T) {
	args, err := DockerArgs(testProfile(), "/etc/semafore/seccomp.json")
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	for _, want := range []string{"--user 65532:65532", "--cap-drop ALL", "no-new-privileges=true", "seccomp=/etc/semafore/seccomp.json", "apparmor=semafore-hardened", "--read-only", "/tmp:rw,nosuid,nodev,mode=1777,size=1024m", "--pids-limit 4096", "--memory-swap 68719476736"} {
		if !strings.Contains(joined, want) {
			t.Errorf("missing %q in %s", want, joined)
		}
	}
	if _, err := DockerArgs(testProfile(), "relative.json"); err == nil {
		t.Error("relative seccomp path accepted")
	}
	bad := testProfile()
	bad.PIDs = 0
	if _, err := DockerArgs(bad, "/x.json"); err == nil {
		t.Error("invalid profile accepted")
	}

	text, err := AppArmorProfile("semafore-hardened")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"profile semafore-hardened flags=", "deny mount,", "deny pivot_root,", "deny @{PROC}/kcore rwklx,", "peer=semafore-hardened"} {
		if !strings.Contains(text, want) {
			t.Errorf("profile lacks %q", want)
		}
	}
	if strings.Contains(text, "capability,") || strings.Contains(text, "{{") {
		t.Error("profile grants capabilities or has template residue")
	}
	if _, err := AppArmorProfile("x y"); err == nil {
		t.Error("bad name accepted")
	}
}

type fakeRunner struct{ calls []string }

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.calls = append(f.calls, name+" "+strings.Join(args, " "))
	return nil, nil
}

func TestLoadAppArmor(t *testing.T) {
	r := &fakeRunner{}
	dir := t.TempDir()
	path, err := LoadAppArmor(context.Background(), r, dir, "semafore-hardened")
	if err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(path); !strings.Contains(string(data), "profile semafore-hardened") {
		t.Error("profile not written")
	}
	if len(r.calls) != 1 || r.calls[0] != "apparmor_parser -r -W "+filepath.Join(dir, "semafore-hardened") {
		t.Errorf("calls %v", r.calls)
	}
	if _, err := LoadAppArmor(context.Background(), r, "rel", "semafore-hardened"); err == nil {
		t.Error("relative dir accepted")
	}
}

// hostFS is a fake host root holding one hardened container's /proc and cgroup files.
func hostFS(p Profile) fstest.MapFS {
	dev := fs.ModeDevice | fs.ModeCharDevice | 0o666
	return fstest.MapFS{
		"proc/4242/status": {Data: []byte("Name:\tpython3\nUid:\t65532\t65532\t65532\t65532\nGid:\t65532\t65532\t65532\t65532\n" +
			"CapInh:\t0000000000000000\nCapPrm:\t0000000000000000\nCapEff:\t0000000000000000\nCapBnd:\t0000000000000000\nCapAmb:\t0000000000000000\n" +
			"NoNewPrivs:\t1\nSeccomp:\t2\n")},
		"proc/4242/attr/apparmor/current": {Data: []byte("semafore-hardened (enforce)\n")},
		"proc/4242/mountinfo": {Data: []byte(
			"600 500 0:50 / / ro,relatime - overlay overlay rw,lowerdir=/l\n" +
				"601 600 0:51 / /proc rw,nosuid - proc proc rw\n" +
				"602 600 0:52 / /dev rw,nosuid - tmpfs tmpfs rw\n" +
				"603 600 0:53 / /sys ro,nosuid - sysfs sysfs ro\n" +
				"604 600 0:54 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw,size=1048576k\n" +
				"605 600 8:1 /cache /var/cache/semafore rw,relatime - ext4 /dev/sda1 rw\n" +
				"606 600 8:1 /weights /models ro,relatime - ext4 /dev/sda1 rw\n" +
				"607 601 0:51 /sys /proc/sys ro,nosuid - proc proc rw\n")},
		"proc/4242/root/dev/null":                      {Mode: dev},
		"proc/4242/root/dev/urandom":                   {Mode: dev},
		"proc/4242/root/dev/nvidiactl":                 {Mode: dev},
		"proc/4242/root/dev/nvidia0":                   {Mode: dev},
		"proc/4242/root/dev/pts/0":                     {Mode: dev},
		"proc/4242/root/dev/shm/x":                     {Data: []byte("file")},
		"proc/4242/cgroup":                             {Data: []byte("0::/semafore/app-1\n")},
		"sys/fs/cgroup/semafore/app-1/pids.max":        {Data: []byte("4096\n")},
		"sys/fs/cgroup/semafore/app-1/memory.max":      {Data: []byte("68719476736\n")},
		"sys/fs/cgroup/semafore/app-1/memory.swap.max": {Data: []byte("0\n")},
	}
}

func TestCheckRunningContainer(t *testing.T) {
	p := testProfile()
	host := hostFS(p)
	if problems := Check(host, 4242, p); len(problems) != 0 {
		t.Fatalf("matching container flagged: %v", problems)
	}

	bad := hostFS(p)
	bad["proc/4242/status"] = &fstest.MapFile{Data: []byte("Uid:\t0\t0\t0\t0\nGid:\t0\t0\t0\t0\nCapInh:\t0\nCapPrm:\t00000000a80425fb\nCapEff:\t00000000a80425fb\nCapBnd:\t00000000a80425fb\nCapAmb:\t0\nNoNewPrivs:\t0\nSeccomp:\t0\n")}
	bad["proc/4242/attr/apparmor/current"] = &fstest.MapFile{Data: []byte("unconfined\n")}
	bad["proc/4242/mountinfo"] = &fstest.MapFile{Data: []byte("600 500 0:50 / / rw,relatime - overlay overlay rw\n605 600 8:1 /x /data rw - ext4 /dev/sda1 rw\n")}
	bad["proc/4242/root/dev/sda"] = &fstest.MapFile{Mode: fs.ModeDevice | 0o660}
	bad["proc/4242/root/dev/nvidia1"] = &fstest.MapFile{Mode: fs.ModeDevice | fs.ModeCharDevice | 0o666}
	bad["sys/fs/cgroup/semafore/app-1/pids.max"] = &fstest.MapFile{Data: []byte("max\n")}
	problems := strings.Join(Check(bad, 4242, p), "\n")
	for _, want := range []string{"uid 0", "gid 0", "CapEff", "no-new-privileges", "seccomp mode", "apparmor label", "root is mounted read-write", "writable mount /data", "no /tmp mount", "device node /dev/sda", "device node /dev/nvidia1", "pids.max max"} {
		if !strings.Contains(problems, want) {
			t.Errorf("missing %q in:\n%s", want, problems)
		}
	}

	if Check(host, 1, p) == nil {
		t.Error("pid 1 accepted")
	}
	if got := Check(fstest.MapFS{}, 99, p); len(got) != 1 || !strings.Contains(got[0], "status") {
		t.Errorf("missing process: %v", got)
	}
	noV2 := hostFS(p)
	noV2["proc/4242/cgroup"] = &fstest.MapFile{Data: []byte("12:memory:/x\n")}
	if !strings.Contains(strings.Join(Check(noV2, 4242, p), " "), "no cgroup v2 path") {
		t.Error("cgroup v1 not flagged")
	}
	noSwap := hostFS(p)
	delete(noSwap, "sys/fs/cgroup/semafore/app-1/memory.swap.max")
	if problems := Check(noSwap, 4242, p); len(problems) != 0 {
		t.Errorf("swap accounting off flagged: %v", problems)
	}
	label := hostFS(p)
	delete(label, "proc/4242/attr/apparmor/current")
	label["proc/4242/attr/current"] = &fstest.MapFile{Data: []byte("semafore-hardened (enforce)\x00")}
	if problems := Check(label, 4242, p); len(problems) != 0 {
		t.Errorf("legacy apparmor attr flagged: %v", problems)
	}
}

func TestFlag(t *testing.T) {
	for v, want := range map[string]bool{"1": true, "TRUE": true, "": false, "no": false} {
		t.Setenv(FlagEnv, v)
		if EnabledFromEnv() != want {
			t.Errorf("%q", v)
		}
	}
}
