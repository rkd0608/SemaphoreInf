// Command sema-gateway runs the explicit local Wave-2 session slice.
package main

import (
	"context"
	"crypto/subtle"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory"
	"github.com/semaphoreinf/platform/pkg/gateway"
	"github.com/semaphoreinf/platform/pkg/protocol/meteringpb"
)

func main() {
	if err := run(); err != nil {
		slog.Error("gateway stopped", "err", err.Error())
		os.Exit(1)
	}
}

func run() error {
	dev := flag.Bool("dev", false, "run local fake-engine slice (required until production wiring lands)")
	addr := flag.String("listen", "127.0.0.1:8080", "loopback listener")
	root := flag.String("root", ".", "repository root")
	session := flag.String("session", "demo", "local session id")
	snapshots := flag.String("snapshots", "/tmp/semaphore-dev-snapshots", "local snapshot staging")
	flag.Parse()
	if !*dev {
		return errors.New("use --dev for the local Wave-2 slice; production wiring is not configured")
	}
	host, _, err := net.SplitHostPort(*addr)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return errors.New("dev gateway must bind to loopback")
	}
	token := os.Getenv("SEMA_DEV_RESUME_TOKEN")
	if token == "" {
		return errors.New("set SEMA_DEV_RESUME_TOKEN for local resume authorization")
	}
	abs, err := filepath.Abs(*root)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	ledger := directory.NewMemLedger()
	lease, err := ledger.TryBump(ctx, *session, 0, directory.ReasonSessionCreate, "dev-agent", "dev-runner", time.Now())
	if err != nil {
		return err
	}
	mesh, err := gateway.NewProcessMesh(ctx, filepath.Join(abs, "runner/.venv/bin/python"), []string{"-m", "semaphore_runner.testing", "--fake", "--session", *session, "--profile", filepath.Join(abs, "adapters/profiles/fake_duplex.yaml"), "--snapshots", *snapshots}, os.Environ())
	if err != nil {
		return err
	}
	defer mesh.Close()
	if err := mesh.ConfirmLease(ctx, lease); err != nil {
		return err
	}
	cfg := gateway.Config{AuthorizeResume: func(_ context.Context, id, supplied string) error {
		if id != *session || subtle.ConstantTimeCompare([]byte(token), []byte(supplied)) != 1 {
			return errors.New("unauthorized")
		}
		return nil
	}, RebindRunner: mesh.ConfirmLease, MeteringSink: func(_ context.Context, tick *meteringpb.SessionProgress) error {
		slog.Info("local usage receipt", "epoch", tick.LeaseEpoch, "seconds", tick.Value)
		return nil
	}}
	hub := gateway.NewHub(cfg, ledger, func(string) (gateway.RunnerLink, gateway.RunnerSource) { return mesh, mesh }, nil, slog.Default())
	defer hub.Close()
	if err := hub.Prime(ctx, *session); err != nil {
		return err
	}
	if _, err := hub.BindLink(*session); err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle(gateway.LegacyRealtimeRoute, gateway.NewTerminus(hub, slog.Default()))
	server := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() {
		<-ctx.Done()
		shutdown, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = server.Shutdown(shutdown)
	}()
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := ledger.Heartbeat(ctx, *session, "dev-runner", time.Now()); err != nil {
					cancel()
					return
				}
				current, err := ledger.Current(ctx, *session)
				if err != nil {
					cancel()
					return
				}
				if err := mesh.ConfirmLease(ctx, current); err != nil {
					cancel()
					return
				}
				if err := mesh.Tick(ctx); err != nil {
					cancel()
					return
				}
			}
		}
	}()
	slog.Info("local fake session ready", "listen", *addr, "session", *session)
	err = server.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
