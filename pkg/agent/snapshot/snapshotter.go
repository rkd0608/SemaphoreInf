package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ContainerRuntime is the part of runc (or runsc, with GPUModeRunsc) the snapshotter needs.
type ContainerRuntime interface {
	Pids(ctx context.Context, id string) ([]int, error)
	Checkpoint(ctx context.Context, id string, o CheckpointOpts) error
	Restore(ctx context.Context, id string, o RestoreOpts) error
	Delete(ctx context.Context, id string) error
}

// GPUCheckpointer is cuda-checkpoint for one process (GPUModeManual only).
type GPUCheckpointer interface {
	Lock(ctx context.Context, pid int) error
	Checkpoint(ctx context.Context, pid int) error
	Restore(ctx context.Context, pid int) error
	Unlock(ctx context.Context, pid int) error
}

// CUDAProcesses picks the processes that hold a CUDA context out of a container's PIDs.
type CUDAProcesses interface {
	CUDAPids(ctx context.Context, pids []int) ([]int, error)
}

// Facts reads the host facts of a replica's GPUs.
type Facts interface {
	Read(ctx context.Context, uuids []string) (HostFacts, error)
}

// RootfsLayer carries the container's writable layer: CRIU checks that every file a process
// has open or mapped exists at restore, so files the engine wrote after start must come back.
type RootfsLayer interface {
	// Capture writes the stopped container's writable-layer diff to dst.
	Capture(ctx context.Context, containerID, dst string) error
	// Prepare builds the bundle of a fresh container whose writable layer starts from diff.
	Prepare(ctx context.Context, newID, diff string) (bundle string, err error)
}

// LayerRemover is a RootfsLayer that can remove what Prepare built (bundle, overlay mount);
// OverlayLayer is one. A failed restore removes its layer through it.
type LayerRemover interface {
	Remove(ctx context.Context, id string) error
}

// Snapshotter checkpoints ready containers and restores them into fresh ones.
type Snapshotter struct {
	Enabled   bool
	Store     Store
	Runtime   ContainerRuntime
	Mode      GPUMode
	GPU       GPUCheckpointer // manual mode only
	CUDAProcs CUDAProcesses   // manual mode only
	// NsPid maps a host PID to its PID in the container's namespace (manual mode only).
	NsPid func(hostPid int) (int, error)
	Hook  EngineHook
	Facts Facts
	Layer RootfsLayer
	// WorkRoot holds CRIU work directories and logs, outside the store.
	WorkRoot string
	Now      func() time.Time
}

// File and directory names inside a snapshot.
const (
	criuDir  = "criu"
	diffFile = "rootfs-diff.tar"
)

// CheckpointRequest names a ready container that has served no session.
type CheckpointRequest struct {
	ContainerID string
	Identity    Identity
	GPUUUIDs    []string
	// ControlToken is the replica's engine control token, when the agent issued one: the hook
	// presents it, and it is kept beside the snapshot (not in the manifest) for the restore.
	ControlToken ControlToken
}

// RestoreRequest names the fresh container a snapshot is restored into.
type RestoreRequest struct {
	NewID    string
	Identity Identity
	GPUUUIDs []string
	// Hash re-hashes the whole snapshot before restoring; the spike measures it separately.
	Hash bool
	// ControlToken is the new replica's control token. A snapshot whose engine holds a token is
	// restored only with a different one: it is written to ControlDir/refresh-environment, the
	// resume is authorised with the old token, and the engine switches before it wakes.
	ControlToken ControlToken
	// ControlDir is the host side of the new container's SNAPSHOT_CONTROL_DIR.
	ControlDir string
}

// Start modes recorded on the start timeline (ADR-153 readiness item).
const (
	ModeRestore = "restore"
	ModeFresh   = "fresh"
	ModeFailed  = "failed"
)

// Result is one start's outcome.
type Result struct {
	Mode   string             `json:"start_mode"`
	Reason string             `json:"reason,omitempty"`
	Detail string             `json:"detail,omitempty"`
	Key    string             `json:"key,omitempty"`
	Bytes  int64              `json:"bytes,omitempty"`
	Phases map[string]float64 `json:"phases_s,omitempty"`
}

// FallbackError is a restore that did not happen; Reason is a stable code.
type FallbackError struct {
	Reason string
	Err    error
}

func (e *FallbackError) Error() string {
	if e.Err == nil {
		return "snapshot: restore fell back: " + e.Reason
	}
	return fmt.Sprintf("snapshot: restore fell back: %s: %v", e.Reason, e.Err)
}

func (e *FallbackError) Unwrap() error { return e.Err }

func fallback(reason string, err error) error { return &FallbackError{Reason: reason, Err: err} }

// dumpPhase and restorePhase name the runtime step on the start timeline.
func (s *Snapshotter) dumpPhase() string {
	if s.Mode == GPUModeRunsc {
		return "runsc_checkpoint"
	}
	return "criu_dump"
}

func (s *Snapshotter) restorePhase() string {
	if s.Mode == GPUModeRunsc {
		return "runsc_restore"
	}
	return "criu_restore"
}

func (s *Snapshotter) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

type phaseClock struct {
	now    func() time.Time
	last   time.Time
	phases map[string]float64
}

func (s *Snapshotter) clock() *phaseClock {
	return &phaseClock{now: s.now, last: s.now(), phases: map[string]float64{}}
}

func (c *phaseClock) mark(name string) {
	t := c.now()
	c.phases[name] = t.Sub(c.last).Seconds()
	c.last = t
}

func (s *Snapshotter) hook() EngineHook {
	if s.Hook == nil {
		return NoHook{}
	}
	return s.Hook
}

func (s *Snapshotter) validate() error {
	if !s.Enabled {
		return ErrDisabled
	}
	if s.Runtime == nil || s.Facts == nil || s.Layer == nil || s.WorkRoot == "" {
		return errors.New("snapshot: snapshotter needs a runtime, facts, a rootfs layer and a work root")
	}
	switch s.Mode {
	case GPUModePlugin, GPUModeRunsc:
	case GPUModeManual:
		if s.GPU == nil || s.CUDAProcs == nil || s.NsPid == nil {
			return errors.New("snapshot: manual GPU mode needs cuda-checkpoint, a CUDA process lister and a PID mapper")
		}
	default:
		return fmt.Errorf("snapshot: unknown GPU mode %q", s.Mode)
	}
	return nil
}

func (s *Snapshotter) workDir(id string) (string, error) {
	dir := filepath.Join(s.WorkRoot, fmt.Sprintf("%s-%d", id, s.now().UnixNano()))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", fmt.Errorf("snapshot: create work directory: %w", err)
	}
	return dir, nil
}

// cleanupTimeout bounds each cleanup step (resume, GPU restore, delete) that runs after a
// failure; cleanup runs on a context detached from the request's cancellation.
const cleanupTimeout = 30 * time.Second

// cleanupContext keeps the request's values but not its cancellation, so a cancelled or
// timed-out request still resumes the engine and deletes what it created.
func cleanupContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
}

// Checkpoint pauses the engine, checkpoints the container (which stops it) and stores the
// snapshot. On failure before the dump the engine is resumed (and its GPU state restored) and
// the container keeps running; on failure after it the stopped container and the work
// directory are removed.
func (s *Snapshotter) Checkpoint(ctx context.Context, req CheckpointRequest) (Manifest, error) {
	if err := s.validate(); err != nil {
		return Manifest{}, err
	}
	if err := validID(req.ContainerID); err != nil {
		return Manifest{}, err
	}
	if req.ControlToken != "" {
		if err := req.ControlToken.Validate(); err != nil {
			return Manifest{}, err
		}
	}
	facts, err := s.Facts.Read(ctx, req.GPUUUIDs)
	if err != nil {
		return Manifest{}, err
	}
	if (s.Mode == GPUModeRunsc) != facts.runsc() {
		return Manifest{}, fmt.Errorf("snapshot: GPU mode %s does not match host facts runtime %q", s.Mode, facts.Runtime)
	}
	key, err := Key(req.Identity, facts, s.Mode)
	if err != nil {
		return Manifest{}, err
	}
	pids, err := s.Runtime.Pids(ctx, req.ContainerID)
	if err != nil {
		return Manifest{}, fmt.Errorf("snapshot: list container processes: %w", err)
	}
	staging, err := s.Store.Stage()
	if err != nil {
		return Manifest{}, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(staging)
		}
	}()
	work, err := s.workDir(req.ContainerID)
	if err != nil {
		return Manifest{}, err
	}
	clock := s.clock()
	hook := s.hookFor(req.ControlToken)
	// Until the dump succeeds, any return resumes the engine and gives back its GPU state.
	var gpuPids []int
	dumped := false
	defer func() {
		if dumped {
			return
		}
		cctx, cancel := cleanupContext(ctx)
		defer cancel()
		if len(gpuPids) > 0 {
			_ = s.gpuRestore(cctx, gpuPids)
		}
		_ = hook.Resume(cctx)
	}()
	if err := hook.Pause(ctx); err != nil {
		return Manifest{}, fmt.Errorf("snapshot: pause engine: %w", err)
	}
	clock.mark("engine_pause")
	var nsPids []int
	if s.Mode == GPUModeManual {
		if gpuPids, err = s.gpuCheckpoint(ctx, pids); err != nil {
			return Manifest{}, err
		}
		for _, p := range gpuPids {
			ns, err := s.NsPid(p)
			if err != nil {
				return Manifest{}, err
			}
			nsPids = append(nsPids, ns)
		}
		clock.mark("gpu_checkpoint")
	}
	imageDir := filepath.Join(staging, criuDir)
	if err := os.Mkdir(imageDir, 0o700); err != nil {
		return Manifest{}, fmt.Errorf("snapshot: create image directory: %w", err)
	}
	if err := s.Runtime.Checkpoint(ctx, req.ContainerID, CheckpointOpts{ImageDir: imageDir, WorkDir: work}); err != nil {
		return Manifest{}, fmt.Errorf("snapshot: %s: %w", s.dumpPhase(), err)
	}
	dumped = true
	clock.mark(s.dumpPhase())
	// The dump stopped the container: from here a failure removes it and its work directory.
	captured := false
	defer func() {
		if captured {
			return
		}
		cctx, cancel := cleanupContext(ctx)
		defer cancel()
		_ = s.Runtime.Delete(cctx, req.ContainerID)
		_ = os.RemoveAll(work)
	}()
	if err := s.Layer.Capture(ctx, req.ContainerID, filepath.Join(staging, diffFile)); err != nil {
		return Manifest{}, fmt.Errorf("snapshot: capture writable layer: %w", err)
	}
	clock.mark("rootfs_diff")
	m := Manifest{
		Key: key, CreatedAt: s.now().UTC(), Identity: req.Identity, Host: facts,
		GPUMode: s.Mode, Engine: hook.Name(), Processes: len(pids), CUDANsPids: nsPids, Phases: clock.phases,
		ControlAuth: req.ControlToken != "",
	}
	if m.ControlAuth {
		if err := writeControlToken(staging, req.ControlToken); err != nil {
			return Manifest{}, err
		}
	}
	m, err = s.Store.Commit(staging, m)
	if err != nil {
		return Manifest{}, err
	}
	committed, captured = true, true
	m.Phases["commit"] = s.now().Sub(clock.last).Seconds()
	return m, nil
}

// gpuCheckpoint locks and checkpoints every CUDA process; on failure it undoes what it did.
func (s *Snapshotter) gpuCheckpoint(ctx context.Context, pids []int) ([]int, error) {
	cuda, err := s.CUDAProcs.CUDAPids(ctx, pids)
	if err != nil {
		return nil, fmt.Errorf("snapshot: list CUDA processes: %w", err)
	}
	if len(cuda) == 0 {
		return nil, errors.New("snapshot: the container has no CUDA process")
	}
	var locked, done []int
	undo := func() {
		cctx, cancel := cleanupContext(ctx)
		defer cancel()
		_ = s.gpuRestore(cctx, done)
		for _, p := range locked {
			if !containsInt(done, p) {
				_ = s.GPU.Unlock(cctx, p)
			}
		}
	}
	for _, p := range cuda {
		if err := s.GPU.Lock(ctx, p); err != nil {
			undo()
			return nil, fmt.Errorf("snapshot: cuda-checkpoint lock pid %d: %w", p, err)
		}
		locked = append(locked, p)
	}
	for _, p := range cuda {
		if err := s.GPU.Checkpoint(ctx, p); err != nil {
			undo()
			return nil, fmt.Errorf("snapshot: cuda-checkpoint pid %d: %w", p, err)
		}
		done = append(done, p)
	}
	return cuda, nil
}

// gpuRestore restores and unlocks processes, best effort (used to undo and after restore).
func (s *Snapshotter) gpuRestore(ctx context.Context, pids []int) error {
	var first error
	for _, p := range pids {
		if err := s.GPU.Restore(ctx, p); err != nil && first == nil {
			first = fmt.Errorf("pid %d restore: %w", p, err)
		}
	}
	for _, p := range pids {
		if err := s.GPU.Unlock(ctx, p); err != nil && first == nil {
			first = fmt.Errorf("pid %d unlock: %w", p, err)
		}
	}
	return first
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Restore restores the snapshot for the identity on this host into a fresh container and
// resumes the engine. Any refusal or failure is a *FallbackError with a reason code; a
// partially restored container is deleted.
func (s *Snapshotter) Restore(ctx context.Context, req RestoreRequest) (Result, error) {
	if err := s.validate(); err != nil {
		if errors.Is(err, ErrDisabled) {
			return Result{}, fallback(ReasonDisabled, nil)
		}
		return Result{}, err
	}
	if err := validID(req.NewID); err != nil {
		return Result{}, err
	}
	clock := s.clock()
	facts, err := s.Facts.Read(ctx, req.GPUUUIDs)
	if err != nil {
		return Result{}, fallback(ReasonHostFacts, err)
	}
	if (s.Mode == GPUModeRunsc) != facts.runsc() {
		return Result{}, fallback(ReasonGPUMode, fmt.Errorf("GPU mode %s does not match host facts runtime %q", s.Mode, facts.Runtime))
	}
	key, err := Key(req.Identity, facts, s.Mode)
	if err != nil {
		return Result{}, fallback(ReasonIdentity, err)
	}
	m, err := s.Store.Get(key)
	if errors.Is(err, ErrNotFound) {
		return Result{}, fallback(ReasonNoSnapshot, nil)
	}
	if err != nil {
		return Result{}, fallback(ReasonCorrupt, err)
	}
	if reason := m.Compatible(req.Identity, facts, s.Mode); reason != "" {
		return Result{}, fallback(reason, nil)
	}
	if err := s.Store.Check(m, req.Hash); err != nil {
		return Result{}, fallback(ReasonCorrupt, err)
	}
	dir, _ := s.Store.Dir(key)
	oldToken, err := s.rotation(m, dir, req)
	if err != nil {
		return Result{}, fallback(ReasonControlToken, err)
	}
	clock.mark("check")
	bundle, err := s.Layer.Prepare(ctx, req.NewID, filepath.Join(dir, diffFile))
	if err != nil {
		s.discardLayer(ctx, req.NewID)
		return Result{}, fallback(ReasonPrepare, err)
	}
	clock.mark("bundle_prepare")
	work, err := s.workDir(req.NewID)
	if err != nil {
		s.discardLayer(ctx, req.NewID)
		return Result{}, fallback(ReasonPrepare, err)
	}
	// Any failure from here deletes the half-restored container, its layer and work directory.
	restored := false
	defer func() {
		if restored {
			return
		}
		cctx, cancel := cleanupContext(ctx)
		defer cancel()
		_ = s.Runtime.Delete(cctx, req.NewID)
		s.discardLayer(cctx, req.NewID)
		_ = os.RemoveAll(work)
		removeRefreshEnvironment(req.ControlDir)
	}()
	opts := RestoreOpts{
		ImageDir: filepath.Join(dir, criuDir), WorkDir: work, Bundle: bundle,
		LogPath: filepath.Join(work, "container.log"), PidFile: filepath.Join(work, "init.pid"),
	}
	if err := s.Runtime.Restore(ctx, req.NewID, opts); err != nil {
		return Result{}, fallback(ReasonRestore, err)
	}
	clock.mark(s.restorePhase())
	if s.Mode == GPUModeManual {
		pids, err := s.restoredCUDAPids(ctx, req.NewID, m.CUDANsPids)
		if err == nil {
			err = s.gpuRestore(ctx, pids)
		}
		if err != nil {
			return Result{}, fallback(ReasonGPURestore, err)
		}
		clock.mark("gpu_restore")
	}
	if req.ControlToken != "" {
		if err := writeRefreshEnvironment(req.ControlDir, req.ControlToken); err != nil {
			return Result{}, fallback(ReasonControlToken, err)
		}
	}
	// The restored process still holds the snapshot's token: it authorises this call, and the
	// engine applies refresh-environment (the new token) before it wakes.
	if err := s.hookFor(oldToken).Resume(ctx); err != nil {
		return Result{}, fallback(ReasonResume, err)
	}
	removeRefreshEnvironment(req.ControlDir) // read by now; it holds the live token
	if req.ControlToken != "" {
		if v, ok := s.hookFor(req.ControlToken).(ControlTokenVerifier); ok {
			if err := v.VerifyControlToken(ctx); err != nil {
				return Result{}, fallback(ReasonControlToken, fmt.Errorf("engine did not take the new control token: %w", err))
			}
		}
	}
	restored = true
	clock.mark("engine_resume")
	return Result{Mode: ModeRestore, Key: key, Bytes: m.TotalBytes, Phases: clock.phases}, nil
}

// rotation checks a restore can rotate the engine's control token and returns the snapshotted
// process's token. A snapshot without one needs no rotation; a new token, when given, still
// reaches the engine through refresh-environment.
func (s *Snapshotter) rotation(m Manifest, dir string, req RestoreRequest) (ControlToken, error) {
	if req.ControlToken != "" {
		if err := req.ControlToken.Validate(); err != nil {
			return "", err
		}
		if req.ControlDir == "" || !filepath.IsAbs(req.ControlDir) {
			return "", errors.New("a new control token needs the container's absolute control directory")
		}
	}
	if !m.ControlAuth {
		return "", nil
	}
	if req.ControlToken == "" {
		return "", errors.New("the snapshot's engine holds a control token and the restore brings no new one")
	}
	old, err := readControlToken(dir)
	if err != nil {
		return "", err
	}
	if old == req.ControlToken {
		return "", errors.New("the new control token equals the snapshot's")
	}
	return old, nil
}

// discardLayer removes a prepared bundle and its overlay when the layer supports it.
func (s *Snapshotter) discardLayer(ctx context.Context, id string) {
	if r, ok := s.Layer.(LayerRemover); ok {
		_ = r.Remove(ctx, id)
	}
}

// restoredCUDAPids maps the checkpoint's CUDA namespace PIDs to the restored container's host
// PIDs. nvidia-smi cannot list them: a checkpointed process holds no GPU context yet.
func (s *Snapshotter) restoredCUDAPids(ctx context.Context, id string, nsPids []int) ([]int, error) {
	if len(nsPids) == 0 {
		return nil, errors.New("snapshot: manifest records no CUDA process")
	}
	pids, err := s.Runtime.Pids(ctx, id)
	if err != nil {
		return nil, err
	}
	byNs := map[int]int{}
	for _, p := range pids {
		ns, err := s.NsPid(p)
		if err != nil {
			return nil, err
		}
		byNs[ns] = p
	}
	out := make([]int, 0, len(nsPids))
	for _, ns := range nsPids {
		host, ok := byNs[ns]
		if !ok {
			return nil, fmt.Errorf("snapshot: restored container has no process %d", ns)
		}
		out = append(out, host)
	}
	return out, nil
}

// StartOrRestore restores when it can and otherwise runs the normal start, recording why. A
// fresh start that also fails returns ModeFailed and the start's error.
func (s *Snapshotter) StartOrRestore(ctx context.Context, req RestoreRequest, fresh func(context.Context) error) (Result, error) {
	r, err := s.Restore(ctx, req)
	if err == nil {
		return r, nil
	}
	out := Result{Mode: ModeFresh, Reason: ReasonRestore, Detail: err.Error()}
	var fb *FallbackError
	if errors.As(err, &fb) {
		out.Reason = fb.Reason
		if fb.Err == nil {
			out.Detail = ""
		}
	}
	if ferr := fresh(ctx); ferr != nil {
		out.Mode = ModeFailed
		return out, fmt.Errorf("snapshot: fresh start after fallback (%s): %w", out.Reason, ferr)
	}
	return out, nil
}
