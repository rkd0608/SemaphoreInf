package hardening

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// runc's default masked and read-only paths (`runc spec`), set when a spec has none.
var (
	defaultMaskedPaths = []string{"/proc/acpi", "/proc/asound", "/proc/kcore", "/proc/keys", "/proc/latency_stats",
		"/proc/timer_list", "/proc/timer_stats", "/proc/sched_debug", "/sys/firmware", "/proc/scsi"}
	defaultReadonlyPaths = []string{"/proc/bus", "/proc/fs", "/proc/irq", "/proc/sys", "/proc/sysrq-trigger"}
)

// ApplyOCI writes the profile into a decoded-and-reencoded OCI runtime spec (config.json), as
// built by snapshot.BuildSpec. It refuses a spec whose devices the profile does not grant or
// whose writable mounts were not declared, rather than dropping them: a container that loses
// a mount it was built with would not be the container that was checkpointed.
func ApplyOCI(spec []byte, p Profile) ([]byte, error) {
	if err := p.Validate(); err != nil {
		return nil, err
	}
	var s map[string]any
	if err := json.Unmarshal(spec, &s); err != nil {
		return nil, fmt.Errorf("hardening: decode spec: %w", err)
	}
	process := obj(s, "process")
	process["user"] = map[string]any{"uid": p.UID, "gid": p.GID, "additionalGids": []any{}}
	process["noNewPrivileges"] = true
	process["apparmorProfile"] = p.apparmor()
	empty := []any{}
	process["capabilities"] = map[string]any{"bounding": empty, "effective": empty, "permitted": empty, "inheritable": empty, "ambient": empty}

	root := obj(s, "root")
	if root["path"] == nil {
		root["path"] = "rootfs"
	}
	root["readonly"] = true

	mounts, _ := s["mounts"].([]any)
	mounts = slices.DeleteFunc(slices.Clone(mounts), func(m any) bool {
		mm, _ := m.(map[string]any)
		return mm["destination"] == "/tmp"
	})
	mounts = append(mounts, map[string]any{"destination": "/tmp", "type": "tmpfs", "source": "tmpfs",
		"options": []any{"nosuid", "nodev", "mode=1777", fmt.Sprintf("size=%dm", p.tmpfsMB())}})
	allowedRW := p.allowedRWMounts()
	for _, m := range mounts {
		mm, _ := m.(map[string]any)
		dest, _ := mm["destination"].(string)
		if mountWritable(mm) && !slices.Contains(allowedRW, dest) && mm["type"] != "proc" && mm["type"] != "sysfs" && mm["type"] != "cgroup" && mm["type"] != "cgroup2" {
			return nil, refuse(ReasonInvalidProfile, "writable mount %s is not a declared cache or scratch mount", dest)
		}
	}
	s["mounts"] = mounts

	linux := obj(s, "linux")
	devices, _ := linux["devices"].([]any)
	allowRules := []any{map[string]any{"allow": false, "access": "rwm"}}
	for _, d := range devices {
		dm, _ := d.(map[string]any)
		path, _ := dm["path"].(string)
		if !slices.Contains(p.Devices, path) {
			return nil, refuse(ReasonDeviceNotGrant, "device %s is not granted by the CDI spec", path)
		}
		allowRules = append(allowRules, map[string]any{"allow": true, "type": dm["type"], "major": dm["major"], "minor": dm["minor"], "access": "rwm"})
	}
	resources := obj(linux, "resources")
	resources["devices"] = allowRules
	resources["pids"] = map[string]any{"limit": p.PIDs}
	memory := obj(resources, "memory")
	memory["limit"] = p.MemoryBytes
	memory["swap"] = p.MemoryBytes
	seccomp, err := seccompMap(p.Arch)
	if err != nil {
		return nil, err
	}
	linux["seccomp"] = seccomp
	if _, ok := linux["maskedPaths"]; !ok {
		linux["maskedPaths"] = toAnySlice(defaultMaskedPaths)
	}
	if _, ok := linux["readonlyPaths"]; !ok {
		linux["readonlyPaths"] = toAnySlice(defaultReadonlyPaths)
	}
	out, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("hardening: encode spec: %w", err)
	}
	return out, nil
}

// CheckSpec lists how an OCI spec departs from the profile; an empty list means it matches.
// It is the check made before a restore, on the bundle the restore will use.
func CheckSpec(spec []byte, p Profile) []string {
	var s map[string]any
	if err := json.Unmarshal(spec, &s); err != nil {
		return []string{"spec does not decode: " + err.Error()}
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	process, _ := s["process"].(map[string]any)
	user, _ := process["user"].(map[string]any)
	if num(user["uid"]) != float64(p.UID) || num(user["gid"]) != float64(p.GID) || num(user["uid"]) == 0 {
		add("user %v:%v, want %d:%d", user["uid"], user["gid"], p.UID, p.GID)
	}
	if process["noNewPrivileges"] != true {
		add("no-new-privileges not set")
	}
	if process["apparmorProfile"] != p.apparmor() {
		add("apparmor profile %v, want %s", process["apparmorProfile"], p.apparmor())
	}
	caps, _ := process["capabilities"].(map[string]any)
	for _, set := range []string{"bounding", "effective", "permitted", "inheritable", "ambient"} {
		if list, _ := caps[set].([]any); len(list) > 0 {
			add("capabilities %s %v", set, list)
		}
	}
	if root, _ := s["root"].(map[string]any); root["readonly"] != true {
		add("root is writable")
	}
	mounts, _ := s["mounts"].([]any)
	hasTmp := false
	allowedRW := p.allowedRWMounts()
	for _, m := range mounts {
		mm, _ := m.(map[string]any)
		dest, _ := mm["destination"].(string)
		if dest == "/tmp" && mm["type"] == "tmpfs" {
			hasTmp = true
		}
		if mountWritable(mm) && !slices.Contains(allowedRW, dest) && mm["type"] != "proc" && mm["type"] != "sysfs" && mm["type"] != "cgroup" && mm["type"] != "cgroup2" {
			add("writable mount %s", dest)
		}
	}
	if !hasTmp {
		add("no tmpfs /tmp")
	}
	linux, _ := s["linux"].(map[string]any)
	devices, _ := linux["devices"].([]any)
	for _, d := range devices {
		dm, _ := d.(map[string]any)
		if path, _ := dm["path"].(string); !slices.Contains(p.Devices, path) {
			add("device %s not granted", path)
		}
	}
	resources, _ := linux["resources"].(map[string]any)
	rules, _ := resources["devices"].([]any)
	if len(rules) == 0 {
		add("no device cgroup rules")
	} else if first, _ := rules[0].(map[string]any); first["allow"] != false || first["type"] != nil && first["type"] != "a" {
		add("device cgroup does not start with deny-all")
	}
	pids, _ := resources["pids"].(map[string]any)
	if num(pids["limit"]) != float64(p.PIDs) {
		add("pids limit %v, want %d", pids["limit"], p.PIDs)
	}
	memory, _ := resources["memory"].(map[string]any)
	if num(memory["limit"]) != float64(p.MemoryBytes) || num(memory["swap"]) != float64(p.MemoryBytes) {
		add("memory %v swap %v, want %d and no swap", memory["limit"], memory["swap"], p.MemoryBytes)
	}
	problems = append(problems, checkSpecSeccomp(linux["seccomp"])...)
	return problems
}

func checkSpecSeccomp(v any) []string {
	data, err := json.Marshal(v)
	if err != nil || v == nil {
		return []string{"no seccomp profile"}
	}
	var p SeccompProfile
	if err := json.Unmarshal(data, &p); err != nil {
		return []string{"seccomp profile does not decode"}
	}
	if err := checkSeccomp(p); err != nil {
		return []string{err.Error()}
	}
	denied := false
	for _, r := range p.Syscalls {
		if r.Action == "SCMP_ACT_ERRNO" && slices.Contains(r.Names, "io_uring_setup") {
			denied = true
		}
	}
	if !denied {
		return []string{"seccomp has no explicit io_uring deny rule"}
	}
	return nil
}

func mountWritable(m map[string]any) bool {
	opts, _ := m["options"].([]any)
	for _, o := range opts {
		if s, _ := o.(string); s == "ro" || strings.HasPrefix(s, "ro,") {
			return false
		}
	}
	return true
}

func obj(m map[string]any, key string) map[string]any {
	v, ok := m[key].(map[string]any)
	if !ok {
		v = map[string]any{}
		m[key] = v
	}
	return v
}

func num(v any) float64 {
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	case uint32:
		return float64(n)
	case int:
		return float64(n)
	}
	return -1
}

func toAnySlice(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
