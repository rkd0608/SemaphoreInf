package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// fakeWorker stands in for `sema-app prepared-worker --enroll-stdio`: it sends its key line,
// records the challenge it is handed, then serves until SIGTERM.
const fakeWorker = `#!/usr/bin/env python3
import json, signal, sys, time
args = sys.argv[1:]
allocation = args[args.index("--allocation") + 1]
root = args[args.index("--artifact-root") + 1]
open(root + "/args", "w").write(" ".join(args))
print(json.dumps({"allocation_id": allocation, "public_key": "A" * 43}), flush=True)
challenge = sys.stdin.readline()
open(root + "/challenge", "w").write(challenge)
signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))
while True:
    time.sleep(0.05)
`

func TestLocalWorkerProviderStartsEnrollsAndStopsWorkers(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "sema-app")
	if err := os.WriteFile(binary, []byte(fakeWorker), 0o700); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+strings.Repeat("a", 32) ||
			r.URL.Path != "/v1/worker-enrollment/alloc-1/challenge" {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		// The first attempt arrives before the allocation's provider reference is recorded.
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"ok":false,"error":"conflict"}`))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": appdir.WorkerChallenge{
			Allocation: "alloc-1", PublicKey: strings.Repeat("A", 43), Nonce: "wn_test", ProviderRef: "local-alloc-1",
		}})
	}))
	defer api.Close()
	p, err := newLocalWorkerProvider(localWorkerConfig{
		Binary: binary, APIURL: api.URL, AdminToken: strings.Repeat("a", 32),
		WorkDir: filepath.Join(dir, "workers"), Docker: "true", RelayRetry: 20 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, w := range p.workers {
			if !exited(w) {
				_ = w.cmd.Process.Kill()
				<-w.done
			}
		}
	})
	// Workers publish a UDP ICE port, so WebRTC apps can be placed on them.
	if !p.PreparedWorkerCapabilities().UDPIngress {
		t.Fatal("local workers do not declare UDP ingress, so WebRTC apps are never placed")
	}
	// A launch profile would require a verified private (non-loopback) route at enrollment.
	// Local workers stay unprofiled, so each advertises its own loopback ingress.
	if _, profiled := any(p).(appdir.ProfiledProvider); profiled {
		t.Fatal("local workers declare a launch profile, which loopback ingress cannot satisfy")
	}
	if _, err := p.Create(t.Context(), appdir.CreateRequest{AllocationID: "alloc-0"}); err == nil {
		t.Fatal("legacy create accepted")
	}
	if _, err := p.CreatePreparedRevision(t.Context(), appdir.CreateRequest{AllocationID: "alloc-1"}); err == nil {
		t.Fatal("a create without an exact prepared release was accepted")
	}
	req := appdir.CreateRequest{AllocationID: "alloc-1", Revision: "rev-1", ResolvedImage: &appspec.ResolvedImage{}}
	created, err := p.CreatePreparedRevision(t.Context(), req)
	if err != nil || created.Ref != "local-alloc-1" {
		t.Fatalf("create: %+v %v", created, err)
	}
	if _, err := p.CreatePreparedRevision(t.Context(), req); err == nil {
		t.Fatal("a second create for the same allocation was accepted")
	}
	challenge := filepath.Join(dir, "workers", "local-alloc-1", "store", "challenge")
	waitFor(t, func() bool { raw, _ := os.ReadFile(challenge); return strings.Contains(string(raw), "wn_test") })
	// Each worker gets its own UDP port for a WebRTC app's ICE, as an EC2 worker publishes one.
	raw, err := os.ReadFile(filepath.Join(dir, "workers", "local-alloc-1", "store", "args"))
	if err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(string(raw))
	at := slices.Index(fields, "--ice-udp-port")
	if at < 0 || at+1 >= len(fields) {
		t.Fatalf("worker started without an ICE UDP port: %s", raw)
	}
	if port, err := strconv.Atoi(fields[at+1]); err != nil || port < 1024 || port > 65535 {
		t.Fatalf("ICE UDP port %q", fields[at+1])
	}
	if calls.Load() < 2 {
		t.Fatalf("relay was not retried after the early refusal: %d calls", calls.Load())
	}
	if !running(t, p, "local-alloc-1") {
		t.Fatal("started worker is not listed as running")
	}
	if err := p.Terminate(t.Context(), "local-alloc-1"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !running(t, p, "local-alloc-1") })
	if err := p.Terminate(t.Context(), "local-unknown"); err != nil {
		t.Fatalf("terminating an unknown worker: %v", err)
	}
}

func running(t *testing.T, p *localWorkerProvider, ref string) bool {
	t.Helper()
	listed, err := p.List(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range listed {
		if r.Ref == ref {
			return r.Running
		}
	}
	return false
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatal("condition not reached in 10s")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A controller restart must not lose its workers: a cloud provider finds them by listing the
// cloud. The local provider records each worker on disk, so a new provider on the same
// directory lists and terminates workers an earlier one started (2026-11-18 fault run: the
// restarted controller saw none and started four more).
func TestLocalWorkerProviderRediscoversWorkersAfterRestart(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "sema-app")
	if err := os.WriteFile(binary, []byte(fakeWorker), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := localWorkerConfig{
		Binary: binary, APIURL: "http://127.0.0.1:9", AdminToken: strings.Repeat("a", 32),
		WorkDir: filepath.Join(dir, "workers"), Docker: "true", RelayRetry: 20 * time.Millisecond,
	}
	first, err := newLocalWorkerProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	req := appdir.CreateRequest{AllocationID: "alloc-r", Revision: "rev-1", ResolvedImage: &appspec.ResolvedImage{}}
	if _, err := first.CreatePreparedRevision(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Terminate(context.Background(), "local-alloc-r") })
	second, err := newLocalWorkerProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !running(t, second, "local-alloc-r") {
		t.Fatal("a restarted provider does not list the running worker")
	}
	if _, err := second.CreatePreparedRevision(t.Context(), req); err == nil {
		t.Fatal("a restarted provider started a second worker for the same allocation")
	}
	if err := second.Terminate(t.Context(), "local-alloc-r"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return !running(t, second, "local-alloc-r") })
}
