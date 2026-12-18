package appapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// hostedArtifactFixture is a hosted control plane on loopback PostgreSQL and a versioned MinIO
// bucket, with artifact uploads, worker enrollment and worker ingress enabled.
type hostedArtifactFixture struct {
	t                       *testing.T
	ctx                     context.Context
	client                  *s3.Client
	bucket                  *string
	store                   *appdir.Store
	dsn                     string
	server                  *Server
	api                     *httptest.Server
	owner                   string
	org                     appdir.Organization
	writer, viewer, foreign appdir.OrgServiceKey
	ingressAuthority        *ingress.Authority
	ingressCA               []byte
	request                 apiRequest
}

// newHostedArtifactFixture skips unless SEMA_TEST_MINIO names a numeric loopback MinIO.
func newHostedArtifactFixture(t *testing.T, ctx context.Context, linkGateways ...string) *hostedArtifactFixture {
	t.Helper()
	endpoint := os.Getenv("SEMA_TEST_MINIO")
	if endpoint == "" {
		t.Skip("set SEMA_TEST_MINIO to a disposable MinIO endpoint")
	}
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "http" || !net.ParseIP(u.Hostname()).IsLoopback() ||
		u.Path != "" || u.RawQuery != "" || u.User != nil || u.Fragment != "" {
		t.Fatal("MinIO fixture requires a numeric loopback endpoint")
	}
	f := &hostedArtifactFixture{t: t, ctx: ctx}
	f.client = s3.New(s3.Options{
		Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true, RetryMaxAttempts: 1,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: os.Getenv("MINIO_ROOT_USER"), SecretAccessKey: os.Getenv("MINIO_ROOT_PASSWORD")}, nil
		}),
	})
	f.bucket = aws.String(fmt.Sprintf("hosted-artifact-test-%d", time.Now().UnixNano()))
	if _, err := f.client.CreateBucket(ctx, &s3.CreateBucketInput{Bucket: f.bucket}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{
		Bucket: f.bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled},
	}); err != nil {
		t.Fatal(err)
	}
	objects, err := appartifact.NewObjectStore(f.client, *f.bucket)
	if err != nil {
		t.Fatal(err)
	}
	f.store, f.dsn = pilotTestStoreWithDSN(t)
	const migrations = "../../infra/migrations/"
	if err := f.store.Migrate(ctx, migrations+"0010_app_organizations.sql", migrations+"0098_artifact_storage_quota.sql", migrations+"0018_app_hosted_identity.sql",
		migrations+"0019_app_organization_archive.sql", migrations+"0021_app_service_key_rotation_audit.sql",
		migrations+"0022_app_service_key_permissions.sql", migrations+"0026_app_cli_auth.sql", migrations+"0058_cli_device_sign_in.sql",
		migrations+"0011_app_deployment_revisions.sql", migrations+"0074_org_app_delete.sql", migrations+"0075_service_key_creator.sql", migrations+"0076_org_registry_limit.sql", migrations+"0077_app_incarnations.sql", migrations+"0012_local_rollout_workers.sql", migrations+"0030_app_replica_ingress.sql", migrations+"0056_session_reroute.sql", migrations+"0059_event_outbox.sql", migrations+"0060_console_reads.sql", migrations+"0061_event_stream.sql", migrations+"0062_app_log_batches.sql", migrations+"0064_session_measures.sql",
		migrations+"0013_local_rollback.sql", migrations+"0014_local_traffic_controls.sql",
		migrations+"0017_app_session_grants.sql", migrations+"0108_realtime_grants.sql", migrations+"0023_app_session_duration_policy.sql", migrations+"0042_org_queue_limits.sql",
		migrations+"0053_placement_blocks.sql",
		migrations+"0024_app_revision_image_identity.sql", migrations+"0027_app_artifact_preparation.sql", migrations+"0103_artifact_preparation_attempts.sql", migrations+"0104_allocation_weight_progress.sql",
		migrations+"0025_local_startup_reports.sql", migrations+"0028_app_worker_enrollment.sql",
		migrations+"0029_app_worker_readiness.sql", migrations+"0035_replica_timeline.sql", migrations+"0036_allocation_timeline.sql",
		migrations+"0051_worker_private_route.sql", migrations+"0063_worker_route_reach.sql",
		migrations+"0039_app_output_opt_in.sql", migrations+"0040_recycle_failure_reports.sql",
		migrations+"0067_placement_artifacts.sql", migrations+"0068_allocation_catalog_placement.sql",
		migrations+"0069_replica_running_image.sql", migrations+"0070_placement_image_ref.sql",
		migrations+"0071_placement_copy_cleanup.sql", migrations+"0073_create_operation.sql", migrations+"0078_release_evidence.sql"); err != nil {
		t.Fatal(err)
	}
	f.issueOrganization()
	f.startServer(objects, linkGateways)
	return f
}

func (f *hostedArtifactFixture) issueOrganization() {
	t, ctx, store := f.t, f.ctx, f.store
	t.Helper()
	var err error
	if f.owner, _, err = store.IssueLocalIdentity(ctx, "artifact-owner", "owner@example.test"); err != nil {
		t.Fatal(err)
	}
	if f.org, err = store.CreateOrganization(ctx, f.owner, "Artifact test"); err != nil {
		t.Fatal(err)
	}
	if f.writer, err = store.IssueOrgServiceKey(ctx, f.owner, f.org.ID, "writer",
		[]string{appdir.OrgWriteDeploy, appdir.OrgReadApps, appdir.OrgBindSecrets}, 600); err != nil {
		t.Fatal(err)
	}
	if f.viewer, err = store.IssueOrgServiceKey(ctx, f.owner, f.org.ID, "viewer", []string{appdir.OrgReadApps}, 600); err != nil {
		t.Fatal(err)
	}
	other, err := store.CreateOrganization(ctx, f.owner, "Other organization")
	if err != nil {
		t.Fatal(err)
	}
	if f.foreign, err = store.IssueOrgServiceKey(ctx, f.owner, other.ID, "foreign",
		[]string{appdir.OrgWriteDeploy, appdir.OrgReadApps}, 600); err != nil {
		t.Fatal(err)
	}
}

// startServer serves the hosted handler over TLS; request asserts status and no-store.
func (f *hostedArtifactFixture) startServer(objects *appartifact.ObjectStore, linkGateways []string) {
	t, ctx := f.t, f.ctx
	t.Helper()
	f.api = httptest.NewUnstartedServer(nil)
	t.Cleanup(f.api.Close)
	origin := "https://" + f.api.Listener.Addr().String()
	provider, _ := startOIDCProvider(t, "artifact-fixture", "fixture-client-secret", origin+oidcCallback)
	s, err := New(f.store, admin, nil, nil)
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
	if f.ingressAuthority, f.ingressCA, _, err = ingress.GenerateAuthority(time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := s.EnableWorkerIngress(f.ingressAuthority); err != nil {
		t.Fatal(err)
	}
	if len(linkGateways) != 0 {
		if err := s.EnableWorkerLinkGateways(linkGateways); err != nil {
			t.Fatal(err)
		}
	}
	f.server = s
	f.api.Config.Handler = s.Handler()
	f.api.StartTLS()
	f.request = func(method, path, token string, body, result any, want int) {
		t.Helper()
		var raw []byte
		if body != nil {
			if raw, err = json.Marshal(body); err != nil {
				t.Fatal(err)
			}
		}
		r, err := http.NewRequestWithContext(ctx, method, f.api.URL+path, bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		r.Header.Set("Authorization", "Bearer "+token)
		resp, err := f.api.Client().Do(r)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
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
}

// preparedEchoSpec is the echo app with an artifact manifest for payload, a native probe and
// the pinned starter image.
func preparedEchoSpec(t *testing.T, payload []byte) (appspec.Spec, appspec.ImageProof) {
	t.Helper()
	spec, err := appspec.Parse(echoSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	spec.Artifacts = &appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{
		{Path: "weights", Size: int64(len(payload)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(payload))},
		{Path: "zero", SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(nil))},
	}}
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
	return spec, imageProof
}

// uploadArtifact uploads the manifest's two files (payload, then an empty file) in object
// chunks through the hosted API and completes the artifact.
func (f *hostedArtifactFixture) uploadArtifact(app string, manifest appspec.ArtifactManifest, payload []byte) appartifact.UploadStatus {
	t := f.t
	t.Helper()
	root := "/v1/orgs/" + f.org.ID + "/apps/" + app + "/artifacts"
	var status appartifact.UploadStatus
	f.request(http.MethodPost, root, f.writer.Token, manifest, &status, 200)
	for index, body := range [][]byte{payload, nil} {
		for offset := 0; offset == 0 || offset < len(body); offset += appartifact.ObjectChunkBytes {
			chunk := body[offset:min(offset+appartifact.ObjectChunkBytes, len(body))]
			f.putChunk(fmt.Sprintf("%s/%s/files/%d/grant", root, status.ID, index), int64(offset), chunk)
		}
	}
	f.request(http.MethodPost, root+"/"+status.ID+"/complete", f.writer.Token, nil, &status, 200)
	if !status.Complete {
		t.Fatal("artifact completion was not published")
	}
	return status
}

func (f *hostedArtifactFixture) putChunk(grantPath string, offset int64, body []byte) {
	t := f.t
	t.Helper()
	digest := sha256.Sum256(body)
	var grant appartifact.UploadGrant
	f.request(http.MethodPost, grantPath, f.writer.Token, map[string]any{
		"offset": offset, "checksum_sha256": base64.StdEncoding.EncodeToString(digest[:]),
	}, &grant, 200)
	r, err := http.NewRequestWithContext(f.ctx, http.MethodPut, grant.URL, bytes.NewReader(body))
	if err != nil {
		t.Fatal("invalid fixture grant")
	}
	r.Header = grant.Headers.Clone()
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal("object PUT failed")
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("object PUT returned %d", resp.StatusCode)
	}
}

// createSecretVersion seals one pinned runtime secret version for the app.
func (f *hostedArtifactFixture) createSecretVersion(app string) appdir.OrgSecretVersion {
	f.t.Helper()
	version, err := f.store.CreateOrgSecretVersion(f.ctx, f.owner, f.org.ID, app, preparedSecretName,
		func(v appdir.OrgSecretVersion) ([]byte, error) {
			return appsecret.SealVersion(orgSecretKey, f.org.ID, v.App, v.Name, v.ID, preparedSecretValue)
		})
	if err != nil {
		f.t.Fatal(err)
	}
	return version
}

// prepareWithCompiledJob enrolls a preparation job for the revision, runs the compiled CPU
// preparation command against the loopback API, and records the exact result.
func (f *hostedArtifactFixture) prepareWithCompiledJob(binary, loopback, app, revision string) appdir.ArtifactPreparationJob {
	t := f.t
	t.Helper()
	const jobRoute = "/v1/artifact-preparation/jobs"
	var job appdir.ArtifactPreparationJob
	f.request(http.MethodPost, jobRoute, admin, map[string]string{"organization": f.org.ID, "app": app, "revision": revision}, &job, 201)
	dir := filepath.Join(t.TempDir(), "prepare-store")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(f.ctx, binary, "prepare-artifacts", "--job", job.ID, "--artifact-root", dir)
	cmd.Env = append(os.Environ(), "SEMA_API_URL="+loopback, "SEMA_ARTIFACT_JOB_TOKEN="+job.Token)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if _, err := cmd.Output(); err != nil {
		t.Fatalf("compiled CPU preparation job: %v\n%s", err, stderr.String())
	}
	result := appdir.ArtifactPreparationResult{SpecSHA256: job.SpecSHA256, ArtifactSHA256: job.ArtifactSHA256}
	f.request(http.MethodPost, jobRoute+"/"+job.ID+"/complete", job.Token, result, nil, 200)
	return job
}
