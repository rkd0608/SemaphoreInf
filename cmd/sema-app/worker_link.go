package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

// workerPathConfig selects how a gateway reaches prepared workers (ADR-120).
type workerPathConfig struct {
	mode   string // "dial" or "link"
	listen string
}

const (
	workerPathDial = "dial"
	workerPathLink = "link"
)

func (c workerPathConfig) validate() error {
	switch c.mode {
	case workerPathDial:
		if c.listen != "" {
			return errors.New("--worker-link-listen needs --worker-path=link")
		}
		return nil
	case workerPathLink:
		if c.listen == "" {
			return errors.New("--worker-path=link needs --worker-link-listen")
		}
		if _, _, err := net.SplitHostPort(c.listen); err != nil {
			return fmt.Errorf("--worker-link-listen: %w", err)
		}
		return nil
	default:
		return fmt.Errorf("--worker-path must be %q or %q", workerPathDial, workerPathLink)
	}
}

// epochLiveChecker is the directory check a gateway runs before it accepts a worker link.
type epochLiveChecker interface {
	PreparedWorkerEpochLive(ctx context.Context, allocation string, epoch int64) error
}

// startGatewayLinks serves the worker-link listener and routes the gateway's worker hop over the
// links in link mode. It must run before the first worker transport is built.
func startGatewayLinks(ctx context.Context, store epochLiveChecker, client *ingress.GatewayClient, cfg workerPathConfig) (func(), error) {
	if cfg.mode != workerPathLink {
		return func() {}, nil
	}
	if client == nil || store == nil {
		return nil, errors.New("--worker-path=link needs the gateway ingress credential (SEMA_GATEWAY_INGRESS_CA, _CERT and _KEY)")
	}
	cert, roots, err := gatewayLinkCredential()
	if err != nil {
		return nil, err
	}
	gateway, err := workerlink.NewGateway(workerlink.GatewayConfig{
		Certificate: cert, Roots: roots, Logger: slog.Default(),
		Live: func(ctx context.Context, identity string) error {
			allocation, epoch, ok := ingress.ParseWorkerIdentity(identity)
			if !ok {
				return errors.New("not a worker epoch identity")
			}
			return store.PreparedWorkerEpochLive(ctx, allocation, epoch)
		},
	})
	if err != nil {
		return nil, err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.listen)
	if err != nil {
		return nil, fmt.Errorf("worker link listener: %w", err)
	}
	client.UseLinks(gateway.Dial)
	go func() {
		if err := gateway.Serve(listener); err != nil {
			slog.Error("worker link listener stopped", "error", err)
		}
	}()
	slog.Info("worker link listener ready", "address", listener.Addr().String())
	return func() { _ = gateway.Close() }, nil
}

// gatewayLinkCredential loads the gateway's certificate and the ingress CA from the same files
// as the dial path. The certificate must carry server use (issued after ADR-120).
func gatewayLinkCredential() (tls.Certificate, *x509.CertPool, error) {
	caPath, certPath, keyPath := os.Getenv("SEMA_GATEWAY_INGRESS_CA"), os.Getenv("SEMA_GATEWAY_INGRESS_CERT"), os.Getenv("SEMA_GATEWAY_INGRESS_KEY")
	ca, err := os.ReadFile(caPath)
	if err != nil {
		return tls.Certificate{}, nil, errors.New("worker links require SEMA_GATEWAY_INGRESS_CA")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return tls.Certificate{}, nil, errors.New("SEMA_GATEWAY_INGRESS_CA holds no certificate")
	}
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return tls.Certificate{}, nil, fmt.Errorf("gateway ingress certificate: %w", err)
	}
	return cert, roots, nil
}

// splitGateways parses --worker-link-gateways.
func splitGateways(value string) []string {
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// serveWorkerLinks keeps the worker's outbound links to every gateway and serves the
// gateway-opened streams with the ingress handler. The worker listens on no address.
func serveWorkerLinks(ctx context.Context, gateways []string, front *ingress.Worker) (*workerlink.Worker, func(), error) {
	links, err := workerlink.NewWorker(workerlink.WorkerConfig{Gateways: gateways, Credential: front.LinkCredential, Logger: slog.Default()})
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	go links.Run(ctx)
	server := &http.Server{Handler: front, ConnContext: workerlink.ConnContext, ReadHeaderTimeout: 10 * time.Second, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { _ = server.Serve(links) }()
	return links, func() {
		cancel()
		_ = links.Close()
		shutdown, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		_ = server.Shutdown(shutdown)
	}, nil
}

var _ epochLiveChecker = (*appdir.Store)(nil)
