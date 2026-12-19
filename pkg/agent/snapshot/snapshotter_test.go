package snapshot

import (
	"context"
	"errors"
	"slices"
	"testing"
)

type rig struct {
	s     *Snapshotter
	rt    *fakeRuntime
	gpu   *fakeGPU
	hook  *fakeHook
	layer *fakeLayer
	facts *fakeFacts
}

func newRig(t *testing.T, mode GPUMode) *rig {
	t.Helper()
	r := &rig{
		rt:    &fakeRuntime{pids: map[string][]int{"src": {50, 4321, 4400}}, restorePidsFor: []int{60, 5321, 5400}},
		gpu:   &fakeGPU{},
		hook:  &fakeHook{},
		layer: &fakeLayer{},
		facts: &fakeFacts{facts: h100Facts()},
	}
	r.s = &Snapshotter{
		Enabled: true, Store: Store{Root: t.TempDir()}, Runtime: r.rt, Mode: mode,
		GPU: r.gpu, CUDAProcs: cudaAll{}, NsPid: func(p int) (int, error) { return p % 1000, nil }, Hook: r.hook, Facts: r.facts, Layer: r.layer,
		WorkRoot: t.TempDir(), Now: steppingClock(),
	}
	return r
}

func (r *rig) checkpoint(t *testing.T) Manifest {
	t.Helper()
	m, err := r.s.Checkpoint(context.Background(), CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func restoreReq(id string) RestoreRequest {
	return RestoreRequest{NewID: id, Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}}
}

func TestCheckpointAndRestorePluginMode(t *testing.T) {
	r := newRig(t, GPUModePlugin)
	m := r.checkpoint(t)
	if m.Processes != 3 || m.GPUMode != GPUModePlugin || m.Engine != "fake" || m.TotalBytes != 1024+4 {
		t.Errorf("manifest %+v", m)
	}
	for _, p := range []string{"engine_pause", "criu_dump", "rootfs_diff", "commit"} {
		if m.Phases[p] <= 0 {
			t.Errorf("phase %s not timed: %v", p, m.Phases)
		}
	}
	if len(r.gpu.ops) != 0 {
		t.Errorf("plugin mode called cuda-checkpoint itself: %v", r.gpu.ops)
	}
	if r.hook.pauses != 1 || r.hook.resumes != 0 {
		t.Errorf("hook pauses=%d resumes=%d", r.hook.pauses, r.hook.resumes)
	}
	res, err := r.s.Restore(context.Background(), restoreReq("r1"))
	if err != nil {
		t.Fatal(err)
	}
	if res.Mode != ModeRestore || res.Key != m.Key || res.Bytes != m.TotalBytes || res.Phases["criu_restore"] <= 0 {
		t.Errorf("result %+v", res)
	}
	if !slices.Equal(r.rt.restored, []string{"r1"}) || r.hook.resumes != 1 {
		t.Errorf("restored %v resumes %d", r.rt.restored, r.hook.resumes)
	}
}

func TestCheckpointAndRestoreManualMode(t *testing.T) {
	r := newRig(t, GPUModeManual)
	r.checkpoint(t)
	want := []string{"lock:4321", "lock:4400", "checkpoint:4321", "checkpoint:4400"}
	if !slices.Equal(r.gpu.ops, want) {
		t.Errorf("checkpoint ops %v, want %v", r.gpu.ops, want)
	}
	r.gpu.ops = nil
	if _, err := r.s.Restore(context.Background(), restoreReq("r1")); err != nil {
		t.Fatal(err)
	}
	want = []string{"restore:5321", "restore:5400", "unlock:5321", "unlock:5400"}
	if !slices.Equal(r.gpu.ops, want) {
		t.Errorf("restore ops %v, want %v", r.gpu.ops, want)
	}
}

func TestCheckpointUndoesOnFailure(t *testing.T) {
	ctx := context.Background()
	req := CheckpointRequest{ContainerID: "src", Identity: testIdentity(), GPUUUIDs: []string{"GPU-1"}}

	r := newRig(t, GPUModeManual)
	r.gpu.failOn, r.gpu.failPid = "checkpoint", 4400
	if _, err := r.s.Checkpoint(ctx, req); err == nil {
		t.Fatal("failed cuda-checkpoint passed")
	}
	want := []string{"lock:4321", "lock:4400", "checkpoint:4321", "checkpoint:4400", "restore:4321", "unlock:4321", "unlock:4400"}
	if !slices.Equal(r.gpu.ops, want) {
		t.Errorf("undo ops %v, want %v", r.gpu.ops, want)
	}
	if r.hook.resumes != 1 {
		t.Error("engine not resumed after a failed GPU checkpoint")
	}

	r = newRig(t, GPUModeManual)
	r.rt.checkpointErr = errors.New("criu: unreachable sharing")
	if _, err := r.s.Checkpoint(ctx, req); err == nil {
		t.Fatal("failed dump passed")
	}
	if !slices.Contains(r.gpu.ops, "restore:4321") || !slices.Contains(r.gpu.ops, "unlock:4400") || r.hook.resumes != 1 {
		t.Errorf("dump failure not undone: ops %v resumes %d", r.gpu.ops, r.hook.resumes)
	}
	if entries, _ := listDir(r.s.Store.Root); len(entries) != 0 {
		t.Errorf("failed checkpoint left %v in the store", entries)
	}

	r = newRig(t, GPUModePlugin)
	r.hook.pauseErr = errors.New("sleep failed")
	if _, err := r.s.Checkpoint(ctx, req); err == nil || r.hook.resumes != 1 || len(r.rt.checkpointed) != 0 {
		t.Errorf("pause failure: err=%v resumes=%d dumped=%v", err, r.hook.resumes, r.rt.checkpointed)
	}

	r = newRig(t, GPUModeManual)
	r.rt.pids["src"] = []int{50}
	if _, err := r.s.Checkpoint(ctx, req); err == nil {
		t.Error("manual mode accepted a container without CUDA processes")
	}
}

func TestRestoreFallbackReasons(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name  string
		setup func(*rig)
		want  string
	}{
		{"disabled", func(r *rig) { r.s.Enabled = false }, ReasonDisabled},
		{"no snapshot", func(r *rig) { r.facts.facts.Driver = "575.57.08" }, ReasonNoSnapshot},
		{"facts", func(r *rig) { r.facts.err = errors.New("nvidia-smi gone") }, ReasonHostFacts},
		{"tool", func(r *rig) { r.facts.facts.CRIU = "4.2" }, ReasonTool},
		{"prepare", func(r *rig) { r.layer.prepareErr = errors.New("mount failed") }, ReasonPrepare},
		{"restore", func(r *rig) { r.rt.restoreErr = errors.New("criu restore failed") }, ReasonRestore},
		{"gpu", func(r *rig) { r.gpu.failOn = "restore" }, ReasonGPURestore},
		{"resume", func(r *rig) { r.hook.resumeErr = errors.New("wake_up 500") }, ReasonResume},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t, GPUModeManual)
			r.checkpoint(t)
			c.setup(r)
			_, err := r.s.Restore(ctx, restoreReq("r1"))
			var fb *FallbackError
			if !errors.As(err, &fb) || fb.Reason != c.want {
				t.Fatalf("err %v, want reason %s", err, c.want)
			}
			if c.want == ReasonRestore || c.want == ReasonGPURestore || c.want == ReasonResume {
				if !slices.Contains(r.rt.deleted, "r1") {
					t.Error("a partially restored container was not deleted")
				}
			}
		})
	}
}

func TestRestoreRefusesTamperedSnapshot(t *testing.T) {
	r := newRig(t, GPUModePlugin)
	m := r.checkpoint(t)
	dir, _ := r.s.Store.Dir(m.Key)
	if err := writeFile(dir+"/criu/pages-1.img", "short"); err != nil {
		t.Fatal(err)
	}
	_, err := r.s.Restore(context.Background(), restoreReq("r1"))
	var fb *FallbackError
	if !errors.As(err, &fb) || fb.Reason != ReasonCorrupt {
		t.Fatalf("err %v", err)
	}
}

func TestStartOrRestore(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, GPUModePlugin)
	r.checkpoint(t)
	freshCalls := 0
	fresh := func(context.Context) error { freshCalls++; return nil }
	res, err := r.s.StartOrRestore(ctx, restoreReq("r1"), fresh)
	if err != nil || res.Mode != ModeRestore || freshCalls != 0 {
		t.Fatalf("restore path: %+v %v fresh=%d", res, err, freshCalls)
	}
	r.facts.facts.GPUs[0].Name = "NVIDIA H200"
	res, err = r.s.StartOrRestore(ctx, restoreReq("r2"), fresh)
	if err != nil || res.Mode != ModeFresh || res.Reason != ReasonNoSnapshot || freshCalls != 1 {
		t.Fatalf("fallback path: %+v %v fresh=%d", res, err, freshCalls)
	}
	res, err = r.s.StartOrRestore(ctx, restoreReq("r3"), func(context.Context) error { return errors.New("image pull failed") })
	if err == nil || res.Mode != ModeFailed || res.Reason != ReasonNoSnapshot {
		t.Fatalf("failed path: %+v %v", res, err)
	}
}

func TestSnapshotterValidation(t *testing.T) {
	ctx := context.Background()
	r := newRig(t, GPUModePlugin)
	r.s.Enabled = false
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity()}); !errors.Is(err, ErrDisabled) {
		t.Errorf("disabled checkpoint: %v", err)
	}
	r = newRig(t, "other")
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity()}); err == nil {
		t.Error("unknown GPU mode accepted")
	}
	r = newRig(t, GPUModeManual)
	r.s.GPU = nil
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: testIdentity()}); err == nil {
		t.Error("manual mode without cuda-checkpoint accepted")
	}
	r = newRig(t, GPUModePlugin)
	r.s.Layer = nil
	if _, err := r.s.Restore(ctx, restoreReq("r1")); err == nil {
		t.Error("snapshotter without a layer accepted")
	}
	r = newRig(t, GPUModePlugin)
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "../x", Identity: testIdentity()}); err == nil {
		t.Error("bad container id accepted")
	}
	if _, err := r.s.Checkpoint(ctx, CheckpointRequest{ContainerID: "src", Identity: Identity{}}); err == nil {
		t.Error("empty identity accepted")
	}
}
