package appapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// AgentClient is a remote agent's directory: the control plane's agent API (ADR-060). It
// implements appdir.AgentDirectory, so the agent loop is identical to a local agent's.
type AgentClient struct {
	base, token string
	http        *http.Client
}

// NewAgentClient requires the control-plane URL and the agent's own token.
func NewAgentClient(base, token string) (*AgentClient, error) {
	if base == "" || len(token) < 16 {
		return nil, errors.New("agent client: control URL and agent token required")
	}
	return &AgentClient{base: strings.TrimRight(base, "/"), token: token, http: &http.Client{Timeout: 15 * time.Second}}, nil
}

func (c *AgentClient) do(ctx context.Context, path string, req agentRequest, out any) error {
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/agent/"+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	httpReq.Header.Set("Authorization", "Bearer "+c.token)
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(httpReq)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return err
	}
	var env struct {
		OK    bool            `json:"ok"`
		Data  json.RawMessage `json:"data"`
		Error string          `json:"error"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("agent api %s: %s", path, resp.Status)
	}
	switch {
	case env.OK:
		if out != nil && len(env.Data) > 0 && string(env.Data) != "null" {
			return json.Unmarshal(env.Data, out)
		}
		return nil
	case env.Error == codeFenced:
		return appdir.ErrFenced
	case env.Error == codeStateConflict:
		return appdir.ErrStateConflict
	default:
		return fmt.Errorf("agent api %s: %s: %s", path, resp.Status, env.Error)
	}
}

func (c *AgentClient) Join(ctx context.Context, kind, id, address string, ttl time.Duration) (appdir.Member, error) {
	if kind != appdir.KindAgent {
		return appdir.Member{}, errors.New("agent client: only agents join through the agent API")
	}
	var m appdir.Member
	err := c.do(ctx, "join", agentRequest{ID: id, Address: address, TTLMillis: ttl.Milliseconds()}, &m)
	return m, err
}

func (c *AgentClient) Renew(ctx context.Context, m appdir.Member) error {
	return c.do(ctx, "renew", agentRequest{Member: m}, nil)
}

func (c *AgentClient) Leave(ctx context.Context, m appdir.Member) error {
	return c.do(ctx, "leave", agentRequest{Member: m}, nil)
}

func (c *AgentClient) Replicas(ctx context.Context, m appdir.Member) ([]appdir.Replica, error) {
	var out []appdir.Replica
	err := c.do(ctx, "replicas", agentRequest{Member: m}, &out)
	return out, err
}

func (c *AgentClient) ClaimSlot(ctx context.Context, m appdir.Member, claim appdir.SlotClaim) (appdir.AppRecord, appdir.Replica, bool, error) {
	var out claimResponse
	err := c.do(ctx, "claim", agentRequest{Member: m, Claim: claim}, &out)
	return out.Record, out.Replica, out.Claimed, err
}

func (c *AgentClient) Transition(ctx context.Context, m appdir.Member, replicaID, from, to string) error {
	return c.do(ctx, "transition", agentRequest{Member: m, ReplicaID: replicaID, From: from, To: to}, nil)
}

// PutGPUSample sends the worker's GPU reading (ADR-107).
func (c *AgentClient) PutGPUSample(ctx context.Context, m appdir.Member, gpus []appdir.GPUReading) (appdir.GPUSampleResult, error) {
	var out appdir.GPUSampleResult
	err := c.do(ctx, "gpu_sample", agentRequest{Member: m, GPUs: gpus}, &out)
	return out, err
}

// PutLogBatch sends followed output (ADR-103).
func (c *AgentClient) PutLogBatch(ctx context.Context, m appdir.Member, b appdir.LogBatch) (appdir.LogBatchResult, error) {
	var out appdir.LogBatchResult
	err := c.do(ctx, "log_batch", agentRequest{Member: m, LogBatch: &b}, &out)
	return out, err
}

func (c *AgentClient) PutLogs(ctx context.Context, m appdir.Member, replicaID, tail string) error {
	return c.do(ctx, "logs", agentRequest{Member: m, ReplicaID: replicaID, Tail: tail}, nil)
}
