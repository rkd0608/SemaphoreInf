package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/jackc/pgx/v5" //nolint:depguard // test fixture opens a private schema

	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// fakeObjectStore serves versioned objects path-style, the way S3 answers both the SDK's
// GetObject and a presigned GET. Each body is written slowly so a download spans several
// progress reports.
type fakeObjectStore struct {
	mu      sync.Mutex
	objects map[string][]byte
}

func (f *fakeObjectStore) put(key string, body []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[key] = body
}

func (f *fakeObjectStore) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	body, ok := f.objects[strings.TrimPrefix(r.URL.Path, "/")]
	f.mu.Unlock()
	if r.Method != http.MethodGet || !ok {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code></Error>`))
		return
	}
	w.Header().Set("X-Amz-Version-Id", "v1")
	w.Header().Set("Content-Length", fmt.Sprint(len(body)))
	flusher, _ := w.(http.Flusher)
	for len(body) > 0 {
		n := min(len(body), 64<<10)
		if _, err := w.Write(body[:n]); err != nil {
			return
		}
		if flusher != nil {
			flusher.Flush()
		}
		body = body[n:]
		time.Sleep(10 * time.Millisecond)
	}
}

// The worker's real download path (prepareWorkerArtifactFrom: grants, parallel download,
// progress reports, verification) runs against a test API backed by Postgres, and the app's
// runtime status shows the allocation's weight download before the weights are verified.
func TestPgWorkerWeightDownloadShowsProgressInStatus(t *testing.T) {
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to run the worker weight download against Postgres")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	schema := fmt.Sprintf("weight_progress_%d", time.Now().UnixNano())
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(context.WithoutCancel(ctx), "DROP SCHEMA "+schema+" CASCADE") }()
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
	owner, _, err := store.IssueLocalIdentity(ctx, "weights-owner", "weights@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Weight progress")
	if err != nil {
		t.Fatal(err)
	}

	// An exact revision with two weight files.
	spec, err := appspec.Load("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	proofRaw, err := os.ReadFile("../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var proof appspec.ImageProof
	if err := json.Unmarshal(proofRaw, &proof); err != nil {
		t.Fatal(err)
	}
	hash := func(data []byte) string { return fmt.Sprintf("sha256:%x", sha256.Sum256(data)) }
	spec.Image = "python@" + hash(proof.Root)
	files := map[string][]byte{
		"model-00001.safetensors": bytes.Repeat([]byte{0x51}, 1<<20),
		"model-00002.safetensors": bytes.Repeat([]byte{0x52}, 1<<20+7),
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot}
	for path, data := range files {
		spec.Artifacts.Files = append(spec.Artifacts.Files, appspec.ArtifactFile{Path: path, Size: int64(len(data)), SHA256: hash(data)})
	}
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	specDigest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	deployed, err := store.DeployOrgAppWithImageProof(ctx, owner, org.ID, spec.Name, raw, specDigest, nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	artifactDigest, err := spec.Artifacts.Digest()
	if err != nil {
		t.Fatal(err)
	}
	// The API already verified this revision's weights (ADR-141).
	if _, err := conn.Exec(ctx, `INSERT INTO `+schema+`.app_org_artifact_preparation
 (org_id,app,revision_id,job_id,token_hash,spec_sha256,artifact_sha256,expires_at,prepared_at)
 VALUES ($1,$2,$3,'prep_fixture','hash_fixture',$4,$5,now(),now())`,
		org.ID, spec.Name, deployed.ActiveRevision, specDigest, artifactDigest); err != nil {
		t.Fatal(err)
	}

	// One prepared worker, enrolled and joined as a real worker would be.
	provider := &weightFixtureProvider{}
	allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: store, Provider: provider, Cluster: "c1", ID: "ctl", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	allocation, err := allocator.AllocatePreparedRevision(ctx, org.ID, spec.Name, deployed.ActiveRevision, 1)
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := store.NewWorkerChallenge(ctx, allocation.ID, "fixture-public-key")
	if err != nil {
		t.Fatal(err)
	}
	route := appdir.WorkerRoute{Host: "10.0.0.9", IngressPort: 18443}
	credential, err := store.RedeemWorkerChallenge(ctx, challenge, route)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (appdir.PreparedWorkerDirectory{Store: store, WorkerToken: credential.Token}).
		Join(ctx, appdir.KindAgent, allocation.ID, route.Host, time.Minute); err != nil {
		t.Fatal(err)
	}

	// The org's object store holds the completed bundle.
	objects := &fakeObjectStore{objects: map[string][]byte{}}
	s3Server := httptest.NewServer(objects)
	defer s3Server.Close()
	prefix, err := appartifact.ObjectPrefix(org.ID, spec.Name, *spec.Artifacts)
	if err != nil {
		t.Fatal(err)
	}
	canonical := spec.Artifacts.Canonical().Files
	versions := make([]string, len(canonical))
	for i, file := range canonical {
		objects.put("bucket/"+prefix+"files/"+file.Path, files[file.Path])
		versions[i] = "v1"
	}
	receipt, _ := json.Marshal(map[string]any{"prefix": prefix, "versions": versions})
	objects.put("bucket/"+prefix+"complete.json", receipt)
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: aws.String(s3Server.URL), UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "fixture", SecretAccessKey: "fixture"}, nil
		}),
	})
	objectStore, err := appartifact.NewObjectStore(client, "bucket")
	if err != nil {
		t.Fatal(err)
	}

	// A test API with the worker routes the prepared worker calls, backed by the store.
	reply := func(w http.ResponseWriter, data any, err error) {
		w.Header().Set("Content-Type", "application/json")
		if err != nil {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": false, "error": err.Error()})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": data})
	}
	token := func(r *http.Request) string { return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") }
	var progressPosts sync.Map
	root := "/v1/worker-enrollment/{allocation}"
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+root+"/artifacts", func(w http.ResponseWriter, r *http.Request) {
		input, err := store.WorkerArtifactAccess(r.Context(), r.PathValue("allocation"), token(r))
		var grants []appartifact.ObjectGrant
		if err == nil {
			grants, err = objectStore.DownloadGrantsUntil(r.Context(), input.Organization, input.App, *spec.Artifacts, input.ExpiresAt)
		}
		if err == nil {
			err = store.MarkWorkerArtifactGrantsIssued(r.Context(), input.Allocation, token(r))
		}
		reply(w, appapi.WorkerArtifactDelivery{WorkerArtifactInput: input, Grants: grants}, err)
	})
	mux.HandleFunc("POST "+root+"/artifacts/progress", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			DownloadedBytes int64 `json:"downloaded_bytes"`
			TotalBytes      int64 `json:"total_bytes"`
		}
		err := json.NewDecoder(r.Body).Decode(&body)
		if err == nil {
			err = store.RecordWorkerWeightProgress(r.Context(), r.PathValue("allocation"), token(r), body.DownloadedBytes, body.TotalBytes)
		}
		progressPosts.Store(body.DownloadedBytes, err)
		reply(w, nil, err)
	})
	mux.HandleFunc("POST "+root+"/artifacts/verified", func(w http.ResponseWriter, r *http.Request) {
		var result appdir.ArtifactPreparationResult
		err := json.NewDecoder(r.Body).Decode(&result)
		if err == nil {
			err = store.RecordWorkerArtifactVerification(r.Context(), r.PathValue("allocation"), token(r), result)
		}
		reply(w, nil, err)
	})
	api := httptest.NewServer(mux)
	defer api.Close()

	previous := weightProgressInterval
	weightProgressInterval = 25 * time.Millisecond
	defer func() { weightProgressInterval = previous }()
	workerDir := filepath.Join(t.TempDir(), "worker-store")
	if err := os.Mkdir(workerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := appartifact.OpenLocal(workerDir)
	if err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		digest string
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		worker := artifactClient{http: api.Client(), base: api.URL + "/v1/worker-enrollment/" + allocation.ID, token: credential.Token}
		digest, err := prepareWorkerArtifactFrom(ctx, local, allocation.ID, worker, nil)
		done <- outcome{digest, err}
	}()

	var total int64
	for _, data := range files {
		total += int64(len(data))
	}
	var midway bool
	var result outcome
	for finished := false; !finished; {
		select {
		case result = <-done:
			finished = true
		case <-time.After(20 * time.Millisecond):
		}
		status, err := store.OrgAppRuntimeStatus(ctx, owner, org.ID, spec.Name)
		if err != nil || status.Runtime == nil {
			t.Fatalf("runtime status: %v", err)
		}
		for _, a := range status.Runtime.Allocations {
			if a.AllocationID == allocation.ID && a.Weights != nil && a.Weights.TotalBytes == total &&
				a.Weights.DownloadedBytes > 0 && a.Weights.DownloadedBytes < total {
				midway = true
			}
		}
	}
	if result.err != nil || result.digest != artifactDigest {
		t.Fatalf("worker download: %q %v", result.digest, result.err)
	}
	progressPosts.Range(func(downloaded, err any) bool {
		if err != nil {
			t.Errorf("progress report of %v bytes refused: %v", downloaded, err)
		}
		return true
	})
	if !midway {
		t.Fatal("status never showed the weight download in progress")
	}
	status, err := store.OrgAppRuntimeStatus(ctx, owner, org.ID, spec.Name)
	if err != nil || status.Runtime == nil || len(status.Runtime.Allocations) != 1 {
		t.Fatalf("final status: %v", err)
	}
	if w := status.Runtime.Allocations[0].Weights; w == nil || w.DownloadedBytes != total || w.TotalBytes != total {
		t.Fatalf("final weight progress %+v", w)
	}
}

type weightFixtureProvider struct{}

func (weightFixtureProvider) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, appdir.ErrNotCreated
}

func (weightFixtureProvider) PreparedWorkerCapabilities() appdir.PreparedWorkerCapabilities {
	return appdir.PreparedWorkerCapabilities{VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true}
}

func (weightFixtureProvider) CreatePreparedRevision(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{Ref: "weights-fixture"}, nil
}

func (weightFixtureProvider) List(context.Context, string) ([]appdir.ProviderResource, error) {
	return nil, nil
}

func (weightFixtureProvider) Terminate(context.Context, string) error { return nil }
