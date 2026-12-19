package snapshot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Mount is a host directory bound into the container (weights, startup cache).
type Mount struct {
	Source   string
	Dest     string
	ReadOnly bool
}

// SpecInput is what BuildSpec writes into runc's default spec (`runc spec`).
type SpecInput struct {
	Args        []string
	Env         []string
	Cwd         string
	Hostname    string
	HostNetwork bool // the spike only; production keeps a network namespace (see the desk study)
	Mounts      []Mount
	ShmBytes    int64
	NoFile      uint64
	// CRIUConfigPath is set as the org.criu.config annotation, which runc passes to CRIU.
	CRIUConfigPath string
	CDI            CDIEdits
	// StatDevice fills a CDI device node's type and numbers from the host (DeviceInfo).
	StatDevice func(path string) (DeviceInfo, error)
}

// DeviceInfo is a host device node.
type DeviceInfo struct {
	Type         string // "c" or "b"
	Major, Minor int64
	FileMode     uint32
}

// BuildSpec fills runc's default OCI spec. It works on the decoded JSON, so fields the
// template has and this code does not know are kept. The result must be identical for the
// checkpointed container and every container restored from it: CRIU compares mounts.
func BuildSpec(template []byte, in SpecInput) ([]byte, error) {
	if len(in.Args) == 0 {
		return nil, errors.New("snapshot: spec needs a process argv")
	}
	var spec map[string]any
	if err := json.Unmarshal(template, &spec); err != nil {
		return nil, fmt.Errorf("snapshot: decode spec template: %w", err)
	}
	process := object(spec, "process")
	process["terminal"] = false
	process["args"] = toAny(in.Args)
	env := slices.Concat(in.Env, in.CDI.Env)
	process["env"] = toAny(env)
	if in.Cwd != "" {
		process["cwd"] = in.Cwd
	} else {
		process["cwd"] = "/"
	}
	if in.NoFile > 0 {
		process["rlimits"] = []any{map[string]any{"type": "RLIMIT_NOFILE", "hard": in.NoFile, "soft": in.NoFile}}
	}
	spec["root"] = map[string]any{"path": "rootfs", "readonly": false}
	if in.Hostname != "" {
		spec["hostname"] = in.Hostname
	}
	linux := object(spec, "linux")
	if in.HostNetwork {
		namespaces, _ := linux["namespaces"].([]any)
		linux["namespaces"] = slices.DeleteFunc(slices.Clone(namespaces), func(n any) bool {
			m, _ := n.(map[string]any)
			return m["type"] == "network"
		})
	}
	mounts, _ := spec["mounts"].([]any)
	if in.ShmBytes > 0 {
		for _, m := range mounts {
			if mm, _ := m.(map[string]any); mm["destination"] == "/dev/shm" {
				mm["options"] = []any{"nosuid", "noexec", "nodev", "mode=1777", fmt.Sprintf("size=%d", in.ShmBytes)}
			}
		}
	}
	for _, m := range in.Mounts {
		if !filepath.IsAbs(m.Source) || !filepath.IsAbs(m.Dest) {
			return nil, fmt.Errorf("snapshot: mount %s -> %s is not absolute", m.Source, m.Dest)
		}
		mode := "rw"
		if m.ReadOnly {
			mode = "ro"
		}
		mounts = append(mounts, map[string]any{"destination": m.Dest, "type": "bind", "source": m.Source, "options": []any{"rbind", mode}})
	}
	for _, m := range in.CDI.Mounts {
		opts := m.Options
		if len(opts) == 0 {
			opts = []string{"ro", "nosuid", "nodev", "bind"}
		}
		typ := m.Type
		if typ == "" {
			typ = "bind"
		}
		mounts = append(mounts, map[string]any{"destination": m.ContainerPath, "type": typ, "source": m.HostPath, "options": toAny(opts)})
	}
	spec["mounts"] = mounts
	if err := applyCDIDevices(linux, in.CDI.DeviceNodes, in.StatDevice); err != nil {
		return nil, err
	}
	if len(in.CDI.Hooks) > 0 {
		hooks := object(spec, "hooks")
		for _, h := range in.CDI.Hooks {
			if !slices.Contains([]string{"prestart", "createRuntime", "createContainer", "startContainer", "poststart", "poststop"}, h.HookName) {
				return nil, fmt.Errorf("snapshot: CDI hook %q is not an OCI hook", h.HookName)
			}
			list, _ := hooks[h.HookName].([]any)
			entry := map[string]any{"path": h.Path, "args": toAny(h.Args)}
			if len(h.Env) > 0 {
				entry["env"] = toAny(h.Env)
			}
			hooks[h.HookName] = append(list, entry)
		}
	}
	if in.CRIUConfigPath != "" {
		object(spec, "annotations")["org.criu.config"] = in.CRIUConfigPath
	}
	return json.MarshalIndent(spec, "", "  ")
}

func applyCDIDevices(linux map[string]any, nodes []CDIDeviceNode, stat func(string) (DeviceInfo, error)) error {
	if len(nodes) == 0 {
		return nil
	}
	if stat == nil {
		return errors.New("snapshot: CDI device nodes need a device stat function")
	}
	devices, _ := linux["devices"].([]any)
	resources := object(linux, "resources")
	allow, _ := resources["devices"].([]any)
	for _, n := range nodes {
		host := n.HostPath
		if host == "" {
			host = n.Path
		}
		info, err := stat(host)
		if err != nil {
			return fmt.Errorf("snapshot: CDI device %s: %w", host, err)
		}
		mode := info.FileMode
		if n.FileMode != nil {
			mode = *n.FileMode
		}
		devices = append(devices, map[string]any{
			"path": n.Path, "type": info.Type, "major": info.Major, "minor": info.Minor, "fileMode": mode, "uid": 0, "gid": 0,
		})
		access := n.Permissions
		if access == "" {
			access = "rwm"
		}
		allow = append(allow, map[string]any{"allow": true, "type": info.Type, "major": info.Major, "minor": info.Minor, "access": access})
	}
	linux["devices"] = devices
	resources["devices"] = allow
	return nil
}

func object(m map[string]any, key string) map[string]any {
	if v, ok := m[key].(map[string]any); ok {
		return v
	}
	v := map[string]any{}
	m[key] = v
	return v
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

// CDIEdits are the container edits of a CDI spec (the worker regenerates /etc/cdi/nvidia.yaml
// at boot, ADR-069). runc does not read CDI, so the snapshot bundle applies the edits itself.
type CDIEdits struct {
	Env         []string        `yaml:"env"`
	DeviceNodes []CDIDeviceNode `yaml:"deviceNodes"`
	Mounts      []CDIMount      `yaml:"mounts"`
	Hooks       []CDIHook       `yaml:"hooks"`
}

// CDIDeviceNode is a CDI device node edit.
type CDIDeviceNode struct {
	Path        string  `yaml:"path"`
	HostPath    string  `yaml:"hostPath"`
	Permissions string  `yaml:"permissions"`
	FileMode    *uint32 `yaml:"fileMode"`
}

// CDIMount is a CDI mount edit.
type CDIMount struct {
	HostPath      string   `yaml:"hostPath"`
	ContainerPath string   `yaml:"containerPath"`
	Type          string   `yaml:"type"`
	Options       []string `yaml:"options"`
}

// CDIHook is a CDI hook edit.
type CDIHook struct {
	HookName string   `yaml:"hookName"`
	Path     string   `yaml:"path"`
	Args     []string `yaml:"args"`
	Env      []string `yaml:"env"`
}

type cdiSpec struct {
	Kind    string `yaml:"kind"`
	Devices []struct {
		Name           string   `yaml:"name"`
		ContainerEdits CDIEdits `yaml:"containerEdits"`
	} `yaml:"devices"`
	ContainerEdits CDIEdits `yaml:"containerEdits"`
}

// ResolveCDI returns the spec-wide edits plus the edits of the named devices (a GPU UUID or
// index as nvidia-ctk names them). An unknown name is refused, never skipped.
func ResolveCDI(data []byte, names []string) (CDIEdits, error) {
	var spec cdiSpec
	if err := yaml.Unmarshal(data, &spec); err != nil {
		return CDIEdits{}, fmt.Errorf("snapshot: decode CDI spec: %w", err)
	}
	if spec.Kind != "nvidia.com/gpu" {
		return CDIEdits{}, fmt.Errorf("snapshot: CDI kind %q is not nvidia.com/gpu", spec.Kind)
	}
	out := spec.ContainerEdits
	for _, name := range names {
		i := slices.IndexFunc(spec.Devices, func(d struct {
			Name           string   `yaml:"name"`
			ContainerEdits CDIEdits `yaml:"containerEdits"`
		}) bool {
			return d.Name == name
		})
		if i < 0 {
			return CDIEdits{}, fmt.Errorf("snapshot: CDI spec has no device %q", name)
		}
		e := spec.Devices[i].ContainerEdits
		out.Env = append(out.Env, e.Env...)
		out.DeviceNodes = append(out.DeviceNodes, e.DeviceNodes...)
		out.Mounts = append(out.Mounts, e.Mounts...)
		out.Hooks = append(out.Hooks, e.Hooks...)
	}
	return out, nil
}

// OverlayLayer gives each container an overlay rootfs over one read-only, unpacked image
// (Lower) and a private upper directory, under Root/<id>/. The checkpointed container's upper
// directory is the writable-layer diff a restore starts from.
type OverlayLayer struct {
	Root   string
	Lower  string
	Spec   []byte // the bundle's config.json (BuildSpec output), identical for every container
	Runner Runner
}

func (o OverlayLayer) paths(id string) (base, upper, work, bundle, rootfs string, err error) {
	if err = validID(id); err != nil {
		return
	}
	base = filepath.Join(o.Root, id)
	return base, filepath.Join(base, "upper"), filepath.Join(base, "work"), filepath.Join(base, "bundle"), filepath.Join(base, "bundle", "rootfs"), nil
}

// MountArgs is the overlay mount argv for a container (exported for review and tests).
func (o OverlayLayer) MountArgs(id string) ([]string, error) {
	_, upper, work, _, rootfs, err := o.paths(id)
	if err != nil {
		return nil, err
	}
	for _, p := range []string{o.Lower, upper, work} {
		if strings.ContainsAny(p, ",:") {
			return nil, fmt.Errorf("snapshot: overlay path %q contains ',' or ':'", p)
		}
	}
	return []string{"-t", "overlay", "overlay", "-o", fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", o.Lower, upper, work), rootfs}, nil
}

// Create builds an empty-upper bundle for a normal start.
func (o OverlayLayer) Create(ctx context.Context, id string) (string, error) {
	return o.build(ctx, id, "", o.Spec)
}

// CreateWithEnv builds a normal start's bundle with extra environment entries for this
// container only (its control token). A restore's bundle never gets them: the restored
// process keeps the environment it was checkpointed with.
func (o OverlayLayer) CreateWithEnv(ctx context.Context, id string, env ...string) (string, error) {
	spec, err := AppendEnv(o.Spec, env...)
	if err != nil {
		return "", err
	}
	return o.build(ctx, id, "", spec)
}

// Prepare implements RootfsLayer.
func (o OverlayLayer) Prepare(ctx context.Context, newID, diff string) (string, error) {
	return o.build(ctx, newID, diff, o.Spec)
}

// AppendEnv adds KEY=VALUE entries to an OCI spec's process environment.
func AppendEnv(spec []byte, env ...string) ([]byte, error) {
	if len(env) == 0 {
		return spec, nil
	}
	var s map[string]any
	if err := json.Unmarshal(spec, &s); err != nil {
		return nil, fmt.Errorf("snapshot: decode spec: %w", err)
	}
	process := object(s, "process")
	list, _ := process["env"].([]any)
	for _, e := range env {
		if k, _, ok := strings.Cut(e, "="); !ok || k == "" {
			return nil, errors.New("snapshot: environment entry is not KEY=VALUE")
		}
		list = append(list, e)
	}
	process["env"] = list
	out, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("snapshot: encode spec: %w", err)
	}
	return out, nil
}

func (o OverlayLayer) build(ctx context.Context, id, diff string, spec []byte) (string, error) {
	if o.Root == "" || o.Lower == "" || len(o.Spec) == 0 {
		return "", errors.New("snapshot: overlay layer needs a root, a lower directory and a spec")
	}
	base, upper, work, bundle, rootfs, err := o.paths(id)
	if err != nil {
		return "", err
	}
	if _, err := os.Stat(base); err == nil {
		return "", fmt.Errorf("snapshot: container directory %s already exists", base)
	}
	for _, d := range []string{upper, work, rootfs} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", fmt.Errorf("snapshot: create %s: %w", d, err)
		}
	}
	if diff != "" {
		if _, err := o.Runner.Run(ctx, "tar", "--extract", "--preserve-permissions", "--xattrs", "--xattrs-include=*", "--numeric-owner", "--file", diff, "--directory", upper); err != nil {
			return "", fmt.Errorf("snapshot: unpack writable layer: %w", err)
		}
	}
	args, err := o.MountArgs(id)
	if err != nil {
		return "", err
	}
	if _, err := o.Runner.Run(ctx, "mount", args...); err != nil {
		return "", fmt.Errorf("snapshot: mount overlay: %w", err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "config.json"), spec, 0o600); err != nil {
		return "", fmt.Errorf("snapshot: write bundle spec: %w", err)
	}
	return bundle, nil
}

// Capture implements RootfsLayer: tar the upper directory, keeping overlay whiteouts.
func (o OverlayLayer) Capture(ctx context.Context, id, dst string) error {
	_, upper, _, _, _, err := o.paths(id)
	if err != nil {
		return err
	}
	_, err = o.Runner.Run(ctx, "tar", "--create", "--xattrs", "--xattrs-include=*", "--numeric-owner", "--file", dst, "--directory", upper, ".")
	return err
}

// Remove unmounts a container's rootfs and deletes its directory.
func (o OverlayLayer) Remove(ctx context.Context, id string) error {
	base, _, _, _, rootfs, err := o.paths(id)
	if err != nil {
		return err
	}
	if _, err := os.Stat(base); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if _, err := o.Runner.Run(ctx, "umount", rootfs); err != nil && !strings.Contains(err.Error(), "not mounted") {
		return fmt.Errorf("snapshot: unmount %s: %w", rootfs, err)
	}
	if err := os.RemoveAll(base); err != nil {
		return fmt.Errorf("snapshot: remove %s: %w", base, err)
	}
	return nil
}
