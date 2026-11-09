package agent

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func echoSpec(t *testing.T) appspec.Spec {
	t.Helper()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	source, err := os.ReadFile("../../apps/echo/server.py")
	if err != nil || string(source) != spec.Command[3] {
		t.Fatalf("echo source/spec drift: %v", err)
	}
	return spec
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func echoInstance(t *testing.T, endpoint string) string {
	t.Helper()
	client := http.Client{Timeout: time.Second}
	response, err := client.Get(strings.TrimSuffix(endpoint, "/echo") + "/instance")
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("instance: %s %v", data, err)
	}
	return string(data)
}

func assertEcho(t *testing.T, endpoint string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(endpoint, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	for _, kind := range []websocket.MessageType{websocket.MessageText, websocket.MessageBinary} {
		payload := []byte("opaque echo bytes")
		if kind == websocket.MessageBinary {
			payload = []byte{0, 255, 1, 2, 0, 129}
		}
		if err := conn.Write(ctx, kind, payload); err != nil {
			t.Fatal(err)
		}
		gotKind, got, err := conn.Read(ctx)
		if err != nil || gotKind != kind || !bytes.Equal(got, payload) {
			t.Fatalf("echo: %v %v %v", gotKind, got, err)
		}
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
}

func exerciseReplica(t *testing.T, dev bool, recycle string) {
	t.Helper()
	spec := echoSpec(t)
	port := freePort(t)
	spec.Recycle = recycle
	if dev {
		python, err := exec.LookPath("python3")
		if err != nil {
			t.Fatal(err)
		}
		spec.Command[0] = python
		spec.Port = port
		spec.Env = []string{"PORT=" + strconv.Itoa(port)}
	}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: port, DevCommand: dev})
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
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := replica.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if !replica.Ready() {
		t.Fatal("started replica not ready")
	}
	first := echoInstance(t, replica.Endpoint())
	assertEcho(t, replica.Endpoint())
	if err := replica.Start(ctx); err == nil {
		t.Fatal("duplicate start accepted")
	}
	if err := replica.Recycle(ctx); err != nil {
		t.Fatal(err)
	}
	second := echoInstance(t, replica.Endpoint())
	assertEcho(t, replica.Endpoint())
	if (first != second) != (recycle == "restart_after_session") {
		t.Fatalf("recycle policy %s: %s -> %s", recycle, first, second)
	}
	if err := replica.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if replica.Ready() {
		t.Fatal("closed replica ready")
	}
	client := http.Client{Timeout: time.Second}
	if resp, err := client.Get(replica.Endpoint()); err == nil {
		_ = resp.Body.Close()
		t.Fatal("echo still serving after close")
	}
	if err := replica.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err := replica.Start(ctx); err == nil {
		t.Fatal("closed replica restarted")
	}
	if err := replica.Recycle(ctx); err == nil {
		t.Fatal("closed replica recycled")
	}
	if !dev {
		out, err := exec.Command("docker", "ps", "--all", "--filter", "label=semaphore.replica="+replica.name, "--format", "{{.ID}}").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != "" {
			t.Fatalf("owned container leaked: %s %v", out, err)
		}
	}
}

func TestAppReplicaCPUCommandLifecycle(t *testing.T) {
	for _, policy := range []string{"restart_after_session", "reuse"} {
		t.Run(policy, func(t *testing.T) { exerciseReplica(t, true, policy) })
	}
}

func TestAppReplicaDockerLifecycle(t *testing.T) {
	if os.Getenv("SEMA_TEST_DOCKER") != "1" {
		t.Skip("set SEMA_TEST_DOCKER=1 for actual CPU container lifecycle")
	}
	exerciseReplica(t, false, "restart_after_session")
}

func TestAppReplicaRefusesUnsafeAllocations(t *testing.T) {
	spec := echoSpec(t)
	for _, opts := range []AppReplicaOptions{{HostPort: 0}, {HostPort: 8765, GPUs: []string{"0"}}, {HostPort: 1234, DevCommand: true}, {HostPort: 8765, BaselineToleranceMiB: -1}} {
		if _, err := NewAppReplica(spec, opts); err == nil {
			t.Fatalf("accepted %+v", opts)
		}
	}
	spec.GPU = appspec.GPU{Type: "customer-device", Count: 2}
	for _, opts := range []AppReplicaOptions{{HostPort: 8765, GPUs: []string{"0", "0"}}, {HostPort: 8765, GPUs: []string{"0", "1"}, DevCommand: true}, {HostPort: 8765, GPUs: []string{"0", "1,2"}}} {
		if _, err := NewAppReplica(spec, opts); err == nil {
			t.Fatalf("accepted %+v", opts)
		}
	}
}

func TestRuntimeStopRefusalHoldsReplica(t *testing.T) {
	spec := echoSpec(t)
	port := freePort(t)
	spec.Port = port
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	spec.Command[0] = python
	spec.Env = []string{"PORT=" + strconv.Itoa(port)}
	replica, err := NewAppReplica(spec, AppReplicaOptions{HostPort: port, DevCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		replica.supervisor.AfterStop = nil
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := replica.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := replica.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	replica.supervisor.AfterStop = func(context.Context) error { return errors.New("unconfirmed external runtime") }
	if err := replica.Recycle(context.Background()); err == nil || !strings.Contains(err.Error(), "unconfirmed") {
		t.Fatalf("runtime stop refusal lost: %v", err)
	}
	if replica.Ready() {
		t.Fatal("capacity returned on uncertain stop")
	}
	if replica.supervisor.cmd != nil || !replica.supervisor.pendingStop {
		t.Fatal("uncertain runtime stop retained a stale process identity")
	}
	if err := replica.supervisor.Start(context.Background()); err == nil {
		t.Fatal("uncertain runtime allowed a new start")
	}
	if err := replica.Close(context.Background()); err == nil {
		t.Fatal("uncertain close reported success")
	}
}
