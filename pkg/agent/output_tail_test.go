package agent

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appsecret"
)

// A replica that crashes during start keeps its own last output for the startup failure
// report, even though no container log can be read.
func TestCrashedStartKeepsProcessOutput(t *testing.T) {
	spec := echoSpec(t)
	port := freePort(t)
	spec.Port = port
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	spec.Command = []string{python, "-c", `import sys
print("loading model")
sys.stdout.flush()
print("RuntimeError: The NVIDIA driver on your system is too old (found version 12080)", file=sys.stderr)
sys.exit(1)`}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: port, DevCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = replica.Close(context.Background()) })
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := replica.Start(ctx); !errors.Is(err, appcontrol.ErrStartupProcessExited) {
		t.Fatalf("start: %v", err)
	}
	tail, err := replica.Logs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(tail, "loading model") || !strings.Contains(tail, "driver on your system is too old") {
		t.Fatalf("crash output lost: %q", tail)
	}
}

// Live logs read during a long start return the kept output instead of "busy".
func TestLogsWhileStartingReturnKeptOutput(t *testing.T) {
	r := &AppReplica{output: newOutputTail(16)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, err := r.Logs(context.Background()); err == nil || !strings.Contains(err.Error(), "busy") {
		t.Fatalf("empty output while busy: %v", err)
	}
	_, _ = r.output.Write([]byte("0123456789abcdefXYZ"))
	tail, err := r.Logs(context.Background())
	if err != nil || tail != "3456789abcdefXYZ" {
		t.Fatalf("kept output %q %v", tail, err)
	}
}

// Secret-bearing replicas never capture output (ADR-067).
func TestSecretReplicaKeepsNoOutput(t *testing.T) {
	r := &AppReplica{opts: AppReplicaOptions{LoadSecrets: func(context.Context) ([]appsecret.RuntimeSecret, error) { return nil, nil }}}
	if _, err := r.Logs(context.Background()); err == nil {
		t.Fatal("secret-bearing replica returned output")
	}
}

// Output of a container that is still starting is followed while the start holds the replica.
func TestFollowOutputDuringStart(t *testing.T) {
	docker := t.TempDir() + "/docker"
	script := "#!/bin/sh\n[ \"$1\" = logs ] || exit 1\necho '2026-12-16T00:00:00.000000000Z INFO loading weights'\n"
	if err := os.WriteFile(docker, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	r := &AppReplica{opts: AppReplicaOptions{Docker: docker}}
	r.mu.Lock()
	defer r.mu.Unlock()
	if err := r.FollowOutput(t.Context(), time.Time{}, func(string, OutputLine) {}); err == nil {
		t.Fatal("followed before any container existed")
	}
	id := strings.Repeat("a", 64)
	r.started.Store(&id)
	var got []string
	if err := r.FollowOutput(t.Context(), time.Time{}, func(inc string, l OutputLine) { got = append(got, inc+" "+l.Text) }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != id+" INFO loading weights" {
		t.Fatalf("followed %q", got)
	}
}

// A recycled or recreated container starts with an empty tail: an earlier session's output is
// never reported as the current container's.
func TestOutputTailResetForgetsEarlierContainer(t *testing.T) {
	tail := newOutputTail(16)
	_, _ = tail.Write([]byte("previous session"))
	tail.Reset()
	if got := tail.String(); got != "" {
		t.Fatalf("kept %q after reset", got)
	}
	_, _ = tail.Write([]byte("0123456789abcdefXYZ"))
	if got := tail.String(); got != "3456789abcdefXYZ" {
		t.Fatalf("bounded tail %q", got)
	}
	var none *outputTail
	none.Reset()
}
