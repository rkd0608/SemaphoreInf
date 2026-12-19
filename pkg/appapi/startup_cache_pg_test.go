package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// startupCachePgStore is a directory in its own schema with the organization rollout and
// startup cache migrations.
func startupCachePgStore(t *testing.T) (*appdir.Store, *pgx.Conn) {
	t.Helper()
	dsn := os.Getenv("SEMA_TEST_PG")
	if dsn == "" {
		t.Skip("set SEMA_TEST_PG to run the startup cache end-to-end check")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("appapi_cache_%d", time.Now().UnixNano())
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	store, err := appdir.Open(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := pgx.Connect(ctx, dsn+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		store.Close()
		_ = reader.Close(ctx)
		_, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE")
		_ = admin.Close(ctx)
	})
	var paths []string
	for _, name := range []string{
		"0004_app_directory", "0005_app_registry", "0006_app_allocations", "0007_agent_tokens", "0008_app_waiters",
		"0054_fair_waiters", "0009_allocation_endpoint", "0030_app_replica_ingress", "0056_session_reroute",
		"0059_event_outbox", "0060_console_reads", "0061_event_stream", "0062_app_log_batches", "0064_session_measures",
		"0031_allocation_intent", "0032_allocation_children", "0033_worker_stop_receipts", "0034_org_fleet_limits",
		"0043_org_staged_deployment_limits", "0044_org_gpu_type_limits", "0046_app_fleet_budgets",
		"0047_operator_worker_release", "0037_webrtc_attachments", "0048_org_session_end", "0049_resident_session_detach",
		"0050_resident_webrtc_relays", "0073_create_operation", "0077_app_incarnations",
		"0010_app_organizations", "0019_app_organization_archive", "0021_app_service_key_rotation_audit",
		"0022_app_service_key_permissions", "0011_app_deployment_revisions", "0074_org_app_delete",
		"0075_service_key_creator", "0076_org_registry_limit", "0024_app_revision_image_identity",
		"0012_local_rollout_workers", "0025_local_startup_reports", "0013_local_rollback", "0014_local_traffic_controls",
		"0035_replica_timeline", "0039_app_output_opt_in", "0040_recycle_failure_reports", "0017_app_session_grants",
		"0108_realtime_grants", "0023_app_session_duration_policy", "0042_org_queue_limits",
		"0078_release_evidence", "0128_startup_caches",
	} {
		paths = append(paths, "../../infra/migrations/"+name+".sql")
	}
	if err := store.Migrate(ctx, paths...); err != nil {
		t.Fatal(err)
	}
	return store, reader
}

// startupCacheReplica deploys echo in a new organization and claims one replica on a worker.
func startupCachePgReplica(t *testing.T, s *appdir.Store, name string) (appdir.Member, string) {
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
	raw, err := os.ReadFile("../../apps/examples/echo.json")
	if err != nil {
		t.Fatal(err)
	}
	// App names are global in the local registry: one app per organization here.
	var shape map[string]any
	if err := json.Unmarshal(raw, &shape); err != nil {
		t.Fatal(err)
	}
	shape["name"] = name + "-echo"
	raw, _ = json.Marshal(shape)
	spec, err := appdir.ParseLocalOrgSpec(name+"-echo", raw)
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
	dir := appdir.LocalRolloutDirectory{Store: s, App: spec.Name}
	m, err := dir.Join(ctx, appdir.KindAgent, name+"-agent", "local", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	replica := name + "-replica"
	if _, _, ok, err := dir.ClaimSlot(ctx, m, appdir.SlotClaim{ReplicaID: replica, Host: "127.0.0.1", Port: 9876}); err != nil || !ok {
		t.Fatalf("claim: %t, %v", ok, err)
	}
	return m, replica
}

// clientCacheSource is the worker's source over the agent API, as cmd/sema-app binds it.
type clientCacheSource struct {
	client  *PreparedWorkerClient
	member  appdir.Member
	replica string
	last    StartupCacheLookup
}

func (s *clientCacheSource) Lookup(ctx context.Context, key string) (agent.StartupCacheRecord, bool, error) {
	res, err := s.client.LookupStartupCache(ctx, s.member, s.replica, key)
	s.last = res
	return agent.StartupCacheRecord(res.Record), res.Found, err
}

func (s *clientCacheSource) Fetch(ctx context.Context, _ agent.StartupCacheRecord, path string) error {
	return FetchStartupCache(ctx, s.last, path)
}

func (s *clientCacheSource) Store(ctx context.Context, rec agent.StartupCacheRecord, replaces, path string) (bool, error) {
	return s.client.StoreStartupCache(ctx, s.member, s.replica, appdir.StartupCacheRecord(rec), replaces, path)
}

func TestPgStartupCacheRestoresWhatAnEarlierReplicaCaptured(t *testing.T) {
	store, db := startupCachePgStore(t)
	ctx := t.Context()
	m, replica := startupCachePgReplica(t, store, "cache-e2e")
	objects := newCacheObjects()
	client := cacheAPI(t, objects, store, true)
	src := &clientCacheSource{client: client, member: m, replica: replica}
	caches := &agent.StartupCaches{Root: t.TempDir(), Source: src}
	spec := appspec.Spec{Startup: &appspec.Startup{Cache: &appspec.StartupCache{}}}
	key := strings.Repeat("d", 64)

	// First start: a miss. The engine writes its compile cache; the replica captures it. The
	// local directory is named after the container; the source speaks for the directory replica.
	first, err := caches.Prepare(ctx, "container-first", spec, key)
	if err != nil || first.Outcome != agent.StartupCacheMiss {
		t.Fatalf("first start: %+v %v", first, err)
	}
	if err := os.MkdirAll(filepath.Join(first.Source, "triton", "kernels"), 0o755); err != nil {
		t.Fatal(err)
	}
	kernel := bytes.Repeat([]byte("ptx"), 4096)
	if err := os.WriteFile(filepath.Join(first.Source, "triton", "kernels", "k.bin"), kernel, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := client.RecordStartupCacheOutcome(ctx, m, replica, first.Outcome); err != nil {
		t.Fatal(err)
	}
	captured, err := caches.Capture(ctx, first)
	if err != nil || !captured {
		t.Fatalf("capture: %t %v", captured, err)
	}
	if err := client.RecordStartupCacheOutcome(ctx, m, replica, agent.StartupCacheCaptured); err != nil {
		t.Fatal(err)
	}

	// A later start on another host directory: the registry has the key, the archive is
	// fetched through its grant, and the files come back.
	other := &agent.StartupCaches{Root: t.TempDir(), Source: src}
	second, err := other.Prepare(ctx, "container-second", spec, key)
	if err != nil || second.Outcome != agent.StartupCacheHit {
		t.Fatalf("second start: %+v %v", second, err)
	}
	got, err := os.ReadFile(filepath.Join(second.Source, "triton", "kernels", "k.bin"))
	if err != nil || !bytes.Equal(got, kernel) {
		t.Fatalf("restored kernel: %v", err)
	}
	var outcomes []string
	rows, err := db.Query(ctx, `SELECT name FROM app_replica_timeline WHERE replica_id=$1 AND kind='startup_cache' ORDER BY seq`, replica)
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
		t.Fatalf("timeline %v", outcomes)
	}

	// Another organization's worker never sees that cache under the same key.
	m2, replica2 := startupCachePgReplica(t, store, "cache-e2e-b")
	foreign := &agent.StartupCaches{Root: t.TempDir(), Source: &clientCacheSource{client: client, member: m2, replica: replica2}}
	third, err := foreign.Prepare(ctx, "container-third", spec, key)
	if err != nil || third.Outcome != agent.StartupCacheMiss || third.Reason != "absent" {
		t.Fatalf("foreign start: %+v %v", third, err)
	}
}
