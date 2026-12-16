package ingress

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/semaphoreinf/platform/pkg/appcontrol"
)

// Headers the gateway sets on the worker hop. The ingress consumes and removes them.
const (
	ReplicaHeader    = "X-Semaphore-Replica"
	GenerationHeader = "X-Semaphore-Generation"
)

// ServingCheck reports whether this worker's current epoch serves the replica generation.
type ServingCheck func(ctx context.Context, replica string, generation int64) error

// Worker is the trusted ingress of one prepared worker. Each join generates a new key, and
// Install activates the certificate the control plane issued for that epoch.
type Worker struct {
	upstream *url.URL
	serving  ServingCheck
	proxy    *httputil.ReverseProxy

	mu       sync.RWMutex
	pending  *ecdsa.PrivateKey
	cert     *tls.Certificate
	roots    *x509.CertPool
	identity string
}

// NewWorker forwards only to the app's published loopback port.
func NewWorker(appPort int, serving ServingCheck) (*Worker, error) {
	if appPort < 1 || appPort > 65535 || serving == nil {
		return nil, errors.New("ingress: app port and serving check required")
	}
	upstream := &url.URL{Scheme: "http", Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(appPort))}
	w := &Worker{upstream: upstream, serving: serving}
	w.proxy = &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(upstream)
			r.Out.Host = upstream.Host
		},
		// Flush after every write so a streaming response reaches the gateway as it is
		// produced, without inspecting the app's content type (CORE-03f).
		FlushInterval: -1,
		ErrorHandler: func(rw http.ResponseWriter, _ *http.Request, _ error) {
			refuse(rw, RefusalAppUnavailable, "app unavailable", http.StatusBadGateway)
		},
		// Only the ingress may mark a refusal as its own, so the app's headers in that
		// namespace never reach the gateway.
		ModifyResponse: func(resp *http.Response) error {
			for name := range resp.Header {
				if strings.HasPrefix(strings.ToLower(name), "x-semaphore-") {
					resp.Header.Del(name)
				}
			}
			if checked, ok := resp.Request.Context().Value(checkTimeKey{}).(time.Duration); ok {
				resp.Header.Set(CheckTimeHeader, strconv.FormatInt(checked.Microseconds(), 10))
			}
			return nil
		},
	}
	return w, nil
}

// NewCSR creates the key for the next join or in-epoch certificate renewal and proves possession.
func (w *Worker) NewCSR() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{Subject: pkix.Name{CommonName: "semaphore worker"}}, key)
	if err != nil {
		return nil, err
	}
	w.mu.Lock()
	w.pending = key
	w.mu.Unlock()
	return csr, nil
}

// Install activates the issued certificate. It must match the pending key, chain to the CA
// and carry the exact epoch identity. The previous epoch's certificate stops being served.
func (w *Worker) Install(identity string, certDER, caDER []byte) error {
	ca, err := x509.ParseCertificate(caDER)
	if err != nil || !ca.IsCA {
		return errors.New("ingress: invalid CA certificate")
	}
	leaf, err := x509.ParseCertificate(certDER)
	if err != nil {
		return errors.New("ingress: invalid worker certificate")
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil ||
		len(leaf.URIs) != 1 || leaf.URIs[0].String() != identity {
		return errors.New("ingress: worker certificate does not bind this epoch")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending == nil || !w.pending.PublicKey.Equal(leaf.PublicKey) {
		return errors.New("ingress: worker certificate does not match the epoch key")
	}
	w.cert = &tls.Certificate{Certificate: [][]byte{certDER}, PrivateKey: w.pending, Leaf: leaf}
	w.roots, w.identity, w.pending = roots, identity, nil
	return nil
}

// LinkCredential is the current epoch's certificate, the CA roots and the identity, for the
// worker's outbound links to gateways (ADR-120). ok is false before the first Install.
func (w *Worker) LinkCredential() (cert *tls.Certificate, roots *x509.CertPool, identity string, ok bool) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.cert == nil || w.roots == nil {
		return nil, nil, "", false
	}
	return w.cert, w.roots, w.identity, true
}

type linkKey struct{}

// WithLink marks a connection context as a stream on a verified worker link (ADR-120): the
// link's mutual TLS checked the gateway identity, so ServeHTTP accepts it like a TLS
// connection. Only the worker's link listener may set it.
func WithLink(ctx context.Context) context.Context { return context.WithValue(ctx, linkKey{}, true) }

// OnLink reports whether ctx belongs to a stream on a verified worker link.
func OnLink(ctx context.Context) bool {
	on, _ := ctx.Value(linkKey{}).(bool)
	return on
}

// Identity is the epoch identity currently served, or empty before the first Install.
func (w *Worker) Identity() string {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.identity
}

// TLSConfig requires TLS 1.3 and a gateway client certificate from the same CA.
func (w *Worker) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion: tls.VersionTLS13,
		ClientAuth: tls.RequireAnyClientCert,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			w.mu.RLock()
			defer w.mu.RUnlock()
			if w.cert == nil {
				return nil, errors.New("ingress: no epoch certificate installed")
			}
			return w.cert, nil
		},
		VerifyConnection: func(state tls.ConnectionState) error {
			w.mu.RLock()
			roots := w.roots
			w.mu.RUnlock()
			if roots == nil {
				return errors.New("ingress: no CA installed")
			}
			return verifyPeer(state, roots, x509.ExtKeyUsageClientAuth, GatewayIdentity)
		},
	}
}

// ServeHTTP forwards one gateway request after the named replica generation is confirmed as
// this epoch's serving replica. Platform headers never reach the app.
func (w *Worker) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	verified := r.TLS != nil || OnLink(r.Context())
	if verified && r.Method == http.MethodOptions && r.Header.Get(WarmHeader) != "" {
		// A connection warm-up (plan 24 A3): answered here, never forwarded, no control-plane call.
		rw.WriteHeader(http.StatusNoContent)
		return
	}
	replica := r.Header.Get(ReplicaHeader)
	generation, err := strconv.ParseInt(r.Header.Get(GenerationHeader), 10, 64)
	if !verified || replica == "" || err != nil || generation < 0 {
		http.Error(rw, "replica binding required", http.StatusBadRequest)
		return
	}
	checkStart := time.Now()
	if err := w.serving(r.Context(), replica, generation); err != nil {
		refuse(rw, RefusalNotServing, "replica generation is not serving here", http.StatusConflict)
		return
	}
	checked := time.Since(checkStart)
	sessionIDs := r.Header.Values(appcontrol.ResidentSessionHeader)
	epochs := r.Header.Values(appcontrol.ResidentEpochHeader)
	if len(sessionIDs) != 0 || len(epochs) != 0 {
		if len(sessionIDs) != 1 || len(epochs) != 1 || !appcontrol.ValidSessionID(sessionIDs[0]) ||
			r.Method != http.MethodGet || !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			http.Error(rw, "invalid resident attachment headers", http.StatusBadRequest)
			return
		}
		if epoch, err := strconv.ParseInt(epochs[0], 10, 64); err != nil || epoch < 1 {
			http.Error(rw, "invalid resident attachment epoch", http.StatusBadRequest)
			return
		}
	}
	for name := range r.Header {
		if strings.HasPrefix(strings.ToLower(name), "x-semaphore-") {
			r.Header.Del(name)
		}
	}
	if len(sessionIDs) == 1 {
		r.Header.Set(appcontrol.ResidentSessionHeader, sessionIDs[0])
		r.Header.Set(appcontrol.ResidentEpochHeader, epochs[0])
	}
	w.proxy.ServeHTTP(rw, r.WithContext(context.WithValue(r.Context(), checkTimeKey{}, checked)))
}

// CheckTimeHeader carries how long the ingress spent confirming the serving replica
// generation, in microseconds (plan 24 A1). Only the ingress sets it: an app's own value is
// removed first. The gateway reads it for session setup timing and never forwards it.
const CheckTimeHeader = "X-Semaphore-Ingress-Check-Us"

// maxCheckTime bounds a reported check time; anything outside it is ignored.
const maxCheckTime = time.Minute

type checkTimeKey struct{}

// CheckTime reads the ingress's serving-check time from an upstream response's headers.
func CheckTime(h http.Header) (time.Duration, bool) {
	us, err := strconv.ParseInt(h.Get(CheckTimeHeader), 10, 64)
	if err != nil || us < 0 || us > maxCheckTime.Microseconds() {
		return 0, false
	}
	return time.Duration(us) * time.Microsecond, true
}

// RefusalHeader marks a response the worker ingress produced itself, before or instead of
// reaching the app. The gateway treats such a refusal as a dial that never reached the app
// (ADR-093); the app cannot set it.
const RefusalHeader = "X-Semaphore-Ingress-Refusal"

// Ingress refusal codes.
const (
	RefusalAppUnavailable = "app_unavailable"
	RefusalNotServing     = "not_serving"
)

func refuse(rw http.ResponseWriter, code, message string, status int) {
	rw.Header().Set(RefusalHeader, code)
	http.Error(rw, message, status)
}
