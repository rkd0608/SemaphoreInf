package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/agent"
	"github.com/semaphoreinf/platform/pkg/appapi"
	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type fakeCacheTransport struct {
	appdir.AgentDirectory
	record   appdir.StartupCacheRecord
	lookups  int
	stored   []string
	outcomes []string
}

func (f *fakeCacheTransport) LookupStartupCache(_ context.Context, m appdir.Member, replica, key string) (appapi.StartupCacheLookup, error) {
	f.lookups++
	if m.ID != "w1" || replica != "r1" || key != f.record.Key {
		return appapi.StartupCacheLookup{}, nil
	}
	return appapi.StartupCacheLookup{Found: true, Record: f.record, Grant: &appartifact.ObjectGrant{URL: "http://127.0.0.1:1/x"}}, nil
}

func (f *fakeCacheTransport) StoreStartupCache(_ context.Context, m appdir.Member, replica string, rec appdir.StartupCacheRecord, replaces, _ string) (bool, error) {
	f.stored = append(f.stored, m.ID+"/"+replica+"/"+rec.Key+"/"+replaces)
	return true, nil
}

func (f *fakeCacheTransport) RecordStartupCacheOutcome(_ context.Context, _ appdir.Member, replica, outcome string) error {
	f.outcomes = append(f.outcomes, replica+"="+outcome)
	return nil
}

func TestPreparedStartupCacheSourceBindsTheEpochAndReplica(t *testing.T) {
	rec := appdir.StartupCacheRecord{Key: strings.Repeat("a", 64), ArchiveSHA256: strings.Repeat("b", 64), ArchiveBytes: 10, ManifestSHA256: strings.Repeat("c", 64)}
	transport := &fakeCacheTransport{record: rec}
	src := &preparedStartupCacheSource{transport: transport, member: appdir.Member{ID: "w1", Epoch: 1}, replica: "r1"}
	got, found, err := src.Lookup(t.Context(), rec.Key)
	if err != nil || !found || got != agent.StartupCacheRecord(rec) {
		t.Fatalf("lookup %+v %t %v", got, found, err)
	}
	// Fetch uses the grant from that lookup (the fake grant's host refuses, so it fails)
	// without a second lookup.
	if err := src.Fetch(t.Context(), got, filepath.Join(t.TempDir(), "a")); err == nil || transport.lookups != 1 {
		t.Fatalf("fetch: %v, lookups %d", err, transport.lookups)
	}
	// A record no lookup returned is looked up again and refused when it differs.
	changed := got
	changed.ArchiveBytes = 11
	if err := src.Fetch(t.Context(), changed, filepath.Join(t.TempDir(), "a")); err == nil || transport.lookups != 2 {
		t.Fatalf("changed record: %v, lookups %d", err, transport.lookups)
	}
	if ok, err := src.Store(t.Context(), got, strings.Repeat("9", 64), "unused"); err != nil || !ok || transport.stored[0] != "w1/r1/"+rec.Key+"/"+strings.Repeat("9", 64) {
		t.Fatalf("store: %v %v", err, transport.stored)
	}
}

func TestWithStartupCacheNeedsTheTransportAndReplica(t *testing.T) {
	transport := &fakeCacheTransport{}
	root := t.TempDir()
	if opts := withStartupCache(t.Context(), transport, root, agent.AppReplicaOptions{}); opts.StartupCaches != nil {
		t.Fatal("a factory call without a replica identity got a cache")
	}
	ctx := appdir.WithStartingReplica(t.Context(), appdir.Member{ID: "w1", Epoch: 1}, "r1")
	if opts := withStartupCache(ctx, nil, root, agent.AppReplicaOptions{}); opts.StartupCaches != nil {
		t.Fatal("a directory without the transport got a cache")
	}
	if opts := withStartupCache(ctx, transport, "", agent.AppReplicaOptions{}); opts.StartupCaches != nil {
		t.Fatal("a worker without a cache root got a cache")
	}
	opts := withStartupCache(ctx, transport, root, agent.AppReplicaOptions{HostPort: 9})
	if opts.StartupCaches == nil || opts.StartupCaches.Root != root || opts.GPUFacts == nil || opts.ReportStartupCache == nil || opts.HostPort != 9 {
		t.Fatalf("options %+v", opts)
	}
	// The source speaks for the directory replica, whatever the local container is called.
	if bound := opts.StartupCaches.Source.(*preparedStartupCacheSource); bound.replica != "r1" || bound.member.ID != "w1" {
		t.Fatalf("source bound to %q/%q", bound.member.ID, bound.replica)
	}
	opts.ReportStartupCache(t.Context(), "hit")
	if strings.Join(transport.outcomes, ",") != "r1=hit" {
		t.Fatalf("outcomes %v", transport.outcomes)
	}
}

func TestStartupCacheRootIsOnTheArtifactDisk(t *testing.T) {
	artifacts := filepath.Join(t.TempDir(), "artifacts")
	if err := os.Mkdir(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	root, err := startupCacheRoot(artifacts)
	if err != nil || root != filepath.Join(artifacts, "startup-cache") {
		t.Fatalf("root %q %v", root, err)
	}
	if info, err := os.Stat(root); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("root mode: %v %v", info, err)
	}
	// The artifact store still opens with the cache directory inside it.
	if _, err := appartifact.OpenLocal(artifacts); err != nil {
		t.Fatal(err)
	}
	if _, err := startupCacheRoot(""); err == nil {
		t.Fatal("an empty artifact root was accepted")
	}
}
