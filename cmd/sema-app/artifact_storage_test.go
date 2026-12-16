package main

import (
	"encoding/json"
	"fmt"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArtifactStorageOperatorCommandRefusesUnfencedReconciliation(t *testing.T) {
	org := "org_" + strings.Repeat("a", 64)
	for _, args := range [][]string{nil, {"unknown"}, {"reconcile", "--org", org}, {"reconcile", "--org", "bad", "--confirm-writers-fenced"}, {"limit", "--org", org, "--bytes", "-1"}, {"status", "--org", org, "extra"}} {
		if err := runArtifactStorage(args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestArtifactConditionalUploadReplayRequiresBoundGrant(t *testing.T) {
	for _, bound := range []bool{false, true} {
		t.Run(fmt.Sprint(bound), func(t *testing.T) {
			var endpoint string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPut {
					w.WriteHeader(http.StatusPreconditionFailed)
					return
				}
				headers := http.Header{}
				if bound {
					headers.Set("If-None-Match", "*")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": appartifact.UploadGrant{URL: endpoint + "/object?X-Amz-Signature=fixture", Headers: headers}})
			}))
			defer server.Close()
			endpoint = server.URL
			api := artifactClient{server.Client(), endpoint, "fixture"}
			err := api.putChunk(t.Context(), "/files/0", []byte("data"), 0, server.Client(), nil)
			if (err == nil) != bound {
				t.Fatalf("bound=%t error=%v", bound, err)
			}
		})
	}
}

func TestArtifactStorageCommandIsPubliclyReachable(t *testing.T) {
	org := "org_" + strings.Repeat("a", 64)
	err := run([]string{"artifact-storage", "reconcile", "--org", org})
	if err == nil || !strings.Contains(err.Error(), "confirm-writers-fenced") {
		t.Fatalf("operator command unreachable: %v", err)
	}
}
