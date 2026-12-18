package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// The model catalog's HTTP side (ADR-152 §7-§8): public reads of realtime catalog models
// beside the Model APIs listing, and the operator API that writes the catalog. Both exist only
// when the API host runs with the database catalog (SEMA_MODEL_CATALOG_DB=1).

// catalogStore is the directory's catalog (migrations 0110-0112 and 0115).
type catalogStore interface {
	SetCatalogOwnerOrg(ctx context.Context, actor, org string) error
	CreateCatalogRelease(ctx context.Context, actor string, r appdir.CatalogRelease) (appdir.CatalogRelease, error)
	CatalogRelease(ctx context.Context, id string) (appdir.CatalogRelease, error)
	UpdateCatalogRelease(ctx context.Context, actor, id string, p appdir.CatalogReleasePatch) (appdir.CatalogRelease, error)
	PutCatalogModel(ctx context.Context, actor, model string, in appdir.CatalogModelInput) error
	AddCatalogRevision(ctx context.Context, actor, model string, in appdir.CatalogRevisionInput) (appdir.CatalogRevision, error)
	PublishCatalogRevision(ctx context.Context, actor, model, rev string) (appdir.CatalogRevision, error)
	MoveCatalogAlias(ctx context.Context, actor, model, rev, reason string) error
	DeprecateCatalogRevision(ctx context.Context, actor, model, rev string, retiresAt time.Time, replacement string) error
	WithdrawCatalogModel(ctx context.Context, actor, model string, at time.Time, reason string) error
	AddCatalogPrice(ctx context.Context, actor, model, rev string, in appdir.CatalogPriceInput) (appdir.CatalogPrice, error)
	SweepCatalogLossCap(ctx context.Context, revenue appdir.CatalogRevenueReader) (appdir.CatalogLossReport, error)
	SetCatalogRevisionSamples(ctx context.Context, actor, model, rev string, samples []modelapi.Sample) error
	SeedCatalogTestModels(ctx context.Context, actor string) ([]appdir.CatalogTestModelSeed, error)
	CatalogLicenceRecords(ctx context.Context, release string) ([]appdir.CatalogLicenceRecord, error)
	RecordCatalogLicence(ctx context.Context, actor, release string, in appdir.CatalogLicenceRecordInput) (appdir.CatalogLicenceRecord, error)
	ApplyCatalogLicenceFamily(ctx context.Context, actor, release, family, decidedBy, note string) (appdir.CatalogLicenceRecord, error)
	RecordCatalogAgreement(ctx context.Context, actor, release string, in appdir.CatalogAgreementInput) (appdir.CatalogAgreement, error)
	ListLicenceFamilies(ctx context.Context) ([]appdir.CatalogLicenceFamily, error)
	ProposeLicenceRecord(ctx context.Context, actor, release string, in appdir.LicenceProposal) (appdir.CatalogLicenceRecord, error)
	ListLicenceProposals(ctx context.Context) ([]appdir.CatalogLicenceRecord, error)
	ConfirmLicenceProposal(ctx context.Context, actor string, id int64, approval appdir.LicenceApproval, note string) (appdir.CatalogLicenceRecord, error)
	RejectLicenceProposal(ctx context.Context, actor string, id int64, decidedBy, note string) (appdir.CatalogLicenceRecord, error)
	PutCatalogLicenceFamily(ctx context.Context, actor, id string, in appdir.CatalogLicenceFamily) (appdir.CatalogLicenceFamily, error)
	ApproveCatalogLicenceFamily(ctx context.Context, actor, id string, approval appdir.LicenceApproval, note string) (appdir.CatalogLicenceFamily, error)
	CatalogPublicModels(ctx context.Context) ([]modelapi.RealtimeEntry, error)
	CatalogPublicModel(ctx context.Context, ref modelapi.CatalogRef) (modelapi.RealtimeDetail, error)
}

var _ catalogStore = (*appdir.Store)(nil)

// EnableModelCatalog serves the database catalog. Model APIs must be enabled first; revenue
// may be nil until the shared ledger exists, which makes the loss cap count all cost as loss.
func (s *Server) EnableModelCatalog(revenue appdir.CatalogRevenueReader) error {
	store, ok := s.store.(catalogStore)
	if !ok || s.models == nil {
		return errors.New("appapi: the model catalog needs Model APIs and the directory catalog tables")
	}
	s.models.catalog, s.models.revenue = store, revenue
	return nil
}

// catalogPublicRoutes extend GET /v1/models and add one model's page.
func (s *Server) catalogPublicRoutes(mux *http.ServeMux) {
	mux.Handle("GET /v1/models/{owner}/{name}", s.withOrgRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ref, err := modelapi.ParseCatalogRef(r.PathValue("owner") + "/" + r.PathValue("name"))
		if err != nil {
			reply(w, http.StatusBadRequest, nil, "model must be owner/name or owner/name@YYYY-MM-DD")
			return
		}
		d, err := s.models.catalog.CatalogPublicModel(r.Context(), ref)
		if err != nil {
			s.catalogReply(w, 0, nil, err)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=60")
		reply(w, http.StatusOK, d, "")
	})))
}

// catalogListing is GET /v1/models with the database catalog: today's entries first, then the
// realtime catalog models.
func (s *Server) catalogListing(w http.ResponseWriter, r *http.Request) {
	realtime, err := s.models.catalog.CatalogPublicModels(r.Context())
	if err != nil {
		s.catalogReply(w, 0, nil, err)
		return
	}
	legacy := s.models.Catalog.Public()
	out := make([]any, 0, len(legacy)+len(realtime))
	for _, m := range legacy {
		out = append(out, m)
	}
	for _, m := range realtime {
		out = append(out, m)
	}
	w.Header().Set("Cache-Control", "public, max-age=60")
	reply(w, http.StatusOK, out, "")
}

func (s *Server) catalogOperatorRoutes(mux *http.ServeMux) {
	op := s.catalogOperator
	mux.Handle("PUT /v1/operator/catalog/org", op(s.putCatalogOrg))
	mux.Handle("POST /v1/operator/catalog/releases", op(s.createCatalogRelease))
	mux.Handle("GET /v1/operator/catalog/releases/{id}", op(s.getCatalogRelease))
	mux.Handle("PATCH /v1/operator/catalog/releases/{id}", op(s.patchCatalogRelease))
	mux.Handle("PUT /v1/operator/catalog/models/{owner}/{name}", op(s.putCatalogModel))
	mux.Handle("POST /v1/operator/catalog/models/{owner}/{name}/revisions", op(s.addCatalogRevision))
	mux.Handle("POST /v1/operator/catalog/models/{owner}/{name}/revisions/{date}/publish", op(s.publishCatalogRevision))
	mux.Handle("POST /v1/operator/catalog/models/{owner}/{name}/revisions/{date}/deprecate", op(s.deprecateCatalogRevision))
	mux.Handle("POST /v1/operator/catalog/models/{owner}/{name}/alias", op(s.moveCatalogAlias))
	mux.Handle("POST /v1/operator/catalog/models/{owner}/{name}/withdraw", op(s.withdrawCatalogModel))
	mux.Handle("POST /v1/operator/catalog/prices", op(s.addCatalogPrice))
	mux.Handle("POST /v1/operator/catalog/loss-cap/sweep", op(s.sweepCatalogLossCap))
	mux.Handle("PUT /v1/operator/catalog/models/{owner}/{name}/revisions/{date}/samples", op(s.putCatalogSamples))
	mux.Handle("POST /v1/operator/catalog/test-models/seed", op(s.seedCatalogTestModels))
	s.catalogLicenceRoutes(mux)
	s.catalogIntakeRoutes(mux, op) // Plan 39 R6
}

// catalogOperator checks the admin token before a catalog operator handler runs.
func (s *Server) catalogOperator(handle func(http.ResponseWriter, *http.Request, catalogStore)) http.Handler {
	return s.withOrgRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			s.orgReply(w, 0, nil, appdir.ErrUnauthorized)
			return
		}
		handle(w, r, s.models.catalog)
	}))
}

// catalogReply maps catalog errors; everything else goes through orgReply.
func (s *Server) catalogReply(w http.ResponseWriter, code int, data any, err error) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case errors.Is(err, appdir.ErrCatalogInvalid):
		reply(w, http.StatusBadRequest, nil, err.Error())
	case errors.Is(err, errLicenceApprovalUnset),
		errors.Is(err, appdir.ErrLicenceApprovalRequired) && s.models.licenceApproval == "":
		reply(w, http.StatusForbidden, nil, "licence approval is unavailable on this host: SEMA_LICENCE_APPROVAL_TOKEN is not set")
	case errors.Is(err, appdir.ErrLicenceApprovalRequired):
		reply(w, http.StatusForbidden, nil, err.Error()+": send it in the "+licenceApprovalHeader+" header")
	case errors.Is(err, appdir.ErrCatalogConflict), errors.Is(err, appdir.ErrCatalogNotConfigured):
		reply(w, http.StatusConflict, nil, err.Error())
	case errors.Is(err, appdir.ErrNotFound):
		reply(w, http.StatusNotFound, nil, "catalog record not found")
	default:
		s.orgReply(w, code, data, err)
	}
}
