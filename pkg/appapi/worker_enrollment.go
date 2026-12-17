package appapi

import (
	"context"
	"crypto/ed25519"
	"crypto/subtle"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"maps"
	"net/http"
	"strings"
	"time"

	"golang.org/x/time/rate"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
	"github.com/semaphoreinf/platform/pkg/workerlink"
)

type WorkerIdentityVerifier interface {
	VerifyWorker(context.Context, appdir.WorkerChallenge, string) (appdir.WorkerRoute, error)
}

type workerIdentityRegistry map[string]WorkerIdentityVerifier

type workerProfileRegistry map[string]WorkerIdentityVerifier

// NewWorkerProfileRegistry supports several accounts, zones, images and GPU shapes from
// the same provider. Only the ledger's exact immutable launch identity selects a verifier.
func NewWorkerProfileRegistry(profiles map[string]WorkerIdentityVerifier) (WorkerIdentityVerifier, error) {
	if len(profiles) == 0 || len(profiles) > 64 {
		return nil, errors.New("worker profile registry requires 1-64 profiles")
	}
	for profile, verifier := range profiles {
		provider, digest, ok := strings.Cut(profile, ":")
		if !ok || provider == "" || digest == "" || len(profile) > 512 || verifier == nil {
			return nil, errors.New("invalid worker profile registration")
		}
	}
	return workerProfileRegistry(maps.Clone(profiles)), nil
}
func (v workerProfileRegistry) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	verifier := v[q.ProfileID]
	if verifier == nil {
		return appdir.WorkerRoute{}, errors.New("allocation launch profile has no registered observer")
	}
	return verifier.VerifyWorker(ctx, q, proof)
}

// NewWorkerIdentityRegistry selects evidence verification from the allocation's
// recorded launch profile. The worker supplies only the proof for that verifier.
func NewWorkerIdentityRegistry(byProvider map[string]WorkerIdentityVerifier) (WorkerIdentityVerifier, error) {
	if len(byProvider) == 0 {
		return nil, errors.New("appapi: worker identity registry requires a verifier")
	}
	for provider, verifier := range byProvider {
		if provider == "" || strings.Contains(provider, ":") || strings.TrimSpace(provider) != provider || verifier == nil {
			return nil, errors.New("appapi: invalid worker identity registration")
		}
	}
	return workerIdentityRegistry(maps.Clone(byProvider)), nil
}

func (v workerIdentityRegistry) VerifyWorker(ctx context.Context, q appdir.WorkerChallenge, proof string) (appdir.WorkerRoute, error) {
	provider, profile, ok := strings.Cut(q.ProfileID, ":")
	verifier := v[provider]
	if !ok || profile == "" || verifier == nil {
		return appdir.WorkerRoute{}, errors.New("worker allocation has no registered identity verifier")
	}
	return verifier.VerifyWorker(ctx, q, proof)
}

type workerEnrollmentStore interface {
	WorkerClaimTarget(context.Context, string) (appdir.WorkerChallenge, error)
	NewWorkerChallenge(context.Context, string, string) (appdir.WorkerChallenge, error)
	WorkerChallenge(context.Context, string, string) (appdir.WorkerChallenge, error)
	RedeemWorkerChallenge(context.Context, appdir.WorkerChallenge, appdir.WorkerRoute) (appdir.WorkerCredential, error)
	WorkerArtifactAccess(context.Context, string, string) (appdir.WorkerArtifactInput, error)
	MarkWorkerArtifactGrantsIssued(context.Context, string, string) error
	RecordWorkerArtifactVerification(context.Context, string, string, appdir.ArtifactPreparationResult) error
	RecordWorkerWeightProgress(context.Context, string, string, int64, int64) error
	RecordWorkerImagePull(context.Context, string, string, string) error
	JoinPreparedWorker(context.Context, string, string, string, time.Duration) (appdir.PreparedWorker, error)
	PreparedWorkerStatus(context.Context, string) (appdir.PreparedWorkerStatus, error)
}

// replicaStartsStore is optional: it reads every recorded start of an allocation's replicas.
type replicaStartsStore interface {
	PreparedWorkerStarts(context.Context, string) (map[string][]appdir.ReplicaStart, error)
}

type WorkerArtifactDelivery struct {
	appdir.WorkerArtifactInput
	Grants []appartifact.ObjectGrant `json:"grants"`
}

// Worker claims accepted per second, with a burst for a fleet booting at once.
const (
	workerClaimsPerSecond = 20
	workerClaimBurst      = 40
)

// workerIngressLifetime bounds each certificate, including refreshes within the same epoch.
const workerIngressLifetime = 12 * time.Hour

// PreparedWorkerJoin is the join response: the epoch credential and its ingress certificate.
type PreparedWorkerJoin struct {
	appdir.PreparedWorker
	IngressCertificate []byte   `json:"ingress_certificate"`
	IngressCA          []byte   `json:"ingress_ca"`
	LinkGateways       []string `json:"link_gateways,omitempty"`
}

// EnableWorkerLinkGateways configures the operator-owned destinations advertised on join.
// Call it before serving the enrollment API.
func (s *Server) EnableWorkerLinkGateways(addresses []string) error {
	if (s.workerIdentity == nil && s.hostIdentity == nil) || s.workerIngress == nil {
		return errors.New("appapi: gateway link addresses require worker enrollment and ingress")
	}
	gateways, err := workerlink.ValidateGateways(addresses)
	if err != nil {
		return err
	}
	if len(gateways) == 0 {
		return errors.New("appapi: at least one gateway link address is required")
	}
	s.workerLinkGateways = gateways
	return nil
}

// EnableWorkerIngress installs the ingress CA that signs each worker epoch's certificate.
func (s *Server) EnableWorkerIngress(authority *ingress.Authority) error {
	if authority == nil {
		return errors.New("appapi: worker ingress requires an authority")
	}
	s.workerIngress = authority
	return nil
}

func (s *Server) EnableWorkerEnrollment(verifier WorkerIdentityVerifier) error {
	if _, ok := s.store.(workerEnrollmentStore); !ok || s.objects == nil || verifier == nil {
		return errors.New("appapi: worker enrollment requires hosted object storage and an identity verifier")
	}
	s.workerIdentity = verifier
	return nil
}

func (s *Server) workerEnrollmentRoutes(mux *http.ServeMux, store workerEnrollmentStore) {
	const root = "/v1/worker-enrollment/{allocation}"
	// ADR-091: a worker claims its own challenge with a provider proof, so nothing has to relay
	// for it. Claims are bounded per server; a malformed proof costs no outbound call.
	claims := rate.NewLimiter(rate.Limit(workerClaimsPerSecond), workerClaimBurst)
	mux.HandleFunc("POST "+root+"/claim", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.workerIdentity == nil {
			reply(w, http.StatusServiceUnavailable, nil, "individual worker enrollment is disabled")
			return
		}
		var body struct {
			PublicKey   string `json:"public_key"`
			ProviderRef string `json:"provider_ref"`
			Proof       string `json:"provider_proof"`
		}
		if !decodeOrgBody(r, &body) || len(workerKey(body.PublicKey)) != ed25519.PublicKeySize ||
			body.ProviderRef == "" || len(body.Proof) == 0 || len(body.Proof) > 16<<10 {
			reply(w, http.StatusBadRequest, nil, "public key, provider reference and provider proof required")
			return
		}
		if !claims.Allow() {
			w.Header().Set("Retry-After", "1")
			reply(w, http.StatusTooManyRequests, nil, "too many worker claims; retry")
			return
		}
		ctx := r.Context()
		target, err := store.WorkerClaimTarget(ctx, r.PathValue("allocation"))
		if err != nil {
			s.preparationReply(w, 0, nil, err)
			return
		}
		// The proof binds the allocation, its recorded resource and this key, with no nonce:
		// it can never redeem an issued challenge, whose binding always has one.
		target.PublicKey = body.PublicKey
		if subtle.ConstantTimeCompare([]byte(body.ProviderRef), []byte(target.ProviderRef)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "worker proof rejected")
			return
		}
		if _, err := s.workerIdentity.VerifyWorker(ctx, target, body.Proof); err != nil {
			reply(w, http.StatusUnauthorized, nil, "worker proof rejected")
			return
		}
		q, err := store.NewWorkerChallenge(ctx, target.Allocation, body.PublicKey)
		if err == nil && q.ProviderRef != target.ProviderRef {
			err = appdir.ErrStateConflict // the allocation changed between the proof and the challenge
		}
		s.preparationReply(w, http.StatusCreated, q, err)
	})
	mux.HandleFunc("POST "+root+"/challenge", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return
		}
		var body struct {
			PublicKey string `json:"public_key"`
		}
		if !decodeOrgBody(r, &body) || len(workerKey(body.PublicKey)) != ed25519.PublicKeySize {
			reply(w, http.StatusBadRequest, nil, "valid worker public key required")
			return
		}
		q, err := store.NewWorkerChallenge(r.Context(), r.PathValue("allocation"), body.PublicKey)
		s.preparationReply(w, http.StatusCreated, q, err)
	})
	// The operator reads one allocation's lifecycle: states, timestamps, deadlines and codes.
	mux.HandleFunc("GET "+root+"/status", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return
		}
		status, err := store.PreparedWorkerStatus(r.Context(), r.PathValue("allocation"))
		s.preparationReply(w, http.StatusOK, status, err)
	})
	// The operator reads every recorded start of the allocation's replicas, recycle steps
	// included, when the store keeps them (plan 24 B1).
	if starts, ok := store.(replicaStartsStore); ok {
		mux.HandleFunc("GET "+root+"/starts", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
				reply(w, http.StatusUnauthorized, nil, "operator credential required")
				return
			}
			out, err := starts.PreparedWorkerStarts(r.Context(), r.PathValue("allocation"))
			s.preparationReply(w, http.StatusOK, out, err)
		})
	}
	mux.HandleFunc("POST "+root+"/redeem", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if s.workerIdentity == nil {
			reply(w, http.StatusServiceUnavailable, nil, "individual worker enrollment is disabled")
			return
		}
		var body struct {
			Nonce     string `json:"nonce"`
			Signature string `json:"signature"`
			Proof     string `json:"provider_proof"`
		}
		if !decodeOrgBody(r, &body) || !opaqueOrgID(body.Nonce, "wn_") || len(body.Proof) == 0 || len(body.Proof) > 16<<10 {
			reply(w, http.StatusBadRequest, nil, "valid worker proof required")
			return
		}
		ctx := r.Context()
		q, err := store.WorkerChallenge(ctx, r.PathValue("allocation"), body.Nonce)
		if err != nil {
			s.preparationReply(w, 0, nil, err)
			return
		}
		public := workerKey(q.PublicKey)
		sig, err := base64.RawURLEncoding.Strict().DecodeString(body.Signature)
		if err != nil || len(public) != ed25519.PublicKeySize || !ed25519.Verify(public, q.Binding(), sig) {
			reply(w, http.StatusUnauthorized, nil, "worker proof rejected")
			return
		}
		route, err := s.workerIdentity.VerifyWorker(ctx, q, body.Proof)
		if err != nil {
			reply(w, http.StatusUnauthorized, nil, "worker proof rejected")
			return
		}
		credential, err := store.RedeemWorkerChallenge(ctx, q, route)
		s.preparationReply(w, http.StatusOK, credential, err)
	})
	// The enrollment credential starts each agent epoch; the epoch credential drives the agent API.
	// Each epoch gets a fresh ingress certificate bound to it, so the join needs the ingress CA.
	mux.HandleFunc("POST "+root+"/join", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			Address   string `json:"address"`
			TTLMillis int64  `json:"ttl_ms"`
			CSR       []byte `json:"ingress_csr"`
		}
		if !decodeOrgBody(r, &body) || body.Address == "" || len(body.Address) > 253 {
			reply(w, http.StatusBadRequest, nil, "worker address and lease required")
			return
		}
		ttl := time.Duration(body.TTLMillis) * time.Millisecond
		if ttl < time.Second || ttl > 5*time.Minute {
			reply(w, http.StatusBadRequest, nil, "worker lease must be between 1s and 5m")
			return
		}
		if s.workerIngress == nil {
			reply(w, http.StatusServiceUnavailable, nil, "worker ingress authority is not configured")
			return
		}
		// Check key possession before starting an epoch the worker could not serve.
		if csr, err := x509.ParseCertificateRequest(body.CSR); err != nil || csr.CheckSignature() != nil {
			reply(w, http.StatusBadRequest, nil, "valid worker ingress key request required")
			return
		}
		ctx := r.Context()
		allocation := r.PathValue("allocation")
		worker, err := store.JoinPreparedWorker(ctx, allocation, bearer(r), body.Address, ttl)
		if err != nil {
			s.preparationReply(w, 0, nil, err)
			return
		}
		cert, err := s.workerIngress.IssueWorker(body.CSR, ingress.WorkerIdentity(allocation, worker.Member.Epoch), workerIngressLifetime)
		s.preparationReply(w, http.StatusOK, PreparedWorkerJoin{
			PreparedWorker: worker, IngressCertificate: cert, IngressCA: s.workerIngress.CA(), LinkGateways: s.workerLinkGateways,
		}, err)
	})
	mux.HandleFunc("POST "+root+"/artifacts", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ctx := r.Context()
		input, err := store.WorkerArtifactAccess(ctx, r.PathValue("allocation"), bearer(r))
		if err != nil {
			s.preparationReply(w, 0, nil, err)
			return
		}
		spec, err := appspec.Parse(input.Spec)
		if err != nil {
			s.preparationReply(w, 0, nil, appdir.ErrArtifactUnprepared)
			return
		}
		if spec.Artifacts == nil {
			if input.ArtifactSHA256 != "" {
				s.preparationReply(w, 0, nil, appdir.ErrStateConflict)
				return
			}
			err = store.MarkWorkerArtifactGrantsIssued(ctx, input.Allocation, bearer(r))
			s.preparationReply(w, http.StatusOK, WorkerArtifactDelivery{WorkerArtifactInput: input}, err)
			return
		}
		lookup, _ := store.(placementCopyLookup)
		objects, err := s.workerArtifactStore(ctx, lookup, input)
		if err != nil {
			s.preparationReply(w, 0, nil, err)
			return
		}
		grants, err := objects.DownloadGrantsUntil(ctx, input.Organization, input.App, *spec.Artifacts, input.ExpiresAt)
		if err == nil {
			err = store.MarkWorkerArtifactGrantsIssued(ctx, input.Allocation, bearer(r))
		}
		s.preparationReply(w, http.StatusOK, WorkerArtifactDelivery{WorkerArtifactInput: input, Grants: grants}, err)
	})
	// The worker reports how far its weight download has come so status can show it.
	mux.HandleFunc("POST "+root+"/artifacts/progress", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			DownloadedBytes int64 `json:"downloaded_bytes"`
			TotalBytes      int64 `json:"total_bytes"`
		}
		if !decodeOrgBody(r, &body) {
			reply(w, http.StatusBadRequest, nil, "valid weight download progress required")
			return
		}
		err := store.RecordWorkerWeightProgress(r.Context(), r.PathValue("allocation"), bearer(r), body.DownloadedBytes, body.TotalBytes)
		s.preparationReply(w, http.StatusOK, nil, err)
	})
	// The worker reports the image pull it runs beside the weight download (ADR-150).
	mux.HandleFunc("POST "+root+"/image_pull", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var body struct {
			State string `json:"state"`
		}
		if !decodeOrgBody(r, &body) {
			reply(w, http.StatusBadRequest, nil, "valid image pull state required")
			return
		}
		err := store.RecordWorkerImagePull(r.Context(), r.PathValue("allocation"), bearer(r), body.State)
		s.preparationReply(w, http.StatusOK, nil, err)
	})
	mux.HandleFunc("POST "+root+"/artifacts/verified", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var result appdir.ArtifactPreparationResult
		if !decodeOrgBody(r, &result) {
			reply(w, http.StatusBadRequest, nil, "valid artifact verification result required")
			return
		}
		err := store.RecordWorkerArtifactVerification(r.Context(), r.PathValue("allocation"), bearer(r), result)
		s.preparationReply(w, http.StatusOK, nil, err)
	})
}

func workerKey(encoded string) ed25519.PublicKey {
	if len(encoded) != base64.RawURLEncoding.EncodedLen(ed25519.PublicKeySize) {
		return nil
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return nil
	}
	return raw
}
