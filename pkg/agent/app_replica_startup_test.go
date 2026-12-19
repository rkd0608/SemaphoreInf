package agent

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// cacheDocker answers create and inspection with a container that holds exactly the given
// writable cache bind.
func cacheDocker(t *testing.T, source, target string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	log := dir + "/calls"
	mounts := `[]`
	if source != "" {
		mounts = `[{"Type":"bind","Source":"` + source + `","Destination":"` + target + `","RW":true}]`
	}
	script := `#!/bin/sh
printf '%s\n' "$*" >> ` + log + `
case "$1" in
    create) printf '%064d\n' 1 ;;
    inspect) if [ "$#" = 4 ]; then printf '%s\n' '[{"Config":{"User":""},"HostConfig":{"SecurityOpt":["no-new-privileges=true"],"CapDrop":["CAP_NET_RAW","CAP_MKNOD","CAP_AUDIT_WRITE","CAP_SETFCAP","CAP_SYS_CHROOT"]},"Mounts":` + mounts + `}]'; fi ;;
    *) ;;
esac
`
	if err := os.WriteFile(dir+"/docker", []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir + "/docker", log
}

func cachedEchoSpec(t *testing.T) appspec.Spec {
	t.Helper()
	spec := echoSpec(t)
	spec.Env = append(spec.Env, "TRITON_CACHE_DIR=/app/triton")
	spec.Startup = &appspec.Startup{Cache: &appspec.StartupCache{}, Phases: appspec.PhasesStdout}
	if err := spec.Validate(); err != nil {
		t.Fatal(err)
	}
	return spec
}

func TestReplicaMountsItsStartupCacheWritable(t *testing.T) {
	spec := cachedEchoSpec(t)
	src := newMemorySource()
	caches := &StartupCaches{Root: t.TempDir(), Source: src}
	var outcomes []string
	var phases []appcontrol.StartupPhase
	observe := func(_ context.Context, p appcontrol.StartupPhase) error { phases = append(phases, p); return nil }
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 18766, StartupCaches: caches,
		ReportStartupCache: func(_ context.Context, o string) { outcomes = append(outcomes, o) }})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.prepareStartupCache(t.Context(), observe); err != nil {
		t.Fatal(err)
	}
	if r.cache == nil || r.cache.Outcome != StartupCacheMiss || len(outcomes) != 1 || outcomes[0] != StartupCacheMiss {
		t.Fatalf("cache %+v outcomes %v", r.cache, outcomes)
	}
	if len(phases) != 1 || phases[0] != appcontrol.StartupCache {
		t.Fatalf("restore must be a timed step: %v", phases)
	}
	docker, log := cacheDocker(t, r.cache.Source, "/semaphore/cache")
	r.opts.Docker = docker
	if err := r.createContainer(t.Context(), observe, true); err != nil {
		t.Fatal(err)
	}
	calls := readCalls(t, log)
	for _, want := range []string{
		"--mount type=bind,source=" + r.cache.Source + ",target=/semaphore/cache,bind-recursive=disabled",
		"--env SEMAPHORE_CACHE_DIR=/semaphore/cache",
		"--env TORCHINDUCTOR_CACHE_DIR=/semaphore/cache/torchinductor",
		"--env TRITON_CACHE_DIR=/app/triton",
	} {
		if !strings.Contains(calls, want) {
			t.Fatalf("create lacks %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "TRITON_CACHE_DIR=/semaphore") {
		t.Fatal("a variable the spec sets must not be overridden")
	}
	// The replica's cache survives recycles and goes with Close.
	dir := r.cache.Source
	if err := r.releaseStartupCache(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("cache dir not released")
	}
}

func TestReplicaRefusesACacheMountItDidNotMake(t *testing.T) {
	spec := cachedEchoSpec(t)
	caches := &StartupCaches{Root: t.TempDir(), Source: newMemorySource()}
	noop := func(context.Context, appcontrol.StartupPhase) error { return nil }
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 18767, StartupCaches: caches})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.prepareStartupCache(t.Context(), noop); err != nil {
		t.Fatal(err)
	}
	docker, _ := cacheDocker(t, "/somewhere/else", "/semaphore/cache")
	r.opts.Docker = docker
	if err := r.createContainer(t.Context(), noop, true); err == nil {
		t.Fatal("a cache bind from another source was accepted")
	}
}

func TestReplicaWithoutCachesRunsWithoutMount(t *testing.T) {
	spec := cachedEchoSpec(t)
	noop := func(context.Context, appcontrol.StartupPhase) error { return nil }
	docker, log := cacheDocker(t, "", "")
	r, err := NewAppReplica(spec, AppReplicaOptions{HostPort: 18768, Docker: docker})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.prepareStartupCache(t.Context(), noop); err != nil || r.cache != nil {
		t.Fatalf("%v %+v", err, r.cache)
	}
	if err := r.createContainer(t.Context(), noop, true); err != nil {
		t.Fatal(err)
	}
	if calls := readCalls(t, log); strings.Contains(calls, "/semaphore/cache") {
		t.Fatalf("no cache store, no mount or env:\n%s", calls)
	}
	if r.supervisor.Progress == nil || r.supervisor.ProgressSilence != 0 {
		t.Fatal("stdout phases are read even without progress watching")
	}
}

func TestProfileAllowsOnlyTheCacheAsWritableBind(t *testing.T) {
	spec := profileSpec(nil)
	spec.Startup = &appspec.Startup{Cache: &appspec.StartupCache{Path: "/cache"}}
	c := goodInspection()
	c.Mounts = append(c.Mounts, containerMount{Type: "bind", Source: "/store/cache/r1", Destination: "/cache", RW: true})
	allowed := map[string]bool{"/models": true, "/cache": true}
	if err := verifyContainerProfile(c, spec, testLimits, allowed); err != nil {
		t.Fatalf("cache bind refused: %v", err)
	}
	c.Mounts[0].RW = true
	if err := verifyContainerProfile(c, spec, testLimits, allowed); err == nil {
		t.Fatal("a writable weights bind was accepted")
	}
	c.Mounts[0].RW = false
	if err := verifyContainerProfile(c, profileSpec(nil), testLimits, allowed); err == nil {
		t.Fatal("a writable bind without a declared cache was accepted")
	}
}
