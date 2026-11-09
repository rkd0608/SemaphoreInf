// Command sema-enginectl runs one package-derived engine under the agent's EngineSupervisor and
// exposes its restart release on a token-protected loopback endpoint. It lets GPU validation
// exercise exactly the agent's release code (plan 10, M3) without the full control plane.
package main

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/agent"
)

// restarter is the part of EngineSupervisor the control endpoint needs.
type restarter interface {
	Restart(ctx context.Context) error
	Restarts() int
	Baseline() map[string]int
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		slog.Error("sema-enginectl", "error", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: sema-enginectl validate|serve --launch plan.json")
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	launchPath := flags.String("launch", "", "package-derived launch plan")
	control := flags.String("control", "127.0.0.1:8098", "loopback control address")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	launch, err := agent.LoadEngineLaunch(*launchPath)
	if err != nil {
		return err
	}
	switch args[0] {
	case "validate":
		fmt.Println(`{"valid":true}`)
		return nil
	case "serve":
		return serve(launch, *control, os.Getenv("SEMA_ENGINECTL_TOKEN"))
	default:
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func serve(launch agent.EngineLaunch, control, token string) error {
	if len(token) < 32 {
		return errors.New("SEMA_ENGINECTL_TOKEN of at least 32 characters required")
	}
	host, _, err := net.SplitHostPort(control)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		return errors.New("control address must be loopback")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	supervisor := &agent.EngineSupervisor{Launch: launch, Sample: agent.NvidiaSMISampler}
	started := time.Now()
	if err := supervisor.Start(ctx); err != nil {
		return err
	}
	defer supervisor.Close()
	ready, _ := json.Marshal(map[string]any{
		"enginectl": "ready", "startup_s": time.Since(started).Seconds(), "baseline_mib": supervisor.Baseline(),
	})
	fmt.Println(string(ready))
	server := &http.Server{Addr: control, Handler: handler(supervisor, token), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func handler(s restarter, token string) http.Handler {
	mux := http.NewServeMux()
	authorized := func(r *http.Request) bool {
		want := "Bearer " + token
		return subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) == 1
	}
	write := func(w http.ResponseWriter, code int, body map[string]any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
	mux.HandleFunc("POST /restart", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]any{"ok": false})
			return
		}
		started := time.Now()
		if err := s.Restart(r.Context()); err != nil {
			write(w, http.StatusConflict, map[string]any{"ok": false, "error": err.Error(), "restarts": s.Restarts()})
			return
		}
		write(w, http.StatusOK, map[string]any{"ok": true, "restarts": s.Restarts(), "restart_s": time.Since(started).Seconds()})
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		if !authorized(r) {
			write(w, http.StatusUnauthorized, map[string]any{"ok": false})
			return
		}
		write(w, http.StatusOK, map[string]any{"ok": true, "restarts": s.Restarts(), "baseline_mib": s.Baseline()})
	})
	return mux
}
