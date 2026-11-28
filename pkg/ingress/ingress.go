// Package ingress binds the gateway-to-worker hop with mutual TLS (CORE-02d). The control
// plane's ingress authority signs a worker certificate for one allocation epoch at each join
// and a client certificate for gateways. The gateway accepts only the exact epoch identity it
// admitted; the worker accepts only gateway clients and forwards only to its declared app port.
package ingress

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// GatewayIdentity is the URI SAN every gateway client certificate carries.
const GatewayIdentity = "semaphore://gateway"

// WorkerIdentity names one allocation incarnation. Its certificate is useless at another epoch.
func WorkerIdentity(allocation string, epoch int64) string {
	return "semaphore://allocation/" + url.PathEscape(allocation) + "/epoch/" + strconv.FormatInt(epoch, 10)
}

// Authority is the control plane's ingress CA. Its key stays in the control plane.
type Authority struct {
	cert *x509.Certificate
	key  crypto.Signer
}

func NewAuthority(certPEM, keyPEM []byte) (*Authority, error) {
	block, _ := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" {
		return nil, errors.New("ingress: CA certificate PEM required")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.IsCA || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, errors.New("ingress: invalid CA certificate")
	}
	block, _ = pem.Decode(keyPEM)
	if block == nil {
		return nil, errors.New("ingress: CA key PEM required")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, errors.New("ingress: CA key must be PKCS #8")
	}
	key, ok := parsed.(crypto.Signer)
	if !ok || !publicEqual(key.Public(), cert.PublicKey) {
		return nil, errors.New("ingress: CA key does not match its certificate")
	}
	return &Authority{cert: cert, key: key}, nil
}

func publicEqual(a, b crypto.PublicKey) bool {
	type equaler interface{ Equal(crypto.PublicKey) bool }
	e, ok := a.(equaler)
	return ok && e.Equal(b)
}

// GenerateAuthority creates a new P-256 ingress CA and returns it with its PEM encodings.
func GenerateAuthority(lifetime time.Duration) (*Authority, []byte, []byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, nil, err
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: "semaphore ingress CA"},
		NotBefore: now.Add(-time.Minute), NotAfter: now.Add(lifetime),
		IsCA: true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, nil, nil, err
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, nil, err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})
	authority, err := NewAuthority(certPEM, keyPEM)
	return authority, certPEM, keyPEM, err
}

func serial() *big.Int {
	n, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	return n
}

// CA returns the authority certificate in DER form for workers and gateways to trust.
func (a *Authority) CA() []byte { return a.cert.Raw }

// IssueWorker signs a server certificate for the CSR's P-256 key, bound to one identity.
// The CSR proves key possession; its requested names are ignored.
func (a *Authority) IssueWorker(csrDER []byte, identity string, lifetime time.Duration) ([]byte, error) {
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil || csr.CheckSignature() != nil {
		return nil, errors.New("ingress: invalid worker key request")
	}
	return a.issue(csr.PublicKey, identity, x509.ExtKeyUsageServerAuth, lifetime, MaxWorkerLifetime)
}

// Lifetime bounds. A worker certificate covers one epoch; an operator installs gateway ones.
const (
	MaxWorkerLifetime  = 24 * time.Hour
	MaxGatewayLifetime = 30 * 24 * time.Hour
)

// IssueGateway signs a gateway client certificate for a P-256 public key.
func (a *Authority) IssueGateway(public crypto.PublicKey, lifetime time.Duration) ([]byte, error) {
	return a.issue(public, GatewayIdentity, x509.ExtKeyUsageClientAuth, lifetime, MaxGatewayLifetime)
}

func (a *Authority) issue(public crypto.PublicKey, identity string, usage x509.ExtKeyUsage, lifetime, max time.Duration) ([]byte, error) {
	key, ok := public.(*ecdsa.PublicKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("ingress: certificates require a P-256 key")
	}
	uri, err := url.Parse(identity)
	if err != nil || uri.Scheme != "semaphore" || lifetime <= 0 || lifetime > max {
		return nil, errors.New("ingress: invalid certificate identity or lifetime")
	}
	now := time.Now()
	notAfter := now.Add(lifetime)
	if a.cert.NotAfter.Before(notAfter) {
		notAfter = a.cert.NotAfter
	}
	template := &x509.Certificate{
		SerialNumber: serial(), Subject: pkix.Name{CommonName: identity},
		NotBefore: now.Add(-time.Minute), NotAfter: notAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
		URIs: []*url.URL{uri}, BasicConstraintsValid: true,
	}
	return x509.CreateCertificate(rand.Reader, template, a.cert, key, a.key)
}

// verifyPeer checks the chain to the ingress CA for one usage and the exact URI identity.
func verifyPeer(state tls.ConnectionState, roots *x509.CertPool, usage x509.ExtKeyUsage, identity string) error {
	if len(state.PeerCertificates) == 0 {
		return errors.New("ingress: peer certificate required")
	}
	leaf := state.PeerCertificates[0]
	intermediates := x509.NewCertPool()
	for _, c := range state.PeerCertificates[1:] {
		intermediates.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: intermediates, KeyUsages: []x509.ExtKeyUsage{usage}}); err != nil {
		return fmt.Errorf("ingress: untrusted peer: %w", err)
	}
	if len(leaf.URIs) != 1 || leaf.URIs[0].String() != identity {
		return errors.New("ingress: peer identity does not match")
	}
	return nil
}

// GatewayClient is a gateway's credential for dialing worker ingress.
type GatewayClient struct {
	roots *x509.CertPool
	cert  tls.Certificate
	pool  *TransportPool
}

// NewGatewayClient loads the CA certificate and the gateway's client certificate and key (PEM).
func NewGatewayClient(caPEM, certPEM, keyPEM []byte) (*GatewayClient, error) {
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("ingress: CA certificate PEM required")
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, fmt.Errorf("ingress: gateway certificate: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || len(leaf.URIs) != 1 || leaf.URIs[0].String() != GatewayIdentity {
		return nil, errors.New("ingress: gateway certificate must carry the gateway identity")
	}
	client := &GatewayClient{roots: roots, cert: cert}
	client.pool = NewTransportPool(client)
	return client, nil
}

// Transport is the pooled transport for one worker identity (plan 24 A3). Callers must not
// close it. Every request on it still carries and is checked for its replica binding.
func (g *GatewayClient) Transport(identity string) *http.Transport {
	return g.pool.Transport(identity)
}

// Warm opens one idle connection to identity's worker in the background; upgrade warms the
// class WebSocket dials draw from.
func (g *GatewayClient) Warm(endpoint, identity string, upgrade bool) {
	g.pool.Warm(endpoint, identity, upgrade)
}

// Warming reports whether a warm-up for identity is still in flight.
func (g *GatewayClient) Warming(identity string) bool { return g.pool.warmingFor(identity) }

// Close closes the pooled idle connections.
func (g *GatewayClient) Close() { g.pool.Close() }

// TLSConfig dials one worker incarnation: it accepts only a server certificate for identity.
// Hostname checks are replaced by the exact URI identity check.
func (g *GatewayClient) TLSConfig(identity string) *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{g.cert},
		InsecureSkipVerify: true, // #nosec G402 -- VerifyConnection checks the chain and identity.
		VerifyConnection: func(state tls.ConnectionState) error {
			return verifyPeer(state, g.roots, x509.ExtKeyUsageServerAuth, identity)
		},
	}
}
