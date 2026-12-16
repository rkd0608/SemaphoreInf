package appartifact_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

func quotaPG(t *testing.T) (*appdir.Store, *pgx.Conn, string) {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("SEMA_TEST_PG required for actual durable quota integration")
	}
	ctx := t.Context()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("quota_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	dsn += sep + "search_path=" + schema
	store, err := appdir.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		_ = conn.Close(context.Background())
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(context.Background())
	})
	paths, err := filepath.Glob("../../infra/migrations/[0-9][0-9][0-9][0-9]_*.sql")
	if err != nil {
		t.Fatal(err)
	}
	var migrations []string
	for _, p := range paths {
		if filepath.Base(p) >= "0004" {
			migrations = append(migrations, p)
		}
	}
	if err = store.Migrate(ctx, migrations...); err != nil {
		t.Fatal(err)
	}
	token, _, err := store.IssueLocalIdentity(ctx, "quota-test-owner", "quota@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, token, "quota")
	if err != nil {
		t.Fatal(err)
	}
	return store, conn, org.ID
}
func quotaObjects(t *testing.T, endpoint, bucket string, real bool, q *appdir.Store) (*appartifact.ObjectStore, *s3.Client) {
	t.Helper()
	user, password := "fixture", "fixture-only"
	if real {
		user, password = os.Getenv("MINIO_ROOT_USER"), os.Getenv("MINIO_ROOT_PASSWORD")
	}
	client := s3.New(s3.Options{Region: "us-east-1", BaseEndpoint: &endpoint, UsePathStyle: true, RetryMaxAttempts: 1, Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
		return aws.Credentials{AccessKeyID: user, SecretAccessKey: password}, nil
	})})
	if real {
		if _, err := client.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: &bucket}); err != nil {
			t.Fatal(err)
		}
		if _, err := client.PutBucketVersioning(t.Context(), &s3.PutBucketVersioningInput{Bucket: &bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err != nil {
			t.Fatal(err)
		}
	}
	obj, err := appartifact.NewObjectStore(client, bucket)
	if err != nil {
		t.Fatal(err)
	}
	if err = obj.UseQuota(q); err != nil {
		t.Fatal(err)
	}
	return obj, client
}
func quotaManifest(data []byte) appspec.ArtifactManifest {
	return appspec.ArtifactManifest{MountPath: appspec.ArtifactMountRoot, Files: []appspec.ArtifactFile{{Path: "weights", Size: int64(len(data)), SHA256: fmt.Sprintf("sha256:%x", sha256.Sum256(data))}}}
}
func checksum(data []byte) string {
	sum := sha256.Sum256(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}
func quotaPut(t *testing.T, grant appartifact.UploadGrant, data []byte) int {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPut, grant.URL, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	req.Header = grant.Headers.Clone()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}
func quotaExpire(t *testing.T, conn *pgx.Conn, org string) {
	t.Helper()
	if _, err := conn.Exec(t.Context(), `UPDATE app_artifact_storage_objects SET write_until=clock_timestamp()-interval '1 second' WHERE org_id=$1`, org); err != nil {
		t.Fatal(err)
	}
}
func quotaUsage(t *testing.T, q *appdir.Store, org string) int64 {
	t.Helper()
	usage, err := q.ArtifactStorageUsage(t.Context(), org)
	if err != nil {
		t.Fatal(err)
	}
	return usage.ReservedBytes
}
func quotaInventory(t *testing.T, obj *appartifact.ObjectStore, org string) int64 {
	t.Helper()
	entries, err := obj.InventoryPayloads(t.Context(), org)
	if err != nil {
		t.Fatal(err)
	}
	var n int64
	for _, size := range entries {
		n += size
	}
	return n
}

func TestQuotaPGUploadsCopiesAndPublicImports(t *testing.T) {
	for _, mode := range []string{"fixture", "minio"} {
		t.Run(mode, func(t *testing.T) {
			real := mode == "minio"
			endpoint := os.Getenv("SEMA_TEST_MINIO")
			if real && endpoint == "" {
				t.Skip("SEMA_TEST_MINIO required for actual object-store contract")
			}
			if !real {
				endpoint, _ = appartifact.QuotaTestEndpoint(t, nil)
			}
			q, conn, org := quotaPG(t)
			ctx := t.Context()
			source, _ := quotaObjects(t, endpoint, fmt.Sprintf("quota-source-%d", time.Now().UnixNano()), real, q)
			target, _ := quotaObjects(t, endpoint, fmt.Sprintf("quota-target-%d", time.Now().UnixNano()), real, q)
			good, bad := []byte("data"), []byte("nope")
			manifest := quotaManifest(good)
			status, err := source.StartUpload(ctx, org, "echo", manifest)
			if err != nil {
				t.Fatal(err)
			}
			wrong, err := source.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(bad))
			if err != nil {
				t.Fatal(err)
			}
			if code := quotaPut(t, wrong, bad); code != 200 {
				t.Fatal("wrong bytes request", code)
			}
			if _, err = source.CompleteUpload(ctx, org, "echo", status.ID); !errors.Is(err, appartifact.ErrObjectUploadIntegrity) {
				t.Fatal("bad file accepted", err)
			}
			grant, err := source.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(good))
			if err != nil {
				t.Fatal(err)
			}
			a, _ := url.Parse(wrong.URL)
			b, _ := url.Parse(grant.URL)
			if a.Path == b.Path {
				t.Fatal("repair reused a physical key")
			}
			if code := quotaPut(t, grant, good); code != 200 {
				t.Fatal(code)
			}
			before := quotaInventory(t, source, org)
			if code := quotaPut(t, grant, good); code != 412 {
				t.Fatal("replay not conditional", code)
			}
			if after := quotaInventory(t, source, org); after != before {
				t.Fatal("replay created another payload version")
			}
			same, err := source.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(good))
			if err != nil {
				t.Fatal(err)
			}
			c, _ := url.Parse(same.URL)
			if c.Path != b.Path {
				t.Fatal("retry charged another attempt")
			}
			if status, err = source.UploadStatus(ctx, org, "echo", status.ID); err != nil || status.Files[0].Offset != 4 {
				t.Fatalf("status %+v %v", status, err)
			}
			if _, err = source.CompleteUpload(ctx, org, "echo", status.ID); err != nil {
				t.Fatal(err)
			}
			grants, err := source.DownloadGrants(ctx, org, "echo", manifest)
			if err != nil {
				t.Fatal(err)
			}
			part := grants[0].Parts[0]
			req, _ := http.NewRequestWithContext(ctx, http.MethodGet, part.URL, nil)
			req.Header = part.Headers.Clone()
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || !bytes.Equal(raw, good) {
				t.Fatalf("download %q %v", raw, err)
			}
			used := quotaUsage(t, q, org)
			if err = q.SetArtifactStorageLimit(ctx, org, used+1); err != nil {
				t.Fatal(err)
			}
			if _, err = source.CopyBundle(ctx, target, org, "echo", manifest); !errors.Is(err, appartifact.ErrStorageQuota) {
				t.Fatal("copy escaped quota", err)
			}
			if quotaInventory(t, target, org) != 0 {
				t.Fatal("over-quota copy wrote bytes")
			}
			// Imports take the same physical write path and cannot bypass its allowance.
			publicData := []byte("public")
			if _, _, err = source.ImportPublic(ctx, org, "public", quotaManifest(publicData), map[string]string{"weights": "https://models.example/weights"}, appartifact.QuotaTestImporter(publicData)); !errors.Is(err, appartifact.ErrStorageQuota) {
				t.Fatal("import escaped quota", err)
			}
			if err = q.SetArtifactStorageLimit(ctx, org, 0); err != nil {
				t.Fatal(err)
			}
			results := make(chan error, 8)
			var wg sync.WaitGroup
			for range 8 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, err := source.CopyBundle(ctx, target, org, "echo", manifest)
					results <- err
				}()
			}
			wg.Wait()
			close(results)
			for err := range results {
				if err != nil {
					t.Fatal(err)
				}
			}
			copied := quotaInventory(t, target, org)
			if _, err = source.CopyBundle(ctx, target, org, "echo", manifest); err != nil {
				t.Fatal(err)
			}
			if quotaInventory(t, target, org) != copied {
				t.Fatal("copy retry created extra physical versions")
			}
			if _, _, err = source.ImportPublic(ctx, org, "public", quotaManifest(publicData), map[string]string{"weights": "https://models.example/weights"}, appartifact.QuotaTestImporter(publicData)); err != nil {
				t.Fatal(err)
			}
			actual := quotaInventory(t, source, org) + quotaInventory(t, target, org)
			if quotaUsage(t, q, org) < actual {
				t.Fatal("retained bytes exceed durable reservation")
			}
			prefix, _ := appartifact.ObjectPrefix(org, "echo", manifest)
			quotaExpire(t, conn, org)
			if err = target.DeleteBundle(ctx, prefix); err != nil {
				t.Fatal(err)
			}
			// Recopying a deleted receipt uses a fresh physical generation; the old key
			// remains fenced and content-addressed blob sharing still works.
			if _, err = source.CopyBundle(ctx, target, org, "echo", manifest); err != nil {
				t.Fatal("recopy after delete", err)
			}
			if err = target.VerifyCompleted(ctx, org, appspec.Spec{Name: "echo", Artifacts: &manifest}); err != nil {
				t.Fatal(err)
			}
			if quotaUsage(t, q, org) < quotaInventory(t, source, org)+quotaInventory(t, target, org) {
				t.Fatal("delete/recreate undercount")
			}
		})
	}
}

func TestQuotaPGLateUploadCannotResurrectDeletedPayload(t *testing.T) {
	q, conn, org := quotaPG(t)
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	endpoint, _ := appartifact.QuotaTestEndpoint(t, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/upload-attempts/") && r.Header.Get("X-Amz-Meta-Sema-Retired") == "" {
				once.Do(func() { close(entered); <-release })
			}
			next.ServeHTTP(w, r)
		})
	})
	obj, _ := quotaObjects(t, endpoint, "source", false, q)
	ctx := t.Context()
	data := []byte("data")
	manifest := quotaManifest(data)
	status, err := obj.StartUpload(ctx, org, "echo", manifest)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := obj.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(data))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL, bytes.NewReader(data))
		req.Header = grant.Headers.Clone()
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- 0
			return
		}
		defer resp.Body.Close()
		done <- resp.StatusCode
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("upload did not enter")
	}
	quotaExpire(t, conn, org)
	prefix, _ := appartifact.ObjectPrefix(org, "echo", manifest)
	err = obj.DeleteBundle(ctx, prefix)
	close(release)
	code := <-done
	if err != nil || code != 412 {
		t.Fatalf("delete=%v delayed response=%d", err, code)
	}
	if quotaUsage(t, q, org) != 0 || quotaInventory(t, obj, org) != 0 {
		t.Fatal("late upload resurrected refunded storage")
	}
	status, err = obj.StartUpload(ctx, org, "echo", manifest)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := obj.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(data))
	if err != nil {
		t.Fatal(err)
	}
	a, _ := url.Parse(grant.URL)
	b, _ := url.Parse(fresh.URL)
	if a.Path == b.Path {
		t.Fatal("deleted grant key reused")
	}
	if code = quotaPut(t, fresh, data); code != 200 {
		t.Fatal(code)
	}
	if code = quotaPut(t, grant, data); code != 412 {
		t.Fatal("old URL reopened", code)
	}
}

func TestQuotaPGInventoryCountsAllVersionsAndKeepsReservations(t *testing.T) {
	q, conn, org := quotaPG(t)
	ctx := t.Context()
	endpoint, _ := appartifact.QuotaTestEndpoint(t, nil)
	obj, client := quotaObjects(t, endpoint, "source", false, q)
	legacy := "release-artifacts/" + org + "/echo/" + strings.Repeat("a", 64) + "/files/weights"
	for range 2 {
		if _, err := client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("source"), Key: &legacy, Body: bytes.NewReader([]byte("data"))}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := conn.Exec(ctx, `INSERT INTO app_artifact_storage_accounts(org_id,inventory_ready) VALUES($1,false)`, org); err != nil {
		t.Fatal(err)
	}
	scans := map[string]func() (map[string]int64, error){obj.StorageScope(): func() (map[string]int64, error) { return obj.InventoryPayloads(ctx, org) }}
	if err := q.ReconcileArtifactStorage(ctx, org, scans, false); !errors.Is(err, appartifact.ErrStorageInventory) {
		t.Fatal("unfenced legacy reconciliation", err)
	}
	if err := q.ReconcileArtifactStorage(ctx, org, scans, true); err != nil {
		t.Fatal(err)
	}
	if quotaUsage(t, q, org) != 8 {
		t.Fatal("noncurrent versions missing")
	}
	// Reserve a signed key which has not arrived. An absent scan cannot refund it.
	manifest := quotaManifest([]byte("late"))
	status, err := obj.StartUpload(ctx, org, "other", manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = obj.SignUploadChunk(ctx, org, "other", status.ID, 0, 0, checksum([]byte("late"))); err != nil {
		t.Fatal(err)
	}
	before := quotaUsage(t, q, org)
	if err = q.ReconcileArtifactStorage(ctx, org, scans, true); err != nil {
		t.Fatal(err)
	}
	if quotaUsage(t, q, org) != before {
		t.Fatal("inventory released unconfirmed pending writes")
	}
	// Omitting a previously accounted physical store refuses atomically.
	if err = q.ReconcileArtifactStorage(ctx, org, map[string]func() (map[string]int64, error){"missing": func() (map[string]int64, error) { return nil, nil }}, true); !errors.Is(err, appartifact.ErrStorageInventory) {
		t.Fatal("missing historical scope accepted", err)
	}
}

func TestQuotaPGMinIOInFlightBodyIsFenced(t *testing.T) {
	endpoint := os.Getenv("SEMA_TEST_MINIO")
	if endpoint == "" {
		t.Skip("SEMA_TEST_MINIO required")
	}
	q, conn, org := quotaPG(t)
	obj, _ := quotaObjects(t, endpoint, fmt.Sprintf("quota-stream-%d", time.Now().UnixNano()), true, q)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	data := []byte("payload still streaming when deletion begins")
	manifest := quotaManifest(data)
	status, err := obj.StartUpload(ctx, org, "echo", manifest)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := obj.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(data))
	if err != nil {
		t.Fatal(err)
	}
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, grant.URL, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.ContentLength = int64(len(data))
	req.Header = grant.Headers.Clone()
	result := make(chan int, 1)
	go func() {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			result <- 0
			return
		}
		defer resp.Body.Close()
		result <- resp.StatusCode
	}()
	// The request cannot commit: half the declared body has not been supplied.
	if _, err = writer.Write(data[:len(data)/2]); err != nil {
		t.Fatal(err)
	}
	quotaExpire(t, conn, org)
	prefix, _ := appartifact.ObjectPrefix(org, "echo", manifest)
	// The real endpoint may serialize HEAD/CAS behind the unfinished PUT.
	// A bounded attempt must retain both the reservation and durable write fence.
	deletionCtx, stop := context.WithTimeout(ctx, 300*time.Millisecond)
	err = obj.DeleteBundle(deletionCtx, prefix)
	stop()
	if err == nil {
		t.Fatal("expected the actual endpoint to wait for its open PUT")
	}
	if quotaUsage(t, q, org) == 0 {
		t.Fatal("uncertain in-flight deletion refunded payload")
	}
	_, _ = writer.Write(data[len(data)/2:])
	_ = writer.Close()
	select {
	case code := <-result:
		if code != 200 && code != 412 {
			t.Fatalf("in-flight PUT returned %d", code)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	// Resume the durable operation after the store can establish its fence.
	if err = obj.DeleteBundle(ctx, prefix); err != nil {
		t.Fatal(err)
	}
	if quotaUsage(t, q, org) != 0 || quotaInventory(t, obj, org) != 0 {
		t.Fatal("finished deletion retained or resurrected payload")
	}
	if code := quotaPut(t, grant, data); code != 412 {
		t.Fatal("old grant reopened refunded storage", code)
	}

}

func TestQuotaPGRefusesUnsupportedConditionalStores(t *testing.T) {
	for _, condition := range []string{"If-None-Match", "If-Match", "X-Amz-Checksum-Sha256"} {
		t.Run(condition, func(t *testing.T) {
			q, _, org := quotaPG(t)
			endpoint, _ := appartifact.QuotaTestEndpoint(t, func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { r.Header.Del(condition); next.ServeHTTP(w, r) })
			})
			obj, _ := quotaObjects(t, endpoint, "source", false, q)
			if _, err := obj.StartUpload(t.Context(), org, "echo", quotaManifest([]byte("data"))); err == nil {
				t.Fatal("unsupported store accepted")
			}
			if quotaUsage(t, q, org) != 0 {
				t.Fatal("tenant charged before capability refusal")
			}
			if quotaInventory(t, obj, org) != 0 {
				t.Fatal("tenant objects written before capability refusal")
			}
		})
	}
}

func TestQuotaPGRetentionAndBlobDeletionKeepAccounting(t *testing.T) {
	q, conn, org := quotaPG(t)
	ctx := t.Context()
	endpoint, _ := appartifact.QuotaTestEndpoint(t, nil)
	obj, client := quotaObjects(t, endpoint, "source", false, q)
	data := []byte("data")
	manifest := quotaManifest(data)
	status, err := obj.StartUpload(ctx, org, "echo", manifest)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := obj.SignUploadChunk(ctx, org, "echo", status.ID, 0, 0, checksum(data))
	if err != nil {
		t.Fatal(err)
	}
	if code := quotaPut(t, grant, data); code != 200 {
		t.Fatal(code)
	}
	if _, err = obj.CompleteUpload(ctx, org, "echo", status.ID); err != nil {
		t.Fatal(err)
	}
	prefix, _ := appartifact.ObjectPrefix(org, "echo", manifest)
	// Age the trusted fixture receipt within its existing bounded metadata
	// reservation, so retention can execute without waiting a day.
	key, err := q.ArtifactObjectKey(ctx, obj.StorageScope(), org, prefix+"complete.json")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String("source"), Key: &key})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(stored.Body)
	_ = stored.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	var receipt map[string]any
	if err = json.Unmarshal(raw, &receipt); err != nil {
		t.Fatal(err)
	}
	receipt["published_at"] = time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	raw, err = json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String("source"), Key: &key, Body: bytes.NewReader(raw)}); err != nil {
		t.Fatal(err)
	}
	quotaExpire(t, conn, org)
	before := quotaUsage(t, q, org)
	report, err := obj.CleanRedundantUploadChunks(ctx, 24*time.Hour, "", 1000)
	if err != nil || report.CleanedBundles != 1 {
		t.Fatalf("retention %+v %v", report, err)
	}
	if quotaUsage(t, q, org) != before-int64(len(data)) {
		t.Fatal("redundant attempts not refunded exactly")
	}
	if err = obj.VerifyCompleted(ctx, org, appspec.Spec{Name: "echo", Artifacts: &manifest}); err != nil {
		t.Fatal("retention damaged completion", err)
	}
	grants, err := obj.DownloadGrants(ctx, org, "echo", manifest)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, grants[0].Parts[0].URL, nil)
	req.Header = grants[0].Parts[0].Headers.Clone()
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || !bytes.Equal(body, data) {
		t.Fatal("retention removed canonical blob", err)
	}
	if err = obj.DeleteBundle(ctx, prefix); err != nil {
		t.Fatal(err)
	}
	if err = obj.DeleteBlob(ctx, org, manifest.Files[0].SHA256); err != nil {
		t.Fatal(err)
	}
	if quotaUsage(t, q, org) != 0 || quotaInventory(t, obj, org) != 0 {
		t.Fatal("blob cleanup retained payload charges")
	}
	if _, _, err = obj.ImportPublic(ctx, org, "echo", manifest, map[string]string{"weights": "https://models.example/weights"}, appartifact.QuotaTestImporter(data)); err != nil {
		t.Fatal("deleted blob could not be recreated", err)
	}
	if quotaUsage(t, q, org) < quotaInventory(t, obj, org) {
		t.Fatal("recreated blob escaped quota")
	}
}
