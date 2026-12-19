package appdir

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// startupCacheReplica deploys the echo app in a new organization and claims one replica.
func startupCacheReplica(t *testing.T, s *Store, name string) (LocalRolloutDirectory, Member, string) {
	t.Helper()
	ctx := t.Context()
	key, _, err := s.IssueLocalIdentity(ctx, name+"-owner", name+"-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := s.CreateOrganization(ctx, key, name)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile("../../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	var shape map[string]any
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatal(err)
	}
	shape["name"] = name + "-echo"
	raw, _ = json.Marshal(shape)
	spec, err := ParseLocalOrgSpec(name+"-echo", raw)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeployOrgApp(ctx, key, org.ID, spec.Name, raw, digest, nil); err != nil {
		t.Fatal(err)
	}
	dir := LocalRolloutDirectory{Store: s, App: spec.Name}
	m, err := dir.Join(ctx, KindAgent, name+"-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	replica := name + "-replica"
	if _, _, ok, err := dir.ClaimSlot(ctx, m, SlotClaim{ReplicaID: replica, Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
		t.Fatalf("claim: %t, %v", ok, err)
	}
	return dir, m, org.ID
}

func TestPgStartupCacheRegistryIsOrgScoped(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0078_release_evidence.sql", "../../../infra/migrations/0128_startup_caches.sql"); err != nil {
		t.Fatal(err)
	}
	dir, m, orgA := startupCacheReplica(t, s, "cache-a")
	rec := StartupCacheRecord{Key: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64), ArchiveBytes: 100,
		ContentBytes: 400, Files: 3, ManifestSHA256: strings.Repeat("c", 64)}
	if _, found, err := dir.LookupStartupCache(ctx, m, "cache-a-replica", rec.Key); err != nil || found {
		t.Fatalf("empty registry: %v %v", found, err)
	}
	if err := dir.RecordStartupCacheOutcome(ctx, m, "cache-a-replica", StartupCacheOutcomeMiss); err != nil {
		t.Fatal(err)
	}
	if taken, err := dir.StartupCacheTaken(ctx, m, "cache-a-replica", rec.Key, ""); err != nil || taken {
		t.Fatalf("taken before registration: %v %v", taken, err)
	}
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-a-replica", rec, ""); err != nil || !ok {
		t.Fatalf("register: %v %v", ok, err)
	}
	// The first registration of a key wins: a second capture of it is told it did not register.
	other := rec
	other.ArchiveSHA256 = strings.Repeat("d", 64)
	if taken, err := dir.StartupCacheTaken(ctx, m, "cache-a-replica", rec.Key, ""); err != nil || !taken {
		t.Fatalf("taken after registration: %v %v", taken, err)
	}
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-a-replica", other, ""); err != nil || ok {
		t.Fatalf("second registration: %v %v", ok, err)
	}
	// A replacement must name the archive registered now.
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-a-replica", other, strings.Repeat("e", 64)); err != nil || ok {
		t.Fatalf("replacement of another archive: %v %v", ok, err)
	}
	if _, err := dir.RegisterStartupCache(ctx, m, "cache-a-replica", other, "not-hex"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("malformed replacement: %v", err)
	}
	got, found, err := dir.LookupStartupCache(ctx, m, "cache-a-replica", rec.Key)
	if err != nil || !found || got.ArchiveSHA256 != rec.ArchiveSHA256 || got.Catalog {
		t.Fatalf("lookup %+v %v %v", got, found, err)
	}
	owner, err := s.StartupCacheSource(ctx, m, "cache-a-replica", got)
	if err != nil || owner.App != "cache-a-echo" {
		t.Fatalf("source %+v %v", owner, err)
	}
	if err := dir.RecordStartupCacheOutcome(ctx, m, "cache-a-replica", StartupCacheOutcomeTaken); err != nil {
		t.Fatal(err)
	}
	if err := dir.RecordStartupCacheOutcome(ctx, m, "cache-a-replica", "free text"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("free text outcome: %v", err)
	}
	var outcomes []string
	rows, err := s.pool.Query(ctx, `SELECT name FROM app_replica_timeline WHERE replica_id='cache-a-replica' AND kind='startup_cache' ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		_ = rows.Scan(&n)
		outcomes = append(outcomes, n)
	}
	rows.Close()
	if strings.Join(outcomes, ",") != "miss,captured" {
		t.Fatalf("timeline outcomes %v", outcomes)
	}
	// Another organization never reads that cache, even with the same key.
	dirB, mB, _ := startupCacheReplica(t, s, "cache-b")
	if _, found, err := dirB.LookupStartupCache(ctx, mB, "cache-b-replica", rec.Key); err != nil || found {
		t.Fatalf("cross-org lookup: %v %v", found, err)
	}
	// A replica the agent does not own is refused.
	if _, _, err := dirB.LookupStartupCache(ctx, mB, "cache-a-replica", rec.Key); !errors.Is(err, ErrStateConflict) {
		t.Fatalf("foreign replica: %v", err)
	}
	stale := m
	stale.Epoch--
	if _, err := dir.RegisterStartupCache(ctx, stale, "cache-a-replica", rec, ""); err == nil {
		t.Fatal("a superseded epoch registered a cache")
	}
	// Catalog owner caches are the one cross-org exception.
	if _, err := s.pool.Exec(ctx, `UPDATE app_startup_caches SET catalog=true WHERE cache_key=$1`, rec.Key); err != nil {
		t.Fatal(err)
	}
	got, found, err = dirB.LookupStartupCache(ctx, mB, "cache-b-replica", rec.Key)
	if err != nil || !found || !got.Catalog {
		t.Fatalf("catalog lookup %+v %v %v", got, found, err)
	}

	// The operator purge removes a broken cache; the next start of the key misses and captures.
	if n, err := s.PurgeStartupCaches(ctx, orgA, rec.Key); err != nil || n != 1 {
		t.Fatalf("purge: %d %v", n, err)
	}
	if _, found, err := dir.LookupStartupCache(ctx, m, "cache-a-replica", rec.Key); err != nil || found {
		t.Fatalf("lookup after purge: %v %v", found, err)
	}
	if _, err := s.PurgeStartupCaches(ctx, "org_x", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("purge with a malformed organization: %v", err)
	}
}

// A replica whose restore failed replaces exactly the archive it could not restore.
func TestPgStartupCacheRecaptureReplacesTheBrokenArchive(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0078_release_evidence.sql", "../../../infra/migrations/0128_startup_caches.sql"); err != nil {
		t.Fatal(err)
	}
	dir, m, _ := startupCacheReplica(t, s, "cache-r")
	broken := StartupCacheRecord{Key: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64), ArchiveBytes: 100,
		ContentBytes: 400, Files: 3, ManifestSHA256: strings.Repeat("c", 64)}
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-r-replica", broken, ""); err != nil || !ok {
		t.Fatal(ok, err)
	}
	fresh := broken
	fresh.ArchiveSHA256, fresh.ArchiveBytes = strings.Repeat("d", 64), 120
	if taken, err := dir.StartupCacheTaken(ctx, m, "cache-r-replica", broken.Key, broken.ArchiveSHA256); err != nil || taken {
		t.Fatalf("a replacement of the registered archive is not blocked: %v %v", taken, err)
	}
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-r-replica", fresh, broken.ArchiveSHA256); err != nil || !ok {
		t.Fatalf("recapture: %v %v", ok, err)
	}
	got, _, err := dir.LookupStartupCache(ctx, m, "cache-r-replica", broken.Key)
	if err != nil || got.ArchiveSHA256 != fresh.ArchiveSHA256 || got.ArchiveBytes != 120 {
		t.Fatalf("lookup after recapture %+v %v", got, err)
	}
	// A second replica that also failed on the old archive does not overwrite the new one.
	late := fresh
	late.ArchiveSHA256 = strings.Repeat("e", 64)
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-r-replica", late, broken.ArchiveSHA256); err != nil || ok {
		t.Fatalf("late recapture: %v %v", ok, err)
	}
}

// Only a catalog revision's caches are marked catalog, not every app of the catalog owner.
func TestPgStartupCacheCatalogIsSetPerRevision(t *testing.T) {
	s := newOrgRolloutTestStore(t)
	ctx := t.Context()
	if err := s.Migrate(ctx, "../../../infra/migrations/0078_release_evidence.sql", "../../../infra/migrations/0128_startup_caches.sql"); err != nil {
		t.Fatal(err)
	}
	dir, m, org := startupCacheReplica(t, s, "cache-c")
	// The two columns the rule reads, as migration 0110 defines them.
	if _, err := s.pool.Exec(ctx, `
CREATE TABLE catalog_settings (singleton BOOLEAN PRIMARY KEY DEFAULT true, owner_org TEXT);
CREATE TABLE catalog_revisions (app TEXT NOT NULL UNIQUE);
INSERT INTO catalog_settings (singleton, owner_org) VALUES (true, '`+org+`');`); err != nil {
		t.Fatal(err)
	}
	rec := func(c string) StartupCacheRecord {
		return StartupCacheRecord{Key: strings.Repeat(c, 64), ArchiveSHA256: strings.Repeat("b", 64), ArchiveBytes: 100,
			ContentBytes: 400, Files: 3, ManifestSHA256: strings.Repeat("c", 64)}
	}
	catalog := func(key string) bool {
		var v bool
		if err := s.pool.QueryRow(ctx, `SELECT catalog FROM app_startup_caches WHERE cache_key=$1`, key).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	// The catalog owner's ordinary app keeps its caches to itself.
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-c-replica", rec("1"), ""); err != nil || !ok || catalog(strings.Repeat("1", 64)) {
		t.Fatalf("owner app registered a catalog cache: %v %v", ok, err)
	}
	// The same organization's catalog revision app publishes its caches.
	if _, err := s.pool.Exec(ctx, `INSERT INTO catalog_revisions (app) VALUES ('cache-c-echo')`); err != nil {
		t.Fatal(err)
	}
	if ok, err := dir.RegisterStartupCache(ctx, m, "cache-c-replica", rec("2"), ""); err != nil || !ok || !catalog(strings.Repeat("2", 64)) {
		t.Fatalf("catalog revision cache not marked: %v %v", ok, err)
	}
}
