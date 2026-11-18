// Package dockerprov is a Docker implementation of the allocator's Provider (ADR-059/061). It
// runs one contained agent per allocation on a Docker network: the CPU stand-in for a GPU
// provider. Each container is labelled with its cluster and allocation ID.
package dockerprov

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

const (
	labelCluster    = "semaphore.cluster"
	labelAllocation = "semaphore.allocation"
)

// Config is operator-owned: where agents run and how they reach the control plane.
type Config struct {
	Docker, Network, ControlURL string
	// AgentBinary is a linux sema-app for the container's architecture, mounted read-only.
	AgentBinary string
	// WorkDir holds per-allocation receipts (mounted read-only into each container).
	WorkDir  string
	AgentTTL time.Duration
}

// Provider creates, lists and terminates allocation containers.
type Provider struct{ cfg Config }

func New(cfg Config) (*Provider, error) {
	if cfg.Network == "" || cfg.ControlURL == "" || cfg.AgentBinary == "" || cfg.WorkDir == "" || cfg.AgentTTL < time.Second {
		return nil, errors.New("dockerprov: network, control URL, agent binary, work dir and agent TTL required")
	}
	if cfg.Docker == "" {
		cfg.Docker = "docker"
	}
	return &Provider{cfg: cfg}, nil
}

func (p *Provider) docker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, p.cfg.Docker, args...).CombinedOutput()
	if err != nil {
		return string(out), fmt.Errorf("docker %s: %w", args[0], err)
	}
	return strings.TrimSpace(string(out)), nil
}

// Create starts one contained agent. A failed run is a definite failure only when no container
// with this allocation's name exists afterwards; otherwise the result is ambiguous.
func (p *Provider) Create(ctx context.Context, req appdir.CreateRequest) (appdir.CreateResult, error) {
	spec, err := appspec.Parse(req.Spec)
	if err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: invalid spec: %w", appdir.ErrNotCreated, err)
	}
	dir := filepath.Join(p.cfg.WorkDir, req.AllocationID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ErrNotCreated, err)
	}
	receipt, _ := json.Marshal(map[string]string{"run_id": req.AllocationID, "container_id": req.AllocationID, "image": spec.Image, "spec_sha256": req.SpecSHA256})
	if err := os.WriteFile(filepath.Join(dir, "receipt.json"), receipt, 0o644); err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ErrNotCreated, err)
	}
	// The token goes through a short-lived 0600 env file, not argv.
	envFile := filepath.Join(dir, "agent.env")
	if err := os.WriteFile(envFile, []byte("SEMA_AGENT_TOKEN="+req.AgentToken+"\n"), 0o600); err != nil {
		return appdir.CreateResult{}, fmt.Errorf("%w: %w", appdir.ErrNotCreated, err)
	}
	defer func() { _ = os.Remove(envFile) }()
	ref, runErr := p.docker(ctx, "run", "-d", "--name", req.AllocationID,
		"--network", p.cfg.Network, "--network-alias", req.AllocationID,
		"--label", labelCluster+"="+req.Cluster, "--label", labelAllocation+"="+req.AllocationID,
		"-v", p.cfg.AgentBinary+":/sema-app:ro", "-v", dir+":/r:ro", "--env-file", envFile,
		"--entrypoint", "/sema-app", spec.Image,
		"agent", "--control-url", p.cfg.ControlURL, "--id", req.AllocationID, "--advertise-host", req.AllocationID,
		"--container-receipt", "/r/receipt.json", "--ttl", p.cfg.AgentTTL.String())
	if runErr == nil && len(ref) == 64 {
		// Docker network aliases are reachable by name; no provider endpoint is needed.
		return appdir.CreateResult{Ref: ref}, nil
	}
	check, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	existing, err := p.docker(check, "ps", "-aq", "--no-trunc", "--filter", "name=^/"+req.AllocationID+"$")
	if err == nil && existing == "" {
		return appdir.CreateResult{}, fmt.Errorf("%w: %v", appdir.ErrNotCreated, runErr)
	}
	return appdir.CreateResult{}, fmt.Errorf("ambiguous docker run for %s: %v", req.AllocationID, runErr)
}

// List returns every container labelled with this cluster, running or not.
func (p *Provider) List(ctx context.Context, cluster string) ([]appdir.ProviderResource, error) {
	out, err := p.docker(ctx, "ps", "-a", "--no-trunc", "--filter", "label="+labelCluster+"="+cluster,
		"--format", `{{.ID}}\t{{.Label "`+labelAllocation+`"}}\t{{.State}}`)
	if err != nil {
		return nil, err
	}
	var res []appdir.ProviderResource
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(line, "\t")
		if len(f) != 3 {
			continue
		}
		res = append(res, appdir.ProviderResource{Ref: f[0], AllocationID: f[1], Running: f[2] == "running"})
	}
	return res, nil
}

// Terminate force-removes the container; an already-absent container is success.
func (p *Provider) Terminate(ctx context.Context, ref string) error {
	out, err := p.docker(ctx, "rm", "-f", ref)
	if err != nil && strings.Contains(out, "No such container") {
		return nil
	}
	return err
}
