// Package appapi is the customer deploy API (ADR-058). It holds no state and never touches the
// database directly: every operation goes through the directory store (ADR-001).
package appapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/semaphoreinf/platform/pkg/appartifact"
	"github.com/semaphoreinf/platform/pkg/appregistry"
	"github.com/semaphoreinf/platform/pkg/appsecret"
	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/buildsource"
	"github.com/semaphoreinf/platform/pkg/directory/appdir"
	"github.com/semaphoreinf/platform/pkg/ingress"
)

// Store is the subset of the directory the API uses.
type Store interface {
	CreateTenant(ctx context.Context, tenant string) (string, error)
	TenantForKey(ctx context.Context, key string) (string, error)
	Deploy(ctx context.Context, tenant, app string, spec json.RawMessage, digest string, registryAuth []byte) (appdir.AppRecord, error)
	App(ctx context.Context, app string) (appdir.AppRecord, error)
	Apps(ctx context.Context, tenant string) ([]appdir.AppRecord, error)
	DeleteApp(ctx context.Context, tenant, app string) error
	Status(ctx context.Context, app string) (appdir.AppStatus, error)
	UsageTotals(ctx context.Context, tenant string) ([]appdir.UsageTotal, error)
	Logs(ctx context.Context, app string) ([]appdir.ReplicaLog, error)
}

const (
	maxBody          = 256 << 10
	maxOrgDeployBody = 600 << 10
)

// Server serves the deploy API.
type Server struct {
	store                      Store
	agents                     AgentStore
	orgs                       organizationStore
	playground                 *realtimePlayground
	funnel                     funnelStore
	orgKey                     []byte
	managedDeployments         managedDeploymentStore
	sourceUploads              buildSourceUploadStore
	sourceRoot                 string
	buildExecutor              appdir.BuildExecutor
	buildTransfers             buildTransferStore
	buildServiceInfo           map[string]string
	managedPreparationRoot     string
	managedPreparationMaxBytes int64
	// Weight preparation lease timing (ADR-141 amendment 2); zero takes the defaults.
	preparationRenewEvery, preparationGrantRefresh, preparationCeiling time.Duration
	autoPreparation                                                    bool
	// orgSealer seals and opens organization secret versions: the static orgKey, or KMS
	// envelope encryption once UseOrgSecretSealer is set (CORE-02e).
	orgSealer        appsecret.VersionSealer
	artifacts        *appartifact.LocalStore
	objects          *appartifact.ObjectStore
	artifactImporter *appartifact.PublicImporter
	importPublisher  publicImportPublisher
	// placementObjects sign grants for workers on placements with their own store (ADR-112).
	placementObjects   map[string]*appartifact.ObjectStore
	workerIdentity     WorkerIdentityVerifier
	hostIdentity       HostIdentityVerifier
	workerIngress      *ingress.Authority
	workerLinkGateways []string
	hosted             *hostedIdentity
	adminToken         string
	secretKey          []byte
	log                *slog.Logger
	agentLogs          agentLogLimiter
	series             SeriesReader
	models             *modelAPIs
	streamTiming       streamTiming
	// registry issues platform-registry push credentials; registryLayout also gates which
	// platform-registry images an organization may deploy (ADR-118).
	registry       appregistry.Issuer
	registryLayout *appregistry.Layout
}

// New requires an admin token of at least 32 characters. secretKey may be nil, in which case
// deployments with private registry credentials are refused rather than stored in the clear.
func New(store Store, adminToken string, secretKey []byte, log *slog.Logger) (*Server, error) {
	if store == nil || len(adminToken) < 32 {
		return nil, errors.New("appapi: store and an admin token of at least 32 characters required")
	}
	if log == nil {
		log = slog.Default()
	}
	server := &Server{store: store, adminToken: adminToken, secretKey: secretKey, log: log, streamTiming: defaultStreamTiming}
	// Agent routes exist only when the store can back them (the real directory, not test fakes).
	if agents, ok := store.(AgentStore); ok {
		server.agents = agents
	}
	return server, nil
}

// AppView is what a tenant sees about its app. Registry credentials are never included.
type AppView struct {
	App             string            `json:"app"`
	Version         int64             `json:"version"`
	SpecSHA256      string            `json:"spec_sha256"`
	State           string            `json:"state"`
	UpdatedAt       time.Time         `json:"updated_at"`
	SessionPath     string            `json:"session_path"`
	PrivateRegistry bool              `json:"private_registry"`
	Spec            json.RawMessage   `json:"spec,omitempty"`
	Status          *appdir.AppStatus `json:"status,omitempty"`
}

func view(r appdir.AppRecord) AppView {
	var spec struct {
		Protocol string `json:"protocol"`
		Path     string `json:"path"`
	}
	_ = json.Unmarshal(r.Spec, &spec)
	return AppView{
		App: r.App, Version: r.Version, SpecSHA256: r.SpecSHA256, State: r.State, UpdatedAt: r.UpdatedAt,
		SessionPath: appdir.SessionRoute(r.App, spec.Protocol, spec.Path), PrivateRegistry: len(r.RegistryAuth) > 0, Spec: r.Spec,
	}
}

type envelope struct {
	OK    bool   `json:"ok"`
	Data  any    `json:"data"`
	Error string `json:"error,omitempty"`
	// Code and Docs accompany every error: a stable machine code and its docs slug.
	Code string `json:"code,omitempty"`
	Docs string `json:"docs,omitempty"`
}

func reply(w http.ResponseWriter, status int, data any, msg string) {
	if msg == "" {
		writeEnvelope(w, status, envelope{OK: true, Data: data})
		return
	}
	// The caller's status stands; the generic code only classifies it.
	code := genericCode(status)
	writeEnvelope(w, status, envelope{Data: data, Error: msg, Code: code.Code, Docs: code.Docs()})
}

// replyCode writes an error with a specific code; its status is the code's status.
func replyCode(w http.ResponseWriter, code ErrorCode, data any, msg string) {
	writeEnvelope(w, code.Status, envelope{Data: data, Error: msg, Code: code.Code, Docs: code.Docs()})
}

func writeEnvelope(w http.ResponseWriter, status int, body envelope) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// Handler routes the API.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	if s.sourceUploads != nil {
		s.sourceUploadRoutes(mux)
		s.buildJobRoutes(mux)
	}
	mux.HandleFunc("POST /v1/tenants", s.createTenant)
	mux.HandleFunc("PUT /v1/apps/{app}", s.tenant(s.deploy))
	mux.HandleFunc("GET /v1/apps", s.tenant(s.listApps))
	mux.HandleFunc("GET /v1/apps/{app}", s.tenant(s.getApp))
	mux.HandleFunc("DELETE /v1/apps/{app}", s.tenant(s.deleteApp))
	mux.HandleFunc("GET /v1/apps/{app}/logs", s.tenant(s.logs))
	mux.HandleFunc("GET /v1/usage", s.tenant(s.usage))
	if s.agents != nil {
		s.agentRoutes(mux)
	}
	if s.objects != nil {
		s.artifactPreparationRoutes(mux, s.store.(artifactPreparationStore))
	}
	if s.workerIdentity != nil || s.hostIdentity != nil {
		s.workerEnrollmentRoutes(mux, s.store.(workerEnrollmentStore))
	}
	if s.hostIdentity != nil {
		s.hostEnrollmentRoutes(mux, s.store.(hostManagementStore))
	}
	if rs, ok := s.store.(ReportStore); ok {
		s.reportRoutes(mux, rs)
	}
	if evidence, ok := s.store.(capacityEvidenceStore); ok {
		s.capacityEvidenceRoute(mux, evidence)
	}
	if supply, ok := s.store.(providerSupplyStore); ok {
		s.providerSupplyRoute(mux, supply)
	}
	if releases, ok := s.store.(workerReleaseStore); ok {
		s.workerReleaseRoutes(mux, releases)
	}
	if devices, ok := s.store.(deviceHealthOperatorStore); ok {
		s.deviceHealthOperatorRoutes(mux, devices)
	}
	timing, timingEnabled := s.store.(sessionTimingStore)
	if timingEnabled {
		s.sessionTimingOperatorRoute(mux, timing)
	}
	if s.orgs != nil {
		orgMux := http.NewServeMux()
		s.organizationRoutes(orgMux)
		if s.artifactImporter != nil {
			s.artifactImportRoutes(orgMux, s.store.(artifactImportStore))
		}
		if timingEnabled {
			s.sessionTimingTenantRoute(orgMux, timing)
		}
		if console, ok := s.store.(consoleStore); ok {
			s.consoleReadRoutes(orgMux, console)
		}
		if actions, ok := s.store.(workerActionStore); ok {
			s.workerActionRoutes(orgMux, actions)
		}
		if logs, ok := s.store.(logStreamStore); ok {
			s.logStreamRoutes(orgMux, logs)
		}
		if s.playground != nil {
			s.playgroundRoutes(orgMux)
		}
		if s.funnel != nil {
			s.consoleFunnelRoutes(orgMux)
		}
		if s.models != nil {
			s.modelOrgRoutes(orgMux)
			if s.models.dedicated != nil {
				s.catalogDedicatedRoutes(orgMux)
			}
			s.modelPublicRoutes(mux)
		}
		organizations := s.withOrgRequestID(s.organizationAuth(orgMux))
		mux.Handle("/v1/orgs", organizations)
		mux.Handle("/v1/orgs/", organizations)
		mux.Handle("PUT /v1/operator/orgs/{org}/session-limits", s.withOrgRequestID(http.HandlerFunc(s.setOrgSessionLimit)))
		mux.Handle("PUT /v1/operator/orgs/{org}/fleet-limits", s.withOrgRequestID(http.HandlerFunc(s.setOrgFleetLimits)))
		mux.Handle("GET /v1/operator/orgs/{org}/fleet-limits", s.withOrgRequestID(http.HandlerFunc(s.orgFleet)))
		mux.Handle("PUT /v1/operator/orgs/{org}/apps/{app}/fleet-limits", s.withOrgRequestID(http.HandlerFunc(s.setOrgFleetLimits)))
		mux.Handle("GET /v1/operator/orgs/{org}/apps/{app}/fleet-limits", s.withOrgRequestID(http.HandlerFunc(s.orgFleet)))
		mux.Handle("PUT /v1/operator/orgs/{org}/registry-limit", s.withOrgRequestID(http.HandlerFunc(s.setOrgRegistryLimit)))
		s.computeBillingRoutes(mux)
		if s.hosted == nil {
			mux.HandleFunc("POST /v1/operator/local-identities", s.issueLocalIdentity)
		} else {
			s.hostedIdentityRoutes(mux)
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		limit := int64(maxBody)
		// Exact image staging can carry three separately bounded base64 OCI documents.
		path := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(path) >= 5 && path[0] == "v1" && path[1] == "orgs" && path[3] == "apps" &&
			((r.Method == http.MethodPut && len(path) == 5) || (r.Method == http.MethodPost && len(path) == 6 && path[5] == "deployments")) {
			limit = maxOrgDeployBody
		}
		if s.artifacts != nil && r.Method == http.MethodPut && len(path) == 9 && path[0] == "v1" &&
			path[1] == "orgs" && path[3] == "apps" && path[5] == "artifacts" && path[7] == "files" {
			limit = appartifact.ChunkBytes
		}
		if r.Method == http.MethodPost && len(path) >= 6 && path[0] == "v1" && path[1] == "orgs" &&
			path[3] == "apps" && path[5] == "deploy-operations" {
			limit = maxOrgDeployBody
			if len(path) == 7 && path[6] == "source" {
				limit = 4 << 20
			}
		}
		if s.sourceUploads != nil && r.Method == http.MethodPut && len(path) == 3 &&
			path[0] == "v1" && path[1] == "build-source-uploads" {
			limit = buildsource.MaxArchiveBytes + 1
		}
		r.Body = http.MaxBytesReader(w, r.Body, limit)
		mux.ServeHTTP(w, r)
	})
}

func (s *Server) withOrgRequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, id := appdir.WithOrgAuditRequest(r.Context())
		w.Header().Set("X-Request-ID", id)
		started := time.Now()
		response := &requestStatus{ResponseWriter: w, status: http.StatusOK, id: id}
		next.ServeHTTP(response, r.WithContext(ctx))
		s.log.InfoContext(ctx, "organization API request completed",
			"request_id", id, "method", r.Method, "route", r.Pattern,
			"status", response.status, "duration_ms", time.Since(started).Milliseconds())
	})
}

// requestStatus preserves ResponseController operations for SSE and artifact uploads.
type requestStatus struct {
	http.ResponseWriter
	status int
	final  bool
	id     string
}

// responseRequestID finds the organization request ID through response wrappers; empty
// outside withOrgRequestID.
func responseRequestID(w http.ResponseWriter) string {
	for w != nil {
		if r, ok := w.(*requestStatus); ok {
			return r.id
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return ""
		}
		w = u.Unwrap()
	}
	return ""
}

func (w *requestStatus) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *requestStatus) WriteHeader(status int) {
	if !w.final && (status >= 200 || status == http.StatusSwitchingProtocols) {
		w.status, w.final = status, true
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *requestStatus) Write(body []byte) (int, error) {
	w.final = true
	return w.ResponseWriter.Write(body)
}

func bearer(r *http.Request) string {
	const prefix = "Bearer "
	h := r.Header.Get("Authorization")
	if !strings.HasPrefix(h, prefix) {
		return ""
	}
	return strings.TrimPrefix(h, prefix)
}

func (s *Server) createTenant(w http.ResponseWriter, r *http.Request) {
	if subtle.ConstantTimeCompare([]byte(bearer(r)), []byte(s.adminToken)) != 1 {
		reply(w, http.StatusUnauthorized, nil, "admin token required")
		return
	}
	var body struct {
		Tenant string `json:"tenant"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !validName(body.Tenant) {
		reply(w, http.StatusBadRequest, nil, "body must be {\"tenant\": \"<lowercase name>\"}")
		return
	}
	key, err := s.store.CreateTenant(r.Context(), body.Tenant)
	if err != nil {
		s.fail(w, err)
		return
	}
	reply(w, http.StatusCreated, map[string]string{"tenant": body.Tenant, "key": key, "note": "store this key now; it is not shown again"}, "")
}

type tenantHandler func(w http.ResponseWriter, r *http.Request, tenant string)

func (s *Server) tenant(next tenantHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tenant, err := s.store.TenantForKey(r.Context(), bearer(r))
		if err != nil {
			reply(w, http.StatusUnauthorized, nil, "valid tenant key required")
			return
		}
		next(w, r, tenant)
	}
}

// owned returns the tenant's app; another tenant's app is reported as not found.
func (s *Server) owned(w http.ResponseWriter, r *http.Request, tenant string) (appdir.AppRecord, bool) {
	rec, err := s.store.App(r.Context(), r.PathValue("app"))
	if errors.Is(err, appdir.ErrNotFound) || (err == nil && rec.TenantID != tenant) {
		reply(w, http.StatusNotFound, nil, "app not found")
		return appdir.AppRecord{}, false
	}
	if err != nil {
		s.fail(w, err)
		return appdir.AppRecord{}, false
	}
	return rec, true
}

func (s *Server) deploy(w http.ResponseWriter, r *http.Request, tenant string) {
	var body struct {
		Spec         json.RawMessage         `json:"spec"`
		RegistryAuth *appsecret.RegistryAuth `json:"registry_auth"`
	}
	data, err := io.ReadAll(r.Body)
	if err != nil {
		reply(w, http.StatusRequestEntityTooLarge, nil, "request too large")
		return
	}
	if err := json.Unmarshal(data, &body); err != nil || len(body.Spec) == 0 {
		reply(w, http.StatusBadRequest, nil, "body must be {\"spec\": {...}, \"registry_auth\": optional}")
		return
	}
	spec, err := appspec.Parse(body.Spec)
	if err != nil {
		reply(w, http.StatusBadRequest, nil, err.Error())
		return
	}
	if spec.Name != r.PathValue("app") {
		reply(w, http.StatusBadRequest, nil, "spec name must match the URL app name")
		return
	}
	if spec.Artifacts != nil {
		reply(w, http.StatusBadRequest, nil, "artifact manifests require an organization deployment with an exact image proof")
		return
	}
	digest, err := spec.Digest()
	if err != nil {
		reply(w, http.StatusBadRequest, nil, err.Error())
		return
	}
	var sealed []byte
	if body.RegistryAuth != nil {
		if s.secretKey == nil {
			reply(w, http.StatusBadRequest, nil, "this deployment does not accept private registry credentials (no operator key)")
			return
		}
		if sealed, err = appsecret.Seal(s.secretKey, *body.RegistryAuth); err != nil {
			reply(w, http.StatusBadRequest, nil, err.Error())
			return
		}
	}
	rec, err := s.store.Deploy(r.Context(), tenant, spec.Name, body.Spec, digest, sealed)
	if errors.Is(err, appdir.ErrForbidden) {
		reply(w, http.StatusConflict, nil, "app name is taken")
		return
	}
	if err != nil {
		s.fail(w, err)
		return
	}
	s.log.Info("app deployed", "tenant", tenant, "app", rec.App, "version", rec.Version, "private_registry", sealed != nil)
	reply(w, http.StatusOK, view(rec), "")
}

func (s *Server) listApps(w http.ResponseWriter, r *http.Request, tenant string) {
	recs, err := s.store.Apps(r.Context(), tenant)
	if err != nil {
		s.fail(w, err)
		return
	}
	out := make([]AppView, 0, len(recs))
	for _, rec := range recs {
		v := view(rec)
		v.Spec = nil
		out = append(out, v)
	}
	reply(w, http.StatusOK, out, "")
}

func (s *Server) getApp(w http.ResponseWriter, r *http.Request, tenant string) {
	rec, ok := s.owned(w, r, tenant)
	if !ok {
		return
	}
	status, err := s.store.Status(r.Context(), rec.App)
	if err != nil {
		s.fail(w, err)
		return
	}
	v := view(rec)
	v.Status = &status
	reply(w, http.StatusOK, v, "")
}

func (s *Server) deleteApp(w http.ResponseWriter, r *http.Request, tenant string) {
	if _, ok := s.owned(w, r, tenant); !ok {
		return
	}
	if err := s.store.DeleteApp(r.Context(), tenant, r.PathValue("app")); err != nil {
		s.fail(w, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"app": r.PathValue("app"), "state": "deleted"}, "")
}

func (s *Server) logs(w http.ResponseWriter, r *http.Request, tenant string) {
	rec, ok := s.owned(w, r, tenant)
	if !ok {
		return
	}
	logs, err := s.store.Logs(r.Context(), rec.App)
	if err != nil {
		s.fail(w, err)
		return
	}
	reply(w, http.StatusOK, logs, "")
}

func (s *Server) usage(w http.ResponseWriter, r *http.Request, tenant string) {
	totals, err := s.store.UsageTotals(r.Context(), tenant)
	if err != nil {
		s.fail(w, err)
		return
	}
	reply(w, http.StatusOK, totals, "")
}

// fail logs the detail server-side and returns a generic message.
func (s *Server) fail(w http.ResponseWriter, err error) {
	// The request ID is what the customer sees in X-Request-ID and the CLI prints.
	s.log.Error("api request failed", "request_id", responseRequestID(w), "error", err)
	reply(w, http.StatusServiceUnavailable, nil, "service temporarily unavailable")
}

func validName(name string) bool {
	if name == "" || len(name) > 64 {
		return false
	}
	for _, c := range name {
		lower, digit := c >= 'a' && c <= 'z', c >= '0' && c <= '9'
		if !lower && !digit && c != '-' {
			return false
		}
	}
	return true
}
