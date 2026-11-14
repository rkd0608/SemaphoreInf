package appdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// KindController is the single fenced member that owns provider allocations (ADR-059).
const KindController = "controller"

// ErrNotCreated must be returned by a provider only when it guarantees nothing was created.
// Every other create error is ambiguous and is never retried.
var ErrNotCreated = errors.New("provider: definitely not created")

// Allocation states (ADR-059).
const (
	AllocIntent      = "intent"
	AllocRunning     = "running"
	AllocUnknown     = "unknown"
	AllocTerminating = "terminating"
	AllocTerminated  = "terminated"
	AllocFailed      = "failed"
	AllocAbsent      = "absent"
)

// CreateRequest asks a provider for one container. AllocationID must become the provider-side
// name/tag so a created resource can always be matched to its ledger row.
type CreateRequest struct {
	AllocationID, Cluster, App, SpecSHA256 string
	Spec                                   json.RawMessage
	Organization, Revision, ArtifactSHA256 string
	ResolvedImage                          *appspec.ResolvedImage
	SecretVersions                         []string
	// AgentToken authorizes only this allocation's agent ID (ADR-061); never log it.
	AgentToken string
}

// CreateResult is a provider's create receipt. Endpoint, when set, is the address gateways must
// use for the replica (for example a provider tunnel URL the agent cannot see from inside).
type CreateResult struct {
	Ref, Endpoint string
}

// ProviderResource is one provider-side container carrying this cluster's tag.
type ProviderResource struct {
	AllocationID, Ref string
	Running           bool
}

// Provider is the one-provider boundary. Terminate must be idempotent (nil if already gone).
type Provider interface {
	Create(ctx context.Context, req CreateRequest) (CreateResult, error)
	List(ctx context.Context, cluster string) ([]ProviderResource, error)
	Terminate(ctx context.Context, ref string) error
}

// PreparedRevisionProvider consumes the immutable organization release binding.
type PreparedRevisionProvider interface {
	Provider
	CreatePreparedRevision(context.Context, CreateRequest) (CreateResult, error)
}

// Allocation is one ledger row.
type Allocation struct {
	ID, App, SpecSHA256, Ref, State, Detail string
	Orphan                                  bool
}

// AllocatorConfig configures the single controller for one cluster.
type AllocatorConfig struct {
	Store       *Store
	Provider    Provider
	Cluster, ID string
	TTL         time.Duration
	CallTimeout time.Duration
	// AbsentGrace is how long an intent/unknown row may be missing from the provider's list
	// before it is concluded that nothing was created (covers list eventual consistency).
	AbsentGrace time.Duration
	Logger      *slog.Logger
}

// Allocator creates, reconciles and releases provider allocations under a fenced lease.
type Allocator struct {
	cfg    AllocatorConfig
	member Member
}

// NewAllocator joins as the cluster's controller with a new epoch, fencing any previous one.
func NewAllocator(ctx context.Context, cfg AllocatorConfig) (*Allocator, error) {
	if cfg.Store == nil || cfg.Provider == nil || cfg.Cluster == "" || cfg.ID == "" || cfg.TTL <= 0 {
		return nil, errors.New("appdir allocator: invalid config")
	}
	if cfg.CallTimeout <= 0 {
		cfg.CallTimeout = 2 * time.Minute
	}
	if cfg.AbsentGrace <= 0 {
		cfg.AbsentGrace = 2 * time.Minute
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}
	member, err := cfg.Store.Join(ctx, KindController, cfg.ID, cfg.Cluster, cfg.TTL)
	if err != nil {
		return nil, fmt.Errorf("appdir allocator: join: %w", err)
	}
	return &Allocator{cfg: cfg, member: member}, nil
}

// Member returns the controller incarnation (for lease renewal).
func (a *Allocator) Member() Member { return a.member }

func (a *Allocator) call(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, a.cfg.CallTimeout)
}

// Allocate records intent, calls Create exactly once and settles the result. Unknown
// allocations count against maxReplicas, so an ambiguous create can never cause over-allocation.
func (a *Allocator) Allocate(ctx context.Context, rec AppRecord, maxReplicas int) (Allocation, error) {
	if strings.HasPrefix(rec.TenantID, "org_") {
		return Allocation{}, ErrArtifactUnprepared
	}
	return a.allocate(ctx, rec, allocLimits{app: maxReplicas})
}

// allocLimits bounds one create. Legacy allocations count every open allocation of the app
// against app. Prepared allocations also count their own revision against revision; the app
// limit then includes one surge slot, so a candidate can warm next to a full active revision
// while draining revisions still count against it.
type allocLimits struct {
	revision      string
	revisionLimit int
	app           int
	candidate     bool
}

// AllocatePreparedRevision is the explicit organization allocation entry point. The
// generic scaler still handles legacy apps; the provider must support revision-bound workers.
func (a *Allocator) AllocatePreparedRevision(ctx context.Context, org, app, revision string, maxReplicas int) (Allocation, error) {
	if org == "" || app == "" || revision == "" {
		return Allocation{}, ErrArtifactUnprepared
	}
	if _, ok := a.cfg.Provider.(PreparedRevisionProvider); !ok {
		return Allocation{}, errors.New("appdir: provider does not support prepared organization revisions")
	}
	return a.allocate(ctx, AppRecord{App: app, TenantID: org}, allocLimits{
		revision: revision, revisionLimit: maxReplicas, app: maxReplicas + 1,
	})
}

// AllocateCandidateSurge allocates the one surge worker that warms an app's staged candidate.
// Under the allocation transaction it requires a staged operation for the desired revision,
// a different active revision, an active app and admission that is not suspended. At most
// one allocation per candidate revision is open, and the app may exceed maxReplicas by one.
func (a *Allocator) AllocateCandidateSurge(ctx context.Context, org, app, revision string, maxReplicas int) (Allocation, error) {
	if org == "" || app == "" || revision == "" {
		return Allocation{}, ErrArtifactUnprepared
	}
	if _, ok := a.cfg.Provider.(PreparedRevisionProvider); !ok {
		return Allocation{}, errors.New("appdir: provider does not support prepared organization revisions")
	}
	return a.allocate(ctx, AppRecord{App: app, TenantID: org}, allocLimits{
		revision: revision, revisionLimit: 1, app: maxReplicas + 1, candidate: true,
	})
}

func (a *Allocator) allocate(ctx context.Context, rec AppRecord, limits allocLimits) (Allocation, error) {
	revision := limits.revision
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Allocation{}, err
	}
	alloc := Allocation{ID: a.cfg.Cluster + "-" + hex.EncodeToString(raw[:]), App: rec.App, SpecSHA256: rec.SpecSHA256, State: AllocIntent}
	request := CreateRequest{AllocationID: alloc.ID, Cluster: a.cfg.Cluster, App: rec.App, SpecSHA256: rec.SpecSHA256, Spec: rec.Spec}
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		if revision == "" {
			var tenant string
			err := tx.QueryRow(ctx, `SELECT tenant_id FROM app_registry WHERE app=$1 FOR SHARE`, rec.App).Scan(&tenant)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if strings.HasPrefix(tenant, "org_") {
				return ErrArtifactUnprepared
			}
		} else {
			v, err := artifactRevision(ctx, tx, rec.TenantID, rec.App, revision)
			if err != nil {
				return err
			}
			var prepared bool
			err = tx.QueryRow(ctx, `
SELECT EXISTS(SELECT 1 FROM app_org_artifact_preparation WHERE org_id=$1 AND app=$2 AND revision_id=$3
 AND spec_sha256=$4 AND artifact_sha256=$5 AND prepared_at IS NOT NULL)`,
				rec.TenantID, rec.App, revision, v.SpecSHA256, v.ArtifactSHA256).Scan(&prepared)
			if err != nil {
				return err
			}
			if !prepared {
				return ErrArtifactUnprepared
			}
			if err := validateRevisionSecrets(ctx, tx, rec.TenantID, rec.App, v.SecretVersions); err != nil {
				return err
			}
			// Serialize capacity checks for concurrent callers under the same controller epoch.
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, a.cfg.Cluster+"/"+rec.App); err != nil {
				return err
			}
			if err := checkRevisionRole(ctx, tx, rec.TenantID, rec.App, revision, limits.candidate); err != nil {
				return err
			}
			var sameRevision int
			if err := tx.QueryRow(ctx, `
SELECT count(*)::int FROM app_allocations
WHERE cluster=$1 AND app=$2 AND org_revision_id=$3 AND state IN ('intent','running','unknown','terminating')`,
				a.cfg.Cluster, rec.App, revision).Scan(&sameRevision); err != nil {
				return err
			}
			if sameRevision >= limits.revisionLimit {
				return ErrNoCapacity
			}
			alloc.SpecSHA256 = v.SpecSHA256
			request.Organization, request.Revision, request.ArtifactSHA256 = rec.TenantID, revision, v.ArtifactSHA256
			request.Spec, request.SpecSHA256 = v.Spec, v.SpecSHA256
			request.ResolvedImage, request.SecretVersions = v.Image, v.SecretVersions
		}
		var open int
		if err := tx.QueryRow(ctx, `
SELECT count(*)::int FROM app_allocations
WHERE cluster=$1 AND app=$2 AND state IN ('intent','running','unknown','terminating')`, a.cfg.Cluster, rec.App).Scan(&open); err != nil {
			return err
		}
		if open >= limits.app {
			return ErrNoCapacity
		}
		if revision != "" {
			_, err := tx.Exec(ctx, `
INSERT INTO app_allocations (allocation_id,cluster,app,spec_sha256,state,controller_id,controller_epoch,org_id,org_revision_id,artifact_sha256)
VALUES ($1,$2,$3,$4,'intent',$5,$6,$7,$8,$9)`, alloc.ID, a.cfg.Cluster, rec.App, alloc.SpecSHA256,
				a.member.ID, a.member.Epoch, rec.TenantID, revision, request.ArtifactSHA256)
			return err
		}
		_, err := tx.Exec(ctx, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch)
VALUES ($1,$2,$3,$4,'intent',$5,$6)`, alloc.ID, a.cfg.Cluster, rec.App, rec.SpecSHA256, a.member.ID, a.member.Epoch)
		return err
	})
	if err != nil {
		return Allocation{}, err
	}
	create := a.cfg.Provider.Create
	if revision != "" {
		create = a.cfg.Provider.(PreparedRevisionProvider).CreatePreparedRevision
	} else {
		token, err := a.cfg.Store.CreateAgentToken(ctx, alloc.ID)
		if err != nil {
			// Nothing was created; record it so the intent row does not linger.
			_ = a.set(ctx, alloc.ID, []string{AllocIntent}, AllocFailed, "", "agent token: "+err.Error())
			return Allocation{}, err
		}
		request.AgentToken = token
	}
	call, cancel := a.call(ctx)
	created, createErr := create(call, request)
	cancel()
	switch {
	case createErr == nil:
		alloc.Ref, alloc.State = created.Ref, AllocRunning
		err = a.settleCreated(ctx, alloc.ID, created.Ref, created.Endpoint)
	case errors.Is(createErr, ErrNotCreated):
		alloc.State, alloc.Detail = AllocFailed, createErr.Error()
		err = a.set(ctx, alloc.ID, []string{AllocIntent}, AllocFailed, "", alloc.Detail)
	default:
		// Never retried: only observing the provider (Reconcile) resolves it.
		alloc.State, alloc.Detail = AllocUnknown, "ambiguous create: "+createErr.Error()
		err = a.set(ctx, alloc.ID, []string{AllocIntent}, AllocUnknown, "", alloc.Detail)
	}
	if errors.Is(err, ErrStateConflict) {
		err = nil // a concurrent reconcile already settled the row; the ledger is the truth
	}
	return alloc, err
}

// settleCreated records a create success. If reconciliation already adopted this allocation
// with a different provider reference, the late resource is a duplicate: it is recorded as
// an orphan and terminated rather than silently forgotten.
func (a *Allocator) settleCreated(ctx context.Context, id, ref, endpoint string) error {
	var state, current string
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT state, COALESCE(provider_ref,'') FROM app_allocations WHERE allocation_id=$1 FOR UPDATE`, id).Scan(&state, &current); err != nil {
			return err
		}
		if (state == AllocIntent || state == AllocUnknown) && current == "" {
			_, err := tx.Exec(ctx, `UPDATE app_allocations SET state='running', provider_ref=$2, endpoint=$5, controller_id=$3, controller_epoch=$4, updated_at=now() WHERE allocation_id=$1`, id, ref, a.member.ID, a.member.Epoch, endpoint)
			current, state = ref, AllocRunning
			return err
		}
		return nil
	})
	if err != nil || current == ref {
		return err
	}
	return a.adoptOrphan(ctx, id, ref, "late duplicate create result")
}

// set moves one row from one of `from` to `to` under the controller's lease.
func (a *Allocator) set(ctx context.Context, id string, from []string, to, ref, detail string) error {
	return a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_allocations
SET state=$3, provider_ref=COALESCE(NULLIF($4,''), provider_ref), detail=$5,
    controller_id=$6, controller_epoch=$7, updated_at=now()
WHERE allocation_id=$1 AND state = ANY($2)`, id, from, to, ref, detail, a.member.ID, a.member.Epoch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return nil
	})
}

// adoptOrphan records a tagged provider resource that has no live ledger row of its own,
// then terminates it. Termination failures leave it visible as terminating.
func (a *Allocator) adoptOrphan(ctx context.Context, tagID, ref, why string) error {
	id := "orphan-" + ref
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, provider_ref, state, orphan, controller_id, controller_epoch, detail)
VALUES ($1,$2,'','',$3,'terminating',true,$4,$5,$6)
ON CONFLICT (allocation_id) DO NOTHING`, id, a.cfg.Cluster, ref, a.member.ID, a.member.Epoch, why+" (tag "+tagID+")")
		return err
	})
	if err != nil {
		return err
	}
	a.cfg.Logger.Warn("orphan provider resource adopted for cleanup", "ref", ref, "tag", tagID, "why", why)
	return a.terminate(ctx, id, ref)
}

// terminate calls the idempotent provider terminate; success marks the row terminated.
func (a *Allocator) terminate(ctx context.Context, id, ref string) error {
	call, cancel := a.call(ctx)
	err := a.cfg.Provider.Terminate(call, ref)
	cancel()
	if err != nil {
		_ = a.set(ctx, id, []string{AllocTerminating}, AllocTerminating, "", "terminate failed; will retry: "+err.Error())
		return fmt.Errorf("terminate %s: %w", ref, err)
	}
	// The provider list confirms on the next reconcile; until then the row stays terminating.
	return nil
}

// Release terminates a running allocation. A failed termination stays visible and retried.
func (a *Allocator) Release(ctx context.Context, id string) error {
	var ref string
	if err := a.cfg.Store.pool.QueryRow(ctx, `SELECT COALESCE(provider_ref,'') FROM app_allocations WHERE allocation_id=$1 AND cluster=$2`, id, a.cfg.Cluster).Scan(&ref); err != nil {
		return err
	}
	if err := a.set(ctx, id, []string{AllocRunning, AllocTerminating}, AllocTerminating, "", "release requested"); err != nil {
		return err
	}
	// The container's agent may not act again, even if termination is slow.
	if err := a.cfg.Store.RevokeAgentTokens(ctx, id); err != nil {
		return err
	}
	return a.terminate(ctx, id, ref)
}

// ReconcileReport counts what one reconciliation pass changed.
type ReconcileReport struct {
	Adopted, Absent, Exited, Confirmed, Orphans, TerminateRetries int
}

// Reconcile compares the provider's tagged resources with the ledger (ADR-059 table).
func (a *Allocator) Reconcile(ctx context.Context) (ReconcileReport, error) {
	var report ReconcileReport
	call, cancel := a.call(ctx)
	listed, err := a.cfg.Provider.List(call, a.cfg.Cluster)
	cancel()
	if err != nil {
		return report, fmt.Errorf("provider list: %w", err)
	}
	byTag := map[string][]ProviderResource{}
	byRef := map[string]ProviderResource{}
	for _, r := range listed {
		byTag[r.AllocationID] = append(byTag[r.AllocationID], r)
		byRef[r.Ref] = r
	}
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT allocation_id, state, COALESCE(provider_ref,''), created_at < now() - make_interval(secs => $2::float8)
FROM app_allocations WHERE cluster=$1`, a.cfg.Cluster, a.cfg.AbsentGrace.Seconds())
	if err != nil {
		return report, err
	}
	type row struct {
		id, state, ref string
		old            bool
	}
	var ledger []row
	known := map[string]bool{}
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.state, &r.ref, &r.old); err != nil {
			rows.Close()
			return report, err
		}
		ledger = append(ledger, r)
		known[r.id] = true
	}
	rows.Close()
	var result error
	for _, r := range ledger {
		found := byTag[r.id]
		switch r.state {
		case AllocIntent, AllocUnknown:
			if len(found) > 0 {
				state := AllocRunning
				if !found[0].Running {
					state = AllocTerminated
				}
				if a.set(ctx, r.id, []string{r.state}, state, found[0].Ref, "adopted from provider listing") == nil {
					report.Adopted++
				}
			} else if r.old && a.set(ctx, r.id, []string{r.state}, AllocAbsent, "", "not in provider listing after grace; nothing was created") == nil {
				report.Absent++
			}
		case AllocRunning:
			if p, ok := byRef[r.ref]; !ok || !p.Running {
				if a.set(ctx, r.id, []string{AllocRunning}, AllocTerminated, "", "provider no longer runs it (unexpected exit)") == nil {
					report.Exited++
				}
			}
		case AllocTerminating:
			if p, ok := byRef[r.ref]; ok && p.Running {
				report.TerminateRetries++
				result = errors.Join(result, a.terminate(ctx, r.id, r.ref))
			} else if a.set(ctx, r.id, []string{AllocTerminating}, AllocTerminated, "", "termination confirmed by provider listing") == nil {
				report.Confirmed++
			}
		}
	}
	// Every running tagged resource must belong to a live ledger row (running or terminating
	// after the updates above); anything else, including one behind a terminal row, is an orphan.
	live := map[string]bool{}
	liveRows, err := a.cfg.Store.pool.Query(ctx, `
SELECT provider_ref FROM app_allocations
WHERE cluster=$1 AND provider_ref IS NOT NULL AND state IN ('running','terminating')`, a.cfg.Cluster)
	if err != nil {
		return report, errors.Join(result, err)
	}
	for liveRows.Next() {
		var ref string
		if err := liveRows.Scan(&ref); err != nil {
			liveRows.Close()
			return report, errors.Join(result, err)
		}
		live[ref] = true
	}
	liveRows.Close()
	for _, p := range listed {
		if !p.Running || live[p.Ref] {
			continue
		}
		why := "tagged resource without a ledger row"
		if known[p.AllocationID] {
			why = "duplicate or post-terminal resource for an existing allocation"
		}
		report.Orphans++
		result = errors.Join(result, a.adoptOrphan(ctx, p.AllocationID, p.Ref, why))
	}
	return report, result
}

// Allocations lists the cluster's ledger rows for one app ("" for all).
func (a *Allocator) Allocations(ctx context.Context, app string) ([]Allocation, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT allocation_id, app, spec_sha256, COALESCE(provider_ref,''), state, detail, orphan
FROM app_allocations WHERE cluster=$1 AND ($2='' OR app=$2) ORDER BY created_at, allocation_id`, a.cfg.Cluster, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Allocation
	for rows.Next() {
		var x Allocation
		if err := rows.Scan(&x.ID, &x.App, &x.SpecSHA256, &x.Ref, &x.State, &x.Detail, &x.Orphan); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// checkRevisionRole confirms, under the allocation transaction, that revision is the app's
// active revision (scale-out) or its staged candidate (surge), so a promotion, cancellation or
// supersession that lands after the scaler read its demand cannot start a stale worker.
func checkRevisionRole(ctx context.Context, tx pgx.Tx, org, app, revision string, candidate bool) error {
	var active, desired, mode, state string
	var staged bool
	err := tx.QueryRow(ctx, `
SELECT s.active_revision_id,s.desired_revision_id,s.admission_mode,g.state,
  EXISTS(SELECT 1 FROM app_org_deployment_operations o WHERE o.org_id=s.org_id AND o.app=s.app
         AND o.revision_id=s.desired_revision_id AND o.state='staged')
FROM app_org_revision_state s JOIN app_registry g ON g.tenant_id=s.org_id AND g.app=s.app
WHERE s.org_id=$1 AND s.app=$2 FOR SHARE OF s`, org, app).Scan(&active, &desired, &mode, &state, &staged)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	switch {
	case state != "active" || mode == "suspended":
		return ErrNotFound
	case candidate && (revision != desired || desired == active || !staged):
		return ErrNotFound
	case !candidate && revision != active:
		return ErrNotFound
	}
	return nil
}
