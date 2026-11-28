package appapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/appregistry"
)

// registryPushStore is the directory's credential gate (deploy:write, audit, rate).
type registryPushStore interface {
	AuthorizeRegistryPush(ctx context.Context, token, org, app string) error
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
	if err := gate.AuthorizeRegistryPush(r.Context(), bearer(r), org, app); err != nil {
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
	s.orgReply(w, http.StatusOK, credential, nil)
}
