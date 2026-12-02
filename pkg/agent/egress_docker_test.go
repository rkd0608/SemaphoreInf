package agent

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestAppReplicaDockerIsolatedDNSAndForwarding(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1")
	}
	r, err := NewAppReplica(echoSpec(t), AppReplicaOptions{HostPort: freePort(t), IsolateEgress: true, Labels: map[string]string{"semaphore.verification": "p28-private-dns"}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Errorf("close: %v", err)
		}
		for _, args := range [][]string{
			{"ps", "--all", "--quiet", "--filter", "label=semaphore.replica=" + r.name},
			{"ps", "--all", "--quiet", "--filter", "label=" + egressForwarderLabel + "=" + r.name},
			{"network", "ls", "--quiet", "--filter", "label=" + egressNetworkLabel + "=" + r.name},
		} {
			out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
			if err != nil || strings.TrimSpace(string(out)) != "" {
				t.Errorf("owned resource remains: %s %v", out, err)
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	if err := r.Start(ctx); err != nil {
		t.Fatal(err)
	}
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(r.Endpoint(), "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ws.CloseNow() }()
	if err := ws.Write(ctx, websocket.MessageText, []byte("isolated")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := ws.Read(ctx); err != nil || string(data) != "isolated" {
		t.Fatalf("forwarding: %q %v", data, err)
	}
	out, err := dockerExec(ctx, r.container, "python", "-I", "-c", `import socket
for host in ("example.com", "metadata.nebius.internal", "host.docker.internal"):
    try: socket.gethostbyname(host)
    except OSError: pass
    else: raise RuntimeError("DNS escaped: " + host)
for host, port in (("169.254.169.254",80),("169.254.169.2",53),("1.1.1.1",443)):
    try: socket.create_connection((host,port),timeout=.3).close()
    except OSError: pass
    else: raise RuntimeError("network escaped: " + host)
print("isolated")`)
	if err != nil || strings.TrimSpace(out) != "isolated" {
		t.Fatalf("egress: %s %v", out, err)
	}
}
