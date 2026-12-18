package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/gateway"
)

func TestPgManagedDeploymentLifecycle(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	const db = "../../infra/migrations/"
	if err := store.Migrate(t.Context(), db+"0010_app_organizations.sql", db+"0019_app_organization_archive.sql",
		db+"0021_app_service_key_rotation_audit.sql", db+"0022_app_service_key_permissions.sql",
		db+"0011_app_deployment_revisions.sql", db+"0012_local_rollout_workers.sql", db+"0013_local_rollback.sql", db+"0014_local_traffic_controls.sql",
		db+"0017_app_session_grants.sql", db+"0108_realtime_grants.sql", db+"0023_app_session_duration_policy.sql", db+"0024_app_revision_image_identity.sql",
		db+"0025_local_startup_reports.sql", db+"0042_org_queue_limits.sql", db+"0074_org_app_delete.sql",
		db+"0075_service_key_creator.sql", db+"0076_org_registry_limit.sql", db+"0077_app_incarnations.sql",
		db+"0082_managed_deployments.sql", db+"0099_managed_preparation_outcomes.sql"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 15*time.Second)
	defer stop()
	owner, _, err := store.IssueLocalIdentity(ctx, "managed-owner", "managed-owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(ctx, owner, "managed operation")
	if err != nil {
		t.Fatal(err)
	}
	outsider, _, err := store.IssueLocalIdentity(ctx, "managed-outsider", "outsider@example.test")
	if err != nil {
		t.Fatal(err)
	}
	newAPI := func(directory *appdir.Store) *Server {
		t.Helper()
		api, err := New(directory, admin, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := api.EnableLocalOrganizations(bytes.Repeat([]byte{17}, 32)); err != nil {
			t.Fatal(err)
		}
		if err := api.EnableLocalManagedDeployments(); err != nil {
			t.Fatal(err)
		}
		return api
	}
	api := newAPI(store)
	handler := api.Handler()
	spec, proof := preparedEchoSpec(t, []byte("unused fixture artifact"))
	spec.Artifacts, spec.Probe = nil, nil
	pin, err := proof.Resolve(spec.Image)
	if err != nil {
		t.Fatal(err)
	}
	unsupported := spec
	unsupported.Protocol = "webrtc"
	unsupported.WebRTC = &appspec.WebRTC{ICEUDPPort: 8766}
	unsupportedRaw, err := json.Marshal(unsupported)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appdir.ParseLocalOrgSpec(spec.Name, unsupportedRaw); err != nil {
		t.Fatalf("invalid exclusion fixture: %v", err)
	}
	if _, err := store.SubmitManagedDeployment(ctx, owner, org.ID, spec.Name, "other-transport", unsupportedRaw, nil, &proof); !errors.Is(err, appdir.ErrInvalid) {
		t.Fatalf("limited WebSocket operation accepted another transport: %v", err)
	}
	root := "/v1/orgs/" + org.ID + "/apps/" + spec.Name
	operations := root + "/deploy-operations"
	submit := func(path, key string, extraStartupSeconds, status int) (appdir.OrgManagedDeployment, string, string) {
		t.Helper()
		next := spec
		next.Health.StartupTimeoutS += extraStartupSeconds
		raw, err := json.Marshal(map[string]any{"spec": next, "image_proof": proof})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, bytes.NewReader(raw))
		req.Header.Set("Authorization", "Bearer "+owner)
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("POST %s %q: %d want %d: %s", path, key, w.Code, status, w.Body)
		}
		var env struct {
			Data  appdir.OrgManagedDeployment
			Error string
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		return env.Data, w.Header().Get("Location"), env.Error
	}
	get := func(op appdir.OrgManagedDeployment, state, reason string) appdir.OrgManagedDeployment {
		t.Helper()
		code, _, raw := call(t, handler, http.MethodGet, operations+"/"+op.ID, owner, nil)
		var out struct{ Data appdir.OrgManagedDeployment }
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		if code != http.StatusOK || out.Data.ID != op.ID || out.Data.State != state || (reason != "" && out.Data.Reason != reason) {
			t.Fatalf("operation %s: %d %s; want %s/%s", op.ID, code, raw, state, reason)
		}
		return out.Data
	}
	cancel := func(op appdir.OrgManagedDeployment, status int, reason string) {
		t.Helper()
		code, env, raw := call(t, handler, http.MethodPost, operations+"/"+op.ID+"/cancel", owner, nil)
		if code != status || (reason != "" && env.Error != reason) {
			t.Fatalf("cancel %s: %d %s", op.ID, code, raw)
		}
	}
	reconcile := func() {
		t.Helper()
		if err := store.ReconcileManagedDeployments(ctx); err != nil {
			t.Fatal(err)
		}
	}

	// Treat the first response as lost. A replacement API and DB pool recover its operation.
	initial, location, _ := submit(operations, "initial", 0, http.StatusAccepted)
	if initial.ID == "" || !initial.Committed || initial.SessionPath != "" || location != operations+"/"+initial.ID {
		t.Fatalf("initial receipt: %+v %q", initial, location)
	}
	reopened, err := appdir.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	api = newAPI(reopened)
	handler = api.Handler()
	retry, _, _ := submit(operations, "initial", 0, http.StatusAccepted)
	if retry.ID != initial.ID || retry.RevisionID != initial.RevisionID {
		t.Fatalf("lost reply created duplicate: %+v", retry)
	}
	if _, _, reason := submit(operations, "initial", 1, http.StatusConflict); reason != "operation_key_conflict" {
		t.Fatal(reason)
	}
	if other, _, reason := submit(operations, "overlap", 1, http.StatusConflict); other.ID != initial.ID || reason != "operation_in_progress" {
		t.Fatalf("unexpected overlap result: %+v %s", other, reason)
	}
	if code, _, _ := call(t, handler, http.MethodGet, location, outsider, nil); code != http.StatusNotFound {
		t.Fatalf("foreign org lookup returned %d", code)
	}
	cancel(initial, http.StatusConflict, "already_committed")
	get(initial, "running", "waiting_for_readiness")

	directory := appdir.LocalRolloutDirectory{Store: store, App: spec.Name}
	member, err := store.Join(ctx, appdir.KindAgent, "managed-fixture", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ready := func(id string) {
		t.Helper()
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = c.CloseNow() }()
			for {
				kind, payload, err := c.Read(r.Context())
				if err != nil || c.Write(r.Context(), kind, append([]byte(id+":"), payload...)) != nil {
					return
				}
			}
		}))
		t.Cleanup(upstream.Close)
		address := upstream.Listener.Addr().(*net.TCPAddr)
		rec, _, ok, err := directory.ClaimSlot(ctx, member, appdir.SlotClaim{ReplicaID: id, Host: address.IP.String(), Port: address.Port})
		if err != nil || !ok || rec.ResolvedImage == nil || *rec.ResolvedImage != pin {
			t.Fatalf("claim %s did not carry the pinned image: %+v %v", id, rec.ResolvedImage, err)
		}
		if err := directory.Transition(ctx, member, id, appdir.StateStarting, appdir.StateReady); err != nil {
			t.Fatal(err)
		}
	}
	ready("initial")
	// The normal API sweeper advances saved operations after the restart.
	sweepCtx, stopSweep := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		api.RunSweeper(sweepCtx, 20*time.Millisecond)
	}()
	defer func() { stopSweep(); <-done }()
	for {
		op, err := reopened.ManagedDeployment(ctx, owner, org.ID, spec.Name, initial.ID)
		if err != nil {
			t.Fatal(err)
		}
		if op.State == "succeeded" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	stopSweep()
	<-done
	first := get(initial, "succeeded", "")
	if first.SessionPath != "/v1/apps/echo/sessions" {
		t.Fatal(first)
	}
	authority, err := appdir.NewGateway(ctx, appdir.GatewayConfig{Store: store, ID: "managed-gateway", TTL: time.Minute, QueueTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := gateway.NewAppProxy(gateway.AppProxyConfig{Authority: authority, Authenticator: rolloutTestAuth(org.ID)})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(proxy)
	defer server.Close()
	defer func() {
		shutdown, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if err := proxy.Close(shutdown); err != nil {
			t.Error(err)
		}
	}()
	dial := func() *websocket.Conn {
		t.Helper()
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+first.SessionPath,
			&websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer local-rollout-fixture"}}})
		if err != nil {
			t.Fatal(err)
		}
		return ws
	}
	exchange := func(ws *websocket.Conn, replica string) {
		t.Helper()
		if err := ws.Write(ctx, websocket.MessageText, []byte("useful")); err != nil {
			t.Fatal(err)
		}
		_, response, err := ws.Read(ctx)
		if err != nil || string(response) != replica+":useful" {
			t.Fatalf("echo %q: %v", response, err)
		}
	}
	old := dial()
	defer func() { _ = old.CloseNow() }()
	exchange(old, "initial")
	raw, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	type submission struct {
		op  appdir.OrgManagedDeployment
		err error
	}
	results := make(chan submission, 2)
	for _, directory := range []*appdir.Store{store, reopened} {
		go func() {
			op, err := directory.SubmitManagedDeployment(ctx, owner, org.ID, spec.Name, "unchanged", raw, nil, &proof)
			results <- submission{op: op, err: err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil || b.err != nil || a.op.ID == "" || a.op.ID != b.op.ID {
		t.Fatalf("concurrent equal submissions: %+v %+v", a, b)
	}
	unchanged := a.op
	reconcile()
	if result := get(unchanged, "succeeded", ""); result.RevisionID != initial.RevisionID || result.RolloutID != "" {
		t.Fatalf("identical busy serving revision was replaced: %+v", result)
	}
	cancel(unchanged, http.StatusConflict, "already_committed")

	cancelled, _, _ := submit(operations, "cancelled", 1, http.StatusAccepted)
	cancel(cancelled, http.StatusOK, "")
	cancel(cancelled, http.StatusOK, "")
	reconcile()
	get(cancelled, "cancelled", "cancel_requested")
	current, err := store.OrgApp(ctx, owner, org.ID, spec.Name)
	if err != nil || current.ActiveRevision != initial.RevisionID || current.DesiredRevision != initial.RevisionID {
		t.Fatalf("cancel changed serving target: %+v %v", current, err)
	}
	superseded, _, _ := submit(operations, "superseded", 2, http.StatusAccepted)
	legacy, _, _ := submit(root+"/deployments", "legacy", 3, http.StatusAccepted)
	reconcile()
	get(superseded, "failed", "rollout_superseded")
	activeLegacy, err := store.OrgDeployment(ctx, owner, org.ID, spec.Name, legacy.ID)
	if err != nil || activeLegacy.State != "staged" {
		t.Fatalf("superseded managed operation touched another candidate: %+v %v", activeLegacy, err)
	}
	if _, err := store.CancelOrgDeployment(ctx, owner, org.ID, spec.Name, legacy.ID); err != nil {
		t.Fatal(err)
	}
	serviceKey, err := store.IssueOrgServiceKey(ctx, owner, org.ID, "managed-revocation", []string{appdir.OrgWriteDeploy}, 60)
	if err != nil {
		t.Fatal(err)
	}
	revokedSpec := spec
	revokedSpec.Health.StartupTimeoutS += 5
	revokedRaw, err := json.Marshal(revokedSpec)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := store.SubmitManagedDeployment(ctx, serviceKey.Token, org.ID, spec.Name, "revoked", revokedRaw, nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.RevokeOrgServiceKey(ctx, owner, org.ID, serviceKey.ID); err != nil {
		t.Fatal(err)
	}
	reconcile()
	get(revoked, "failed", "actor_scope_changed")
	failedPreparation, _, _ := submit(operations, "failed-preparation", 3, http.StatusAccepted)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "UPDATE app_managed_deployments SET preparation_attempts=3,preparation_reason='preparation_digest' WHERE operation_id=$1", failedPreparation.ID); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
	reconcile()
	failure := get(failedPreparation, "failed", "preparation_digest")
	if failure.PreparationAttempts != 3 || failure.PreparationReason != "preparation_digest" {
		t.Fatal("preparation failure lost", failure)
	}
	current, err = store.OrgApp(ctx, owner, org.ID, spec.Name)
	if err != nil || current.ActiveRevision != initial.RevisionID || current.DesiredRevision != initial.RevisionID {
		t.Fatal("preparation failure did not preserve serving revision", current, err)
	}
	updated, _, _ := submit(operations, "updated", 4, http.StatusAccepted)
	ready("updated")
	reconcile()
	next := get(updated, "succeeded", "")
	if next.RevisionID == initial.RevisionID || next.RolloutID == "" || !next.Committed {
		t.Fatalf("changed deploy did not commit its candidate: %+v", next)
	}
	cancel(updated, http.StatusConflict, "already_committed")
	newClient := dial()
	defer func() { _ = newClient.CloseNow() }()
	exchange(old, "initial")
	exchange(newClient, "updated")
	if status, err := store.OrgApp(ctx, owner, org.ID, spec.Name); err != nil || status.ActiveRevision != next.RevisionID {
		t.Fatalf("expected active revision %s, got %+v: %v", next.RevisionID, status, err)
	}
}
