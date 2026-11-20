package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	registrytransport "github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

const imageManifestTypes = "application/vnd.oci.image.index.v1+json,application/vnd.oci.image.manifest.v1+json," +
	"application/vnd.docker.distribution.manifest.list.v2+json,application/vnd.docker.distribution.manifest.v2+json"

func collectRegistryImage(ctx context.Context, ref name.Digest, base http.RoundTripper) (appspec.ImageProof, appspec.ResolvedImage, error) {
	repo := ref.Context()
	credentials, err := authn.Resolve(ctx, authn.DefaultKeychain, repo)
	if err != nil {
		return appspec.ImageProof{}, appspec.ResolvedImage{}, errors.New("could not read the registry credential from the Docker configuration")
	}
	return collectImageDocuments(ctx, ref, credentials, base)
}

func newRegistryHTTPTransport(caPath string) (*http.Transport, error) {
	transport := &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
		ForceAttemptHTTP2:   true,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	if caPath == "" {
		return transport, nil
	}
	file, err := os.Open(caPath)
	if err != nil {
		return nil, fmt.Errorf("open registry CA certificate: %w", err)
	}
	defer func() { _ = file.Close() }()
	const maxCA = 64 << 10
	pem, err := io.ReadAll(io.LimitReader(file, maxCA+1))
	if err != nil || len(pem) > maxCA {
		return nil, errors.New("could not read bounded registry CA certificate")
	}
	pool, err := x509.SystemCertPool()
	if err != nil {
		return nil, errors.New("could not load system CA certificates")
	}
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("registry CA certificate must contain PEM certificate bytes")
	}
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return transport, nil
}

func collectImageDocuments(ctx context.Context, ref name.Digest, credentials authn.Authenticator, base http.RoundTripper) (appspec.ImageProof, appspec.ResolvedImage, error) {
	repo := ref.Context()
	registryHost := repo.RegistryStr()
	guard := registryTransport{base: base, host: registryHost}
	transport, err := registrytransport.NewWithContext(ctx, repo.Registry, credentials, guard, []string{repo.Scope("pull")})
	if err != nil {
		return appspec.ImageProof{}, appspec.ResolvedImage{}, safeRegistryError(ctx, err)
	}
	client := &http.Client{Transport: transport}
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || req.URL.User != nil {
			return errors.New("registry redirect refused")
		}
		if !strings.EqualFold(req.URL.Host, registryHost) {
			// A registry can serve a config blob from a signed storage URL.
			// No registry header belongs on that request.
			req.Header.Del("Authorization")
			req.Header.Del("Cookie")
			req.Header.Del("Referer")
		}
		return nil
	}
	read := func(ctx context.Context, digest string, manifest bool) ([]byte, error) {
		kind := "blobs"
		if manifest {
			kind = "manifests"
		}
		// The authentication transport selects HTTPS or the permitted loopback HTTP
		// fallback based on the registry ping.
		endpoint := url.URL{Scheme: "https", Host: registryHost, Path: "/v2/" + repo.RepositoryStr() + "/" + kind + "/" + digest}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, safeRegistryError(ctx, err)
		}
		if manifest {
			req.Header.Set("Accept", imageManifestTypes)
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, safeRegistryError(ctx, err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("registry %s request returned HTTP %d. Check repository pull access and the digest", kind, resp.StatusCode)
		}
		if resp.ContentLength > appspec.MaxImageDocument {
			return nil, errors.New("registry document exceeds the image proof size limit")
		}
		data, err := io.ReadAll(io.LimitReader(resp.Body, appspec.MaxImageDocument+1))
		if err != nil {
			return nil, safeRegistryError(ctx, err)
		}
		if len(data) > appspec.MaxImageDocument {
			return nil, errors.New("registry document exceeds the image proof size limit")
		}
		return data, nil
	}
	root, err := read(ctx, ref.DigestStr(), true)
	if err != nil {
		return appspec.ImageProof{}, appspec.ResolvedImage{}, err
	}
	return appspec.CollectImageProof(ctx, ref.Name(), root, read)
}

type registryTransport struct {
	base http.RoundTripper
	host string
}

func (t registryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.User != nil || req.URL.Hostname() == "" {
		return nil, errors.New("invalid registry request URL")
	}
	if req.URL.Scheme != "https" && (req.URL.Scheme != "http" || !strings.EqualFold(req.URL.Host, t.host) ||
		(req.URL.Hostname() != "localhost" && !net.ParseIP(req.URL.Hostname()).IsLoopback())) {
		return nil, errors.New("registry transport requires HTTPS outside loopback")
	}
	if (req.Method == http.MethodPut || req.Method == http.MethodPatch || req.Method == http.MethodDelete) &&
		!strings.EqualFold(req.URL.Host, t.host) {
		return nil, errors.New("registry upload cannot change hosts")
	}
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	// The registry auth library consumes ping and error bodies. Bound these as
	// well as successful document responses.
	resp.Body = limitedRegistryBody{Reader: io.LimitReader(resp.Body, appspec.MaxImageDocument+1), Closer: resp.Body}
	return resp, nil
}

type limitedRegistryBody struct {
	io.Reader
	io.Closer
}

func safeRegistryError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var status *registrytransport.Error
	if errors.As(err, &status) {
		method := "request"
		if status.Request != nil {
			method = status.Request.Method
		}
		return fmt.Errorf("registry %s returned HTTP %d. Check registry availability and repository permissions", method, status.StatusCode)
	}
	return errors.New("could not read the pinned registry image. Check registry TLS, the digest and Docker credentials")
}
