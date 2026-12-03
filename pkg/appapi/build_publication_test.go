package appapi

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/registry"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/empty"
	"github.com/google/go-containerregistry/pkg/v1/layout"
	"github.com/google/go-containerregistry/pkg/v1/mutate"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/tarball"
	"github.com/google/go-containerregistry/pkg/v1/types"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/buildexport"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/buildworker"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type publicationExecutor struct{}

func (publicationExecutor) Start(_ context.Context, _ appdir.BuildJob, id string) (appdir.BuildExecutionObservation, error) {
	return appdir.BuildExecutionObservation{AttemptID: id, State: "running", Handle: id}, nil
}

func (publicationExecutor) Inspect(_ context.Context, id string) (appdir.BuildExecutionObservation, error) {
	return appdir.BuildExecutionObservation{AttemptID: id, State: "running", Handle: id}, nil
}

func (publicationExecutor) Stop(_ context.Context, id string) (appdir.BuildExecutionObservation, error) {
	return appdir.BuildExecutionObservation{AttemptID: id, State: "stopped", Handle: id}, nil
}

func publicationArchive(t *testing.T) ([]byte, string, string) {
	t.Helper()
	imagePath := t.TempDir()
	imageLayout, err := layout.Write(imagePath, empty.Index)
	if err != nil {
		t.Fatal(err)
	}
	config, err := empty.Image.ConfigFile()
	if err != nil {
		t.Fatal(err)
	}
	config.OS, config.Architecture = "linux", "amd64"
	config.RootFS.Type = "layers"
	image, err := mutate.ConfigFile(mutate.ConfigMediaType(mutate.MediaType(empty.Image, types.OCIManifestSchema1), types.OCIConfigJSON), config)
	if err != nil {
		t.Fatal(err)
	}
	var layerBytes bytes.Buffer
	layerTar := tar.NewWriter(&layerBytes)
	if err := layerTar.WriteHeader(&tar.Header{Name: "fixture.txt", Mode: 0o644, Size: 7}); err != nil {
		t.Fatal(err)
	}
	if _, err := layerTar.Write([]byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := layerTar.Close(); err != nil {
		t.Fatal(err)
	}
	layer, err := tarball.LayerFromReader(&layerBytes, tarball.WithMediaType(types.OCILayer))
	if err != nil {
		t.Fatal(err)
	}
	image, err = mutate.AppendLayers(image, layer)
	if err != nil {
		t.Fatal(err)
	}
	if err := imageLayout.AppendImage(image); err != nil {
		t.Fatal(err)
	}
	digest, err := image.Digest()
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	writer := tar.NewWriter(&archive)
	if err := writer.AddFS(os.DirFS(imagePath)); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return archive.Bytes(), fmt.Sprintf("sha256:%x", sha256.Sum256(archive.Bytes())), digest.String()
}

func TestVerifyOCIExportFixture(t *testing.T) {
	archive, sha, manifest := publicationArchive(t)
	verified, err := buildexport.Verify(t.Context(), bytes.NewReader(archive), t.TempDir(), sha)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = verified.Close() }()
	if receipt := verified.Receipt(); receipt.ManifestSHA256 != manifest || receipt.Blobs != 3 || receipt.ArchiveBytes != int64(len(archive)) {
		t.Fatal("receipt does not identify the verified image", receipt)
	}
}

func transferBuildWorkerArchive(t *testing.T, ctx context.Context, worker, endpoint, storage string, job appdir.BuildJob, transfer appdir.BuildTransfer) ([]byte, string, string) {
	t.Helper()
	grant, err := json.Marshal(buildworker.Transfer{URL: endpoint, SourceSHA256: job.SourceSHA256,
		SourceToken: transfer.SourceToken, OutputToken: transfer.OutputToken, ExpiresAt: transfer.ExpiresAt})
	if err != nil {
		t.Fatal(err)
	}
	scratch := t.TempDir()
	if err := os.Chmod(scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, worker, "build-worker", "--transfer-stdin", "--scratch", scratch,
		"--buildctl", os.Getenv("SEMA_TEST_BUILDCTL"),
		"--buildctl-sha256", os.Getenv("SEMA_TEST_BUILDCTL_SHA256"), "--socket", os.Getenv("SEMA_TEST_BUILDKIT_SOCKET"))
	cmd.Stdin = bytes.NewReader(grant)
	var buildLog bytes.Buffer
	cmd.Stderr = &buildLog
	result, err := cmd.Output()
	if err != nil {
		t.Fatalf("BuildKit guest transfer failed: %v\n%s", err, buildLog.String())
	}
	if bytes.Contains(result, []byte(transfer.SourceToken)) || bytes.Contains(result, []byte(transfer.OutputToken)) ||
		bytes.Contains(buildLog.Bytes(), []byte(transfer.SourceToken)) || bytes.Contains(buildLog.Bytes(), []byte(transfer.OutputToken)) {
		t.Fatal("guest exposed an attempt credential")
	}
	var receipt buildworker.TransferReceipt
	if err := json.Unmarshal(result, &receipt); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
		t.Fatal("guest transfer left scratch behind", err)
	}
	archive, err := os.ReadFile(filepath.Join(storage, transfer.ID+".output"))
	if err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("sha256:%x", sha256.Sum256(archive))
	if receipt.ArchiveBytes != int64(len(archive)) || receipt.ArchiveSHA256 != digest {
		t.Fatal("guest receipt did not match the stored export", receipt)
	}
	verified, err := buildexport.Verify(ctx, bytes.NewReader(archive), t.TempDir(), digest)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = verified.Close() }()
	t.Logf("BuildKit guest transferred source %s and exported %s", job.SourceSHA256, verified.Receipt().ManifestSHA256)
	return archive, digest, verified.Receipt().ManifestSHA256
}

func TestVerifyOCIExportRejectsInvalidArchive(t *testing.T) {
	archive, _, _ := publicationArchive(t)
	for _, test := range []struct {
		name string
		edit func(*testing.T, *tar.Header, []byte) []byte
	}{
		{"traversal", func(_ *testing.T, h *tar.Header, b []byte) []byte { h.Name = "../index.json"; return b }},
		{"symlink", func(_ *testing.T, h *tar.Header, _ []byte) []byte {
			h.Typeflag = tar.TypeSymlink
			h.Linkname = "target"
			return nil
		}},
		{"foreign platform", func(t *testing.T, _ *tar.Header, b []byte) []byte {
			var index v1.IndexManifest
			if err := json.Unmarshal(b, &index); err != nil {
				t.Fatal(err)
			}
			index.Manifests[0].Platform = &v1.Platform{OS: "linux", Architecture: "arm64"}
			raw, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}},
		{"foreign descriptor URL", func(t *testing.T, _ *tar.Header, b []byte) []byte {
			var index v1.IndexManifest
			if err := json.Unmarshal(b, &index); err != nil {
				t.Fatal(err)
			}
			index.Manifests[0].URLs = []string{"https://example.invalid/blob"}
			raw, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			return raw
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var mutated bytes.Buffer
			reader, writer := tar.NewReader(bytes.NewReader(archive)), tar.NewWriter(&mutated)
			for {
				header, err := reader.Next()
				if err == io.EOF {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(reader)
				if err != nil {
					t.Fatal(err)
				}
				if header.Name == "index.json" {
					body = test.edit(t, header, body)
					header.Size = int64(len(body))
				}
				if err := writer.WriteHeader(header); err != nil {
					t.Fatal(err)
				}
				if _, err := writer.Write(body); err != nil {
					t.Fatal(err)
				}
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			scratch := t.TempDir()
			sha := fmt.Sprintf("sha256:%x", sha256.Sum256(mutated.Bytes()))
			if verified, err := buildexport.Verify(t.Context(), &mutated, scratch, sha); err == nil || verified != nil {
				t.Fatal("invalid export was verified")
			}
			if entries, err := os.ReadDir(scratch); err != nil || len(entries) != 0 {
				t.Fatal("invalid archive left scratch files", entries, err)
			}
		})
	}
}

func TestPgBuildPublicationHandoff(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	if err := store.Migrate(t.Context(), allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
	defer cancel()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(context.Background()) }()
	owner, _, err := store.IssueLocalIdentity(ctx, "publication-owner", "publication-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "build publication")
	if err != nil {
		t.Fatal(err)
	}
	project, storage := t.TempDir(), t.TempDir()
	if err := os.Chmod(storage, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(project, "Dockerfile"), []byte("FROM scratch\nCOPY Dockerfile /build-source\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source, err := buildsource.Capture(ctx, project, "Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	var sourceArchive bytes.Buffer
	sourceDigest, err := source.WriteArchive(ctx, &sourceArchive)
	if err != nil {
		t.Fatal(err)
	}

	var puts atomic.Int32
	var interruptReadback, interruptAfterPush atomic.Bool
	interruptAfterPush.Store(true)
	distribution := registry.New(registry.Logger(log.New(io.Discard, "", 0)))
	registryServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/manifests/build-") {
			switch r.Method {
			case http.MethodGet:
				if interruptReadback.Load() {
					w.WriteHeader(http.StatusForbidden)
					return
				}
			case http.MethodPut:
				puts.Add(1)
				interruptReadback.Store(interruptAfterPush.Load())
			}
		}
		distribution.ServeHTTP(w, r)
	}))
	defer registryServer.Close()
	registryLayout := appregistry.Layout{Registry: strings.TrimPrefix(registryServer.URL, "http://"), Prefix: "sema"}
	issuer, err := appregistry.NewStaticIssuer(registryLayout, "fixture", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	newAPI := func(directory *appdir.Store) (*httptest.Server, *httptest.Server) {
		t.Helper()
		api, err := New(directory, admin, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, enable := range []func() error{
			func() error { return api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)) },
			api.EnableLocalManagedDeployments,
			func() error { return api.EnableLocalBuildSourceUploads(storage) },
			func() error { return api.EnableLocalBuildExecutor(publicationExecutor{}) },
			func() error { return api.EnableRegistryPush(issuer, registryLayout) },
			api.EnableLocalBuildTransfers,
		} {
			if err := enable(); err != nil {
				t.Fatal(err)
			}
		}
		return httptest.NewServer(api.Handler()), httptest.NewServer(api.BuildTransferHandler())
	}
	api, guest := newAPI(store)
	defer api.Close()
	defer guest.Close()
	sendOn := func(server *httptest.Server, method, path, token string, body io.Reader, headers map[string]string, want int) ([]byte, http.Header, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = response.Body.Close() }()
		raw, err := io.ReadAll(response.Body)
		if err != nil || response.StatusCode != want {
			t.Fatalf("%s %s: %d want %d: %s (%v)", method, path, response.StatusCode, want, raw, err)
		}
		return raw, response.Header, response.Trailer
	}
	send := func(method, path, token string, body io.Reader, headers map[string]string, want int) []byte {
		t.Helper()
		raw, _, _ := sendOn(api, method, path, token, body, headers, want)
		return raw
	}
	submit := func(key string, spec json.RawMessage) (appdir.OrgManagedDeployment, appdir.BuildJob, appdir.BuildExecution) {
		t.Helper()
		var target struct{ Name string }
		if err := json.Unmarshal(spec, &target); err != nil {
			t.Fatal(err)
		}
		op, err := store.RegisterBuildSource(ctx, owner, org.ID, target.Name, key, appdir.BuildSourceRequest{Source: source.Manifest(), Spec: spec})
		if err != nil {
			t.Fatal(err)
		}
		upload, err := store.BeginBuildSourceUpload(ctx, owner, org.ID, target.Name, op.ID,
			appdir.BuildSourceUploadRequest{ArchiveSHA256: sourceDigest, ArchiveBytes: int64(sourceArchive.Len())})
		if err != nil {
			t.Fatal(err)
		}
		send(http.MethodPut, "/v1/build-source-uploads/"+upload.ID, upload.Token, bytes.NewReader(sourceArchive.Bytes()), nil, http.StatusOK)
		op, err = store.ManagedDeployment(ctx, owner, org.ID, target.Name, op.ID)
		if err != nil {
			t.Fatal(err)
		}
		job, err := store.ClaimBuildJob(ctx, op.BuildJobID)
		if err != nil {
			t.Fatal(err)
		}
		attempt, err := store.ReconcileBuildExecution(ctx, job.ID, job.Fence, job.Lease, publicationExecutor{}, func(appdir.BuildJob) error { return nil })
		if err != nil {
			t.Fatal(err)
		}
		return op, job, attempt
	}
	initial, job, attempt := submit("first-build", echoSpec(t))
	jobPath := "/v1/operator/build-jobs/" + job.ID
	newGrant := func(job appdir.BuildJob, attempt appdir.BuildExecution, want int) appdir.BuildTransfer {
		t.Helper()
		body, err := json.Marshal(map[string]any{"attempt_id": attempt.AttemptID, "fence": job.Fence, "lease": job.Lease})
		if err != nil {
			t.Fatal(err)
		}
		var result struct{ Data appdir.BuildTransfer }
		if err := json.Unmarshal(send(http.MethodPost, "/v1/operator/build-jobs/"+job.ID+"/transfers", admin, bytes.NewReader(body), nil, want), &result); err != nil {
			t.Fatal(err)
		}
		return result.Data
	}
	grant := newGrant(job, attempt, http.StatusCreated)
	if grant.ID == "" || grant.JobID != job.ID || grant.AttemptID != attempt.AttemptID || grant.Fence != job.Fence || grant.SourceToken == "" || grant.OutputToken == "" {
		t.Fatal("transfer did not bind its separate rights to the exact attempt")
	}
	if replay := newGrant(job, attempt, http.StatusOK); replay.ID != grant.ID || replay.SourceToken != "" || replay.OutputToken != "" {
		t.Fatal("grant replay minted new permissions")
	}
	guestPath := "/v1/build-transfers/" + grant.ID
	send(http.MethodGet, guestPath+"/manifest", grant.SourceToken, nil, nil, http.StatusNotFound)
	sendOn(guest, http.MethodGet, guestPath+"/manifest", grant.OutputToken, nil, nil, http.StatusUnauthorized)
	sendOn(guest, http.MethodGet, "/v1/build-transfers/btx_"+strings.Repeat("0", 64)+"/manifest", grant.SourceToken, nil, nil, http.StatusUnauthorized)
	manifestJSON, manifestHeaders, _ := sendOn(guest, http.MethodGet, guestPath+"/manifest", grant.SourceToken, nil, nil, http.StatusOK)
	var guestManifest struct{ Data buildsource.Manifest }
	if err := json.Unmarshal(manifestJSON, &guestManifest); err != nil {
		t.Fatal(err)
	}
	if digest, err := guestManifest.Data.Digest(); err != nil || digest != job.SourceSHA256 || manifestHeaders.Get("X-Source-SHA256") != job.SourceSHA256 {
		t.Fatal("guest manifest differed from the admitted source", digest, err)
	}
	guestArchive, archiveHeaders, trailers := sendOn(guest, http.MethodGet, guestPath+"/source", grant.SourceToken, nil, nil, http.StatusOK)
	if archiveHeaders.Get("X-Source-SHA256") != job.SourceSHA256 || trailers.Get("X-Archive-SHA256") != sourceDigest || !bytes.Equal(guestArchive, sourceArchive.Bytes()) {
		t.Fatal("guest source stream did not preserve archive identity")
	}
	if _, err := buildsource.Extract(ctx, t.TempDir(), guestManifest.Data, bytes.NewReader(guestArchive), trailers.Get("X-Archive-SHA256")); err != nil {
		t.Fatal(err)
	}
	var export []byte
	var archiveDigest, manifestDigest string
	worker := os.Getenv("SEMA_TEST_BUILD_WORKER")
	if worker != "" {
		export, archiveDigest, manifestDigest = transferBuildWorkerArchive(t, ctx, worker, guest.URL+guestPath, storage, job, grant)
	} else {
		export, archiveDigest, manifestDigest = publicationArchive(t)
	}
	headers := map[string]string{"X-Build-Fence": strconv.FormatInt(job.Fence, 10), "X-Build-Attempt": attempt.AttemptID,
		"X-Build-Lease": job.Lease, "X-Archive-SHA256": archiveDigest}
	route := jobPath + "/export"
	send(http.MethodPut, route, owner, bytes.NewReader(export), headers, http.StatusUnauthorized)
	headers["X-Build-Attempt"] = "foreign-attempt"
	send(http.MethodPut, route, admin, bytes.NewReader(export), headers, http.StatusConflict)
	headers["X-Build-Attempt"] = attempt.AttemptID
	corrupt := bytes.Clone(export)
	corrupt[512] ^= 1
	send(http.MethodPut, route, admin, bytes.NewReader(corrupt), headers, http.StatusUnprocessableEntity)
	outputHeaders := map[string]string{"X-Archive-SHA256": archiveDigest}
	sendOn(guest, http.MethodPut, guestPath+"/output", grant.SourceToken, bytes.NewReader(export), outputHeaders, http.StatusUnauthorized)
	if worker == "" {
		sendOn(guest, http.MethodPut, guestPath+"/output", grant.OutputToken, bytes.NewReader(export), outputHeaders, http.StatusCreated)
	}
	sendOn(guest, http.MethodPut, guestPath+"/output", grant.OutputToken, bytes.NewReader(export), outputHeaders, http.StatusConflict)
	if puts.Load() != 0 {
		t.Fatal("upload permission reached the registry publisher")
	}
	publish := jobPath + "/transfers/" + grant.ID + "/publish"
	publishBody, err := json.Marshal(map[string]string{"lease": job.Lease})
	if err != nil {
		t.Fatal(err)
	}
	send(http.MethodPost, publish, grant.OutputToken, bytes.NewReader(publishBody), nil, http.StatusUnauthorized)
	send(http.MethodPost, publish, admin, bytes.NewReader(publishBody), nil, http.StatusAccepted)
	if puts.Load() != 1 {
		t.Fatal("verified export did not reach registry once", puts.Load())
	}
	var tag, registeredSource string
	var access bool
	if err := db.QueryRow(ctx, `
SELECT p.tag,p.source_sha256,EXISTS(SELECT 1 FROM app_registry_access a WHERE a.org_id=$2 AND a.app='echo' AND a.expires_at>clock_timestamp())
FROM app_build_publications p WHERE p.job_id=$1 AND p.operation_id=$3 AND p.attempt_id=$4 AND p.published_at IS NULL`,
		job.ID, org.ID, initial.ID, attempt.AttemptID).Scan(&tag, &registeredSource, &access); err != nil || !access || registeredSource != job.SourceSHA256 {
		t.Fatal("publication intent or access missing after uncertain readback", tag, registeredSource, access, err)
	}
	if op, err := store.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil || op.RevisionID != "" || op.Committed {
		t.Fatal("uncertain registry outcome activated a revision", op, err)
	}
	if err := filepath.WalkDir(storage, func(path string, info fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasPrefix(info.Name(), "sema-oci-export-") {
			t.Error("export scratch survived response", path)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reopened, err := appdir.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	api.Close()
	guest.Close()
	api, guest = newAPI(reopened)
	defer api.Close()
	defer guest.Close()
	interruptReadback.Store(false)
	var result struct{ Data appdir.BuildPublication }
	if err := json.Unmarshal(send(http.MethodPost, publish, admin, bytes.NewReader(publishBody), nil, http.StatusOK), &result); err != nil {
		t.Fatal(err)
	}
	pub := result.Data
	if puts.Load() != 1 || pub.OperationID != initial.ID || pub.RevisionID == "" || pub.Receipt.ManifestSHA256 != manifestDigest ||
		pub.Tag != tag || pub.PublishedAt == nil {
		t.Fatal("replacement API did not adopt exact publication", pub, puts.Load())
	}
	app, err := reopened.OrgApp(ctx, owner, org.ID, "echo")
	if err != nil || app.ResolvedImage == nil || app.ActiveRevision != pub.RevisionID ||
		app.ResolvedImage.Reference != registryLayout.Registry+"/sema/"+org.ID+"/echo@"+manifestDigest ||
		app.ResolvedImage.ConfigDigest != pub.Receipt.ConfigSHA256 {
		t.Fatal("incorrect active revision image", app, err)
	}
	if err := reopened.ReconcileBuildJobs(ctx); err != nil {
		t.Fatal(err)
	}
	if stopped, err := reopened.ReconcileBuildExecution(ctx, job.ID, job.Fence, job.Lease, publicationExecutor{}, func(appdir.BuildJob) error { return nil }); err != nil || stopped.State != "stopped" {
		t.Fatal("publication did not trigger attempt cleanup", stopped, err)
	}
	if op, err := reopened.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil || op.State != "running" || op.Reason != "waiting_for_readiness" ||
		op.RevisionID != pub.RevisionID || op.BuildJobID != job.ID || op.SourceSHA256 != job.SourceSHA256 || op.Image != app.ResolvedImage.Reference {
		t.Fatal("confirmed executor cleanup changed readiness", op, err)
	}
	send(http.MethodPut, route, admin, bytes.NewReader(export), headers, http.StatusOK)
	headers["X-Archive-SHA256"] = "sha256:" + strings.Repeat("0", 64)
	send(http.MethodPut, route, admin, bytes.NewReader(export), headers, http.StatusConflict)
	if puts.Load() != 1 {
		t.Fatal("handoff replay wrote registry again", puts.Load())
	}
	// A trusted local readiness report settles the initial parent. A changed
	// spec follows the staging path and leaves the existing active pin alone.
	member, err := reopened.Join(ctx, appdir.KindAgent, "publication-fixture", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	directory := appdir.LocalRolloutDirectory{Store: reopened, App: "echo"}
	rec, _, ok, err := directory.ClaimSlot(ctx, member, appdir.SlotClaim{ReplicaID: "publication-initial", Host: "127.0.0.1", Port: 8765})
	if err != nil || !ok || rec.ResolvedImage == nil || *rec.ResolvedImage != *app.ResolvedImage {
		t.Fatal("worker claim did not receive the published image", rec, ok, err)
	}
	if err := directory.Transition(ctx, member, "publication-initial", appdir.StateStarting, appdir.StateReady); err != nil {
		t.Fatal(err)
	}
	if err := reopened.ReconcileManagedDeployments(ctx); err != nil {
		t.Fatal(err)
	}
	if op, err := reopened.ManagedDeployment(ctx, owner, org.ID, "echo", initial.ID); err != nil || op.State != "succeeded" {
		t.Fatal("readiness did not settle the initial source operation", op, err)
	}
	changedSpec, err := appdir.ParseLocalOrgSpec("echo", echoSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	changedSpec.Health.StartupTimeoutS++
	rawSpec, err := json.Marshal(changedSpec)
	if err != nil {
		t.Fatal(err)
	}
	interruptAfterPush.Store(false)
	staged, nextJob, nextAttempt := submit("changed-build", rawSpec)
	stagedGrant := newGrant(nextJob, nextAttempt, http.StatusCreated)
	stagedOutput := "/v1/build-transfers/" + stagedGrant.ID + "/output"
	sendOn(guest, http.MethodPut, stagedOutput, stagedGrant.OutputToken, bytes.NewReader(corrupt), outputHeaders, http.StatusUnprocessableEntity)
	sendOn(guest, http.MethodPut, stagedOutput, stagedGrant.OutputToken, bytes.NewReader(export), outputHeaders, http.StatusConflict)
	headers = map[string]string{"X-Build-Fence": strconv.FormatInt(nextJob.Fence, 10), "X-Build-Attempt": nextAttempt.AttemptID,
		"X-Build-Lease": nextJob.Lease, "X-Archive-SHA256": archiveDigest}
	route = "/v1/operator/build-jobs/" + nextJob.ID + "/export"
	send(http.MethodPut, route, admin, bytes.NewReader(export), headers, http.StatusOK)
	staged, err = reopened.ManagedDeployment(ctx, owner, org.ID, "echo", staged.ID)
	if err != nil || staged.RolloutID == "" || staged.RevisionID == pub.RevisionID || staged.Committed || staged.Image != app.ResolvedImage.Reference {
		t.Fatal("changed build did not stage the pinned candidate", staged, err)
	}
	if current, err := reopened.OrgApp(ctx, owner, org.ID, "echo"); err != nil || current.ActiveRevision != pub.RevisionID || current.DesiredRevision != staged.RevisionID {
		t.Fatal("unready candidate changed active traffic", current, err)
	}
	if _, err := reopened.CancelManagedDeployment(ctx, owner, org.ID, "echo", staged.ID); err != nil {
		t.Fatal(err)
	}
	if current, err := reopened.OrgApp(ctx, owner, org.ID, "echo"); err != nil || current.ActiveRevision != pub.RevisionID || current.DesiredRevision != pub.RevisionID {
		t.Fatal("candidate cancellation did not restore the active target", current, err)
	}
	if _, err := reopened.ReconcileBuildExecution(ctx, nextJob.ID, nextJob.Fence, nextJob.Lease, publicationExecutor{}, func(appdir.BuildJob) error { return nil }); err != nil {
		t.Fatal(err)
	}
	conflict, conflictJob, conflictAttempt := submit("conflicting-build", rawSpec)
	conflictTag, err := name.NewTag(registryLayout.Registry + "/sema/" + org.ID + "/echo:build-" + conflictAttempt.AttemptID)
	if err != nil {
		t.Fatal(err)
	}
	if err := remote.Write(conflictTag, empty.Image, remote.WithContext(ctx)); err != nil {
		t.Fatal(err)
	}
	writes := puts.Load()
	headers["X-Build-Fence"] = strconv.FormatInt(conflictJob.Fence, 10)
	headers["X-Build-Attempt"], headers["X-Build-Lease"] = conflictAttempt.AttemptID, conflictJob.Lease
	send(http.MethodPut, "/v1/operator/build-jobs/"+conflictJob.ID+"/export", admin, bytes.NewReader(export), headers, http.StatusConflict)
	if op, err := reopened.ManagedDeployment(ctx, owner, org.ID, "echo", conflict.ID); err != nil ||
		op.State != "failed" || op.Reason != "registry_tag_conflict" || op.RevisionID != "" || puts.Load() != writes {
		t.Fatal("conflicting tag was overwritten or qualified a revision", op, puts.Load(), err)
	}
	if _, err := reopened.ReconcileBuildExecution(ctx, conflictJob.ID, conflictJob.Fence, conflictJob.Lease, publicationExecutor{}, func(appdir.BuildJob) error { return nil }); err != nil {
		t.Fatal(err)
	}
	changedSpec.Name = "abandoned"
	rawSpec, err = json.Marshal(changedSpec)
	if err != nil {
		t.Fatal(err)
	}
	interruptAfterPush.Store(true)
	abandoned, oldJob, oldAttempt := submit("abandoned-build", rawSpec)
	headers["X-Build-Fence"] = strconv.FormatInt(oldJob.Fence, 10)
	headers["X-Build-Attempt"], headers["X-Build-Lease"] = oldAttempt.AttemptID, oldJob.Lease
	send(http.MethodPut, "/v1/operator/build-jobs/"+oldJob.ID+"/export", admin, bytes.NewReader(export), headers, http.StatusAccepted)
	if _, err := reopened.CancelManagedDeployment(ctx, owner, org.ID, "abandoned", abandoned.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.ReconcileBuildExecution(ctx, oldJob.ID, oldJob.Fence, oldJob.Lease, publicationExecutor{}, func(appdir.BuildJob) error { return nil }); err != nil {
		t.Fatal(err)
	}
	specDigest, err := changedSpec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.DeployOrgApp(ctx, owner, org.ID, "abandoned", rawSpec, specDigest, nil); !errors.Is(err, appdir.ErrOrgConflict) {
		t.Fatal("abandoned publication credential did not hold the name", err)
	}
	if _, err := db.Exec(ctx, "UPDATE app_registry_access SET expires_at=clock_timestamp()-interval '1 second' WHERE build_job_id=$1", oldJob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.DeployOrgApp(ctx, owner, org.ID, "abandoned", rawSpec, specDigest, nil); err != nil {
		t.Fatal("expired publication credential still held the name", err)
	}

	changedSpec.Name = "cancel-transfer"
	rawSpec, err = json.Marshal(changedSpec)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancelledJob, cancelledAttempt := submit("cancel-transfer", rawSpec)
	cancelledGrant := newGrant(cancelledJob, cancelledAttempt, http.StatusCreated)
	blocked := &pausedSourceBody{Reader: bytes.NewReader(export), started: make(chan struct{}), proceed: make(chan struct{})}
	var unpause sync.Once
	resume := func() { unpause.Do(func() { close(blocked.proceed) }) }
	defer resume()
	guestOutput := "/v1/build-transfers/" + cancelledGrant.ID + "/output"
	// A real listener supplies deadline support. Pause the client's body until
	// the server has claimed its one-use right, then cancel under the job lock.
	clientPut, err := http.NewRequestWithContext(ctx, http.MethodPut, guest.URL+guestOutput, blocked)
	if err != nil {
		t.Fatal(err)
	}
	clientPut.ContentLength = int64(len(export))
	clientPut.Header.Set("Authorization", "Bearer "+cancelledGrant.OutputToken)
	clientPut.Header.Set("X-Archive-SHA256", archiveDigest)
	type putResult struct {
		status int
		err    error
	}
	finished := make(chan putResult, 1)
	go func() {
		out, err := guest.Client().Do(clientPut)
		if err != nil {
			finished <- putResult{err: err}
			return
		}
		_ = out.Body.Close()
		finished <- putResult{status: out.StatusCode}
	}()
	for {
		var state string
		if err := db.QueryRow(ctx, "SELECT state FROM app_build_transfers WHERE transfer_id=$1", cancelledGrant.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state == "receiving" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := reopened.CancelManagedDeployment(ctx, owner, org.ID, changedSpec.Name, cancelled.ID); err != nil {
		t.Fatal(err)
	}
	resume()
	if result := <-finished; result.err != nil || result.status != http.StatusConflict {
		t.Fatal("cancelled attempt accepted output", result.status, result.err)
	}
	if _, err := os.Stat(filepath.Join(storage, cancelledGrant.ID+".output")); !os.IsNotExist(err) {
		t.Fatal("cancelled attempt retained its partial output", err)
	}
	if _, err := reopened.ReconcileBuildExecution(ctx, cancelledJob.ID, cancelledJob.Fence, cancelledJob.Lease, publicationExecutor{}, func(appdir.BuildJob) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
