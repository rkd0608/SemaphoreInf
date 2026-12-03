package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// registryPushStore is the directory's credential gate (deploy:write, audit, rate).
type registryPushStore interface {
	AuthorizeRegistryPush(ctx context.Context, token, org, app string) error
	BeginRegistryPush(context.Context, string, string, string) (appdir.RegistryAccess, error)
	RecordRegistryPushExpiry(context.Context, string, string, string, time.Time) error
}

// registryStorageStore supplies the per-organization storage cap and the apps that count
// toward it (ADR-118 §6).
type registryStorageStore interface {
	OrgRegistryStorage(ctx context.Context, org string) (appdir.OrgRegistryStorage, error)
	SetOrgRegistryLimit(ctx context.Context, org string, maxBytes int64) error
}

// checkRegistryStorage refuses a push credential once the organization's repositories hold its
// cap. It applies only to issuers that can read usage (ECR); a local test registry has no cap.
// When usage cannot be read, issuance refuses rather than letting an unbounded push through.
func (s *Server) checkRegistryStorage(ctx context.Context, org string) (int, string) {
	reader, ok := s.registry.(appregistry.UsageReader)
	if !ok {
		return 0, ""
	}
	store, ok := s.orgs.(registryStorageStore)
	if !ok {
		return http.StatusServiceUnavailable, "the registry storage cap cannot be checked; try again"
	}
	storage, err := store.OrgRegistryStorage(ctx, org)
	if err != nil {
		s.log.Error("reading the registry storage cap failed", "org", org, "error", err)
		return http.StatusServiceUnavailable, "the registry storage cap cannot be checked; try again"
	}
	limit := storage.MaxBytes
	if limit == 0 {
		limit = appregistry.DefaultOrgStorageBytes
	}
	used, err := reader.OrgStorageBytes(ctx, org, storage.Apps)
	if err != nil {
		s.log.Error("reading registry storage failed", "org", org, "error", err)
		return http.StatusServiceUnavailable, "the registry storage cap cannot be checked; try again"
	}
	if used >= limit {
		return http.StatusConflict, fmt.Sprintf("the organization's images use %.1f GiB of its %.1f GiB registry storage; delete apps you no longer need, or ask Semaphore to raise the limit",
			float64(used)/(1<<30), float64(limit)/(1<<30))
	}
	return 0, ""
}

// EnableRegistryPush turns on platform-registry push credentials and the deploy-time check that
// an organization deploys only its own platform-registry images (ADR-118).
func (s *Server) EnableRegistryPush(issuer appregistry.Issuer, layout appregistry.Layout) error {
	if s.orgs == nil || issuer == nil {
		return errors.New("appapi: registry push requires the organization API and an issuer")
	}
	if _, ok := s.orgs.(registryPushStore); !ok {
		return errors.New("appapi: registry push requires the directory store")
	}
	if _, err := layout.Repository("org_check", "check"); err != nil {
		return err
	}
	s.registry, s.registryLayout = issuer, &layout
	return nil
}

// issueRegistryCredential is POST /v1/orgs/{org}/apps/{app}/registry-credentials. The response
// carries a password once; it is never cached or logged.
func (s *Server) issueRegistryCredential(w http.ResponseWriter, r *http.Request) {
	org, app := r.PathValue("org"), r.PathValue("app")
	gate, _ := s.orgs.(registryPushStore)
	if err := s.orgs.AuthorizeArtifactAccess(r.Context(), bearer(r), org, app, true); err != nil {
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	if status, message := s.checkRegistryStorage(r.Context(), org); status != 0 {
		w.Header().Set("Cache-Control", "no-store")
		reply(w, status, nil, message)
		return
	}
	access, err := gate.BeginRegistryPush(r.Context(), bearer(r), org, app)
	if err != nil {
		s.orgReply(w, http.StatusOK, nil, err)
		return
	}
	credential, err := s.registry.Issue(r.Context(), org, app)
	if err != nil {
		s.log.Error("registry credential issuance failed", "org", org, "app", app, "error", err)
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusBadGateway, nil, "the platform registry could not issue a credential; try again")
		return
	}
	if err := gate.RecordRegistryPushExpiry(r.Context(), org, app, access.ID, credential.ExpiresAt); err != nil {
		s.fail(w, err)
		return
	}
	if access.ID != "" && (credential.ExpiresAt.After(access.ExpiresAt) || !credential.ExpiresAt.After(time.Now())) {
		reply(w, http.StatusBadGateway, nil, "registry issuer returned an invalid credential lifetime")
		return
	}
	s.orgReply(w, http.StatusOK, credential, nil)
}

// setOrgRegistryLimit is PUT /v1/operator/orgs/{org}/registry-limit: {"max_bytes": n}, 0 returns
// the organization to the platform default.
func (s *Server) setOrgRegistryLimit(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		s.orgReply(w, http.StatusOK, nil, appdir.ErrUnauthorized)
		return
	}
	store, ok := s.orgs.(registryStorageStore)
	if !ok {
		reply(w, http.StatusNotFound, nil, "registry limits are not available")
		return
	}
	var body struct {
		MaxBytes *int64 `json:"max_bytes"`
	}
	if !decodeOrgBody(r, &body) || body.MaxBytes == nil || *body.MaxBytes < 0 {
		reply(w, http.StatusBadRequest, nil, "max_bytes must be 0 (platform default) or a positive byte count")
		return
	}
	err := store.SetOrgRegistryLimit(r.Context(), r.PathValue("org"), *body.MaxBytes)
	s.orgReply(w, http.StatusOK, map[string]int64{"max_bytes": *body.MaxBytes}, err)
}
