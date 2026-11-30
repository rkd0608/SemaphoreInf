package appapi

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// compiledWorker is one compiled `sema-app prepared-worker --enroll-stdio` process with a
// private artifact store and its own loopback replica and ingress ports.
type compiledWorker struct {
	t                 *testing.T
	ctx               context.Context
	binary, api       string
	allocation        string
	dir               string
	port, ingressPort int
	cmd               *exec.Cmd
	stderr            *lockedBuffer
	stdin             io.WriteCloser
	stdout            *bufio.Reader
	done              chan struct{}
	exitErr           error
	rest              chan []byte
}

// freeLoopbackPort reserves and releases one loopback port for a process to bind next.
func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := probe.Addr().(*net.TCPAddr).Port
	_ = probe.Close()
	return port
}

// startCompiledWorker starts the trusted guest bootstrap against a numeric-loopback API. It
// writes one relay request line on stdout and waits for the relayed challenge on stdin.
func startCompiledWorker(t *testing.T, ctx context.Context, binary, apiURL, allocation, providerRef string, workerArgs ...string) *compiledWorker {
	t.Helper()
	w := &compiledWorker{
		t: t, ctx: ctx, binary: binary, api: apiURL, allocation: allocation,
		dir: filepath.Join(t.TempDir(), "worker-store"), port: freeLoopbackPort(t), ingressPort: freeLoopbackPort(t),
		stderr: &lockedBuffer{}, done: make(chan struct{}), rest: make(chan []byte, 1),
	}
	if err := os.Mkdir(w.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	args := []string{"prepared-worker", "--allocation", allocation, "--artifact-root", w.dir,
		"--base-port", strconv.Itoa(w.port), "--ingress-port", strconv.Itoa(w.ingressPort), "--ttl", "5s",
		"--enroll-stdio", "--identity", "local-test", "--provider-ref", providerRef}
	w.cmd = exec.CommandContext(ctx, binary, append(args, workerArgs...)...)
	registerCapacityWorker(t, allocation, 0)
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "SEMA_WORKER_ARTIFACT_TOKEN=") {
			w.cmd.Env = append(w.cmd.Env, kv)
		}
	}
	w.cmd.Env = append(w.cmd.Env, "SEMA_API_URL="+apiURL)
	w.cmd.Stderr = w.stderr
	var err error
	if w.stdin, err = w.cmd.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := w.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	w.stdout = bufio.NewReader(out)
	if err := w.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		w.exitErr = w.cmd.Wait()
		close(w.done)
	}()
	t.Cleanup(func() {
		if !w.exited() {
			_ = w.cmd.Process.Kill()
			<-w.done
			t.Logf("worker %s killed during cleanup: %v", allocation, w.exitErr)
		}
		w.removeDockerResources()
	})
	registerCapacityWorker(t, allocation, w.cmd.Process.Pid)
	return w
}

// exited reports whether the worker process has ended.
func (w *compiledWorker) exited() bool {
	select {
	case <-w.done:
		return true
	default:
		return false
	}
}

// relayRequest reads the worker's one key line from stdout.
func (w *compiledWorker) relayRequest() []byte {
	w.t.Helper()
	line, err := w.stdout.ReadBytes('\n')
	if err != nil {
		w.t.Fatalf("worker relay request: %q %v\n%s", line, err, w.stderr.String())
	}
	return line
}

// relayCompiled carries a key line to the control plane through the compiled operator relay
// and returns the single challenge line it relays back.
func (w *compiledWorker) relayCompiled(line []byte) []byte {
	w.t.Helper()
	operator := exec.CommandContext(w.ctx, w.binary, "worker-relay", "--allocation", w.allocation)
	operator.Env = append(os.Environ(), "SEMA_API_URL="+w.api, "SEMA_APP_ADMIN_TOKEN="+admin)
	operator.Stdin = bytes.NewReader(line)
	var operatorErr bytes.Buffer
	operator.Stderr = &operatorErr
	relayed, err := operator.Output()
	if err != nil || strings.Count(string(relayed), "\n") != 1 {
		w.t.Fatalf("compiled worker relay: %v %s", err, operatorErr.String())
	}
	return relayed
}

// deliver hands the relayed challenge to the worker and closes its stdin. Anything the worker
// writes to stdout afterwards is collected for a final check.
func (w *compiledWorker) deliver(relayed []byte) {
	w.t.Helper()
	if _, err := w.stdin.Write(relayed); err != nil {
		w.t.Fatal(err)
	}
	_ = w.stdin.Close()
	go func() {
		extra, _ := io.ReadAll(w.stdout)
		w.rest <- extra
	}()
}

// enroll performs the whole operator relay for one started worker.
func (w *compiledWorker) enroll() {
	w.t.Helper()
	w.deliver(w.relayCompiled(w.relayRequest()))
}

// stop sends SIGTERM and requires a clean exit within the timeout.
func (w *compiledWorker) stop(timeout time.Duration) {
	w.t.Helper()
	if !w.exited() {
		if err := w.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			w.t.Fatal(err)
		}
	}
	w.requireExit(timeout)
}

// requireExit waits for the process to end and requires a zero exit status.
func (w *compiledWorker) requireExit(timeout time.Duration) {
	w.t.Helper()
	if err := w.waitExit(timeout); err != nil {
		w.t.Fatalf("worker %s exit: %v\n%s", w.allocation, err, w.stderr.String())
	}
}

// waitExit waits for the process to end and returns its exit error.
func (w *compiledWorker) waitExit(timeout time.Duration) error {
	w.t.Helper()
	select {
	case <-w.done:
		return w.exitErr
	case <-time.After(timeout):
		w.t.Fatalf("worker %s did not stop", w.allocation)
		return nil
	}
}

// requireQuietStdout checks the worker wrote nothing to stdout after its relay request.
func (w *compiledWorker) requireQuietStdout() {
	w.t.Helper()
	if extra := <-w.rest; len(bytes.TrimSpace(extra)) != 0 {
		w.t.Fatalf("worker wrote more than its relay request to stdout: %q", extra)
	}
}

// label is the Docker filter for every container, volume and network of this allocation.
func (w *compiledWorker) label() string { return "label=semaphore.agent=" + w.allocation }

// containers lists this allocation's containers; extra filters narrow the list.
func (w *compiledWorker) containers(filters ...string) []string {
	w.t.Helper()
	return dockerIDs(w.t, w.ctx, "ps", append([]string{"-aq", "--filter", w.label()}, prefixFilters(filters)...)...)
}

// appContainers lists app containers; each also has a runtime secret helper.
func (w *compiledWorker) appContainers() []string { return w.containers("label=semaphore.replica") }

// requireNoDockerResources checks the allocation left no container, volume or network.
func (w *compiledWorker) requireNoDockerResources() {
	w.t.Helper()
	if left := w.containers(); len(left) != 0 {
		w.t.Fatalf("allocation %s left %d containers, including secret helpers", w.allocation, len(left))
	}
	if left := dockerIDs(w.t, w.ctx, "volume", "ls", "-q", "--filter", w.label()); len(left) != 0 {
		w.t.Fatalf("allocation %s left runtime secret volumes: %v", w.allocation, left)
	}
	if left := dockerIDs(w.t, w.ctx, "network", "ls", "-q", "--filter", w.label()); len(left) != 0 {
		w.t.Fatalf("allocation %s left internal networks: %v", w.allocation, left)
	}
}

// removeDockerResources is cleanup only; it never counts as the worker's confirmed stop.
func (w *compiledWorker) removeDockerResources() {
	ctx := context.WithoutCancel(w.ctx)
	run := func(args ...string) []string {
		out, err := exec.CommandContext(ctx, "docker", args...).Output()
		if err != nil {
			return nil
		}
		return strings.Fields(string(out))
	}
	for _, id := range run("ps", "-aq", "--filter", w.label()) {
		_ = exec.CommandContext(ctx, "docker", "rm", "-f", id).Run()
	}
	for _, id := range run("volume", "ls", "-q", "--filter", w.label()) {
		_ = exec.CommandContext(ctx, "docker", "volume", "rm", "-f", id).Run()
	}
	for _, id := range run("network", "ls", "-q", "--filter", w.label()) {
		_ = exec.CommandContext(ctx, "docker", "network", "rm", id).Run()
	}
}

func prefixFilters(filters []string) []string {
	var out []string
	for _, f := range filters {
		out = append(out, "--filter", f)
	}
	return out
}

func dockerIDs(t *testing.T, ctx context.Context, command string, args ...string) []string {
	t.Helper()
	out, err := exec.CommandContext(context.WithoutCancel(ctx), "docker", append([]string{command}, args...)...).Output()
	if err != nil {
		t.Fatalf("docker %s: %v", command, err)
	}
	return strings.Fields(string(out))
}

// testGateway is one durable gateway with a worker-ingress credential and its proxy.
type testGateway struct {
	authority *appdir.Gateway
	addr      string
	close     func()
}

// startTestGateway runs a gateway that probes worker ingress and admits granted sessions.
func startTestGateway(t *testing.T, parent context.Context, store *appdir.Store, credential *ingress.GatewayClient, id string) *testGateway {
	t.Helper()
	ctx, cancel := context.WithCancel(parent)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{
		Store: store, ID: id, Address: listener.Addr().String(), TTL: 10 * time.Second,
		Tick: 100 * time.Millisecond, QueueTimeout: 2 * time.Second, SessionGrants: true, Ingress: credential,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: authority, Authenticator: authority, GrantAuthority: authority, Ingress: credential,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- authority.Run(ctx) }()
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	closed := false
	closeGateway := func() {
		if closed {
			return
		}
		closed = true
		cleanup, done := context.WithTimeout(context.WithoutCancel(parent), 30*time.Second)
		defer done()
		_ = server.Shutdown(cleanup)
		if err := proxy.Close(cleanup); err != nil {
			t.Errorf("close gateway proxy: %v", err)
		}
		cancel()
		if err := <-runDone; err != nil {
			t.Logf("gateway run ended: %v", err)
		}
		if err := authority.Leave(cleanup); err != nil {
			t.Errorf("leave gateway: %v", err)
		}
	}
	t.Cleanup(closeGateway)
	return &testGateway{authority: authority, addr: listener.Addr().String(), close: closeGateway}
}

// dialSession opens a granted WebSocket session through the gateway and returns its ID.
func (g *testGateway) dialSession(t *testing.T, ctx context.Context, app, grant string) (*websocket.Conn, string) {
	t.Helper()
	conn, res, err := websocket.Dial(ctx, "ws://"+g.addr+"/v1/apps/"+app+"/sessions",
		&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + grant}}})
	if err != nil {
		t.Fatalf("granted session through the gateway: %v", err)
	}
	return conn, res.Header.Get("X-Semaphore-Session-ID")
}

// requireEcho sends one binary message and requires the same bytes back.
func requireEcho(t *testing.T, ctx context.Context, conn *websocket.Conn, message string) {
	t.Helper()
	call, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := conn.Write(call, websocket.MessageBinary, []byte(message)); err != nil {
		t.Fatalf("session write %q: %v", message, err)
	}
	if kind, data, err := conn.Read(call); err != nil || kind != websocket.MessageBinary || string(data) != message {
		t.Fatalf("gateway echo of %q: %v %q %v", message, kind, data, err)
	}
}
