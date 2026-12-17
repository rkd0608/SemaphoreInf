package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

func TestAgentLogLimiterBoundsEachAllocationAndSkipsRetries(t *testing.T) {
	var l agentLogLimiter
	now := time.Now()
	if n, retried := l.admit("a/1", 1, 100, now); n != 100 || retried {
		t.Fatalf("first batch %d %v", n, retried)
	}
	if n, retried := l.admit("a/1", 1, 100, now); n != 0 || !retried {
		t.Fatalf("retried batch %d %v", n, retried)
	}
	if n, _ := l.admit("a/1", 2, 100, now); n != agentLogLinesPerMinute-100 {
		t.Fatalf("over the minute's bound: %d", n)
	}
	if n, _ := l.admit("b/1", 1, 5, now); n != 5 {
		t.Fatalf("another allocation shares the bound: %d", n)
	}
	if n, _ := l.admit("a/1", 3, 10, now.Add(time.Minute)); n != 10 {
		t.Fatalf("next minute: %d", n)
	}
}

// A prepared worker's own lines reach the API log with its allocation ID and attributes, and
// the app's platform lines with level and message only.
func TestPgPreparedWorkerShipsItsLogThroughTheAPI(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	files, err := filepath.Glob("../../infra/migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	var migrations []string
	for _, file := range files {
		if filepath.Base(file) >= "0010" {
			migrations = append(migrations, file)
		}
	}
	if err := store.Migrate(t.Context(), migrations...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(t.Context(), "agentlog-owner", "agentlog@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(t.Context(), owner, "agentlog")
	if err != nil {
		t.Fatal(err)
	}
	spec, proof := preparedEchoSpec(t, []byte("unused"))
	spec.Artifacts = nil
	raw, _ := json.Marshal(spec)
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	deployed, err := store.DeployOrgAppWithImageProof(t.Context(), owner, org.ID, spec.Name, raw, digest, nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	const allocation = "agentlog-allocation"
	if _, err := db.Exec(t.Context(), `INSERT INTO app_allocations(allocation_id,cluster,app,spec_sha256,provider_ref,state,controller_id,controller_epoch,org_id,org_revision_id) VALUES ($1,'test',$2,$3,'test-provider','running','test-controller',1,$4,$5)`,
		allocation, spec.Name, digest, org.ID, deployed.ActiveRevision); err != nil {
		t.Fatal(err)
	}
	challenge, err := store.NewWorkerChallenge(t.Context(), allocation, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := store.RedeemWorkerChallenge(t.Context(), challenge, appdir.WorkerRoute{})
	if err != nil {
		t.Fatal(err)
	}
	authority, _, _, err := ingress.GenerateAuthority(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	var apiLog lockedBuffer
	server, err := New(store, admin, nil, slog.New(slog.NewJSONHandler(&apiLog, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableWorkerIngress(authority); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	server.workerEnrollmentRoutes(mux, store)
	server.agentRoutes(mux)
	api := httptest.NewServer(mux)
	defer api.Close()
	front, _ := ingress.NewWorker(1, func(context.Context, string, int64) error { return nil })
	var client *PreparedWorkerClient
	var lastErr error
	last := appdir.AgentLogBatch{Seq: 2, Lines: []appdir.AgentLogLine{{At: time.Now(), Level: "WARN", Msg: "prepared worker leaving"}}}
	client, err = NewPreparedWorkerClientWith(api.URL, allocation, worker.Token, PreparedWorkerOptions{
		Ingress:     front,
		BeforeLeave: func(ctx context.Context) { lastErr = client.ShipAgentLog(ctx, last) },
	})
	if err != nil {
		t.Fatal(err)
	}
	batch := appdir.AgentLogBatch{Seq: 1, Dropped: 2, Lines: []appdir.AgentLogLine{{
		At: time.Now(), Level: "ERROR", Msg: "container start failed",
		Attrs: json.RawMessage(`{"replica_id":"rep_agentlog","error":"exit status 125"}`),
	}}}
	if err := client.ShipAgentLog(t.Context(), batch); !errors.Is(err, appdir.ErrFenced) {
		t.Fatalf("before join: %v", err)
	}
	member, err := client.Join(t.Context(), appdir.KindAgent, allocation, "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // a retry is stored and logged once
		if err := client.ShipAgentLog(t.Context(), batch); err != nil {
			t.Fatal(err)
		}
	}
	var lines []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(apiLog.String()), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && strings.HasPrefix(line["msg"].(string), "worker agent log") {
			lines = append(lines, line)
		}
	}
	if len(lines) != 2 || lines[0]["level"] != "INFO" || lines[0]["allocation_id"] != allocation ||
		lines[0]["worker_level"] != "ERROR" || lines[0]["worker_msg"] != "container start failed" ||
		lines[1]["msg"] != "worker agent log lines dropped" || lines[1]["dropped"] != float64(2) {
		t.Fatalf("API log lines %v", lines)
	}
	if attrs, _ := lines[0]["worker_attrs"].(map[string]any); attrs["replica_id"] != "rep_agentlog" {
		t.Fatalf("operator attributes %v", lines[0]["worker_attrs"])
	}
	var text string
	var count int
	if err := db.QueryRow(t.Context(), `SELECT min(lines->0->>'text'), count(*) FROM app_log_batches
		WHERE org_id=$1 AND replica_id=$2 AND incarnation LIKE 'platform:agent:%'`, org.ID, allocation).Scan(&text, &count); err != nil {
		t.Fatal(err)
	}
	if count != 1 || text != "agent error: container start failed" {
		t.Fatalf("customer line %q x%d", text, count)
	}
	// The last lines are sent before a clean leave ends the epoch, so they are still stored.
	if err := client.Leave(t.Context(), member); err != nil || lastErr != nil {
		t.Fatalf("leave %v, last lines %v", err, lastErr)
	}
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM app_log_batches
		WHERE org_id=$1 AND replica_id=$2 AND incarnation LIKE 'platform:agent:%'`, org.ID, allocation).Scan(&count); err != nil || count != 2 {
		t.Fatalf("last lines stored %d times: %v", count, err)
	}
}
