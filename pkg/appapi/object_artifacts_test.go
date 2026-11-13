package appapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

func TestPgHostedArtifactUploadOnMinIO(t *testing.T) {
	endpoint := os.Getenv("SEMA_TEST_MINIO")
	if endpoint == "" {
		t.Skip("set SEMA_TEST_MINIO to a disposable MinIO endpoint")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.Path != "" || u.RawQuery != "" || u.User != nil || u.Fragment != "" {
		t.Fatal("MinIO fixture requires a numeric loopback endpoint")
	}
	// The optional Docker bootstrap starts an emulated linux/amd64 image on arm64 hosts.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	client := s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: os.Getenv("MINIO_ROOT_USER"), SecretAccessKey: os.Getenv("MINIO_ROOT_PASSWORD")}, nil
		}),
	})
	bucket := aws.String(fmt.Sprintf("hosted-artifact-test-%d", time.Now().UnixNano()))
	if _, err := client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: bucket}); err != nil {
		t.Fatal(err)
	}
	if _, err := client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	}); err != nil {
		t.Fatal(err)
	}
	objects, err := appartifact.NewObjectStore(client, *bucket)
	if err != nil {
		t.Fatal(err)
	}
	store, dsn := pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := store.Migrate(ctx, migrations+"0010_app_organizations.sql", migrations+"0018_app_hosted_identity.sql",
		migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql",
		migrations+"0022_app_service_key_permissions.sql", migrations+"0026_app_cli_auth.sql",
		migrations+"0011_app_deployment_revisions.sql", migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql",
		migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0023_app_session_duration_policy.sql",
		migrations+"0024_app_revision_image_identity.sql", migrations+"0027_app_artifact_preparation.sql",
		migrations+"0025_local_startup_reports.sql", migrations+"0028_app_worker_enrollment.sql",
		migrations+"0029_app_worker_readiness.sql"); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "artifact-owner", "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "Artifact test")
	if err != nil {
		t.Fatal(err)
	}
	writer, err := store.IssueOrgServiceKey(ctx, owner, org.ID, "writer",
		[]string{appdir.OrgWriteDeploy, appdir.OrgReadApps, appdir.OrgBindSecrets}, 600)
	if err != nil {
		t.Fatal(err)
	}
	viewer, err := store.IssueOrgServiceKey(ctx, owner, org.ID, "viewer", []string{appdir.OrgReadApps}, 600)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateOrganization(ctx, owner, "Other organization")
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := store.IssueOrgServiceKey(ctx, owner, other.ID, "foreign",
		[]string{appdir.OrgWriteDeploy, appdir.OrgReadApps}, 600)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewUnstartedServer(nil)
	defer api.Close()
	origin := "https://" + api.Listener.Addr().String()
	provider, _ := startOIDCProvider(t, "artifact-fixture", "fixture-client-secret", origin+oidcCallback)
	s, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.enableHostedOrganizations(ctx, OIDCConfig{
		Issuer: provider.URL, Origin: origin, ClientID: "artifact-fixture", ClientSecret: "fixture-client-secret",
	}, orgSecretKey, *provider.Client()); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableHostedArtifactUploads(objects); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableWorkerEnrollment(artifactWorkerVerifier{}); err != nil {
		t.Fatal(err)
	}
	ingressAuthority, ingressCA, _, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.EnableWorkerIngress(ingressAuthority); err != nil {
		t.Fatal(err)
	}
	api.Config.Handler = s.Handler()
	api.StartTLS()
	request := func(method, path, token string, body, result any, want int) {
		t.Helper()
		var raw []byte
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		r, err := http.NewRequestWithContext(ctx, method, api.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		resp, err := api.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s returned %d, expected %d with no-store", method, path, resp.StatusCode, want)
		}
		if result != nil {
			var env struct{ Data json.RawMessage }
			if json.NewDecoder(resp.Body).Decode(&env) != nil || json.Unmarshal(env.Data, result) != nil {
				t.Fatal("invalid artifact API response")
			}
		}
	}
	spec, err := appspec.Parse(echoSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	first := bytes.Repeat([]byte{0x4d}, appartifact.ObjectChunkBytes)
	tail := []byte("verified tail")
	payload := append(bytes.Clone(first), tail...)
	manifest := appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights", Size: int64(len(payload)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(payload))},
		{Path: "zero", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(nil))},
	}}
	spec.Artifacts = &manifest
	// The workload-native probe is an opaque exchange the echo app answers by echoing it.
	spec.Probe = &appspec.NativeProbe{Send: []byte("native-probe"), Expect: []byte("native-probe"), TimeoutS: 10}
	proof, err := os.ReadFile("../../apps/starters/websocket/image-proof.json")
	if err != nil {
		t.Fatal(err)
	}
	var imageProof appspec.ImageProof
	if err := json.Unmarshal(proof, &imageProof); err != nil {
		t.Fatal(err)
	}
	spec.Image = fmt.Sprintf("python@sha256:%x", sha256.Sum256(imageProof.Root))
	root := "/v1/orgs/" + org.ID + "/apps/" + spec.Name + "/artifacts"
	var status appartifact.UploadStatus
	request(http.MethodPost, root, writer.Token, manifest, &status, 200)
	artifact := root + "/" + status.ID
	// The prepared revision pins one runtime secret version, delivered only to its worker epoch.
	secretVersion, err := store.CreateOrgSecretVersion(ctx, owner, org.ID, spec.Name, preparedSecretName,
		func(v appdir.OrgSecretVersion) ([]byte, error) {
			return appsecret.SealVersion(orgSecretKey, org.ID, v.App, v.Name, v.ID, preparedSecretValue)
		})
	if err != nil {
		t.Fatal(err)
	}
	deploy := map[string]any{"spec": spec, "image_proof": imageProof, "artifact_id": status.ID, "secret_versions": []string{secretVersion.ID}}
	appPath := strings.TrimSuffix(root, "/artifacts")
	grant := func(index int, offset int64, body []byte, token string, want int) appartifact.UploadGrant {
		t.Helper()
		digest := sha256.Sum256(body)
		var grant appartifact.UploadGrant
		var result any
		if want == 200 {
			result = &grant
		}
		request(http.MethodPost, fmt.Sprintf("%s/files/%d/grant", artifact, index), token, map[string]any{
			"offset": offset, "checksum_sha256": base64.StdEncoding.EncodeToString(digest[:]),
		}, result, want)
		return grant
	}
	put := func(grant appartifact.UploadGrant, body []byte, want int) {
		t.Helper()
		r, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL, bytes.NewReader(body))
		if err != nil {
			t.Fatal("invalid fixture grant")
		}
		r.Header = grant.Headers.Clone()
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			t.Fatal("object PUT failed")
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, resp.Body)
		if resp.StatusCode != want {
			t.Fatalf("object PUT returned %d, expected %d", resp.StatusCode, want)
		}
	}
	request(http.MethodGet, artifact, foreign.Token, nil, nil, 404)
	grant(0, 0, first, viewer.Token, 403)
	grant(0, 1, first, writer.Token, 409)
	put(grant(0, 0, first, writer.Token, 200), first, 200)
	request(http.MethodPost, root, writer.Token, manifest, &status, 200)
	if status.Complete || status.ChunkBytes != appartifact.ObjectChunkBytes || status.Files[0].Offset != int64(len(first)) {
		t.Fatal("resumed API did not report the committed object chunk")
	}
	request(http.MethodPost, artifact+"/complete", writer.Token, nil, nil, 409)
	request(http.MethodPut, appPath, writer.Token, deploy, nil, 409)
	wrong := bytes.Repeat([]byte("x"), len(tail))
	put(grant(0, int64(len(first)), tail, writer.Token, 200), wrong, 400)
	put(grant(0, int64(len(first)), tail, writer.Token, 200), tail[:len(tail)-1], 403)
	stale := grant(0, int64(len(first)), wrong, writer.Token, 200)
	put(stale, wrong, 200)
	put(grant(1, 0, nil, writer.Token, 200), nil, 200)
	request(http.MethodPost, artifact+"/complete", writer.Token, nil, nil, 409)
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		source := t.TempDir()
		write := func(name string, data []byte) string {
			t.Helper()
			path := filepath.Join(source, name)
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		raw, err := json.Marshal(spec)
		if err != nil {
			t.Fatal(err)
		}
		specPath := write("app.json", raw)
		// Remove the committed tail version so the CLI must transfer the remainder itself.
		prefix, err := appartifact.ObjectPrefix(org.ID, spec.Name, manifest)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: bucket, Key: aws.String(prefix + "chunks/0/1")}); err != nil {
			t.Fatal(err)
		}
		weights := write("weights", payload)
		// An incorrect local prefix would fail completion if the CLI resent the committed chunk.
		file, err := os.OpenFile(weights, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := file.WriteAt([]byte{0}, 0)
		closeErr := file.Close()
		if writeErr != nil || closeErr != nil {
			t.Fatal("could not set fixture prefix")
		}
		write("zero", nil)
		// Exercise the compiled CLI over its existing numeric-loopback mode.
		// The requests above and below also exercise the hosted handler over TLS.
		loopback := httptest.NewServer(s.Handler())
		defer loopback.Close()
		cmd := exec.CommandContext(ctx, binary, "artifact", "upload", "--org", org.ID, "--spec", specPath, "--source", source)
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+loopback.URL, "SEMA_API_KEY="+writer.Token)
		output, err := cmd.Output()
		if err != nil || json.Unmarshal(output, &status) != nil {
			t.Fatalf("compiled artifact CLI did not resume: %v", err)
		}
	} else {
		put(grant(0, int64(len(first)), tail, writer.Token, 200), tail, 200)
		request(http.MethodPost, artifact+"/complete", writer.Token, nil, &status, 200)
	}
	if !status.Complete {
		t.Fatal("artifact completion was not published")
	}
	grant(0, int64(len(first)), wrong, writer.Token, 409)
	var deployed appdir.OrgApp
	request(http.MethodPut, appPath, writer.Token, deploy, &deployed, 200)
	provisioner := &artifactProofProvider{}
	allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{
		// Nothing renews this fixture controller, and the Docker chain runs for about a minute.
		Store: store, Provider: provisioner, Cluster: "artifact-proof", ID: "artifact-controller", TTL: 10 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	allocate := func(revision string) error {
		_, err := allocator.AllocatePreparedRevision(ctx, org.ID, spec.Name, revision, 2)
		return err
	}
	if err := allocate(deployed.ActiveRevision); !errors.Is(err, appdir.ErrArtifactUnprepared) || len(provisioner.requests) != 0 {
		t.Fatalf("unprepared revision reached provider creation: %v", err)
	}
	put(stale, wrong, 200)
	const jobRoute = "/v1/artifact-preparation/jobs"
	enroll := map[string]string{"organization": org.ID, "app": spec.Name, "revision": deployed.ActiveRevision}
	request(http.MethodPost, jobRoute, writer.Token, enroll, nil, 401)
	var job appdir.ArtifactPreparationJob
	request(http.MethodPost, jobRoute, admin, enroll, &job, 201)
	request(http.MethodPost, jobRoute, admin, enroll, nil, 409)
	jobPath := jobRoute + "/" + job.ID
	request(http.MethodPost, jobPath+"/input", writer.Token, nil, nil, 401)
	request(http.MethodPost, jobRoute+"/prep_"+strings.Repeat("1", 64)+"/input", job.Token, nil, nil, 401)
	result := appdir.ArtifactPreparationResult{SpecSHA256: job.SpecSHA256, ArtifactSHA256: job.ArtifactSHA256}
	request(http.MethodPost, jobPath+"/complete", job.Token, result, nil, 409)
	var input ArtifactPreparationInput
	request(http.MethodPost, jobPath+"/input", job.Token, nil, &input, 200)
	if input.Job.Token != "" || input.Job.Revision != job.Revision || len(input.Grants) != 2 {
		t.Fatal("preparation input did not contain the exact scoped revision and grants")
	}
	request(http.MethodPost, jobPath+"/complete", job.Token,
		appdir.ArtifactPreparationResult{SpecSHA256: job.SpecSHA256, ArtifactSHA256: strings.Repeat("0", 64)}, nil, 409)
	if err := allocate(deployed.ActiveRevision); !errors.Is(err, appdir.ErrArtifactUnprepared) || len(provisioner.requests) != 0 {
		t.Fatalf("a grant or invalid result unlocked provider creation: %v", err)
	}
	dir := filepath.Join(t.TempDir(), "worker-store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	local, err := appartifact.OpenLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		loopback := httptest.NewServer(s.Handler())
		defer loopback.Close()
		cmd := exec.CommandContext(ctx, binary, "prepare-artifacts", "--job", job.ID, "--artifact-root", dir)
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+loopback.URL, "SEMA_ARTIFACT_JOB_TOKEN="+job.Token)
		if _, err := cmd.Output(); err != nil {
			t.Fatalf("compiled CPU preparation job: %v", err)
		}
	} else {
		if id, err := local.PrepareFromObjects(ctx, org.ID, spec, input.Grants); err != nil || id != status.ID {
			t.Fatalf("prepare the pinned object chunks: %v", err)
		}
	}
	request(http.MethodPost, jobPath+"/complete", job.Token, result, nil, 200)
	request(http.MethodPost, jobPath+"/input", job.Token, nil, nil, 409)
	if err := allocate(deployed.ActiveRevision); err != nil {
		t.Fatalf("prepared revision did not reach provider: %v", err)
	}
	if len(provisioner.requests) != 1 {
		t.Fatal("expected a single prepared allocation")
	}
	requireEC2Allocation(t, ctx, store, owner, org.ID, spec.Name, deployed.ActiveRevision)
	created := provisioner.requests[0]
	if created.Organization != org.ID || created.Revision != job.Revision || created.SpecSHA256 != job.SpecSHA256 ||
		created.ArtifactSHA256 != job.ArtifactSHA256 || created.ResolvedImage == nil || created.AgentToken != "" {
		t.Fatal("provider request did not bind the exact prepared release")
	}
	workerRoot := "/v1/worker-enrollment/" + created.AllocationID
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	enrollWorker := map[string]string{"public_key": base64.RawURLEncoding.EncodeToString(public)}
	request(http.MethodPost, workerRoot+"/challenge", writer.Token, enrollWorker, nil, 401)
	var challenge appdir.WorkerChallenge
	request(http.MethodPost, workerRoot+"/challenge", admin, enrollWorker, &challenge, 201)
	if challenge.ProviderRef != "local-fake" {
		t.Fatal("challenge did not use the provider-observed allocation")
	}
	request(http.MethodPost, workerRoot+"/challenge", admin, enrollWorker, nil, 409)
	workerProof := map[string]string{
		"nonce": challenge.Nonce, "signature": base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, challenge.Binding())),
		"provider_proof": "other-instance",
	}
	request(http.MethodPost, workerRoot+"/redeem", "", workerProof, nil, 401)
	workerProof["provider_proof"] = "local-fake"
	var worker appdir.WorkerCredential
	request(http.MethodPost, workerRoot+"/redeem", "", workerProof, &worker, 200)
	request(http.MethodPost, workerRoot+"/redeem", "", workerProof, nil, 401)
	request(http.MethodPost, workerRoot+"/artifacts", job.Token, nil, nil, 401)
	request(http.MethodPost, "/v1/worker-enrollment/foreign/artifacts", worker.Token, nil, nil, 401)
	request(http.MethodPost, workerRoot+"/artifacts/verified", worker.Token, result, nil, 409)
	var delivery WorkerArtifactDelivery
	request(http.MethodPost, workerRoot+"/artifacts", worker.Token, nil, &delivery, 200)
	if delivery.Allocation != created.AllocationID || delivery.Revision != job.Revision || delivery.ArtifactSHA256 != job.ArtifactSHA256 {
		t.Fatal("worker artifact delivery was not allocation-bound")
	}
	request(http.MethodPost, workerRoot+"/artifacts/verified", worker.Token, appdir.ArtifactPreparationResult{}, nil, 409)
	// Verification belongs to a joined agent epoch, so the exact report is refused before join.
	request(http.MethodPost, workerRoot+"/artifacts/verified", worker.Token, result, nil, 409)
	readiness := newPreparedReadinessCheck(t, ctx, s, store, ingressAuthority, ingressCA, created.AllocationID, worker.Token, request)
	readiness.secretVersion = secretVersion.ID
	defer readiness.close()
	readiness.joinBeforeVerification(job.Token)
	workerDir := filepath.Join(t.TempDir(), "worker-store")
	if err := os.Mkdir(workerDir, 0o700); err != nil {
		t.Fatal(err)
	}
	workerStore, err := appartifact.OpenLocal(workerDir)
	if err != nil {
		t.Fatal(err)
	}
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" {
		loopback := httptest.NewServer(s.Handler())
		defer loopback.Close()
		cmd := exec.CommandContext(ctx, binary, "prepare-artifacts", "--allocation", created.AllocationID, "--artifact-root", workerDir)
		cmd.Env = append(os.Environ(), "SEMA_API_URL="+loopback.URL, "SEMA_WORKER_ARTIFACT_TOKEN="+worker.Token)
		if _, err := cmd.Output(); err != nil {
			t.Fatalf("compiled worker artifact delivery: %v", err)
		}
	} else {
		if _, err := workerStore.PrepareFromObjects(ctx, org.ID, spec, delivery.Grants); err != nil {
			t.Fatal(err)
		}
		request(http.MethodPost, workerRoot+"/artifacts/verified", worker.Token, result, nil, 200)
	}
	if _, err := workerStore.Verify(ctx, org.ID, spec); err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	var verified bool
	if err := db.QueryRow(ctx, "SELECT artifact_verified_at IS NOT NULL FROM app_worker_enrollment WHERE allocation_id=$1", created.AllocationID).Scan(&verified); err != nil || !verified {
		t.Fatalf("worker artifact verification was not persisted: %v", err)
	}
	readiness.requireExactEpochReadiness(db, job.Revision, job.SpecSHA256, result)
	if binary := os.Getenv("SEMA_TEST_APP_BINARY"); binary != "" && os.Getenv("SEMA_TEST_DOCKER") != "" {
		readiness.runCompiledBootstrap(binary, db, owner, org.ID, spec.Name, job.Revision, job.SpecSHA256)
	}
	if err := allocator.Release(ctx, created.AllocationID); err != nil {
		t.Fatal(err)
	}
	// A credential the relay test already replaced is unauthorized before the release check.
	afterRelease := 404
	if readiness.credentialReplaced {
		afterRelease = 401
	}
	request(http.MethodPost, workerRoot+"/artifacts", worker.Token, nil, nil, afterRelease)
	readiness.refusedAfterRelease()
	candidate, err := store.StageOrgDeploymentWithImageProof(ctx, writer.Token, org.ID, spec.Name, "new-revision-same-bytes",
		input.Spec, job.SpecSHA256, nil, &imageProof)
	if err != nil {
		t.Fatal(err)
	}
	if err := allocate(candidate.RevisionID); !errors.Is(err, appdir.ErrArtifactUnprepared) || len(provisioner.requests) != 1 {
		t.Fatalf("a new revision inherited an earlier preparation result: %v", err)
	}
	mount, err := local.Verify(ctx, org.ID, spec)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(mount, "weights"))
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatal("worker did not materialize the exact verified bytes")
	}
	if strings.Contains(fmt.Sprint(status), "X-Amz-") {
		t.Fatal("status exposed an object grant")
	}
}

type artifactWorkerVerifier struct{}

func (artifactWorkerVerifier) VerifyWorker(_ context.Context, q appdir.WorkerChallenge, proof string) error {
	if proof != q.ProviderRef {
		return errors.New("wrong fixture instance")
	}
	return nil
}

type artifactProofProvider struct {
	requests []appdir.CreateRequest
}

func (p *artifactProofProvider) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, appdir.ErrNotCreated
}

func (p *artifactProofProvider) CreatePreparedRevision(_ context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	p.requests = append(p.requests, req)
	return appdir.CreateResult{Ref: "local-fake"}, nil
}

func (p *artifactProofProvider) List(context.Context, string) ([]appdir.ProviderResource, error) {
	return nil, nil
}

func (p *artifactProofProvider) Terminate(context.Context, string) error { return nil }
