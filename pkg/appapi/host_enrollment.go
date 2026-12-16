package appapi

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"golang.org/x/time/rate"
)

type HostIdentityVerifier interface {
	VerifyHost(context.Context, appdir.HostChallenge, string) (appdir.HostIdentity, error)
}

var hostVerifierSlots = make(chan struct{}, 4)

func (s *Server) verifyHost(ctx context.Context, q appdir.HostChallenge, proof string) (appdir.HostIdentity, error) {
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case hostVerifierSlots <- struct{}{}:
		defer func() { <-hostVerifierSlots }()
	case <-call.Done():
		return appdir.HostIdentity{}, call.Err()
	default:
		return appdir.HostIdentity{}, appdir.ErrUnavailable
	}
	return s.hostIdentity.VerifyHost(call, q, proof)
}
func hostProofError(w http.ResponseWriter, err error) {
	if errors.Is(err, appdir.ErrUnauthorized) {
		reply(w, 401, nil, "host proof rejected")
		return
	}
	reply(w, 503, nil, "host identity observation unavailable")
}

type hostProfileRegistry map[string]HostIdentityVerifier

func NewHostProfileRegistry(profiles map[string]HostIdentityVerifier) (HostIdentityVerifier, error) {
	if len(profiles) < 1 || len(profiles) > 64 {
		return nil, errors.New("host enrollment requires1-64 exact profiles")
	}
	profileID := regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}:[a-f0-9]{64}$`)
	for p, v := range profiles {
		if !profileID.MatchString(p) || v == nil {
			return nil, errors.New("invalid host profile verifier")
		}
	}
	return hostProfileRegistry(maps.Clone(profiles)), nil
}
func (v hostProfileRegistry) VerifyHost(ctx context.Context, q appdir.HostChallenge, proof string) (appdir.HostIdentity, error) {
	observer := v[q.Profile]
	if observer == nil {
		return appdir.HostIdentity{}, errors.New("host profile has no qualified observer")
	}
	return observer.VerifyHost(ctx, q, proof)
}

type hostManagementStore interface {
	HostClaimTarget(context.Context, string, string, appdir.HostInventory) (appdir.HostChallenge, error)
	NewHostChallenge(context.Context, appdir.HostChallenge) (appdir.HostChallenge, error)
	ReadHostChallenge(context.Context, string, string) (appdir.HostChallenge, error)
	RedeemHostChallenge(context.Context, appdir.HostChallenge, appdir.HostIdentity, appdir.HostInventory, string, time.Duration) (appdir.HostCredential, error)
	HostForToken(context.Context, string) (appdir.Member, int64, error)
	RenewHost(context.Context, string, time.Duration) error
	HostCommands(context.Context, string) ([]appdir.HostAssignment, error)
	HostAssignmentPlan(context.Context, string, string, int64) (appdir.HostWorkPlan, error)
	DelegateHostAssignment(context.Context, string, string, int64, string) (appdir.WorkerCredential, error)
	RecordHostAssignmentStarted(context.Context, appdir.Member, appdir.HostAssignment) error
	ConfirmHostAssignmentReleased(context.Context, appdir.Member, appdir.HostAssignment, appdir.HostCleanupResult) error
	ReportHostDeviceFaults(context.Context, appdir.Member, string, int64, []appdir.HostDeviceFault) error
}

// Host endpoints are absent until explicitly configured with exact-profile
// independent observers. The API process key is never sent to a host or tenant.
func (s *Server) EnableHostEnrollment(verifier HostIdentityVerifier) error {
	if verifier == nil || len(s.secretKey) != 32 || s.objects == nil || s.workerIngress == nil {
		return errors.New("host enrollment needs observer, process key, object storage and allocation ingress")
	}
	if _, ok := s.store.(hostManagementStore); !ok {
		return errors.New("host management store unavailable")
	}
	if _, ok := s.store.(workerEnrollmentStore); !ok {
		return errors.New("allocation enrollment unavailable")
	}
	s.hostIdentity = verifier
	return nil
}

func (s *Server) hostCredential(domain string, binding []byte, prefix string) string {
	m := hmac.New(sha256.New, s.secretKey)
	m.Write([]byte(domain + "\x00"))
	m.Write(binding)
	return prefix + hex.EncodeToString(m.Sum(nil))
}

func (s *Server) hostReply(w http.ResponseWriter, status int, data any, err error) {
	switch {
	case errors.Is(err, appdir.ErrFenced), errors.Is(err, appdir.ErrUnauthorized):
		reply(w, 401, nil, "current host authority required")
	case errors.Is(err, appdir.ErrUnavailable):
		reply(w, 503, nil, "host dispatch temporarily unavailable")
	case errors.Is(err, appdir.ErrInvalid):
		reply(w, 400, nil, "invalid host request")
	default:
		s.preparationReply(w, status, data, err)
	}
}

func (s *Server) hostEnrollmentRoutes(mux *http.ServeMux, store hostManagementStore) {
	claims := rate.NewLimiter(20, 40)
	const root = "/v1/host-enrollment/{host}"
	mux.HandleFunc("POST "+root+"/claim", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var b struct {
			PublicKey   string               `json:"public_key"`
			ProviderRef string               `json:"provider_ref"`
			Proof       string               `json:"provider_proof"`
			Inventory   appdir.HostInventory `json:"inventory"`
		}
		if !decodeOrgBody(r, &b) || len(workerKey(b.PublicKey)) != ed25519.PublicKeySize || b.Proof == "" || len(b.Proof) > 16<<10 {
			reply(w, 400, nil, "valid host key, proof and inventory required")
			return
		}
		if !claims.Allow() {
			reply(w, 429, nil, "host enrollment rate exceeded")
			return
		}
		q, err := store.HostClaimTarget(r.Context(), r.PathValue("host"), b.PublicKey, b.Inventory)
		if err != nil {
			s.hostReply(w, 0, nil, err)
			return
		}
		if q.Ref != b.ProviderRef {
			reply(w, 401, nil, "host proof rejected")
			return
		}
		if _, err := s.verifyHost(r.Context(), q, b.Proof); err != nil {
			hostProofError(w, err)
			return
		}
		q, err = store.NewHostChallenge(r.Context(), q)
		s.hostReply(w, 201, q, err)
	})
	mux.HandleFunc("POST "+root+"/redeem", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var b struct {
			Nonce     string               `json:"nonce"`
			Signature string               `json:"signature"`
			Proof     string               `json:"provider_proof"`
			TTLMillis int64                `json:"ttl_ms"`
			Inventory appdir.HostInventory `json:"inventory"`
		}
		if !decodeOrgBody(r, &b) || !opaqueOrgID(b.Nonce, "hn_") || len(b.Proof) < 1 || len(b.Proof) > 16<<10 || b.TTLMillis < 1000 || b.TTLMillis > 300000 {
			reply(w, 400, nil, "valid host redemption required")
			return
		}
		if !claims.Allow() {
			reply(w, 429, nil, "host enrollment rate exceeded")
			return
		}
		q, err := store.ReadHostChallenge(r.Context(), r.PathValue("host"), b.Nonce)
		if err != nil {
			s.hostReply(w, 0, nil, err)
			return
		}
		sig, err := base64.RawURLEncoding.Strict().DecodeString(b.Signature)
		key := workerKey(q.PublicKey)
		if err != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, q.Binding(), sig) || q.InventorySHA256 != b.Inventory.Digest() {
			reply(w, 401, nil, "host proof rejected")
			return
		}
		identity, err := s.verifyHost(r.Context(), q, b.Proof)
		if err != nil {
			hostProofError(w, err)
			return
		}
		token := s.hostCredential("sema-host-token-v1", q.Binding(), appdir.HostTokenPrefix)
		credential, err := store.RedeemHostChallenge(r.Context(), q, identity, b.Inventory, token, time.Duration(b.TTLMillis)*time.Millisecond)
		s.hostReply(w, 200, credential, err)
	})
	// Every management operation resolves a live, host-only credential. Allocation,
	// operator and customer tokens cannot cross this role boundary.
	withHost := func(next func(http.ResponseWriter, *http.Request, appdir.Member, int64)) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			m, epoch, err := store.HostForToken(r.Context(), bearer(r))
			if err != nil {
				s.hostReply(w, 0, nil, err)
				return
			}
			if m.ID != r.PathValue("host") {
				reply(w, 401, nil, "current host credential required")
				return
			}
			next(w, r, m, epoch)
		}
	}
	mux.HandleFunc("POST "+root+"/renew", withHost(func(w http.ResponseWriter, r *http.Request, _ appdir.Member, _ int64) {
		var b struct {
			TTLMillis int64 `json:"ttl_ms"`
		}
		if !decodeOrgBody(r, &b) || b.TTLMillis < 1000 || b.TTLMillis > 300000 {
			reply(w, 400, nil, "valid host lease required")
			return
		}
		err := store.RenewHost(r.Context(), bearer(r), time.Duration(b.TTLMillis)*time.Millisecond)
		s.hostReply(w, 200, nil, err)
	}))
	mux.HandleFunc("GET "+root+"/commands", withHost(func(w http.ResponseWriter, r *http.Request, _ appdir.Member, _ int64) {
		out, err := store.HostCommands(r.Context(), bearer(r))
		s.hostReply(w, 200, out, err)
	}))
	mux.HandleFunc("POST "+root+"/assignments/{allocation}/delegate", withHost(func(w http.ResponseWriter, r *http.Request, _ appdir.Member, _ int64) {
		var b struct {
			Epoch int64 `json:"epoch"`
		}
		if !decodeOrgBody(r, &b) || b.Epoch < 1 {
			reply(w, 400, nil, "assignment epoch required")
			return
		}
		plan, err := store.HostAssignmentPlan(r.Context(), bearer(r), r.PathValue("allocation"), b.Epoch)
		if err != nil {
			s.hostReply(w, 0, nil, err)
			return
		}
		binding := []byte(fmt.Sprintf("%s\x00%d\x00%s\x00%d\x00%s", plan.Assignment.Host, plan.Assignment.HostEpoch, plan.Assignment.Allocation, plan.Assignment.Epoch, plan.SpecSHA256))
		workerToken := s.hostCredential("sema-host-child-v1", binding, "aw_")
		credential, err := store.DelegateHostAssignment(r.Context(), bearer(r), plan.Assignment.Allocation, plan.Assignment.Epoch, workerToken)
		s.hostReply(w, 200, struct {
			Plan       appdir.HostWorkPlan     `json:"plan"`
			Credential appdir.WorkerCredential `json:"credential"`
		}{plan, credential}, err)
	}))
	mux.HandleFunc("POST "+root+"/started", withHost(func(w http.ResponseWriter, r *http.Request, m appdir.Member, epoch int64) {
		var a appdir.HostAssignment
		if !decodeOrgBody(r, &a) || a.Host != m.ID || a.HostEpoch != epoch {
			reply(w, 400, nil, "current assignment required")
			return
		}
		err := store.RecordHostAssignmentStarted(r.Context(), m, a)
		s.hostReply(w, 200, nil, err)
	}))
	mux.HandleFunc("POST "+root+"/released", withHost(func(w http.ResponseWriter, r *http.Request, m appdir.Member, epoch int64) {
		var b struct {
			Assignment appdir.HostAssignment    `json:"assignment"`
			Cleanup    appdir.HostCleanupResult `json:"cleanup"`
		}
		if !decodeOrgBody(r, &b) || b.Assignment.Host != m.ID || b.Assignment.HostEpoch != epoch {
			reply(w, 400, nil, "current cleanup evidence required")
			return
		}
		err := store.ConfirmHostAssignmentReleased(r.Context(), m, b.Assignment, b.Cleanup)
		s.hostReply(w, 200, nil, err)
	}))
	// Plan 38 M4: the host reports GPUs that faulted; each is quarantined and fails its replica.
	mux.HandleFunc("POST "+root+"/device-faults", withHost(func(w http.ResponseWriter, r *http.Request, m appdir.Member, epoch int64) {
		var b struct {
			Faults []appdir.HostDeviceFault `json:"faults"`
		}
		if !decodeOrgBody(r, &b) || len(b.Faults) == 0 || len(b.Faults) > 16 {
			reply(w, 400, nil, "device faults required")
			return
		}
		err := store.ReportHostDeviceFaults(r.Context(), m, m.ID, epoch, b.Faults)
		s.hostReply(w, 200, nil, err)
	}))
	// Plan 38 M7: the host reads which of its GPUs an operator is returning to service, and
	// confirms each once it no longer excuses that GPU from cleanup.
	clears, ok := store.(deviceClearHostStore)
	if !ok {
		return
	}
	mux.HandleFunc("GET "+root+"/device-clears", withHost(func(w http.ResponseWriter, r *http.Request, m appdir.Member, epoch int64) {
		devices, err := clears.HostDeviceClears(r.Context(), m, m.ID, epoch)
		s.hostReply(w, 200, map[string][]string{"devices": devices}, err)
	}))
	mux.HandleFunc("POST "+root+"/device-clears", withHost(func(w http.ResponseWriter, r *http.Request, m appdir.Member, epoch int64) {
		var b struct {
			Devices []string `json:"devices"`
		}
		if !decodeOrgBody(r, &b) || len(b.Devices) == 0 || len(b.Devices) > 16 {
			reply(w, 400, nil, "devices required")
			return
		}
		cleared, err := clears.ConfirmHostDeviceClears(r.Context(), m, m.ID, epoch, b.Devices)
		s.hostReply(w, 200, map[string][]string{"cleared": cleared}, err)
	}))
}
