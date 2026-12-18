package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/netip"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/metrics"
	"github.com/semaphoreinf/platform/pkg/turnrelay"
)

// turnRelayCommand is the parsed `sema-app turn-relay` invocation.
type turnRelayCommand struct {
	relay   turnrelay.Config
	control string
	token   string
	// metrics is the private metrics listen address; empty leaves metrics off.
	metrics string
}

// parseTurnRelay reads flags and SEMA_TURN_CONTROL_TOKEN. The control API must listen on a
// loopback or private address: it assigns and revokes relays.
func parseTurnRelay(args []string, getenv func(string) string) (turnRelayCommand, error) {
	flags := flag.NewFlagSet("sema-app turn-relay", flag.ContinueOnError)
	publicHost := flags.String("public-host", "", "host name or IP clients use in ICE URLs (must match the TLS certificate)")
	listenIP := flags.String("listen-ip", "", "client-facing IP for the per-session TURN listeners")
	relayIP := flags.String("relay-ip", "", "private IPv4 the relay sockets bind to; the only address workers see")
	ports := flags.String("ports", "", "per-session listener port range MIN-MAX (UDP, and TCP for TURN over TLS)")
	control := flags.String("control", "127.0.0.1:8099", "control API listen address (loopback or private only)")
	certFile := flags.String("tls-cert", "", "certificate for TURN over TLS (PEM)")
	keyFile := flags.String("tls-key", "", "private key for TURN over TLS (PEM)")
	metricsListen := flags.String("metrics-listen", "", "serve Prometheus metrics on this loopback or private IP:port (off when empty)")
	if err := flags.Parse(args); err != nil {
		return turnRelayCommand{}, err
	}
	if flags.NArg() != 0 {
		return turnRelayCommand{}, errors.New("turn-relay takes no positional arguments")
	}
	listen, err1 := netip.ParseAddr(*listenIP)
	relay, err2 := netip.ParseAddr(*relayIP)
	if err1 != nil || err2 != nil {
		return turnRelayCommand{}, errors.New("turn-relay requires --listen-ip and --relay-ip")
	}
	low, high, ok := strings.Cut(*ports, "-")
	portMin, err3 := strconv.Atoi(low)
	portMax, err4 := strconv.Atoi(high)
	if !ok || err3 != nil || err4 != nil {
		return turnRelayCommand{}, errors.New("turn-relay requires --ports MIN-MAX")
	}
	controlAddr, err := netip.ParseAddrPort(*control)
	if err != nil || (!controlAddr.Addr().IsLoopback() && !controlAddr.Addr().IsPrivate()) {
		return turnRelayCommand{}, errors.New("turn-relay --control must be a loopback or private IP:port")
	}
	if *metricsListen != "" {
		if err := metrics.ValidateListen(*metricsListen); err != nil {
			return turnRelayCommand{}, err
		}
	}
	cmd := turnRelayCommand{
		relay:   turnrelay.Config{PublicHost: *publicHost, ListenIP: listen, RelayIP: relay, PortMin: portMin, PortMax: portMax, Logger: slog.Default()},
		control: *control,
		token:   getenv("SEMA_TURN_CONTROL_TOKEN"),
		metrics: *metricsListen,
	}
	if len(cmd.token) < turnrelay.MinControlTokenBytes {
		return turnRelayCommand{}, fmt.Errorf("SEMA_TURN_CONTROL_TOKEN must be at least %d bytes", turnrelay.MinControlTokenBytes)
	}
	if (*certFile == "") != (*keyFile == "") {
		return turnRelayCommand{}, errors.New("turn-relay needs both --tls-cert and --tls-key, or neither")
	}
	if *certFile != "" {
		cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
		if err != nil {
			return turnRelayCommand{}, fmt.Errorf("turn-relay TLS: %w", err)
		}
		cmd.relay.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	return cmd, nil
}

// runTurnRelay serves per-session TURN listeners and the private control API, and revokes
// every relay on shutdown.
func runTurnRelay(args []string) (result error) {
	cmd, err := parseTurnRelay(args, os.Getenv)
	if err != nil {
		return err
	}
	relay, err := turnrelay.New(cmd.relay)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, relay.Close()) }()
	registry := metrics.NewRegistry()
	if cmd.metrics != "" {
		if err := turnrelay.RegisterMetrics(registry, relay); err != nil {
			return err
		}
	}
	_, stopMetrics, err := serveProcessMetrics(cmd.metrics, registry)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, stopMetrics()) }()
	handler, err := turnrelay.ControlHandler(relay, cmd.token)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveHTTP(ctx, cmd.control, handler, "turn relay control ready")
}

// gatewayRelays connects a durable gateway to the relay control APIs when configured:
// --turn-control-url may list several relays, comma-separated (one per zone), sharing
// SEMA_TURN_CONTROL_TOKEN. Each session is assigned on every relay.
func gatewayRelays(controlURLs string, getenv func(string) string) ([]appdir.RelayControl, error) {
	if controlURLs == "" {
		return nil, nil
	}
	var relays []appdir.RelayControl
	for _, raw := range strings.Split(controlURLs, ",") {
		client, err := turnrelay.NewClient(strings.TrimSpace(raw), getenv("SEMA_TURN_CONTROL_TOKEN"))
		if err != nil {
			return nil, err
		}
		relays = append(relays, client)
	}
	return relays, nil
}
