package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func TestArtifactUploadReportMeasuresHTTPRepliesAndLostAcknowledgement(t *testing.T) {
	for _, object := range []bool{false, true} {
		t.Run(fmt.Sprintf("object=%t", object), func(t *testing.T) {
			payload := []byte("delivered once despite lost acknowledgement")
			manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
				{Path: "weights", Size: int64(len(payload)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(payload))},
			}}
			id, _ := manifest.Digest()
			var offset, serverBytes int64
			complete, lost := false, false
			var endpoint string
			handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodPut {
					raw, err := io.ReadAll(req.Body)
					if err != nil {
						t.Error(err)
					}
					serverBytes += int64(len(raw))
					offset += int64(len(raw))
					if !lost {
						lost = true
						http.Error(w, "unconfirmed commit", http.StatusBadGateway)
						return
					}
					if object {
						w.WriteHeader(http.StatusOK)
					} else {
						w.WriteHeader(http.StatusNoContent)
					}
					return
				}
				if strings.HasSuffix(req.URL.Path, "/grant") {
					_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": appartifact.UploadGrant{URL: endpoint + "/object?X-Amz-Signature=private-signature"}})
					return
				}
				if strings.HasSuffix(req.URL.Path, "/complete") {
					complete = true
				}
				status := appartifact.UploadStatus{ID: id, Complete: complete, Files: []appartifact.UploadFile{{ArtifactFile: manifest.Files[0], Offset: offset}}}
				if object {
					status.ChunkBytes = appartifact.ObjectChunkBytes
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": status})
			})
			server := httptest.NewServer(handler)
			defer server.Close()
			endpoint = server.URL
			api := artifactClient{server.Client(), endpoint + "/artifacts", "private-token"}
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "weights"), payload, 0o600); err != nil {
				t.Fatal(err)
			}
			measure := func(name string) (*artifactUploadReport, error) {
				t.Helper()
				trace, err := newArtifactUploadReport(filepath.Join(t.TempDir(), name+".json"), "org", "app", id, false)
				if err != nil {
					t.Fatal(err)
				}
				_, uploadErr := api.upload(t.Context(), manifest, root, false, trace)
				if err := trace.finish(uploadErr); err != nil {
					t.Fatal(err)
				}
				raw, err := os.ReadFile(trace.path)
				if err != nil {
					t.Fatal(err)
				}
				for _, secret := range []string{"private-token", "private-signature", "X-Amz", endpoint} {
					if strings.Contains(string(raw), secret) {
						t.Fatal("upload report retained authority or endpoint")
					}
				}
				return trace, uploadErr
			}
			first, err := measure("lost")
			if err == nil || first.Outcome != "failed" || first.AcceptedBytes != 0 || first.UnconfirmedBytes != int64(len(payload)) || first.UnconfirmedPUTs != 1 {
				t.Fatalf("unconfirmed transfer: %+v, %v", first, err)
			}
			resumed, err := measure("resumed")
			if err != nil || resumed.Outcome != "complete" || resumed.AcceptedBytes != 0 || resumed.PutAttempts != 0 || resumed.InitialFiles[0].Offset != int64(len(payload)) {
				t.Fatalf("committed offset was not reused: %+v, %v", resumed, err)
			}
			unchanged, err := measure("unchanged")
			if err != nil || !unchanged.InitialComplete || unchanged.PutAttempts != 0 || serverBytes != int64(len(payload)) {
				t.Fatalf("unchanged upload sent data: %+v, %v", unchanged, err)
			}
			// A fresh artifact exercises a positively acknowledged payload as well.
			complete, offset = false, 0
			accepted, err := measure("accepted")
			if err != nil || accepted.AcceptedBytes != int64(len(payload)) || accepted.AcceptedPUTs != 1 || accepted.UnconfirmedBytes != 0 {
				t.Fatalf("accepted transfer not measured: %+v, %v", accepted, err)
			}
		})
	}
}

func TestArtifactUploadReportCountsZeroBytePUT(t *testing.T) {
	r, err := newArtifactUploadReport(filepath.Join(t.TempDir(), "upload.json"), "org", "app", "artifact", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.put(0, func() error { return nil }); err != nil {
		t.Fatal(err)
	}
	if r.PutAttempts != 1 || r.AcceptedPUTs != 1 || r.AcceptedBytes != 0 {
		t.Fatalf("zero-byte acknowledgement: %+v", r)
	}
}
