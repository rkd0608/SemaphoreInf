package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

// HostPoolConfig selects a qualified physical class. Per-replica defaults are
// explicit operator policy; customer resource requests override all three totals.
type HostPoolConfig struct {
	Pool             string        `json:"pool"`
	Provider         string        `json:"provider"`
	PhysicalProfile  string        `json:"physical_profile"`
	Placement        string        `json:"placement"`
	GPUType          string        `json:"gpu_type"`
	DefaultResources HostResources `json:"default_resources"`
	PortStart        int           `json:"port_start"`
	PortEnd          int           `json:"port_end"`
}

// HostPoolProvider is the virtual allocation provider over separately owned host
// capacity. It never terminates a VM to release a workload. Physical acquisition
// runs independently under its own quota/readiness/retention controller.
type HostPoolProvider struct {
	store      *Store
	cfg        HostPoolConfig
	mu         sync.RWMutex
	controller Member
	acquirer   HostCapacityRequester
	warm       *WarmPlacement // ADR-153 C2 groundwork; nil or inactive means best fit alone
}

// SetHostCapacityRequester is construction-time wiring of a qualified physical
// adapter. Catalog-only warm pools never acquire machines implicitly.
func (p *HostPoolProvider) SetHostCapacityRequester(a HostCapacityRequester) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	profile, placement := p.LaunchProfile()
	if a == nil || p.controller.ID != "" {
		return ErrInvalid
	}
	actual, location := a.HostPoolClass()
	if actual != profile || location != placement {
		return ErrInvalid
	}
	p.acquirer = a
	return nil
}

// SetWarmPlacement is construction-time wiring of the warm-pool placement order (ADR-153).
// It takes effect only with SEMAFORE_WARM_PLACEMENT=1 and a holdings source.
func (p *HostPoolProvider) SetWarmPlacement(w *WarmPlacement) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if w == nil || w.Holdings == nil || p.controller.ID != "" {
		return ErrInvalid
	}
	w.Enabled = w.Enabled && WarmPlacementEnabledFromEnv()
	p.warm = w
	return nil
}

func NewHostPoolProvider(store *Store, cfg HostPoolConfig) (*HostPoolProvider, error) {
	if store == nil {
		return nil, ErrInvalid
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &HostPoolProvider{store: store, cfg: cfg}, nil
}
func (cfg HostPoolConfig) Validate() error {
	if _, err := HostWorkloadResources(appspec.Spec{}, cfg.DefaultResources); err != nil {
		return ErrInvalid
	}
	if !hostID.MatchString(cfg.Pool) || !hostProvider.MatchString(cfg.Provider) || !hostDigestPattern.MatchString(strings.TrimPrefix(cfg.PhysicalProfile, cfg.Provider+":")) || cfg.PhysicalProfile == strings.TrimPrefix(cfg.PhysicalProfile, cfg.Provider+":") || cfg.Placement == "" || len(cfg.Placement) > 1024 || strings.ContainsAny(cfg.Placement+cfg.GPUType, "\x00\r\n\t") || len(cfg.GPUType) > 64 || !cfg.DefaultResources.valid() || cfg.DefaultResources.MemoryBytes < 512<<20 || cfg.DefaultResources.DiskBytes < 1<<30 || cfg.PortStart < 1024 || cfg.PortEnd > 65535 || cfg.PortEnd-cfg.PortStart < 1 {
		return ErrInvalid
	}
	return nil
}

func (p *HostPoolProvider) BindController(ctx context.Context, m Member) error {
	if m.Kind != KindController {
		return ErrInvalid
	}
	profile, _ := p.LaunchProfile()
	rows, err := p.store.pool.Query(ctx, `SELECT h.host_id,h.provider,h.profile,h.placement,NOT EXISTS(SELECT 1 FROM app_host_assignments a JOIN app_allocations x ON x.allocation_id=a.allocation_id WHERE a.host_id=h.host_id AND a.state<>'released' AND x.profile_id<>$4) FROM app_worker_hosts h WHERE h.pool=$1 AND h.controller_id=$2 AND h.controller_epoch<$3 AND h.state<>'retired' ORDER BY h.host_id LIMIT 10001`, p.cfg.Pool, m.ID, m.Epoch, profile)
	if err != nil {
		return err
	}
	type oldHost struct {
		id string
	}
	var hosts []oldHost
	for rows.Next() {
		var h oldHost
		var provider, physical, placement string
		var sameClass bool
		if err := rows.Scan(&h.id, &provider, &physical, &placement, &sameClass); err != nil {
			rows.Close()
			return err
		}
		if provider != p.cfg.Provider || physical != p.cfg.PhysicalProfile || placement != p.cfg.Placement || !sameClass {
			rows.Close()
			return ErrStateConflict
		}
		hosts = append(hosts, h)
		if len(hosts) > 10000 {
			rows.Close()
			return ErrInvalid
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, h := range hosts {
		err := p.store.AdoptHealthyHostOwner(ctx, m, h.id)
		if errors.Is(err, ErrFenced) {
			err = p.store.RecoverHostOwner(ctx, m, h.id)
		}
		if err != nil {
			return err
		}
	}
	p.mu.Lock()
	p.controller = m
	p.mu.Unlock()
	return nil
}
func (p *HostPoolProvider) actor() Member        { p.mu.RLock(); defer p.mu.RUnlock(); return p.controller }
func (p *HostPoolProvider) ProviderName() string { return p.cfg.Provider }
func (p *HostPoolProvider) LaunchProfile() (string, string) {
	return "hostpool:" + hostDigest(p.cfg), p.cfg.Placement + "/pool/" + p.cfg.Pool
}
func (p *HostPoolProvider) PreparedWorkerCapabilities() PreparedWorkerCapabilities {
	return PreparedWorkerCapabilities{VMIsolation: true, PrivateNetwork: true, InstanceIdentity: true, CustomImages: true}
}
func (p *HostPoolProvider) CheckResourceRequest(r appspec.Resources) error {
	if err := r.Validate(); err != nil {
		return err
	}
	_, err := HostWorkloadResources(appspec.Spec{}, HostResources{r.CPUMilli, r.MemoryBytes, r.DiskBytes})
	return err
}
func (p *HostPoolProvider) CheckPreparedPlacement(s appspec.Spec) error {
	budget := p.cfg.DefaultResources
	if s.Resources != nil {
		budget = HostResources{s.Resources.CPUMilli, s.Resources.MemoryBytes, s.Resources.DiskBytes}
	}
	if _, err := HostWorkloadResources(s, budget); err != nil {
		return err
	}
	if s.Protocol == "webrtc" || !s.AllowsProvider(p.cfg.Provider) {
		return ErrPlacementUnavailable
	}
	actual := p.cfg.GPUType
	if s.GPU.Count == 0 {
		actual = ""
	}
	if !s.AllowsGPU(appspec.GPU{Type: actual, Count: s.GPU.Count}) {
		return ErrPlacementUnavailable
	}
	return nil
}
func (p *HostPoolProvider) Create(context.Context, CreateRequest) (CreateResult, error) {
	return CreateResult{}, ProviderInvalidProfile
}
func hostAssignmentRef(a HostAssignment) string {
	return fmt.Sprintf("hostpool/%s/%d/%d", a.Host, a.HostEpoch, a.Epoch)
}

func (p *HostPoolProvider) CreatePreparedRevision(ctx context.Context, req CreateRequest) (CreateResult, error) {
	if req.Organization == "" || req.Revision == "" || req.ResolvedImage == nil || req.CacheVolume != nil {
		return CreateResult{}, ProviderInvalidProfile
	}
	spec, err := appspec.Parse(req.Spec)
	if err != nil || CheckPreparedPlacement(p, spec) != nil || req.ResolvedImage.ValidateFor(spec.Image) != nil {
		return CreateResult{}, ProviderInvalidProfile
	}
	// Resolve a lost provider reply by allocation identity before selecting another host.
	profile, _ := p.LaunchProfile()
	var existing HostAssignment
	err = p.store.pool.QueryRow(ctx, `SELECT a.host_id,a.host_epoch,a.assignment_epoch FROM app_host_assignments a JOIN app_allocations x ON x.allocation_id=a.allocation_id WHERE a.allocation_id=$1 AND x.profile_id=$2`, req.AllocationID, profile).Scan(&existing.Host, &existing.HostEpoch, &existing.Epoch)
	if err == nil {
		return CreateResult{Ref: hostAssignmentRef(existing)}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return CreateResult{}, err
	}
	budget := p.cfg.DefaultResources
	if spec.Resources != nil {
		budget = HostResources{spec.Resources.CPUMilli, spec.Resources.MemoryBytes, spec.Resources.DiskBytes}
	}
	rows, err := p.store.pool.Query(ctx, `SELECT h.host_id,h.host_epoch,(SELECT count(*) FROM app_host_devices d WHERE d.host_id=h.host_id AND d.allocation_id IS NULL AND d.health='healthy') FROM app_worker_hosts h JOIN app_host_enrollment e ON e.host_id=h.host_id AND e.host_epoch=h.host_epoch JOIN app_members m ON m.member_id=h.host_id AND m.epoch=h.agent_epoch WHERE h.pool=$1 AND h.org_id=$2 AND h.profile=$3 AND h.placement=$4 AND h.state='ready' AND e.redeemed_at IS NOT NULL AND m.kind='host' AND m.expires_at>clock_timestamp() ORDER BY h.created_at,h.host_id LIMIT 257`, p.cfg.Pool, req.Organization, p.cfg.PhysicalProfile, p.cfg.Placement)
	if err != nil {
		return CreateResult{}, err
	}
	var hosts []hostCandidate
	for rows.Next() {
		h := hostCandidate{order: len(hosts)}
		if err := rows.Scan(&h.id, &h.epoch, &h.free); err != nil {
			rows.Close()
			return CreateResult{}, err
		}
		hosts = append(hosts, h)
		if len(hosts) > 256 {
			rows.Close()
			return CreateResult{}, ErrInvalid
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return CreateResult{}, err
	}
	// Best fit across hosts; the free counts are a snapshot, and reservation rechecks them under
	// the host lock (Plan 38 M3).
	for _, h := range p.warm.orderHosts(ctx, req, p.cfg.GPUType, hosts, spec.GPU.Count) {
		for attempt := 0; attempt < 8; attempt++ {
			var used []int
			ports, err := p.store.pool.Query(ctx, `SELECT port FROM app_host_ports WHERE host_id=$1`, h.id)
			if err != nil {
				return CreateResult{}, err
			}
			for ports.Next() {
				var port int
				if err := ports.Scan(&port); err != nil {
					ports.Close()
					return CreateResult{}, err
				}
				used = append(used, port)
			}
			err = ports.Err()
			ports.Close()
			if err != nil {
				return CreateResult{}, err
			}
			busy := map[int]bool{}
			for _, port := range used {
				busy[port] = true
			}
			free := []int{}
			for port := p.cfg.PortStart; port <= p.cfg.PortEnd && len(free) < 2; port++ {
				if !busy[port] {
					free = append(free, port)
				}
			}
			if len(free) != 2 {
				break
			}
			a, err := p.store.ReserveHostAssignment(ctx, p.actor(), HostAssignmentRequest{Host: h.id, HostEpoch: h.epoch, Allocation: req.AllocationID, Resources: budget, Port: free[0], AppPort: free[1]})
			if err == nil {
				return CreateResult{Ref: hostAssignmentRef(a)}, nil
			}
			if errors.Is(err, errHostPortTaken) {
				continue // a racing reservation took the port: read the free ports again
			}
			if errors.Is(err, ErrNoCapacity) || errors.Is(err, ErrPlacementUnavailable) {
				break // this host cannot fit the request: try the next one
			}
			return CreateResult{}, err
		}
	}
	if p.acquirer != nil {
		err := p.acquirer.EnsureHostCapacity(ctx, p.actor(), HostCapacityNeed{Organization: req.Organization, GPUs: spec.GPU.Count, Resources: budget})
		if errors.Is(err, ErrFenced) {
			return CreateResult{}, err
		}
	}
	return CreateResult{}, ProviderCapacityUnavailable
}

func (p *HostPoolProvider) List(ctx context.Context, cluster string) ([]ProviderResource, error) {
	if p.acquirer != nil {
		if err := p.acquirer.ReconcileHosts(ctx, p.actor()); err != nil {
			return nil, err
		}
	}
	if err := p.store.QuarantineFailedHosts(ctx, p.actor(), p.cfg.Pool); err != nil {
		return nil, err
	}
	profile, placement := p.LaunchProfile()
	rows, err := p.store.pool.Query(ctx, `SELECT a.allocation_id,h.host_id,h.host_epoch,h.assignment_epoch,h.state FROM app_allocations a JOIN app_host_assignments h ON h.allocation_id=a.allocation_id WHERE a.cluster=$1 AND a.profile_id=$2 ORDER BY a.allocation_id LIMIT 10001`, cluster, profile)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ProviderResource{}
	for rows.Next() {
		var a HostAssignment
		if err := rows.Scan(&a.Allocation, &a.Host, &a.HostEpoch, &a.Epoch, &a.State); err != nil {
			return nil, err
		}
		phase := PhaseRunning
		if a.State == "released" {
			phase = PhaseTerminal
		} else if a.State == "releasing" {
			phase = PhaseStopping
		} else if a.State == "quarantined" {
			phase = PhaseStopped
		}
		out = append(out, ProviderResource{AllocationID: a.Allocation, Ref: hostAssignmentRef(a), Running: phase == PhaseRunning, Phase: phase, Profile: profile, Placement: placement})
		if len(out) > 10000 {
			return nil, ErrInvalid
		}
	}
	return out, rows.Err()
}
func (p *HostPoolProvider) InspectAllocation(ctx context.Context, cluster, id string) ([]ProviderResource, error) {
	all, err := p.List(ctx, cluster)
	if err != nil {
		return nil, err
	}
	out := []ProviderResource{}
	for _, r := range all {
		if r.AllocationID == id {
			out = append(out, r)
		}
	}
	return out, nil
}
func (p *HostPoolProvider) find(ctx context.Context, ref string) (HostAssignment, error) {
	if !strings.HasPrefix(ref, "hostpool/") || len(ref) > 256 {
		return HostAssignment{}, ErrInvalid
	}
	profile, _ := p.LaunchProfile()
	var a HostAssignment
	err := p.store.pool.QueryRow(ctx, `SELECT h.allocation_id,h.host_id,h.host_epoch,h.assignment_epoch,h.state,h.cpu_milli,h.memory_bytes,h.disk_bytes,h.port,h.gpu_uuids,h.container_name,COALESCE(h.app_port,0) FROM app_host_assignments h JOIN app_allocations x ON x.allocation_id=h.allocation_id WHERE x.profile_id=$1 AND ('hostpool/'||h.host_id||'/'||h.host_epoch||'/'||h.assignment_epoch)=$2`, profile, ref).Scan(&a.Allocation, &a.Host, &a.HostEpoch, &a.Epoch, &a.State, &a.Resources.CPUMilli, &a.Resources.MemoryBytes, &a.Resources.DiskBytes, &a.Port, &a.Devices, &a.ContainerName, &a.AppPort)
	return a, err
}
func (p *HostPoolProvider) InspectRef(ctx context.Context, ref string) (ProviderResource, bool, error) {
	a, err := p.find(ctx, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return ProviderResource{}, false, nil
	}
	if err != nil {
		return ProviderResource{}, false, err
	}
	profile, placement := p.LaunchProfile()
	phase := PhaseRunning
	if a.State == "released" {
		phase = PhaseTerminal
	} else if a.State == "releasing" {
		phase = PhaseStopping
	} else if a.State == "quarantined" {
		phase = PhaseStopped
	}
	return ProviderResource{AllocationID: a.Allocation, Ref: ref, Running: phase == PhaseRunning, Phase: phase, Profile: profile, Placement: placement}, true, nil
}
func (p *HostPoolProvider) Terminate(ctx context.Context, ref string) error {
	a, err := p.find(ctx, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if a.State == "released" {
		return nil
	}
	return p.store.RequestHostAssignmentRelease(ctx, p.actor(), a)
}
func (p *HostPoolProvider) ExpectedChildren() []string { return nil }
func (p *HostPoolProvider) InspectChildren(context.Context, string, string) ([]ChildResource, error) {
	return []ChildResource{}, nil
}
func (p *HostPoolProvider) DeleteChild(context.Context, ChildResource) error { return ErrInvalid }
