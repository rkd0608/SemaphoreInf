package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// ctxHook records whether each call's context was already done.
type ctxHook struct {
	fakeHook
	resumeCtxErr []error
	onPause      func()
}

func (h *ctxHook) Pause(ctx context.Context) error {
	if h.onPause != nil {
		h.onPause()
	}
	return h.fakeHook.Pause(ctx)
}

func (h *ctxHook) Resume(ctx context.Context) error {
	h.resumeCtxErr = append(h.resumeCtxErr, ctx.Err())
	return h.fakeHook.Resume(ctx)
}

// cancellingRuntime cancels the request while the runtime works, then fails, and records the
// context its Delete calls see.
type cancellingRuntime struct {
	*fakeRuntime
	cancel       context.CancelFunc
	failRestore  bool
	deleteCtxErr []error
}

func (c *cancellingRuntime) Checkpoint(ctx context.Context, id string, o CheckpointOpts) error {
	c.cancel()
	return ctx.Err()
}

func (c *cancellingRuntime) Restore(ctx context.Context, id string, o RestoreOpts) error {
	if c.failRestore {
		c.cancel()
		return ctx.Err()
	}
	return c.fakeRuntime.Restore(ctx, id, o)
}

func (c *cancellingRuntime) Delete(ctx context.Context, id string) error {
	c.deleteCtxErr = append(c.deleteCtxErr, ctx.Err())
	return c.fakeRuntime.Delete(ctx, id)
}

func TestCheckpointCleanupSurvivesCancelledRequest(t *testing.T) {
	r := newRig(t, GPUModeManual)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hook := &ctxHook{}
	r.s.Hook = hook
	r.s.Runtime = &cancellingRuntime{fakeRuntime: r.rt, cancel: cancel}
	_, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}})
	if err == nil {
		t.Fatal("cancelled checkpoint succeeded")
	}
	if len(hook.resumeCtxErr) != 1 || hook.resumeCtxErr[0] != nil {
		t.Errorf("engine resume ran on a done context: %v", hook.resumeCtxErr)
	}
	if !slices.Contains(r.gpu.ops, "restore:4321") || !slices.Contains(r.gpu.ops, "unlock:4400") {
		t.Errorf("GPU state not given back: %v", r.gpu.ops)
	}
}

func TestCheckpointImageDirFailureResumesEngine(t *testing.T) {
	r := newRig(t, GPUModeManual)
	hook := &ctxHook{}
	root := r.s.Store.Root
	// The pause makes every staging directory read-only, so the image directory cannot be made.
	hook.onPause = func() {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			_ = os.Chmod(filepath.Join(root, e.Name()), 0o500)
		}
	}
	t.Cleanup(func() {
		entries, _ := os.ReadDir(root)
		for _, e := range entries {
			_ = os.Chmod(filepath.Join(root, e.Name()), 0o700)
		}
	})
	r.s.Hook = hook
	_, err := r.s.Checkpoint(context.Background(), CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}})
	if err == nil || !strings.Contains(err.Error(), "image directory") {
		t.Fatalf("checkpoint: %v", err)
	}
	if hook.resumes != 1 {
		t.Errorf("engine left paused: %d resumes", hook.resumes)
	}
	if !slices.Contains(r.gpu.ops, "unlock:4321") {
		t.Errorf("GPU left locked: %v", r.gpu.ops)
	}
	if len(r.rt.checkpointed) != 0 {
		t.Errorf("container dumped anyway: %v", r.rt.checkpointed)
	}
}

func TestCheckpointCaptureFailureRemovesStoppedContainer(t *testing.T) {
	r := newRig(t, GPUModePlugin)
	r.layer.captureErr = errors.New("disk full")
	_, err := r.s.Checkpoint(context.Background(), CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}})
	if err == nil {
		t.Fatal("checkpoint with a failed capture succeeded")
	}
	if !slices.Contains(r.rt.deleted, "src") {
		t.Errorf("stopped container not deleted: %v", r.rt.deleted)
	}
	if r.hook.resumes != 0 {
		t.Errorf("a dumped (stopped) engine was resumed: %d", r.hook.resumes)
	}
	if left, _ := listDir(r.s.WorkRoot); len(left) != 0 {
		t.Errorf("work directory left behind: %v", left)
	}
	if left, _ := listDir(r.s.Store.Root); len(left) != 0 {
		t.Errorf("staging left behind: %v", left)
	}
}

func TestRestoreCleanupSurvivesCancelledRequest(t *testing.T) {
	r := newRig(t, GPUModePlugin)
	r.checkpoint(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	rt := &cancellingRuntime{fakeRuntime: r.rt, cancel: cancel, failRestore: true}
	r.s.Runtime = rt
	_, err := r.s.Restore(ctx, restoreReq("new"))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonRestore {
		t.Fatalf("restore: %v", err)
	}
	if len(rt.deleteCtxErr) != 1 || rt.deleteCtxErr[0] != nil {
		t.Errorf("delete ran on a done context: %v", rt.deleteCtxErr)
	}
	if !slices.Contains(r.layer.removed, "new") {
		t.Errorf("prepared layer not removed: %v", r.layer.removed)
	}
	if left, _ := listDir(r.s.WorkRoot); len(left) != 1 { // the checkpoint's work directory only
		t.Errorf("restore work directory left behind: %v", left)
	}
}

func TestRestoreResumeFailureCleansUp(t *testing.T) {
	r := newRig(t, GPUModePlugin)
	r.checkpoint(t)
	r.hook.resumeErr = errors.New("engine did not wake")
	_, err := r.s.Restore(context.Background(), restoreReq("new"))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonResume {
		t.Fatalf("restore: %v", err)
	}
	if !slices.Contains(r.rt.deleted, "new") || !slices.Contains(r.layer.removed, "new") {
		t.Errorf("deleted %v removed %v", r.rt.deleted, r.layer.removed)
	}
}

func TestRestoreChecksGPUMode(t *testing.T) {
	r := newRig(t, GPUModePlugin)
	r.checkpoint(t)
	// A runsc snapshotter on a runc host refuses before looking for a snapshot.
	r.s.Mode = GPUModeRunsc
	_, err := r.s.Restore(context.Background(), restoreReq("new"))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonGPUMode {
		t.Errorf("runsc mode on runc facts: %v", err)
	}
	// A plugin-mode snapshot is not found by a manual-mode restorer: the mode is in the key.
	r.s.Mode = GPUModeManual
	if _, err := r.s.Restore(context.Background(), restoreReq("new")); !errors.As(err, &fb) || fb.Reason != ReasonNoSnapshot {
		t.Errorf("manual restorer found a plugin snapshot: %v", err)
	}
}

func TestStoreCommitReplacesAtomically(t *testing.T) {
	st := Store{Root: t.TempDir()}
	key, _ := Key(testIdentity(), h100Facts(), GPUModePlugin)
	commit := func(content string) {
		t.Helper()
		staging, err := st.Stage()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeFile(filepath.Join(staging, diffFile), content); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Commit(staging, Manifest{Key: key, Identity: testIdentity(), Host: h100Facts(), GPUMode: GPUModePlugin}); err != nil {
			t.Fatal(err)
		}
	}
	commit("first")
	commit("second")
	dir, _ := st.Dir(key)
	if b, err := os.ReadFile(filepath.Join(dir, diffFile)); err != nil || string(b) != "second" {
		t.Errorf("snapshot content %q %v", b, err)
	}
	left, _ := listDir(st.Root)
	for _, n := range left {
		if strings.HasPrefix(n, ".") {
			t.Errorf("leftover %s", n)
		}
	}
}
