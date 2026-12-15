package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// A real child app: health passes immediately, while a synchronous warm-up
// cannot finish until the parent opens the gate. Each replacement starts cold.
func TestWarmupChildApp(t *testing.T) {
	if os.Getenv("SEMA_WARMUP_CHILD") != "1" {
		return
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	mux.HandleFunc("/warmup", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			w.WriteHeader(405)
			return
		}
		if err := os.WriteFile(os.Getenv("SEMA_WARMUP_CALLED"), []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
			w.WriteHeader(500)
			return
		}
		for {
			if _, err := os.Stat(os.Getenv("SEMA_WARMUP_GATE")); err == nil {
				w.WriteHeader(204)
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Millisecond):
			}
		}
	})
	server := &http.Server{Addr: "127.0.0.1:" + os.Getenv("SEMA_WARMUP_PORT"), Handler: mux}
	if err := server.ListenAndServe(); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

func newWarmupChild(t *testing.T) (*AppReplica, string, string) {
	t.Helper()
	spec := echoSpec(t)
	port := freePort(t)
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gate, called := filepath.Join(dir, "gate"), filepath.Join(dir, "called")
	spec.Command = []string{exe, "-test.run=^TestWarmupChildApp$"}
	spec.Port = port
	spec.Health.StartupTimeoutS = 5
	spec.Warmup = &appspec.Warmup{Path: "/warmup", TimeoutS: 3}
	spec.Env = []string{"SEMA_WARMUP_CHILD=1", "SEMA_WARMUP_GATE=" + gate, "SEMA_WARMUP_CALLED=" + called, fmt.Sprintf("SEMA_WARMUP_PORT=%d", port)}
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: port, DevCommand: true})
	if err != nil {
		t.Fatal(err)
	}
	// A caller cannot mutate the already validated warmup policy.
	spec.Warmup.Path = "/mutated"
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := r.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	return r, gate, called
}
func awaitWarmupCall(t *testing.T, path string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(path); err == nil {
			return string(b)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("warmup not invoked")
	return ""
}
func TestAppWarmupBlocksReadyAndRunsForEachFreshProcess(t *testing.T) {
	r, gate, called := newWarmupChild(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	phases := make(chan appcontrol.StartupPhase, 16)
	started := make(chan error, 1)
	go func() {
		started <- r.StartObserved(ctx, func(_ context.Context, p appcontrol.StartupPhase) error { phases <- p; return nil })
	}()
	first := awaitWarmupCall(t, called)
	response, err := http.Get(strings.TrimSuffix(r.Endpoint(), r.spec.Path) + "/health")
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != 200 {
		t.Fatal("health not ready before warmup")
	}
	select {
	case err := <-started:
		t.Fatalf("start returned before warmup: %v", err)
	default:
	}
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if !r.Ready() {
		t.Fatal("completed warmup not ready")
	}
	found := false
	for len(phases) > 0 {
		if <-phases == appcontrol.StartupWarmup {
			found = true
		}
	}
	if !found {
		t.Fatal("warmup phase absent")
	}
	if err := os.Remove(gate); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(called); err != nil {
		t.Fatal(err)
	}
	go func() {
		started <- r.RestartObserved(ctx, func(_ context.Context, p appcontrol.StartupPhase) { phases <- p })
	}()
	second := awaitWarmupCall(t, called)
	if first == second {
		t.Fatal("restart reused old process")
	}
	select {
	case err := <-started:
		t.Fatalf("replacement ready before warmup: %v", err)
	default:
	}
	if err := os.WriteFile(gate, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	if !r.Ready() {
		t.Fatal("replacement not ready")
	}
}
func TestAppWarmupTimeoutStopsTheProcess(t *testing.T) {
	r, _, _ := newWarmupChild(t)
	r.spec.Warmup.TimeoutS = 1
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := r.Start(ctx)
	if !errors.Is(err, appcontrol.ErrStartupWarmupFailed) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout classification: %v", err)
	}
	if r.Ready() || r.supervisor.Running() {
		t.Fatal("failed warmup left a serving process")
	}
}
func TestWarmupRefusesRedirectsAndPrivateErrorBodies(t *testing.T) {
	var external atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { external.Add(1) }))
	defer other.Close()
	for _, status := range []int{202, 302, 422, 503} {
		t.Run(strconv.Itoa(status), func(t *testing.T) {
			r, _, _ := newWarmupChild(t)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.URL.Path == "/health" {
					w.WriteHeader(200)
					return
				}
				if req.Method != "POST" {
					t.Error("warmup must be POST")
				}
				w.Header().Set("Location", other.URL)
				w.WriteHeader(status)
				io.WriteString(w, "private engine detail")
			}))
			defer server.Close()
			// Exercise the real process supervisor with an independent HTTP refusal fixture.
			r.supervisor.Launch.HealthURL = server.URL + "/health"
			err := r.Start(context.Background())
			if !errors.Is(err, appcontrol.ErrStartupWarmupFailed) || strings.Contains(err.Error(), "private engine detail") {
				t.Fatalf("unsafe refusal: %v", err)
			}
			if r.Ready() || r.supervisor.Running() {
				t.Fatal("refusal left process ready")
			}
		})
	}
	if external.Load() != 0 {
		t.Fatal("warmup followed external redirect")
	}
}

func TestAppWarmupCancellationStopsTheProcess(t *testing.T) {
	r, _, called := newWarmupChild(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.Start(ctx) }()
	awaitWarmupCall(t, called)
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation: %v", err)
	}
	if r.Ready() || r.supervisor.Running() {
		t.Fatal("cancelled warmup left process serving")
	}
}
