package spike

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent/hardening"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

// HostConfig is one spike workload on one GPU host.
type HostConfig struct {
	Image    string // digest-pinned image reference
	Org      string
	App      string
	Revision string
	GPUUUID  string
	Model    string   // the served model name for /v1/completions
	Args     []string // full argv; empty means the image's entrypoint and command
	Env      []string
	Mounts   []snapshot.Mount
	Port     int
	Mode     snapshot.GPUMode
	// WorkRoot holds the unpacked image, container directories, the store and CRIU logs.
	WorkRoot     string
	CDIPath      string // default /etc/cdi/nvidia.yaml
	ReadyTimeout time.Duration
	// SMCount overrides the CUDA probe of the GPU's SM count.
	SMCount int
	// Runtime is RuntimeRunc (CRIU; catalog engines) or RuntimeRunsc (gVisor with nvproxy;
	// customer containers). The ADR-127 protocol is the same for both.
	Runtime  string
	RunscBin string // default "runsc"
	// NvproxyOverride admits a host driver outside the fleet policy (595.112.13 forced to the
	// 595.112.07 ABI, or 595.112.07 natively); NvproxyOverrideABI is the ABI forced on it.
	NvproxyOverride    bool
	NvproxyOverrideABI string
	// CudaCheckpointHost is the host's cuda-checkpoint, bind-mounted read-only into a runsc
	// container, where gVisor runs it (default /usr/local/bin/cuda-checkpoint).
	CudaCheckpointHost string
	// Harden runs every container under the option E profile (package hardening) and checks
	// each fresh and restored instance against it.
	Harden       bool
	RequiresRoot bool  // the engine declares it needs root: Setup refuses under Harden
	MemoryBytes  int64 // container memory limit under Harden; default 160 GiB
	PIDs         int64 // container pids limit under Harden; default 32768
	TmpfsMB      int   // /tmp size under Harden; default 16 GiB (engine compile caches live there)
	// Hook is the engine's pause contract: HookVLLM (vLLM sleep mode, the default) or
	// HookSemafore (track A's /snapshot/prepare and /snapshot/resume behind the control token).
	Hook string
	// LivePath is the liveness probe (default /live; an engine without it answers 404 and is
	// treated as alive) and HealthPath the readiness probe (default /health).
	LivePath   string
	HealthPath string
}

// Pause contracts.
const (
	HookVLLM     = "vllm"
	HookSemafore = "semafore"
)

// controlDirInContainer is where every container sees the shared snapshot control directory
// (NVIDIA Snapshot's SNAPSHOT_CONTROL_DIR): a restore writes refresh-environment there. The
// spike runs one container at a time, so one host directory serves them all.
const controlDirInContainer = "/run/semafore/snapshot-control"

// Runtimes.
const (
	RuntimeRunc  = "runc"
	RuntimeRunsc = "runsc"
)

// cudaCheckpointInContainer is where a runsc container sees the host's cuda-checkpoint.
const cudaCheckpointInContainer = "/opt/semafore/bin/cuda-checkpoint"

// containerRuntime is what the spike drives: runc or runsc.
type containerRuntime interface {
	snapshot.ContainerRuntime
	Start(ctx context.Context, id, bundle, logPath, pidFile string) error
	Exec(ctx context.Context, id string, argv ...string) ([]byte, error)
}

// ReasonProbe is recorded when a restored container never answers the ready probe.
const ReasonProbe = "ready_probe_failed"

var (
	pinnedImageRE = regexp.MustCompile(`^[a-z0-9][a-z0-9./_:-]*@(sha256:[0-9a-f]{64})$`)
	markerRE      = regexp.MustCompile(`^[a-z0-9-]{1,40}$`)
	gpuUUIDRE     = regexp.MustCompile(`^GPU-[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)
)

// Host is the real Driver: runc containers over an overlay of the unpacked image, with
// package snapshot doing the checkpoint and restore.
type Host struct {
	cfg      HostConfig
	runner   snapshot.Runner
	rt       containerRuntime
	runsc    *snapshot.Runsc // runtime runsc only; configured from the host driver in Setup
	nvproxy  snapshot.NvproxyChoice
	profile  *hardening.Profile
	hostFS   fs.FS // the host root, for checking runc containers
	layer    snapshot.OverlayLayer
	facts    *snapshot.FactsReader
	snap     *snapshot.Snapshotter
	identity snapshot.Identity
	client   *http.Client
	logs     string
	// control is the host side of SNAPSHOT_CONTROL_DIR; tokens are each container's engine
	// control token (never logged or written into a report or manifest).
	control string
	mu      sync.Mutex
	tokens  map[string]snapshot.ControlToken
}

// NewHost validates the configuration. Setup prepares the host.
func NewHost(cfg HostConfig, runner snapshot.Runner) (*Host, error) {
	if !snapshot.EnabledFromEnv() {
		return nil, snapshot.ErrDisabled
	}
	if !pinnedImageRE.MatchString(cfg.Image) {
		return nil, fmt.Errorf("spike: image %q is not digest-pinned", cfg.Image)
	}
	if !gpuUUIDRE.MatchString(cfg.GPUUUID) {
		return nil, fmt.Errorf("spike: GPU %q is not a GPU UUID", cfg.GPUUUID)
	}
	if cfg.Model == "" || cfg.WorkRoot == "" || !filepath.IsAbs(cfg.WorkRoot) {
		return nil, errors.New("spike: a model name and an absolute work root are required")
	}
	if cfg.Port == 0 {
		cfg.Port = 8000
	}
	if cfg.CDIPath == "" {
		cfg.CDIPath = "/etc/cdi/nvidia.yaml"
	}
	if cfg.ReadyTimeout == 0 {
		cfg.ReadyTimeout = 20 * time.Minute
	}
	if cfg.Runtime == "" {
		cfg.Runtime = RuntimeRunc
	}
	if cfg.Hook == "" {
		cfg.Hook = HookVLLM
	}
	if cfg.Hook != HookVLLM && cfg.Hook != HookSemafore {
		return nil, fmt.Errorf("spike: hook %q is not %s or %s", cfg.Hook, HookVLLM, HookSemafore)
	}
	if cfg.LivePath == "" {
		cfg.LivePath = "/live"
	}
	if cfg.HealthPath == "" {
		cfg.HealthPath = "/health"
	}
	for _, path := range []string{cfg.LivePath, cfg.HealthPath} {
		if !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "?# ") {
			return nil, fmt.Errorf("spike: probe path %q is not an absolute path", path)
		}
	}
	h := &Host{
		cfg: cfg, runner: runner, hostFS: os.DirFS("/"),
		client:  &http.Client{Timeout: 5 * time.Minute, Transport: &http.Transport{DisableKeepAlives: true, Proxy: nil}},
		logs:    filepath.Join(cfg.WorkRoot, "logs"),
		control: filepath.Join(cfg.WorkRoot, "control"),
		tokens:  map[string]snapshot.ControlToken{},
	}
	h.facts = &snapshot.FactsReader{Runner: runner, SMCounts: map[string]int{}}
	switch cfg.Runtime {
	case RuntimeRunc:
		if cfg.Mode == "" {
			cfg.Mode = snapshot.GPUModePlugin
		}
		if cfg.Mode == snapshot.GPUModeRunsc {
			return nil, errors.New("spike: GPU mode runsc needs --runtime runsc")
		}
		h.rt = snapshot.Runc{Root: filepath.Join(cfg.WorkRoot, "runc"), Runner: runner}
	case RuntimeRunsc:
		if cfg.Mode != "" && cfg.Mode != snapshot.GPUModePlugin && cfg.Mode != snapshot.GPUModeRunsc {
			return nil, fmt.Errorf("spike: GPU mode %s does not apply to runsc; gVisor drives cuda-checkpoint", cfg.Mode)
		}
		cfg.Mode = snapshot.GPUModeRunsc
		if cfg.CudaCheckpointHost == "" {
			cfg.CudaCheckpointHost = "/usr/local/bin/cuda-checkpoint"
		}
		h.runsc = &snapshot.Runsc{
			Bin: cfg.RunscBin, Root: filepath.Join(cfg.WorkRoot, "runsc"), Runner: runner,
			Policy:             snapshot.NvproxyPolicy{Override: cfg.NvproxyOverride, OverrideABI: cfg.NvproxyOverrideABI},
			CUDACheckpointPath: cudaCheckpointInContainer,
			OCISeccomp:         cfg.Harden, DebugLogDir: filepath.Join(cfg.WorkRoot, "logs", "runsc"),
		}
		h.rt = h.runsc
		h.facts.Runsc = h.runsc
	default:
		return nil, fmt.Errorf("spike: runtime %q is not runc or runsc", cfg.Runtime)
	}
	if cfg.Harden {
		if cfg.MemoryBytes == 0 {
			cfg.MemoryBytes = 160 << 30
		}
		if cfg.PIDs == 0 {
			cfg.PIDs = 32768
		}
		if cfg.TmpfsMB == 0 {
			cfg.TmpfsMB = 16 << 10
		}
	}
	h.cfg = cfg
	if cfg.SMCount > 0 {
		h.facts.SMCounts[cfg.GPUUUID] = cfg.SMCount
	}
	return h, nil
}

// Setup unpacks the image once, builds the one bundle spec every container shares, writes
// the CRIU configuration and wires the snapshotter.
func (h *Host) Setup(ctx context.Context) error {
	if h.runsc != nil {
		// The nvproxy ABI follows the host driver (595.112.13 runs on the 595.112.07 ABI); an
		// unapproved driver stops the run here unless the operator overrode the policy.
		c, err := h.runsc.Configure(ctx, "")
		if err != nil {
			return fmt.Errorf("spike: nvproxy driver policy: %w", err)
		}
		h.nvproxy = c
	}
	for _, d := range []string{h.cfg.WorkRoot, h.logs, filepath.Join(h.cfg.WorkRoot, "containers"), h.control} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return fmt.Errorf("spike: create %s: %w", d, err)
		}
	}
	digest := pinnedImageRE.FindStringSubmatch(h.cfg.Image)[1]
	lower := filepath.Join(h.cfg.WorkRoot, "images", strings.TrimPrefix(digest, "sha256:"), "rootfs")
	if err := h.unpack(ctx, lower); err != nil {
		return err
	}
	img, err := h.imageConfig(ctx)
	if err != nil {
		return err
	}
	template, err := h.specTemplate(ctx)
	if err != nil {
		return err
	}
	criuConf := ""
	if h.cfg.Runtime == RuntimeRunc {
		if criuConf, err = h.writeCRIUConfig(); err != nil {
			return err
		}
	}
	cdiData, err := os.ReadFile(h.cfg.CDIPath)
	if err != nil {
		return fmt.Errorf("spike: read CDI spec: %w", err)
	}
	cdi, err := snapshot.ResolveCDI(cdiData, []string{h.cfg.GPUUUID})
	if err != nil {
		return err
	}
	args := h.cfg.Args
	if len(args) == 0 {
		args = append(append([]string{}, img.Entrypoint...), img.Cmd...)
	}
	env := append(append([]string{}, img.Env...), "VLLM_SERVER_DEV_MODE=1", "VLLM_WORKER_MULTIPROC_METHOD=spawn", "HF_HUB_OFFLINE=1",
		// The control directory carries the rotated token on restore; the spike parks the
		// engine itself, so the engine must not park on its own once ready.
		"SNAPSHOT_CONTROL_DIR="+controlDirInContainer, "SEMAPHORE_SNAPSHOT_AUTOPARK=0")
	if h.cfg.Harden {
		// A read-only root: home and caches go to the tmpfs /tmp.
		env = append(env, "HOME=/tmp", "XDG_CACHE_HOME=/tmp/.cache")
	}
	mounts := append(slices.Clone(h.cfg.Mounts), snapshot.Mount{Source: h.control, Dest: controlDirInContainer})
	if h.cfg.Runtime == RuntimeRunsc {
		mounts = append(mounts, snapshot.Mount{Source: h.cfg.CudaCheckpointHost, Dest: cudaCheckpointInContainer, ReadOnly: true})
	}
	spec, err := snapshot.BuildSpec(template, snapshot.SpecInput{
		Args: args, Env: append(env, h.cfg.Env...), Cwd: img.WorkingDir, Hostname: "semafore-snapshot",
		HostNetwork: true, Mounts: mounts, ShmBytes: 16 << 30, NoFile: 1 << 20,
		CRIUConfigPath: criuConf, CDI: cdi, StatDevice: snapshot.StatDevice,
	})
	if err != nil {
		return err
	}
	if h.cfg.Harden {
		if spec, err = h.harden(ctx, spec, img, lower, cdi, mounts); err != nil {
			return err
		}
		// The engine's user must read refresh-environment (written with the directory's owner).
		if err := os.Chown(h.control, int(h.profile.UID), int(h.profile.GID)); err != nil && os.Geteuid() == 0 {
			return fmt.Errorf("spike: control directory owner: %w", err)
		}
	}
	sum := sha256.Sum256(spec)
	h.identity = snapshot.Identity{
		Org: h.cfg.Org, App: h.cfg.App, Revision: h.cfg.Revision, ImageDigest: digest,
		RevisionConfigDigest: "sha256:" + hex.EncodeToString(sum[:]),
	}
	if err := h.identity.Validate(); err != nil {
		return err
	}
	h.layer = snapshot.OverlayLayer{Root: filepath.Join(h.cfg.WorkRoot, "containers"), Lower: lower, Spec: spec, Runner: h.runner}
	h.snap = &snapshot.Snapshotter{
		Enabled: true, Store: snapshot.Store{Root: filepath.Join(h.cfg.WorkRoot, "store")},
		Runtime: h.rt, Mode: h.cfg.Mode,
		GPU:       snapshot.CudaCheckpoint{Runner: h.runner, LockTimeoutMs: 30000},
		CUDAProcs: h.cudaProcs(), NsPid: snapshot.ProcNsPid,
		Hook:  h.hook(),
		Facts: h.facts, Layer: h.layer, WorkRoot: filepath.Join(h.cfg.WorkRoot, "criu-work"),
	}
	return nil
}

// hook is the snapshotter's pause contract; the snapshotter binds each container's token.
func (h *Host) hook() snapshot.EngineHook {
	if h.cfg.Hook == HookSemafore {
		base := h.baseURL()
		return snapshot.HTTPHook{
			HookName: "semafore", PauseURL: base + "/snapshot/prepare", ResumeURL: base + "/snapshot/resume",
			CheckURL: base + "/snapshot",
		}
	}
	return snapshot.VLLMSleep{BaseURL: h.baseURL()}
}

func (h *Host) token(id string) snapshot.ControlToken {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.tokens[id]
}

func (h *Host) setToken(id string, t snapshot.ControlToken) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if t == "" {
		delete(h.tokens, id)
		return
	}
	h.tokens[id] = t
}

func (h *Host) writeCRIUConfig() (string, error) {
	criuConf := filepath.Join(h.cfg.WorkRoot, "criu.conf")
	noPlugins := filepath.Join(h.cfg.WorkRoot, "criu-no-plugins")
	if err := os.MkdirAll(noPlugins, 0o700); err != nil {
		return "", fmt.Errorf("spike: create %s: %w", noPlugins, err)
	}
	conf, err := snapshot.CRIUConfig(h.cfg.Mode, noPlugins)
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(criuConf, []byte(conf), 0o600); err != nil {
		return "", fmt.Errorf("spike: write CRIU config: %w", err)
	}
	return criuConf, nil
}

// harden resolves the image's user, builds the option E profile, writes it into the bundle
// spec and loads the AppArmor profile. An engine that needs root is refused here.
func (h *Host) harden(ctx context.Context, spec []byte, img imageConfig, lower string, cdi snapshot.CDIEdits, mounts []snapshot.Mount) ([]byte, error) {
	passwd, group, err := hardening.ReadUserDB(lower)
	if err != nil {
		return nil, err
	}
	uid, gid, err := hardening.ResolveUser(img.User, passwd, group, h.cfg.RequiresRoot)
	if err != nil {
		return nil, err
	}
	p := hardening.Profile{
		UID: uid, GID: gid, TmpfsMB: h.cfg.TmpfsMB, PIDs: h.cfg.PIDs, MemoryBytes: h.cfg.MemoryBytes,
		Arch: runtime.GOARCH, AppArmorProfile: hardening.DefaultAppArmorProfile,
		// The spike runs the engine on the host network (snapshot.SpecInput.HostNetwork).
		HostNetwork: true,
	}
	for _, hk := range cdi.Hooks {
		p.HookPaths = append(p.HookPaths, hk.Path)
	}
	for _, m := range mounts {
		if !m.ReadOnly {
			p.WritableMounts = append(p.WritableMounts, m.Dest)
		}
	}
	for _, d := range cdi.DeviceNodes {
		p.Devices = append(p.Devices, d.Path)
	}
	out, err := hardening.ApplyOCI(spec, p)
	if err != nil {
		return nil, err
	}
	if _, err := hardening.LoadAppArmor(ctx, h.runner, filepath.Join(h.cfg.WorkRoot, "apparmor"), p.AppArmorProfile); err != nil {
		return nil, err
	}
	h.profile = &p
	return out, nil
}

// CheckProfile implements ProfileChecker when Harden is on. A runc container is checked from
// the host (/proc and cgroup v2, every process); a runsc container by its bundle spec and the
// status of its init process read inside the sandbox.
func (h *Host) CheckProfile(ctx context.Context, inst Instance) ([]string, error) {
	if h.profile == nil {
		return nil, nil
	}
	if h.cfg.Runtime == RuntimeRunsc {
		problems := hardening.CheckSpec(h.layer.Spec, *h.profile)
		status, err := h.rt.Exec(ctx, inst.ID, "cat", "/proc/1/status")
		if err != nil {
			return nil, fmt.Errorf("read sandbox status: %w", err)
		}
		return append(problems, hardening.CheckStatus(status, *h.profile)...), nil
	}
	pids, err := h.rt.Pids(ctx, inst.ID)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, pid := range pids {
		for _, p := range hardening.Check(h.hostFS, pid, *h.profile) {
			problems = append(problems, fmt.Sprintf("pid %d: %s", pid, p))
		}
	}
	return problems, nil
}

func (h *Host) cudaProcs() snapshot.SMIProcesses {
	return snapshot.SMIProcesses{GPUs: []string{h.cfg.GPUUUID}, Runner: h.runner}
}

func (h *Host) baseURL() string { return "http://127.0.0.1:" + strconv.Itoa(h.cfg.Port) }

// unpack exports the image's filesystem once into lower (the overlay's read-only layer).
func (h *Host) unpack(ctx context.Context, lower string) error {
	if _, err := os.Stat(filepath.Join(lower, ".semafore-unpacked")); err == nil {
		return nil
	}
	if err := os.MkdirAll(lower, 0o755); err != nil {
		return fmt.Errorf("spike: create %s: %w", lower, err)
	}
	out, err := h.runner.Run(ctx, "docker", "create", "--platform", "linux/amd64", h.cfg.Image)
	if err != nil {
		return fmt.Errorf("spike: docker create: %w", err)
	}
	id := strings.TrimSpace(string(out))
	defer func() { _, _ = h.runner.Run(context.WithoutCancel(ctx), "docker", "rm", "--force", id) }()
	archive := filepath.Join(filepath.Dir(lower), "rootfs.tar")
	if _, err := h.runner.Run(ctx, "docker", "export", "--output", archive, id); err != nil {
		return fmt.Errorf("spike: docker export: %w", err)
	}
	if _, err := h.runner.Run(ctx, "tar", "--extract", "--preserve-permissions", "--numeric-owner", "--file", archive, "--directory", lower); err != nil {
		return fmt.Errorf("spike: unpack image: %w", err)
	}
	_ = os.Remove(archive)
	return os.WriteFile(filepath.Join(lower, ".semafore-unpacked"), []byte(h.cfg.Image+"\n"), 0o644)
}

type imageConfig struct {
	Entrypoint []string `json:"Entrypoint"`
	Cmd        []string `json:"Cmd"`
	Env        []string `json:"Env"`
	WorkingDir string   `json:"WorkingDir"`
	User       string   `json:"User"`
}

func (h *Host) imageConfig(ctx context.Context) (imageConfig, error) {
	out, err := h.runner.Run(ctx, "docker", "image", "inspect", "--format", "{{json .Config}}", h.cfg.Image)
	if err != nil {
		return imageConfig{}, fmt.Errorf("spike: inspect image: %w", err)
	}
	var c imageConfig
	if err := json.Unmarshal(bytes.TrimSpace(out), &c); err != nil {
		return imageConfig{}, fmt.Errorf("spike: image config: %w", err)
	}
	return c, nil
}

// specTemplate asks runc for its default spec, so the bundle follows the installed runc.
func (h *Host) specTemplate(ctx context.Context) ([]byte, error) {
	dir, err := os.MkdirTemp(h.cfg.WorkRoot, "spec-")
	if err != nil {
		return nil, fmt.Errorf("spike: spec directory: %w", err)
	}
	defer os.RemoveAll(dir)
	if _, err := h.runner.Run(ctx, "runc", "spec", "--bundle", dir); err != nil {
		return nil, fmt.Errorf("spike: runc spec: %w", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("spike: read runc spec: %w", err)
	}
	return data, nil
}

// FreshStart implements Driver.
func (h *Host) FreshStart(ctx context.Context, id string) (Instance, error) {
	token, err := snapshot.NewControlToken()
	if err != nil {
		return Instance{}, err
	}
	bundle, err := h.layer.CreateWithEnv(ctx, id, token.EnvEntry())
	if err != nil {
		return Instance{}, err
	}
	h.setToken(id, token)
	log := filepath.Join(h.logs, id+".log")
	if err := h.rt.Start(ctx, id, bundle, log, filepath.Join(h.logs, id+".pid")); err != nil {
		_ = h.layer.Remove(ctx, id)
		return Instance{}, err
	}
	inst := Instance{ID: id, BaseURL: h.baseURL()}
	if err := h.waitReady(ctx); err != nil {
		_ = h.Stop(ctx, inst)
		return Instance{}, fmt.Errorf("spike: %s never became ready (log %s): %w", id, log, err)
	}
	if _, ok := h.facts.SMCounts[h.cfg.GPUUUID]; !ok {
		if err := h.probeSMCount(ctx, id); err != nil {
			_ = h.Stop(ctx, inst)
			return Instance{}, err
		}
	}
	return inst, nil
}

// probeSMCount asks CUDA, through torch in the engine image, for the GPU's SM count.
func (h *Host) probeSMCount(ctx context.Context, id string) error {
	out, err := h.rt.Exec(ctx, id, "python3", "-c", "import torch; print(torch.cuda.get_device_properties(0).multi_processor_count)")
	if err != nil {
		return fmt.Errorf("spike: SM count probe (pass --sm-count instead): %w", err)
	}
	n, err := strconv.Atoi(lastLine(out))
	if err != nil || n <= 0 {
		return fmt.Errorf("spike: SM count probe printed %q", lastLine(out))
	}
	h.facts.SMCounts[h.cfg.GPUUUID] = n
	return nil
}

func lastLine(out []byte) string {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}

// waitReady waits for liveness on LivePath, then readiness on HealthPath (track A: /live is
// 200 from the moment the port binds, 500 once the engine failed; /health is 200 only when
// serving and 500 once failed). A failed engine ends the wait at once instead of at the
// timeout. An engine without a liveness route (404) is taken as alive.
func (h *Host) waitReady(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, h.cfg.ReadyTimeout)
	defer cancel()
	if err := h.poll(ctx, h.cfg.LivePath, true); err != nil {
		return fmt.Errorf("liveness %s: %w", h.cfg.LivePath, err)
	}
	if err := h.poll(ctx, h.cfg.HealthPath, false); err != nil {
		return fmt.Errorf("readiness %s: %w", h.cfg.HealthPath, err)
	}
	return nil
}

// errEngineFailed is a probe that answered 500: the engine reports it has failed.
var errEngineFailed = errors.New("engine reports it failed (500)")

func (h *Host) poll(ctx context.Context, path string, notFoundOK bool) error {
	for {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, h.baseURL()+path, nil)
		resp, err := h.client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
			resp.Body.Close()
			switch {
			case resp.StatusCode == http.StatusOK, notFoundOK && resp.StatusCode == http.StatusNotFound:
				return nil
			case resp.StatusCode == http.StatusInternalServerError:
				return errEngineFailed
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// Checkpoint implements Driver.
func (h *Host) Checkpoint(ctx context.Context, inst Instance) (snapshot.Manifest, error) {
	return h.snap.Checkpoint(ctx, snapshot.CheckpointRequest{
		ContainerID: inst.ID, Identity: h.identity, GPUUUIDs: []string{h.cfg.GPUUUID}, ControlToken: h.token(inst.ID),
	})
}

// Restore implements Driver: the restore is timed through the same ready probe.
func (h *Host) Restore(ctx context.Context, id string) (Instance, snapshot.Result, error) {
	// Every restore gets a fresh token: the engine switches to it from the snapshot's.
	token, err := snapshot.NewControlToken()
	if err != nil {
		return Instance{}, snapshot.Result{}, err
	}
	res, err := h.snap.Restore(ctx, snapshot.RestoreRequest{
		NewID: id, Identity: h.identity, GPUUUIDs: []string{h.cfg.GPUUUID}, ControlToken: token, ControlDir: h.control,
	})
	if err != nil {
		_ = h.layer.Remove(ctx, id)
		return Instance{}, res, err
	}
	h.setToken(id, token)
	inst := Instance{ID: id, BaseURL: h.baseURL()}
	t0 := time.Now()
	if err := h.waitReady(ctx); err != nil {
		_ = h.Stop(ctx, inst)
		return Instance{}, res, &snapshot.FallbackError{Reason: ReasonProbe, Err: err}
	}
	res.Phases["ready_probe"] = time.Since(t0).Seconds()
	return inst, res, nil
}

// Generate implements Driver with vLLM's OpenAI-compatible completions endpoint.
func (h *Host) Generate(ctx context.Context, inst Instance, p Prompt) (string, error) {
	body, _ := json.Marshal(map[string]any{
		"model": h.cfg.Model, "prompt": p.Text, "max_tokens": p.MaxTokens,
		"temperature": p.Temperature, "seed": p.Seed,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, inst.BaseURL+"/v1/completions", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("completions returned %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	var out struct {
		Choices []struct {
			Text string `json:"text"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(data, &out); err != nil || len(out.Choices) == 0 {
		return "", fmt.Errorf("completions returned no choice: %s", strings.TrimSpace(string(data)))
	}
	return out.Choices[0].Text, nil
}

// Processes implements Driver.
func (h *Host) Processes(ctx context.Context, inst Instance) (int, error) {
	if h.cfg.Runtime == RuntimeRunsc {
		// Sandbox processes are not host processes: ask nvidia-smi inside the sandbox.
		out, err := h.rt.Exec(ctx, inst.ID, "nvidia-smi", "--query-compute-apps=pid", "--format=csv,noheader")
		if err != nil {
			return 0, err
		}
		n := 0
		for _, line := range strings.Split(string(out), "\n") {
			if strings.TrimSpace(line) != "" {
				n++
			}
		}
		return n, nil
	}
	pids, err := h.rt.Pids(ctx, inst.ID)
	if err != nil {
		return 0, err
	}
	cuda, err := h.cudaProcs().CUDAPids(ctx, pids)
	return len(cuda), err
}

func markerPath(m string) (string, error) {
	if !markerRE.MatchString(m) {
		return "", fmt.Errorf("spike: marker %q is not a plain name", m)
	}
	return "/tmp/.semafore-session-" + m, nil
}

// WriteMarker implements Driver.
func (h *Host) WriteMarker(ctx context.Context, inst Instance, m string) error {
	p, err := markerPath(m)
	if err != nil {
		return err
	}
	_, err = h.rt.Exec(ctx, inst.ID, "sh", "-c", "echo session > "+p)
	return err
}

// HasMarker implements Driver.
func (h *Host) HasMarker(ctx context.Context, inst Instance, m string) (bool, error) {
	p, err := markerPath(m)
	if err != nil {
		return false, err
	}
	out, err := h.rt.Exec(ctx, inst.ID, "sh", "-c", "if [ -e "+p+" ]; then echo present; else echo absent; fi")
	if err != nil {
		return false, err
	}
	switch lastLine(out) {
	case "present":
		return true, nil
	case "absent":
		return false, nil
	}
	return false, fmt.Errorf("spike: marker check printed %q", lastLine(out))
}

// Stop implements Driver: delete the container and its rootfs. An absent container is fine.
func (h *Host) Stop(ctx context.Context, inst Instance) error {
	h.setToken(inst.ID, "")
	if err := h.rt.Delete(ctx, inst.ID); err != nil && !strings.Contains(err.Error(), "does not exist") && !strings.Contains(err.Error(), "not exist") {
		return err
	}
	return h.layer.Remove(ctx, inst.ID)
}

// GPUMemoryUsedMiB implements Driver.
func (h *Host) GPUMemoryUsedMiB(ctx context.Context) (int64, error) {
	out, err := h.runner.Run(ctx, "nvidia-smi", "--query-gpu=memory.used", "--format=csv,noheader,nounits", "--id="+h.cfg.GPUUUID)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(lastLine(out), 10, 64)
}

// DropCaches implements Driver.
func (h *Host) DropCaches(ctx context.Context) error {
	_, err := h.runner.Run(ctx, "sh", "-c", "sync && echo 3 > /proc/sys/vm/drop_caches")
	return err
}

// ReadRate implements Driver: one uncached sequential read of every snapshot file.
func (h *Host) ReadRate(ctx context.Context, m snapshot.Manifest) (float64, error) {
	if err := h.DropCaches(ctx); err != nil {
		return 0, err
	}
	dir, err := h.snap.Store.Dir(m.Key)
	if err != nil {
		return 0, err
	}
	return readAll(dir, m.Files)
}

func readAll(dir string, files []snapshot.FileEntry) (float64, error) {
	buf := make([]byte, 8<<20)
	var total int64
	t0 := time.Now()
	for _, f := range files {
		fh, err := os.Open(filepath.Join(dir, filepath.FromSlash(f.Path)))
		if err != nil {
			return 0, err
		}
		n, err := io.CopyBuffer(io.Discard, fh, buf)
		fh.Close()
		if err != nil {
			return 0, err
		}
		total += n
	}
	secs := time.Since(t0).Seconds()
	if secs <= 0 || total == 0 {
		return 0, errors.New("spike: nothing was read")
	}
	return float64(total) / secs, nil
}

// Identity is the identity snapshots are keyed by (after Setup).
func (h *Host) Identity() snapshot.Identity { return h.identity }
