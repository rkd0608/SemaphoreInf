package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type faultControllerConfig struct{ DSN, Cluster, ID, ProviderURL string }
type faultControllerReady struct {
	Member appdir.Member
	Report appdir.ReconcileReport
}

// This provider observes the parent's actual local worker processes and Docker
// resources through loopback. This bounded restart must never create or terminate.
type faultControllerProvider struct{ url string }

func (p faultControllerProvider) Create(context.Context, appdir.CreateRequest) (appdir.CreateResult, error) {
	return appdir.CreateResult{}, errors.New("unexpected create in controller restart fixture")
}

func (p faultControllerProvider) Terminate(context.Context, string) error {
	return errors.New("unexpected terminate in controller restart fixture")
}

func (p faultControllerProvider) List(ctx context.Context, _ string) ([]appdir.ProviderResource, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if err != nil {
		return nil, err
	}
	response, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, errors.New("local provider observation failed")
	}
	var rows []appdir.ProviderResource
	err = json.NewDecoder(response.Body).Decode(&rows)
	return rows, err
}

// TestWorkerFaultControllerProcess owns a real directory controller incarnation
// in a separate process. It reconciles existing workers and renews until killed.
func TestWorkerFaultControllerProcess(t *testing.T) {
	if os.Getenv("SEMA_FAULT_CONTROLLER_CHILD") != "1" {
		t.Skip("subprocess helper")
	}
	ctx := context.Background()
	var cfg faultControllerConfig
	if err := json.NewDecoder(os.Stdin).Decode(&cfg); err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		os.Exit(2)
	}()
	store, err := appdir.Open(ctx, cfg.DSN)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	allocator, err := appdir.NewAllocator(ctx, appdir.AllocatorConfig{Store: store,
		Provider: faultControllerProvider{url: cfg.ProviderURL}, Cluster: cfg.Cluster, ID: cfg.ID, TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	report, err := allocator.Reconcile(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(os.Stdout).Encode(faultControllerReady{Member: allocator.Member(), Report: report}); err != nil {
		t.Fatal(err)
	}
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for range ticker.C {
		if err := store.Renew(ctx, allocator.Member()); err != nil {
			t.Fatal(err)
		}
	}
}

func (r *realFleet) restartFaultController(conn *websocket.Conn, sessionID, allocation, mode, evidence string) map[string]any {
	// The connection remains owned by the caller; this helper never closes it.
	r.t.Helper()
	before := r.controllerSessionSnapshot(sessionID)
	old := r.alloc
	oldMember := old.Member()
	providerAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		rows, err := r.provider.List(req.Context(), "fault-"+mode)
		if err != nil {
			http.Error(w, "local provider observation failed", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(rows)
	}))
	defer providerAPI.Close()
	var ready faultControllerReady
	kill, pid := startFaultProcess(r.t, r.ctx, "TestWorkerFaultControllerProcess", "SEMA_FAULT_CONTROLLER_CHILD", "controller-resources.jsonl", evidence,
		faultControllerConfig{DSN: r.f.dsn, Cluster: "fault-" + mode, ID: oldMember.ID, ProviderURL: providerAPI.URL}, &ready)
	if ready.Member.ID != oldMember.ID || ready.Member.Epoch != oldMember.Epoch+1 || ready.Report != (appdir.ReconcileReport{}) {
		r.t.Fatalf("controller subprocess did not reconcile the existing ledger: %+v", ready)
	}
	if err := old.Release(r.ctx, allocation); !errors.Is(err, appdir.ErrFenced) {
		r.t.Fatalf("old controller released a live worker after replacement: %v", err)
	}
	requireEcho(r.t, r.ctx, conn, "controller-process-live")
	kill()
	started := time.Now()
	requireEcho(r.t, r.ctx, conn, "controller-process-absent")
	afterKill := r.controllerSessionSnapshot(sessionID)
	fresh, err := appdir.NewAllocator(r.ctx, appdir.AllocatorConfig{Store: r.f.store, Provider: r.provider,
		Cluster: "fault-" + mode, ID: oldMember.ID, TTL: 10 * time.Minute})
	if err != nil {
		r.t.Fatal(err)
	}
	if fresh.Member().Epoch != ready.Member.Epoch+1 {
		r.t.Fatalf("controller restart failed to advance its epoch: %+v", fresh.Member())
	}
	if report, err := fresh.Reconcile(r.ctx); err != nil || report != (appdir.ReconcileReport{}) {
		r.t.Fatalf("replacement controller changed the healthy fleet: %+v %v", report, err)
	}
	if err := r.f.store.Renew(r.ctx, ready.Member); !errors.Is(err, appdir.ErrFenced) {
		r.t.Fatalf("killed controller incarnation renewed after replacement: %v", err)
	}
	r.alloc, r.cfg.Allocator = fresh, fresh
	requireEcho(r.t, r.ctx, conn, "controller-process-replaced")
	after := r.controllerSessionSnapshot(sessionID)
	if before != afterKill || before != after {
		r.t.Fatalf("controller loss changed the pinned live session:\nbefore=%s\nafter kill=%s\nafter rejoin=%s", before, afterKill, after)
	}
	r.provider.mu.Lock()
	creates, terminations := len(r.provider.creates), r.provider.terminated["local-proc-"+allocation]
	r.provider.mu.Unlock()
	if creates != 1 || terminations != 0 {
		r.t.Fatalf("controller restart created/terminated workers: %d/%d", creates, terminations)
	}
	return map[string]any{"pid": pid, "id": oldMember.ID, "epoch_before": oldMember.Epoch, "epoch_process": ready.Member.Epoch,
		"epoch_after": fresh.Member().Epoch, "stale_release_fenced": true, "stale_renewal_fenced": true,
		"before": json.RawMessage(before), "after_kill": json.RawMessage(afterKill), "after": json.RawMessage(after),
		"provider_creates": creates, "provider_terminations": terminations,
		"verified_echoes": 3, "recovery_s": time.Since(started).Seconds()}
}

func (r *realFleet) controllerSessionSnapshot(id string) string {
	r.t.Helper()
	var raw string
	err := r.db.QueryRow(r.ctx, `SELECT jsonb_build_object(
'session',jsonb_build_object('session_id',s.session_id,'state',s.state,'started_at',s.started_at,'ended_at',s.ended_at,
 'tenant_id',s.tenant_id,'app',s.app,'org_revision_id',s.org_revision_id,'allocation_id',s.allocation_id,
 'replica_id',s.replica_id,'generation',s.generation,'gateway_epoch',s.gateway_epoch),
'replica',jsonb_build_object('replica_id',r.replica_id,'agent_epoch',r.agent_epoch,'generation',r.generation,'state',r.state,'held',r.held),
'usage_rows',(SELECT count(*) FROM app_usage WHERE session_id=s.session_id),
'allocation',jsonb_build_object('allocation_id',a.allocation_id,'state',a.state,'provider_ref',a.provider_ref))::text
FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id
JOIN app_allocations a ON a.allocation_id=s.allocation_id WHERE s.session_id=$1`, id).Scan(&raw)
	if err != nil {
		r.t.Fatal(err)
	}
	return raw
}
