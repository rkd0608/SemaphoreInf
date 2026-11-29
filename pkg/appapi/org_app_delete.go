package appapi

import (
	"context"
	"net/http"
	"net/url"

	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
)

// orgAppDeleteStore is the directory's app delete (Plan 26 J3c).
type orgAppDeleteStore interface {
	DeleteOrgApp(ctx context.Context, token, org, app string) (appdir.OrgAppDeletion, error)
	OrgAppDeletionStatus(ctx context.Context, token, org, app string) (appdir.OrgAppDeletion, error)
	ReconcileOrgAppDeletions(ctx context.Context) ([]appdir.OrgAppRef, error)
	PendingRepositoryDeletions(ctx context.Context, limit int) ([]appdir.OrgAppRef, error)
	RemoveRetiredRepository(ctx context.Context, ref appdir.OrgAppRef, remove func(context.Context, string, string) error) error
}

func (s *Server) orgAppDeleteRoutes(mux *http.ServeMux) {
	store, ok := s.orgs.(orgAppDeleteStore)
	if !ok {
		return
	}
	// DELETE starts or continues the delete. 202 until retirement is confirmed, then 200.
	mux.HandleFunc("DELETE /v1/orgs/{org}/apps/{app}", func(w http.ResponseWriter, r *http.Request) {
		org, app := r.PathValue("org"), r.PathValue("app")
		status, err := store.DeleteOrgApp(r.Context(), bearer(r), org, app)
		code := http.StatusOK
		if err == nil && status.Phase != "deleted" {
			code = http.StatusAccepted
			w.Header().Set("Location", "/v1/orgs/"+url.PathEscape(org)+"/apps/"+url.PathEscape(app)+"/deletion")
		}
		s.orgReply(w, code, status, err)
	})
	mux.HandleFunc("GET /v1/orgs/{org}/apps/{app}/deletion", func(w http.ResponseWriter, r *http.Request) {
		status, err := store.OrgAppDeletionStatus(r.Context(), bearer(r), r.PathValue("org"), r.PathValue("app"))
		s.orgReply(w, http.StatusOK, status, err)
	})
}

// reconcileOrgAppDeletions finishes drained deletes and then removes retired apps' platform
// repositories, marking each only after it is gone so a failure is retried on the next pass.
func (s *Server) reconcileOrgAppDeletions(ctx context.Context) {
	store, ok := s.orgs.(orgAppDeleteStore)
	if !ok {
		return
	}
	if _, err := store.ReconcileOrgAppDeletions(ctx); err != nil && ctx.Err() == nil {
		s.log.Warn("app delete reconciliation failed", "error", err)
	}
	remover, hasRemover := s.registry.(appregistry.Remover)
	if s.registry != nil && !hasRemover {
		return // a registry that cannot remove repositories: leave them pending for an operator
	}
	var remove func(context.Context, string, string) error
	if hasRemover {
		remove = remover.RemoveRepository
	}
	pending, err := store.PendingRepositoryDeletions(ctx, 16)
	if err != nil {
		if ctx.Err() == nil {
			s.log.Warn("listing retired repositories failed", "error", err)
		}
		return
	}
	for _, ref := range pending {
		// Without a platform registry there is no repository: the name is free at once (ADR-121).
		if err := store.RemoveRetiredRepository(ctx, ref, remove); err != nil && ctx.Err() == nil {
			s.log.Warn("removing a retired app's repository failed; will retry", "org", ref.Org, "app", ref.App, "error", err)
		}
	}
}
