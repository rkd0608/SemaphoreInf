package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

type fakeReplica struct {
	starts, recycles, closes int
	failure                  bool
}

func (r *fakeReplica) Start(context.Context) error { r.starts++; return nil }
func (r *fakeReplica) Recycle(context.Context) error {
	r.recycles++
	if r.failure {
		return errors.New("release unconfirmed")
	}
	return nil
}

func (r *fakeReplica) Restart(ctx context.Context) error { return r.Recycle(ctx) }
func (r *fakeReplica) Close(context.Context) error       { r.closes++; return nil }
func (r *fakeReplica) Ready() bool                       { return !r.failure }
func (r *fakeReplica) Endpoint() string                  { return "http://127.0.0.1:8765/echo" }

func TestControlRequiresAuthenticationAndSurfacesReleaseFailure(t *testing.T) {
	replica := &fakeReplica{}
	token := strings.Repeat("x", 32)
	handler := controlHandler(replica, token)
	for _, path := range []string{"/status", "/recycle"} {
		method := http.MethodGet
		if path == "/recycle" {
			method = http.MethodPost
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, path, nil))
		if response.Code != http.StatusUnauthorized || replica.recycles != 0 {
			t.Fatal("unauthenticated control accepted")
		}
	}
	for _, fail := range []bool{false, true} {
		replica.failure = fail
		request := httptest.NewRequest(http.MethodPost, "/recycle", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		want := http.StatusOK
		if fail {
			want = http.StatusConflict
		}
		if response.Code != want {
			t.Fatalf("got %d want %d", response.Code, want)
		}
	}
}

func TestServeReapsReplicaOnCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	replica := &fakeReplica{}
	if err := serve(ctx, replica, "127.0.0.1:0", strings.Repeat("x", 32)); err != nil {
		t.Fatal(err)
	}
	if replica.starts != 1 || replica.closes != 1 {
		t.Fatalf("start/close %+v", replica)
	}
}

func TestControlRefusesUnsafeConfigurationBeforeStarting(t *testing.T) {
	for _, config := range []struct{ address, token string }{{"0.0.0.0:8097", strings.Repeat("x", 32)}, {"127.0.0.1:8097", "short"}} {
		replica := &fakeReplica{}
		if err := serve(context.Background(), replica, config.address, config.token); err == nil || replica.starts != 0 {
			t.Fatal("unsafe configuration started")
		}
	}
}

func TestGatewayCompositionOnCPU(t *testing.T) {
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	reservePort := func() int {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := listener.Addr().(*net.TCPAddr).Port
		_ = listener.Close()
		return port
	}
	spec.Scaling.MaxReplicas = 1
	appPort, controlPort, sessionPort := reservePort(), reservePort(), reservePort()
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Fatal(err)
	}
	spec.Command[0] = python
	spec.Port = appPort
	spec.Env = []string{"PORT=" + strconv.Itoa(appPort)}
	replica, err := agent.NewAppReplica(spec, agent.AppReplicaOptions{HostPort: appPort, DevCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	controlToken, sessionToken := strings.Repeat("c", 32), strings.Repeat("s", 32)
	controlAddress, sessionAddress := "127.0.0.1:"+strconv.Itoa(controlPort), "127.0.0.1:"+strconv.Itoa(sessionPort)
	usagePath := filepath.Join(t.TempDir(), "usage.jsonl")
	done := make(chan error, 1)
	go func() {
		done <- serveGateway(ctx, nil, spec, controlAddress, sessionAddress, "tenant", controlToken, sessionToken, usagePath, gatewayPoolOptions{Factory: func(context.Context, int) (appcontrol.ManagedReplica, error) { return replica, nil }})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(10 * time.Second):
			t.Error("gateway did not shut down")
		}
	})
	request := func(method, path, token string) (int, []byte, error) {
		r, _ := http.NewRequest(method, "http://"+controlAddress+path, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		client := http.Client{Timeout: time.Second}
		response, err := client.Do(r)
		if err != nil {
			return 0, nil, err
		}
		defer func() { _ = response.Body.Close() }()
		body, err := io.ReadAll(response.Body)
		return response.StatusCode, body, err
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		code, _, err := request(http.MethodGet, "/status", controlToken)
		if err == nil && code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("gateway failed to become ready")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code, _, err := request(http.MethodGet, "/usage", sessionToken); err != nil || code != 401 {
		t.Fatalf("session token reached operator usage: %d %v", code, err)
	}
	dialCtx, dialCancel := context.WithTimeout(ctx, 2*time.Second)
	defer dialCancel()
	conn, _, err := websocket.Dial(dialCtx, "ws://"+sessionAddress+"/v1/apps/echo/sessions", &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": []string{"Bearer " + sessionToken}}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.CloseNow() }()
	if code, _, err := request(http.MethodPost, "/recycle", controlToken); err != nil || code != 409 {
		t.Fatalf("management interrupted active traffic: %d %v", code, err)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte("through the composed gateway")); err != nil {
		t.Fatal(err)
	}
	if _, data, err := conn.Read(ctx); err != nil || string(data) != "through the composed gateway" {
		t.Fatalf("gateway echo: %s %v", data, err)
	}
	_ = conn.Close(websocket.StatusNormalClosure, "done")
	deadline = time.Now().Add(5 * time.Second)
	for {
		code, data, err := request(http.MethodGet, "/usage", controlToken)
		if err == nil && code == 200 && bytes.Contains(data, []byte(`"sessions":1`)) && bytes.Contains(data, []byte(`"held_sessions":0`)) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("missing metering: %s %v", data, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
}

func TestPoolFactoryRequiresDistinctPreallocatedResources(t *testing.T) {
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.GPU = appspec.GPU{Type: "allocated-device", Count: 2}
	if _, err := replicaFactory(spec, 65535, []string{"0", "1", "2", "3"}, agent.AppReplicaOptions{}); err == nil {
		t.Fatal("out-of-range port pool accepted")
	}
	for _, ids := range [][]string{{"0", "1"}, {"0", "1", "1", "2"}, {"0", "1", "2", "bad\x00id"}} {
		if _, err := replicaFactory(spec, 8765, ids, agent.AppReplicaOptions{}); err == nil {
			t.Fatalf("invalid pool allocation accepted: %q", ids)
		}
	}
	factory, err := replicaFactory(spec, 8765, []string{"0", "1", "2", "3"}, agent.AppReplicaOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		r, err := factory(context.Background(), i)
		if err != nil {
			t.Fatal(err)
		}
		want := "http://127.0.0.1:" + strconv.Itoa(8765+i) + "/echo"
		if r.Endpoint() != want {
			t.Fatalf("allocation port: %s", r.Endpoint())
		}
	}
	if _, err := factory(context.Background(), 2); err == nil {
		t.Fatal("factory exceeded pool bound")
	}
}
