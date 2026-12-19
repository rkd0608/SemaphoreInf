package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Prepared-worker wiring of the startup cache (ADR-153 agent item 1): each replica gets a
// cache source bound to its directory replica ID and agent epoch, over the worker's agent
// API credential.

// startupCacheTransport is the prepared worker client's startup cache surface.
type startupCacheTransport interface {
	LookupStartupCache(ctx context.Context, m appdir.Member, replica, key string) (appapi.StartupCacheLookup, error)
	StoreStartupCache(ctx context.Context, m appdir.Member, replica string, rec appdir.StartupCacheRecord, replaces, path string) (bool, error)
	RecordStartupCacheOutcome(ctx context.Context, m appdir.Member, replica, outcome string) error
}

var _ startupCacheTransport = (*appapi.PreparedWorkerClient)(nil)

// startupCacheDir is the cache directory's name inside the artifact root. The store's own
// children are org_<hex> bundle directories and its preparation scratch, so it never collides.
const startupCacheDir = "startup-cache"

// startupCacheRoot is the operator-private cache directory inside the artifact root. It shares
// the artifact root's disk: the NVMe instance store when the worker mounts one there (EC2
// instanceStoreSetup), else the root or boot disk, which the scratch plan then sizes for the
// cache's archive, restored and capture copies (scratch.StartupCacheCopies).
func startupCacheRoot(artifactRoot string) (string, error) {
	if artifactRoot == "" {
		return "", errors.New("startup cache: artifact root required")
	}
	root := filepath.Join(filepath.Clean(artifactRoot), startupCacheDir)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return "", fmt.Errorf("startup cache: %w", err)
	}
	return root, nil
}

// preparedStartupCacheSource implements agent.StartupCacheSource for one replica: its
// directory replica ID (never the local container name) and agent epoch. It keeps the grant
// from the latest lookup, so Fetch downloads exactly the archive Lookup returned.
type preparedStartupCacheSource struct {
	transport startupCacheTransport
	member    appdir.Member
	replica   string
	mu        sync.Mutex
	found     map[string]appapi.StartupCacheLookup // by archive SHA-256
}

func (s *preparedStartupCacheSource) Lookup(ctx context.Context, key string) (agent.StartupCacheRecord, bool, error) {
	res, err := s.transport.LookupStartupCache(ctx, s.member, s.replica, key)
	if err != nil || !res.Found {
		return agent.StartupCacheRecord{}, false, err
	}
	s.mu.Lock()
	if s.found == nil {
		s.found = map[string]appapi.StartupCacheLookup{}
	}
	s.found[res.Record.ArchiveSHA256] = res
	s.mu.Unlock()
	return agent.StartupCacheRecord(res.Record), true, nil
}

func (s *preparedStartupCacheSource) Fetch(ctx context.Context, rec agent.StartupCacheRecord, path string) error {
	s.mu.Lock()
	res, ok := s.found[rec.ArchiveSHA256]
	delete(s.found, rec.ArchiveSHA256)
	s.mu.Unlock()
	if !ok || appdir.StartupCacheRecord(rec) != res.Record {
		// No grant from a lookup of this exact record: look it up again.
		var err error
		if res, err = s.transport.LookupStartupCache(ctx, s.member, s.replica, rec.Key); err != nil {
			return err
		}
		if !res.Found || appdir.StartupCacheRecord(rec) != res.Record {
			return errors.New("startup cache: record changed since lookup")
		}
	}
	return appapi.FetchStartupCache(ctx, res, path)
}

func (s *preparedStartupCacheSource) Store(ctx context.Context, rec agent.StartupCacheRecord, replaces, path string) (bool, error) {
	return s.transport.StoreStartupCache(ctx, s.member, s.replica, appdir.StartupCacheRecord(rec), replaces, path)
}

// withStartupCache adds the startup cache to a prepared replica's options when the directory
// speaks the transport and the factory knows which replica it builds.
func withStartupCache(ctx context.Context, dir appdir.AgentDirectory, root string, opts agent.AppReplicaOptions) agent.AppReplicaOptions {
	transport, ok := dir.(startupCacheTransport)
	member, replica, known := appdir.StartingReplica(ctx)
	if !ok || !known || root == "" {
		return opts
	}
	opts.StartupCaches = &agent.StartupCaches{Root: root, Source: &preparedStartupCacheSource{transport: transport, member: member, replica: replica}}
	opts.GPUFacts = agent.NvidiaSMIGPUFacts
	opts.ReportStartupCache = func(ctx context.Context, outcome string) {
		if err := transport.RecordStartupCacheOutcome(ctx, member, replica, outcome); err != nil {
			slog.Warn("startup cache outcome not recorded", "replica", replica, "outcome", outcome, "error", err)
		}
	}
	return opts
}
