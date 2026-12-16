package appapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type hostStoreFake struct {
	hostManagementStore
	q        appdir.HostChallenge
	report   appdir.HostInventory
	token    string
	renewals int
	faults   []appdir.HostDeviceFault
	faultBy  string
	faultAt  int64
	confirm  []string
}

func (f *hostStoreFake) HostDeviceClears(_ context.Context, m appdir.Member, host string, epoch int64) ([]string, error) {
	if m.ID != host || epoch != 1 {
		return nil, appdir.ErrFenced
	}
	return []string{"GPU-00000001-1234-1234-1234-123456789abc"}, nil
}

func (f *hostStoreFake) ConfirmHostDeviceClears(_ context.Context, m appdir.Member, host string, epoch int64, uuids []string) ([]string, error) {
	if m.ID != host || epoch != 1 {
		return nil, appdir.ErrFenced
	}
	f.confirm = uuids
	return uuids, nil
}

func (f *hostStoreFake) ReportHostDeviceFaults(_ context.Context, m appdir.Member, host string, epoch int64, faults []appdir.HostDeviceFault) error {
	if m.ID != host {
		return appdir.ErrFenced
	}
	f.faults, f.faultBy, f.faultAt = faults, host, epoch
	return nil
}

func (f *hostStoreFake) HostClaimTarget(_ context.Context, id, key string, i appdir.HostInventory) (appdir.HostChallenge, error) {
	if id != "host-one" {
		return f.q, appdir.ErrUnauthorized
	}
	f.q = appdir.HostChallenge{Host: id, HostEpoch: 1, AgentEpoch: 1, Ref: "vm-one", Profile: "fixture:" + strings.Repeat("a", 64), Placement: "project/zone", PublicKey: key, InventorySHA256: i.Digest()}
	f.report = i
	return f.q, nil
}
func (f *hostStoreFake) NewHostChallenge(_ context.Context, q appdir.HostChallenge) (appdir.HostChallenge, error) {
	q.Nonce = "hn_" + strings.Repeat("b", 64)
	q.ExpiresAt = time.Now().Add(time.Minute)
	f.q = q
	return q, nil
}
func (f *hostStoreFake) ReadHostChallenge(_ context.Context, id, nonce string) (appdir.HostChallenge, error) {
	if id != f.q.Host || nonce != f.q.Nonce {
		return f.q, appdir.ErrUnauthorized
	}
	return f.q, nil
}
func (f *hostStoreFake) RedeemHostChallenge(_ context.Context, q appdir.HostChallenge, identity appdir.HostIdentity, i appdir.HostInventory, token string, ttl time.Duration) (appdir.HostCredential, error) {
	if q.InventorySHA256 != i.Digest() || identity.Ref != q.Ref {
		return appdir.HostCredential{}, appdir.ErrUnauthorized
	}
	f.token = token
	return appdir.HostCredential{Member: appdir.Member{ID: q.Host, Kind: appdir.KindHost, Epoch: 1, TTL: ttl}, HostEpoch: 1, Token: token, PrivateHost: identity.PrivateHost}, nil
}
func (f *hostStoreFake) HostForToken(_ context.Context, token string) (appdir.Member, int64, error) {
	if token == "" || token != f.token {
		return appdir.Member{}, 0, appdir.ErrUnauthorized
	}
	return appdir.Member{ID: "host-one", Kind: appdir.KindHost, Epoch: 1}, 1, nil
}
func (f *hostStoreFake) RenewHost(_ context.Context, token string, _ time.Duration) error {
	if token != f.token {
		return appdir.ErrUnauthorized
	}
	f.renewals++
	return nil
}

type hostVerifierFake struct {
	key   []byte
	calls int
}

func (v *hostVerifierFake) VerifyHost(_ context.Context, q appdir.HostChallenge, proof string) (appdir.HostIdentity, error) {
	v.calls++
	m := hmac.New(sha256.New, v.key)
	m.Write(q.Binding())
	if !hmac.Equal([]byte(proof), []byte(hex.EncodeToString(m.Sum(nil)))) {
		return appdir.HostIdentity{}, appdir.ErrUnauthorized
	}
	return appdir.HostIdentity{Ref: q.Ref, Profile: q.Profile, Placement: q.Placement, PrivateHost: "10.0.0.8"}, nil
}

func TestHostEnrollmentSignedInventoryAndSeparateManagementAuthority(t *testing.T) {
	store := &hostStoreFake{}
	verifier := &hostVerifierFake{key: []byte("host-only-bootstrap-key")}
	s := &Server{secretKey: make([]byte, 32), hostIdentity: verifier, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	mux := http.NewServeMux()
	s.hostEnrollmentRoutes(mux, store)
	server := httptest.NewServer(mux)
	defer server.Close()
	client, err := NewHostClient(server.URL, "host-one", HostClientOptions{AllowLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	prove := func(_ context.Context, q appdir.HostChallenge) (string, error) {
		m := hmac.New(sha256.New, verifier.key)
		m.Write(q.Binding())
		return hex.EncodeToString(m.Sum(nil)), nil
	}
	report := appdir.HostInventory{AgentSHA256: strings.Repeat("a", 64), Resources: appdir.HostResources{CPUMilli: 1000, MemoryBytes: 1 << 30, DiskBytes: 10 << 30}, Devices: []string{}, IdleMemoryMiB: map[string]int{}}
	if err := client.Enroll(t.Context(), HostBootstrap{Host: "host-one", Epoch: 1, Ref: "vm-one", Profile: "fixture:" + strings.Repeat("a", 64), Placement: "project/zone", Inventory: report}, prove, time.Minute); err != nil {
		t.Fatal(err)
	}
	if verifier.calls != 2 || !strings.HasPrefix(client.Credential().Token, "ht_") {
		t.Fatal("independent verification/host role missing")
	}
	if err := client.Renew(t.Context(), time.Minute); err != nil || store.renewals != 1 {
		t.Fatal(err)
	}
	fault := appdir.HostDeviceFault{UUID: "GPU-00000001-1234-1234-1234-123456789abc", Reason: "xid_79"}
	if err := client.ReportDeviceFaults(t.Context(), []appdir.HostDeviceFault{fault}); err != nil || store.faultBy != "host-one" || store.faultAt != 1 || len(store.faults) != 1 || store.faults[0] != fault {
		t.Fatal("device fault not reported for the host's own identity", store.faults, store.faultBy, store.faultAt, err)
	}
	if err := client.ReportDeviceFaults(t.Context(), nil); err == nil {
		t.Fatal("an empty fault report was accepted")
	}
	// Plan 38 M7: the host reads and confirms its own GPU clears.
	if asked, err := client.DeviceClears(t.Context()); err != nil || len(asked) != 1 || asked[0] != fault.UUID {
		t.Fatal("device clears", asked, err)
	}
	if done, err := client.ConfirmDeviceClears(t.Context(), []string{fault.UUID}); err != nil || len(done) != 1 || len(store.confirm) != 1 {
		t.Fatal("confirm clears", done, store.confirm, err)
	}
	if _, err := client.ConfirmDeviceClears(t.Context(), nil); err == nil {
		t.Fatal("an empty confirm was accepted")
	}
	for _, token := range []string{"aw_" + strings.Repeat("a", 64), "ae_" + strings.Repeat("a", 64), "org_" + strings.Repeat("a", 64)} {
		req, _ := http.NewRequest("POST", server.URL+"/v1/host-enrollment/host-one/renew", strings.NewReader(`{"ttl_ms":60000}`))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 401 {
			t.Fatal("wrong role accepted", resp.StatusCode)
		}
	}
	// TTL is bounded before converting milliseconds to Duration (no overflow).
	req, _ := http.NewRequest("POST", server.URL+"/v1/host-enrollment/host-one/renew", strings.NewReader(`{"ttl_ms":9223372036854775807}`))
	req.Header.Set("Authorization", "Bearer "+client.Credential().Token)
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatal("overflow lease accepted", resp.StatusCode)
	}
}
func TestHostClientRefusesRedirectsOversizeAndWrongOrigins(t *testing.T) {
	for _, origin := range []string{"http://provider.test", "https://user:pass@api.test", "https://api.test/path", "https://api.test?secret=x"} {
		if _, err := NewHostClient(origin, "host-one", HostClientOptions{}); err == nil {
			t.Fatal("unsafe origin accepted")
		}
	}
	var forwarded int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded++; w.WriteHeader(200) }))
	defer other.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, 307) }))
	defer source.Close()
	c, _ := NewHostClient(source.URL, "host-one", HostClientOptions{AllowLoopback: true})
	if err := c.Renew(t.Context(), time.Minute); err == nil || forwarded != 0 {
		t.Fatal("host redirect followed")
	}
	big := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(strings.Repeat("x", (4<<20)+1))) }))
	defer big.Close()
	c, _ = NewHostClient(big.URL, "host-one", HostClientOptions{AllowLoopback: true})
	if _, err := c.Commands(t.Context()); err == nil {
		t.Fatal("oversized response accepted")
	}
	recorder := httptest.NewRecorder()
	s := &Server{}
	s.hostReply(recorder, 200, nil, appdir.ErrFenced)
	if recorder.Code != 401 {
		t.Fatal("fenced parent not refused")
	}
	var e *HostAPIError
	if !errors.As(&HostAPIError{Status: 401}, &e) {
		t.Fatal("typed refusal lost")
	}
}
