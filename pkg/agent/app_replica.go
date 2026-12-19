package agent

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// AppReplicaOptions are operator-owned allocation details, never customer flags.
type AppReplicaOptions struct {
	HostPort int
	GPUs     []string
	Sample   GPUSampler
	Docker   string
	// ResolvedImage is the operator-verified platform and Docker image identity.
	ResolvedImage *appspec.ResolvedImage
	ArtifactStore *appartifact.LocalStore
	Organization  string
	LoadSecrets   appsecret.RuntimeSecretLoader
	// DevCommand executes the spec command directly, for CPU development only.
	DevCommand bool
	// LocalImage runs a locally built image (sema-app run) in place of the spec's pinned
	// image. Development only: it cannot be combined with exact image verification.
	LocalImage string
	// Labels mark container ownership so a restarted agent can reap its own orphans.
	Labels map[string]string
	// SharedHost is a trusted outer-manager mode with mandatory explicit bounds.
	SharedHost    bool
	ContainerName string
	// BaselineToleranceMiB is the device memory above the idle baseline still counted as
	// released. Zero on a GPU replica means DefaultBaselineToleranceMiB.
	BaselineToleranceMiB int
	BaselineWaitS        int
	// Processes lists compute processes per GPU; GPU replicas default to nvidia-smi.
	Processes ComputeProcessLister
	// IsolateEgress confines the app to its own internal network behind a loopback forwarder.
	IsolateEgress bool
	// ICE publishes a WebRTC app's declared ICE UDP port; required exactly for such apps.
	ICE *ICEBinding
	// Limits bound the app container (CORE-02c, ADR-069); zero fields set no limit.
	Limits ContainerLimits
	// StartupCaches restores and captures a spec's startup cache (ADR-153); nil runs a spec
	// that asks for one without a cache mount.
	StartupCaches *StartupCaches
	// GPUFacts reads the replica's GPU set for the cache key; nil on a GPU replica leaves the
	// cache unkeyed (an empty, never-captured directory).
	GPUFacts GPUFactsReader
	// ReportStartupCache records hit, miss or captured on the start timeline.
	ReportStartupCache StartupCacheReporter
}

// DefaultBaselineToleranceMiB absorbs driver bookkeeping left after an engine exits (plan 24
// B2). It stays far below one CUDA context (hundreds of MiB), so a leftover process of ours
// still fails the memory check; the compute-process check refuses one independently.
// Provisional: not yet sized from a measured L40S/H100 residue sample (see LastResidue).
const DefaultBaselineToleranceMiB = 64

// AppReplica owns exactly one container (or an explicit development process).
// Session admission must stop before Recycle; shared replicas must drain first.
type AppReplica struct {
	mu           sync.Mutex
	spec         appspec.Spec
	opts         AppReplicaOptions
	supervisor   *EngineSupervisor
	name         string
	container    string
	closed       bool
	ready        bool
	contained    bool
	secretVolume string
	network      string
	forwarder    string
	secretHelper string
	// runningImage is the image ID Docker reported for the current container after it matched
	// the verified identity; the control plane checks it again before readiness (ADR-112).
	runningImage string
	// output is the process's recent stdout and stderr (nil for secret-bearing replicas, whose
	// output is never captured: ADR-067).
	output *outputTail
	// started is the verified container ID while one exists, readable without mu so output
	// can be followed during a long start or recycle.
	started atomic.Pointer[string]
	// cache is the replica's startup cache mount (ADR-153), nil without one.
	cache *StartupCacheMount
	// cancelCapture stops a running startup cache capture; Close calls it before it removes
	// the cache directory the capture reads.
	cancelCapture context.CancelFunc
}

func NewAppReplica(spec appspec.Spec, opts AppReplicaOptions) (*AppReplica, error) {
	return newAppReplica(spec, opts, false)
}

func newAppReplica(spec appspec.Spec, opts AppReplicaOptions, contained bool) (*AppReplica, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	if opts.HostPort < 1 || opts.HostPort > 65535 {
		return nil, errors.New("app replica: host port required")
	}
	if len(opts.GPUs) != spec.GPU.Count || (opts.DevCommand && spec.GPU.Count != 0) {
		return nil, errors.New("app replica: GPU allocation must match spec; development commands are CPU only")
	}
	if opts.SharedHost {
		if contained || opts.DevCommand || opts.LocalImage != "" || !opts.IsolateEgress || opts.ResolvedImage == nil || opts.Limits.CPUs <= 0 || opts.Limits.MemoryMB <= 0 || opts.Limits.PIDs <= 0 || opts.Limits.ShmMB <= 0 || (!spec.StrictContainer() && opts.Limits.DiskMB <= 0) || (spec.StrictContainer() && opts.Limits.ScratchMB <= 0) || !strings.HasPrefix(opts.ContainerName, "sema-a-") || len(opts.ContainerName) != 47 || strings.Trim(strings.TrimPrefix(opts.ContainerName, "sema-a-"), "0123456789abcdef") != "" {
			return nil, errors.New("shared host replica requires pinned image, identity, isolated egress and complete resource bounds")
		}
		for _, id := range opts.GPUs {
			if !strings.HasPrefix(id, "GPU-") || len(id) != 40 {
				return nil, errors.New("shared host GPU allocation requires full UUIDs")
			}
		}
	}
	seen := map[string]bool{}
	for _, id := range opts.GPUs {
		if id == "" || strings.ContainsAny(id, ",=\r\n\x00") || strings.TrimSpace(id) != id || seen[id] {
			return nil, errors.New("app replica: invalid or duplicate allocated GPU identifier")
		}
		seen[id] = true
	}
	labels := make(map[string]string, len(opts.Labels))
	for key, value := range opts.Labels {
		if key == "" || strings.ContainsAny(key, "=\r\n\x00") || strings.ContainsAny(value, "\r\n\x00") {
			return nil, errors.New("app replica: invalid ownership label")
		}
		labels[key] = value
	}
	opts.Labels = labels
	if opts.BaselineToleranceMiB < 0 || opts.BaselineWaitS < 0 || opts.BaselineWaitS > 3600 {
		return nil, errors.New("app replica: invalid baseline bounds")
	}
	if spec.GPU.Count > 0 && opts.Sample == nil {
		opts.Sample = NvidiaSMISampler
		if opts.Processes == nil {
			opts.Processes = NvidiaSMIComputeProcesses
		}
	}
	if spec.GPU.Count > 0 && opts.BaselineToleranceMiB == 0 && !opts.SharedHost {
		opts.BaselineToleranceMiB = DefaultBaselineToleranceMiB
	}
	if spec.GPU.Count == 0 {
		opts.Sample = func(context.Context, []string) (map[string]int, error) { return map[string]int{}, nil }
		opts.Processes = nil
	}
	if opts.Docker == "" {
		opts.Docker = "docker"
	}
	if opts.LocalImage != "" && (opts.ResolvedImage != nil || opts.DevCommand || contained ||
		strings.ContainsAny(opts.LocalImage, " \t\r\n\x00") || strings.HasPrefix(opts.LocalImage, "-")) {
		return nil, errors.New("app replica: a local development image cannot be combined with exact image verification")
	}
	if opts.ResolvedImage != nil {
		if opts.DevCommand || contained {
			return nil, errors.New("app replica: exact image verification requires the Docker launch path")
		}
		image := *opts.ResolvedImage
		if err := image.ValidateFor(spec.Image); err != nil {
			return nil, err
		}
		opts.ResolvedImage = &image
	}
	if opts.LoadSecrets != nil && opts.ResolvedImage == nil {
		return nil, errors.New("app replica: runtime secrets require an exact local Docker revision")
	}
	if spec.Artifacts != nil {
		if opts.ArtifactStore == nil || opts.Organization == "" || opts.ResolvedImage == nil {
			return nil, errors.New("app replica: artifacts require an exact local Docker revision and an operator store")
		}
		manifest := *spec.Artifacts
		manifest.Files = append([]appspec.ArtifactFile(nil), manifest.Files...)
		spec.Artifacts = &manifest
	}
	if opts.IsolateEgress && (opts.DevCommand || contained) {
		return nil, errors.New("app replica: egress isolation requires a Docker replica")
	}
	if (opts.DevCommand || contained) && opts.HostPort != spec.Port {
		return nil, errors.New("app replica: development host port must equal spec port")
	}
	ice, err := checkICEBinding(spec, opts, contained)
	if err != nil {
		return nil, err
	}
	opts.ICE = ice
	// Copy mutable slices so an external caller cannot change a validated launch.
	spec.Command = append([]string(nil), spec.Command...)
	spec.Env = append([]string(nil), spec.Env...)
	if spec.Warmup != nil {
		warmup := *spec.Warmup
		spec.Warmup = &warmup
	}
	opts.GPUs = append([]string(nil), opts.GPUs...)
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	r := &AppReplica{spec: spec, opts: opts, name: "sema-app-" + hex.EncodeToString(nonce[:]), contained: contained}
	if opts.SharedHost {
		r.name = opts.ContainerName
	}
	u := url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(opts.HostPort)), Path: spec.Health.Path}
	r.supervisor = &EngineSupervisor{Launch: EngineLaunch{Argv: spec.Command, Env: spec.Env, HealthURL: u.String(), GPUs: opts.GPUs, CPUOnly: spec.GPU.Count == 0, StartupTimeoutS: spec.Health.StartupTimeoutS, BaselineToleranceMiB: opts.BaselineToleranceMiB, BaselineWaitS: opts.BaselineWaitS, ReleaseMode: "process_restart"}, Sample: opts.Sample, Processes: opts.Processes, Poll: 50 * time.Millisecond}
	if opts.LoadSecrets == nil {
		r.output = newOutputTail(appcontrol.MaxReplicaLogBytes)
		r.supervisor.Output = r.output
	}
	if !opts.DevCommand && !contained {
		r.supervisor.AfterStop = r.stopContainer
		r.supervisor.Environment = dockerCommandEnvironment
	}
	r.watchStartup(spec)
	return r, nil
}

// Start creates a stopped container, records the idle GPU baseline, then starts it.
func (r *AppReplica) Start(ctx context.Context) error {
	return r.StartObserved(ctx, nil)
}

// StartObserved checkpoints each local Docker phase before it can change the runtime.
func (r *AppReplica) StartObserved(ctx context.Context, observe appcontrol.StartupObserver) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || r.ready || r.container != "" {
		return errors.New("app replica: already started or closed")
	}
	if observe == nil {
		observe = func(context.Context, appcontrol.StartupPhase) error { return nil }
	}
	if r.spec.Warmup != nil {
		// Health and warm-up share one startup budget, including direct/local starts. A start
		// that reports progress may run to its progress ceiling (ADR-153).
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.spec.StartupBudgets().AppLimit)
		defer cancel()
	}
	r.observePhases(ctx, observe)
	if r.dockerManaged() {
		if err := r.prepareStartupCache(ctx, observe); err != nil {
			return err
		}
		if err := r.createContainer(ctx, observe, true); err != nil {
			return err
		}
		if r.opts.IsolateEgress {
			if err := r.startEgressForwarder(ctx); err != nil {
				return err
			}
		}
	}
	if r.opts.LoadSecrets != nil {
		if err := observe(ctx, appcontrol.StartupSecrets); err != nil {
			return err
		}
		if err := r.seedRuntimeSecrets(ctx); err != nil {
			return err
		}
	}
	if err := observe(ctx, appcontrol.StartupApplication); err != nil {
		return err
	}
	if err := r.supervisor.Start(ctx); err != nil {
		return err
	}
	if err := r.warmup(ctx, observe); err != nil {
		return err
	}
	if err := r.stopSecretHelper(ctx); err != nil {
		return err
	}
	r.ready = true
	return nil
}

// dockerManaged reports whether this replica runs in a container it creates and owns.
func (r *AppReplica) dockerManaged() bool { return !r.opts.DevCommand && !r.contained }

// createContainer creates the app container from the pinned image and the verified bundle,
// then checks its image identity and mounts. The first create also makes the replica's
// internal network and runtime secret volume; a replacement reuses both.
func (r *AppReplica) createContainer(ctx context.Context, observe appcontrol.StartupObserver, first bool) error {
	r.output.Reset()
	// An init process is PID 1, so an app without a SIGTERM handler exits on the stop signal
	// instead of ignoring it for the whole stop grace. An app with a handler keeps its grace.
	// A spec that must be PID 1 itself (its own init system) opts out.
	args := []string{"create"}
	if !r.spec.AppIsPID1() {
		args = append(args, "--init")
	}
	args = append(args, "--name", r.name, "--label", "semaphore.replica="+r.name)
	switch {
	case r.opts.IsolateEgress && first:
		network, err := r.createEgressNetwork(ctx)
		if err != nil {
			return err
		}
		args = append(args, network...)
	case r.opts.IsolateEgress:
		// A replacement joins the replica's existing internal network under the same alias.
		args = append(args, r.egressNetworkFlags()...)
	default:
		args = append(args, "--publish", fmt.Sprintf("127.0.0.1:%d:%d", r.opts.HostPort, r.spec.Port))
		if r.opts.ICE != nil {
			args = append(args, r.icePublish(r.spec.WebRTC.ICEUDPPort)...)
		}
	}
	image := r.spec.Image
	if r.opts.LocalImage != "" {
		image = r.opts.LocalImage
	}
	if r.opts.ResolvedImage != nil {
		image = r.opts.ResolvedImage.Pull()
		args = append(args, "--platform", r.opts.ResolvedImage.Platform)
	}
	var artifactSource string
	if r.spec.Artifacts != nil {
		if err := observe(ctx, appcontrol.StartupArtifacts); err != nil {
			return err
		}
		source, err := r.opts.ArtifactStore.Verify(ctx, r.opts.Organization, r.spec)
		if err != nil {
			return fmt.Errorf("app replica: verify artifact bundle: %w", err)
		}
		artifactSource = source
		args = append(args, "--mount", "type=bind,source="+source+",target="+r.spec.Artifacts.MountPath+",readonly,bind-recursive=disabled")
	}
	if r.opts.LoadSecrets != nil {
		if first {
			if err := observe(ctx, appcontrol.StartupSecrets); err != nil {
				return err
			}
			if err := r.createSecretHelper(ctx); err != nil {
				return err
			}
		}
		args = append(args, "--log-driver", "none", "--mount", r.secretMount(true))
	}
	if r.opts.SharedHost && r.opts.LoadSecrets == nil {
		args = append(args, "--log-driver", "local", "--log-opt", "max-size=1m", "--log-opt", "max-file=2")
	}
	for key, value := range r.opts.Labels {
		args = append(args, "--label", key+"="+value)
	}
	if len(r.opts.GPUs) > 0 {
		args = append(args, "--gpus", `"device=`+strings.Join(r.opts.GPUs, ",")+`"`)
	}
	for _, env := range append(append([]string(nil), r.spec.Env...), r.iceEnv()...) {
		args = append(args, "--env", env)
	}
	// The startup cache mount and the library cache variables the spec leaves unset.
	args = append(args, r.startupCacheArgs()...)
	// Device visibility belongs to the allocation, including when the base image
	// declares NVIDIA_VISIBLE_DEVICES=all. Append after customer environment values.
	for _, env := range gpuEnvironment(r.spec.Env, r.opts.GPUs) {
		args = append(args, "--env", env)
	}
	args = append(args, containerProfileArgs(r.spec, r.opts.Limits)...)
	args = append(args, "--entrypoint", r.spec.Command[0], image)
	args = append(args, r.spec.Command[1:]...)
	if err := observe(ctx, appcontrol.StartupCreate); err != nil {
		return err
	}
	out, err := r.docker(ctx, args...)
	if err != nil {
		// Create can succeed at the daemon even if the client loses its reply.
		// Retain the unique name so Close can reconcile it; never retry creation.
		r.container = r.name
		return fmt.Errorf("app replica: create: %w", err)
	}
	r.container = strings.TrimSpace(out)
	if !dockerContainerID(r.container) {
		r.container = r.name
		return errors.New("app replica: invalid create receipt; cleanup required")
	}
	id := r.container
	r.started.Store(&id)
	r.runningImage = ""
	if r.opts.ResolvedImage != nil {
		if err := observe(ctx, appcontrol.StartupImage); err != nil {
			return err
		}
	}
	snapshot, err := r.inspectContainerSnapshot(ctx)
	if err != nil {
		return err
	}
	if expected := r.opts.ResolvedImage; expected != nil {
		// Docker identifies the pinned child manifest or its verified config.
		_, manifestDigest, _ := strings.Cut(expected.Reference, "@")
		actual := strings.TrimSpace(snapshot.Image)
		if actual != expected.ConfigDigest && actual != manifestDigest {
			return errors.New("app replica: container image differs from the verified manifest and config digests")
		}
		r.runningImage = actual
	}
	if artifactSource != "" {
		if err := observe(ctx, appcontrol.StartupMount); err != nil {
			return err
		}
		if err := verifyPreparedMount(snapshot.Mounts, "bind", artifactSource, r.spec.Artifacts.MountPath, true); err != nil {
			return err
		}
	}
	if r.opts.LoadSecrets != nil {
		if err := observe(ctx, appcontrol.StartupMount); err != nil {
			return err
		}
		if err := verifyPreparedMount(snapshot.Mounts, "volume", r.secretVolume, runtimeSecretPath, true); err != nil {
			return err
		}
	}
	if r.cache != nil {
		if err := verifyPreparedMount(snapshot.Mounts, "bind", r.cache.Source, r.cache.Target, false); err != nil {
			return err
		}
	}
	// The created container must hold its profile before it ever starts (CORE-02c).
	allowed := map[string]bool{}
	if r.spec.Artifacts != nil {
		allowed[r.spec.Artifacts.MountPath] = true
	}
	if r.opts.LoadSecrets != nil {
		allowed[runtimeSecretPath] = true
	}
	if r.cache != nil {
		allowed[r.cache.Target] = true
	}
	if err := verifyContainerProfile(snapshot.profile, r.spec, r.opts.Limits, allowed); err != nil {
		return err
	}
	if err := verifyContainerGPUAssignment(snapshot.profile, r.opts.GPUs); err != nil {
		return err
	}
	if r.opts.SharedHost {
		if err := verifySharedContainer(snapshot.profile, r.opts.Limits, r.spec.StrictContainer(), r.opts.LoadSecrets != nil, r.opts.Labels); err != nil {
			return err
		}
	}

	r.supervisor.Launch.Argv = []string{r.opts.Docker, "start", "--attach", r.container}
	// Env entries belong inside the container, not on the Docker client.
	r.supervisor.Launch.Env = nil
	return nil
}

// replaceContainer removes the stopped container and creates a fresh one, so the next session
// starts from the image's filesystem rather than the previous session's writable layer.
func (r *AppReplica) replaceContainer(ctx context.Context) error {
	if _, err := r.docker(ctx, "rm", r.container); err != nil {
		return fmt.Errorf("app replica: remove for recycle: %w", err)
	}
	r.container = ""
	r.started.Store(nil)
	r.output.Reset()
	return r.createContainer(ctx, func(context.Context, appcontrol.StartupPhase) error { return nil }, false)
}

func (r *AppReplica) inspectMount(ctx context.Context, container, kind, source, target string, readonly bool) error {
	out, err := r.docker(ctx, "inspect", "--type", "container", "--format", "{{json .Mounts}}", container)
	if err != nil {
		return fmt.Errorf("app replica: inspect prepared mount: %w", err)
	}
	var mounts []preparedMount
	if err := json.Unmarshal([]byte(out), &mounts); err != nil {
		return errors.New("app replica: invalid prepared mount receipt")
	}
	return verifyPreparedMount(mounts, kind, source, target, readonly)
}

// RunningImage is the verified image ID of the current container, or "" when the replica runs
// no exact image or has no container yet.
func (r *AppReplica) RunningImage() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runningImage
}

func (r *AppReplica) Ready() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ready && !r.closed && r.supervisor.Running()
}

func (r *AppReplica) Endpoint() string {
	u := url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(r.opts.HostPort)), Path: r.spec.Path}
	return u.String()
}

// ExecutionStatus is operator evidence for the process-restart release path.
// It reports an initial device baseline, not outer-container termination.
func (r *AppReplica) ExecutionStatus() map[string]any {
	if !r.mu.TryLock() {
		return nil
	}
	defer r.mu.Unlock()
	return map[string]any{"restarts": r.supervisor.Restarts(), "idle_baseline_mib": r.supervisor.Baseline(), "release_residue_mib": r.supervisor.LastResidue(), "release_baseline_wait": r.supervisor.LastBaselineWait(), "contained": r.contained}
}

// ReleaseEvidence returns a detached copy of the most recent recycle's device check.
func (r *AppReplica) ReleaseEvidence() *appcontrol.ReleaseEvidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	wait := r.supervisor.LastBaselineWait()
	if wait == nil {
		return nil
	}
	return &appcontrol.ReleaseEvidence{ResidueMiB: r.supervisor.LastResidue(), Wait: *wait}
}

func (r *AppReplica) Recycle(ctx context.Context) error {
	return r.recycle(ctx, r.spec.RestartAfterSession(), nil)
}

// Restart replaces the process even when the app normally permits reuse.
func (r *AppReplica) Restart(ctx context.Context) error {
	return r.recycle(ctx, true, nil)
}

// RestartObserved is Restart that tells observe each recycle step as it begins.
func (r *AppReplica) RestartObserved(ctx context.Context, observe appcontrol.RecycleObserver) error {
	return r.recycle(ctx, true, observe)
}

// prepareRestart runs after the stopped process has released its devices: a container the
// replica owns is replaced, then the runtime secrets are seeded for the new process.
func (r *AppReplica) prepareRestart(ctx context.Context) error {
	if r.dockerManaged() {
		if err := r.replaceContainer(ctx); err != nil {
			return err
		}
	}
	return r.seedRuntimeSecrets(ctx)
}

func (r *AppReplica) recycle(ctx context.Context, restart bool, observe appcontrol.RecycleObserver) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed || !r.ready {
		return errors.New("app replica: not ready")
	}
	r.ready = false
	// An artifact failure before restart must not report a previous release as this attempt.
	r.supervisor.mu.Lock()
	r.supervisor.lastWait, r.supervisor.residue = nil, nil
	r.supervisor.mu.Unlock()
	if observe == nil {
		observe = func(context.Context, appcontrol.StartupPhase) {}
	}
	if r.spec.Artifacts != nil {
		observe(ctx, appcontrol.StartupArtifacts)
		if _, err := r.opts.ArtifactStore.Verify(ctx, r.opts.Organization, r.spec); err != nil {
			return fmt.Errorf("app replica: verify artifact bundle before recycle: %w", err)
		}
	}
	var err error
	if restart {
		// Includes the existing 90s stop/device-release allowance.
		startup, cancel := context.WithTimeout(ctx, time.Duration(r.spec.Health.StartupTimeoutS+90)*time.Second)
		defer cancel()
		err = r.supervisor.restart(startup, r.prepareRestart, observe)
		if err == nil {
			err = r.warmup(startup, func(ctx context.Context, phase appcontrol.StartupPhase) error { observe(ctx, phase); return nil })
		}
		if err == nil {
			err = r.stopSecretHelper(ctx)
		}
	} else {
		if !r.supervisor.Running() {
			return errors.New("app replica: process exited")
		}
		err = httpHealthy(ctx, r.supervisor.Launch.HealthURL)
	}
	if err != nil {
		return err
	}
	r.ready = true
	return nil
}

// Close is idempotent after success. On uncertain cleanup, keep ownership and retry Close.
func (r *AppReplica) Close(ctx context.Context) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil
	}
	r.ready = false
	r.stopCaptureLocked()
	if r.container != "" {
		// Keep using the confirmed ID even if a container is renamed. Only an
		// ambiguous create is reconciled by unique name and ownership label.
		filters := []string{"--filter", "id=" + r.container}
		if r.container == r.name {
			filters = []string{"--filter", "name=^/" + r.name + "$", "--filter", "label=semaphore.replica=" + r.name}
		}
		args := append([]string{"ps", "--all", "--no-trunc"}, filters...)
		args = append(args, "--format", "{{.ID}}")
		out, err := r.docker(ctx, args...)
		if err != nil {
			return err
		}
		container := strings.TrimSpace(out)
		if container != "" && !dockerContainerID(container) {
			return errors.New("app replica: ambiguous cleanup receipt")
		}
		r.container = container
	}
	if r.container != "" {
		if err := r.stopContainer(ctx); err != nil {
			return err
		}
	}
	if err := r.supervisor.StopAndVerify(ctx); err != nil {
		return err
	}
	if r.container != "" {
		if _, err := r.docker(ctx, "rm", r.container); err != nil {
			return fmt.Errorf("app replica: remove: %w", err)
		}
		r.container = ""
		r.started.Store(nil)
	}
	if err := r.removeRuntimeSecrets(ctx); err != nil {
		return err
	}
	if err := r.removeEgress(ctx); err != nil {
		return err
	}
	if err := r.releaseStartupCache(); err != nil {
		return err
	}
	r.closed = true
	return nil
}

// appStopGrace is how long a stopping app has to exit after SIGTERM before it is killed.
const appStopGrace = 5 * time.Second

// gpuSetStopGrace is the grace for an app holding several GPUs: each rank tears down its own
// CUDA context and NCCL communicator (Plan 38). It stays inside the recycle's 90s allowance.
const gpuSetStopGrace = 15 * time.Second

func stopGrace(gpus int) time.Duration {
	if gpus > 1 {
		return gpuSetStopGrace
	}
	return appStopGrace
}

// gpuEnvironment is the device environment appended after the app's own: only the
// allocation's GPUs are visible, and CUDA numbers them in PCI bus order (as nvidia-smi and the
// platform's samples do) unless the app chose an order itself.
func gpuEnvironment(appEnv []string, gpus []string) []string {
	if len(gpus) == 0 {
		return []string{"NVIDIA_VISIBLE_DEVICES=void"}
	}
	env := []string{"NVIDIA_VISIBLE_DEVICES=" + strings.Join(gpus, ",")}
	for _, kv := range appEnv {
		if strings.HasPrefix(kv, "CUDA_DEVICE_ORDER=") {
			return env
		}
	}
	return append(env, "CUDA_DEVICE_ORDER=PCI_BUS_ID")
}

func (r *AppReplica) stopContainer(ctx context.Context) error {
	if r.container == "" {
		return nil
	}
	if _, err := r.docker(ctx, "stop", "--time", strconv.Itoa(int(stopGrace(len(r.opts.GPUs)).Seconds())), r.container); err != nil {
		return err
	}
	out, err := r.docker(ctx, "inspect", "--format", "{{.State.Running}} {{.State.Pid}}", r.container)
	if err != nil {
		return err
	}
	if strings.TrimSpace(out) != "false 0" {
		return errors.New("app replica: container stop unconfirmed")
	}
	return nil
}

// dockerCallLimit bounds one runtime call: a create may pull for the whole startup budget, a
// stop waits its SIGTERM grace before the kill and teardown, and every other call gets 30s.
func (r *AppReplica) dockerCallLimit(args []string) time.Duration {
	switch {
	case len(args) > 0 && args[0] == "create":
		return time.Duration(r.spec.Health.StartupTimeoutS) * time.Second
	case len(args) > 0 && args[0] == "stop":
		return stopGrace(len(r.opts.GPUs)) + 30*time.Second
	}
	return 30 * time.Second
}

func (r *AppReplica) docker(ctx context.Context, args ...string) (string, error) {
	// Bound runtime RPCs even if the caller supplies an unbounded context.
	create := len(args) > 0 && args[0] == "create"
	ctx, cancel := context.WithTimeout(ctx, r.dockerCallLimit(args))
	defer cancel()
	cmd := exec.CommandContext(ctx, r.opts.Docker, args...)
	cmd.Env = dockerCommandEnvironment()
	var out []byte
	var err error
	if create {
		// Cold pulls can emit progress on stderr while stdout contains the container ID.
		out, err = cmd.Output()
	} else {
		out, err = cmd.CombinedOutput()
	}
	if err != nil {
		return "", fmt.Errorf("container runtime operation failed: %w", err)
	}
	return string(out), nil
}

// Logs returns the replica's recent container output for log shipping and failure reports.
// While a start or recycle holds the replica, or when the runtime cannot return its logs (the
// container is gone, the call timed out), it returns the output kept from the attached process.
func (r *AppReplica) Logs(ctx context.Context) (string, error) {
	if r.opts.LoadSecrets != nil {
		return "", errors.New("app replica: log capture is disabled for local secret-bearing containers")
	}
	// Start and Recycle hold the lock for long periods; never block log shipping on them.
	if !r.mu.TryLock() {
		return r.keptOutput(errors.New("app replica: busy"))
	}
	container := r.container
	r.mu.Unlock()
	if container == "" {
		return r.keptOutput(errors.New("app replica: no container"))
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.opts.Docker, "logs", "--tail", "200", container)
	cmd.Env = dockerCommandEnvironment()
	cmd.WaitDelay = time.Second
	output := replicaLogTail(make([]byte, 0, appcontrol.MaxReplicaLogBytes))
	cmd.Stdout, cmd.Stderr = &output, &output
	if err := cmd.Run(); err != nil {
		return r.keptOutput(fmt.Errorf("container log operation failed: %w", err))
	}
	// The runtime answered for the current container: its (possibly empty) logs are the truth.
	return string(output), nil
}

// keptOutput returns the attached process's output, or cause when none was kept.
func (r *AppReplica) keptOutput(cause error) (string, error) {
	if kept := r.output.String(); kept != "" {
		return kept, nil
	}
	return "", cause
}

// Keep the most recent bytes even when a single container log line exceeds the limit.
type replicaLogTail []byte

func (b *replicaLogTail) Write(p []byte) (int, error) {
	n := len(p)
	limit := cap(*b)
	if n >= limit {
		*b = append((*b)[:0], p[n-limit:]...)
		return n, nil
	}
	if excess := len(*b) + n - limit; excess > 0 {
		*b = (*b)[:copy(*b, (*b)[excess:])]
	}
	*b = append(*b, p...)
	return n, nil
}
