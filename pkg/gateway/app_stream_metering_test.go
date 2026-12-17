package gateway

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// B1 (Plan 39, prod review 2026-12-17 item 5): a non-streaming app computes its whole answer
// before the first response byte, so a usage clock that starts at the first byte bills only the
// body transfer (about 10 ms of a 630 ms vision request, about 60x under). The session holds
// the replica from the moment the request is sent to it; that interval is the usage.
func TestAppStreamMetersTheReplicaTimeBeforeTheFirstByte(t *testing.T) {
	tests := []struct {
		name    string
		compute time.Duration // the app's work before it writes any byte
		chunks  []string
		gap     time.Duration
	}{
		{name: "one-shot JSON answer after compute", compute: 400 * time.Millisecond, chunks: []string{`{"choices":[]}`}},
		{name: "streamed answer after a slow first token", compute: 300 * time.Millisecond, chunks: []string{"a", "b"}, gap: 100 * time.Millisecond},
		{name: "empty answer after compute", compute: 300 * time.Millisecond},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				time.Sleep(tc.compute)
				w.WriteHeader(http.StatusOK)
				for _, chunk := range tc.chunks {
					_, _ = io.WriteString(w, chunk)
					w.(http.Flusher).Flush()
					time.Sleep(tc.gap)
				}
			}))
			t.Cleanup(backend.Close)
			usage, server, controller := meteredStreamGateway(t, backend.URL)

			started := time.Now()
			response, body := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream/v1/chat/completions", strings.Repeat("s", 32), `{"model":"m"}`)
			wall := time.Since(started)
			if response.StatusCode != http.StatusOK || body != strings.Join(tc.chunks, "") {
				t.Fatalf("answer: %d %q", response.StatusCode, body)
			}
			row := usage.wait(t, controller)
			billed := time.Duration(row.SessionMinutes * float64(time.Minute))
			// Everything after the request reached the replica is billed; admission and the
			// client's own network time are not, so the bill sits between the two.
			floor := tc.compute + time.Duration(len(tc.chunks))*tc.gap
			if billed < floor || billed > wall {
				t.Fatalf("billed %s, want between replica time %s and wall time %s", billed, floor, wall)
			}
			if got := row.EndedAt.Sub(row.StartedAt); absDuration(got-billed) > time.Millisecond {
				t.Fatalf("minutes %s disagree with the recorded interval %s", billed, got)
			}
		})
	}
}

// A dial that never reaches the app stays free: setup failures are not usage.
func TestAppStreamFailedSetupIsNotMetered(t *testing.T) {
	backend := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	endpoint := backend.URL
	backend.Close() // nothing listens: the dial fails
	usage, server, controller := meteredStreamGateway(t, endpoint)
	response, _ := streamRequest(t, server, http.MethodPost, "/v1/apps/echo/stream/v1/chat/completions", strings.Repeat("s", 32), `{}`)
	if response.StatusCode < 500 {
		t.Fatalf("dial failure answered %d", response.StatusCode)
	}
	deadline := time.Now().Add(2 * time.Second)
	for controller.Snapshot().Held != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("slot not released: %+v", controller.Snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if rows := usage.all(); len(rows) != 0 {
		t.Fatalf("failed setup was metered: %+v", rows)
	}
}

type usageRecorder struct {
	mu   sync.Mutex
	rows []appcontrol.Usage
}

func (u *usageRecorder) sink(_ context.Context, row appcontrol.Usage) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.rows = append(u.rows, row)
	return nil
}

func (u *usageRecorder) all() []appcontrol.Usage {
	u.mu.Lock()
	defer u.mu.Unlock()
	return append([]appcontrol.Usage(nil), u.rows...)
}

func (u *usageRecorder) wait(t *testing.T, controller *appcontrol.Controller) appcontrol.Usage {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if rows := u.all(); len(rows) == 1 && controller.Snapshot().Held == 0 {
			return rows[0]
		} else if len(rows) > 1 {
			t.Fatalf("one request metered %d times: %+v", len(rows), rows)
		}
		if time.Now().After(deadline) {
			t.Fatalf("no usage recorded: %+v", controller.Snapshot())
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func meteredStreamGateway(t *testing.T, endpoint string) (*usageRecorder, *httptest.Server, *appcontrol.Controller) {
	t.Helper()
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec.Protocol, spec.Path, spec.Recycle = "http_stream", "/v1/chat/completions", "reuse"
	spec.Scaling.MaxReplicas = 1
	usage := &usageRecorder{}
	controller, err := appcontrol.New(appcontrol.Config{Spec: spec, Replicas: []appcontrol.Replica{controllerReplica{endpoint: endpoint}}, Usage: usage.sink})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := NewAppProxy(AppProxyConfig{Authority: controller, Policies: []AppPolicy{{TenantID: "tenant", Token: strings.Repeat("s", 32), Apps: []string{"echo"}}}, MaxMessageBytes: 4 << 20})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := proxy.Close(ctx); err != nil {
			t.Error(err)
		}
		server.Close()
	})
	return usage, server, controller
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}
