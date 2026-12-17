package appdir

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

func newImportTestStore(t *testing.T) (*Store, string, string) {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	if err := s.Migrate(t.Context(), "../../../infra/migrations/0079_public_artifact_imports.sql"); err != nil {
		t.Fatal(err)
	}
	token, _, err := s.IssueLocalIdentity(t.Context(), "import-owner", "import@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(t.Context(), token, "imports")
	if err != nil {
		t.Fatal(err)
	}
	return s, token, org.ID
}
func importRequest(revision string) ArtifactImportRequest {
	return ArtifactImportRequest{Manifest: appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: 4, SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256([]byte("data")))}}}, Sources: map[string]string{"weights": "https://models.example/weights"}, SourceRevision: revision}
}
func TestPgArtifactImportDurableLeaseAndCancellation(t *testing.T) {
	s, owner, org := newImportTestStore(t)
	ctx := t.Context()
	req := importRequest("pinned-v1")
	job, err := s.CreateArtifactImport(ctx, owner, org, "echo", req)
	if err != nil {
		t.Fatal(err)
	}
	same, err := s.CreateArtifactImport(ctx, owner, org, "echo", req)
	if err != nil || same.ID != job.ID {
		t.Fatalf("idempotency %+v %v", same, err)
	}
	// A second store object observes the database queue, with no shared job memory.
	other := &Store{pool: s.pool}
	first, err := other.ClaimArtifactImport(ctx)
	if err != nil || first.ID != job.ID || first.Request.SourceRevision != req.SourceRevision || first.Lease == "" {
		t.Fatalf("claim %+v %v", first, err)
	}
	if err := s.RenewArtifactImport(ctx, job.ID, first.Lease); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_imports SET lease_until=clock_timestamp()-interval '1 second' WHERE job_id=$1`, job.ID); err != nil {
		t.Fatal(err)
	}
	second, err := other.ClaimArtifactImport(ctx)
	if err != nil || second.Attempt != 2 || second.Lease == first.Lease {
		t.Fatalf("retry %+v %v", second, err)
	}
	if err := s.FinishArtifactImport(ctx, job.ID, first.Lease, appartifact.PrepareReport{}, ""); !errors.Is(err, ErrStateConflict) {
		t.Fatal("stale worker completed", err)
	}
	if err := s.RenewArtifactImport(ctx, job.ID, first.Lease); !errors.Is(err, ErrStateConflict) {
		t.Fatal("stale renewal", err)
	}
	cancelled, err := s.OrgArtifactImport(ctx, owner, org, "echo", job.ID, true)
	if err != nil || cancelled.State != "cancelling" {
		t.Fatalf("cancel %+v %v", cancelled, err)
	}
	if err := s.RenewArtifactImport(ctx, job.ID, second.Lease); !errors.Is(err, ErrStateConflict) {
		t.Fatal("cancel didn't fence renewal", err)
	}
	if err := s.FinishArtifactImport(ctx, job.ID, second.Lease, appartifact.PrepareReport{}, ""); err != nil {
		t.Fatal(err)
	}
	status, err := s.OrgArtifactImport(ctx, owner, org, "echo", job.ID, false)
	if err != nil || status.State != "cancelled" || status.ArtifactID != "" {
		t.Fatalf("status %+v %v", status, err)
	}
	var erased bool
	if err := s.pool.QueryRow(ctx, `SELECT request IS NULL AND lease_hash IS NULL FROM app_artifact_imports WHERE job_id=$1`, job.ID).Scan(&erased); err != nil || !erased {
		t.Fatal("terminal source retained", err)
	}
	next, err := s.CreateArtifactImport(ctx, owner, org, "echo", req)
	if err != nil || next.ID == job.ID {
		t.Fatalf("new attempt %+v %v", next, err)
	}
	work, err := s.ClaimArtifactImport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishArtifactImport(ctx, work.ID, work.Lease, appartifact.PrepareReport{DownloadedBytes: 4}, ""); err != nil {
		t.Fatal(err)
	}
	status, err = s.OrgArtifactImport(ctx, owner, org, "echo", next.ID, false)
	want, _ := req.Manifest.Digest()
	if err != nil || status.State != "succeeded" || status.ArtifactID != want || status.DownloadedBytes != 4 {
		t.Fatalf("success %+v %v", status, err)
	}
	raw, _ := json.Marshal(work)
	if strings.Contains(string(raw), work.Lease) || strings.Contains(string(raw), "models.example") {
		t.Fatal("worker inputs leaked to JSON")
	}
}
func TestPgArtifactImportAuthorizationQuotaAndQueuedCancel(t *testing.T) {
	s, owner, org := newImportTestStore(t)
	ctx := t.Context()
	reader, err := s.IssueOrgServiceKey(ctx, owner, org, "reader", []string{OrgReadApps}, 60)
	if err != nil {
		t.Fatal(err)
	}
	foreign, _, err := s.IssueLocalIdentity(ctx, "outsider", "outsider@example.test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateArtifactImport(ctx, reader.Token, org, "echo", importRequest("v1")); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.CreateArtifactImport(ctx, foreign, org, "echo", importRequest("v1")); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	jobs := make([]ArtifactImport, MaxPendingImports)
	for i := range jobs {
		job, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest(fmt.Sprint(i)))
		if err != nil {
			t.Fatal(err)
		}
		jobs[i] = job
	}
	if _, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("overflow")); !errors.Is(err, ErrImportLimit) {
		t.Fatal("count bound", err)
	}
	if _, err := s.OrgArtifactImport(ctx, reader.Token, org, "echo", jobs[0].ID, true); !errors.Is(err, ErrForbidden) {
		t.Fatal(err)
	}
	if _, err := s.OrgArtifactImport(ctx, foreign, org, "echo", jobs[0].ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	for _, job := range jobs {
		cancelled, err := s.OrgArtifactImport(ctx, owner, org, "echo", job.ID, true)
		if err != nil || cancelled.State != "cancelled" {
			t.Fatalf("queued cancel %+v %v", cancelled, err)
		}
	}
	// Two maximum-size manifests consume the full outstanding-byte allowance.
	req := importRequest("large-a")
	req.Manifest.Files[0].Size = 17_545_914_364
	selected, err := s.CreateArtifactImport(ctx, owner, org, "echo", req)
	if err != nil {
		t.Fatal("selected model exceeds the old queue allowance", err)
	}
	if _, err := s.OrgArtifactImport(ctx, owner, org, "echo", selected.ID, true); err != nil {
		t.Fatal(err)
	}
	req.Manifest.Files[0].Size = appspec.MaxArtifactBytes
	if _, err := s.CreateArtifactImport(ctx, owner, org, "echo", req); err != nil {
		t.Fatal(err)
	}
	req.SourceRevision = "large-b"
	if _, err := s.CreateArtifactImport(ctx, owner, org, "echo", req); err != nil {
		t.Fatal(err)
	}
	req.SourceRevision = "large-c"
	if _, err := s.CreateArtifactImport(ctx, owner, org, "echo", req); !errors.Is(err, ErrImportLimit) {
		t.Fatal("byte bound", err)
	}
}
func TestPgArtifactImportCreationAndNameReuseFence(t *testing.T) {
	s, owner, org := newImportTestStore(t)
	ctx := t.Context()
	before, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("before-create"))
	if err != nil {
		t.Fatal(err)
	}
	work, err := s.ClaimArtifactImport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	spec, err := ParseLocalOrgSpec("echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, _ := spec.Digest()
	if _, err := s.DeployOrgApp(ctx, owner, org, "echo", raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishArtifactImport(ctx, work.ID, work.Lease, appartifact.PrepareReport{}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OrgArtifactImport(ctx, owner, org, "echo", before.ID, false); !errors.Is(err, ErrNotFound) {
		t.Fatal("pre-create job crossed incarnation", err)
	}
	live, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("live"))
	if err != nil {
		t.Fatal(err)
	}
	work, err = s.ClaimArtifactImport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	deletion, err := s.DeleteOrgApp(ctx, owner, org, "echo")
	if err != nil || deletion.Phase != "deleted" {
		t.Fatalf("delete %+v %v", deletion, err)
	}
	if _, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("too-early")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("import before repository retirement: %v", err)
	}
	pending, err := s.PendingRepositoryDeletions(ctx, 10)
	if err != nil || len(pending) != 1 {
		t.Fatalf("repository retirement %+v %v", pending, err)
	}
	if err := s.RemoveRetiredRepository(ctx, pending[0], nil); err != nil {
		t.Fatal(err)
	}
	// A retired name can import new weights before its next deployment.
	retired, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("retired-new-weights"))
	if err != nil {
		t.Fatal(err)
	}
	retiredWork, err := s.ClaimArtifactImport(ctx)
	if err != nil || retiredWork.ID != retired.ID {
		t.Fatalf("retired claim %+v %v", retiredWork, err)
	}
	if err := s.FinishArtifactImport(ctx, retiredWork.ID, retiredWork.Lease, appartifact.PrepareReport{DownloadedBytes: 4}, ""); err != nil {
		t.Fatal(err)
	}
	if status, err := s.OrgArtifactImport(ctx, owner, org, "echo", retired.ID, false); err != nil || status.State != "succeeded" {
		t.Fatalf("retired completion %+v %v", status, err)
	}
	if _, err := s.DeployOrgApp(ctx, owner, org, "echo", raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishArtifactImport(ctx, work.ID, work.Lease, appartifact.PrepareReport{}, ""); err != nil {
		t.Fatal(err)
	}
	var state, code string
	if err := s.pool.QueryRow(ctx, `SELECT state,failure_code FROM app_artifact_imports WHERE job_id=$1`, live.ID).Scan(&state, &code); err != nil || state != "failed" || code != "scope_changed" {
		t.Fatalf("stale finish %s %s %v", state, code, err)
	}
}
func TestPgArtifactImportConcurrentAdmissionAndClaim(t *testing.T) {
	s, owner, org := newImportTestStore(t)
	ctx := t.Context()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			_, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest(fmt.Sprint(i)))
			if err != nil && !errors.Is(err, ErrImportLimit) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM app_artifact_imports`).Scan(&count); err != nil || count != 4 {
		t.Fatalf("count %d %v", count, err)
	}
	ids := make(chan string, 8)
	for range 8 {
		wg.Go(func() {
			j, err := s.ClaimArtifactImport(ctx)
			if err == nil {
				ids <- j.ID
			} else if !errors.Is(err, ErrNotFound) {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	close(ids)
	seen := map[string]bool{}
	for id := range ids {
		if seen[id] {
			t.Fatal("duplicate claim")
		}
		seen[id] = true
	}
	if len(seen) != 4 {
		t.Fatalf("claims %d", len(seen))
	}
}

func TestPgArtifactImportRetentionExpiresOnlyUnleasedWorkAndPrunesHistory(t *testing.T) {
	s, owner, org := newImportTestStore(t)
	ctx := t.Context()
	completed, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("completed"))
	if err != nil {
		t.Fatal(err)
	}
	work, err := s.ClaimArtifactImport(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.FinishArtifactImport(ctx, work.ID, work.Lease, appartifact.PrepareReport{}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_imports SET updated_at=clock_timestamp()-interval '8 days' WHERE job_id=$1`, completed.ID); err != nil {
		t.Fatal(err)
	}
	// Successful resubmission keeps its status alive and excludes it from pruning.
	same, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("completed"))
	if err != nil || same.ID != completed.ID {
		t.Fatal(same, err)
	}
	running, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("running"))
	if err != nil {
		t.Fatal(err)
	}
	live, err := s.ClaimArtifactImport(ctx)
	if err != nil || live.ID != running.ID {
		t.Fatal(live, err)
	}
	queued, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("expired-queue"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_imports SET deadline=clock_timestamp()-interval '1 hour' WHERE job_id IN ($1,$2)`, running.ID, queued.ID); err != nil {
		t.Fatal(err)
	}
	removed, err := s.PruneArtifactImportHistory(ctx, ArtifactImportHistoryRetention, 100)
	if err != nil || removed != 0 {
		t.Fatal(removed, err)
	}
	status, err := s.OrgArtifactImport(ctx, owner, org, "echo", queued.ID, false)
	if err != nil || status.State != "failed" || status.FailureCode != "import_expired" {
		t.Fatal(status, err)
	}
	status, err = s.OrgArtifactImport(ctx, owner, org, "echo", running.ID, false)
	if err != nil || status.State != "running" {
		t.Fatal("live lease was pruned", status, err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_imports SET lease_until=clock_timestamp()-interval '1 second' WHERE job_id=$1`, running.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneArtifactImportHistory(ctx, ArtifactImportHistoryRetention, 100); err != nil {
		t.Fatal(err)
	}
	var erased bool
	if err := s.pool.QueryRow(ctx, `SELECT request IS NULL AND lease_hash IS NULL AND state='failed' FROM app_artifact_imports WHERE job_id=$1`, running.ID).Scan(&erased); err != nil || !erased {
		t.Fatal("expired source retained", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_imports SET updated_at=clock_timestamp()-interval '8 days' WHERE job_id IN ($1,$2)`, running.ID, queued.ID); err != nil {
		t.Fatal(err)
	}
	removed, err = s.PruneArtifactImportHistory(ctx, ArtifactImportHistoryRetention, 1)
	if err != nil || removed != 1 {
		t.Fatal("batch bound", removed, err)
	}
	removed, err = s.PruneArtifactImportHistory(ctx, ArtifactImportHistoryRetention, 100)
	if err != nil || removed != 1 {
		t.Fatal(removed, err)
	}
	if _, err := s.OrgArtifactImport(ctx, owner, org, "echo", completed.ID, false); err != nil {
		t.Fatal("refreshed success removed", err)
	}
	if _, err := s.PruneArtifactImportHistory(ctx, time.Hour, 100); !errors.Is(err, ErrInvalid) {
		t.Fatal("unsafe TTL accepted", err)
	}
}

// A failed job's status explains itself with a catalog message and docs slug, never raw errors.
func TestDescribeImportFailure(t *testing.T) {
	ok := describeImportFailure(ArtifactImport{State: "succeeded"})
	if ok.FailureMessage != "" || ok.FailureDocs != "" {
		t.Fatalf("success described: %+v", ok)
	}
	quota := describeImportFailure(ArtifactImport{State: "failed", FailureCode: appartifact.ImportStorageQuota})
	if !strings.Contains(quota.FailureMessage, "quota") || quota.FailureDocs != "errors#storage_quota_exceeded" {
		t.Fatalf("quota: %+v", quota)
	}
	legacy := describeImportFailure(ArtifactImport{State: "failed", FailureCode: "retired_code"})
	if legacy.FailureCode != "retired_code" || legacy.FailureDocs != "errors#import_failed" || legacy.FailureMessage == "" {
		t.Fatalf("unknown stored code: %+v", legacy)
	}
	if importFailureCode("anything: s3 bucket secret") != appartifact.ImportFailed || importFailureCode(appartifact.ImportChecksumMismatch) != appartifact.ImportChecksumMismatch {
		t.Fatal("unlisted code stored")
	}
}

func TestPgArtifactImportRecordsSpecificFailure(t *testing.T) {
	s, owner, org := newImportTestStore(t)
	ctx := t.Context()
	for _, tc := range []struct{ failure, want string }{
		{appartifact.ImportStorageInventory, appartifact.ImportStorageInventory},
		{"not a documented code", appartifact.ImportFailed},
	} {
		job, err := s.CreateArtifactImport(ctx, owner, org, "echo", importRequest("rev-"+tc.want))
		if err != nil {
			t.Fatal(err)
		}
		work, err := s.ClaimArtifactImport(ctx)
		if err != nil || work.ID != job.ID {
			t.Fatalf("claim %+v %v", work, err)
		}
		if err := s.FinishArtifactImport(ctx, work.ID, work.Lease, appartifact.PrepareReport{DownloadedBytes: 2}, tc.failure); err != nil {
			t.Fatal(err)
		}
		status, err := s.OrgArtifactImport(ctx, owner, org, "echo", job.ID, false)
		if err != nil || status.State != "failed" || status.FailureCode != tc.want || status.FailureDocs != "errors#"+tc.want || status.FailureMessage == "" || status.DownloadedBytes != 2 {
			t.Fatalf("status %+v %v", status, err)
		}
	}
}
