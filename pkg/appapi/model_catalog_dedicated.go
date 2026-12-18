package appapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// Dedicated copies of catalog revisions (Plan 39 R5b): POST /v1/orgs/{org}/apps:from-catalog.
// Served only after EnableCatalogDedicated (SEMA_CATALOG_DEDICATED=1), on top of the database
// catalog; off by default.

type catalogCopyStore interface {
	DeployCatalogCopy(ctx context.Context, token, org string, in appdir.CatalogCopyInput) (appdir.CatalogCopy, error)
}

var _ catalogCopyStore = (*appdir.Store)(nil)

var (
	codeLicenceAgreementRequired = ErrorCode{"licence_agreement_required", http.StatusForbidden, "The model's licence needs a recorded agreement with the licensor before it can be deployed dedicated.", "Use the playground, or ask Semafore about the agreement."}
	codeLicenceNonCommercial     = ErrorCode{"licence_non_commercial", http.StatusForbidden, "The model's licence forbids commercial use, so it cannot be deployed dedicated.", "Use the playground, or pick a model whose licence allows commercial use."}
	codeLicenceUnderReview       = ErrorCode{"licence_under_review", http.StatusForbidden, "The model's licence is still being reviewed, so it cannot be deployed dedicated yet.", "Use the playground until the review is recorded."}
	codeCatalogCopyNameTaken     = ErrorCode{"catalog_copy_name_taken", http.StatusConflict, "The app name already holds an app that is not a copy of this model revision.", "Choose another app name."}
	codePaidAccountRequired      = ErrorCode{"paid_account_required", http.StatusPaymentRequired, "Dedicated deploys are for organizations that have added credit.", "Add credit in the console, then deploy again."}
	codeCatalogCopyUnsupported   = ErrorCode{"catalog_copy_unsupported", http.StatusUnprocessableEntity, "This catalog model cannot be copied into another organization yet.", "Use the hosted API on the model instead."}
)

// EnableCatalogDedicated serves apps:from-catalog. The database catalog must be on.
func (s *Server) EnableCatalogDedicated() error {
	store, ok := s.store.(catalogCopyStore)
	if !ok || s.models == nil || s.models.catalog == nil {
		return errors.New("appapi: dedicated catalog copies need the database model catalog")
	}
	s.models.dedicated = store
	return nil
}

func (s *Server) catalogDedicatedRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/orgs/{org}/apps:from-catalog", func(w http.ResponseWriter, r *http.Request) {
		var in appdir.CatalogCopyInput
		if !decodeOrgBody(r, &in) {
			reply(w, http.StatusBadRequest, nil, "body must be {ref, app_name, replicas}")
			return
		}
		out, err := s.models.dedicated.DeployCatalogCopy(r.Context(), bearer(r), r.PathValue("org"), in)
		status := http.StatusOK
		if out.Created {
			status = http.StatusCreated
		}
		s.catalogCopyReply(w, status, out, err)
	})
}

func (s *Server) catalogCopyReply(w http.ResponseWriter, status int, data any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case errors.Is(err, appdir.ErrCatalogCopyAgreementRequired):
		replyCode(w, codeLicenceAgreementRequired, nil, "this model's licence needs a recorded agreement before a dedicated deploy")
	case errors.Is(err, appdir.ErrCatalogCopyNonCommercial):
		replyCode(w, codeLicenceNonCommercial, nil, "this model's licence is non-commercial; it is available in the playground only")
	case errors.Is(err, appdir.ErrCatalogCopyUnderReview):
		replyCode(w, codeLicenceUnderReview, nil, "this model's licence is under review; it is available in the playground only")
	case errors.Is(err, appdir.ErrCatalogCopyNameTaken):
		replyCode(w, codeCatalogCopyNameTaken, nil, "that app name is already in use")
	case errors.Is(err, appdir.ErrCatalogCopyPayingOnly):
		replyCode(w, codePaidAccountRequired, nil, "dedicated deploys need a paying organization; add credit first")
	case errors.Is(err, appdir.ErrCatalogCopyUnsupported):
		replyCode(w, codeCatalogCopyUnsupported, nil, "this model cannot be deployed as a dedicated copy yet")
	case errors.Is(err, appdir.ErrNotFound):
		reply(w, http.StatusNotFound, nil, "model or revision not found")
	default:
		s.orgReply(w, status, data, err)
	}
}
