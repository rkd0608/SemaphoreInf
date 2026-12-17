package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
)

const maxCABundle = 256 << 10

// trustCABundle adds the PEM roots in path to the system roots for every connection made through
// Go's default HTTP transport: the hosted API, gateways and WebSocket sessions. It suits a
// private origin such as the local stack's test CA or a corporate TLS proxy. macOS ignores
// SSL_CERT_FILE, so the CLI reads SEMA_CA_BUNDLE instead. An empty path changes nothing.
func trustCABundle(path string) error {
	if path == "" {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("SEMA_CA_BUNDLE: %w", err)
	}
	defer func() { _ = file.Close() }()
	pem, err := io.ReadAll(io.LimitReader(file, maxCABundle+1))
	if err != nil || len(pem) > maxCABundle {
		return errors.New("SEMA_CA_BUNDLE could not be read within 256 KiB")
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		return errors.New("could not load system CA certificates")
	}
	if !pool.AppendCertsFromPEM(pem) {
		return errors.New("SEMA_CA_BUNDLE must contain PEM certificates")
	}
	config := &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = config
	http.DefaultTransport = transport
	// Hosted API calls use their own transport (HTTP/2 health checks); it trusts the same roots.
	hostedTransport = newHostedTransport(config.Clone())
	return nil
}
