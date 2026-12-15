package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPreparationJobScratchRemovesBytesAfterSuccessOrFailure(t *testing.T) {
	for _, mode := range []string{"success", "corrupt", "receipt-failure"} {
		t.Run(mode, func(t *testing.T) {
			data := []byte("model bytes verified from object storage")
			spec, err := appspec.Load("../../apps/examples/echo.json")
			if err != nil {
				t.Fatal(err)
			}
			spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}}}
			raw, _ := json.Marshal(spec)
			sd, _ := spec.Digest()
			ad, _ := spec.Artifacts.Digest()
			var completed atomic.Int32
			var srv *httptest.Server
			srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/v1/artifact-preparation/jobs/prep_test/input":
					input := appapi.ArtifactPreparationInput{Job: appdir.ArtifactPreparationJob{ID: "prep_test", Organization: "org_" + strings.Repeat("1", 64), App: spec.Name, SpecSHA256: sd, ArtifactSHA256: ad, ExpiresAt: time.Now().Add(time.Minute)}, Spec: raw, Grants: []appartifact.ObjectGrant{{URL: srv.URL + "/object?versionId=v1&X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Signature=fixture&X-Amz-Expires=60", Version: "v1"}}}
					json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": input})
				case "/object":
					payload := append([]byte(nil), data...)
					if mode == "corrupt" {
						payload[0] = 'X'
					}
					w.Header().Set("X-Amz-Version-Id", "v1")
					w.Header().Set("Content-Length", fmt.Sprint(len(payload)))
					w.Write(payload)
				case "/v1/artifact-preparation/jobs/prep_test/complete":
					completed.Add(1)
					if mode == "receipt-failure" {
						w.WriteHeader(503)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"ok": true})
				default:
					t.Errorf("unexpected request %s", r.URL)
					w.WriteHeader(404)
				}
			}))
			defer srv.Close()
			t.Setenv("SEMA_API_URL", srv.URL)
			t.Setenv("SEMA_ARTIFACT_JOB_TOKEN", "prep_fixture")
			root := filepath.Join(t.TempDir(), "scratch")
			if err := os.Mkdir(root, 0700); err != nil {
				t.Fatal(err)
			}
			err = prepareArtifacts([]string{"--job", "prep_test", "--preparation-scratch", root})
			if (mode == "success") != (err == nil) {
				t.Fatalf("%s: %v", mode, err)
			}
			if (mode == "corrupt") != (completed.Load() == 0) {
				t.Fatal("completion after failed verification", completed.Load())
			}
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				if e.Name() != ".preparation.lock" {
					t.Fatal("retained preparation bytes", e.Name())
				}
			}
		})
	}
}
