package appapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// AgentStore is the directory surface behind the agent API (ADR-060).
type AgentStore interface {
	appdir.AgentDirectory
	AgentForToken(ctx context.Context, token string) (string, error)
	CreateAgentToken(ctx context.Context, agentID string) (string, error)
	Sweep(ctx context.Context) (appdir.SweepResult, error)
}

// Wire error codes; the client maps them back to the directory's sentinel errors.
const (
	codeFenced        = "fenced"
	codeStateConflict = "state_conflict"
)

type agentRequest struct {
	IngressCSR []byte           `json:"ingress_csr,omitempty"`
	Member     appdir.Member    `json:"member"`
	ID         string           `json:"id"`
	Address    string           `json:"address"`
	TTLMillis  int64            `json:"ttl_ms"`
	Claim      appdir.SlotClaim `json:"claim"`
	ReplicaID  string           `json:"replica_id"`
	From       string           `json:"from"`
	To         string           `json:"to"`
	Tail       string           `json:"tail"`
	// Prepared-worker startup reports and stop confirmation.
	Phase  appcontrol.StartupPhase     `json:"phase,omitempty"`
	Report *appdir.StartupFailureWrite `json:"report,omitempty"`
	IDs    []string                    `json:"ids,omitempty"`
	// RecycleReport is a prepared worker's failed recycle (OPS-03).
	RecycleReport *appdir.RecycleFailureWrite `json:"recycle_report,omitempty"`
	// LogBatch is followed app output (ADR-103).
	LogBatch *appdir.LogBatch `json:"log_batch,omitempty"`
	// AgentLog is the prepared worker agent's own WARN and ERROR lines.
	AgentLog *appdir.AgentLogBatch `json:"agent_log,omitempty"`
	// GPUs is the worker's GPU reading (ADR-107).
	GPUs []appdir.GPUReading `json:"gpus,omitempty"`
	// Image is the image ID a prepared replica's container runs (ADR-112).
	Image           string                      `json:"image,omitempty"`
	Generation      int64                       `json:"generation,omitempty"`
	ReleaseEvidence *appcontrol.ReleaseEvidence `json:"release_evidence,omitempty"`
	// Startup cache transport (ADR-153, startup_cache.go).
	CacheKey     string                     `json:"cache_key,omitempty"`
	StartupCache *appdir.StartupCacheRecord `json:"startup_cache,omitempty"`
	CacheChunk   *StartupCacheChunk         `json:"cache_chunk,omitempty"`
	// CacheReplaces names the archive a recapture replaces: one that failed to restore.
	CacheReplaces string `json:"cache_replaces,omitempty"`
	Outcome       string `json:"outcome,omitempty"`
}

type claimResponse struct {
	Record  appdir.AppRecord `json:"record"`
	Replica appdir.Replica   `json:"replica"`
	Claimed bool             `json:"claimed"`
}

func (s *Server) agentRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/agent-tokens", s.createAgentToken)
	call := func(path string, fn func(context.Context, agentRequest) (any, error)) {
		mux.HandleFunc("POST /v1/agent/"+path, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if prepared, ok := s.agents.(preparedWorkerStore); ok && strings.HasPrefix(bearer(r), preparedAgentTokenPrefix) {
				s.preparedAgentCall(w, r, prepared, path)
				return
			}
			agentID, err := s.agents.AgentForToken(r.Context(), bearer(r))
			if err != nil {
				reply(w, http.StatusUnauthorized, nil, "valid agent token required")
				return
			}
			var req agentRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				reply(w, http.StatusBadRequest, nil, "invalid agent request")
				return
			}
			// A token speaks only for its own agent ID, and only as an agent.
			id := req.Member.ID
			if path == "join" {
				id = req.ID
			} else if req.Member.Kind != appdir.KindAgent {
				id = ""
			}
			if id != agentID {
				reply(w, http.StatusForbidden, nil, "token does not authorize this agent")
				return
			}
			data, err := fn(r.Context(), req)
			s.agentReply(w, data, err)
		})
	}
	a := s.agents
	call("join", func(ctx context.Context, q agentRequest) (any, error) {
		ttl := time.Duration(q.TTLMillis) * time.Millisecond
		if ttl < time.Second || ttl > 5*time.Minute {
			return nil, errors.New("agent lease must be between 1s and 5m")
		}
		return a.Join(ctx, appdir.KindAgent, q.ID, q.Address, ttl)
	})
	call("renew", func(ctx context.Context, q agentRequest) (any, error) { return nil, a.Renew(ctx, q.Member) })
	call("leave", func(ctx context.Context, q agentRequest) (any, error) { return nil, a.Leave(ctx, q.Member) })
	call("replicas", func(ctx context.Context, q agentRequest) (any, error) { return a.Replicas(ctx, q.Member) })
	call("claim", func(ctx context.Context, q agentRequest) (any, error) {
		rec, rep, ok, err := a.ClaimSlot(ctx, q.Member, q.Claim)
		return claimResponse{Record: rec, Replica: rep, Claimed: ok}, err
	})
	call("transition", func(ctx context.Context, q agentRequest) (any, error) {
		return nil, a.Transition(ctx, q.Member, q.ReplicaID, q.From, q.To)
	})
	call("logs", func(ctx context.Context, q agentRequest) (any, error) {
		return nil, a.PutLogs(ctx, q.Member, q.ReplicaID, q.Tail)
	})
	call("log_batch", func(ctx context.Context, q agentRequest) (any, error) {
		return putLogBatch(ctx, a, q)
	})
	call("gpu_sample", func(ctx context.Context, q agentRequest) (any, error) {
		return putGPUSample(ctx, a, q)
	})
	// Only a prepared worker's epoch credential receives hosted runtime secrets or reports
	// startup and stop confirmation through the agent API.
	for _, path := range []string{"secrets", "agent_log", "startup_phase", "image_identity", "recycle_phase", "release_evidence", "startup_failure", "recycle_failure", "retire", "stopped", "reaped"} {
		call(path, func(context.Context, agentRequest) (any, error) { return nil, appdir.ErrStateConflict })
	}
}

func (s *Server) agentReply(w http.ResponseWriter, data any, err error) {
	switch {
	case err == nil:
		reply(w, http.StatusOK, data, "")
	case errors.Is(err, appdir.ErrFenced):
		reply(w, http.StatusConflict, nil, codeFenced)
	case errors.Is(err, appdir.ErrStateConflict):
		reply(w, http.StatusConflict, nil, codeStateConflict)
	case errors.Is(err, appdir.ErrInvalid):
		reply(w, http.StatusBadRequest, nil, err.Error())
	default:
		s.fail(w, err)
	}
}

func (s *Server) createAgentToken(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		reply(w, http.StatusUnauthorized, nil, "admin token required")
		return
	}
	var body struct {
		AgentID string `json:"agent_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !validName(body.AgentID) {
		reply(w, http.StatusBadRequest, nil, "body must be {\"agent_id\": \"<lowercase name>\"}")
		return
	}
	token, err := s.agents.CreateAgentToken(r.Context(), body.AgentID)
	if err != nil {
		s.fail(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"agent_id": body.AgentID, "token": token, "note": "store this token now; it is not shown again"}, "")
}

// RunSweeper settles lapsed members and completes drained organization archives on the control plane.
// Remote agents never need sweep permission (ADR-060).
func (s *Server) RunSweeper(ctx context.Context, every time.Duration) {
	if s.agents == nil {
		return
	}
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if _, err := s.agents.Sweep(ctx); err != nil && ctx.Err() == nil {
				s.log.Warn("control-plane sweep failed", "error", err)
			}
			if s.orgs != nil {
				if err := s.orgs.ReconcileOrgArchives(ctx); err != nil && ctx.Err() == nil {
					s.log.Warn("organization archive reconciliation failed", "error", err)
				}
				s.reconcileOrgAppDeletions(ctx)
			}
			if store := s.managedDeployments; store != nil {
				if err := store.ReconcileManagedDeployments(ctx); err != nil && ctx.Err() == nil {
					s.log.Warn("managed deployment reconciliation failed", "error", err)
				}
			}
			if s.sourceUploads != nil {
				if store, ok := s.store.(buildJobStore); ok {
					if err := store.ReconcileBuildJobs(ctx); err != nil && ctx.Err() == nil {
						s.log.Warn("build executor reconciliation pending", "error", err)
					}
				}
			}
			s.cleanupBuildSourceUploads(ctx)
			s.cleanupBuildTransfers(ctx)
		}
	}
}

// putLogBatch stores followed output when the directory supports it; otherwise output is off.
func putLogBatch(ctx context.Context, d any, q agentRequest) (any, error) {
	if q.LogBatch == nil {
		return nil, fmt.Errorf("%w: log_batch required", appdir.ErrInvalid)
	}
	store, ok := d.(appdir.LogBatchDirectory)
	if !ok {
		return appdir.LogBatchResult{Off: true}, nil
	}
	return store.PutLogBatch(ctx, q.Member, *q.LogBatch)
}

// putGPUSample keeps a worker's GPU reading when the directory supports it; otherwise it is off.
func putGPUSample(ctx context.Context, d any, q agentRequest) (any, error) {
	if len(q.GPUs) == 0 {
		return nil, fmt.Errorf("%w: gpus required", appdir.ErrInvalid)
	}
	store, ok := d.(appdir.GPUSampleDirectory)
	if !ok {
		return appdir.GPUSampleResult{Off: true}, nil
	}
	return store.PutGPUSample(ctx, q.Member, q.GPUs)
}
