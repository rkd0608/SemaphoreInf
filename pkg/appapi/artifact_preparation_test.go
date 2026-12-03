package appapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func TestPgArtifactPreparationReusesExactReceipt(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	ctx := t.Context()
	if err := store.Migrate(ctx, allAppMigrations(t)...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(ctx, "prepare-owner", "prepare-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "preparation receipts")
	if err != nil {
		t.Fatal(err)
	}
	spec, proof := preparedEchoSpec(t, []byte("fixture artifact manifest"))
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	app, err := store.DeployOrgAppWithImageProof(ctx, owner, org.ID, spec.Name, raw, digest, nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.artifactPreparationRoutes(mux, store)
	const jobs = "/v1/artifact-preparation/jobs"
	request := func(path, bearer string, body any, expected int) appdir.ArtifactPreparationJob {
		t.Helper()
		code, _, raw := call(t, mux, http.MethodPost, path, bearer, body)
		if code != expected {
			t.Fatalf("preparation returned %d want %d: %s", code, expected, raw)
		}
		var response struct{ Data appdir.ArtifactPreparationJob }
		if err := json.Unmarshal([]byte(raw), &response); err != nil {
			t.Fatal(err)
		}
		return response.Data
	}
	enroll := map[string]string{"organization": org.ID, "app": spec.Name, "revision": app.ActiveRevision}
	ensure := map[string]any{"organization": org.ID, "app": spec.Name, "revision": app.ActiveRevision, "reuse_prepared": true}
	request(jobs, owner, ensure, http.StatusUnauthorized)
	job := request(jobs, admin, ensure, http.StatusCreated)
	if job.ID == "" || job.Token == "" || job.PreparedAt != nil {
		t.Fatal("fresh enrollment did not return exactly one unfinished job", job.ID)
	}
	request(jobs, admin, ensure, http.StatusConflict)
	// The fixture records grant issuance without contacting object storage.
	if err := store.MarkArtifactPreparationGrantsIssued(ctx, job.ID, job.Token); err != nil {
		t.Fatal(err)
	}
	result := appdir.ArtifactPreparationResult{SpecSHA256: job.SpecSHA256, ArtifactSHA256: job.ArtifactSHA256}
	request(jobs+"/"+job.ID+"/complete", job.Token, result, http.StatusOK)
	request(jobs, admin, enroll, http.StatusConflict)

	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(ctx) }()
	if _, err := db.Exec(ctx, `UPDATE app_org_artifact_preparation
SET expires_at=clock_timestamp()-interval '1 second',artifact_sha256=$2 WHERE job_id=$1`, job.ID, strings.Repeat("1", 64)); err != nil {
		t.Fatal(err)
	}
	request(jobs, admin, ensure, http.StatusConflict)
	if _, err := db.Exec(ctx, "UPDATE app_org_artifact_preparation SET artifact_sha256=$2 WHERE job_id=$1", job.ID, job.ArtifactSHA256); err != nil {
		t.Fatal(err)
	}
	var completedAt time.Time
	for i := range 2 {
		reused := request(jobs, admin, ensure, http.StatusOK)
		if reused.ID != job.ID || reused.Token != "" || reused.Revision != job.Revision || reused.Organization != org.ID ||
			reused.SpecSHA256 != result.SpecSHA256 || reused.ArtifactSHA256 != result.ArtifactSHA256 || reused.PreparedAt == nil ||
			!reused.ExpiresAt.Before(time.Now()) || (i != 0 && !completedAt.Equal(*reused.PreparedAt)) {
			t.Fatal("unchanged preparation did not return the original exact receipt", reused.ID)
		}
		completedAt = *reused.PreparedAt
	}
	ensure["revision"] = "rev_" + strings.Repeat("0", 64)
	request(jobs, admin, ensure, http.StatusNotFound)
}
