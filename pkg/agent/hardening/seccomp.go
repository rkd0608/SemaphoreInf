package hardening

import (
	"encoding/json"
	"fmt"
	"slices"
)

// Denied are the syscalls option E blocks explicitly on top of Docker's default. Most are
// already outside Docker's allowlist once every capability is dropped; the explicit EPERM rule
// keeps them blocked if the allowlist ever grows, and Seccomp refuses a profile that would
// allow one.
var Denied = []string{
	"io_uring_setup", "io_uring_enter", "io_uring_register",
	"kexec_load", "kexec_file_load",
	"bpf",
	"userfaultfd",
	"perf_event_open",
	"keyctl", "add_key", "request_key",
	"mount", "umount", "umount2", "mount_setattr", "move_mount", "open_tree",
	"fsopen", "fsconfig", "fsmount", "fspick",
}

// SeccompArg is one OCI seccomp argument comparison.
type SeccompArg struct {
	Index    uint   `json:"index"`
	Value    uint64 `json:"value"`
	ValueTwo uint64 `json:"valueTwo"`
	Op       string `json:"op"`
}

// SeccompRule is one OCI seccomp syscall rule.
type SeccompRule struct {
	Names    []string     `json:"names"`
	Action   string       `json:"action"`
	ErrnoRet *uint        `json:"errnoRet,omitempty"`
	Args     []SeccompArg `json:"args,omitempty"`
}

// SeccompProfile is the OCI runtime-spec linux.seccomp object. Docker accepts the same JSON
// for --security-opt seccomp=<file>.
type SeccompProfile struct {
	DefaultAction   string        `json:"defaultAction"`
	DefaultErrnoRet *uint         `json:"defaultErrnoRet,omitempty"`
	Architectures   []string      `json:"architectures"`
	Syscalls        []SeccompRule `json:"syscalls"`
}

var archNames = map[string][]string{
	"amd64": {"SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32"},
	"arm64": {"SCMP_ARCH_AARCH64", "SCMP_ARCH_ARM"},
}

func errno(n uint) *uint { return &n }

// Seccomp builds the option E seccomp profile for arch ("amd64" or "arm64").
func Seccomp(arch string) (SeccompProfile, error) {
	arches, ok := archNames[arch]
	if !ok {
		return SeccompProfile{}, refuse(ReasonInvalidProfile, "seccomp arch %q", arch)
	}
	// dockerPtraceRule is left out: no engine needs ptrace or process_vm_readv/writev (CRIU
	// dumps from the host and cuda-checkpoint uses driver ioctls), and on a shared host they
	// are attack surface. Debuggers and py-spy do not work inside a hardened container.
	allow := slices.Concat(dockerAllow, dockerArchRules[arch])
	allow = slices.DeleteFunc(slices.Clone(allow), func(n string) bool { return slices.Contains(Denied, n) })
	slices.Sort(allow)
	allow = slices.Compact(allow)

	rules := []SeccompRule{{Names: allow, Action: "SCMP_ACT_ALLOW"}}
	rules = append(rules, SeccompRule{Names: []string{"socket"}, Action: "SCMP_ACT_ALLOW",
		Args: []SeccompArg{{Index: 0, Value: 3, Op: "SCMP_CMP_LT"}}})
	for _, family := range dockerSocketFamilies {
		rules = append(rules, equalRule("socket", family))
	}
	for _, family := range dockerSocketpairFamilies {
		rules = append(rules, equalRule("socketpair", family))
	}
	for _, persona := range dockerPersonalities {
		rules = append(rules, equalRule("personality", persona))
	}
	rules = append(rules,
		SeccompRule{Names: []string{"clone"}, Action: "SCMP_ACT_ALLOW",
			Args: []SeccompArg{{Index: 0, Value: dockerCloneMask, ValueTwo: 0, Op: "SCMP_CMP_MASKED_EQ"}}},
		SeccompRule{Names: []string{"clone3"}, Action: "SCMP_ACT_ERRNO", ErrnoRet: errno(errnoENOSYS)},
		SeccompRule{Names: slices.Clone(Denied), Action: "SCMP_ACT_ERRNO", ErrnoRet: errno(errnoEPERM)},
	)
	p := SeccompProfile{
		DefaultAction:   "SCMP_ACT_ERRNO",
		DefaultErrnoRet: errno(errnoEPERM),
		Architectures:   slices.Clone(arches),
		Syscalls:        rules,
	}
	if err := checkSeccomp(p); err != nil {
		return SeccompProfile{}, err
	}
	return p, nil
}

func equalRule(name string, value uint64) SeccompRule {
	return SeccompRule{Names: []string{name}, Action: "SCMP_ACT_ALLOW",
		Args: []SeccompArg{{Index: 0, Value: value, Op: "SCMP_CMP_EQ"}}}
}

// checkSeccomp refuses a profile that is not deny-by-default or that allows a denied call.
func checkSeccomp(p SeccompProfile) error {
	if p.DefaultAction != "SCMP_ACT_ERRNO" && p.DefaultAction != "SCMP_ACT_KILL_PROCESS" && p.DefaultAction != "SCMP_ACT_KILL" {
		return refuse(ReasonInvalidProfile, "seccomp default action %q is not deny", p.DefaultAction)
	}
	for _, r := range p.Syscalls {
		if r.Action != "SCMP_ACT_ALLOW" {
			continue
		}
		for _, n := range r.Names {
			if slices.Contains(Denied, n) {
				return refuse(ReasonInvalidProfile, "seccomp allows denied syscall %s", n)
			}
		}
	}
	return nil
}

// SeccompJSON is Seccomp encoded for a file (Docker's --security-opt seccomp=<file>).
func SeccompJSON(arch string) ([]byte, error) {
	p, err := Seccomp(arch)
	if err != nil {
		return nil, err
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("hardening: encode seccomp: %w", err)
	}
	return data, nil
}

// seccompMap is Seccomp as decoded JSON, for writing into a decoded OCI spec.
func seccompMap(arch string) (map[string]any, error) {
	data, err := SeccompJSON(arch)
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("hardening: decode seccomp: %w", err)
	}
	return m, nil
}
