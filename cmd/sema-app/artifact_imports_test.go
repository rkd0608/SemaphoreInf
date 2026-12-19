package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type importCLITransport func(*http.Request) (*http.Response, error)

func (f importCLITransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func sourceManifest() appspec.ArtifactManifest {
	return appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "data/weights.bin", Size: 4, SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("data")))}}}
}
func writeSource(t *testing.T, dir string, body any) string {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(dir, artifactSourceFile)
	if err := os.WriteFile(name, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
func TestArtifactSourceResolverPinnedHubAndExplicitFiles(t *testing.T) {
	dir := t.TempDir()
	commit := strings.Repeat("a", 40)
	file := writeSource(t, dir, map[string]any{"huggingface": map[string]string{"repository": "team/model", "revision": commit}})
	req, err := resolveArtifactSource(file, sourceManifest())
	if err != nil {
		t.Fatal(err)
	}
	if req.Sources["data/weights.bin"] != "https://huggingface.co/team/model/resolve/"+commit+"/data/weights.bin" || req.SourceRevision != "hf:team/model@"+commit {
		t.Fatalf("resolved %+v", req)
	}
	file = writeSource(t, dir, map[string]any{"source_revision": "release-123", "sources": map[string]string{"data/weights.bin": "https://public.example/releases/123/weights.bin"}})
	if _, err := resolveArtifactSource(file, sourceManifest()); err != nil {
		t.Fatal(err)
	}
	for _, body := range []any{
		map[string]any{"huggingface": map[string]string{"repository": "team/model", "revision": "main"}},
		map[string]any{"huggingface": map[string]string{"repository": "../model", "revision": commit}},
		map[string]any{"huggingface": map[string]string{"repository": "team/model", "revision": commit}, "sources": map[string]string{}},
		map[string]any{"source_revision": "v1", "sources": map[string]string{"data/weights.bin": "https://user:secret@public.example/file"}},
		map[string]any{"source_revision": "v1", "sources": map[string]string{"data/weights.bin": "https://public.example/file?token=secret"}},
		map[string]any{"source_revision": "v1", "sources": map[string]string{"wrong": "https://public.example/file"}},
		map[string]any{"source_revision": "v1", "sources": map[string]string{"data/weights.bin": "https://public.example/file"}, "unknown": true},
	} {
		if _, err := resolveArtifactSource(writeSource(t, dir, body), sourceManifest()); err == nil {
			t.Fatalf("accepted %+v", body)
		}
	}
}
func TestDeploySelectsPublicSourceWithoutLocalWeights(t *testing.T) {
	dir := writeDeployProject(t, func(s *appspec.Spec) { m := sourceManifest(); s.Artifacts = &m }, nil)
	writeSource(t, dir, map[string]any{"source_revision": "v1", "sources": map[string]string{"data/weights.bin": "https://public.example/file"}})
	plan := testDeployPlan(t, dir)
	if plan.publicImport == nil || plan.weights != "" || plan.pinnedWeights != 0 {
		t.Fatalf("plan %+v", plan)
	}
	steps := &fakeDeploySteps{artifactID: "verified-public", statuses: []deployedStatus{readyStatus()}}
	var output bytes.Buffer
	if _, err := runDeployFlow(t.Context(), plan, steps, &output); err != nil {
		t.Fatal(err)
	}
	if strings.Join(steps.calls, ",") != "import,put" || steps.putArtifact != "verified-public" {
		t.Fatalf("steps %v", steps.calls)
	}
	if strings.Contains(output.String(), "public.example") {
		t.Fatal("source URL escaped into progress")
	}
	if _, err := loadDeployPlan(dir, deployOptions{org: "org_a", weights: "local"}); err == nil {
		t.Fatal("mixed sources accepted")
	}
	noArtifacts := writeDeployProject(t, nil, nil)
	writeSource(t, noArtifacts, map[string]any{})
	if _, err := loadDeployPlan(noArtifacts, deployOptions{org: "org_a"}); err == nil {
		t.Fatal("source without manifest accepted")
	}
}
func TestArtifactImportClientWaitsAndChecksIdentity(t *testing.T) {
	manifest := sourceManifest()
	digest, _ := manifest.Digest()
	jobID := "imp_" + strings.Repeat("a", 64)
	request := appdir.ArtifactImportRequest{Manifest: manifest, Sources: map[string]string{"data/weights.bin": "https://public.example/file"}, SourceRevision: "v1"}
	calls := 0
	client := &http.Client{Transport: importCLITransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Fatal("missing API credential")
		}
		calls++
		job := appdir.ArtifactImport{ID: jobID, Organization: "org_a", App: "my-app", State: "queued"}
		status := 200
		if r.Method == http.MethodPost {
			status = 202
			var body appdir.ArtifactImportRequest
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.SourceRevision != "v1" {
				t.Fatal("request changed")
			}
		}
		if calls == 2 {
			job.State = "running"
		}
		if calls == 3 {
			job.State = "succeeded"
			job.ArtifactID = digest
		}
		raw, _ := json.Marshal(map[string]any{"ok": true, "data": job})
		return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})}
	api := artifactImportAPI(client, "https://api.example", "fixture", "org_a", "my-app")
	job, err := api.startAndWaitImport(t.Context(), "org_a", "my-app", request, time.Millisecond, nil)
	if err != nil || job.ArtifactID != digest || calls != 3 {
		t.Fatalf("job %+v calls %d %v", job, calls, err)
	}
	client.Transport = importCLITransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 404, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":false,"error":"not found"}`)), Request: r}, nil
	})
	if _, err := api.startAndWaitImport(t.Context(), "org_a", "my-app", request, time.Millisecond, nil); err == nil || !strings.Contains(err.Error(), "organization and app name") {
		t.Fatalf("ambiguous 404 should prompt a scope check, got %v", err)
	}
	for _, test := range []string{"scope", "digest", "failed", "unknown"} {
		t.Run(test, func(t *testing.T) {
			client.Transport = importCLITransport(func(r *http.Request) (*http.Response, error) {
				job := appdir.ArtifactImport{ID: jobID, Organization: "org_a", App: "my-app", State: "succeeded", ArtifactID: digest}
				switch test {
				case "scope":
					job.Organization = "other"
				case "digest":
					job.ArtifactID = "wrong"
				case "failed":
					job.State = "failed"
					job.FailureCode = "private-url-secret"
				case "unknown":
					job.State = "future"
				}
				raw, _ := json.Marshal(map[string]any{"ok": true, "data": job})
				return &http.Response{StatusCode: 202, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
			})
			if _, err := api.startAndWaitImport(t.Context(), "org_a", "my-app", request, time.Millisecond, nil); err == nil || strings.Contains(err.Error(), "private-url-secret") {
				t.Fatal(err)
			}
		})
	}
}
func TestArtifactImportClientCancellationLeavesJobRunning(t *testing.T) {
	manifest := sourceManifest()
	jobID := "imp_" + strings.Repeat("b", 64)
	calls := 0
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &http.Client{Transport: importCLITransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != http.MethodPost {
			t.Fatal("cancellation sent another request")
		}
		raw, _ := json.Marshal(map[string]any{"ok": true, "data": appdir.ArtifactImport{ID: jobID, Organization: "org_a", App: "my-app", State: "running"}})
		return &http.Response{StatusCode: 202, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(raw)), Request: r}, nil
	})}
	api := artifactImportAPI(client, "https://api.example", "fixture", "org_a", "my-app")
	req := appdir.ArtifactImportRequest{Manifest: manifest, Sources: map[string]string{"data/weights.bin": "https://public.example/file"}, SourceRevision: "v1"}
	_, err := api.startAndWaitImport(ctx, "org_a", "my-app", req, time.Second, func(appdir.ArtifactImport) { cancel() })
	if !errors.Is(err, context.Canceled) || calls != 1 || !strings.Contains(err.Error(), jobID) {
		t.Fatal(calls, err)
	}
}

func TestArtifactImportClientDoesNotAcceptAsyncUpload(t *testing.T) {
	client := &http.Client{Transport: importCLITransport(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 202, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"ok":true,"data":{}}`)), Request: r}, nil
	})}
	api := artifactClient{http: client, base: "https://api.example/v1/orgs/org_a/apps/app/artifacts", token: "fixture"}
	var status any
	err := api.request(t.Context(), http.MethodPost, "", []byte(`{}`), -1, &status)
	var failure cliHTTPError
	if !errors.As(err, &failure) || failure.status != 202 {
		t.Fatal("ordinary uploads accepted async response", err)
	}
}
