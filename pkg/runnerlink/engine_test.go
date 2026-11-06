package runnerlink

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/protocol/sessionpb"
)

func TestSupervisedRealSidecarProcess(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	server := exec.CommandContext(ctx, python(t), root+"/internal/checkpointtest/engine_wire.py")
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
		t.Fatal("native wire fixture did not start")
	}
	model := strings.Repeat("b", 40)
	config := map[string]any{"engine_url": fmt.Sprintf("ws://127.0.0.1:%s/v1/realtime", scanner.Text()), "engine_revision": strings.Repeat("a", 40), "model_revision": model, "session": map[string]string{"model": "operator-pinned-model", "playback_commit_policy": "ack_only"}}
	data, err := json.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "engine.json")
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"-m", "semaphore_runner", "--session", "s", "--runner", "r", "--epoch", "1", "--engine-config", file}
	m, err := NewEngineProcessMesh(ctx, python(t), args, os.Environ(), model)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if err := m.ConfirmLease(ctx, liveLease()); err != nil {
		t.Fatal("real binding did not acknowledge readiness", err)
	}
	frame, err := m.Next(ctx)
	if err != nil || frame.Kind != "response.listen" {
		t.Fatal("independent native output missing", frame, err)
	}
	frame.Seq = 1
	frame.SessionClockNs = 1
	if err := m.ConfirmEmission(ctx, frame); err != nil {
		t.Fatal("control-event receipt rejected", err)
	}
	if err := m.Send(ctx, &sessionpb.Envelope{SessionId: "s", LeaseEpoch: 1, Kind: "input_audio_buffer.append", PayloadJson: []byte(`{"audio":"AA=="}`)}); err != nil {
		t.Fatal(err)
	}
	frame, err = m.Next(ctx)
	if err != nil || frame.Kind != "response.output_audio.delta" {
		t.Fatal(frame, err)
	}
	frame.Seq = 2
	frame.SessionClockNs = 100
	if err := m.ConfirmEmission(ctx, frame); err != nil {
		t.Fatal("receipt rejected", err)
	}
	if _, err := m.Checkpoint(ctx); err == nil || !strings.Contains(err.Error(), "engine_checkpoint_export_unavailable") {
		t.Fatal("fake checkpoint substituted", err)
	}
	if err := m.Tick(ctx); err != nil {
		t.Fatal("unsupported checkpoint killed valid serving", err)
	}
	// A separate expected pin must fail before adoption/streaming.
	wrong, err := NewEngineProcessMesh(ctx, python(t), args, os.Environ(), strings.Repeat("c", 40))
	if err != nil {
		t.Fatal(err)
	}
	defer wrong.Close()
	if err := wrong.ConfirmLease(ctx, liveLease()); err == nil {
		t.Fatal("wrong model readiness accepted")
	}
	graceful, err := NewEngineProcessMesh(ctx, python(t), args, os.Environ(), model)
	if err != nil {
		t.Fatal(err)
	}
	defer graceful.Close()
	if err := graceful.ConfirmLease(ctx, liveLease()); err != nil {
		t.Fatal(err)
	}
	if err := graceful.StopNative(ctx, "s", "r", 1); err != nil {
		t.Fatal("matching native release rejected", err)
	}
	graceful.Close()
	// No further input/poll call may extend an expired lease.
	short := liveLease()
	short.ExpiresAt = time.Now().Add(150 * time.Millisecond)
	if err := m.ConfirmLease(ctx, short); err != nil {
		t.Fatal(err)
	}
	select {
	case <-m.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("idle lease expiry did not stop supervised execution")
	}
}

func TestRealHandshakeRejectsTestHarness(t *testing.T) {
	m := realMesh(t)
	m.expectedModel = "real-model-pin"
	if err := m.ConfirmLease(context.Background(), liveLease()); err == nil {
		t.Fatal("test engine satisfied production handshake")
	}
	if err := (&ProcessMesh{}).StopNative(context.Background(), "s", "r", 1); err == nil {
		t.Fatal("unbound native stop allowed")
	}
	if _, err := NewEngineProcessMesh(context.Background(), python(t), nil, nil, ""); err == nil {
		t.Fatal("missing model started")
	}
}
