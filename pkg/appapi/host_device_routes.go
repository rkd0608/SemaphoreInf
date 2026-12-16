package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"

	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// GPU health operations (Plan 38 M7). An operator lists GPUs out of service and asks the host to
// return one; the host confirms after it stops excusing that GPU from cleanup.

type deviceHealthOperatorStore interface {
	UnhealthyHostDevices(context.Context) ([]appdir.HostDeviceHealth, error)
	RequestHostDeviceClear(ctx context.Context, host, uuid, operator, reason string) (appdir.HostDeviceHealth, error)
}

type deviceClearHostStore interface {
	HostDeviceClears(context.Context, appdir.Member, string, int64) ([]string, error)
	ConfirmHostDeviceClears(context.Context, appdir.Member, string, int64, []string) ([]string, error)
}

func (s *Server) deviceHealthOperatorRoutes(mux *http.ServeMux, store deviceHealthOperatorStore) {
	operator := func(next http.HandlerFunc) http.Handler {
		return s.withOrgRequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
				reply(w, http.StatusUnauthorized, nil, "operator credential required")
				return
			}
			next(w, r)
		}))
	}
	mux.Handle("GET /v1/operator/gpu-devices", operator(func(w http.ResponseWriter, r *http.Request) {
		devices, err := store.UnhealthyHostDevices(r.Context())
		if err != nil {
			s.fail(w, err)
			return
		}
		reply(w, http.StatusOK, map[string]any{"devices": devices}, "")
	}))
	mux.Handle("POST /v1/operator/hosts/{host}/gpus/{uuid}/clear", operator(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Operator string `json:"operator"`
			Reason   string `json:"reason"`
		}
		if !decodeOrgBody(r, &body) {
			reply(w, http.StatusBadRequest, nil, "operator and reason required")
			return
		}
		device, err := store.RequestHostDeviceClear(r.Context(), r.PathValue("host"), r.PathValue("uuid"), body.Operator, body.Reason)
		switch {
		case err == nil:
			s.log.InfoContext(r.Context(), "operator asked to return a GPU to service", "host", device.Host, "gpu", device.UUID, "operator", body.Operator)
			reply(w, http.StatusAccepted, device, "")
		case errors.Is(err, appdir.ErrInvalid):
			reply(w, http.StatusBadRequest, nil, "name the operator (letters, digits, . _ @ + -) and give a one-line reason")
		case errors.Is(err, appdir.ErrNotFound):
			reply(w, http.StatusNotFound, nil, "GPU not found on that host")
		case errors.Is(err, appdir.ErrStateConflict):
			reply(w, http.StatusConflict, nil, "only a quarantined GPU that no worker holds can be returned to service")
		default:
			s.fail(w, err)
		}
	}))
}
