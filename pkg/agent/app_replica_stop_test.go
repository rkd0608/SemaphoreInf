package agent

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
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

// pid1App reports its own PID on the health path and exits on SIGTERM, as an image that runs
// its own init system must be able to.
const pid1App = `import os, signal
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
signal.signal(signal.SIGTERM, lambda *_: os._exit(0))
class H(BaseHTTPRequestHandler):
    def log_message(self, *_): pass
    def do_GET(self):
        body = str(os.getpid()).encode()
        self.send_response(200); self.send_header("Content-Length", str(len(body))); self.end_headers()
        self.wfile.write(body)
ThreadingHTTPServer(("0.0.0.0", int(os.environ.get("PORT", "8765"))), H).serve_forever()
`

// A spec that opts out of the platform init process runs its app as PID 1, and an app that
// handles SIGTERM still recycles well inside the stop grace. Without the opt-out the same app
// is not PID 1.
func TestAppReplicaDockerPID1OptOut(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for actual CPU container lifecycle")
	}
	for _, pid1 := range []bool{false, true} {
		t.Run(fmt.Sprintf("pid1=%t", pid1), func(t *testing.T) {
			spec := echoSpec(t)
			spec.Command = []string{"python", "-u", "-c", pid1App}
			if pid1 {
				spec.Process = &appspec.Process{PID1: true}
			}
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
			out, err := exec.CommandContext(ctx, "docker", "inspect", "--format", "{{.HostConfig.Init}}", replica.container).Output()
			// Docker reports <nil> when no init flag was passed at all.
			if init := strings.TrimSpace(string(out)); err != nil || (init == "true") == pid1 {
				t.Fatalf("init process for pid1=%t: %q %v", pid1, out, err)
			}
			if got := appPID(t, replica); (got == "1") != pid1 {
				t.Fatalf("app PID %s with pid1=%t", got, pid1)
			}
			began := time.Now()
			if err := replica.Recycle(ctx); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(began); took >= appStopGrace {
				t.Fatalf("recycle took %s: the SIGTERM handler did not run", took)
			}
			if got := appPID(t, replica); (got == "1") != pid1 {
				t.Fatalf("replacement app PID %s with pid1=%t", got, pid1)
			}
		})
	}
}

func appPID(t *testing.T, replica *AppReplica) string {
	t.Helper()
	endpoint, err := url.Parse(replica.Endpoint())
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get("http://" + endpoint.Host + "/health")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(body))
}
