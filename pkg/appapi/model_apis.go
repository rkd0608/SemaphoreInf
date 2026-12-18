package appapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/modelapi"
)

// Model APIs (docs/plan/model-apis.md): the catalog, the organization's prepaid credit, card
// top-ups and the speech endpoint. Credit is held before the engine is called and charged only
// when the whole response was delivered; a failed or cancelled request costs nothing.

// creditStore is the directory's credit ledger (migration 0096).
type creditStore interface {
	CreditAccount(ctx context.Context, token, org string) (appdir.CreditAccount, error)
	CreditEntries(ctx context.Context, token, org string) ([]appdir.CreditEntry, error)
	SetCreditLimit(ctx context.Context, token, org string, limit *int64) (appdir.CreditAccount, error)
	AuthorizeCreditPurchase(ctx context.Context, token, org string, amount int64) error
	GrantCredit(ctx context.Context, org string, amount int64, ref string) (bool, error)
	ReserveCredit(ctx context.Context, token, org string, req appdir.CreditRequest) (appdir.CreditHold, error)
	CommitCreditHold(ctx context.Context, hold appdir.CreditHold, audio time.Duration) error
	ReleaseCreditHold(ctx context.Context, hold appdir.CreditHold, audio time.Duration) error
}

// ModelAPIs configures the catalog, the engine proxy and, optionally, Stripe top-ups.
type ModelAPIs struct {
	Catalog *modelapi.Catalog
	Proxy   modelapi.Proxy
	Stripe  *modelapi.Stripe
}

type modelAPIs struct {
	ModelAPIs
	credit creditStore
	// catalog is the database model catalog (ADR-152), nil unless EnableModelCatalog ran.
	catalog catalogStore
	revenue appdir.CatalogRevenueReader
	// licenceApproval is the user's licence approval token (SEMA_LICENCE_APPROVAL_TOKEN); ""
	// leaves licence approvals unavailable.
	licenceApproval string
	// dedicated serves apps:from-catalog, nil unless EnableCatalogDedicated ran.
	dedicated catalogCopyStore
}

// EnableModelAPIs adds the Model APIs routes. The directory store must hold the credit ledger.
func (s *Server) EnableModelAPIs(cfg ModelAPIs) error {
	credit, ok := s.store.(creditStore)
	if !ok || cfg.Catalog == nil || s.orgs == nil {
		return errors.New("appapi: Model APIs need organizations, a model catalog and the directory credit ledger")
	}
	s.models = &modelAPIs{ModelAPIs: cfg, credit: credit}
	return nil
}

// billingView is the console's billing account.
type billingView struct {
	appdir.CreditAccount
	CheckoutEnabled bool  `json:"checkout_enabled"`
	MinTopUpMicros  int64 `json:"min_topup_micros"`
	MaxTopUpMicros  int64 `json:"max_topup_micros"`
	// The console's realtime fields (Plan 39 R5b), only while the playground is enabled.
	*appdir.RealtimeBillingStatus
}

// realtimeBillingStore reads the console's realtime billing fields.
type realtimeBillingStore interface {
	RealtimeBillingStatus(ctx context.Context, token, org string) (appdir.RealtimeBillingStatus, error)
}

func (m *modelAPIs) billing(a appdir.CreditAccount) billingView {
	return billingView{CreditAccount: a, CheckoutEnabled: m.Stripe != nil, MinTopUpMicros: modelapi.MinTopUpMicros, MaxTopUpMicros: modelapi.MaxTopUpMicros}
}

// modelOrgRoutes are the console's routes under /v1/orgs/{org}.
func (s *Server) modelOrgRoutes(mux *http.ServeMux) {
	m := s.models
	mux.HandleFunc("GET /v1/orgs/{org}/models", func(w http.ResponseWriter, r *http.Request) {
		_, err := m.credit.CreditAccount(r.Context(), bearer(r), r.PathValue("org"))
		s.orgReply(w, http.StatusOK, m.Catalog.Public(), err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/models/{model}", func(w http.ResponseWriter, r *http.Request) {
		_, err := m.credit.CreditAccount(r.Context(), bearer(r), r.PathValue("org"))
		model, ok := m.Catalog.Model(r.PathValue("model"))
		if err == nil && !ok {
			err = appdir.ErrNotFound
		}
		s.orgReply(w, http.StatusOK, model.Public(), err)
	})
	mux.HandleFunc("POST /v1/orgs/{org}/models/{model}/speech", func(w http.ResponseWriter, r *http.Request) {
		s.speech(w, r, r.PathValue("org"), r.PathValue("model"))
	})
	mux.HandleFunc("GET /v1/orgs/{org}/billing", func(w http.ResponseWriter, r *http.Request) {
		a, err := m.credit.CreditAccount(r.Context(), bearer(r), r.PathValue("org"))
		view := m.billing(a)
		if rt, ok := m.credit.(realtimeBillingStore); ok && err == nil && s.playground != nil {
			status, rerr := rt.RealtimeBillingStatus(r.Context(), bearer(r), r.PathValue("org"))
			if rerr != nil {
				err = rerr
			}
			view.RealtimeBillingStatus = &status
		}
		s.orgReply(w, http.StatusOK, view, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/billing/charges", func(w http.ResponseWriter, r *http.Request) {
		if p, ok := m.credit.(interface {
			CreditEntriesPage(context.Context, string, string, string) (appdir.CreditEntriesPage, error)
		}); ok {
			page, err := p.CreditEntriesPage(r.Context(), bearer(r), r.PathValue("org"), r.URL.Query().Get("cursor"))
			s.orgReply(w, http.StatusOK, page, err)
			return
		}
		entries, err := m.credit.CreditEntries(r.Context(), bearer(r), r.PathValue("org"))
		s.orgReply(w, http.StatusOK, map[string]any{"charges": entries}, err)
	})
	mux.HandleFunc("PUT /v1/orgs/{org}/billing/limit", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Limit json.RawMessage `json:"monthly_limit_micros"`
		}
		var limit *int64
		if !decodeOrgBody(r, &body) || len(body.Limit) == 0 || json.Unmarshal(body.Limit, &limit) != nil {
			reply(w, http.StatusBadRequest, nil, "monthly_limit_micros must be a whole number of micro-USD or null")
			return
		}
		a, err := m.credit.SetCreditLimit(r.Context(), bearer(r), r.PathValue("org"), limit)
		s.orgReply(w, http.StatusOK, m.billing(a), err)
	})
	mux.HandleFunc("POST /v1/orgs/{org}/billing/checkout", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Amount int64 `json:"amount_micros"`
		}
		if !decodeOrgBody(r, &body) || !modelapi.ValidTopUp(body.Amount) {
			reply(w, http.StatusBadRequest, nil, "amount_micros must be whole cents from $5 to $1,000")
			return
		}
		if m.Stripe == nil {
			reply(w, http.StatusServiceUnavailable, nil, "card payments are not set up on this deployment")
			return
		}
		org := r.PathValue("org")
		if err := m.credit.AuthorizeCreditPurchase(r.Context(), bearer(r), org, body.Amount); err != nil {
			s.orgReply(w, 0, nil, err)
			return
		}
		// Stripe idempotency keys are account-wide: scope the browser's key to this organization.
		idempotency := r.Header.Get("Idempotency-Key")
		if idempotency != "" {
			if len(idempotency) > 128 {
				reply(w, http.StatusBadRequest, nil, "Idempotency-Key must be at most 128 characters")
				return
			}
			idempotency = "topup:" + org + ":" + idempotency
		}
		url, err := m.Stripe.Checkout(r.Context(), org, body.Amount, idempotency)
		if err != nil {
			s.log.ErrorContext(r.Context(), "stripe checkout failed", "org", org, "error", err)
			reply(w, http.StatusBadGateway, nil, "the payment page could not be opened; retry shortly")
			return
		}
		s.orgReply(w, http.StatusOK, map[string]string{"url": url}, nil)
	})
}

// modelPublicRoutes are the customer API (an organization key) and the Stripe webhook.
func (s *Server) modelPublicRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if s.models.catalog != nil {
			s.catalogListing(w, r)
			return
		}
		w.Header().Set("Cache-Control", "public, max-age=60")
		reply(w, http.StatusOK, s.models.Catalog.Public(), "")
	})
	if s.models.catalog != nil {
		s.catalogPublicRoutes(mux)
		s.catalogOperatorRoutes(mux)
	}
	mux.Handle("POST /v1/audio/speech", s.withOrgRequestID(s.organizationAuth(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.speech(w, r, "", "")
	}))))
	mux.HandleFunc("POST /v1/billing/stripe/webhook", s.stripeWebhook)
}

// speech runs one billed request. org and pathModel are empty on the public route, where the
// key names the organization and the body names the model.
func (s *Server) speech(w http.ResponseWriter, r *http.Request, org, pathModel string) {
	m := s.models
	w.Header().Set("Cache-Control", "no-store")
	req, model, characters, err := modelapi.DecodeSpeech(r.Body, m.Catalog, pathModel)
	var bad *modelapi.RequestError
	if errors.As(err, &bad) {
		reply(w, bad.Status, nil, bad.Message)
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	hold, err := m.credit.ReserveCredit(r.Context(), bearer(r), org, appdir.CreditRequest{
		Model: model.ID, Characters: characters, AmountMicros: model.CostMicros(characters),
	})
	if err != nil {
		s.orgReply(w, 0, nil, err)
		return
	}
	// Stop delivery before its reservation can be reclaimed by another request.
	// The remaining minute is reserved for bounded settlement, even on disconnect.
	ctx, cancel := context.WithDeadline(r.Context(), hold.ExpiresAt.Add(-time.Minute))
	defer cancel()
	result, err := m.Proxy.Speech(ctx, w, model, req)
	settle, outcome := m.credit.ReleaseCreditHold, "not_charged"
	if result.Delivered {
		settle, outcome = m.credit.CommitCreditHold, "charged"
	}
	if settleErr := settle(r.Context(), hold, result.Audio); settleErr != nil {
		s.log.ErrorContext(r.Context(), "model request not settled; its hold expires and is released",
			"org", hold.Org, "model", model.ID, "hold", hold.ID, "outcome", outcome, "error", settleErr)
	}
	s.log.InfoContext(r.Context(), "model request", "org", hold.Org, "model", model.ID, "characters", characters,
		"audio_ms", result.Audio.Milliseconds(), "outcome", outcome, "amount_micros", hold.AmountMicros)
	if errors.Is(err, modelapi.ErrUpstream) {
		s.log.WarnContext(r.Context(), "model engine unavailable", "model", model.ID, "error", err)
		status, message := http.StatusBadGateway, "the model is not reachable right now; you were not charged"
		var refused *modelapi.UpstreamError
		if errors.As(err, &refused) {
			switch refused.Status {
			case http.StatusTooManyRequests:
				status, message = http.StatusTooManyRequests, "the model is busy; retry shortly; you were not charged"
			case http.StatusServiceUnavailable:
				status, message = http.StatusServiceUnavailable, "the model is temporarily unavailable; retry shortly; you were not charged"
			case http.StatusUnprocessableEntity:
				status, message = http.StatusBadRequest, "the model rejected the request; check input, voice and language; you were not charged"
			}
			if status == http.StatusTooManyRequests || status == http.StatusServiceUnavailable {
				w.Header().Set("Retry-After", strconv.Itoa(refused.RetryAfter))
			}
		}
		reply(w, status, nil, message)
	}
}

func (s *Server) stripeWebhook(w http.ResponseWriter, r *http.Request) {
	m := s.models
	if m.Stripe == nil {
		http.NotFound(w, r)
		return
	}
	payload, err := io.ReadAll(io.LimitReader(r.Body, modelapi.MaxWebhookBody))
	if err != nil {
		reply(w, http.StatusBadRequest, nil, "unreadable body")
		return
	}
	payment, ok, err := m.Stripe.ParseWebhook(payload, r.Header.Get("Stripe-Signature"))
	if err != nil {
		s.log.WarnContext(r.Context(), "stripe webhook rejected", "error", err)
		reply(w, http.StatusBadRequest, nil, "invalid signature or event")
		return
	}
	if ok {
		added, err := m.credit.GrantCredit(r.Context(), payment.Org, payment.Amount, payment.Ref)
		if errors.Is(err, appdir.ErrNotFound) {
			// An event for an organization this deployment does not hold: acknowledge, never retry.
			s.log.ErrorContext(r.Context(), "stripe payment for an unknown organization", "org", payment.Org, "ref", payment.Ref)
		} else if err != nil {
			s.log.ErrorContext(r.Context(), "stripe credit not granted; Stripe will retry", "org", payment.Org, "ref", payment.Ref, "error", err)
			reply(w, http.StatusInternalServerError, nil, "retry")
			return
		} else {
			s.log.InfoContext(r.Context(), "stripe credit", "org", payment.Org, "ref", payment.Ref, "amount_micros", payment.Amount, "added", added)
		}
	}
	reply(w, http.StatusOK, nil, "")
}
