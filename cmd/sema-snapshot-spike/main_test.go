package main

import (
	"os"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
)

func TestParse(t *testing.T) {
	cfg, pcfg, out, err := parse([]string{
		"--image", "r/vllm@sha256:" + "ab" + "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcd",
		"--gpu", "GPU-11111111-2222-3333-4444-555555555555", "--model", "qwen",
		"--arg", "vllm", "--arg", "serve", "--env", "A=B", "--mount", "/w:/weights:ro", "--mount", "/c:/cache",
		"--mode", "manual", "--restores", "5", "--min-restores", "5", "--p95", "12s", "--no-drop-caches", "--out", "/tmp/r.json",
	})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Mode != snapshot.GPUModeManual || len(cfg.Args) != 2 || cfg.Env[0] != "A=B" || len(cfg.Mounts) != 2 || !cfg.Mounts[0].ReadOnly || cfg.Mounts[1].ReadOnly {
		t.Errorf("host config %+v", cfg)
	}
	if pcfg.Restores != 5 || pcfg.MinRestores != 5 || pcfg.P95Limit != 12*time.Second || pcfg.DropCaches || out != "/tmp/r.json" {
		t.Errorf("protocol config %+v out %q", pcfg, out)
	}
	if cfg.WorkRoot != "/var/lib/semafore-snapshot" || cfg.Port != 8000 || cfg.ReadyTimeout != 20*time.Minute {
		t.Errorf("defaults %+v", cfg)
	}
	if cfg.Hook != "vllm" || cfg.LivePath != "/live" || cfg.HealthPath != "/health" {
		t.Errorf("hook and probe defaults %+v", cfg)
	}
	semafore, _, _, err := parse([]string{"--hook", "semafore", "--live-path", "/alive", "--health-path", "/ready"})
	if err != nil || semafore.Hook != "semafore" || semafore.LivePath != "/alive" || semafore.HealthPath != "/ready" {
		t.Errorf("hook flags %+v %v", semafore, err)
	}
	if cfg.Runtime != "runc" || !cfg.Harden || cfg.MemoryBytes != 160<<30 || cfg.PIDs != 32768 || cfg.TmpfsMB != 16<<10 {
		t.Errorf("runtime and hardening defaults %+v", cfg)
	}
	cfg, _, _, err = parse([]string{"--runtime", "runsc", "--nvproxy-driver-override", "--nvproxy-driver-version", "595.112.07", "--harden=false", "--memory-gib", "64", "--requires-root"})
	if err != nil || cfg.Runtime != "runsc" || !cfg.NvproxyOverride || cfg.NvproxyOverrideABI != "595.112.07" || cfg.Harden || cfg.MemoryBytes != 64<<30 || !cfg.RequiresRoot || cfg.CudaCheckpointHost != "/usr/local/bin/cuda-checkpoint" {
		t.Errorf("runsc flags %+v %v", cfg, err)
	}
	for _, bad := range [][]string{{"--mount", "/only"}, {"--mount", "/a:/b:rw"}, {"--unknown"}, {"--memory-gib", "0"}} {
		if _, _, _, err := parse(bad); err == nil {
			t.Errorf("%v accepted", bad)
		}
	}
}

func TestRunRefusesOffHost(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root")
	}
	if err := run([]string{"--image", "x"}, os.Stdout); err == nil {
		t.Error("the spike ran as a non-root user")
	}
}
