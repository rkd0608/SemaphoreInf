// Command sema-snapshot-spike runs ADR-127's GPU snapshot go/no-go protocol on one host
// (ADR-153 track C1): a fresh vLLM reference start, one checkpoint of a second fresh start,
// then N restores into fresh runc containers, and writes a JSON report with the verdict.
//
// It runs only as root on a Linux GPU host with runc, CRIU (CUDA plugin) and cuda-checkpoint
// installed, and only with SEMAFORE_SNAPSHOT_SPIKE=1. It is not part of sema-app, starts no
// cloud resource and must only be run on a host whose spend was approved.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent/snapshot"
	"github.com/semaphoreinf/platform/pkg/agent/snapshot/spike"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, " ") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		slog.Error("sema-snapshot-spike", "error", err)
		os.Exit(1)
	}
}

func parse(args []string) (spike.HostConfig, spike.Config, string, error) {
	fs := flag.NewFlagSet("sema-snapshot-spike", flag.ContinueOnError)
	var cfg spike.HostConfig
	var argv, env, mounts listFlag
	fs.StringVar(&cfg.Image, "image", "", "digest-pinned engine image (repo@sha256:...)")
	fs.StringVar(&cfg.GPUUUID, "gpu", "", "GPU UUID to run on")
	fs.StringVar(&cfg.Model, "model", "", "served model name for /v1/completions")
	fs.StringVar(&cfg.Org, "org", "semafore", "snapshot identity: org")
	fs.StringVar(&cfg.App, "app", "snapshot-spike", "snapshot identity: app")
	fs.StringVar(&cfg.Revision, "revision", "r1", "snapshot identity: revision")
	fs.IntVar(&cfg.Port, "port", 8000, "engine port on the host network")
	fs.StringVar(&cfg.WorkRoot, "work-root", "/var/lib/semafore-snapshot", "work directory on the fastest local disk")
	fs.IntVar(&cfg.SMCount, "sm-count", 0, "GPU SM count (default: probe with torch in the image)")
	mode := fs.String("mode", string(snapshot.GPUModePlugin), "who drives cuda-checkpoint: plugin (CRIU CUDA plugin) or manual")
	fs.Var(&argv, "arg", "engine argv element, repeated (default: the image's entrypoint and command)")
	fs.Var(&env, "env", "extra KEY=VALUE, repeated")
	fs.Var(&mounts, "mount", "host:container[:ro] bind mount, repeated")
	pcfg := spike.DefaultConfig()
	fs.IntVar(&pcfg.Restores, "restores", pcfg.Restores, "restores to run")
	fs.IntVar(&pcfg.MinRestores, "min-restores", pcfg.MinRestores, "restores needed for a GO")
	fs.DurationVar(&pcfg.P95Limit, "p95", pcfg.P95Limit, "p95 restore-to-ready limit")
	fs.DurationVar(&pcfg.P50Target, "p50", pcfg.P50Target, "p50 restore-to-ready target (recorded, not gating)")
	noDrop := fs.Bool("no-drop-caches", false, "keep the page cache between restores (measures a warm host)")
	readyTimeout := fs.Duration("ready-timeout", 20*time.Minute, "longest wait for /health")
	out := fs.String("out", "", "report path (default: stdout)")
	if err := fs.Parse(args); err != nil {
		return cfg, pcfg, "", err
	}
	cfg.Mode = snapshot.GPUMode(*mode)
	cfg.Args, cfg.Env, cfg.ReadyTimeout = argv, env, *readyTimeout
	pcfg.DropCaches = !*noDrop
	for _, m := range mounts {
		parts := strings.Split(m, ":")
		if len(parts) < 2 || len(parts) > 3 || (len(parts) == 3 && parts[2] != "ro") {
			return cfg, pcfg, "", fmt.Errorf("mount %q is not host:container[:ro]", m)
		}
		cfg.Mounts = append(cfg.Mounts, snapshot.Mount{Source: parts[0], Dest: parts[1], ReadOnly: len(parts) == 3})
	}
	return cfg, pcfg, *out, nil
}

func run(args []string, stdout *os.File) error {
	cfg, pcfg, out, err := parse(args)
	if err != nil {
		return err
	}
	if runtime.GOOS != "linux" || os.Geteuid() != 0 {
		return errors.New("the spike runs only as root on a Linux GPU host")
	}
	host, err := spike.NewHost(cfg, snapshot.ExecRunner{})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := host.Setup(ctx); err != nil {
		return err
	}
	rep := spike.Run(ctx, host, pcfg, nil)
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if out == "" {
		_, err = stdout.Write(append(data, '\n'))
	} else {
		err = os.WriteFile(out, append(data, '\n'), 0o600)
	}
	if err != nil {
		return err
	}
	slog.Info("snapshot spike finished", "verdict", rep.Verdict, "failed", rep.Failed, "p50_s", rep.P50Seconds, "p95_s", rep.P95Seconds)
	return nil
}
