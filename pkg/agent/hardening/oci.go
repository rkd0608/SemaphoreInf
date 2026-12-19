package hardening

import (
	"encoding/json"
	"fmt"
	"reflect"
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
	// What ApplyOCI keeps from the input (namespaces, hooks, system mounts) must pass the same
	// check a restore makes, so a spec that cannot hold the profile is refused here.
	if problems := CheckSpec(out, p); len(problems) > 0 {
		return nil, refuse(ReasonInvalidProfile, "spec cannot hold the profile: %s", strings.Join(problems, "; "))
	}
	return out, nil
}

// systemMounts are the kernel filesystems a container gets at fixed paths. A writable mount
// at one of these paths must be that filesystem, never a bind mount of something else.
var systemMounts = map[string]string{
	"/proc": "proc", "/dev": "tmpfs", "/dev/shm": "tmpfs", "/dev/pts": "devpts", "/dev/mqueue": "mqueue",
}

// requiredNamespaces must each be the container's own (no path into an existing namespace);
// "network" too unless the profile allows the host network.
var requiredNamespaces = []string{"pid", "ipc", "uts", "mount"}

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
	if gids, _ := user["additionalGids"].([]any); len(gids) > 0 {
		add("additional gids %v", gids)
	}
	if process["noNewPrivileges"] != true {
		add("no-new-privileges not set")
	}
	if process["apparmorProfile"] != p.apparmor() {
		add("apparmor profile %v, want %s", process["apparmorProfile"], p.apparmor())
	}
	caps, ok := process["capabilities"].(map[string]any)
	if !ok {
		add("no capabilities object (the runtime default would apply)")
	}
	for _, set := range []string{"bounding", "effective", "permitted", "inheritable", "ambient"} {
		if v, present := caps[set]; present {
			if list, isList := v.([]any); !isList || len(list) > 0 {
				add("capabilities %s %v", set, v)
			}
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
		if fsType, ok := systemMounts[dest]; ok && (mm["type"] != fsType || hasOption(mm, "bind") || hasOption(mm, "rbind")) {
			add("mount %s is %v from %v, want a %s filesystem", dest, mm["type"], mm["source"], fsType)
		}
		if dest == "/tmp" && (mm["type"] != "tmpfs" || hasOption(mm, "bind") || hasOption(mm, "rbind")) {
			add("mount /tmp is %v from %v, want tmpfs", mm["type"], mm["source"])
		}
	}
	if !hasTmp {
		add("no tmpfs /tmp")
	}
	if hooks, _ := s["hooks"].(map[string]any); len(hooks) > 0 {
		for stage, list := range hooks {
			entries, _ := list.([]any)
			for _, h := range entries {
				hm, _ := h.(map[string]any)
				if path, _ := hm["path"].(string); !slices.Contains(p.HookPaths, path) {
					add("%s hook %v is not a CDI hook", stage, hm["path"])
				}
			}
		}
	}
	linux, _ := s["linux"].(map[string]any)
	problems = append(problems, checkNamespaces(linux["namespaces"], p.HostNetwork)...)
	devices, _ := linux["devices"].([]any)
	granted := map[string]bool{}
	for _, d := range devices {
		dm, _ := d.(map[string]any)
		path, _ := dm["path"].(string)
		if !slices.Contains(p.Devices, path) {
			add("device %s not granted", path)
			continue
		}
		granted[deviceKey(dm)] = true
	}
	resources, _ := linux["resources"].(map[string]any)
	rules, _ := resources["devices"].([]any)
	if len(rules) == 0 {
		add("no device cgroup rules")
	} else if first, _ := rules[0].(map[string]any); first["allow"] != false || first["type"] != nil && first["type"] != "a" {
		add("device cgroup does not start with deny-all")
	}
	for i, r := range rules {
		rm, _ := r.(map[string]any)
		if i == 0 || rm["allow"] != true {
			continue
		}
		if rm["major"] == nil || rm["minor"] == nil || num(rm["major"]) < 0 || num(rm["minor"]) < 0 || !granted[deviceKey(rm)] {
			add("device cgroup allows %v %v:%v, which is not a granted device", rm["type"], rm["major"], rm["minor"])
		}
	}
	pids, _ := resources["pids"].(map[string]any)
	if num(pids["limit"]) != float64(p.PIDs) {
		add("pids limit %v, want %d", pids["limit"], p.PIDs)
	}
	memory, _ := resources["memory"].(map[string]any)
	if num(memory["limit"]) != float64(p.MemoryBytes) || num(memory["swap"]) != float64(p.MemoryBytes) {
		add("memory %v swap %v, want %d and no swap", memory["limit"], memory["swap"], p.MemoryBytes)
	}
	problems = append(problems, checkSpecSeccomp(linux["seccomp"], p.Arch)...)
	return problems
}

// checkSpecSeccomp requires the spec's seccomp profile to equal the generated one exactly
// (canonical JSON), so no rule can be added, widened or dropped.
func checkSpecSeccomp(v any, arch string) []string {
	if v == nil {
		return []string{"no seccomp profile"}
	}
	want, err := seccompMap(arch)
	if err != nil {
		return []string{err.Error()}
	}
	got, err1 := canonical(v)
	exp, err2 := canonical(want)
	if err1 != nil || err2 != nil {
		return []string{"seccomp profile does not encode"}
	}
	if !reflect.DeepEqual(got, exp) {
		return []string{"seccomp profile differs from the generated profile"}
	}
	return nil
}

// canonical round-trips a value through JSON so that equal profiles compare equal whatever
// their Go types.
func canonical(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	return out, json.Unmarshal(data, &out)
}

func checkNamespaces(v any, hostNetwork bool) []string {
	var problems []string
	list, _ := v.([]any)
	seen := map[string]bool{}
	for _, n := range list {
		nm, _ := n.(map[string]any)
		typ, _ := nm["type"].(string)
		if path, _ := nm["path"].(string); path != "" {
			problems = append(problems, fmt.Sprintf("namespace %s joins %s", typ, path))
			continue
		}
		seen[typ] = true
	}
	required := requiredNamespaces
	if !hostNetwork {
		required = append(slices.Clone(required), "network")
	}
	for _, typ := range required {
		if !seen[typ] {
			problems = append(problems, fmt.Sprintf("no own %s namespace", typ))
		}
	}
	return problems
}

func deviceKey(m map[string]any) string {
	return fmt.Sprintf("%v:%v:%v", m["type"], num(m["major"]), num(m["minor"]))
}

func hasOption(m map[string]any, opt string) bool {
	opts, _ := m["options"].([]any)
	for _, o := range opts {
		if s, _ := o.(string); s == opt {
			return true
		}
	}
	return false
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
