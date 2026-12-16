package appapi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkerIngressClientRenewsInEpochAndRetainsWorkingCertificateOnFailure(t *testing.T) {
	authority, ca, _, err := ingress.GenerateAuthority(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	front, _ := ingress.NewWorker(1, func(context.Context, string, int64) error { return nil })
	member := appdir.Member{ID: "allocation", Kind: appdir.KindAgent, Epoch: 7, TTL: time.Minute}
	renewals, leases := 0, 0
	bad := false
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req agentRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		switch r.URL.Path {
		case "/v1/worker-enrollment/allocation/join":
			var body struct {
				CSR []byte `json:"ingress_csr"`
			} // decode via request field already read
			body.CSR = req.IngressCSR
			if r.Header.Get("Authorization") != "Bearer aw_test" {
				t.Error("join credential")
			}
			cert, err := authority.IssueWorker(body.CSR, ingress.WorkerIdentity(member.ID, member.Epoch), time.Hour)
			if err != nil {
				t.Error(err)
				return
			}
			reply(w, 200, PreparedWorkerJoin{PreparedWorker: appdir.PreparedWorker{Member: member, AgentToken: "ae_" + strings.Repeat("a", 64)}, IngressCertificate: cert, IngressCA: authority.CA()}, "")
		case "/v1/agent/renew":
			if r.Header.Get("Authorization") != "Bearer ae_"+strings.Repeat("a", 64) || req.Member.Epoch != 7 {
				t.Error("renewal not epoch authenticated")
			}
			leases++
			if len(req.IngressCSR) == 0 {
				reply(w, 200, nil, "")
				return
			}
			renewals++
			cert, err := authority.IssueWorker(req.IngressCSR, ingress.WorkerIdentity(member.ID, member.Epoch), 12*time.Hour)
			if err != nil {
				t.Error(err)
				return
			}
			if bad {
				cert = []byte("malformed")
			}
			reply(w, 200, workerIngressRenewal{Certificate: cert, CA: authority.CA()}, "")
		default:
			t.Error("unexpected request", r.URL.Path)
		}
	}))
	defer api.Close()
	client, err := NewPreparedWorkerClientWith(api.URL, member.ID, "aw_test", PreparedWorkerOptions{Ingress: front})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.Join(t.Context(), member.Kind, member.ID, "127.0.0.1", member.TTL)
	if err != nil {
		t.Fatal(err)
	}
	old, _, identity, _ := front.LinkCredential()
	if err := client.Renew(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	if renewals != 0 {
		t.Fatal("renewed before retry window")
	}
	client.renewAt = time.Now().Add(-time.Second)
	bad = true
	if err := client.Renew(t.Context(), m); err == nil {
		t.Fatal("malformed renewal accepted")
	}
	unchanged, _, _, _ := front.LinkCredential()
	if unchanged != old {
		t.Fatal("failed renewal discarded working certificate")
	}
	bad = false
	if err := client.Renew(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	next, _, nextIdentity, _ := front.LinkCredential()
	if next == old || identity != nextIdentity || client.member.Epoch != 7 || renewals != 2 || leases != 3 {
		t.Fatal("renewal changed authority or failed to retry")
	}
	if err := client.Renew(t.Context(), appdir.Member{ID: m.ID, Kind: m.Kind, Epoch: 6, TTL: m.TTL}); err == nil {
		t.Fatal("stale renewal accepted")
	}
	// A fresh gateway TLS handshake must see the replacement certificate for the same epoch.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, err := authority.IssueGateway(&key.PublicKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	private, _ := x509.MarshalPKCS8PrivateKey(key)
	gateway, err := ingress.NewGatewayClient(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}))
	if err != nil {
		t.Fatal(err)
	}
	defer gateway.Close()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "renewed") }))
	server.TLS = front.TLSConfig()
	server.StartTLS()
	defer server.Close()
	config := gateway.TLSConfig(identity)
	config.ServerName = "worker.test" // force httptest to use GetCertificate rather than its fallback fixture
	conn, err := tls.Dial("tcp", strings.TrimPrefix(server.URL, "https://"), config)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if !conn.ConnectionState().PeerCertificates[0].Equal(next.Leaf) {
		t.Fatal("fresh TLS handshake did not use renewed certificate")
	}
}

type ingressAuthStore struct {
	preparedWorkerStore
	member appdir.Member
}

func (s ingressAuthStore) PreparedWorkerForToken(_ context.Context, token string) (appdir.Member, error) {
	if token != "ae_good" {
		return appdir.Member{}, appdir.ErrUnauthorized
	}
	return s.member, nil
}
func (s ingressAuthStore) PreparedWorkers() appdir.PreparedWorkerDirectory {
	return appdir.PreparedWorkerDirectory{}
}

func TestWorkerIngressRenewalRejectsUnauthenticatedAndMismatchedRequests(t *testing.T) {
	m := appdir.Member{ID: "allocation", Kind: appdir.KindAgent, Epoch: 7, TTL: time.Minute}
	authority, _, _, err := ingress.GenerateAuthority(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server := &Server{workerIngress: authority}
	for _, tc := range []struct {
		name, token string
		member      appdir.Member
		csr         []byte
		status      int
	}{
		{"credential", "wrong", m, nil, 401},
		{"other epoch", "ae_good", appdir.Member{ID: m.ID, Kind: m.Kind, Epoch: 8, TTL: m.TTL}, nil, 403},
		{"other allocation", "ae_good", appdir.Member{ID: "other", Kind: m.Kind, Epoch: m.Epoch, TTL: m.TTL}, nil, 403},
		{"invalid CSR", "ae_good", m, []byte("bad"), 400},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(agentRequest{Member: tc.member, IngressCSR: tc.csr})
			req := httptest.NewRequest(http.MethodPost, "/v1/agent/renew", strings.NewReader(string(raw)))
			req.Header.Set("Authorization", "Bearer "+tc.token)
			rec := httptest.NewRecorder()
			server.preparedAgentCall(rec, req, ingressAuthStore{member: m}, "renew")
			if rec.Code != tc.status {
				t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
			}
		})
	}
}

// Exercise the production handler and client together against a real directory.
func TestPgWorkerIngressRenewalThroughAPI(t *testing.T) {
	store, dsn := pilotTestStoreWithDSN(t)
	files, err := filepath.Glob("../../infra/migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	var migrations []string
	for _, file := range files {
		if filepath.Base(file) >= "0010" {
			migrations = append(migrations, file)
		}
	}
	if err := store.Migrate(t.Context(), migrations...); err != nil {
		t.Fatal(err)
	}
	owner, _, err := store.IssueLocalIdentity(t.Context(), "renewal-owner", "renewal@example.test")
	if err != nil {
		t.Fatal(err)
	}
	org, err := store.CreateOrganization(t.Context(), owner, "renewal")
	if err != nil {
		t.Fatal(err)
	}
	spec, proof := preparedEchoSpec(t, []byte("unused"))
	spec.Artifacts = nil
	raw, _ := json.Marshal(spec)
	digest, err := spec.Digest()
	if err != nil {
		t.Fatal(err)
	}
	deployed, err := store.DeployOrgAppWithImageProof(t.Context(), owner, org.ID, spec.Name, raw, digest, nil, &proof)
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	_, err = db.Exec(t.Context(), `INSERT INTO app_allocations(allocation_id,cluster,app,spec_sha256,provider_ref,state,controller_id,controller_epoch,org_id,org_revision_id) VALUES ('renewal-allocation','test',$1,$2,'test-provider','running','test-controller',1,$3,$4)`, spec.Name, digest, org.ID, deployed.ActiveRevision)
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := store.NewWorkerChallenge(t.Context(), "renewal-allocation", "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	worker, err := store.RedeemWorkerChallenge(t.Context(), challenge, appdir.WorkerRoute{})
	if err != nil {
		t.Fatal(err)
	}
	authority, _, _, err := ingress.GenerateAuthority(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	server, err := New(store, admin, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := server.EnableWorkerIngress(authority); err != nil {
		t.Fatal(err)
	}
	// Enrollment routes are normally enabled by the provider/object-store setup. This
	// artifact-free fixture mounts the same handlers without an object-store dependency.
	mux := http.NewServeMux()
	server.workerEnrollmentRoutes(mux, store)
	server.agentRoutes(mux)
	api := httptest.NewServer(mux)
	defer api.Close()
	front, _ := ingress.NewWorker(1, func(context.Context, string, int64) error { return nil })
	client, err := NewPreparedWorkerClientWith(api.URL, "renewal-allocation", worker.Token, PreparedWorkerOptions{Ingress: front})
	if err != nil {
		t.Fatal(err)
	}
	m, err := client.Join(t.Context(), appdir.KindAgent, "renewal-allocation", "127.0.0.1", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	before, _, identity, _ := front.LinkCredential()
	token := client.agent.token
	// Renewal must use the epoch credential after bootstrap enrollment has expired.
	if _, err := db.Exec(t.Context(), `UPDATE app_worker_enrollment SET credential_expires_at=clock_timestamp()-interval '1 second' WHERE allocation_id=$1`, m.ID); err != nil {
		t.Fatal(err)
	}
	client.renewAt = time.Now().Add(-time.Second)
	if err := client.Renew(t.Context(), m); err != nil {
		t.Fatal(err)
	}
	after, _, nextIdentity, _ := front.LinkCredential()
	if after == before || identity != nextIdentity || client.agent.token != token || client.member.Epoch != m.Epoch {
		t.Fatal("renewal failed or changed epoch authority")
	}
	_, err = db.Exec(t.Context(), `UPDATE app_allocations SET release_requested_at=clock_timestamp() WHERE allocation_id=$1`, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	client.renewAt = time.Now().Add(-time.Second)
	if err := client.Renew(t.Context(), m); !errors.Is(err, appdir.ErrFenced) {
		t.Fatalf("release-requested API renewal: %v", err)
	}
	retained, _, _, _ := front.LinkCredential()
	if retained != after {
		t.Fatal("refused renewal changed the installed credential")
	}
}
