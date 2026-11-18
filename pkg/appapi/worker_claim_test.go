package appapi

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

var issuedNonce = "wn_" + strings.Repeat("ab", 32)

// claimStore is the enrollment store for one running allocation, recorded as provider
// resource "i-worker". It issues one challenge at a time, as the database does.
type claimStore struct {
	workerEnrollmentStore
	mu        sync.Mutex
	issued    []appdir.WorkerChallenge
	draining  bool
	challenge bool
}

func (c *claimStore) WorkerClaimTarget(_ context.Context, id string) (appdir.WorkerChallenge, error) {
	if id != "alloc-1" || c.draining {
		return appdir.WorkerChallenge{}, appdir.ErrNotFound
	}
	return appdir.WorkerChallenge{
		Allocation: id, ProviderRef: "i-worker", ProfileID: "ec2:p", ExpiresAt: time.Now().Add(time.Minute),
	}, nil
}

func (c *claimStore) NewWorkerChallenge(_ context.Context, id, key string) (appdir.WorkerChallenge, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.challenge {
		return appdir.WorkerChallenge{}, appdir.ErrStateConflict
	}
	c.challenge = true
	q := appdir.WorkerChallenge{
		Allocation: id, ProviderRef: "i-worker", Nonce: issuedNonce, PublicKey: key,
		ExpiresAt: time.Now().Add(2 * time.Minute), ProfileID: "ec2:p",
	}
	c.issued = append(c.issued, q)
	return q, nil
}

func (c *claimStore) WorkerChallenge(_ context.Context, id, nonce string) (appdir.WorkerChallenge, error) {
	for _, q := range c.issued {
		if q.Allocation == id && q.Nonce == nonce {
			return q, nil
		}
	}
	return appdir.WorkerChallenge{}, appdir.ErrUnauthorized
}

func (c *claimStore) RedeemWorkerChallenge(context.Context, appdir.WorkerChallenge, appdir.WorkerPrivateRoute) (appdir.WorkerCredential, error) {
	return appdir.WorkerCredential{Token: "aw_credential"}, nil
}

// bindingVerifier accepts a proof that is exactly the binding it was asked to check, signed
// by the instance named in the challenge, and records each binding it was asked about.
type bindingVerifier struct{ seen []string }

func (v *bindingVerifier) VerifyWorker(_ context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerPrivateRoute, error) {
	v.seen = append(v.seen, string(q.Binding()))
	if proof != "i-worker:"+string(q.Binding()) {
		return appdir.WorkerPrivateRoute{}, errors.New("proof rejected")
	}
	return appdir.WorkerPrivateRoute{}, nil
}

func TestWorkerClaimsItsOwnChallengeWithAProviderProof(t *testing.T) {
	store := &claimStore{}
	verifier := &bindingVerifier{}
	s := &Server{adminToken: strings.Repeat("a", 32), workerIdentity: verifier, log: slog.Default()}
	mux := http.NewServeMux()
	s.workerEnrollmentRoutes(mux, store)
	public, private, _ := ed25519.GenerateKey(nil)
	key := base64.RawURLEncoding.EncodeToString(public)
	claim := func(t *testing.T, allocation string, body map[string]string) (int, appdir.WorkerChallenge) {
		t.Helper()
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/worker-enrollment/"+allocation+"/claim", bytes.NewReader(raw)))
		var env struct{ Data appdir.WorkerChallenge }
		_ = json.Unmarshal(w.Body.Bytes(), &env)
		return w.Code, env.Data
	}
	target := appdir.WorkerChallenge{Allocation: "alloc-1", ProviderRef: "i-worker", PublicKey: key}
	proof := "i-worker:" + string(target.Binding())
	good := map[string]string{"public_key": key, "provider_ref": "i-worker", "provider_proof": proof}

	for name, tc := range map[string]struct {
		allocation string
		body       map[string]string
		want       int
	}{
		"bad key":               {"alloc-1", map[string]string{"public_key": "x", "provider_ref": "i-worker", "provider_proof": proof}, 400},
		"no proof":              {"alloc-1", map[string]string{"public_key": key, "provider_ref": "i-worker"}, 400},
		"unknown":               {"alloc-9", good, 404},
		"another resource":      {"alloc-1", map[string]string{"public_key": key, "provider_ref": "i-other", "provider_proof": proof}, 401},
		"forged proof":          {"alloc-1", map[string]string{"public_key": key, "provider_ref": "i-worker", "provider_proof": "i-other:x"}, 401},
		"proof for another key": {"alloc-1", map[string]string{"public_key": base64.RawURLEncoding.EncodeToString(make([]byte, 32)), "provider_ref": "i-worker", "provider_proof": proof}, 401},
	} {
		if code, _ := claim(t, tc.allocation, tc.body); code != tc.want {
			t.Errorf("%s: HTTP %d, want %d", name, code, tc.want)
		}
	}
	if len(store.issued) != 0 {
		t.Fatal("a refused claim issued a challenge")
	}
	code, q := claim(t, "alloc-1", good)
	if code != http.StatusCreated || q.Nonce != issuedNonce || q.PublicKey != key || q.ProviderRef != "i-worker" {
		t.Fatalf("claim: HTTP %d %+v", code, q)
	}
	// The claim binding has no nonce, so it can never be an issued challenge's binding.
	if want := string(target.Binding()); verifier.seen[len(verifier.seen)-1] != want || strings.Contains(want, "wn_") {
		t.Fatalf("claim verified the wrong binding: %q", verifier.seen[len(verifier.seen)-1])
	}
	if code, _ := claim(t, "alloc-1", good); code != http.StatusConflict {
		t.Fatalf("a second claim while a challenge is open: HTTP %d", code)
	}
	// The claim proof cannot redeem: redeem needs a proof bound to the issued nonce.
	redeem := func(providerProof string) int {
		raw, _ := json.Marshal(map[string]string{
			"nonce": q.Nonce, "signature": base64.RawURLEncoding.EncodeToString(ed25519.Sign(private, q.Binding())),
			"provider_proof": providerProof,
		})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/v1/worker-enrollment/alloc-1/redeem", bytes.NewReader(raw)))
		return w.Code
	}
	if code := redeem(proof); code != http.StatusUnauthorized {
		t.Fatalf("the claim proof redeemed the challenge: HTTP %d", code)
	}
	if code := redeem("i-worker:" + string(q.Binding())); code != http.StatusOK {
		t.Fatalf("redeem with the nonce-bound proof: HTTP %d", code)
	}
	store.draining = true
	if code, _ := claim(t, "alloc-1", good); code != http.StatusNotFound {
		t.Fatalf("a draining allocation accepted a claim: HTTP %d", code)
	}
}
