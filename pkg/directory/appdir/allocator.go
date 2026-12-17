package appdir

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
	"github.com/semaphoreinf/platform/pkg/provisioning"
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
	// CacheVolume, when set, is the organization cache volume the worker mounts (ADR-065).
	CacheVolume *CacheVolumeLease
}

// CreateResult is a provider's create receipt. Endpoint, when set, is the address gateways must
// use for the replica (for example a provider tunnel URL the agent cannot see from inside).
// Operation, when set, is the provider-side handle of the still-running create operation; the
// reconciler consults it instead of judging the row absent while the operation is unresolved.
type CreateResult struct {
	Ref, Endpoint string
	Operation     string
}

// ProviderResource is one provider-side container carrying this cluster's tag.
type ProviderResource struct {
	AllocationID, Ref string
	Running           bool
	// Phase refines Running with one of the Phase constants. Empty derives PhaseRunning or
	// PhaseTerminal from Running, for providers whose listing has only those two outcomes.
	Phase string
	// Profile identifies the launch profile the resource was created from, when observable.
	Profile string
	// Placement is the observed account, region and subnet or zone, in the same form as
	// ProfiledProvider's placement, when observable.
	Placement string
}

// ChildResource is a provider resource an allocation owns besides its main one, such as a
// disk, a network interface or an address, found by the allocation's tag.
type ChildResource struct {
	Kind, Ref, State string
	// Gone means the provider reports it deleted. Deletable means it is detached and the
	// allocator may delete it now.
	Gone, Deletable bool
}

// ChildInventory reports and cleans an allocation's owned children. With it, a release is
// confirmed only once the main resource is terminal and no child remains (CORE-05d).
type ChildInventory interface {
	// ExpectedChildren lists the child kinds every create makes, recorded with the intent.
	ExpectedChildren() []string
	InspectChildren(ctx context.Context, cluster, allocationID string) ([]ChildResource, error)
	// DeleteChild is idempotent: a child that no longer exists is already deleted.
	DeleteChild(ctx context.Context, child ChildResource) error
}

// Provider observation phases. Only PhaseTerminal means the resource and everything it owns
// are gone; a stopped resource still exists and still owns its children.
const (
	PhasePending  = "pending"
	PhaseRunning  = "running"
	PhaseStopping = "stopping"
	PhaseStopped  = "stopped"
	PhaseTerminal = "terminal"
)

// ObservedPhase is the resource's phase, derived from Running when the provider gave none.
func (r ProviderResource) ObservedPhase() string {
	switch {
	case r.Phase != "":
		return r.Phase
	case r.Running:
		return PhaseRunning
	default:
		return PhaseTerminal
	}
}

// PagedLister lists one page of the cluster's tagged resources. Reconciliation reads every page
// before it concludes anything; a failed page aborts the pass with no ledger change.
type PagedLister interface {
	ListPage(ctx context.Context, cluster, token string) (resources []ProviderResource, next string, err error)
}

// Inspector looks resources up directly instead of through the cluster listing. A nil error
// with found=false (or no resources) is authoritative negative evidence; any doubt is an error.
type Inspector interface {
	InspectRef(ctx context.Context, ref string) (resource ProviderResource, found bool, err error)
	InspectAllocation(ctx context.Context, cluster, allocationID string) ([]ProviderResource, error)
}

// CreateObserver reports whether a recorded create operation has concluded, and whether it
// produced a resource. It exists because some providers' read surface (listing, get-by-name,
// get-by-id) cannot observe a resource while its create operation is still running, so a
// not-found there is not authoritative. A pending create shields the allocation: uncertain,
// never absent, never terminated. Optional: providers whose create is synchronous and visible
// (or whose absence grace exceeds the longest create) need not implement it.
type CreateObserver interface {
	CreateConcluded(ctx context.Context, operation string) (concluded, created bool, err error)
}

// ProfiledProvider reports the launch profile and placement (account, region, zone or subnet)
// every create uses. They are recorded with the intent, and adoption requires a matching profile.
type ProfiledProvider interface {
	LaunchProfile() (profile, placement string)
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
	PreparedWorkerCapabilities() PreparedWorkerCapabilities
	CreatePreparedRevision(context.Context, CreateRequest) (CreateResult, error)
}

// Allocation is one ledger row.
type Allocation struct {
	ID, App, SpecSHA256, Ref, State, Detail string
	Orphan                                  bool
	// CreateFailure is set on a create result when the provider did not return a receipt.
	CreateFailure ProviderCreateFailure
	// RequestSHA256, ProviderToken, ProfileID and Placement are the immutable intent identity.
	RequestSHA256, ProviderToken, ProfileID, Placement string
	// ObservedPhase is the last reconciliation observation; QuarantineReason is set on a
	// quarantined resource's row.
	ObservedPhase, QuarantineReason string
	// Reservation is the canonical JSON of the units held; ExpectedChildren the owned child kinds.
	// CreateIssuedAt/CreateOperation record that a provider create went out and its operation
	// handle: a pending operation shields the row from absence (migration 0073).
	CreateIssuedAt                time.Time
	CreateOperation               string
	Reservation, ExpectedChildren string
	// InnerCleanup is confirmed or unobserved once a prepared allocation's termination is settled.
	InnerCleanup string
}

// allocationIntent is recorded with the intent row before any create call.
type allocationIntent struct {
	request, token, profile, placement, reservation, children string
}

// reservationFor is the canonical JSON of the units one allocation holds against capacity and
// cost: one dedicated resource, the spec's accelerators and their hourly price. An unparsable
// spec reserves the resource alone.
func (a *Allocator) reservationFor(req CreateRequest) (string, reservationUnits, error) {
	units := reservationUnits{Instances: 1}
	if spec, err := appspec.Parse(req.Spec); err == nil {
		units.GPUCount, units.GPUType = spec.GPU.Count, spec.GPU.Type
	}
	price := a.cfg.Pricing
	if price.InstanceMicrosPerHour < 0 || price.GPUMicrosPerHour < 0 {
		return "", reservationUnits{}, errors.New("appdir: allocation prices must be non-negative")
	}
	gpus := int64(units.GPUCount)
	if gpus > 0 && price.GPUMicrosPerHour > (math.MaxInt64-price.InstanceMicrosPerHour)/gpus {
		return "", reservationUnits{}, errors.New("appdir: allocation hourly price overflows")
	}
	units.HourlyCostMicros = price.InstanceMicrosPerHour + gpus*price.GPUMicrosPerHour
	raw, err := json.Marshal(units)
	return string(raw), units, err
}

// intentFor hashes the exact create request (never the agent token) with the provider's
// launch profile and placement. The allocation ID is the provider's idempotency token.
func (a *Allocator) intentFor(req CreateRequest) (allocationIntent, error) {
	var profile, placement, children string
	if p, ok := a.cfg.Provider.(ProfiledProvider); ok {
		profile, placement = p.LaunchProfile()
	}
	if inv, ok := a.cfg.Provider.(ChildInventory); ok {
		kinds := slices.Clone(inv.ExpectedChildren())
		slices.Sort(kinds)
		children = strings.Join(kinds, ",")
	}
	reservation, _, err := a.reservationFor(req)
	if err != nil {
		return allocationIntent{}, err
	}
	specSum := sha256.Sum256(req.Spec)
	canonical, err := json.Marshal(struct {
		AllocationID   string                 `json:"allocation_id"`
		Cluster        string                 `json:"cluster"`
		App            string                 `json:"app"`
		SpecSHA256     string                 `json:"spec_sha256"`
		SpecBytes      string                 `json:"spec_bytes_sha256"`
		Organization   string                 `json:"organization"`
		Revision       string                 `json:"revision"`
		ArtifactSHA256 string                 `json:"artifact_sha256"`
		ResolvedImage  *appspec.ResolvedImage `json:"resolved_image"`
		SecretVersions []string               `json:"secret_versions"`
		Profile        string                 `json:"profile"`
		Placement      string                 `json:"placement"`
		Reservation    string                 `json:"reservation"`
		Children       string                 `json:"expected_children"`
		// Omitted when absent, so allocations without a cache volume keep their hash.
		CacheVolume *CacheVolumeLease `json:"cache_volume,omitempty"`
	}{
		req.AllocationID, req.Cluster, req.App, req.SpecSHA256, hex.EncodeToString(specSum[:]), req.Organization, req.Revision,
		req.ArtifactSHA256, req.ResolvedImage, req.SecretVersions, profile, placement, reservation, children, req.CacheVolume,
	})
	if err != nil {
		return allocationIntent{}, err
	}
	sum := sha256.Sum256(canonical)
	return allocationIntent{
		request: hex.EncodeToString(sum[:]), token: req.AllocationID, profile: profile, placement: placement,
		reservation: reservation, children: children,
	}, nil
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
	// CreateWindow is how long after a create was issued a row may not be judged absent,
	// for providers without a create-operation handle. Zero falls back to AbsentGrace
	// measured from row creation; set it above the provider's longest create when that
	// provider's read surface cannot observe an in-flight resource.
	CreateWindow time.Duration
	Logger       *slog.Logger
	// Pricing is the operator's hourly price for this cluster's resources, recorded in each
	// reservation so organization cost limits can be enforced. Zero records no cost.
	Pricing Pricing
	// CacheVolumesPerOrg bounds each organization's cache volumes when the provider supports
	// them (ADR-065); zero disables cache volumes.
	CacheVolumesPerOrg int
	// CacheVolumeRetention is how long an unused cache volume stays; zero uses the default.
	CacheVolumeRetention time.Duration
	// Fleet lists every cluster of a multi-placement controller, this one included (ADR-106).
	// App and revision limits and demand count across all of them; empty means this cluster.
	Fleet []string
	// Placement is the catalog placement name, recorded on each prepared allocation so the
	// API signs the worker's artifact grants from that placement's store (ADR-112). Empty
	// records nothing (a single-placement controller); requires migration 0068 when set.
	Placement string
	// Driver is the placement's declared CUDA driver fact from the provider catalog (ADR-146);
	// a revision whose recorded image CUDA it cannot run is refused here, before a create.
	Driver PlacementDriver
}

// Pricing is an hourly price in micro-units of the operator's currency.
type Pricing struct {
	InstanceMicrosPerHour int64 `json:"instance_micros_per_hour"`
	GPUMicrosPerHour      int64 `json:"gpu_micros_per_hour"`
}

// Allocator creates, reconciles and releases provider allocations under a fenced lease.
type Allocator struct {
	cfg    AllocatorConfig
	member Member
	supply *provisioning.Monitor
	// suspectChecked bounds direct provider inspections of suspect workers (ADR-093).
	suspectMu      sync.Mutex
	suspectChecked map[string]time.Time
	// starved remembers the app/revision pairs whose no-capacity wait already logged, so a
	// placement that never gets a worker warns once per episode instead of every pass.
	starvedMu sync.Mutex
	starved   map[string]bool
}

// NewAllocator joins as the cluster's controller with a new epoch, fencing any previous one.
func NewAllocator(ctx context.Context, cfg AllocatorConfig) (*Allocator, error) {
	if cfg.Store == nil || cfg.Provider == nil || cfg.Cluster == "" || cfg.ID == "" || cfg.TTL <= 0 {
		return nil, errors.New("appdir allocator: invalid config")
	}
	if cfg.CacheVolumesPerOrg > 0 {
		prepared, ok := cfg.Provider.(PreparedRevisionProvider)
		cache, supported := cfg.Provider.(CacheVolumeProvider)
		if !ok || !prepared.PreparedWorkerCapabilities().CacheVolumes || !supported || cache.CacheVolumeZone() == "" {
			return nil, errors.New("appdir allocator: organization cache volumes require volume support and a known zone")
		}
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
	if bound, ok := cfg.Provider.(interface {
		BindController(context.Context, Member) error
	}); ok {
		if err := bound.BindController(ctx, member); err != nil {
			return nil, err
		}
	}
	return &Allocator{cfg: cfg, member: member}, nil
}

// Member returns the controller incarnation (for lease renewal).
func (a *Allocator) Member() Member { return a.member }

// fleet is the set of clusters whose workers count against app and revision limits.
func (a *Allocator) fleet() []string {
	if len(a.cfg.Fleet) == 0 {
		return []string{a.cfg.Cluster}
	}
	return a.cfg.Fleet
}

// fleetScope names the fleet for advisory locks: placements of one fleet serialize per app.
func (a *Allocator) fleetScope() string {
	if len(a.cfg.Fleet) == 0 {
		return a.cfg.Cluster
	}
	return "fleet:" + strings.Join(a.cfg.Fleet, ",")
}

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
	if profiled, ok := a.cfg.Provider.(GPUProfiled); ok && profiled.ProfileGPU().Count > 0 {
		if a.supply == nil || a.supply.Reason(time.Now()) != "" {
			return Allocation{}, fmt.Errorf("%w: %w", ErrPlacementUnavailable, errProviderSupplyPending)
		}
	}
	revision := limits.revision
	var raw [8]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Allocation{}, err
	}
	alloc := Allocation{ID: a.cfg.Cluster + "-" + hex.EncodeToString(raw[:]), App: rec.App, SpecSHA256: rec.SpecSHA256, State: AllocIntent}
	request := CreateRequest{AllocationID: alloc.ID, Cluster: a.cfg.Cluster, App: rec.App, SpecSHA256: rec.SpecSHA256, Spec: rec.Spec}
	cacheExisting := false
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
			spec, err := appspec.Parse(v.Spec)
			if err != nil {
				return err
			}
			if err := CheckPreparedPlacement(a.cfg.Provider.(PreparedRevisionProvider), spec); err != nil {
				return err
			}
			if err := checkRevisionDriver(ctx, tx, revision, a.cfg.Driver); err != nil {
				return err
			}
			if spec.Artifacts != nil {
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
			}
			if err := validateRevisionSecrets(ctx, tx, rec.TenantID, rec.App, v.SecretVersions); err != nil {
				return err
			}
			// Serialize capacity checks for concurrent callers: the organization's quota across
			// clusters first, then this app's bounds in this cluster (always in that order).
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "org-fleet/"+rec.TenantID); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, a.fleetScope()+"/"+rec.App); err != nil {
				return err
			}
			if err := checkRevisionRole(ctx, tx, rec.TenantID, rec.App, revision, limits.candidate); err != nil {
				return err
			}
			var sameRevision int
			if err := tx.QueryRow(ctx, `
SELECT count(*)::int FROM app_allocations
WHERE cluster = ANY($1) AND app=$2 AND org_revision_id=$3 AND state IN ('intent','running','unknown','terminating')`,
				a.fleet(), rec.App, revision).Scan(&sameRevision); err != nil {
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
WHERE cluster = ANY($1) AND app=$2 AND state IN ('intent','running','unknown','terminating')`, a.fleet(), rec.App).Scan(&open); err != nil {
			return err
		}
		if open >= limits.app {
			return ErrNoCapacity
		}
		if revision != "" {
			_, units, err := a.reservationFor(request)
			if err != nil {
				return err
			}
			if err := checkFleetQuotas(ctx, tx, rec.TenantID, rec.App, units); err != nil {
				return err
			}
			// Under the organization fleet lock taken above.
			request.CacheVolume, cacheExisting, err = a.pickCacheVolume(ctx, tx, rec.TenantID)
			if err != nil {
				return err
			}
		}
		intent, err := a.intentFor(request)
		if err != nil {
			return err
		}
		if revision != "" {
			_, err := tx.Exec(ctx, `
INSERT INTO app_allocations (allocation_id,cluster,app,spec_sha256,state,controller_id,controller_epoch,org_id,org_revision_id,artifact_sha256,
  request_sha256,provider_token,profile_id,placement,reservation,expected_children,created_at)
VALUES ($1,$2,$3,$4,'intent',$5,$6,$7,$8,NULLIF($9,''),$10,$11,$12,$13,$14,$15,clock_timestamp())`, alloc.ID, a.cfg.Cluster, rec.App, alloc.SpecSHA256,
				a.member.ID, a.member.Epoch, rec.TenantID, revision, request.ArtifactSHA256,
				intent.request, intent.token, intent.profile, intent.placement, intent.reservation, intent.children)
			if err != nil {
				return err
			}
			if a.cfg.Placement != "" {
				if _, err := tx.Exec(ctx, `UPDATE app_allocations SET catalog_placement=$2 WHERE allocation_id=$1`, alloc.ID, a.cfg.Placement); err != nil {
					return err
				}
			}
			return a.leaseCacheVolume(ctx, tx, rec.TenantID, alloc.ID, request.CacheVolume, cacheExisting)
		}
		_, err = tx.Exec(ctx, `
INSERT INTO app_allocations (allocation_id, cluster, app, spec_sha256, state, controller_id, controller_epoch,
  request_sha256, provider_token, profile_id, placement, reservation, expected_children)
VALUES ($1,$2,$3,$4,'intent',$5,$6,$7,$8,$9,$10,$11,$12)`, alloc.ID, a.cfg.Cluster, rec.App, rec.SpecSHA256, a.member.ID, a.member.Epoch,
			intent.request, intent.token, intent.profile, intent.placement, intent.reservation, intent.children)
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
	alloc.CreateFailure = ClassifyProviderCreate(createErr)
	switch {
	case createErr == nil:
		alloc.Ref, alloc.State = created.Ref, AllocRunning
		err = a.settleCreated(ctx, alloc.ID, created.Ref, created.Endpoint, created.Operation)
	case errors.Is(createErr, ErrNotCreated):
		alloc.State, alloc.Detail = AllocFailed, alloc.CreateFailure.Error()
		err = a.set(ctx, alloc.ID, []string{AllocIntent}, AllocFailed, "", alloc.Detail)
		if err == nil {
			err = a.endRefusedLease(ctx, alloc.ID)
		}
	default:
		// Never retried: only observing the provider (Reconcile) resolves it. The ambiguous
		// state and the issuance evidence commit together: a crash between them must not
		// lose the operation handle that shields the row from absence.
		alloc.State, alloc.Detail = AllocUnknown, alloc.CreateFailure.Error()
		err = a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
			tag, err := tx.Exec(ctx, `
UPDATE app_allocations
SET state=$3, detail=$4, create_issued_at=COALESCE(create_issued_at, now()), create_operation=$5,
    controller_id=$6, controller_epoch=$7, updated_at=now()
WHERE allocation_id=$1 AND state = ANY($2)`, alloc.ID, []string{AllocIntent}, AllocUnknown, alloc.Detail, created.Operation, a.member.ID, a.member.Epoch)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrStateConflict
			}
			return nil
		})
	}
	if errors.Is(err, ErrStateConflict) {
		err = nil // a concurrent reconcile already settled the row; the ledger is the truth
	}
	return alloc, err
}

// settleCreated records a create success: the provider reference, endpoint and the create
// operation handle (empty when the provider is synchronous and visible). If reconciliation
// already adopted this allocation with a different provider reference, the late resource is
// a duplicate: it is recorded as an orphan and terminated rather than silently forgotten.
func (a *Allocator) settleCreated(ctx context.Context, id, ref, endpoint, operation string) error {
	var state, current string
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT state, COALESCE(provider_ref,'') FROM app_allocations WHERE allocation_id=$1 FOR UPDATE`, id).Scan(&state, &current); err != nil {
			return err
		}
		if (state == AllocIntent || state == AllocUnknown) && current == "" {
			_, err := tx.Exec(ctx, `UPDATE app_allocations SET state='running', provider_ref=$2, endpoint=$5, create_issued_at=COALESCE(create_issued_at, now()), create_operation=$6, controller_id=$3, controller_epoch=$4, updated_at=now() WHERE allocation_id=$1`, id, ref, a.member.ID, a.member.Epoch, endpoint, operation)
			current, state = ref, AllocRunning
			return err
		}
		return nil
	})
	if err != nil || current == ref {
		return err
	}
	return a.quarantine(ctx, id, ref, QuarantineLateDuplicate, "late duplicate create result")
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

// Release reasons recorded on the ledger.
const (
	ReleaseOperator = "operator"
	ReleaseStale    = "stale"
	ReleaseDead     = "dead"
	ReleaseIdle     = "idle"
	ReleaseReplace  = "replace"
	// ReleaseGPUFault marks a worker whose GPU set lost a device to a hardware fault (Plan 38 M4).
	ReleaseGPUFault = "gpu_fault"
	// ReleaseStartFailed marks a worker of a revision whose start-up the crash-loop guard
	// failed (ADR-144).
	ReleaseStartFailed = "start_failed"
)

// Release terminates a running allocation at the operator's request. A failed termination
// stays visible and retried.
func (a *Allocator) Release(ctx context.Context, id string) error {
	return a.release(ctx, id, ReleaseOperator)
}

// release records why and when (first reason wins), then terminates the allocation.
func (a *Allocator) release(ctx context.Context, id, reason string) error {
	var ref string
	if err := a.cfg.Store.pool.QueryRow(ctx, `SELECT COALESCE(provider_ref,'') FROM app_allocations WHERE allocation_id=$1 AND cluster=$2`, id, a.cfg.Cluster).Scan(&ref); err != nil {
		return err
	}
	err := a.cfg.Store.inTx(ctx, a.member, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
UPDATE app_allocations SET state='terminating', detail='release requested: '||$2,
  release_reason=COALESCE(NULLIF(release_reason,''),$2), released_at=COALESCE(released_at,now()),
  controller_id=$3, controller_epoch=$4, updated_at=now()
WHERE allocation_id=$1 AND state IN ('running','terminating')`, id, reason, a.member.ID, a.member.Epoch)
		if err == nil && tag.RowsAffected() != 1 {
			return ErrStateConflict
		}
		return err
	})
	if err != nil {
		return err
	}
	// The container's agent may not act again, even if termination is slow.
	if err := a.cfg.Store.RevokeAgentTokens(ctx, id); err != nil {
		return err
	}
	return a.terminate(ctx, id, ref)
}

// Allocations lists the cluster's ledger rows for one app ("" for all).
func (a *Allocator) Allocations(ctx context.Context, app string) ([]Allocation, error) {
	rows, err := a.cfg.Store.pool.Query(ctx, `
SELECT allocation_id, app, spec_sha256, COALESCE(provider_ref,''), state, detail, orphan,
  request_sha256, provider_token, profile_id, placement, observed_phase, quarantine_reason, reservation, expected_children,
  inner_cleanup, COALESCE(create_issued_at, to_timestamp(0)), create_operation
FROM app_allocations WHERE cluster=$1 AND ($2='' OR app=$2) ORDER BY created_at, allocation_id`, a.cfg.Cluster, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Allocation
	for rows.Next() {
		var x Allocation
		if err := rows.Scan(&x.ID, &x.App, &x.SpecSHA256, &x.Ref, &x.State, &x.Detail, &x.Orphan,
			&x.RequestSHA256, &x.ProviderToken, &x.ProfileID, &x.Placement, &x.ObservedPhase, &x.QuarantineReason,
			&x.Reservation, &x.ExpectedChildren, &x.InnerCleanup, &x.CreateIssuedAt, &x.CreateOperation); err != nil {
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
