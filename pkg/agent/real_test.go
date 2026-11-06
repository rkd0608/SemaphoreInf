package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
)

func TestRealRunnerRequiresNativeAbsenceBeforeRelease(t *testing.T) {
	spec := ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: "pinned", LeaseEpoch: 1}
	r := &PythonRuntime{RealEngine: true, ModelRevision: "pinned", units: map[string]pythonUnit{"s": {spec: spec}}}
	if err := r.Stop(context.Background(), spec); !errors.Is(err, directory.ErrExecutionNotStopped) {
		t.Fatal("closed child was counted as native absence", err)
	}
	denied := errors.New("native execution still resident")
	r.NativeAbsent = func(context.Context, ProcessSpec) error { return denied }
	if err := r.Stop(context.Background(), spec); !errors.Is(err, denied) {
		t.Fatal(err)
	}
	r.NativeAbsent = func(context.Context, ProcessSpec) error { return nil }
	if err := r.Stop(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	bad := spec
	bad.ModelRevision = "wrong"
	if err := r.EnsureReady(context.Background(), bad, directory.Epoch{}); err == nil {
		t.Fatal("real runtime accepted wrong model")
	}
	if _, err := r.Checkpoint(context.Background(), spec, directory.Epoch{}); err == nil {
		t.Fatal("missing native process checkpoint succeeded")
	}
}

func TestRealRuntimeSupervisesNativeProcessAndRefusesBlindRecovery(t *testing.T) {
	python := os.Getenv("SEMA_TEST_PYTHON")
	if python == "" {
		t.Skip("SEMA_TEST_PYTHON required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	server := exec.CommandContext(ctx, python, root+"/internal/checkpointtest/engine_wire.py")
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() {
		t.Fatal("native fixture startup failed")
	}
	model := strings.Repeat("b", 40)
	config := map[string]any{"engine_url": fmt.Sprintf("ws://127.0.0.1:%s/v1/realtime", scanner.Text()), "engine_revision": strings.Repeat("a", 40), "model_revision": model, "session": map[string]string{"model": "pinned", "playback_commit_policy": "ack_only"}}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "engine.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	starts := 0
	r := &PythonRuntime{Lifetime: ctx, RealEngine: true, ModelRevision: model, Absent: func(context.Context, ProcessSpec, directory.Epoch) error { return nil }, Command: func(s ProcessSpec) (string, []string, []string) {
		starts++
		return python, []string{"-m", "semaphore_runner", "--session", s.SessionID, "--runner", s.RunnerID, "--epoch", fmt.Sprint(s.LeaseEpoch), "--engine-config", path}, os.Environ()
	}}
	defer r.Close()
	spec := ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: model, LeaseEpoch: 1}
	e := directory.Epoch{SessionID: "s", OwnerRunner: "r", OwnerAgent: "a", Epoch: 1, ExpiresAt: time.Now().Add(5 * time.Second)}
	if err := r.EnsureReady(ctx, spec, e); err != nil {
		t.Fatal(err)
	}
	mesh := r.Mesh("s")
	event, err := mesh.Next(ctx)
	if err != nil || event.Kind != "response.listen" {
		t.Fatal(event, err)
	}
	if err := r.AdoptOnly(ctx, spec, e); err != nil {
		t.Fatal(err)
	}
	if blob, err := r.Checkpoint(ctx, spec, e); err == nil || blob != nil || !strings.Contains(err.Error(), "engine_checkpoint_export_unavailable") {
		t.Fatal("manufactured recovery state", err)
	}
	mesh.Close() // Actual supervised child kill/reap, not a simulated crash flag.
	if err := r.EnsureReady(ctx, spec, e); err == nil || starts != 1 {
		t.Fatal("dead real execution silently cold restarted", err)
	}
	if err := r.AdoptOnly(ctx, spec, e); err == nil {
		t.Fatal("dead child adopted")
	}
	if err := r.Stop(ctx, spec); !errors.Is(err, directory.ErrExecutionNotStopped) {
		t.Fatal("worker death released unconfirmed native execution", err)
	}
}

func TestRealRuntimeNativeStopAcknowledgement(t *testing.T) {
	python := os.Getenv("SEMA_TEST_PYTHON")
	if python == "" {
		t.Skip("SEMA_TEST_PYTHON required")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	server := exec.CommandContext(ctx, python, root+"/internal/checkpointtest/engine_wire.py")
	out, err := server.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Process.Kill(); _ = server.Wait() })
	scanner := bufio.NewScanner(out)
	if !scanner.Scan() {
		t.Fatal("native fixture startup failed")
	}
	model := strings.Repeat("b", 40)
	config := map[string]any{"engine_url": fmt.Sprintf("ws://127.0.0.1:%s/v1/realtime", scanner.Text()), "engine_revision": strings.Repeat("a", 40), "model_revision": model, "session": map[string]string{"model": "pinned", "playback_commit_policy": "ack_only"}}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "engine.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &PythonRuntime{Lifetime: ctx, RealEngine: true, ModelRevision: model, Absent: func(context.Context, ProcessSpec, directory.Epoch) error { return nil }, Command: func(s ProcessSpec) (string, []string, []string) {
		return python, []string{"-m", "semaphore_runner", "--session", s.SessionID, "--runner", s.RunnerID, "--epoch", fmt.Sprint(s.LeaseEpoch), "--engine-config", path}, os.Environ()
	}}
	defer r.Close()
	spec := ProcessSpec{SessionID: "s", RunnerID: "r", ModelRevision: model, LeaseEpoch: 1}
	e := directory.Epoch{SessionID: "s", OwnerRunner: "r", OwnerAgent: "a", Epoch: 1, ExpiresAt: time.Now().Add(5 * time.Second)}
	if err := r.EnsureReady(ctx, spec, e); err != nil {
		t.Fatal(err)
	}
	mesh := r.Mesh("s")
	for range 2 {
		if err := r.Stop(ctx, spec); err != nil {
			t.Fatal("native close was not confirmed", err)
		}
	}
	if r.Mesh("s") != nil {
		t.Fatal("stopped child retained")
	}
	select {
	case <-mesh.Done():
	default:
		t.Fatal("stop acknowledged before child reap")
	}
}
