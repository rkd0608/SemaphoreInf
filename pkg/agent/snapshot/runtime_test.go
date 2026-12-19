package snapshot

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
)

func TestRuncArgv(t *testing.T) {
	r := Runc{Root: "/run/semafore-snapshot/runc", Runner: newFakeRunner()}
	got := strings.Join(r.CheckpointArgs("src", CheckpointOpts{ImageDir: "/s/criu", WorkDir: "/w"}), " ")
	want := "--root /run/semafore-snapshot/runc checkpoint --image-path /s/criu --work-path /w --file-locks src"
	if got != want {
		t.Errorf("checkpoint argv\n got %s\nwant %s", got, want)
	}
	got = strings.Join(r.CheckpointArgs("src", CheckpointOpts{ImageDir: "i", WorkDir: "w", LeaveRunning: true, TCPEstablished: true}), " ")
	if !strings.Contains(got, "--leave-running --tcp-established src") {
		t.Errorf("checkpoint options missing: %s", got)
	}
	got = strings.Join(r.RestoreArgs("r1", RestoreOpts{ImageDir: "/s/criu", WorkDir: "/w", Bundle: "/b", PidFile: "/w/pid"}), " ")
	want = "--root /run/semafore-snapshot/runc restore --detach --image-path /s/criu --work-path /w --bundle /b --file-locks --pid-file /w/pid r1"
	if got != want {
		t.Errorf("restore argv\n got %s\nwant %s", got, want)
	}
}

func TestRuncCalls(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner()
	f.outputs["runc ps"] = "[4321, 4400]\n"
	r := Runc{Root: "/r", Runner: f}
	pids, err := r.Pids(ctx, "c1")
	if err != nil || !slices.Equal(pids, []int{4321, 4400}) {
		t.Fatalf("pids %v %v", pids, err)
	}
	if err := r.Start(ctx, "c1", "/b", "/log", "/pid"); err != nil {
		t.Fatal(err)
	}
	if err := r.Delete(ctx, "c1"); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Exec(ctx, "c1", "cat", "/tmp/marker"); err != nil {
		t.Fatal(err)
	}
	calls := f.joined()
	for _, want := range []string{
		"runc --root /r ps --format json c1",
		"runc --root /r run --detach --bundle /b --pid-file /pid c1",
		"runc --root /r delete --force c1",
		"runc --root /r exec c1 cat /tmp/marker",
	} {
		if !slices.Contains(calls, want) {
			t.Errorf("missing call %q in %q", want, calls)
		}
	}
	for _, bad := range []string{"", "../x", "a b", "-flag"} {
		if err := r.Delete(ctx, bad); err == nil {
			t.Errorf("container id %q accepted", bad)
		}
	}
	if err := r.Checkpoint(ctx, "c1", CheckpointOpts{}); err == nil {
		t.Error("checkpoint without directories accepted")
	}
	if err := r.Restore(ctx, "c1", RestoreOpts{ImageDir: "i"}); err == nil {
		t.Error("restore without bundle accepted")
	}
	f.outputs["runc ps"] = "not json"
	if _, err := r.Pids(ctx, "c1"); err == nil {
		t.Error("bad ps output accepted")
	}
}

func TestCudaCheckpointArgv(t *testing.T) {
	ctx := context.Background()
	f := newFakeRunner()
	f.outputs["cuda-checkpoint --get-state"] = "checkpointed\n"
	c := CudaCheckpoint{Runner: f, LockTimeoutMs: 30000}
	for _, op := range []func(context.Context, int) error{c.Lock, c.Checkpoint, c.Restore, c.Unlock} {
		if err := op(ctx, 777); err != nil {
			t.Fatal(err)
		}
	}
	state, err := c.State(ctx, 777)
	if err != nil || state != "checkpointed" {
		t.Fatalf("state %q %v", state, err)
	}
	want := []string{
		"cuda-checkpoint --action lock --pid 777 --timeout 30000",
		"cuda-checkpoint --action checkpoint --pid 777",
		"cuda-checkpoint --action restore --pid 777",
		"cuda-checkpoint --action unlock --pid 777",
		"cuda-checkpoint --get-state --pid 777",
	}
	if got := f.joined(); !slices.Equal(got, want) {
		t.Errorf("calls\n got %q\nwant %q", got, want)
	}
	if err := c.Lock(ctx, 1); err == nil {
		t.Error("pid 1 accepted")
	}
	if _, err := c.State(ctx, 0); err == nil {
		t.Error("pid 0 accepted")
	}
}

func TestCRIUConfig(t *testing.T) {
	plugin, err := CRIUConfig(GPUModePlugin, "")
	if err != nil || strings.Contains(plugin, "libdir") || !strings.Contains(plugin, "tcp-close") {
		t.Errorf("plugin config %q %v", plugin, err)
	}
	manual, err := CRIUConfig(GPUModeManual, "/var/lib/semafore-snapshot/no-plugins")
	if err != nil || !strings.Contains(manual, "libdir /var/lib/semafore-snapshot/no-plugins") {
		t.Errorf("manual config %q %v", manual, err)
	}
	if _, err := CRIUConfig(GPUModeManual, ""); err == nil {
		t.Error("manual config without plugin directory accepted")
	}
	if _, err := CRIUConfig("other", ""); err == nil {
		t.Error("unknown mode accepted")
	}
}

func TestParseGPUFactsAndRead(t *testing.T) {
	out := "NVIDIA H100 80GB HBM3, 9.0, GPU-11111111-2222-3333-4444-555555555555, 595.112.13\n" +
		"NVIDIA H100 80GB HBM3, 9.0, GPU-66666666-2222-3333-4444-555555555555, 595.112.13\n"
	gpus, driver, err := ParseGPUFacts([]byte(out))
	if err != nil || len(gpus) != 2 || driver != "595.112.13" || gpus[1].ComputeCap != "9.0" {
		t.Fatalf("parse: %+v %q %v", gpus, driver, err)
	}
	for name, bad := range map[string]string{
		"empty":           "",
		"three fields":    "H100, 9.0, GPU-1",
		"no uuid":         "H100, 9.0, 0, 595.112.13",
		"mixed drivers":   out + "NVIDIA H100 80GB HBM3, 9.0, GPU-77777777-2222-3333-4444-555555555555, 575.57.08\n",
		"just whitespace": "\n \n",
	} {
		if _, _, err := ParseGPUFacts([]byte(bad)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	f := newFakeRunner()
	f.outputs["nvidia-smi --query-gpu=name,compute_cap,uuid,driver_version"] = out
	f.outputs["nvidia-smi"] = "| NVIDIA-SMI 595.112.13   Driver Version: 595.112.13   CUDA Version: 13.2 |"
	f.outputs["criu --version"] = "Version: 4.3.1\n"
	f.outputs["cuda-checkpoint --help"] = "CUDA checkpoint and restore utility.\nVersion 595.112.13. Copyright (C) 2026 NVIDIA\n"
	r := FactsReader{Runner: f, SMCounts: map[string]int{"GPU-66666666-2222-3333-4444-555555555555": 132}}
	facts, err := r.Read(context.Background(), []string{"GPU-66666666-2222-3333-4444-555555555555"})
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.GPUs) != 1 || facts.GPUs[0].SMCount != 132 || facts.CUDA != "13.2" || facts.CRIU != "4.3.1" || facts.CudaCheckpoint != "595.112.13" {
		t.Errorf("facts %+v", facts)
	}
	if _, err := r.Read(context.Background(), []string{"GPU-00000000-2222-3333-4444-555555555555"}); err == nil {
		t.Error("absent GPU accepted")
	}
	if _, err := r.Read(context.Background(), nil); err == nil {
		t.Error("no GPUs accepted")
	}
	f.outputs["nvidia-smi"] = "no cuda here"
	if _, err := r.Read(context.Background(), []string{"GPU-66666666-2222-3333-4444-555555555555"}); err == nil {
		t.Error("missing CUDA version accepted")
	}
}

func TestVLLMSleepHook(t *testing.T) {
	var mu sync.Mutex
	sleeping := false
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.Method+" "+r.URL.RequestURI())
		switch r.URL.Path {
		case "/sleep":
			if r.URL.Query().Get("level") != "1" {
				http.Error(w, "level", http.StatusBadRequest)
				return
			}
			sleeping = true
		case "/wake_up":
			sleeping = false
		case "/is_sleeping":
			if sleeping {
				_, _ = w.Write([]byte(`{"is_sleeping": true}`))
			} else {
				_, _ = w.Write([]byte(`{"is_sleeping": false}`))
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	h := VLLMSleep{BaseURL: srv.URL + "/"}
	ctx := context.Background()
	if err := h.Pause(ctx); err != nil {
		t.Fatal(err)
	}
	if err := h.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	want := []string{"POST /sleep?level=1", "GET /is_sleeping", "POST /wake_up", "GET /is_sleeping"}
	if !slices.Equal(seen, want) {
		t.Errorf("requests %q, want %q", seen, want)
	}
	if err := (VLLMSleep{BaseURL: "file:///etc"}).Pause(ctx); err == nil {
		t.Error("non-http base URL accepted")
	}
}

func TestVLLMSleepHookDetectsStuckState(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/is_sleeping" {
			_, _ = w.Write([]byte(`{"is_sleeping": false}`))
		}
	}))
	defer srv.Close()
	if err := (VLLMSleep{BaseURL: srv.URL}).Pause(context.Background()); err == nil {
		t.Error("an engine that did not sleep passed the pause hook")
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "dev mode off", http.StatusNotFound)
	}))
	defer srv2.Close()
	err := (VLLMSleep{BaseURL: srv2.URL}).Pause(context.Background())
	if err == nil || !strings.Contains(err.Error(), "404") {
		t.Errorf("missing sleep endpoint: %v", err)
	}
}

func TestHTTPHook(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.Path)
		if r.URL.Path == "/fail" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	h := HTTPHook{HookName: "semafore-engine", PauseURL: srv.URL + "/pause", ResumeURL: srv.URL + "/resume"}
	if err := h.Pause(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := h.Resume(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(paths, []string{"POST /pause", "POST /resume"}) {
		t.Errorf("paths %q", paths)
	}
	if err := (HTTPHook{PauseURL: srv.URL + "/fail"}).Pause(context.Background()); err == nil {
		t.Error("503 accepted")
	}
	if err := (HTTPHook{PauseURL: "ftp://x"}).Pause(context.Background()); err == nil {
		t.Error("ftp URL accepted")
	}
	if (HTTPHook{}).Name() != "http" || (NoHook{}).Name() != "none" {
		t.Error("hook names changed")
	}
	if err := errors.Join((NoHook{}).Pause(context.Background()), (NoHook{}).Resume(context.Background())); err != nil {
		t.Error(err)
	}
}
