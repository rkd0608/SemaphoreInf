package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// An app that installs no SIGTERM handler must not cost the full stop grace on every recycle.
// As PID 1 it would ignore the signal and be killed only after the grace period; under an
// init process the default action applies and it exits at once.
func TestAppReplicaDockerRecycleDoesNotWaitOutTheStopGrace(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for actual CPU container lifecycle")
	}
	replica, err := NewAppReplica(echoSpec(t), AppReplicaOptions{HostPort: freePort(t)})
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
	out, err := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.HostConfig.Init}}", replica.container).Output()
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		t.Fatalf("app container has no init process: %q %v", out, err)
	}
	began := time.Now()
	if err := replica.Recycle(ctx); err != nil {
		t.Fatal(err)
	}
	took := time.Since(began)
	assertEcho(t, replica.Endpoint())
	if took >= appStopGrace {
		t.Fatalf("recycle took %s, at least the %s stop grace: the app was killed, not signalled", took, appStopGrace)
	}
	t.Logf("recycle took %s", took)
}
