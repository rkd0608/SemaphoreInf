package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

func TestWorkerRelayEnrollmentSignsOnlyItsOwnChallenge(t *testing.T) {
	const allocation, ref = "alloc-one", "local-fake"
	credential := "aw_" + strings.Repeat("a", 64)
	var relayed workerRelayRequest
	redeems := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redeems++
		var body struct {
			Nonce, Signature string
			Proof            string `json:"provider_proof"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		key, _ := base64.RawURLEncoding.DecodeString(relayed.PublicKey)
		sig, _ := base64.RawURLEncoding.DecodeString(body.Signature)
		q := appdir.WorkerChallenge{Allocation: allocation, ProviderRef: ref, Nonce: body.Nonce, PublicKey: relayed.PublicKey}
		if r.URL.Path != "/v1/worker-enrollment/"+allocation+"/redeem" || r.Header.Get("Authorization") != "" ||
			body.Proof != ref || !ed25519.Verify(key, q.Binding(), sig) {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"ok":false}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": appdir.WorkerCredential{Token: credential, ExpiresAt: time.Now().Add(time.Minute)}})
	}))
	defer server.Close()
	// enroll runs one relay round. The operator side reads the public key line and answers
	// with an edited copy of the challenge it would have created.
	enroll := func(prover workerProver, edit func(*appdir.WorkerChallenge), closeRelay bool) (string, error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		workerOut, operatorIn := io.Pipe()
		operatorOut, workerIn := io.Pipe()
		go func() {
			var line workerRelayRequest
			if err := json.NewDecoder(workerOut).Decode(&line); err != nil {
				return
			}
			relayed = line
			if closeRelay {
				_ = workerIn.Close()
				return
			}
			q := appdir.WorkerChallenge{
				Allocation: line.Allocation, ProviderRef: ref, Nonce: "wn_" + strings.Repeat("b", 64),
				PublicKey: line.PublicKey, ExpiresAt: time.Now().Add(time.Minute),
			}
			edit(&q)
			raw, _ := json.Marshal(q)
			_, _ = workerIn.Write(append(raw, '\n'))
		}()
		credential, err := enrollWorkerOverRelay(ctx, server.Client(), server.URL, allocation, prover, operatorOut, operatorIn)
		_ = operatorIn.Close()
		return credential.Token, err
	}
	keep := func(*appdir.WorkerChallenge) {}
	token, err := enroll(localTestProver(ref), keep, false)
	if err != nil || token != credential || redeems != 1 {
		t.Fatalf("relay enrollment: %q %v (redeems %d)", token, err, redeems)
	}
	if len(relayed.PublicKey) != base64.RawURLEncoding.EncodedLen(ed25519.PublicKeySize) || relayed.Allocation != allocation {
		t.Fatal("relay request did not carry only this allocation and public key")
	}
	refusals := map[string]func(*appdir.WorkerChallenge){
		"another key": func(q *appdir.WorkerChallenge) {
			q.PublicKey = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
		},
		"another allocation": func(q *appdir.WorkerChallenge) { q.Allocation = "alloc-two" },
		"expired":            func(q *appdir.WorkerChallenge) { q.ExpiresAt = time.Now().Add(-time.Second) },
		"another resource":   func(q *appdir.WorkerChallenge) { q.ProviderRef = "other-instance" },
		"not a nonce":        func(q *appdir.WorkerChallenge) { q.Nonce = "guessed" },
	}
	for name, edit := range refusals {
		if _, err := enroll(localTestProver(ref), edit, false); err == nil {
			t.Fatalf("worker signed a challenge with %s", name)
		}
	}
	if _, err := enroll(localTestProver(ref), keep, true); err == nil {
		t.Fatal("closed relay produced a credential")
	}
	if redeems != 1 {
		t.Fatalf("refused challenges reached redeem %d times", redeems-1)
	}
	if _, err := workerIdentityProver("local-test", ref, "https://api.example.test"); err == nil {
		t.Fatal("local-test identity accepted a hosted API")
	}
	if _, err := workerIdentityProver("ec2", ref, "https://api.example.test"); err == nil {
		t.Fatal("EC2 identity accepted a caller-chosen provider reference")
	}
}

func TestIngressCredentialsLoadFromOperatorFiles(t *testing.T) {
	dir := t.TempDir()
	authority, caPEM, keyPEM, err := ingress.GenerateAuthority(time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if _, err := workerIngressAuthority(); err == nil {
		t.Fatal("worker enrollment started without an ingress CA")
	}
	t.Setenv("SEMA_WORKER_INGRESS_CA_CERT", write("ca.pem", caPEM))
	t.Setenv("SEMA_WORKER_INGRESS_CA_KEY", write("ca-key.pem", keyPEM))
	if _, err := workerIngressAuthority(); err != nil {
		t.Fatal(err)
	}
	if client, err := gatewayIngressClient(); err != nil || client != nil {
		t.Fatal("gateway ingress should stay disabled without its files")
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := authority.IssueGateway(&key.PublicKey, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SEMA_GATEWAY_INGRESS_CA", write("gw-ca.pem", caPEM))
	t.Setenv("SEMA_GATEWAY_INGRESS_CERT", write("gw.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})))
	if _, err := gatewayIngressClient(); err == nil {
		t.Fatal("gateway ingress accepted a partial configuration")
	}
	t.Setenv("SEMA_GATEWAY_INGRESS_KEY", write("gw-key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})))
	if client, err := gatewayIngressClient(); err != nil || client == nil {
		t.Fatalf("gateway ingress credential: %v", err)
	}
}

// ADR-091: the worker enrolls itself. It claims its challenge with a proof that binds its
// allocation, its own provider resource and its key (no nonce), retries while the allocation
// is not yet enrollable, checks the challenge it is given, then redeems with a fresh proof.
func TestWorkerSelfEnrollmentClaimsThenRedeemsItsOwnChallenge(t *testing.T) {
	const allocation, ref = "alloc-one", "local-fake"
	credential := "aw_" + strings.Repeat("a", 64)
	nonce := "wn_" + strings.Repeat("b", 64)
	var claimed struct {
		PublicKey   string `json:"public_key"`
		ProviderRef string `json:"provider_ref"`
		Proof       string `json:"provider_proof"`
	}
	claims, redeems, notYet := 0, 0, 2
	edit := func(*appdir.WorkerChallenge) {}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("a self-enrolling worker sent a credential")
		}
		switch r.URL.Path {
		case "/v1/worker-enrollment/" + allocation + "/claim":
			claims++
			_ = json.NewDecoder(r.Body).Decode(&claimed)
			if notYet > 0 { // the controller has not recorded the provider reference yet
				notYet--
				w.WriteHeader(http.StatusNotFound)
				_, _ = io.WriteString(w, `{"ok":false}`)
				return
			}
			if claimed.ProviderRef != ref || claimed.Proof != ref {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"ok":false}`)
				return
			}
			q := appdir.WorkerChallenge{
				Allocation: allocation, ProviderRef: ref, Nonce: nonce,
				PublicKey: claimed.PublicKey, ExpiresAt: time.Now().Add(time.Minute),
			}
			edit(&q)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": q})
		case "/v1/worker-enrollment/" + allocation + "/redeem":
			redeems++
			var body struct {
				Nonce, Signature string
				Proof            string `json:"provider_proof"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			key, _ := base64.RawURLEncoding.DecodeString(claimed.PublicKey)
			sig, _ := base64.RawURLEncoding.DecodeString(body.Signature)
			q := appdir.WorkerChallenge{Allocation: allocation, ProviderRef: ref, Nonce: body.Nonce, PublicKey: claimed.PublicKey}
			if body.Nonce != nonce || body.Proof != ref || !ed25519.Verify(key, q.Binding(), sig) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, `{"ok":false}`)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": appdir.WorkerCredential{Token: credential}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	defer server.Close()
	enroll := func(prover workerProver) (string, error) {
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		credential, err := enrollWorkerSelf(ctx, server.Client(), server.URL, allocation, prover, time.Millisecond)
		return credential.Token, err
	}
	token, err := enroll(localTestProver(ref))
	if err != nil || token != credential || claims != 3 || redeems != 1 {
		t.Fatalf("self enrollment: %q %v (claims %d, redeems %d)", token, err, claims, redeems)
	}
	if len(claimed.PublicKey) != base64.RawURLEncoding.EncodedLen(ed25519.PublicKeySize) {
		t.Fatal("claim did not carry the worker's public key")
	}
	for name, change := range map[string]func(*appdir.WorkerChallenge){
		"another key": func(q *appdir.WorkerChallenge) {
			q.PublicKey = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{1}, 32))
		},
		"another allocation": func(q *appdir.WorkerChallenge) { q.Allocation = "alloc-two" },
		"another resource":   func(q *appdir.WorkerChallenge) { q.ProviderRef = "other-instance" },
		"not a nonce":        func(q *appdir.WorkerChallenge) { q.Nonce = "guessed" },
		"expired":            func(q *appdir.WorkerChallenge) { q.ExpiresAt = time.Now().Add(-time.Second) },
	} {
		edit = change
		if _, err := enroll(localTestProver(ref)); err == nil {
			t.Fatalf("worker redeemed a challenge with %s", name)
		}
	}
	if redeems != 1 {
		t.Fatalf("refused challenges reached redeem %d times", redeems-1)
	}
	// A refused identity is retried until the deadline, never redeemed.
	edit = func(*appdir.WorkerChallenge) {}
	if _, err := enroll(localTestProver("someone-else")); err == nil || redeems != 1 {
		t.Fatalf("a worker with another identity enrolled: %v", err)
	}
}

// R7, Plan 38 M1: the prepared worker's one slot comes only from the preflight's attested
// inventory — the platform type from the pinned profile and every attested device, in order.
func TestGPUSlotLayoutComesFromTheAttestedInventory(t *testing.T) {
	if plan := gpuSlotLayout(nil, nil); len(plan) != 1 || plan[0].slot.GPUType != "" || plan[0].slot.GPUCount != 0 || len(plan[0].gpus) != 0 {
		t.Fatalf("CPU worker layout changed: %+v", plan)
	}
	const device = "GPU-12345678-1234-1234-1234-123456789abc"
	plan := gpuSlotLayout(&workerGPUProfile{GPUType: "L40S"}, []workerGPU{{UUID: device}})
	if len(plan) != 1 || plan[0].slot.GPUType != "L40S" || plan[0].slot.GPUCount != 1 || len(plan[0].gpus) != 1 || plan[0].gpus[0] != device {
		t.Fatalf("GPU worker layout: %+v", plan)
	}
	set := []workerGPU{{UUID: "GPU-00000000-1234-1234-1234-123456789abc"}, {UUID: "GPU-00000001-1234-1234-1234-123456789abc"}}
	plan = gpuSlotLayout(&workerGPUProfile{GPUType: "H100", GPUCount: 2}, set)
	if len(plan) != 1 || plan[0].slot.GPUCount != 2 || len(plan[0].gpus) != 2 || plan[0].gpus[0] != set[0].UUID || plan[0].gpus[1] != set[1].UUID {
		t.Fatalf("multi-GPU worker layout: %+v", plan)
	}
}
