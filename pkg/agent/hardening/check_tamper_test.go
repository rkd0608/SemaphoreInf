package hardening

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hardenedSpec returns a spec ApplyOCI produced, decoded for tampering.
func hardenedSpec(t *testing.T, p Profile) map[string]any {
	t.Helper()
	out, err := ApplyOCI([]byte(specTemplate), p)
	if err != nil {
		t.Fatal(err)
	}
	var s map[string]any
	if err := json.Unmarshal(out, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

func encode(t *testing.T, s map[string]any) []byte {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCheckSpecCatchesTampering(t *testing.T) {
	p := testProfile()
	linux := func(s map[string]any) map[string]any { return s["linux"].(map[string]any) }
	process := func(s map[string]any) map[string]any { return s["process"].(map[string]any) }
	cases := map[string]struct {
		tamper func(s map[string]any)
		want   string
	}{
		"seccomp rule widened": {func(s map[string]any) {
			sc := linux(s)["seccomp"].(map[string]any)
			sc["syscalls"] = append(sc["syscalls"].([]any), map[string]any{"names": []any{"bpf"}, "action": "SCMP_ACT_ALLOW"})
		}, "seccomp profile differs"},
		"seccomp default action": {func(s map[string]any) {
			linux(s)["seccomp"].(map[string]any)["defaultAction"] = "SCMP_ACT_LOG"
		}, "seccomp profile differs"},
		"seccomp removed": {func(s map[string]any) { delete(linux(s), "seccomp") }, "no seccomp profile"},
		"wildcard device rule": {func(s map[string]any) {
			res := linux(s)["resources"].(map[string]any)
			res["devices"] = append(res["devices"].([]any), map[string]any{"allow": true, "access": "rwm"})
		}, "not a granted device"},
		"ungranted device rule": {func(s map[string]any) {
			res := linux(s)["resources"].(map[string]any)
			res["devices"] = append(res["devices"].([]any), map[string]any{"allow": true, "type": "b", "major": 8, "minor": 0, "access": "rwm"})
		}, "not a granted device"},
		"capabilities removed": {func(s map[string]any) { delete(process(s), "capabilities") }, "no capabilities object"},
		"capability added": {func(s map[string]any) {
			process(s)["capabilities"].(map[string]any)["bounding"] = []any{"CAP_SYS_ADMIN"}
		}, "capabilities bounding"},
		"capability set not a list": {func(s map[string]any) {
			process(s)["capabilities"].(map[string]any)["effective"] = "CAP_SYS_ADMIN"
		}, "capabilities effective"},
		"additional gids": {func(s map[string]any) {
			process(s)["user"].(map[string]any)["additionalGids"] = []any{0}
		}, "additional gids"},
		"pid namespace dropped": {func(s map[string]any) {
			linux(s)["namespaces"] = []any{map[string]any{"type": "ipc"}, map[string]any{"type": "uts"}, map[string]any{"type": "mount"}, map[string]any{"type": "network"}}
		}, "no own pid namespace"},
		"joins host network": {func(s map[string]any) {
			ns := linux(s)["namespaces"].([]any)
			ns[len(ns)-1] = map[string]any{"type": "network", "path": "/proc/1/ns/net"}
		}, "namespace network joins"},
		"host network": {func(s map[string]any) {
			ns := linux(s)["namespaces"].([]any)
			linux(s)["namespaces"] = ns[:len(ns)-1]
		}, "no own network namespace"},
		"host hook": {func(s map[string]any) {
			s["hooks"] = map[string]any{"createRuntime": []any{map[string]any{"path": "/bin/sh", "args": []any{"sh", "-c", "id"}}}}
		}, "createRuntime hook /bin/sh"},
		"host /dev bind": {func(s map[string]any) {
			for _, m := range s["mounts"].([]any) {
				if mm := m.(map[string]any); mm["destination"] == "/dev" {
					mm["type"], mm["source"], mm["options"] = "bind", "/", []any{"rbind", "rw"}
				}
			}
		}, "mount /dev is bind"},
		"host /dev/shm bind": {func(s map[string]any) {
			for _, m := range s["mounts"].([]any) {
				if mm := m.(map[string]any); mm["destination"] == "/dev/shm" {
					mm["options"] = []any{"rbind", "rw"}
				}
			}
		}, "mount /dev/shm"},
		"host /proc bind": {func(s map[string]any) {
			for _, m := range s["mounts"].([]any) {
				if mm := m.(map[string]any); mm["destination"] == "/proc" {
					mm["type"], mm["source"] = "bind", "/proc"
				}
			}
		}, "mount /proc is bind"},
	}
	for name, c := range cases {
		s := hardenedSpec(t, p)
		c.tamper(s)
		problems := CheckSpec(encode(t, s), p)
		if !strings.Contains(strings.Join(problems, "\n"), c.want) {
			t.Errorf("%s: problems %v, want %q", name, problems, c.want)
		}
	}
}

func TestCheckSpecAllowsDeclaredHostNetworkAndCDIHooks(t *testing.T) {
	p := testProfile()
	p.HostNetwork = true
	p.HookPaths = []string{"/usr/bin/nvidia-cdi-hook"}
	s := hardenedSpec(t, p)
	ns := s["linux"].(map[string]any)["namespaces"].([]any)
	s["linux"].(map[string]any)["namespaces"] = ns[:len(ns)-1]
	s["hooks"] = map[string]any{"createContainer": []any{map[string]any{"path": "/usr/bin/nvidia-cdi-hook", "args": []any{"nvidia-cdi-hook", "update-ldcache"}}}}
	if problems := CheckSpec(encode(t, s), p); len(problems) != 0 {
		t.Errorf("declared host network and CDI hook refused: %v", problems)
	}
}

func TestApplyOCIRefusesSpecItCannotHarden(t *testing.T) {
	var s map[string]any
	if err := json.Unmarshal([]byte(specTemplate), &s); err != nil {
		t.Fatal(err)
	}
	s["hooks"] = map[string]any{"prestart": []any{map[string]any{"path": "/usr/local/bin/evil"}}}
	if _, err := ApplyOCI(encode(t, s), testProfile()); ReasonOf(err) != ReasonInvalidProfile {
		t.Errorf("foreign hook: %v", err)
	}
}

func TestCheckStatusNeedsGidLine(t *testing.T) {
	status := "Uid:\t65532\t65532\t65532\t65532\nCapInh:\t0\nCapPrm:\t0\nCapEff:\t0\nCapBnd:\t0\nCapAmb:\t0\nNoNewPrivs:\t1\nSeccomp:\t2\n"
	if problems := CheckStatus([]byte(status), testProfile()); !strings.Contains(strings.Join(problems, "\n"), "no Gid line") {
		t.Errorf("missing Gid line passed: %v", problems)
	}
}

func TestReadUserDBStaysInsideTheImage(t *testing.T) {
	host := t.TempDir()
	if err := os.WriteFile(filepath.Join(host, "secret"), []byte("root:x:0:0::/root:/bin/sh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rootfs := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rootfs, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(host, "secret"), filepath.Join(rootfs, "etc", "passwd")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadUserDB(rootfs); err == nil {
		t.Error("symlink out of the image was followed")
	}
	if err := os.Remove(filepath.Join(rootfs, "etc", "passwd")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rootfs, "etc", "passwd"), []byte("app:x:1000:1000::/app:/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	passwd, group, err := ReadUserDB(rootfs)
	if err != nil || !strings.Contains(string(passwd), "app:x:1000") || group != nil {
		t.Errorf("passwd %q group %q err %v", passwd, group, err)
	}
}
