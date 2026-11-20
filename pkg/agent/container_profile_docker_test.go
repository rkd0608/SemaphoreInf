package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// startProfiledEcho runs the echo app on real Docker with limits and the given process section.
func startProfiledEcho(t *testing.T, process *appspec.Process, limits ContainerLimits) (*AppReplica, context.Context) {
	t.Helper()
	spec := echoSpec(t)
	spec.Process = process
	replica, err := NewAppReplica(spec, AppReplicaOptions{
		HostPort: freePort(t), Limits: limits,
		Labels: map[string]string{"semaphore.verification": "core02c-profile"},
	})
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
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	if err := replica.Start(ctx); err != nil || !replica.Ready() {
		t.Fatalf("profiled echo did not start: %v", err)
	}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(replica.Endpoint(), "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	if err := ws.Write(ctx, websocket.MessageText, []byte("profiled")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := ws.Read(ctx); err != nil || string(data) != "profiled" {
		t.Fatalf("profiled echo: %q %v", data, err)
	}
	return replica, ctx
}

func dockerExec(ctx context.Context, container string, argv ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", append([]string{"exec", container}, argv...)...).CombinedOutput()
	return string(out), err
}

// CORE-02c on real Docker: the default profile keeps the image's own user and a writable
// root, with escalation blocked, the riskier capabilities dropped and every limit in force;
// the strict profile runs non-root on a read-only root with only /tmp writable.
func TestAppReplicaDockerContainerProfile(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for the real container profile")
	}
	limits := ContainerLimits{CPUs: 0.5, MemoryMB: 256, PIDs: 128, ShmMB: 32, ScratchMB: 16}
	replica, ctx := startProfiledEcho(t, nil, limits)
	inspected, err := replica.inspectContainerProfile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyContainerProfile(inspected, replica.spec, limits, map[string]bool{}); err != nil {
		t.Fatalf("running container: %v", err)
	}
	if inspected.HostConfig.ReadonlyRootfs || inspected.Config.User != "" {
		t.Fatalf("default profile changed the image's user or root: %+v", inspected.Config)
	}
	if out, err := dockerExec(ctx, replica.container, "python", "-c", "open('/written-by-app','w').write('ok')"); err != nil {
		t.Fatalf("default profile refused a root write: %v %s", err, out)
	}
	// NET_RAW is gone: a raw socket is refused even to the image's root user.
	if out, err := dockerExec(ctx, replica.container, "python", "-c",
		"import socket; socket.socket(socket.AF_INET, socket.SOCK_RAW, socket.IPPROTO_ICMP)"); err == nil {
		t.Fatalf("a raw socket opened without NET_RAW: %s", out)
	}

	strictReplica, strictCtx := startProfiledEcho(t, &appspec.Process{Strict: true}, limits)
	strict, err := strictReplica.inspectContainerProfile(strictCtx)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyContainerProfile(strict, strictReplica.spec, limits, map[string]bool{}); err != nil {
		t.Fatalf("strict container: %v", err)
	}
	if out, err := dockerExec(strictCtx, strictReplica.container, "id", "-u"); err != nil || strings.TrimSpace(out) != "65532" {
		t.Fatalf("strict user: %q %v", out, err)
	}
	if out, err := dockerExec(strictCtx, strictReplica.container, "python", "-c", "open('/etc/written','w')"); err == nil {
		t.Fatalf("strict root accepted a write: %s", out)
	}
	if out, err := dockerExec(strictCtx, strictReplica.container, "python", "-c", "open('/tmp/scratch','w').write('ok')"); err != nil {
		t.Fatalf("strict /tmp scratch refused a write: %v %s", err, out)
	}
	// The scratch is bounded: writing past it fails.
	if out, err := dockerExec(strictCtx, strictReplica.container, "python", "-c",
		"open('/tmp/fill','wb').write(b'0'*(32<<20))"); err == nil {
		t.Fatalf("strict /tmp scratch exceeded its 16 MiB bound: %s", out)
	}
}

// The agent refuses to start a container the runtime created outside its profile: here a
// wrapper around the real docker binary makes every create privileged.
func TestAppReplicaDockerRefusesAContainerOutsideItsProfile(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for the real container profile")
	}
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal(err)
	}
	wrapper := t.TempDir() + "/docker"
	script := "#!/bin/sh\nif [ \"$1\" = create ]; then shift; exec '" + docker + "' create --privileged \"$@\"; fi\nexec '" + docker + "' \"$@\"\n"
	if err := os.WriteFile(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	replica, err := NewAppReplica(echoSpec(t), AppReplicaOptions{
		HostPort: freePort(t), Docker: wrapper,
		Labels: map[string]string{"semaphore.verification": "core02c-profile"},
	})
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
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	if err := replica.Start(ctx); err == nil || !strings.Contains(err.Error(), "container profile violated: privileged") {
		t.Fatalf("a privileged container was started: %v", err)
	}
	if replica.Ready() {
		t.Fatal("the refused replica reports ready")
	}
}
