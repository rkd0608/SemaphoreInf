package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type outcomePreparationStore struct {
	artifactPreparationStore
	job         appdir.ArtifactPreparationJob
	raw         json.RawMessage
	completeErr error
	released    bool
	completed   int
	inputErr    error
}

func (f *outcomePreparationStore) EnsureArtifactPreparation(context.Context, string, string, string) (appdir.ArtifactPreparationJob, error) {
	return f.job, nil
}
func (f *outcomePreparationStore) ArtifactPreparationInput(context.Context, string, string) (appdir.ArtifactPreparationJob, json.RawMessage, error) {
	return f.job, f.raw, f.inputErr
}
func (f *outcomePreparationStore) MarkArtifactPreparationGrantsIssued(context.Context, string, string) error {
	return nil
}
func (f *outcomePreparationStore) CompleteArtifactPreparation(context.Context, string, string, appdir.ArtifactPreparationResult) error {
	f.completed++
	return f.completeErr
}
func (f *outcomePreparationStore) ReleaseArtifactPreparation(context.Context, string, string) error {
	f.released = true
	return nil
}
func TestManagedPreparationVisibleCausesAndScratchCleanup(t *testing.T) {
	for _, mode := range []string{"corrupt", "large", "completion", "input_read", "success"} {
		t.Run(mode, func(t *testing.T) {
			payload := []byte("dummy weights")
			spec, _ := preparedEchoSpec(t, payload)
			if mode == "large" {
				// Larger than any API host scratch disk: since ADR-141's 2026-12-17 amendment the
				// host streams and hashes, so this fails on the short object, not on disk space.
				spec.Artifacts.Files[0].Size = 32 << 30
			}
			raw, err := json.Marshal(spec)
			if err != nil {
				t.Fatal(err)
			}
			specHash, _ := spec.Digest()
			artifactHash, _ := spec.Artifacts.Digest()
			org := "org_" + strings.Repeat("a", 64)
			prefix, err := appartifact.ObjectPrefix(org, spec.Name, *spec.Artifacts)
			if err != nil {
				t.Fatal(err)
			}
			endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				version := r.URL.Query().Get("versionId")
				if version == "" {
					version = "v1"
				}
				w.Header().Set("x-amz-version-id", version)
				if strings.HasSuffix(r.URL.Path, "complete.json") {
					json.NewEncoder(w).Encode(map[string]any{"prefix": prefix, "versions": []string{"v1", "v2"}})
					return
				}
				if strings.HasSuffix(r.URL.Path, "/zero") {
					return
				}
				if mode == "corrupt" {
					fmt.Fprint(w, "wrong weights")
					return
				}
				w.Write(payload)
			}))
			defer endpoint.Close()
			client := s3.NewFromConfig(aws.Config{Region: "test", Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
				return aws.Credentials{AccessKeyID: "dummy", SecretAccessKey: "dummy"}, nil
			})}, func(o *s3.Options) { o.BaseEndpoint = &endpoint.URL; o.UsePathStyle = true })
			objects, err := appartifact.NewObjectStore(client, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			root := t.TempDir()
			os.Chmod(root, 0700)
			api := &Server{objects: objects, managedPreparationRoot: root, managedPreparationMaxBytes: 64 << 30, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
			store := &outcomePreparationStore{job: appdir.ArtifactPreparationJob{ID: "prep_" + strings.Repeat("b", 64), Token: "dummy", Organization: org, App: spec.Name, Revision: "rev_" + strings.Repeat("c", 64), ExpiresAt: time.Now().Add(time.Minute), SpecSHA256: specHash, ArtifactSHA256: artifactHash}, raw: raw}
			if mode == "input_read" {
				store.inputErr = errors.New("temporary dummy database read failure")
			}
			if mode == "completion" {
				store.completeErr = errors.New("private fixture path/token must not escape")
			}
			reason, retry := api.prepareManagedBuild(t.Context(), store, appdir.ManagedBuildPreparation{OperationID: "op_dummy", Organization: org, App: spec.Name, Revision: store.job.Revision, Attempt: 1})
			want := map[string]string{"corrupt": "preparation_digest", "large": "preparation_download", "completion": "preparation_completion", "success": "", "input_read": "preparation_input"}[mode]
			if reason != want || retry != (mode == "completion" || mode == "input_read" || mode == "large") {
				t.Fatalf("outcome %q retry %v want %q", reason, retry, want)
			}
			entries, err := os.ReadDir(root)
			if err != nil || len(entries) != 0 {
				t.Fatalf("scratch retained %v %v", entries, err)
			}
			if store.released != (mode != "success") {
				t.Fatal("unfinished credential release mismatch")
			}
			if mode == "corrupt" && store.completed != 0 {
				t.Fatal("corrupt input completed")
			}
		})
	}
}
