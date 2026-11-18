package sessionclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// ADR-090: the client sends its own admission deadline and reads why and when a capacity
// refusal says to retry.
func TestDialReportsCapacityRefusalAndSendsItsDeadline(t *testing.T) {
	var sent string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent = r.Header.Get("Sema-Max-Wait-Ms")
		w.Header().Set("Retry-After", "3")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"ok":false,"error":"app capacity unavailable","code":"capacity_busy","retry_after_seconds":3}`))
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	grant := appcontrol.SessionGrantPrefix + strings.Repeat("ab", 32)
	_, _, err := DialWebSocket(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/v1/apps/echo/sessions", grant)
	var refused UpgradeError
	if !errors.As(err, &refused) || refused.Status != http.StatusServiceUnavailable ||
		refused.Code != appcontrol.CapacityBusy || refused.RetryAfter != 3*time.Second {
		t.Fatalf("refusal %+v %v", refused, err)
	}
	ms, perr := strconv.Atoi(sent)
	if perr != nil || ms < 8000 || ms > 10000 {
		t.Fatalf("client deadline header %q, want about the 10 s dial deadline", sent)
	}
}
