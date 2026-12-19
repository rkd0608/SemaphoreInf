package snapshot

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// fakeRunner records every call and answers from a table keyed by "name sub" where sub is the
// first argument that is not a flag value (see key).
type fakeRunner struct {
	mu      sync.Mutex
	calls   [][]string
	outputs map[string]string
	errs    map[string]error
	// onRun lets a test emulate side effects (tar writing its file).
	onRun func(name string, args []string) error
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{outputs: map[string]string{}, errs: map[string]error{}}
}

func (f *fakeRunner) key(name string, args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--root" {
			i++
			continue
		}
		if strings.HasPrefix(a, "-") {
			return name + " " + a
		}
		return name + " " + a
	}
	return name
}

func (f *fakeRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string{name}, args...))
	k := f.key(name, args)
	out, err := f.outputs[k], f.errs[k]
	hook := f.onRun
	f.mu.Unlock()
	if err == nil && hook != nil {
		err = hook(name, args)
	}
	return []byte(out), err
}

func (f *fakeRunner) RunLogged(ctx context.Context, _ string, name string, args ...string) error {
	_, err := f.Run(ctx, name, args...)
	return err
}

func (f *fakeRunner) joined() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = strings.Join(c, " ")
	}
	return out
}

// fakeRuntime is an in-memory runc: a checkpoint writes a fake CRIU image file.
type fakeRuntime struct {
	mu             sync.Mutex
	pids           map[string][]int
	checkpointErr  error
	restoreErr     error
	restored       []string
	deleted        []string
	checkpointed   []string
	imageBytes     int
	restorePidsFor []int
}

func (f *fakeRuntime) Pids(_ context.Context, id string) ([]int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	p, ok := f.pids[id]
	if !ok {
		return nil, fmt.Errorf("no container %s", id)
	}
	return p, nil
}

func (f *fakeRuntime) Checkpoint(_ context.Context, id string, o CheckpointOpts) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.checkpointErr != nil {
		return f.checkpointErr
	}
	f.checkpointed = append(f.checkpointed, id)
	delete(f.pids, id)
	n := f.imageBytes
	if n == 0 {
		n = 1024
	}
	return os.WriteFile(filepath.Join(o.ImageDir, "pages-1.img"), make([]byte, n), 0o600)
}

func (f *fakeRuntime) Restore(_ context.Context, id string, o RestoreOpts) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restoreErr != nil {
		return f.restoreErr
	}
	if _, err := os.Stat(filepath.Join(o.ImageDir, "pages-1.img")); err != nil {
		return err
	}
	f.restored = append(f.restored, id)
	f.pids[id] = f.restorePidsFor
	return nil
}

func (f *fakeRuntime) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted = append(f.deleted, id)
	delete(f.pids, id)
	return nil
}

type fakeGPU struct {
	mu      sync.Mutex
	ops     []string
	failOn  string
	failPid int
}

func (g *fakeGPU) do(op string, pid int) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ops = append(g.ops, fmt.Sprintf("%s:%d", op, pid))
	if op == g.failOn && (g.failPid == 0 || g.failPid == pid) {
		return errors.New("cuda-checkpoint failed")
	}
	return nil
}

func (g *fakeGPU) Lock(_ context.Context, pid int) error       { return g.do("lock", pid) }
func (g *fakeGPU) Checkpoint(_ context.Context, pid int) error { return g.do("checkpoint", pid) }
func (g *fakeGPU) Restore(_ context.Context, pid int) error    { return g.do("restore", pid) }
func (g *fakeGPU) Unlock(_ context.Context, pid int) error     { return g.do("unlock", pid) }

// cudaAll treats every PID above 100 as a CUDA process.
type cudaAll struct{}

func (cudaAll) CUDAPids(_ context.Context, pids []int) ([]int, error) {
	var out []int
	for _, p := range pids {
		if p > 100 {
			out = append(out, p)
		}
	}
	return out, nil
}

type fakeFacts struct {
	facts HostFacts
	err   error
}

func (f *fakeFacts) Read(context.Context, []string) (HostFacts, error) { return f.facts, f.err }

type fakeHook struct {
	pauses, resumes int
	pauseErr        error
	resumeErr       error
}

func (h *fakeHook) Name() string { return "fake" }
func (h *fakeHook) Pause(context.Context) error {
	h.pauses++
	return h.pauseErr
}
func (h *fakeHook) Resume(context.Context) error {
	h.resumes++
	return h.resumeErr
}

// fakeLayer writes the diff file on capture and returns a bundle path on prepare.
type fakeLayer struct {
	prepareErr error
	captureErr error
	prepared   []string
	removed    []string
}

func (l *fakeLayer) Capture(_ context.Context, _ string, dst string) error {
	if l.captureErr != nil {
		return l.captureErr
	}
	return os.WriteFile(dst, []byte("diff"), 0o600)
}

func (l *fakeLayer) Remove(_ context.Context, id string) error {
	l.removed = append(l.removed, id)
	return nil
}

func (l *fakeLayer) Prepare(_ context.Context, newID, diff string) (string, error) {
	if l.prepareErr != nil {
		return "", l.prepareErr
	}
	if _, err := os.Stat(diff); err != nil {
		return "", err
	}
	l.prepared = append(l.prepared, newID)
	return "/bundles/" + newID, nil
}

// steppingClock advances one second per call so phases are deterministic.
func steppingClock() func() time.Time {
	t := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	return func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		t = t.Add(time.Second)
		return t
	}
}

func h100Facts() HostFacts {
	return HostFacts{
		GPUs:   []GPUFacts{{Name: "NVIDIA H100 80GB HBM3", ComputeCap: "9.0", SMCount: 132, UUID: "GPU-11111111-2222-3333-4444-555555555555"}},
		Driver: "595.112.13", CUDA: "13.2", CRIU: "4.3.1", CudaCheckpoint: "595.112.13",
	}
}

func testIdentity() Identity {
	return Identity{
		Org: "semafore", App: "vllm-qwen", Revision: "r1",
		ImageDigest:          "sha256:" + strings.Repeat("a", 64),
		RevisionConfigDigest: "sha256:" + strings.Repeat("b", 64),
	}
}

func listDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

func writeFile(path, content string) error { return os.WriteFile(path, []byte(content), 0o600) }
