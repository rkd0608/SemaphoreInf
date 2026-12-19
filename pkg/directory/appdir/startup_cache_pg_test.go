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
	dir, m, _ := startupCacheReplica(t, s, "cache-a")
	rec := StartupCacheRecord{Key: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64), ArchiveBytes: 100,
		ContentBytes: 400, Files: 3, ManifestSHA256: strings.Repeat("c", 64)}
	if _, found, err := dir.LookupStartupCache(ctx, m, "cache-a-replica", rec.Key); err != nil || found {
		t.Fatalf("empty registry: %v %v", found, err)
	}
	if err := dir.RecordStartupCacheOutcome(ctx, m, "cache-a-replica", StartupCacheOutcomeMiss); err != nil {
		t.Fatal(err)
	}
	if err := dir.RegisterStartupCache(ctx, m, "cache-a-replica", rec); err != nil {
		t.Fatal(err)
	}
	// The first registration of a key wins.
	other := rec
	other.ArchiveSHA256 = strings.Repeat("d", 64)
	if err := dir.RegisterStartupCache(ctx, m, "cache-a-replica", other); err != nil {
		t.Fatal(err)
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
	if err := dir.RegisterStartupCache(ctx, stale, "cache-a-replica", rec); err == nil {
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
}
