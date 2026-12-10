package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/registry"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/buildworker"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// A GPU spec is data here: no GPU or customer image is executed. Real local
// MinIO verifies upload, immutable grants, downloaded bytes and preparation.
func TestPgManagedBuildWeightsOnMinIO(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	fixture := newHostedArtifactFixture(t, ctx)
	store, api := fixture.store, fixture.server
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	payload := []byte("remote build verified weights")
	spec, _ := preparedEchoSpec(t, payload)
	spec.GPU.Type, spec.GPU.Count = "H100", 1
	uploaded := fixture.uploadArtifact(spec.Name, *spec.Artifacts, payload)
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	sourceRoot, prepRoot, project := t.TempDir(), t.TempDir(), t.TempDir()
	os.Chmod(sourceRoot, 0o700)
	os.Chmod(prepRoot, 0o700)
	os.WriteFile(filepath.Join(project, "Dockerfile"), []byte("FROM scratch\nCOPY Dockerfile /source\n"), 0o600)
	source, err := buildsource.Capture(ctx, project, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	var archive bytes.Buffer
	digest, err := source.WriteArchive(ctx, &archive)
	if err != nil {
		t.Fatal(err)
	}
	distribution := httptest.NewServer(registry.New(registry.Logger(log.New(io.Discard, "", 0))))
	defer distribution.Close()
	layout := appregistry.Layout{Registry: strings.TrimPrefix(distribution.URL, "http://"), Prefix: "sema"}
	issuer, err := appregistry.NewStaticIssuer(layout, "fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	executor := &supervisorExecutor{}
	for _, enable := range []func() error{
		func() error { return api.EnableHostedManagedBuilds(sourceRoot) },
		func() error { return api.EnableLocalBuildExecutor(executor) },
		func() error { return api.EnableRegistryPush(issuer, layout) }, api.EnableLocalBuildTransfers,
		func() error { return api.EnableManagedBuildPreparations(prepRoot, 1<<20) },
	} {
		if err := enable(); err != nil {
			t.Fatal(err)
		}
	}
	configSHA := "sha256:" + strings.Repeat("a", 64)
	api.ConfigureBuildServiceIdentity(configSHA, "sha256:"+strings.Repeat("b", 64), "fixture", "ami-fixture", "us-east-1", "012345678901")
	handler := api.Handler()
	post := func(path, token string, body any, want int, result any) {
		t.Helper()
		encoded, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Idempotency-Key", "missing-artifact")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, req)
		if response.Code != want {
			t.Fatalf("%s returned %d want %d: %s", path, response.Code, want, response.Body.String())
		}
		if result != nil {
			var envelope struct{ Data json.RawMessage }
			if json.Unmarshal(response.Body.Bytes(), &envelope) != nil || json.Unmarshal(envelope.Data, result) != nil {
				t.Fatal("invalid response")
			}
		}
	}
	route := "/v1/orgs/" + fixture.org.ID + "/apps/" + spec.Name + "/deploy-operations"
	request := appdir.BuildSourceRequest{Source: source.Manifest(), Spec: raw, ArtifactID: uploaded.ID, BuildConfigSHA256: configSHA}
	wrongConfig := request
	wrongConfig.BuildConfigSHA256 = "sha256:" + strings.Repeat("f", 64)
	post(route+"/source", fixture.writer.Token, wrongConfig, http.StatusConflict, nil)
	// Registration's grant identity is required even if objects exist.
	missing := request
	missing.ArtifactID = ""
	post(route+"/source", fixture.writer.Token, missing, http.StatusBadRequest, nil)
	// Register the exact hosted intent through the authenticated HTTP boundary.
	registerRequest := httptest.NewRequest(http.MethodPost, route+"/source", nil)
	body, _ := json.Marshal(request)
	registerRequest.Body = io.NopCloser(bytes.NewReader(body))
	registerRequest.Header.Set("Authorization", "Bearer "+fixture.writer.Token)
	registerRequest.Header.Set("Idempotency-Key", "hosted-model-build")
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, registerRequest)
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("hosted source registration: %d %s", recorder.Code, recorder.Body.String())
	}
	var registered struct{ Data appdir.OrgManagedDeployment }
	if json.Unmarshal(recorder.Body.Bytes(), &registered) != nil {
		t.Fatal("invalid operation")
	}
	op := registered.Data
	var grant appdir.BuildSourceUpload
	post(route+"/"+op.ID+"/source-upload", fixture.writer.Token, appdir.BuildSourceUploadRequest{ArchiveSHA256: digest, ArchiveBytes: int64(archive.Len())}, 200, &grant)
	uploadEndpoint := httptest.NewTLSServer(handler)
	defer uploadEndpoint.Close()
	upload, _ := http.NewRequestWithContext(ctx, http.MethodPut, uploadEndpoint.URL+"/v1/build-source-uploads/"+grant.ID, bytes.NewReader(archive.Bytes()))
	upload.Header.Set("Authorization", "Bearer "+grant.Token)
	response, err := uploadEndpoint.Client().Do(upload)
	if err != nil {
		t.Fatal(err)
	}
	io.Copy(io.Discard, response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatal("source upload", response.StatusCode)
	}
	if work, err := store.PendingBuildWork(ctx, "foreign-profile"); err != nil || len(work) != 0 {
		t.Fatal("foreign build profile saw queued work", work, err)
	}
	pending, err := store.PendingBuildWork(ctx, configSHA)
	if err != nil || len(pending) != 1 {
		t.Fatal("pinned build profile lost its work", pending, err)
	}
	if _, err := store.ClaimBuildJobForConfig(ctx, pending[0].ID, "foreign-profile"); err == nil {
		t.Fatal("foreign profile claimed a build")
	}
	if found, err := store.ManagedDeploymentByKey(ctx, fixture.writer.Token, fixture.org.ID, spec.Name, "hosted-model-build"); err != nil || found.ID != op.ID || found.BuildConfigSHA256 != configSHA {
		t.Fatal("operation-key recovery lost its bound profile", found, err)
	}
	transfer := httptest.NewServer(api.BuildTransferHandler())
	defer transfer.Close()
	export, _, _ := publicationArchive(t)
	guest := supervisorGuest(func(ctx context.Context, _ appdir.BuildJob, _ appdir.BuildExecution, grant buildworker.Transfer, logs io.Writer) error {
		_, err := logs.Write([]byte("build without model bytes or registry credentials\n"))
		if err != nil {
			return err
		}
		if os.Getenv("SEMA_TEST_BUILDCTL") != "" {
			scratch := t.TempDir()
			os.Chmod(scratch, 0o700)
			_, err := buildworker.BuildAndUpload(ctx, grant, buildworker.Request{Buildctl: os.Getenv("SEMA_TEST_BUILDCTL"), BuildctlSHA256: os.Getenv("SEMA_TEST_BUILDCTL_SHA256"), Socket: os.Getenv("SEMA_TEST_BUILDKIT_SOCKET")}, scratch, logs)
			return err
		}
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL+"/output", bytes.NewReader(export))
		req.Header.Set("Authorization", "Bearer "+grant.OutputToken)
		req.Header.Set("X-Archive-SHA256", fmt.Sprintf("sha256:%x", sha256.Sum256(export)))
		response, err := http.DefaultClient.Do(req)
		if err != nil {
			return err
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusCreated {
			return fmt.Errorf("export %d", response.StatusCode)
		}
		return nil
	})
	bg, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		if err := api.RunBuildSupervisor(bg, guest, transfer.URL); err != nil {
			t.Error(err)
		}
	}()
	defer func() { stop(); <-stopped }()
	db, err := pgx.Connect(ctx, fixture.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	wait := func(check func() bool) {
		t.Helper()
		for ctx.Err() == nil {
			if check() {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatal("managed weight condition timed out")
	}
	var adopted appdir.OrgApp
	wait(func() bool {
		adopted, err = store.OrgApp(ctx, fixture.owner, fixture.org.ID, spec.Name)
		return err == nil && adopted.ActiveRevision != ""
	})
	var revision []byte
	if err := db.QueryRow(ctx, "SELECT spec FROM app_org_revisions WHERE revision_id=$1", adopted.ActiveRevision).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	var actual struct {
		GPU struct {
			Type  string
			Count int
		}
		Artifacts any
	}
	if json.Unmarshal(revision, &actual) != nil || actual.GPU.Type != "H100" || actual.GPU.Count != 1 || actual.Artifacts == nil || adopted.ResolvedImage == nil {
		t.Fatal("publication dropped GPU/weight intent", string(revision))
	}
	if work, err := store.PendingManagedBuildPreparations(ctx); err != nil || len(work) != 1 || work[0].Revision != adopted.ActiveRevision {
		t.Fatal("preparation is not durable", work, err)
	}
	// No client has to stay connected. Preparation runs from the durable parent.
	prepared := make(chan struct{})
	go func() { defer close(prepared); api.RunManagedBuildPreparations(bg) }()
	defer func() { stop(); <-prepared }()
	wait(func() bool {
		var complete bool
		_ = db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_org_artifact_preparation WHERE revision_id=$1 AND artifact_sha256=$2 AND prepared_at IS NOT NULL)", adopted.ActiveRevision, uploaded.ID).Scan(&complete)
		return complete
	})
	wait(func() bool { entries, err := os.ReadDir(prepRoot); return err == nil && len(entries) == 0 })
	if executor.starts.Load() != 1 {
		t.Fatal("weight preparation relaunched the build VM")
	}
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		loopback := httptest.NewServer(api.Handler())
		defer loopback.Close()
		cliProject := t.TempDir()
		weights := filepath.Join(cliProject, "weights")
		os.Mkdir(weights, 0o700)
		os.WriteFile(filepath.Join(weights, "weights"), payload, 0o600)
		os.WriteFile(filepath.Join(weights, "zero"), nil, 0o600)
		spec.Name = "cli-remote"
		spec.GPU.Count = 0
		spec.GPU.Type = ""
		body, _ := json.Marshal(spec)
		os.WriteFile(filepath.Join(cliProject, "app.json"), body, 0o600)
		os.WriteFile(filepath.Join(cliProject, "Dockerfile"), []byte("FROM scratch\nCOPY Dockerfile /source\n"), 0o600)
		emptyPath := t.TempDir()
		run := func(args ...string) ([]byte, error) {
			command := exec.CommandContext(ctx, binary, args...)
			command.Dir = cliProject
			command.Env = append(os.Environ(), "SEMA_CONFIG_DIR="+t.TempDir(), "PATH="+emptyPath, "SEMA_REGISTRY=", "SEMA_API_URL="+loopback.URL, "SEMA_API_KEY="+fixture.writer.Token)
			var out bytes.Buffer
			command.Stdout = &out
			command.Stderr = &out
			err := command.Run()
			return out.Bytes(), err
		}
		if out, err := run("deploy", "--remote-build", "--org", fixture.org.ID, "--timeout", "1s"); err == nil {
			t.Fatal("first CLI wait unexpectedly completed", string(out))
		}
		receipts, _ := filepath.Glob(filepath.Join(cliProject, ".sema", "remote-deployments", "*.json"))
		if len(receipts) != 1 {
			t.Fatal("compiled CLI lost submission receipt")
		}
		receipt, _ := os.ReadFile(receipts[0])
		var saved struct {
			Operation string `json:"operation_id"`
			Artifact  string `json:"artifact_id"`
		}
		json.Unmarshal(receipt, &saved)
		if saved.Operation == "" || saved.Artifact != uploaded.ID {
			t.Fatal("compiled source/weight receipt missing", string(receipt))
		}
		var app appdir.OrgApp
		wait(func() bool {
			app, err = store.OrgApp(ctx, fixture.owner, fixture.org.ID, spec.Name)
			if err != nil {
				return false
			}
			var prepared bool
			_ = db.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM app_org_artifact_preparation WHERE revision_id=$1 AND prepared_at IS NOT NULL)", app.ActiveRevision).Scan(&prepared)
			return prepared
		})
		// A trusted fixture agent reports readiness; no customer image is executed.
		member, err := store.Join(ctx, appdir.KindAgent, "remote-cli-readiness", "127.0.0.1", time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		directory := appdir.LocalRolloutDirectory{Store: store, App: spec.Name}
		_, _, ok, err := directory.ClaimSlot(ctx, member, appdir.SlotClaim{ReplicaID: "remote-cli-ready", Host: "127.0.0.1", Port: 8765})
		if err != nil || !ok {
			t.Fatal("fixture readiness claim", ok, err)
		}
		if err := directory.Transition(ctx, member, "remote-cli-ready", appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
		if err := store.ReconcileManagedDeployments(ctx); err != nil {
			t.Fatal(err)
		}
		if out, err := run("deploy", "--remote-build", "--org", fixture.org.ID, "--timeout", "5s"); err != nil || !bytes.Contains(out, []byte("Live revision:")) {
			t.Fatal("compiled CLI did not recover the ready weighted release", err, string(out))
		}
		if executor.starts.Load() != 2 {
			t.Fatal("compiled CLI recovery duplicated a build", executor.starts.Load())
		}
	}
}
