// Package execprov adapts any provider program to the allocator's Provider interface (ADR-059)
// through a tiny JSON protocol: `<command...> create|list|terminate`, request on stdin, response
// on stdout. Secrets (the agent token) travel only on stdin, never in argv or the environment.
// A crash, timeout or unreadable reply on create is ambiguous; only an explicit
// {"ok":false,"not_created":true} is a definite failure.
package execprov

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Provider runs Command for each operation.
type Provider struct{ command []string }

func New(command []string) (*Provider, error) {
	if len(command) == 0 || command[0] == "" {
		return nil, errors.New("execprov: provider command required")
	}
	return &Provider{command: append([]string(nil), command...)}, nil
}

type reply struct {
	OK         bool                      `json:"ok"`
	NotCreated bool                      `json:"not_created"`
	Error      string                    `json:"error"`
	Ref        string                    `json:"ref"`
	Endpoint   string                    `json:"endpoint"`
	Resources  []appdir.ProviderResource `json:"resources"`
}

func (p *Provider) call(ctx context.Context, op string, request any) (reply, error) {
	body, err := json.Marshal(request)
	if err != nil {
		return reply{}, err
	}
	cmd := exec.CommandContext(ctx, p.command[0], append(p.command[1:], op)...)
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var r reply
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &r); err != nil {
		return reply{}, fmt.Errorf("provider %s: unreadable reply (exit %v): %s", op, runErr, tail(stderr.String()))
	}
	return r, nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 400 {
		s = s[len(s)-400:]
	}
	return s
}

// wireResource is the protocol's resource shape (snake_case).
type wireResource struct {
	AllocationID string `json:"allocation_id"`
	Ref          string `json:"ref"`
	Running      bool   `json:"running"`
}

func (p *Provider) Create(ctx context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	r, err := p.call(ctx, "create", map[string]any{
		"allocation_id": req.AllocationID, "cluster": req.Cluster, "app": req.App,
		"spec_sha256": req.SpecSHA256, "spec": req.Spec, "agent_token": req.AgentToken,
	})
	switch {
	case err != nil:
		return appdir.CreateResult{}, err // ambiguous: never retried by the allocator
	case r.OK && r.Ref != "":
		return appdir.CreateResult{Ref: r.Ref, Endpoint: r.Endpoint}, nil
	case !r.OK && r.NotCreated:
		return appdir.CreateResult{}, fmt.Errorf("%w: %s", appdir.ErrNotCreated, r.Error)
	}
	return appdir.CreateResult{}, fmt.Errorf("provider create ambiguous: %s", r.Error)
}

func (p *Provider) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	body, err := json.Marshal(map[string]string{"cluster": cluster})
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, p.command[0], append(p.command[1:], "list")...)
	cmd.Stdin = bytes.NewReader(body)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	var r struct {
		OK        bool           `json:"ok"`
		Error     string         `json:"error"`
		Resources []wireResource `json:"resources"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &r); err != nil || !r.OK {
		return nil, fmt.Errorf("provider list failed (exit %v): %s %s", runErr, r.Error, tail(stderr.String()))
	}
	out := make([]appdir.ProviderResource, 0, len(r.Resources))
	for _, x := range r.Resources {
		out = append(out, appdir.ProviderResource{AllocationID: x.AllocationID, Ref: x.Ref, Running: x.Running})
	}
	return out, nil
}

func (p *Provider) Terminate(ctx context.Context, ref string) error {
	r, err := p.call(ctx, "terminate", map[string]string{"ref": ref})
	if err != nil {
		return err
	}
	if !r.OK {
		return fmt.Errorf("provider terminate %s: %s", ref, r.Error)
	}
	return nil
}
