package appapi

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

type faultGatewayConfig struct {
	DSN, LinkAddress, WorkerIdentity string
	CA, Cert, Key                    []byte
}

// TestWorkerFaultGatewayProcess is an isolated gateway, using the same directory,
// proxy and ingress libraries as the orderly fixture. SIGKILL bypasses every
// cleanup defer and Leave call. Fixture credentials travel only over stdin.
func TestWorkerFaultGatewayProcess(t *testing.T) {
	if os.Getenv("SEMA_FAULT_GATEWAY_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	ctx := context.Background()
	decoder := json.NewDecoder(os.Stdin)
	var cfg faultGatewayConfig
	if err := decoder.Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	// Parent death or cleanup closes stdin; never leave an unowned gateway alive.
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(2)
	}()
	store, err := appdir.Open(ctx, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	credential, err := ingress.NewGatewayClient(cfg.CA, cfg.Cert, cfg.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer credential.Close()
	if cfg.LinkAddress != "" {
		cert, err := tls.X509KeyPair(cfg.Cert, cfg.Key)
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(cfg.CA) {
			t.Fatal("invalid fixture CA")
		}
		links, err := workerlink.NewGateway(workerlink.GatewayConfig{Certificate: cert, Roots: roots,
			Live: func(ctx context.Context, identity string) error {
				allocation, epoch, ok := ingress.ParseWorkerIdentity(identity)
				if !ok {
					return errors.New("invalid worker identity")
				}
				return store.PreparedWorkerEpochLive(ctx, allocation, epoch)
			}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = links.Close() }()
		listener, err := net.Listen("tcp", cfg.LinkAddress)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = listener.Close() }()
		go func() { _ = links.Serve(listener) }()
		credential.UseLinks(links.Dial)
		deadline := time.Now().Add(30 * time.Second)
		for !links.Has(cfg.WorkerIdentity) {
			if time.Now().After(deadline) {
				t.Fatal("worker did not connect to subprocess gateway")
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: fleetGatewayID,
		Address: listener.Addr().String(), TTL: 10 * time.Second, Tick: 100 * time.Millisecond,
		QueueTimeout: 10 * time.Second, SessionGrants: true, Ingress: credential})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{
		Authority: authority, Authenticator: authority, GrantAuthority: authority, Ingress: credential})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = authority.Run(ctx) }()
	server := &http.Server{Handler: proxy, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = server.Serve(listener) }()
	if err := json.NewEncoder(os.Stdout).Encode(map[string]string{"address": listener.Addr().String()}); err != nil {
		t.Fatal(err)
	}
	select {}
}

// The parent waits for the exact process and the wrapper independently checks
// its recorded PID, including failed rehearsals. No process discovery/kill by name.
func startFaultGatewayProcess(t *testing.T, ctx context.Context, cfg faultGatewayConfig, evidence string) (*testGateway, func(), int) {
	t.Helper()
	var ready struct{ Address string }
	kill, pid := startFaultProcess(t, ctx, "TestWorkerFaultGatewayProcess", "SEMA_FAULT_GATEWAY_CHILD", "gateway-resources.jsonl", evidence, cfg, &ready)
	if ready.Address == "" {
		t.Fatal("gateway subprocess has no address")
	}
	return &testGateway{addr: ready.Address, close: kill}, kill, pid
}

func startFaultProcess(t *testing.T, ctx context.Context, name, marker, records, evidence string, cfg, ready any) (func(), int) {
	t.Helper()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run=^"+name+"$")
	cmd.Env = append(os.Environ(), marker+"=1")
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	kill := func() {
		if stopped {
			return
		}
		stopped = true
		err := cmd.Process.Kill()
		_ = input.Close()
		waitErr := cmd.Wait()
		if cmd.ProcessState == nil {
			t.Errorf("fault subprocess wait returned no process state: %v", waitErr)
			return
		}
		status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus)
		if err != nil || waitErr == nil || !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
			t.Errorf("fault subprocess SIGKILL/wait: %v / %v", err, waitErr)
		}
	}
	t.Cleanup(kill)
	file, err := os.OpenFile(filepath.Join(evidence, records), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	err = json.NewEncoder(file).Encode(map[string]int{"pid": cmd.Process.Pid})
	_ = file.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(input).Encode(cfg); err != nil {
		t.Fatal(err)
	}
	if err := json.NewDecoder(output).Decode(ready); err != nil {
		t.Fatalf("fault subprocess readiness: %v", err)
	}
	return kill, cmd.Process.Pid
}
