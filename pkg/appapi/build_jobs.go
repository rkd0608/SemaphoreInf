package appapi

import (
	"context"
	"crypto/subtle"
	"errors"
	"net/http"
	"path/filepath"

	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

type buildJobStore interface {
	ClaimBuildJob(context.Context, string) (appdir.BuildJob, error)
	RenewBuildJob(context.Context, string, int64, string) error
	ConfirmBuildJobStopped(context.Context, string, int64, string) error
	ReconcileBuildJobs(context.Context) error
}

type buildExecutionStore interface {
	ReconcileBuildExecution(context.Context, string, int64, string, appdir.BuildExecutor, func(appdir.BuildJob) error) (appdir.BuildExecution, error)
}

// EnableLocalBuildExecutor binds a trusted supervisor adapter. Hosted execution
// requires a separately qualified provider binding.
func (s *Server) EnableLocalBuildExecutor(executor appdir.BuildExecutor) error {
	if executor == nil || s.sourceUploads == nil || s.hosted != nil {
		return appdir.ErrInvalid
	}
	if _, ok := s.store.(buildExecutionStore); !ok {
		return appdir.ErrInvalid
	}
	s.buildExecutor = executor
	return nil
}

func (s *Server) buildJobRoutes(mux *http.ServeMux) {
	store, ok := s.store.(buildJobStore)
	if !ok {
		return
	}
	const route = "/v1/operator/build-jobs/{job}/"
	authorize := func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Cache-Control", "no-store")
		if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
			reply(w, http.StatusUnauthorized, nil, "operator credential required")
			return false
		}
		return true
	}
	if s.buildExecutor != nil {
		if s.buildTransfers != nil {
			s.buildTransferOperatorRoutes(mux, route, authorize)
		}
		if authority, ok := s.store.(buildPublicationStore); ok && s.registry != nil {
			mux.HandleFunc("PUT "+route+"export", func(w http.ResponseWriter, r *http.Request) {
				if authorize(w, r) {
					s.publishBuildExport(w, r, authority)
				}
			})
		}
		mux.HandleFunc("POST "+route+"reconcile", func(w http.ResponseWriter, r *http.Request) {
			if !authorize(w, r) {
				return
			}
			var request struct {
				Fence int64  `json:"fence"`
				Lease string `json:"lease"`
			}
			if !decodeOrgBody(r, &request) {
				reply(w, http.StatusBadRequest, nil, "fence and executor lease required")
				return
			}
			authority := s.store.(buildExecutionStore)
			attempt, err := authority.ReconcileBuildExecution(r.Context(), r.PathValue("job"), request.Fence, request.Lease,
				s.buildExecutor, func(job appdir.BuildJob) error {
					return buildsource.VerifyRetained(r.Context(), filepath.Join(s.sourceRoot, job.UploadID), job.Manifest)
				})
			if errors.Is(err, appdir.ErrBuildExecutionUnknown) {
				reply(w, http.StatusAccepted, attempt, "executor outcome requires reconciliation")
				return
			}
			s.orgReply(w, http.StatusOK, attempt, err)
		})
	}
	mux.HandleFunc("POST "+route+"claim", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		job, err := store.ClaimBuildJob(r.Context(), r.PathValue("job"))
		if err != nil {
			s.orgReply(w, http.StatusOK, nil, err)
			return
		}
		// This response precedes launch. Check the exact tree without reapplying
		// ignore rules, which could conceal an added execution input.
		err = buildsource.VerifyRetained(r.Context(), filepath.Join(s.sourceRoot, job.UploadID), job.Manifest)
		if err != nil {
			if stopErr := store.ConfirmBuildJobStopped(r.Context(), job.ID, job.Fence, "source_invalid"); stopErr != nil {
				s.orgReply(w, http.StatusOK, nil, stopErr)
				return
			}
			reply(w, http.StatusConflict, nil, "retained source failed verification")
			return
		}
		if err := store.RenewBuildJob(r.Context(), job.ID, job.Fence, job.Lease); err != nil {
			_ = store.ConfirmBuildJobStopped(r.Context(), job.ID, job.Fence, "executor_stopped")
			s.orgReply(w, http.StatusOK, nil, err)
			return
		}
		s.orgReply(w, http.StatusOK, job, nil)
	})
	mux.HandleFunc("POST "+route+"renew", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		var request struct {
			Fence int64  `json:"fence"`
			Lease string `json:"lease"`
		}
		if !decodeOrgBody(r, &request) {
			reply(w, http.StatusBadRequest, nil, "fence and executor lease required")
			return
		}
		err := store.RenewBuildJob(r.Context(), r.PathValue("job"), request.Fence, request.Lease)
		s.orgReply(w, http.StatusOK, nil, err)
	})
	mux.HandleFunc("POST "+route+"stopped", func(w http.ResponseWriter, r *http.Request) {
		if !authorize(w, r) {
			return
		}
		var request struct {
			Fence     int64 `json:"fence"`
			Confirmed bool  `json:"confirmed_stopped"`
		}
		if !decodeOrgBody(r, &request) || !request.Confirmed {
			reply(w, http.StatusBadRequest, nil, "confirmed stop for the exact attempt fence required")
			return
		}
		err := store.ConfirmBuildJobStopped(r.Context(), r.PathValue("job"), request.Fence, "executor_stopped")
		s.orgReply(w, http.StatusOK, nil, err)
	})
}
