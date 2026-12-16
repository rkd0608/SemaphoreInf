package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
)

const quotaMigration = "../../../infra/migrations/0098_artifact_storage_quota.sql"

func quotaFixture(t *testing.T, legacy bool) (*Store, string, string) {
	t.Helper()
	s := newOrgRolloutTestStore(t)
	if !legacy {
		if err := s.Migrate(t.Context(), quotaMigration); err != nil {
			t.Fatal(err)
		}
	}
	token, _, err := s.IssueLocalIdentity(t.Context(), "quota-owner", "quota@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(t.Context(), token, "quota")
	if err != nil {
		t.Fatal(err)
	}
	if legacy {
		if err := s.Migrate(t.Context(), quotaMigration); err != nil {
			t.Fatal(err)
		}
	}
	return s, org.ID, "release-artifacts/" + org.ID + "/echo/" + strings.Repeat("a", 64) + "/"
}
func quotaUsed(t *testing.T, s *Store, org string) int64 {
	t.Helper()
	var used int64
	if err := s.pool.QueryRow(t.Context(), `SELECT used_bytes FROM app_artifact_storage_accounts WHERE org_id=$1`, org).Scan(&used); err != nil {
		t.Fatal(err)
	}
	return used
}
func quotaUntil() time.Time { return time.Now().Add(time.Minute) }

func TestPgArtifactStorageConcurrentCapacityAndRetry(t *testing.T) {
	s, org, prefix := quotaFixture(t, false)
	if err := s.SetArtifactStorageLimit(t.Context(), org, 10); err != nil {
		t.Fatal(err)
	}
	// Independent Store values share only durable database state; two physical
	// stores must compete for the same organization allowance.
	results := make(chan error, 20)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			other := &Store{pool: s.pool}
			results <- other.ReserveArtifactObject(t.Context(), fmt.Sprint(i%2), org, fmt.Sprintf("%schunks/0/%d", prefix, i), 1, quotaUntil())
		}(i)
	}
	wg.Wait()
	close(results)
	accepted := 0
	for err := range results {
		if err == nil {
			accepted++
		} else if !errors.Is(err, appartifact.ErrStorageQuota) {
			t.Fatal(err)
		}
	}
	if accepted != 10 || quotaUsed(t, s, org) != 10 {
		t.Fatalf("accepted=%d used=%d", accepted, quotaUsed(t, s, org))
	}
	// A successful key retry is not charged twice, but changing its size refuses.
	rows, err := s.pool.Query(t.Context(), `SELECT store_scope,object_key FROM app_artifact_storage_objects WHERE org_id=$1 LIMIT 1`, org)
	if err != nil {
		t.Fatal(err)
	}
	var scope, key string
	if !rows.Next() {
		t.Fatal("missing reservations")
	}
	if err = rows.Scan(&scope, &key); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if err = s.ReserveArtifactObject(t.Context(), scope, org, key, 1, quotaUntil()); err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveArtifactObject(t.Context(), scope, org, key, 2, quotaUntil()); !errors.Is(err, ErrStateConflict) {
		t.Fatal(err)
	}
	if quotaUsed(t, s, org) != 10 {
		t.Fatal("retry changed charge")
	}
	// Lowering below usage preserves usage and refuses new payloads.
	if err = s.SetArtifactStorageLimit(t.Context(), org, 5); err != nil {
		t.Fatal(err)
	}
	if err = s.ReserveArtifactObject(t.Context(), scope, org, prefix+"new", 0, quotaUntil()); !errors.Is(err, appartifact.ErrStorageQuota) {
		t.Fatal(err)
	}
}

func TestPgArtifactStorageSelectedAttemptsAndDeletion(t *testing.T) {
	s, org, prefix := quotaFixture(t, false)
	ctx := t.Context()
	if err := s.SetArtifactStorageLimit(ctx, org, 8); err != nil {
		t.Fatal(err)
	}
	canonical := prefix + "chunks/0/0"
	attempt := strings.Replace(canonical, "/chunks/", "/upload-attempts/", 1) + "/" + strings.Repeat("b", 64)
	if key, err := s.SelectArtifactUpload(ctx, "store", org, canonical, attempt, 4, quotaUntil()); err != nil || key != attempt {
		t.Fatalf("%s %v", key, err)
	}
	replacement := strings.TrimSuffix(attempt, strings.Repeat("b", 64)) + strings.Repeat("c", 64)
	if _, err := s.SelectArtifactUpload(ctx, "store", org, canonical, replacement, 4, quotaUntil()); err != nil {
		t.Fatal(err)
	}
	keys, err := s.ArtifactUploadKeys(ctx, "store", org, prefix)
	if err != nil || keys[canonical] != replacement || quotaUsed(t, s, org) != 8 {
		t.Fatalf("keys=%v err=%v used=%d", keys, err, quotaUsed(t, s, org))
	}
	called := false
	remove := func(_ []string) error { called = true; return nil }
	if err = s.DeleteArtifactObjects(ctx, "store", org, prefix, remove); !errors.Is(err, ErrStateConflict) || called {
		t.Fatalf("active grant deletion: %v called=%v", err, called)
	}
	if _, err = s.pool.Exec(ctx, `UPDATE app_artifact_storage_objects SET write_until=clock_timestamp()-interval '1 second' WHERE org_id=$1`, org); err != nil {
		t.Fatal(err)
	}
	// Expiration alone never refunds a reservation: failed uploads and old
	// repair attempts remain physical storage until removal is confirmed.
	if err = s.ReserveArtifactObject(ctx, "store", org, prefix+"extra", 1, quotaUntil()); !errors.Is(err, appartifact.ErrStorageQuota) {
		t.Fatal("expiry released quota", err)
	}
	failed := errors.New("uncertain removal")
	if err = s.DeleteArtifactObjects(ctx, "store", org, prefix, func(_ []string) error { return failed }); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	if quotaUsed(t, s, org) != 8 {
		t.Fatal("failed deletion released quota")
	}
	keys, err = s.ArtifactUploadKeys(ctx, "store", org, prefix)
	if err != nil || keys[canonical] != replacement {
		t.Fatal("failed deletion lost selection", keys, err)
	}
	if err = s.DeleteArtifactObjects(ctx, "store", org, prefix, remove); err != nil || !called {
		t.Fatal(err)
	}
	if quotaUsed(t, s, org) != 0 {
		t.Fatal("confirmed deletion retained charge")
	}
	keys, err = s.ArtifactUploadKeys(ctx, "store", org, prefix)
	if err != nil || len(keys) != 0 {
		t.Fatalf("deleted selection survived: %v %v", keys, err)
	}
	if err = s.DeleteArtifactObjects(ctx, "store", org, prefix, remove); err != nil || quotaUsed(t, s, org) != 0 {
		t.Fatal("repeat deletion", err)
	}
}

func TestPgArtifactStorageDeleteSerializesNewGrant(t *testing.T) {
	s, org, prefix := quotaFixture(t, false)
	ctx := t.Context()
	if err := s.ReserveArtifactObject(ctx, "store", org, prefix+"old", 4, quotaUntil()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_storage_objects SET write_until=clock_timestamp()-interval '1 second' WHERE org_id=$1`, org); err != nil {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.DeleteArtifactObjects(ctx, "store", org, prefix, func(_ []string) error { close(entered); <-release; return nil })
	}()
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	grantCtx, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	err := s.ReserveArtifactObject(grantCtx, "store", org, prefix+"new", 3, quotaUntil())
	cancel()
	close(release)
	deletionErr := <-done
	if err == nil || deletionErr != nil {
		t.Fatalf("grant=%v deletion=%v", err, deletionErr)
	}
	if err = s.ReserveArtifactObject(ctx, "store", org, prefix+"new", 3, quotaUntil()); err != nil {
		t.Fatal(err)
	}
	if quotaUsed(t, s, org) != 3 {
		t.Fatal("new reservation lost")
	}
}

func TestPgArtifactStorageLegacyFenceSurvivesMigrationAndLimit(t *testing.T) {
	s, org, prefix := quotaFixture(t, true)
	ctx := t.Context()
	if err := s.SetArtifactStorageLimit(ctx, org, 20); err != nil {
		t.Fatal(err)
	}
	if err := s.Migrate(ctx, quotaMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.ReserveArtifactObject(ctx, "store", org, prefix+"new", 1, quotaUntil()); !errors.Is(err, appartifact.ErrStorageInventory) {
		t.Fatal(err)
	}
	called := false
	if err := s.DeleteArtifactObjects(ctx, "store", org, prefix, func(_ []string) error { called = true; return nil }); !errors.Is(err, appartifact.ErrStorageInventory) || called {
		t.Fatalf("%v called=%v", err, called)
	}
}

func TestPgArtifactStorageRefusesCrossTenantAndBroadPrefixes(t *testing.T) {
	s, org, prefix := quotaFixture(t, false)
	ctx := t.Context()
	for _, bad := range []string{"", "release-artifacts/" + org + "/", strings.TrimSuffix(prefix, "/"), strings.Replace(prefix, "echo/", "echo/../", 1), "release-artifacts/" + org + "/_blobs/", strings.Replace(prefix, org, "org_"+strings.Repeat("f", 64), 1)} {
		called := false
		if err := s.DeleteArtifactObjects(ctx, "store", org, bad, func(_ []string) error { called = true; return nil }); !errors.Is(err, ErrStateConflict) || called {
			t.Fatalf("delete %q %v called=%v", bad, err, called)
		}
		if _, err := s.ArtifactUploadKeys(ctx, "store", org, bad); !errors.Is(err, ErrStateConflict) {
			t.Fatalf("scan %q %v", bad, err)
		}
	}
	canonical := prefix + "chunks/0/0"
	for _, bad := range []string{prefix + "chunks/0/0", prefix + "upload-attempts/1/0/" + strings.Repeat("a", 64), prefix + "upload-attempts/0/0/" + strings.Repeat("A", 64)} {
		if _, err := s.SelectArtifactUpload(ctx, "store", org, canonical, bad, 4, quotaUntil()); !errors.Is(err, ErrStateConflict) {
			t.Fatalf("select %q %v", bad, err)
		}
	}
	for _, deadline := range []time.Time{{}, time.Now().Add(-time.Minute), time.Now().Add(time.Hour)} {
		if err := s.ReserveArtifactObject(ctx, "store", org, canonical, 4, deadline); !errors.Is(err, ErrStateConflict) {
			t.Fatal("deadline", deadline, err)
		}
	}
}

func TestArtifactStorageReservationValidation(t *testing.T) {
	org := "org_" + strings.Repeat("a", 64)
	key := "release-artifacts/" + org + "/echo/" + strings.Repeat("b", 64) + "/chunks/0/0"
	if !validArtifactReservation(org, "store", key, 4) {
		t.Fatal("valid key refused")
	}
	for _, bad := range []string{strings.Replace(key, org, "org_"+strings.Repeat("c", 64), 1), strings.Replace(key, "/echo/", "/echo/../", 1), key + "\x00", key + "\\x", "release-artifacts/" + org + "/"} {
		if validArtifactReservation(org, "store", bad, 4) {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, size := range []int64{-1, MaxArtifactStorageBytes + 1} {
		if validArtifactReservation(org, "store", key, size) {
			t.Fatal("accepted size", size)
		}
	}
	if validArtifactReservation(org, "", key, 4) {
		t.Fatal("accepted empty storage scope")
	}
	blob := "release-artifacts/" + org + "/_blobs/" + strings.Repeat("b", 64) + "/"
	if !validArtifactStoragePrefix(org, "store", blob) {
		t.Fatal("valid blob prefix refused")
	}
}

func TestPgArtifactStorageStaleDeletionCannotRefundNewGeneration(t *testing.T) {
	s, org, prefix := quotaFixture(t, false)
	ctx := t.Context()
	old := prefix + "manifest.json/_writes/" + strings.Repeat("a", 32)
	if err := s.ReserveArtifactObject(ctx, "store", org, old, 4, quotaUntil()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_storage_objects SET write_until=clock_timestamp()-interval '1 second' WHERE org_id=$1`, org); err != nil {
		t.Fatal(err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.DeleteArtifactObjects(ctx, "store", org, prefix, func(_ []string) error { close(entered); <-release; return nil })
	}()
	<-entered
	if err := s.DeleteArtifactObjects(ctx, "store", org, prefix, func(_ []string) error { return nil }); err != nil {
		close(release)
		t.Fatal(err)
	}
	fresh := prefix + "manifest.json/_writes/" + strings.Repeat("b", 32)
	if err := s.ReserveArtifactObject(ctx, "store", org, fresh, 7, quotaUntil()); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err == nil {
		t.Fatal("stale deletion finalized")
	}
	if quotaUsed(t, s, org) != 7 {
		t.Fatal("stale operation refunded fresh payload")
	}
}

func TestPgArtifactStorageInventoryFailureAndEpochFence(t *testing.T) {
	s, org, prefix := quotaFixture(t, true)
	ctx := t.Context()
	failed := errors.New("incomplete provider inventory")
	if err := s.ReconcileArtifactStorage(ctx, org, map[string]func() (map[string]int64, error){"store": func() (map[string]int64, error) { return nil, failed }}, true); !errors.Is(err, failed) {
		t.Fatal(err)
	}
	usage, err := s.ArtifactStorageUsage(ctx, org)
	if err != nil || usage.InventoryReady || usage.ReservedBytes != 0 {
		t.Fatalf("partial inventory published %+v %v", usage, err)
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- s.ReconcileArtifactStorage(ctx, org, map[string]func() (map[string]int64, error){"store": func() (map[string]int64, error) {
			close(entered)
			<-release
			return map[string]int64{prefix + "old": 99}, nil
		}}, true)
	}()
	<-entered
	if err := s.ReconcileArtifactStorage(ctx, org, map[string]func() (map[string]int64, error){"store": func() (map[string]int64, error) { return map[string]int64{prefix + "new": 4}, nil }}, true); err != nil {
		close(release)
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, ErrStateConflict) {
		t.Fatal("stale inventory published", err)
	}
	usage, err = s.ArtifactStorageUsage(ctx, org)
	if err != nil || !usage.InventoryReady || usage.ReservedBytes != 4 {
		t.Fatalf("epoch fence %+v %v", usage, err)
	}
}

func TestPgArtifactStorageRemoteMaintenancePreservesIdleGuard(t *testing.T) {
	s, org, prefix := quotaFixture(t, false)
	ctx := t.Context()
	var timeout string
	if err := s.pool.QueryRow(ctx, `SHOW idle_in_transaction_session_timeout`).Scan(&timeout); err != nil || timeout != "5s" {
		t.Fatalf("idle guard %q %v", timeout, err)
	}
	if err := s.ReserveArtifactObject(ctx, "store", org, prefix+"payload", 4, quotaUntil()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE app_artifact_storage_objects SET write_until=clock_timestamp()-interval '1 second' WHERE org_id=$1`, org); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteArtifactObjects(ctx, "store", org, prefix, func(_ []string) error {
		// Deliberately exceed the actual pgpool guard without an open transaction.
		time.Sleep(5200 * time.Millisecond)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if quotaUsed(t, s, org) != 0 {
		t.Fatal("maintenance did not settle")
	}
	if err := s.pool.QueryRow(ctx, `SHOW idle_in_transaction_session_timeout`).Scan(&timeout); err != nil || timeout != "5s" {
		t.Fatal("idle guard weakened", timeout, err)
	}
}
