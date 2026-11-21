package gateway

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// CM-03, 2026-11-21: a refused waiter left no gateway log line, so the diagnosis rested on
// timings alone. Each refusal is now logged; a capacity refusal names its code and estimate.
func TestAdmissionRefusalsAreLogged(t *testing.T) {
	var out bytes.Buffer
	p := &AppProxy{cfg: AppProxyConfig{Logger: slog.New(slog.NewTextHandler(&out, nil))}}
	requested := time.Now().Add(-3 * time.Second)
	p.logAdmissionRefusal("echo", transportWebSocket, requested, &appcontrol.CapacityRefusal{Code: appcontrol.CapacityBusy, RetryAfter: 4 * time.Second})
	p.logAdmissionRefusal("echo", transportWebSocket, requested, errors.New("queue full"))
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want two log lines, got %q", out.String())
	}
	for _, want := range []string{"admission refused for capacity", "app=echo", "code=capacity_busy", "retry_after_ms=4000", "waited_ms=3"} {
		if !strings.Contains(lines[0], want) {
			t.Fatalf("capacity refusal line %q lacks %q", lines[0], want)
		}
	}
	if !strings.Contains(lines[1], "level=WARN") || !strings.Contains(lines[1], "queue full") {
		t.Fatalf("other refusal line %q", lines[1])
	}
}
