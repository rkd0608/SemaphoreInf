package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestParseLocalWorkerFaults(t *testing.T) {
	got, err := parseLocalWorkerFaults("boot-delay=2s,list-lag=500ms,no-enroll")
	if err != nil || got != (localWorkerFaults{BootDelay: 2 * time.Second, ListLag: 500 * time.Millisecond, NoEnroll: true}) {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := parseLocalWorkerFaults(""); err != nil || got != (localWorkerFaults{}) {
		t.Fatalf("empty: %+v %v", got, err)
	}
	for _, bad := range []string{"boot-delay", "boot-delay=-1s", "explode", "list-lag=11m"} {
		if _, err := parseLocalWorkerFaults(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

// EC2 timing: a create returns before the worker exists, the listing lags behind it, and the
// instance boots for a while before its agent starts.
func TestLocalWorkerFaultsModelCloudTiming(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "sema-app")
	if err := os.WriteFile(binary, []byte(fakeWorker), 0o700); err != nil {
		t.Fatal(err)
	}
	p, err := newLocalWorkerProvider(localWorkerConfig{
		Binary: binary, APIURL: "http://127.0.0.1:9", WorkDir: filepath.Join(dir, "workers"), Docker: "true",
		Faults: localWorkerFaults{BootDelay: 600 * time.Millisecond, ListLag: 300 * time.Millisecond, NoEnroll: true},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, ref := range []string{"local-alloc-t", "local-alloc-c"} {
			_ = p.Terminate(t.Context(), ref)
		}
	})
	req := appdir.CreateRequest{AllocationID: "alloc-t", Revision: "rev-1", ResolvedImage: &appspec.ResolvedImage{}}
	if _, err := p.CreatePreparedRevision(t.Context(), req); err != nil {
		t.Fatal(err)
	}
	if listed(t, p, "local-alloc-t") != nil {
		t.Fatal("listed inside the listing lag")
	}
	// Direct inspection is not subject to the lag, as on EC2: the controller relies on it to
	// tell a lagging listing from a lost worker.
	var inspector appdir.Inspector = p
	found, ok, err := inspector.InspectRef(t.Context(), "local-alloc-t")
	if err != nil || !ok || !found.Running || found.Phase != appdir.PhasePending {
		t.Fatalf("inspection inside the lag: %+v %v %v", found, ok, err)
	}
	byAllocation, err := inspector.InspectAllocation(t.Context(), "cluster", "alloc-t")
	if err != nil || len(byAllocation) != 1 || byAllocation[0].Ref != "local-alloc-t" {
		t.Fatalf("inspection by allocation: %+v %v", byAllocation, err)
	}
	if _, ok, err := inspector.InspectRef(t.Context(), "local-unknown"); ok || err != nil {
		t.Fatalf("an unknown worker was found: %v %v", ok, err)
	}
	time.Sleep(400 * time.Millisecond)
	booting := listed(t, p, "local-alloc-t")
	if booting == nil || !booting.Running || booting.Phase != appdir.PhasePending {
		t.Fatalf("a booting worker is not listed as pending: %+v", booting)
	}
	pid := filepath.Join(dir, "workers", "local-alloc-t", "pid")
	if _, err := os.Stat(pid); err == nil {
		t.Fatal("the worker process started before its boot delay")
	}
	waitFor(t, func() bool { _, err := os.Stat(pid); return err == nil })
	// No enrollment: the worker claims as a resource it is not, so the API refuses every claim,
	// as it refuses a machine whose identity does not match its allocation.
	argsFile := filepath.Join(dir, "workers", "local-alloc-t", "store", "args")
	waitFor(t, func() bool { _, err := os.Stat(argsFile); return err == nil })
	if raw, _ := os.ReadFile(argsFile); !strings.Contains(string(raw), "--provider-ref unverified-local-alloc-t") {
		t.Fatalf("a no-enroll worker claims its real identity: %s", raw)
	}
	if !running(t, p, "local-alloc-t") {
		t.Fatal("a no-enroll worker exited instead of waiting")
	}
	// A worker terminated while booting never starts.
	cancelled := appdir.CreateRequest{AllocationID: "alloc-c", Revision: "rev-1", ResolvedImage: &appspec.ResolvedImage{}}
	if _, err := p.CreatePreparedRevision(t.Context(), cancelled); err != nil {
		t.Fatal(err)
	}
	if err := p.Terminate(t.Context(), "local-alloc-c"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(900 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "workers", "local-alloc-c", "pid")); err == nil {
		t.Fatal("a worker terminated while booting started anyway")
	}
	if r := listed(t, p, "local-alloc-c"); r != nil && r.Running {
		t.Fatalf("a cancelled boot is still listed running: %+v", r)
	}
}

func listed(t *testing.T, p *localWorkerProvider, ref string) *appdir.ProviderResource {
	t.Helper()
	all, err := p.List(t.Context(), "cluster")
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		if all[i].Ref == ref {
			return &all[i]
		}
	}
	return nil
}
