package appspec

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func withStartup(startup map[string]any) map[string]any {
	m := valid()
	m["startup"] = startup
	return m
}

func TestStartupOptionalKeepsDigest(t *testing.T) {
	base, err := parseMap(t, valid())
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(base)
	if strings.Contains(string(raw), `"startup"`) {
		t.Fatal("omitted startup changed the canonical form")
	}
	before, _ := base.Digest()
	with, err := parseMap(t, withStartup(map[string]any{"cache": map[string]any{"path": "/semaphore/cache"}}))
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := with.Digest(); after == before {
		t.Fatal("startup block is not revision bound")
	}
}

func TestStartupAcceptsContract(t *testing.T) {
	spec, err := parseMap(t, withStartup(map[string]any{
		"cache":              map[string]any{"path": "/semaphore/cache", "capture": "after_ready", "max_bytes": 10 << 30},
		"phases":             "stdout",
		"progress_timeout_s": 180,
		"image_timeout_s":    900,
	}))
	if err != nil {
		t.Fatal(err)
	}
	c := spec.Startup.Cache
	if c.MountPath() != "/semaphore/cache" || !c.CaptureAfterReady() || c.Limit() != 10<<30 || !spec.Startup.StdoutPhases() {
		t.Fatalf("unexpected startup %+v", spec.Startup)
	}
}

func TestStartupCacheDefaults(t *testing.T) {
	spec, err := parseMap(t, withStartup(map[string]any{"cache": map[string]any{}}))
	if err != nil {
		t.Fatal(err)
	}
	c := spec.Startup.Cache
	if c.MountPath() != DefaultStartupCachePath || !c.CaptureAfterReady() || c.Limit() != DefaultStartupCacheBytes || !c.DefaultEnv() {
		t.Fatalf("defaults not applied: %+v", c)
	}
	raw, _ := json.Marshal(spec)
	if strings.Contains(string(raw), "max_bytes") {
		t.Fatal("defaults must not rewrite the stored spec")
	}
	var nilCache *StartupCache
	if nilCache.CaptureAfterReady() || nilCache.Limit() != 0 {
		t.Fatal("a nil cache captures nothing")
	}
}

func TestStartupRefusesInvalid(t *testing.T) {
	cases := map[string]map[string]any{
		"relative path":      {"cache": map[string]any{"path": "semaphore/cache"}},
		"root":               {"cache": map[string]any{"path": "/"}},
		"traversal":          {"cache": map[string]any{"path": "/semaphore/../etc"}},
		"unclean":            {"cache": map[string]any{"path": "/semaphore//cache"}},
		"artifact mount":     {"cache": map[string]any{"path": "/semaphore/artifacts/cache"}},
		"artifact root":      {"cache": map[string]any{"path": "/semaphore/artifacts"}},
		"secrets":            {"cache": map[string]any{"path": "/run/semaphore/secrets"}},
		"system dir":         {"cache": map[string]any{"path": "/proc/cache"}},
		"etc":                {"cache": map[string]any{"path": "/etc"}},
		"comma":              {"cache": map[string]any{"path": "/cache,readonly"}},
		"capture":            {"cache": map[string]any{"capture": "always"}},
		"max bytes small":    {"cache": map[string]any{"max_bytes": 1024}},
		"max bytes large":    {"cache": map[string]any{"max_bytes": MaxStartupCacheBytes + 1}},
		"phases":             {"phases": "stderr"},
		"progress low":       {"progress_timeout_s": 5},
		"progress high":      {"progress_timeout_s": 3601},
		"image low":          {"image_timeout_s": 10},
		"image high":         {"image_timeout_s": MaxImageTimeoutS + 1},
		"empty startup":      {},
		"unknown field":      {"cache": map[string]any{"path": "/c", "shared": true}},
		"progress over app":  {"progress_timeout_s": 901},
		"cache path is home": {"cache": map[string]any{"path": "/root"}},
	}
	for name, startup := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseMap(t, withStartup(startup)); err == nil {
				t.Fatalf("accepted %v", startup)
			}
		})
	}
}

func TestStartupCacheMayNotShadowArtifacts(t *testing.T) {
	m := withStartup(map[string]any{"cache": map[string]any{"path": "/models/cache"}})
	m["artifacts"] = map[string]any{"mount_path": "/semaphore/artifacts", "files": []any{
		map[string]any{"path": "w.bin", "size": 1, "sha256": "sha256:" + strings.Repeat("b", 64)},
	}}
	if _, err := parseMap(t, m); err != nil {
		t.Fatalf("separate paths refused: %v", err)
	}
}

func TestStartupBudgets(t *testing.T) {
	legacy, err := parseMap(t, valid())
	if err != nil {
		t.Fatal(err)
	}
	b := legacy.StartupBudgets()
	if b.Split || b.Overall != 900*time.Second || b.Image != 0 || b.AppLimit != 900*time.Second || b.Progress != 0 {
		t.Fatalf("legacy budget changed: %+v", b)
	}
	split, err := parseMap(t, withStartup(map[string]any{"image_timeout_s": 600}))
	if err != nil {
		t.Fatal(err)
	}
	b = split.StartupBudgets()
	if !b.Split || b.Image != 600*time.Second || b.App != 900*time.Second || b.AppLimit != 900*time.Second ||
		b.Overall != 600*time.Second+900*time.Second+StartupBetweenBudgets {
		t.Fatalf("split budget: %+v", b)
	}
	progress, err := parseMap(t, withStartup(map[string]any{"progress_timeout_s": 120}))
	if err != nil {
		t.Fatal(err)
	}
	b = progress.StartupBudgets()
	if b.Image != 900*time.Second || b.Progress != 120*time.Second || b.AppLimit != MaxExtendedAppStart ||
		b.Overall != 900*time.Second+MaxExtendedAppStart+StartupBetweenBudgets {
		t.Fatalf("progress budget: %+v", b)
	}
}

func TestStartupConfigHash(t *testing.T) {
	a, _ := parseMap(t, valid())
	m := valid()
	m["env"] = []string{"B=2", "A=1"}
	b, _ := parseMap(t, m)
	m["env"] = []string{"A=1", "B=2"}
	c, _ := parseMap(t, m)
	if a.StartupConfigHash() == b.StartupConfigHash() {
		t.Fatal("env must change the config hash")
	}
	if b.StartupConfigHash() != c.StartupConfigHash() {
		t.Fatal("env order must not change the config hash")
	}
	m = valid()
	m["command"] = []string{"python", "serve.py", "--tp", "2"}
	d, _ := parseMap(t, m)
	if d.StartupConfigHash() == a.StartupConfigHash() {
		t.Fatal("args must change the config hash")
	}
	m = valid()
	m["scaling"] = map[string]any{"min_warm": 0, "max_replicas": 9}
	e, _ := parseMap(t, m)
	if e.StartupConfigHash() != a.StartupConfigHash() {
		t.Fatal("scaling is not part of what the engine compiles")
	}
	if len(a.StartupConfigHash()) != 64 {
		t.Fatal("hash must be hex sha256")
	}
}
