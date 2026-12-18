package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/sharedhost"
)

// sharedWorkerConfig is an immutable, private boot-image input. Provider API
// credentials never appear here. A bootstrap credential is host-bound and may
// only be used together with independent provider inspection at the API.
type sharedWorkerConfig struct {
	ControlURL           string               `json:"control_url"`
	Host                 string               `json:"host"`
	Ref                  string               `json:"provider_ref"`
	Profile              string               `json:"profile"`
	Placement            string               `json:"placement"`
	AgentSHA256          string               `json:"agent_sha256"`
	HostEpoch            int64                `json:"host_epoch"`
	GPUProfilePath       string               `json:"gpu_profile_path"`
	RuntimeProfileSHA256 string               `json:"runtime_profile_sha256"`
	Resources            appdir.HostResources `json:"resources"`
	ArtifactRoot         string               `json:"artifact_root"`
	StateFile            string               `json:"state_file"`
	LaunchCredentialFile string               `json:"launch_credential_file"`
	// Frozen qualification policy, included in the host launch-config digest.
	BaselineToleranceMiB int `json:"baseline_tolerance_mib"`
	MaxIdleMemoryMiB     int `json:"max_idle_memory_mib"`
}
type sharedWorkerState struct {
	ConfigSHA256 string                `json:"config_sha256"`
	ProviderRef  string                `json:"provider_ref"`
	Credential   appdir.HostCredential `json:"credential"`
	Inventory    appdir.HostInventory  `json:"inventory"`
}

// The provider assigns Ref after create. It is independently bound by enrollment
// and persisted separately; excluding it avoids a circular pre-create image pin.
func (c sharedWorkerConfig) digest() string {
	c.Ref = ""
	raw, _ := json.Marshal(c)
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

func privateJSON(path string, out any) error {
	link, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !link.Mode().IsRegular() {
		return errors.New("host config/state cannot be a symlink or special file")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > 256<<10 {
		return errors.New("host state/config must be a bounded private file")
	}
	dec := json.NewDecoder(io.LimitReader(f, (256<<10)+1))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return errors.New("invalid host state/config")
	}
	if dec.Decode(new(any)) != io.EOF {
		return errors.New("trailing host state/config data")
	}
	return nil
}
func fileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func runSharedWorker(args []string) error {
	flags := flag.NewFlagSet("sema-app shared-worker", flag.ContinueOnError)
	configPath := flags.String("config", "", "private immutable host bootstrap JSON")
	printDigest := flags.Bool("print-config-digest", false, "print only the canonical launch config digest, without enrollment or runtime work")
	ttl := flags.Duration("ttl", 20*time.Second, "host and allocation lease (4s-5m)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *configPath == "" || *ttl < 4*time.Second || *ttl > 5*time.Minute {
		return errors.New("shared-worker requires config and a4s-5m lease")
	}
	var cfg sharedWorkerConfig
	if err := privateJSON(*configPath, &cfg); err != nil {
		return err
	}
	digest := cfg.digest()
	if *printDigest {
		_, err := os.Stdout.WriteString(digest + "\n")
		return err
	}
	client, err := appapi.NewHostClient(cfg.ControlURL, cfg.Host, appapi.HostClientOptions{})
	if err != nil {
		return err
	}
	for _, p := range []string{cfg.ArtifactRoot, cfg.StateFile, cfg.LaunchCredentialFile} {
		if !filepath.IsAbs(p) || filepath.Clean(p) != p {
			return errors.New("shared-worker requires canonical absolute private paths")
		}
	}
	if cfg.HostEpoch < 1 || cfg.BaselineToleranceMiB < 0 || cfg.BaselineToleranceMiB > 1024 || cfg.MaxIdleMemoryMiB < 0 || cfg.MaxIdleMemoryMiB > 1024 || cfg.Resources.CPUMilli < 1000 || cfg.Resources.CPUMilli > 1<<40 || cfg.Resources.MemoryBytes > 1<<60 || cfg.Resources.DiskBytes > 1<<60 || cfg.Resources.MemoryBytes < 512<<20 || cfg.Resources.DiskBytes < 1<<30 {
		return errors.New("invalid shared host reservation or release profile")
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	sha, err := fileSHA256(executable)
	if err != nil || sha != cfg.AgentSHA256 {
		return errors.New("host agent executable differs from frozen profile")
	}
	if err := os.MkdirAll(cfg.ArtifactRoot, 0700); err != nil {
		return err
	}
	if _, err := appartifact.OpenLocal(cfg.ArtifactRoot); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	parentInfo, err := os.Lstat(filepath.Dir(cfg.StateFile))
	if err != nil || !parentInfo.IsDir() || parentInfo.Mode().Perm()&0077 != 0 {
		return errors.New("host state directory must already exist and be private")
	}
	lock, err := os.OpenFile(cfg.StateFile+".lock", os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return errors.New("a shared host supervisor already owns this state")
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	// Repeat runtime/UUID checks on restart, but never replace an attested idle
	// baseline with memory observed while existing allocations may still run.
	var devices []workerGPU
	var topology *appdir.HostGPUTopology
	var gpuType string
	if cfg.GPUProfilePath != "" {
		sha, err := fileSHA256(cfg.GPUProfilePath)
		if err != nil || sha != cfg.RuntimeProfileSHA256 {
			return errors.New("host GPU profile differs from frozen digest")
		}
		profile, err := readWorkerGPUProfile(cfg.GPUProfilePath)
		if err != nil {
			return err
		}
		gpuType = profile.GPUType
		devices, topology, err = verifyWorkerHostRuntime(ctx, profile)
		if err != nil {
			return err
		}
	} else {
		if _, err := verifyWorkerRuntime(ctx, nil); err != nil {
			return err
		}
	}
	cpu, mem, err := dockerHostCapacity(ctx)
	if err != nil {
		return err
	}
	if int64(cpu)*1000 < cfg.Resources.CPUMilli+1000 || mem < cfg.Resources.MemoryBytes+(512<<20) {
		return errors.New("host lacks frozen CPU/memory and management reserve")
	}
	ids := []string{}
	for _, d := range devices {
		ids = append(ids, d.UUID)
	}
	slices.Sort(ids)
	var state sharedWorkerState
	if err := privateJSON(cfg.StateFile, &state); err == nil {
		if state.ProviderRef != cfg.Ref || state.ConfigSHA256 != digest || !slices.Equal(state.Inventory.Devices, ids) || state.Credential.HostEpoch != cfg.HostEpoch || state.Inventory.AgentSHA256 != cfg.AgentSHA256 || state.Inventory.LaunchConfigSHA256 != digest {
			return errors.New("persisted host authority differs from bootstrap")
		}
		if err := client.Install(state.Credential); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	} else {
		var disk syscall.Statfs_t
		if err := syscall.Statfs(cfg.ArtifactRoot, &disk); err != nil {
			return err
		}
		if uint64(disk.Bavail)*uint64(disk.Bsize) < uint64(cfg.Resources.DiskBytes)+(5<<30) {
			return errors.New("host lacks frozen storage and management reserve")
		}
		idle := map[string]int{}
		if len(ids) > 0 {
			procs, err := agent.NvidiaSMIComputeProcesses(ctx, ids)
			if err != nil {
				return err
			}
			idle, err = agent.NvidiaSMISampler(ctx, ids)
			if err != nil {
				return err
			}
			for _, id := range ids {
				n, ok := procs[id]
				used, present := idle[id]
				if !ok || !present || n != 0 || used < 0 || used > cfg.MaxIdleMemoryMiB {
					return errors.New("host is not idle before first enrollment")
				}
			}
		}
		report := appdir.HostInventory{LaunchConfigSHA256: digest, GPUType: gpuType, AgentSHA256: cfg.AgentSHA256, RuntimeProfileSHA256: cfg.RuntimeProfileSHA256, Resources: cfg.Resources, Devices: ids, IdleMemoryMiB: idle, Topology: topology}
		key, err := readHostLaunchCredential(cfg.LaunchCredentialFile)
		if err != nil {
			return err
		}
		defer clear(key)
		prove := func(_ context.Context, q appdir.HostChallenge) (string, error) {
			m := hmac.New(sha256.New, key)
			m.Write(q.Binding())
			return hex.EncodeToString(m.Sum(nil)), nil
		}
		if err := client.Enroll(ctx, appapi.HostBootstrap{Host: cfg.Host, Epoch: cfg.HostEpoch, Ref: cfg.Ref, Profile: cfg.Profile, Placement: cfg.Placement, Inventory: report}, prove, *ttl); err != nil {
			return err
		}
		state = sharedWorkerState{ConfigSHA256: digest, ProviderRef: cfg.Ref, Credential: client.Credential(), Inventory: report}
		if err := writeHostState(cfg.StateFile, state); err != nil {
			return err
		}
	}
	runtime := &sharedAllocationRuntime{control: client, base: cfg.ControlURL, root: cfg.ArtifactRoot, ttl: *ttl, inventory: state.Inventory, tolerance: cfg.BaselineToleranceMiB, faultsFile: cfg.StateFile + ".gpu-faults"}
	if err := runtime.loadFaults(); err != nil {
		return err
	}
	// This removes only local owned runtime objects after authority is lost. It
	// cannot release database reservations or destroy a provider VM/disk.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		if _, err := agent.ReapLabelled(cleanup, "docker", "semaphore.host", cfg.Host); err == nil {
			err = agent.ReapSecretVolumes(cleanup, "docker", "semaphore.host", cfg.Host)
			if err == nil {
				err = agent.ReapEgressNetworks(cleanup, "docker", "semaphore.host", cfg.Host)
			}
			if err != nil {
				slog.Error("local host orphan cleanup remains unconfirmed")
			}
		}
	}()
	supervisor := sharedhost.Config{Control: client, Runtime: runtime, TTL: *ttl, Poll: *ttl / 8, CleanupTimeout: 2 * time.Minute, StopTimeout: 2 * time.Minute, MaxAssignments: 256, ParallelStarts: 2, Observe: func(id, op string, err error) {
		if err != nil {
			slog.Warn("shared host operation unconfirmed", "allocation", id, "operation", op)
		}
	}}
	if len(state.Inventory.Devices) > 0 {
		topology := state.Inventory.Topology
		probe := &agent.DeviceHealthProbe{NvidiaSMI: "nvidia-smi", Dmesg: "dmesg", Devices: slices.Clone(state.Inventory.Devices), NVLink: topology != nil && topology.Interconnect == "nvswitch"}
		supervisor.Health, supervisor.HealthEvery = runtime.checkHealth(probe), max(hostHealthEvery, supervisor.Poll)
		supervisor.ForgetFaults = runtime.forgetFaults
	}
	return sharedhost.Run(ctx, supervisor)
}

func readHostLaunchCredential(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() != 64 {
		return nil, errors.New("private host-bound launch credential required")
	}
	raw, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil || len(raw) != 64 || strings.Trim(string(raw), "0123456789abcdef") != "" {
		clear(raw)
		return nil, errors.New("invalid host launch credential")
	}
	key, err := hex.DecodeString(string(raw))
	clear(raw)
	return key, err
}
func writeHostState(path string, state sharedWorkerState) error {
	return writePrivateJSON(path, state)
}

// writePrivateJSON replaces a private file atomically in a private directory.
func writePrivateJSON(path string, value any) error {
	parent := filepath.Dir(path)
	info, err := os.Lstat(parent)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("host state directory must be private")
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	defer clear(raw)
	f, err := os.CreateTemp(parent, ".host-state-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(raw)
	}
	if err == nil {
		err = f.Sync()
	}
	closed := f.Close()
	if err != nil {
		return err
	}
	if closed != nil {
		return closed
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type sharedAllocationRuntime struct {
	control    *appapi.HostClient
	base, root string
	ttl        time.Duration
	inventory  appdir.HostInventory
	tolerance  int
	faulted    sync.Map // GPU UUID → reason, read by the health probe (Plan 38 M4)
	faultsFile string   // where faulted is kept across agent restarts
	faultsMu   sync.Mutex
}

// hostFaults is the faulted-GPU file. A restarted agent must still excuse those GPUs from the
// cleanup baseline: a fault seen only as an Xid is not read again after a restart.
type hostFaults struct {
	Faults map[string]string `json:"faults"`
}

var hostFaultReason = regexp.MustCompile(`^[a-z0-9_]{1,32}$`)

// loadFaults restores faults kept by an earlier run of this agent. A missing file is none; an
// entry for a GPU outside the attested inventory is refused.
func (r *sharedAllocationRuntime) loadFaults() error {
	var kept hostFaults
	if err := privateJSON(r.faultsFile, &kept); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	for uuid, reason := range kept.Faults {
		if !slices.Contains(r.inventory.Devices, uuid) || !hostFaultReason.MatchString(reason) {
			return errors.New("kept GPU faults differ from the attested inventory")
		}
		r.faulted.Store(uuid, reason)
	}
	return nil
}

// recordFaults remembers new faults and keeps the whole set on disk.
func (r *sharedAllocationRuntime) recordFaults(faults []agent.DeviceFault) error {
	r.faultsMu.Lock()
	defer r.faultsMu.Unlock()
	changed := false
	for _, f := range faults {
		if _, loaded := r.faulted.LoadOrStore(f.UUID, f.Reason); !loaded {
			changed = true
		}
	}
	if !changed || r.faultsFile == "" {
		return nil
	}
	kept := hostFaults{Faults: map[string]string{}}
	r.faulted.Range(func(k, v any) bool {
		kept.Faults[k.(string)] = v.(string)
		return true
	})
	return writePrivateJSON(r.faultsFile, kept)
}

// forgetFaults drops GPUs an operator returned to service (Plan 38 M7). The file is rewritten
// first, so a restart never brings back a fault the control plane was told is gone; cleanup then
// stops excusing those GPUs.
func (r *sharedAllocationRuntime) forgetFaults(uuids []string) error {
	r.faultsMu.Lock()
	defer r.faultsMu.Unlock()
	kept := hostFaults{Faults: map[string]string{}}
	r.faulted.Range(func(k, v any) bool {
		if !slices.Contains(uuids, k.(string)) {
			kept.Faults[k.(string)] = v.(string)
		}
		return true
	})
	if r.faultsFile != "" {
		if err := writePrivateJSON(r.faultsFile, kept); err != nil {
			return err
		}
	}
	for _, uuid := range uuids {
		r.faulted.Delete(uuid)
	}
	return nil
}

// hostHealthEvery is how often the host reads GPU health; never shorter than the command poll.
const hostHealthEvery = 15 * time.Second

// checkHealth reads GPU faults and remembers them, so cleanup can excuse exactly those GPUs
// from the idle baseline. Faults are kept for the life of the process.
func (r *sharedAllocationRuntime) checkHealth(probe *agent.DeviceHealthProbe) func(context.Context) ([]appdir.HostDeviceFault, error) {
	return func(ctx context.Context) ([]appdir.HostDeviceFault, error) {
		faults, err := probe.Check(ctx)
		if keep := r.recordFaults(faults); keep != nil {
			err = errors.Join(err, keep)
		}
		out := make([]appdir.HostDeviceFault, 0, len(faults))
		for _, f := range faults {
			out = append(out, appdir.HostDeviceFault{UUID: f.UUID, Reason: f.Reason})
		}
		return out, err
	}
}

// sharedContainerLimits splits a total allocation budget into bounded workload,
// helper and artifact/log storage. It never inherits the whole host's capacity.
func sharedContainerLimits(a appdir.HostAssignment, s appspec.Spec) (agent.ContainerLimits, error) {
	budget, err := appdir.HostWorkloadResources(s, a.Resources)
	if err != nil {
		return agent.ContainerLimits{}, err
	}
	limits := agent.ContainerLimits{CPUs: float64(budget.CPUMilli) / 1000, MemoryMB: int(budget.MemoryBytes >> 20), DiskMB: int(budget.DiskBytes >> 20), PIDs: gpuSetPIDs(s.GPU.Count)}
	limits.ShmMB = gpuSetShmMB(limits.MemoryMB, s.GPU.Count)
	limits.ScratchMB = min(limits.MemoryMB/4, limits.DiskMB)
	if limits.ScratchMB < 1 || limits.ShmMB < 1 {
		return limits, errors.New("allocation lacks bounded scratch")
	}
	return limits, nil
}

type sharedStartedReplica struct {
	*agent.AppReplica
	control      *appapi.HostClient
	assignment   appdir.HostAssignment
	readyContext context.Context
}

func (r *sharedStartedReplica) Start(ctx context.Context) error { return r.StartObserved(ctx, nil) }
func (r *sharedStartedReplica) StartObserved(ctx context.Context, observe appcontrol.StartupObserver) error {
	if err := r.AppReplica.StartObserved(ctx, observe); err != nil {
		return err
	}
	if err := r.control.Started(ctx, r.assignment); err != nil {
		return err
	}
	sharedhost.Ready(r.readyContext)
	return nil
}

func (r *sharedAllocationRuntime) Run(ctx context.Context, d appapi.HostDelegation) error {
	spec, err := appapi.ValidateHostDelegation(d, r.control.Credential())
	if err != nil {
		return err
	}
	a := d.Plan.Assignment
	if d.Plan.Inventory.Digest() != r.inventory.Digest() {
		return errors.New("delegated host inventory differs from attested local state")
	}
	limits, err := sharedContainerLimits(a, spec)
	if err != nil {
		return err
	}
	root := filepath.Join(r.root, a.Allocation)
	if err := os.Mkdir(root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	store, err := appartifact.OpenLocal(root)
	if err != nil {
		return err
	}
	httpClient := &http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	serving, err := appdir.NewServingSet(3 * (r.ttl / 4))
	if err != nil {
		return err
	}
	var directory *appapi.PreparedWorkerClient
	front, err := ingress.NewWorker(a.AppPort, serving.Serving)
	if err != nil {
		return err
	}
	links, stop, err := serveWorkerLinks(ctx, nil, front)
	if err != nil {
		return err
	}
	defer stop()
	directory, err = appapi.NewPreparedWorkerClientWith(r.base, a.Allocation, d.Credential.Token, appapi.PreparedWorkerOptions{HTTP: httpClient, Ingress: front, SetLinkGateways: links.SetEpochGateways, ExpectedHostAssignment: &a, AfterJoin: func(call context.Context, _ appdir.Member) error {
		api := artifactClient{http: httpClient, base: strings.TrimRight(r.base, "/") + "/v1/worker-enrollment/" + a.Allocation, token: d.Credential.Token}
		_, err := prepareWorkerArtifactFrom(call, store, a.Allocation, api, nil)
		return err
	}})
	if err != nil {
		return err
	}
	slotGPUType := d.Plan.Inventory.GPUType
	if len(a.Devices) == 0 {
		slotGPUType = ""
	}
	outageGrace, err := appdir.MemberOutageGraceFromEnv(os.Getenv)
	if err != nil {
		return err
	}
	cfg := appdir.AgentConfig{Directory: directory, ID: a.Allocation, Address: d.Plan.PrivateHost, TTL: r.ttl, OutageGrace: outageGrace, Serving: serving, Slots: []appdir.Slot{{GPUType: slotGPUType, GPUCount: spec.GPU.Count, SpecSHA256: d.Plan.SpecSHA256}}, SlotPort: func(int) int { return a.Port }, Pull: agentPull(nil, nil, agent.PullWithAuth), LoadRuntimeSecrets: directory.RuntimeSecrets,
		NewReplica: func(context.Context, int, appspec.Spec) (appcontrol.ManagedReplica, error) {
			return nil, errors.New("shared host allocation requires an exact image revision")
		},
		NewExactReplica: func(_ context.Context, _ int, org string, s appspec.Spec, image appspec.ResolvedImage, secrets appsecret.RuntimeSecretLoader) (appcontrol.ManagedReplica, error) {
			digest, _ := s.Digest()
			if digest != d.Plan.SpecSHA256 || org != d.Plan.Organization || image.Reference != d.Plan.Image.Reference || image.ConfigDigest != d.Plan.Image.ConfigDigest {
				return nil, errors.New("claimed revision differs from host delegation")
			}
			replica, err := agent.NewAppReplica(s, agent.AppReplicaOptions{HostPort: a.AppPort, GPUs: a.Devices, ResolvedImage: &image, ArtifactStore: store, Organization: org, LoadSecrets: secrets, Labels: map[string]string{"semaphore.agent": a.Allocation, "semaphore.host": a.Host}, SharedHost: true, ContainerName: a.ContainerName, IsolateEgress: true, Limits: limits, BaselineWaitS: 60, BaselineToleranceMiB: r.tolerance})
			if err != nil {
				return nil, err
			}
			return &sharedStartedReplica{replica, r.control, a, ctx}, nil
		}, Reap: func(call context.Context) (int, error) { return reapSharedAllocation(call, a) }, Logs: func(call context.Context, m appcontrol.ManagedReplica) (string, error) {
			if logs, ok := m.(interface {
				Logs(context.Context) (string, error)
			}); ok {
				return logs.Logs(call)
			}
			return "", nil
		}, Follow: followReplicaOutput, SampleGPUs: sampleSetGPUs(slices.Clone(a.Devices))}
	return appdir.RunAgent(ctx, cfg)
}
func reapSharedAllocation(ctx context.Context, a appdir.HostAssignment) (int, error) {
	n, err := agent.ReapLabelled(ctx, "docker", "semaphore.agent", a.Allocation)
	if err != nil {
		return n, err
	}
	if err = agent.ReapSecretVolumes(ctx, "docker", "semaphore.agent", a.Allocation); err != nil {
		return n, err
	}
	return n, agent.ReapEgressNetworks(ctx, "docker", "semaphore.agent", a.Allocation)
}
func (r *sharedAllocationRuntime) Cleanup(ctx context.Context, a appdir.HostAssignment) (appdir.HostCleanupResult, error) {
	proof := appdir.HostCleanupResult{ContainerName: a.ContainerName, Devices: slices.Clone(a.Devices)}
	if a.ValidateReservation() != nil {
		return proof, errors.New("invalid cleanup assignment")
	}
	if _, err := reapSharedAllocation(ctx, a); err != nil {
		return proof, err
	}
	proof.ContainerGone = true
	// Per-allocation roots are private and never shared by siblings. Remove only
	// after all containers and mounts are gone; no general cache prune is used.
	root := filepath.Join(r.root, a.Allocation)
	if info, err := os.Lstat(root); err == nil {
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return proof, errors.New("ambiguous allocation artifact root")
		}
		if err := os.RemoveAll(root); err != nil {
			return proof, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return proof, err
	}
	proof.AncillaryGone = true
	if len(a.Devices) == 0 {
		proof.NoGPUProcesses = true
		proof.GPUBaseline = true
		return proof, nil
	}
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		// A GPU that faulted cannot report an idle baseline; the control plane accepts the
		// excuse only for a GPU it has quarantined. The rest of the set must meet it.
		healthy := []string{}
		proof.FaultedDevices = nil
		for _, id := range a.Devices {
			if _, bad := r.faulted.Load(id); bad {
				proof.FaultedDevices = append(proof.FaultedDevices, id)
			} else {
				healthy = append(healthy, id)
			}
		}
		if len(healthy) == 0 {
			proof.NoGPUProcesses = true
			proof.GPUBaseline = true
			return proof, nil
		}
		procs, e1 := agent.NvidiaSMIComputeProcesses(ctx, healthy)
		memory, e2 := agent.NvidiaSMISampler(ctx, healthy)
		ok := e1 == nil && e2 == nil
		for _, id := range healthy {
			n, p := procs[id]
			used, m := memory[id]
			base, b := r.inventory.IdleMemoryMiB[id]
			if !p || !m || !b || n != 0 || used > base+r.tolerance || used < 0 {
				ok = false
			}
		}
		if ok {
			proof.NoGPUProcesses = true
			proof.GPUBaseline = true
			return proof, nil
		}
		select {
		case <-ctx.Done():
			return proof, errors.New("GPU cleanup unconfirmed; reservation retained")
		case <-ticker.C:
		}
	}
}

var _ sharedhost.Runtime = (*sharedAllocationRuntime)(nil)
