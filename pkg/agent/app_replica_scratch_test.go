package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A recycle must not carry one session's files into the next: the replacement process starts
// from the image's filesystem, not the previous container's writable layer (CORE-05d).
func TestAppReplicaDockerRecycleStartsFromAFreshFilesystem(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for actual CPU container lifecycle")
	}
	spec := echoSpec(t)
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: freePort(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
		defer cancel()
		if err := replica.Close(ctx); err != nil {
			t.Errorf("cleanup: %v", err)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if err := replica.Start(ctx); err != nil {
		t.Fatal(err)
	}
	container := func() string {
		t.Helper()
		out, err := exec.CommandContext(ctx, "docker", "ps", "--all", "--no-trunc", "--filter", "label=semaphore.replica="+replica.name, "--format", "{{.ID}}").Output()
		ids := strings.Fields(string(out))
		if err != nil || len(ids) != 1 {
			t.Fatalf("expected one owned container: %q %v", out, err)
		}
		return ids[0]
	}
	first := container()
	// A session leaves files in scratch locations of the container filesystem.
	for _, path := range []string{"/tmp/previous-session", "/root/previous-session"} {
		if out, err := exec.CommandContext(ctx, "docker", "exec", first, "sh", "-c", "echo secret-from-session-1 > "+path).CombinedOutput(); err != nil {
			t.Fatalf("write %s: %s %v", path, out, err)
		}
	}
	if err := replica.Recycle(ctx); err != nil {
		t.Fatal(err)
	}
	assertEcho(t, replica.Endpoint())
	second := container()
	if second == first {
		t.Fatal("recycle restarted the previous container instead of replacing it")
	}
	out, err := exec.CommandContext(ctx, "docker", "exec", second, "sh", "-c", "cat /tmp/previous-session /root/previous-session 2>/dev/null; true").Output()
	if err != nil || strings.Contains(string(out), "secret-from-session-1") {
		t.Fatalf("the next session saw the previous session's files: %q %v", out, err)
	}
	// A forced restart replaces the container too, and Close removes the current one.
	if err := replica.Restart(ctx); err != nil {
		t.Fatal(err)
	}
	if third := container(); third == second {
		t.Fatal("forced restart kept the container")
	}
	if err := replica.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.CommandContext(ctx, "docker", "ps", "--all", "--filter", "label=semaphore.replica="+replica.name, "--format", "{{.ID}}").Output(); err != nil || strings.TrimSpace(string(out)) != "" {
		t.Fatalf("owned container leaked after close: %q %v", out, err)
	}
}
