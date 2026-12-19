package spike

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

func serveOn(t *testing.T, handler http.HandlerFunc) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: handler}}
	srv.Start()
	t.Cleanup(srv.Close)
	return ln.Addr().(*net.TCPAddr).Port
}

func bundleEnv(t *testing.T, h *Host, id string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(h.cfg.WorkRoot, "containers", id, "bundle", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var spec struct {
		Process struct {
			Env []string `json:"env"`
		} `json:"process"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		t.Fatal(err)
	}
	return spec.Process.Env
}

func tokenOf(env []string) string {
	for _, e := range env {
		if v, ok := strings.CutPrefix(e, snapshot.ControlTokenEnv+"="); ok {
			return v
		}
	}
	return ""
}

func TestFreshStartIssuesAPerContainerToken(t *testing.T) {
	ctx := context.Background()
	h, _ := newTestHost(t, fakeVLLM(t))
	h.cfg.SMCount = 132
	h.facts.SMCounts[testGPU] = 132
	if err := h.Setup(ctx); err != nil {
		t.Fatal(err)
	}
	identity := h.Identity()
	shared := string(h.layer.Spec)
	if strings.Contains(shared, snapshot.ControlTokenEnv) {
		t.Error("the shared spec (and the identity digest) carries a token")
	}
	if !strings.Contains(shared, "SNAPSHOT_CONTROL_DIR="+controlDirInContainer) || !strings.Contains(shared, `"destination": "`+controlDirInContainer+`"`) ||
		!strings.Contains(shared, "SEMAPHORE_SNAPSHOT_AUTOPARK=0") {
		t.Error("control directory not mounted and named")
	}
	if info, err := os.Stat(h.control); err != nil || !info.IsDir() {
		t.Fatalf("control directory %v", err)
	}
	var tokens []string
	for _, id := range []string{"fresh-a", "fresh-b"} {
		inst, err := h.FreshStart(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		tok := tokenOf(bundleEnv(t, h, id))
		if len(tok) != 43 || tok != h.token(id).Reveal() {
			t.Fatalf("%s token %d chars", id, len(tok))
		}
		tokens = append(tokens, tok)
		if err := h.Stop(ctx, inst); err != nil {
			t.Fatal(err)
		}
		if h.token(id) != "" {
			t.Errorf("%s token kept after stop", id)
		}
	}
	if tokens[0] == tokens[1] {
		t.Error("two containers share a token")
	}
	if h.Identity() != identity {
		t.Error("identity changed with the token")
	}
}

func TestWaitReadyUsesLivenessThenReadiness(t *testing.T) {
	cases := map[string]struct {
		live, health []int
		wantErr      error
	}{
		"live then ready":      {live: []int{200}, health: []int{503, 503, 200}},
		"no liveness route":    {live: []int{404}, health: []int{200}},
		"starting then live":   {live: []int{503, 200}, health: []int{200}},
		"failed while live":    {live: []int{500}, health: []int{200}, wantErr: errEngineFailed},
		"failed while waiting": {live: []int{200}, health: []int{503, 500}, wantErr: errEngineFailed},
		"never ready":          {live: []int{200}, health: []int{503}, wantErr: context.DeadlineExceeded},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			var mu sync.Mutex
			var order []string
			n := map[string]int{}
			port := serveOn(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				codes := map[string][]int{"/live": c.live, "/health": c.health}[r.URL.Path]
				if codes == nil {
					w.WriteHeader(http.StatusNotFound)
					return
				}
				order = append(order, r.URL.Path)
				i := min(n[r.URL.Path], len(codes)-1)
				n[r.URL.Path]++
				w.WriteHeader(codes[i])
			})
			h, _ := newTestHost(t, port)
			h.cfg.ReadyTimeout = 2 * time.Second
			start := time.Now()
			err := h.waitReady(context.Background())
			if !errors.Is(err, c.wantErr) {
				t.Fatalf("waitReady: %v, want %v", err, c.wantErr)
			}
			if c.wantErr == errEngineFailed && time.Since(start) > time.Second {
				t.Error("a failed engine was waited on")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(order) == 0 || order[0] != "/live" {
				t.Errorf("probe order %v", order)
			}
			if c.wantErr == nil && order[len(order)-1] != "/health" {
				t.Errorf("readiness not probed last: %v", order)
			}
		})
	}
}

func TestHostHookAndProbeConfig(t *testing.T) {
	t.Setenv(snapshot.FlagEnv, "1")
	good := HostConfig{Image: testImage, GPUUUID: testGPU, Model: "m", WorkRoot: "/var/lib/x"}
	h, err := NewHost(good, &hostRunner{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := h.hook().(snapshot.VLLMSleep); !ok || h.cfg.LivePath != "/live" || h.cfg.HealthPath != "/health" {
		t.Errorf("defaults: hook %T live %s health %s", h.hook(), h.cfg.LivePath, h.cfg.HealthPath)
	}
	c := good
	c.Hook = HookSemafore
	h, err = NewHost(c, &hostRunner{})
	if err != nil {
		t.Fatal(err)
	}
	hk, ok := h.hook().(snapshot.HTTPHook)
	if !ok || !strings.HasSuffix(hk.PauseURL, "/snapshot/prepare") || !strings.HasSuffix(hk.ResumeURL, "/snapshot/resume") || !strings.HasSuffix(hk.CheckURL, "/snapshot") {
		t.Errorf("semafore hook %+v", h.hook())
	}
	for name, mutate := range map[string]func(*HostConfig){
		"unknown hook":   func(c *HostConfig) { c.Hook = "sglang" },
		"relative probe": func(c *HostConfig) { c.LivePath = "live" },
		"probe query":    func(c *HostConfig) { c.HealthPath = "/health?x=1" },
	} {
		c := good
		mutate(&c)
		if _, err := NewHost(c, &hostRunner{}); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
