package acmecert

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/acme"
)

// fakeACME signs the CSR with a throwaway CA and records the order of calls.
type fakeACME struct {
	t        *testing.T
	events   *[]string
	failWait bool
	csrNames []string
}

func (f *fakeACME) Register(context.Context, *acme.Account, func(string) bool) (*acme.Account, error) {
	*f.events = append(*f.events, "register")
	return &acme.Account{}, nil
}

func (f *fakeACME) AuthorizeOrder(_ context.Context, ids []acme.AuthzID, _ ...acme.OrderOption) (*acme.Order, error) {
	*f.events = append(*f.events, "order:"+ids[0].Value)
	return &acme.Order{URI: "order", AuthzURLs: []string{"authz"}, FinalizeURL: "finalize"}, nil
}

func (f *fakeACME) GetAuthorization(context.Context, string) (*acme.Authorization, error) {
	return &acme.Authorization{URI: "authz", Challenges: []*acme.Challenge{
		{Type: "http-01", Token: "http"}, {Type: "dns-01", Token: "dns-token", URI: "challenge"},
	}}, nil
}

func (f *fakeACME) DNS01ChallengeRecord(token string) (string, error) {
	return "record-for-" + token, nil
}

func (f *fakeACME) Accept(context.Context, *acme.Challenge) (*acme.Challenge, error) {
	*f.events = append(*f.events, "accept")
	return &acme.Challenge{}, nil
}

func (f *fakeACME) WaitAuthorization(context.Context, string) (*acme.Authorization, error) {
	*f.events = append(*f.events, "wait-authz")
	if f.failWait {
		return nil, errors.New("challenge invalid")
	}
	return &acme.Authorization{Status: acme.StatusValid}, nil
}

func (f *fakeACME) WaitOrder(context.Context, string) (*acme.Order, error) {
	return &acme.Order{URI: "order", FinalizeURL: "finalize", Status: acme.StatusReady}, nil
}

func (f *fakeACME) CreateOrderCert(_ context.Context, _ string, csrDER []byte, _ bool) ([][]byte, string, error) {
	*f.events = append(*f.events, "finalize")
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, "", err
	}
	f.csrNames = csr.DNSNames
	caKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ca := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fake ca"}, IsCA: true, BasicConstraintsValid: true,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageCertSign,
	}
	caDER, _ := x509.CreateCertificate(rand.Reader, ca, ca, caKey.Public(), caKey)
	caCert, _ := x509.ParseCertificate(caDER)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), DNSNames: csr.DNSNames,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, caCert, csr.PublicKey, caKey)
	return [][]byte{leafDER, caDER}, "", err
}

type fakeDNS struct {
	events *[]string
	fail   bool
}

func (d *fakeDNS) SetTXT(_ context.Context, name, value string) error {
	*d.events = append(*d.events, "set:"+name+"="+value)
	if d.fail {
		return errors.New("route53 refused")
	}
	return nil
}

func (d *fakeDNS) DeleteTXT(_ context.Context, name, value string) error {
	*d.events = append(*d.events, "delete:"+name+"="+value)
	return nil
}

func TestIssueProvesTheNameThroughDNSAndReturnsAMatchingKey(t *testing.T) {
	var events []string
	client := &fakeACME{t: t, events: &events}
	certPEM, keyPEM, err := issue(t.Context(), client, &fakeDNS{events: &events}, "w0-1.turn.example.test")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"register", "order:w0-1.turn.example.test",
		"set:_acme-challenge.w0-1.turn.example.test=record-for-dns-token",
		"accept", "wait-authz",
		// The record is removed as soon as the name is proven, before the certificate is issued.
		"delete:_acme-challenge.w0-1.turn.example.test=record-for-dns-token",
		"finalize",
	}
	if !slices.Equal(events, want) {
		t.Fatalf("events\n got %v\nwant %v", events, want)
	}
	if !slices.Equal(client.csrNames, []string{"w0-1.turn.example.test"}) {
		t.Fatalf("CSR names %v", client.csrNames)
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatalf("key does not match certificate: %v", err)
	}
	if len(pair.Certificate) != 2 {
		t.Fatalf("chain has %d certificates, want leaf and issuer", len(pair.Certificate))
	}
	if _, ok := pair.PrivateKey.(crypto.Signer); !ok || !strings.Contains(string(keyPEM), "PRIVATE KEY") {
		t.Fatal("private key not returned as PEM")
	}
}

func TestIssueAlwaysRemovesTheChallengeRecord(t *testing.T) {
	var events []string
	_, _, err := issue(t.Context(), &fakeACME{t: t, events: &events, failWait: true}, &fakeDNS{events: &events}, "w0-2.turn.example.test")
	if err == nil {
		t.Fatal("a failed challenge returned a certificate")
	}
	if last := events[len(events)-1]; !strings.HasPrefix(last, "delete:_acme-challenge.w0-2.turn.example.test=") {
		t.Fatalf("challenge record left behind: %v", events)
	}
	// A DNS write that fails stops before the challenge is accepted.
	events = nil
	if _, _, err := issue(t.Context(), &fakeACME{t: t, events: &events}, &fakeDNS{events: &events, fail: true}, "w0-3.turn.example.test"); err == nil {
		t.Fatal("issued without the DNS record")
	}
	if slices.Contains(events, "accept") {
		t.Fatalf("accepted the challenge without its record: %v", events)
	}
}

func TestIssueRefusesInvalidHostnames(t *testing.T) {
	for _, host := range []string{"", "*.turn.example.test", "Turn.Example.test", "localhost", "bad_host.example.test", "-x.example.test"} {
		var events []string
		if _, _, err := issue(t.Context(), &fakeACME{t: t, events: &events}, &fakeDNS{events: &events}, host); err == nil || len(events) != 0 {
			t.Fatalf("%q: err=%v events=%v", host, err, events)
		}
	}
}
