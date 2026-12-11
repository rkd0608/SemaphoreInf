package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgArtifactCLIResumesAndStagesVerifiedBundle(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to exercise organization artifact upload through the CLI")
	}
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	schema := fmt.Sprintf("artifact_cli_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := conn.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	migrations := strings.Split(defaultAppMigrations, ",")
	for i, path := range migrations {
		migrations[i] = filepath.Join("../..", path)
	}
	if err := store.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	issue := func(name string) string {
		t.Helper()
		token, _, err := store.IssueLocalIdentity(ctx, name, name+"@example.test")
		if err != nil {
			t.Fatal(err)
		}
		return token
	}
	owner, outsider := issue("artifact-owner"), issue("artifact-outsider")
	org, err := store.CreateOrganization(ctx, owner, "Artifact fixtures")
	if err != nil {
		t.Fatal(err)
	}
	artifactRoot := filepath.Join(t.TempDir(), "artifacts")
	if err := os.Mkdir(artifactRoot, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := appartifact.OpenLocal(artifactRoot)
	if err != nil {
		t.Fatal(err)
	}
	api, err := appapi.New(store, strings.Repeat("a", 32), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{7}, 32)); err != nil {
		t.Fatal(err)
	}
	if err := api.EnableLocalArtifactUploads(local); err != nil {
		t.Fatal(err)
	}
	h := api.Handler()
	var loseFirstReply atomic.Bool
	loseFirstReply.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/files/") && loseFirstReply.CompareAndSwap(true, false) {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != http.StatusNoContent {
				t.Errorf("first chunk was not committed: HTTP %d %s", rec.Code, rec.Body.String())
			}
			http.Error(w, "simulated lost response", http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	t.Setenv("SEMA_API_URL", server.URL)
	t.Setenv("SEMA_API_KEY", owner)
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	proofPath := "../../apps/starters/websocket/image-proof.json"
	proofRaw, err := os.ReadFile(proofPath)
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(proofRaw, &proof); err != nil {
		t.Fatal(err)
	}
	hash := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	spec.Image = "python@" + hash(proof.Root)
	weights := bytes.Repeat([]byte{0x93}, appartifact.ChunkBytes+17)
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights", Size: int64(len(weights)), SHA256: hash(weights)},
		{Path: "zero", SHA256: hash(nil)},
	}}
	id, err := spec.Artifacts.Digest()
	if err != nil {
		t.Fatal(err)
	}
	source := t.TempDir()
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	specPath := filepath.Join(t.TempDir(), "app.json")
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	write(specPath, raw)
	weightsPath := filepath.Join(source, "weights")
	write(weightsPath, weights)
	write(filepath.Join(source, "zero"), nil)
	upload := []string{"--org", org.ID, "--spec", specPath, "--source", source}
	reportPath := filepath.Join(t.TempDir(), "upload-report.json")
	upload = append(upload, "--report", reportPath)
	readReport := func() artifactUploadReport {
		t.Helper()
		raw, err := os.ReadFile(reportPath)
		if err != nil {
			t.Fatal(err)
		}
		var report artifactUploadReport
		if err := json.Unmarshal(raw, &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	statusArgs := []string{"--org", org.ID, "--app", spec.Name, "--artifact", id}
	if err := runArtifact("upload", upload, io.Discard); err == nil || loseFirstReply.Load() {
		t.Fatalf("expected committed chunk followed by a failed reply, got %v", err)
	}
	if report := readReport(); report.Outcome != "failed" || report.AcceptedBytes != 0 || report.UnconfirmedBytes != appartifact.ChunkBytes {
		t.Fatalf("lost reply evidence: %+v", report)
	}
	var output bytes.Buffer
	if err := runArtifact("status", statusArgs, &output); err != nil {
		t.Fatal(err)
	}
	var progress appartifact.UploadStatus
	if err := json.Unmarshal(output.Bytes(), &progress); err != nil || progress.ID != id ||
		progress.Complete || len(progress.Files) != 2 || progress.Files[0].Offset != appartifact.ChunkBytes {
		t.Fatalf("unexpected resumed status %s: %v", output.Bytes(), err)
	}
	if _, err := local.Verify(ctx, org.ID, spec); err == nil {
		t.Fatal("incomplete upload was mountable")
	}
	artifactAPI := artifactClient{server.Client(), server.URL + "/v1/orgs/" + org.ID + "/apps/" + spec.Name + "/artifacts", owner}
	if err := artifactAPI.request(ctx, http.MethodPut, "/"+id+"/files/0", weights[:appartifact.ChunkBytes], 0, nil); err == nil || !strings.Contains(err.Error(), "HTTP 409") {
		t.Fatalf("stale chunk offset: %v", err)
	}
	deploy := []string{"app", "deploy", "--org", org.ID, "--spec", specPath, "--image-proof", proofPath}
	if err := run(append(deploy, "--artifact", id)); err == nil || !strings.Contains(err.Error(), "409") {
		t.Fatalf("incomplete artifact reuse: %v", err)
	}
	t.Setenv("SEMA_API_KEY", outsider)
	if err := runArtifact("status", statusArgs, io.Discard); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Fatalf("foreign artifact status: %v", err)
	}
	t.Setenv("SEMA_API_KEY", owner)
	// Change only the remainder. Completion should reject it and reset the affected file.
	weights[len(weights)-1] ^= 1
	write(weightsPath, weights)
	if err := runArtifact("upload", upload, io.Discard); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("wrong bytes were not refused: %v", err)
	}
	weights[len(weights)-1] ^= 1
	write(weightsPath, weights)
	output.Reset()
	if err := runArtifact("upload", upload, &output); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(output.Bytes(), &progress); err != nil || !progress.Complete || progress.ID != id {
		t.Fatalf("unexpected completed status %s: %v", output.Bytes(), err)
	}
	if report := readReport(); report.Outcome != "complete" || !report.Complete || report.AcceptedBytes != int64(len(weights)) {
		t.Fatalf("completed CLI receipt: %+v", report)
	}
	if err := runArtifact("upload", upload, io.Discard); err != nil {
		t.Fatal(err)
	}
	if report := readReport(); !report.InitialComplete || report.AcceptedBytes != 0 || report.PutAttempts != 0 {
		t.Fatalf("unchanged CLI receipt: %+v", report)
	}
	payload, err := local.Verify(ctx, org.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(payload, "weights")); err != nil || !bytes.Equal(got, weights) {
		t.Fatal("worker verification did not resolve the exact bundle")
	}
	if err := run(append(deploy, "--artifact", strings.Repeat("f", 64))); err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("mismatched artifact ID: %v", err)
	}
	if err := run(append(deploy, "--artifact", id)); err != nil {
		t.Fatal(err)
	}
	stage := []string{"deployment", "stage", "--org", org.ID, "--spec", specPath, "--artifact", id, "--image-proof", proofPath, "--idempotency-key", "reuse-artifact"}
	if err := run(stage); err != nil {
		t.Fatal(err)
	}
	ops, err := store.OrgDeployments(ctx, owner, org.ID, spec.Name)
	if err != nil || len(ops) != 1 {
		t.Fatalf("staged operations %v: %v", ops, err)
	}
	revision, err := store.OrgRevision(ctx, owner, org.ID, spec.Name, ops[0].RevisionID)
	if err != nil || revision.Artifacts == nil {
		t.Fatalf("staged revision did not bind the manifest: %v", err)
	}
	if got, err := revision.Artifacts.Digest(); err != nil || got != id {
		t.Fatalf("staged artifact %q, want %q: %v", got, id, err)
	}
}

func TestLargeArtifactGrantsReadFromStdinAndPreparationAPI(t *testing.T) {
	// The maximum bundle needs 2048 parts for one file. Supported long version
	// identifiers make its grant metadata exceed both former CLI input limits.
	grants := []appartifact.ObjectGrant{{Parts: make([]appartifact.ObjectGrant, 2048)}}
	for i := range grants[0].Parts {
		grants[0].Parts[i] = appartifact.ObjectGrant{URL: "https://store.example/part?versionId=" + strings.Repeat("v", 1024), Version: strings.Repeat("v", 1024)}
	}
	raw, err := json.Marshal(grants)
	if err != nil || len(raw) <= 4<<20 {
		t.Fatal("fixture must exceed former grant response cap", err)
	}
	got, err := readObjectGrants(bytes.NewReader(raw))
	if err != nil || len(got[0].Parts) != 2048 {
		t.Fatal("grant stdin", err)
	}
	var oversized atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if oversized.Load() {
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": strings.Repeat("x", appartifact.ArtifactGrantJSONLimit)})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": grants})
	}))
	defer server.Close()
	api := artifactClient{http: server.Client(), base: server.URL}
	for _, path := range []string{"/input", "/artifacts"} {
		got = nil
		if err := api.request(t.Context(), http.MethodPost, path, nil, -1, &got); err != nil || len(got[0].Parts) != 2048 {
			t.Fatal("preparation grants", path, err)
		}
	}
	if _, err := readObjectGrants(strings.NewReader(strings.Repeat(" ", appartifact.ArtifactGrantJSONLimit+1))); err == nil {
		t.Fatal("accepted oversized grant stdin")
	}
	if err := api.request(t.Context(), http.MethodGet, "/status", nil, -1, &got); err == nil {
		t.Fatal("ordinary response cap widened")
	}
	oversized.Store(true)
	for _, path := range []string{"/input", "/artifacts"} {
		var data json.RawMessage
		if err := api.request(t.Context(), http.MethodPost, path, nil, -1, &data); err == nil {
			t.Fatal("accepted oversized valid JSON grant reply", path)
		}
	}
}
