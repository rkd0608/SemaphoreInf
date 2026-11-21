// Package acmecert issues a TLS certificate for one hostname from an ACME CA (Let's Encrypt)
// with a DNS-01 challenge. The staging TURN relay uses it instead of an exportable ACM
// certificate, which is charged per issuance: the relay serves TLS itself, so the certificate
// and key must live on the host.
package acmecert

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"golang.org/x/crypto/acme"
)

// LetsEncrypt is the production directory; LetsEncryptStaging issues untrusted test certificates
// with much higher rate limits.
const (
	LetsEncrypt        = "https://acme-v02.api.letsencrypt.org/directory"
	LetsEncryptStaging = "https://acme-staging-v02.api.letsencrypt.org/directory"
)

// DNS publishes and removes the challenge TXT record.
type DNS interface {
	SetTXT(ctx context.Context, name, value string) error
	DeleteTXT(ctx context.Context, name, value string) error
}

// client is the part of acme.Client the issuance uses.
type client interface {
	Register(ctx context.Context, acct *acme.Account, prompt func(tosURL string) bool) (*acme.Account, error)
	AuthorizeOrder(ctx context.Context, id []acme.AuthzID, opt ...acme.OrderOption) (*acme.Order, error)
	GetAuthorization(ctx context.Context, url string) (*acme.Authorization, error)
	DNS01ChallengeRecord(token string) (string, error)
	Accept(ctx context.Context, chal *acme.Challenge) (*acme.Challenge, error)
	WaitAuthorization(ctx context.Context, url string) (*acme.Authorization, error)
	WaitOrder(ctx context.Context, url string) (*acme.Order, error)
	CreateOrderCert(ctx context.Context, url string, csr []byte, bundle bool) ([][]byte, string, error)
}

var hostLabel = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

func validHostname(host string) bool {
	labels := strings.Split(host, ".")
	if len(host) > 253 || len(labels) < 3 {
		return false
	}
	for _, label := range labels {
		if !hostLabel.MatchString(label) {
			return false
		}
	}
	return true
}

// Issue registers a throwaway ACME account and returns the PEM certificate chain and the PEM
// private key for hostname.
func Issue(ctx context.Context, directory string, dns DNS, hostname string) ([]byte, []byte, error) {
	accountKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	return issue(ctx, &acme.Client{Key: accountKey, DirectoryURL: directory}, dns, hostname)
}

func issue(ctx context.Context, c client, dns DNS, hostname string) (certPEM, keyPEM []byte, err error) {
	if !validHostname(hostname) {
		return nil, nil, fmt.Errorf("acmecert: invalid hostname %q", hostname)
	}
	if _, err := c.Register(ctx, &acme.Account{}, acme.AcceptTOS); err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return nil, nil, fmt.Errorf("acmecert: register: %w", err)
	}
	order, err := c.AuthorizeOrder(ctx, acme.DomainIDs(hostname))
	if err != nil {
		return nil, nil, fmt.Errorf("acmecert: order: %w", err)
	}
	record := "_acme-challenge." + hostname
	for _, url := range order.AuthzURLs {
		authz, err := c.GetAuthorization(ctx, url)
		if err != nil {
			return nil, nil, fmt.Errorf("acmecert: authorization: %w", err)
		}
		if authz.Status == acme.StatusValid {
			continue
		}
		var challenge *acme.Challenge
		for _, ch := range authz.Challenges {
			if ch.Type == "dns-01" {
				challenge = ch
			}
		}
		if challenge == nil {
			return nil, nil, errors.New("acmecert: the CA offered no dns-01 challenge")
		}
		value, err := c.DNS01ChallengeRecord(challenge.Token)
		if err != nil {
			return nil, nil, err
		}
		if err := dns.SetTXT(ctx, record, value); err != nil {
			return nil, nil, fmt.Errorf("acmecert: publish challenge: %w", err)
		}
		err = prove(ctx, c, challenge, authz.URI)
		// The record goes whether or not the challenge passed.
		cleanup := dns.DeleteTXT(context.WithoutCancel(ctx), record, value)
		if err != nil {
			return nil, nil, errors.Join(err, cleanup)
		}
		if cleanup != nil {
			return nil, nil, fmt.Errorf("acmecert: remove challenge: %w", cleanup)
		}
	}
	return finalize(ctx, c, order.URI, hostname)
}

func prove(ctx context.Context, c client, challenge *acme.Challenge, authz string) error {
	if _, err := c.Accept(ctx, challenge); err != nil {
		return fmt.Errorf("acmecert: accept challenge: %w", err)
	}
	if _, err := c.WaitAuthorization(ctx, authz); err != nil {
		return fmt.Errorf("acmecert: challenge: %w", err)
	}
	return nil
}

func finalize(ctx context.Context, c client, orderURL, hostname string) ([]byte, []byte, error) {
	order, err := c.WaitOrder(ctx, orderURL)
	if err != nil {
		return nil, nil, fmt.Errorf("acmecert: order not ready: %w", err)
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: []string{hostname}}, key)
	if err != nil {
		return nil, nil, err
	}
	chain, _, err := c.CreateOrderCert(ctx, order.FinalizeURL, csr, true)
	if err != nil {
		return nil, nil, fmt.Errorf("acmecert: finalize: %w", err)
	}
	if len(chain) == 0 {
		return nil, nil, errors.New("acmecert: empty certificate chain")
	}
	leaf, err := x509.ParseCertificate(chain[0])
	if err != nil || leaf.VerifyHostname(hostname) != nil {
		return nil, nil, errors.New("acmecert: certificate does not name the hostname")
	}
	var certPEM []byte
	for _, der := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, nil, err
	}
	return certPEM, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), nil
}
