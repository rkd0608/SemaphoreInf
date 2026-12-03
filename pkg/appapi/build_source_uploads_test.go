package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type pausedSourceBody struct {
	*bytes.Reader
	started chan struct{}
	proceed chan struct{}
	once    sync.Once
}

func (p *pausedSourceBody) Read(data []byte) (int, error) {
	p.once.Do(func() { close(p.started); <-p.proceed })
	return p.Reader.Read(data)
}

func TestPgBuildSourceUploadVerification(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	if err := store.Migrate(t.Context(), allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	owner, _, err := store.IssueLocalIdentity(ctx, "upload-owner", "upload-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "source upload")
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := store.IssueLocalIdentity(ctx, "upload-other", "upload-other@example.test")
	if err != nil {
		t.Fatal(err)
	}
	project, storage := t.TempDir(), t.TempDir()
	if err := os.Chmod(storage, 0o700); err != nil {
		t.Fatal(err)
	}
	payload := strings.Repeat("private source bytes\n", 20000)
	for name, data := range map[string]string{"Dockerfile": "FROM scratch\nCOPY . /\n", "main.txt": payload} {
		if err := os.WriteFile(filepath.Join(project, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := buildsource.Capture(ctx, project, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Close() }()
	var archive bytes.Buffer
	archiveDigest, err := snapshot.WriteArchive(ctx, &archive)
	if err != nil {
		t.Fatal(err)
	}
	request := appdir.BuildSourceRequest{Source: snapshot.Manifest(), Spec: echoSpec(t)}
	uploadRequest := appdir.BuildSourceUploadRequest{ArchiveSHA256: archiveDigest, ArchiveBytes: int64(archive.Len())}
	initial, err := store.RegisterBuildSource(ctx, owner, org.ID, "echo", "upload", request)
	if err != nil {
		t.Fatal(err)
	}
	newAPI := func(store *appdir.Store) *Server {
		t.Helper()
		api, err := New(store, admin, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
			t.Fatal(err)
		}
		if err := api.EnableLocalManagedDeployments(); err != nil {
			t.Fatal(err)
		}
		if err := api.EnableLocalBuildSourceUploads(storage); err != nil {
			t.Fatal(err)
		}
		return api
	}
	api := newAPI(store)
	root := "/v1/orgs/" + org.ID + "/apps/echo/deploy-operations/"
	grant := func(id, token string, status int) appdir.BuildSourceUpload {
		t.Helper()
		code, _, raw := call(t, api.Handler(), http.MethodPost, root+id+"/source-upload", token, uploadRequest)
		if code != status {
			t.Fatalf("source grant: %d %s", code, raw)
		}
		var body struct{ Data appdir.BuildSourceUpload }
		if err := json.Unmarshal([]byte(raw), &body); err != nil {
			t.Fatal(err)
		}
		return body.Data
	}
	grant(initial.ID, other, http.StatusNotFound)
	first := grant(initial.ID, owner, http.StatusOK)
	if first.Token == "" || first.OperationID != initial.ID || first.ArchiveSHA256 != archiveDigest || first.State != "pending" {
		t.Fatalf("unbound grant %+v", first)
	}
	grant(initial.ID, owner, http.StatusConflict)
	put := func(handler http.Handler, upload appdir.BuildSourceUpload, body []byte, token string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPut, "/v1/build-source-uploads/"+upload.ID, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("upload returned %d want %d: %s", response.Code, want, response.Body)
		}
	}
	put(api.Handler(), first, archive.Bytes(), owner, http.StatusUnauthorized)
	corrupt := bytes.Clone(archive.Bytes())
	corrupt[1024] ^= 1
	put(api.Handler(), first, corrupt, first.Token, http.StatusBadRequest)
	if op, err := store.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil || op.Reason != "awaiting_source" {
		t.Fatal("corrupt upload qualified source", op, err)
	}
	valid := grant(initial.ID, owner, http.StatusOK)
	if valid.ID == first.ID {
		t.Fatal("retry reused the failed upload namespace")
	}
	// Real HTTP verifies the body limit and socket path for an archive above 256 KiB.
	server := httptest.NewServer(api.Handler())
	defer server.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, server.URL+"/v1/build-source-uploads/"+valid.ID, bytes.NewReader(archive.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+valid.Token)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, readErr := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if readErr != nil || response.StatusCode != http.StatusOK || bytes.Contains(raw, []byte(valid.Token)) {
		t.Fatalf("real source upload: %d %s %v", response.StatusCode, raw, readErr)
	}
	value, err := os.ReadFile(filepath.Join(storage, valid.ID, "main.txt"))
	if err != nil || string(value) != payload {
		t.Fatal("verified source did not retain exact bytes", err)
	}
	reopened, err := appdir.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	api = newAPI(reopened)
	if op, err := reopened.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil || op.Reason != "awaiting_executor" || op.RevisionID != "" {
		t.Fatalf("source receipt after restart %+v %v", op, err)
	}
	replay := grant(initial.ID, owner, http.StatusOK)
	if replay.ID != valid.ID || replay.State != "verified" || replay.Token != "" {
		t.Fatalf("receipt replay issued new write access %+v", replay)
	}
	put(api.Handler(), valid, archive.Bytes(), valid.Token, http.StatusConflict)
	operation, err := store.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID)
	if err != nil || operation.BuildJobID == "" {
		t.Fatalf("verified source did not queue a job: %+v %v", operation, err)
	}
	jobRoute := "/v1/operator/build-jobs/" + operation.BuildJobID
	executor := &lostReplyBuildExecutor{dsn: dsn}
	t.Cleanup(executor.close)
	if err := api.EnableLocalBuildExecutor(executor); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call(t, api.Handler(), http.MethodPost, jobRoute+"/claim", valid.Token, nil); code != http.StatusUnauthorized {
		t.Fatal("upload grant acquired executor authority")
	}
	code, _, body := call(t, api.Handler(), http.MethodPost, jobRoute+"/claim", admin, nil)
	var claimed struct{ Data appdir.BuildJob }
	if err := json.Unmarshal([]byte(body), &claimed); err != nil || code != http.StatusOK || claimed.Data.Lease == "" || claimed.Data.UploadID != valid.ID {
		t.Fatalf("executor claim: %d %s %v", code, body, err)
	}
	if code, _, _ := call(t, api.Handler(), http.MethodPost, jobRoute+"/claim", admin, nil); code != http.StatusConflict {
		t.Fatal("duplicate executor claim succeeded")
	}
	lease := map[string]any{"fence": claimed.Data.Fence, "lease": claimed.Data.Lease}
	if code, _, body := call(t, api.Handler(), http.MethodPost, jobRoute+"/renew", admin, lease); code != http.StatusOK {
		t.Fatalf("renew: %d %s", code, body)
	}
	if code, _, body := call(t, api.Handler(), http.MethodPost, jobRoute+"/reconcile", admin, lease); code != http.StatusAccepted {
		t.Fatalf("lost start reply: %d %s", code, body)
	}
	// Replace the API owner after its launch reply was lost.
	api = newAPI(reopened)
	if err := api.EnableLocalBuildExecutor(executor); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		code, _, body := call(t, api.Handler(), http.MethodPost, jobRoute+"/reconcile", admin, lease)
		var observation struct{ Data appdir.BuildExecution }
		if err := json.Unmarshal([]byte(body), &observation); err != nil || code != http.StatusOK || observation.Data.State != "running" {
			t.Fatalf("readback: %d %s %v", code, body, err)
		}
	}
	if executor.starts != 1 || executor.inspections != 2 {
		t.Fatal("ambiguous reply caused another launch")
	}
	if _, err := store.CancelManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call(t, api.Handler(), http.MethodPost, jobRoute+"/renew", admin, lease); code != http.StatusConflict {
		t.Fatal("cancelled parent retained executor authority")
	}
	if err := store.ReconcileBuildJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := call(t, api.Handler(), http.MethodPost, jobRoute+"/stopped", admin, map[string]any{"fence": claimed.Data.Fence, "confirmed_stopped": false}); code != http.StatusBadRequest {
		t.Fatal("missing stop confirmation released the attempt")
	}
	if code, _, body := call(t, api.Handler(), http.MethodPost, jobRoute+"/reconcile", admin, lease); code != http.StatusAccepted {
		t.Fatalf("unconfirmed stop: %d %s", code, body)
	}
	if executor.exited || executor.stops != 1 {
		t.Fatal("uncertain stop was treated as confirmed")
	}
	if code, _, body := call(t, api.Handler(), http.MethodPost, jobRoute+"/reconcile", admin, lease); code != http.StatusOK {
		t.Fatalf("confirmed stop reconciliation: %d %s", code, body)
	}
	if !executor.exited || executor.stops != 2 || executor.starts != 1 {
		t.Fatal("executor process was not reconciled and stopped")
	}
	for range 2 {
		if code, _, raw := call(t, api.Handler(), http.MethodPost, jobRoute+"/stopped", admin, map[string]any{"fence": claimed.Data.Fence, "confirmed_stopped": true}); code != http.StatusOK {
			t.Fatalf("confirmed stopped: %d %s", code, raw)
		}
	}
	next, err := store.RegisterBuildSource(ctx, owner, org.ID, "echo", "cancel-during-upload", request)
	if err != nil {
		t.Fatal(err)
	}
	inflight := grant(next.ID, owner, http.StatusOK)
	put(api.Handler(), inflight, archive.Bytes(), valid.Token, http.StatusUnauthorized)
	blocked := &pausedSourceBody{Reader: bytes.NewReader(archive.Bytes()), started: make(chan struct{}), proceed: make(chan struct{})}
	incoming := httptest.NewRequest(http.MethodPut, "/v1/build-source-uploads/"+inflight.ID, blocked)
	incoming.ContentLength = int64(archive.Len())
	incoming.Header.Set("Authorization", "Bearer "+inflight.Token)
	out := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() { defer close(finished); api.Handler().ServeHTTP(out, incoming) }()
	select {
	case <-blocked.started:
	case <-ctx.Done():
		close(blocked.proceed)
		t.Fatal("upload did not reach body consumption")
	}
	_, cancelErr := store.CancelManagedDeployment(ctx, owner, org.ID, "echo", next.ID)
	close(blocked.proceed)
	<-finished
	if cancelErr != nil || out.Code != http.StatusConflict {
		t.Fatalf("cancelled upload committed: %d %s %v", out.Code, out.Body, cancelErr)
	}
	if _, err := os.Stat(filepath.Join(storage, inflight.ID)); !os.IsNotExist(err) {
		t.Fatal("cancelled upload retained published bytes", err)
	}
	// Advance only these test records to the retention boundary.
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	expiring, err := store.RegisterBuildSource(ctx, owner, org.ID, "echo", "expired-upload", request)
	if err != nil {
		t.Fatal(err)
	}
	expired := grant(expiring.ID, owner, http.StatusOK)
	if _, err := db.Exec(ctx, "UPDATE app_build_source_uploads SET expires_at=clock_timestamp()-interval '2 hours' WHERE upload_id=$1", expired.ID); err != nil {
		t.Fatal(err)
	}
	put(api.Handler(), expired, archive.Bytes(), expired.Token, http.StatusUnauthorized)
	replacement := grant(expiring.ID, owner, http.StatusOK)
	if replacement.ID == expired.ID || replacement.Token == "" {
		t.Fatal("expired grant was reused")
	}
	if _, err := store.CancelManagedDeployment(ctx, owner, org.ID, "echo", expiring.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE app_build_source_uploads SET expires_at=clock_timestamp()-interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(ctx, "UPDATE app_managed_deployments SET updated_at=clock_timestamp()-interval '25 hours' WHERE state='cancelled'"); err != nil {
		t.Fatal(err)
	}
	api.cleanupBuildSourceUploads(ctx)
	left, err := os.ReadDir(storage)
	if err != nil || len(left) != 0 {
		t.Fatalf("source retention left %d files: %v", len(left), err)
	}
}
