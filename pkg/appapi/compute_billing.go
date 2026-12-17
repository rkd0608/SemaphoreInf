package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"time"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// computeBillingStore is the operator side of GPU-second charging (Plan 39 B8): the versioned
// customer price list and each organization's charging start.
type computeBillingStore interface {
	AddGPUPrice(ctx context.Context, p appdir.GPUPrice) (appdir.GPUPrice, error)
	GPUPrices(ctx context.Context) ([]appdir.GPUPrice, error)
	SetComputeBilling(ctx context.Context, org string, from *time.Time) error
}

func (s *Server) computeBillingRoutes(mux *http.ServeMux) {
	mux.Handle("GET /v1/operator/gpu-prices", s.withOrgRequestID(http.HandlerFunc(s.listGPUPrices)))
	mux.Handle("POST /v1/operator/gpu-prices", s.withOrgRequestID(http.HandlerFunc(s.addGPUPrice)))
	mux.Handle("PUT /v1/operator/orgs/{org}/compute-billing", s.withOrgRequestID(http.HandlerFunc(s.setComputeBilling)))
}

// computeBillingOperator checks the admin token and that the store can charge GPU time.
func (s *Server) computeBillingOperator(w http.ResponseWriter, r *http.Request) (computeBillingStore, bool) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		s.orgReply(w, http.StatusOK, nil, appdir.ErrUnauthorized)
		return nil, false
	}
	store, ok := s.orgs.(computeBillingStore)
	if !ok {
		reply(w, http.StatusNotFound, nil, "compute billing is not available")
		return nil, false
	}
	return store, true
}

func (s *Server) listGPUPrices(w http.ResponseWriter, r *http.Request) {
	store, ok := s.computeBillingOperator(w, r)
	if !ok {
		return
	}
	prices, err := store.GPUPrices(r.Context())
	s.computeBillingReply(w, http.StatusOK, map[string]any{"prices": prices}, err)
}

// addGPUPrice is POST /v1/operator/gpu-prices: {"gpu_type", "micros_per_gpu_hour",
// "cost_micros_per_gpu_hour", "effective_from", "note"}. The price must keep a 40% gross margin
// over the reviewed cost and may not start in the past.
func (s *Server) addGPUPrice(w http.ResponseWriter, r *http.Request) {
	store, ok := s.computeBillingOperator(w, r)
	if !ok {
		return
	}
	var body appdir.GPUPrice
	if !decodeOrgBody(r, &body) || body.ID != "" {
		reply(w, http.StatusBadRequest, nil, "body must be {gpu_type, micros_per_gpu_hour, cost_micros_per_gpu_hour, effective_from, note}")
		return
	}
	if body.EffectiveFrom.IsZero() {
		body.EffectiveFrom = time.Now()
	}
	price, err := store.AddGPUPrice(r.Context(), body)
	s.computeBillingReply(w, http.StatusCreated, price, err)
}

// setComputeBilling is PUT /v1/operator/orgs/{org}/compute-billing: {"from": RFC 3339} starts
// charging the organization's GPU time then (now or later, after notice); {"from": null} stops.
func (s *Server) setComputeBilling(w http.ResponseWriter, r *http.Request) {
	store, ok := s.computeBillingOperator(w, r)
	if !ok {
		return
	}
	var body struct {
		From *time.Time `json:"from"`
	}
	if !decodeOrgBody(r, &body) {
		reply(w, http.StatusBadRequest, nil, `body must be {"from": RFC 3339 time} or {"from": null}`)
		return
	}
	err := store.SetComputeBilling(r.Context(), r.PathValue("org"), body.From)
	s.computeBillingReply(w, http.StatusOK, map[string]any{"from": body.From}, err)
}

func (s *Server) computeBillingReply(w http.ResponseWriter, code int, data any, err error) {
	switch {
	case errors.Is(err, appdir.ErrGPUPriceInvalid), errors.Is(err, appdir.ErrComputeBillingInvalid):
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusBadRequest, nil, err.Error())
	case errors.Is(err, appdir.ErrGPUPriceExists):
		w.Header().Set("Cache-Control", "no-store")
		reply(w, http.StatusConflict, nil, err.Error())
	default:
		s.orgReply(w, code, data, err)
	}
}
