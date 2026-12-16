package appapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appartifact"
)

func TestArtifactQuotaReplyHasSafeTypedFailures(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code int
	}{{appartifact.ErrStorageQuota, http.StatusTooManyRequests}, {appartifact.ErrStorageInventory, http.StatusServiceUnavailable}} {
		w := httptest.NewRecorder()
		(&Server{}).artifactReply(w, appartifact.UploadStatus{}, fmt.Errorf("private-storage-endpoint: %w", tc.err))
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.err.Error()) || strings.Contains(w.Body.String(), "private-storage-endpoint") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	}
}
