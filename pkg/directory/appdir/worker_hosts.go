package appdir

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/semaphoreinf/platform/pkg/appspec"
)

var hostID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
var hostProvider = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
var hostGPUUUID = regexp.MustCompile(`^GPU-[a-fA-F0-9]{8}(-[a-fA-F0-9]{4}){3}-[a-fA-F0-9]{12}$`)

// HostResources is a hard reservation, not an estimate or a share of host defaults.
type HostResources struct {
	CPUMilli    int64 `json:"cpu_milli"`
	MemoryBytes int64 `json:"memory_bytes"`
	DiskBytes   int64 `json:"disk_bytes"`
}

func (r HostResources) valid() bool {
	return r.CPUMilli > 0 && r.CPUMilli <= 1<<40 && r.MemoryBytes > 0 && r.MemoryBytes <= 1<<60 && r.DiskBytes > 0 && r.DiskBytes <= 1<<60
}

// HostSpec is the immutable whole-machine intent. Each host belongs to one org.
// GPUType is the platform type; the adapter separately verifies vendor shape facts.
type HostSpec struct {
	ID, Pool, Organization, Provider, Profile, Placement string
	GPUType                                              string
	GPUs                                                 int
	Resources                                            HostResources
	HourlyCostMicros                                     int64
	AgentSHA256                                          string `json:",omitempty"`
	RuntimeProfileSHA256                                 string `json:",omitempty"`
	LaunchConfigSHA256                                   string `json:",omitempty"`
}

func (p HostSpec) validate() error {
	if !hostID.MatchString(p.ID) || !hostID.MatchString(p.Pool) || !hostID.MatchString(p.Organization) || !hostProvider.MatchString(p.Provider) || p.Profile == "" || len(p.Profile) > 512 || p.Placement == "" || len(p.Placement) > 1024 || strings.ContainsAny(p.Profile+p.Placement+p.GPUType, "\x00\r\n\t") || strings.TrimSpace(p.GPUType) != p.GPUType || len(p.GPUType) > 64 || (p.GPUs == 0) != (p.GPUType == "") || p.GPUs < 0 || p.GPUs > 16 || !p.Resources.valid() || p.HourlyCostMicros < 0 {
		return ErrInvalid
	}
	return nil
}

// HostLimits are positive operator caps on physical inventory in a pool. They
// account for pending/unknown/draining/quarantined hosts as well as ready hosts.
type HostLimits struct {
	Machines, GPUs   int64
	HourlyCostMicros int64
}

type WorkerHost struct {
	Spec                  HostSpec
	Epoch                 int64
	State, Ref, Operation string
	AgentEpoch            int64
}

func hostDigest(v any) string {
	raw, _ := json.Marshal(v)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// hostActor additionally checks the stored kind: an ID/epoch with a different
// actor kind is never promoted by trusting the caller's Member.Kind field.
func hostActor(ctx context.Context, tx pgx.Tx, m Member, kind string) error {
	if m.Kind != kind {
		return ErrFenced
	}
	var actual string
	err := tx.QueryRow(ctx, `SELECT kind FROM app_members WHERE member_id=$1 AND epoch=$2 AND expires_at>now() FOR KEY SHARE`, m.ID, m.Epoch).Scan(&actual)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrFenced
	}
	if err != nil {
		return err
	}
	if actual != kind {
		return ErrFenced
	}
	return nil
}

func (s *Store) CreateHostIntent(ctx context.Context, controller Member, spec HostSpec, limits HostLimits) (WorkerHost, error) {
	if spec.validate() != nil || !limits.valid() {
		return WorkerHost{}, ErrInvalid
	}
	var result WorkerHost
	err := s.inTx(ctx, controller, func(tx pgx.Tx) error {
		var err error
		result, err = createHostIntentTx(ctx, tx, controller, spec, limits)
		return err
	})
	return result, err
}
func (l HostLimits) valid() bool {
	return l.Machines > 0 && l.Machines <= 10000 && l.GPUs >= 0 && l.HourlyCostMicros >= 0
}
func createHostIntentTx(ctx context.Context, tx pgx.Tx, controller Member, spec HostSpec, limits HostLimits) (WorkerHost, error) {
	var result WorkerHost

	if err := hostActor(ctx, tx, controller, KindController); err != nil {
		return WorkerHost{}, err
	}
	var active bool
	if err := tx.QueryRow(ctx, `SELECT archive_requested_at IS NULL FROM app_organizations WHERE org_id=$1 FOR SHARE`, spec.Organization).Scan(&active); err != nil {
		return WorkerHost{}, err
	}
	if !active {
		return WorkerHost{}, ErrStateConflict
	}
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "host-pool/"+spec.Pool); err != nil {
		return WorkerHost{}, err
	}
	limitJSON, _ := json.Marshal(limits)
	if _, err := tx.Exec(ctx, `INSERT INTO app_worker_host_pools(pool,limits_sha256,limits) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, spec.Pool, hostDigest(limits), limitJSON); err != nil {
		return WorkerHost{}, err
	}
	var configured string
	if err := tx.QueryRow(ctx, `SELECT limits_sha256 FROM app_worker_host_pools WHERE pool=$1`, spec.Pool).Scan(&configured); err != nil {
		return WorkerHost{}, err
	}
	if configured != hostDigest(limits) {
		return WorkerHost{}, ErrStateConflict
	}
	var oldDigest string
	err := tx.QueryRow(ctx, `SELECT intent_sha256 FROM app_worker_hosts WHERE host_id=$1`, spec.ID).Scan(&oldDigest)
	if err == nil {
		if oldDigest != hostDigest(spec) {
			return WorkerHost{}, ErrStateConflict
		}
		var e error
		result, e = lockWorkerHost(ctx, tx, controller, spec.ID)
		return result, e
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return WorkerHost{}, err
	}
	var machines, gpus, cost int64
	if err := tx.QueryRow(ctx, `SELECT count(*),COALESCE(sum(gpu_count),0),COALESCE(sum(hourly_cost_micros),0) FROM app_worker_hosts WHERE pool=$1 AND state<>'retired'`, spec.Pool).Scan(&machines, &gpus, &cost); err != nil {
		return WorkerHost{}, err
	}
	if machines >= limits.Machines || int64(spec.GPUs) > limits.GPUs-gpus || (limits.HourlyCostMicros > 0 && spec.HourlyCostMicros > limits.HourlyCostMicros-cost) {
		return WorkerHost{}, ErrOrgQuota
	}
	raw, _ := json.Marshal(spec)
	_, err = tx.Exec(ctx, `INSERT INTO app_worker_hosts(host_id,pool,org_id,provider,profile,placement,intent_sha256,spec,controller_id,controller_epoch,cpu_milli,memory_bytes,disk_bytes,gpu_count,hourly_cost_micros) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`, spec.ID, spec.Pool, spec.Organization, spec.Provider, spec.Profile, spec.Placement, hostDigest(spec), raw, controller.ID, controller.Epoch, spec.Resources.CPUMilli, spec.Resources.MemoryBytes, spec.Resources.DiskBytes, spec.GPUs, spec.HourlyCostMicros)
	if err == nil {
		result = WorkerHost{Spec: spec, Epoch: 1, State: "intent"}
	}
	return result, err
}

func lockWorkerHost(ctx context.Context, tx pgx.Tx, controller Member, id string) (WorkerHost, error) {
	var h WorkerHost
	var raw []byte
	var owner string
	var intentDigest string
	var epoch int64
	err := tx.QueryRow(ctx, `SELECT spec,host_epoch,state,COALESCE(provider_ref,''),create_operation,COALESCE(agent_epoch,0),controller_id,controller_epoch,intent_sha256 FROM app_worker_hosts WHERE host_id=$1 FOR UPDATE`, id).Scan(&raw, &h.Epoch, &h.State, &h.Ref, &h.Operation, &h.AgentEpoch, &owner, &epoch, &intentDigest)
	if errors.Is(err, pgx.ErrNoRows) {
		return h, ErrNotFound
	}
	if err != nil {
		return h, err
	}
	if owner != controller.ID || epoch != controller.Epoch {
		return h, ErrFenced
	}
	if json.Unmarshal(raw, &h.Spec) != nil || h.Spec.ID != id || h.Spec.validate() != nil || hostDigest(h.Spec) != intentDigest {
		return h, ErrInvalid
	}
	return h, nil
}

// MarkHostCreateIssued commits uncertainty before the provider call. A repeated
// dispatch is refused; timeout or missing inventory cannot clear this intent.
func (s *Store) MarkHostCreateIssued(ctx context.Context, c Member, id string) error {
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		h, err := lockWorkerHost(ctx, tx, c, id)
		if err != nil {
			return err
		}
		if h.State != "intent" {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app_worker_hosts SET state='unknown',create_issued_at=now(),updated_at=now() WHERE host_id=$1`, id)
		return err
	})
}

// ObserveHostCreated is called only after independent, ownership-bound provider
// observation. A provider reference alone never marks a host ready.
func (s *Store) ObserveHostCreated(ctx context.Context, c Member, id, ref, operation string) error {
	if ref == "" || len(ref) > 256 || len(operation) > 512 || strings.ContainsAny(ref+operation, "\x00\r\n") {
		return ErrInvalid
	}
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		h, err := lockWorkerHost(ctx, tx, c, id)
		if err != nil {
			return err
		}
		if h.Ref != "" && h.Ref != ref {
			return ErrStateConflict
		}
		if operation != "" && h.Operation != "" && operation != h.Operation {
			return ErrStateConflict
		}
		if h.State != "unknown" && h.State != "booting" {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app_worker_hosts SET provider_ref=$2,create_operation=CASE WHEN $3='' THEN create_operation ELSE $3 END,state='booting',updated_at=now() WHERE host_id=$1`, id, ref, operation)
		return err
	})
}

// RecordHostInventory is a trusted-controller operation after independent image/
// provider verification and authenticated host preflight. No HTTP endpoint exposes
// it. The launch/enrollment integration must establish that evidence before calling.
func (s *Store) RecordHostInventory(ctx context.Context, c, agent Member, id string, epoch int64, devices []string) error {
	if agent.ID != id || len(devices) > 16 {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, d := range devices {
		key := strings.ToLower(d)
		if !hostGPUUUID.MatchString(d) || seen[key] {
			return ErrInvalid
		}
		seen[key] = true
	}
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		if err := live(ctx, tx, agent); err != nil {
			return err
		}
		if err := hostActor(ctx, tx, agent, KindHost); err != nil {
			return err
		}
		h, err := lockWorkerHost(ctx, tx, c, id)
		if err != nil {
			return err
		}
		if h.Epoch != epoch || h.State != "booting" || h.Ref == "" || len(devices) != h.Spec.GPUs {
			return ErrStateConflict
		}
		var held int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_host_assignments WHERE host_id=$1 AND state<>'released'`, id).Scan(&held); err != nil {
			return err
		}
		if held != 0 {
			return ErrStateConflict
		}
		for _, d := range devices {
			if _, err := tx.Exec(ctx, `INSERT INTO app_host_devices(host_id,gpu_uuid) VALUES($1,$2)`, id, d); err != nil {
				return err
			}
		}
		_, err = tx.Exec(ctx, `UPDATE app_worker_hosts SET state='ready',agent_epoch=$2,updated_at=now() WHERE host_id=$1`, id, agent.Epoch)
		return err
	})
}

type HostAssignmentRequest struct {
	Host, Allocation string
	HostEpoch        int64
	Resources        HostResources
	Port             int
	AppPort          int
}
type HostAssignment struct {
	HostAssignmentRequest
	Epoch         int64
	Devices       []string
	State         string
	ContainerName string
}

func (a HostAssignment) SameReservation(b HostAssignment) bool {
	return a.HostAssignmentRequest == b.HostAssignmentRequest && a.Epoch == b.Epoch && a.ContainerName == b.ContainerName && slices.Equal(a.Devices, b.Devices)
}

// ValidateReservation checks the complete immutable command before the host can
// touch a runtime. State is intentionally outside the reservation identity.
func (a HostAssignment) ValidateReservation() error {
	if !hostID.MatchString(a.Host) || !hostID.MatchString(a.Allocation) || a.HostEpoch < 1 || a.Epoch < 1 || !a.Resources.valid() || a.Resources.MemoryBytes < 1<<20 || a.Resources.DiskBytes < 1<<20 || a.Port < 1024 || a.Port > 65535 || a.AppPort < 1024 || a.AppPort > 65535 || a.AppPort == a.Port || len(a.Devices) > 16 {
		return ErrInvalid
	}
	want := "sema-a-" + hostDigest(struct {
		Request HostAssignmentRequest
		Epoch   int64
	}{a.HostAssignmentRequest, a.Epoch})[:40]
	if a.ContainerName != want {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, id := range a.Devices {
		key := strings.ToLower(id)
		if !hostGPUUUID.MatchString(id) || seen[key] {
			return ErrInvalid
		}
		seen[key] = true
	}
	return nil
}

// ReserveHostAssignment attaches an already quota-reserved, immutable organization
// allocation intent. It does not create app allocations or bypass their admission,
// image, artifact or secret checks. It is not yet wired to a production provider.
func (s *Store) ReserveHostAssignment(ctx context.Context, c Member, request HostAssignmentRequest) (HostAssignment, error) {
	if !hostID.MatchString(request.Host) || !hostID.MatchString(request.Allocation) || request.HostEpoch <= 0 || !request.Resources.valid() || request.Port < 1024 || request.Port > 65535 || request.AppPort < 1024 || request.AppPort > 65535 || request.AppPort == request.Port {
		return HostAssignment{}, ErrInvalid
	}
	var result HostAssignment
	err := s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		var org, app, revision, digest string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(org_id,''),app,COALESCE(org_revision_id,''),spec_sha256 FROM app_allocations WHERE allocation_id=$1`, request.Allocation).Scan(&org, &app, &revision, &digest); err != nil {
			return err
		}
		if org == "" || revision == "" {
			return ErrArtifactUnprepared
		}
		v, err := artifactRevision(ctx, tx, org, app, revision)
		if err != nil {
			return err
		}
		if v.SpecSHA256 != digest {
			return ErrArtifactUnprepared
		}
		spec, err := appspec.Parse(v.Spec)
		if err != nil {
			return err
		}
		if spec.Resources != nil && (request.Resources.CPUMilli != spec.Resources.CPUMilli || request.Resources.MemoryBytes != spec.Resources.MemoryBytes || request.Resources.DiskBytes != spec.Resources.DiskBytes) {
			return ErrPlacementUnavailable
		}
		if err := validateRevisionSecrets(ctx, tx, org, app, v.SecretVersions); err != nil {
			return err
		}
		if spec.Artifacts != nil {
			var prepared bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_org_artifact_preparation WHERE org_id=$1 AND app=$2 AND revision_id=$3 AND spec_sha256=$4 AND artifact_sha256=$5 AND prepared_at IS NOT NULL)`, org, app, revision, digest, v.ArtifactSHA256).Scan(&prepared); err != nil {
				return err
			}
			if !prepared {
				return ErrArtifactUnprepared
			}
		}
		h, err := lockWorkerHost(ctx, tx, c, request.Host)
		if err != nil {
			return err
		}
		if h.Spec.Organization != org || h.Epoch != request.HostEpoch {
			return ErrFenced
		}
		var previous HostAssignment
		var reqDigest string
		err = tx.QueryRow(ctx, `SELECT assignment_epoch,gpu_uuids,state,request_sha256,container_name FROM app_host_assignments WHERE allocation_id=$1`, request.Allocation).Scan(&previous.Epoch, &previous.Devices, &previous.State, &reqDigest, &previous.ContainerName)
		if err == nil {
			if reqDigest != hostDigest(request) || previous.State == "released" {
				return ErrStateConflict
			}
			previous.HostAssignmentRequest = request
			result = previous
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		gpuType := h.Spec.GPUType
		if spec.GPU.Count == 0 {
			gpuType = ""
		}
		if h.State != "ready" || !spec.AllowsProvider(h.Spec.Provider) || !spec.AllowsGPU(appspec.GPU{Type: gpuType, Count: spec.GPU.Count}) {
			return ErrPlacementUnavailable
		}
		if err := live(ctx, tx, Member{ID: h.Spec.ID, Kind: KindHost, Epoch: h.AgentEpoch}); err != nil {
			return err
		}
		var allocState, allocOwner string
		var allocEpoch int64
		var ref *string
		if err := tx.QueryRow(ctx, `SELECT state,controller_id,controller_epoch,provider_ref FROM app_allocations WHERE allocation_id=$1 FOR UPDATE`, request.Allocation).Scan(&allocState, &allocOwner, &allocEpoch, &ref); err != nil {
			return err
		}
		if allocOwner != c.ID || allocEpoch != c.Epoch || allocState != AllocIntent || ref != nil {
			return ErrStateConflict
		}
		var used HostResources
		var ports, assignments int
		if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(cpu_milli),0),COALESCE(sum(memory_bytes),0),COALESCE(sum(disk_bytes),0),count(*) FILTER (WHERE port=$2),count(*) FROM app_host_assignments WHERE host_id=$1 AND state<>'released'`, request.Host, request.Port).Scan(&used.CPUMilli, &used.MemoryBytes, &used.DiskBytes, &ports, &assignments); err != nil {
			return err
		}
		if assignments >= 1024 || ports != 0 || request.Resources.CPUMilli > h.Spec.Resources.CPUMilli-used.CPUMilli || request.Resources.MemoryBytes > h.Spec.Resources.MemoryBytes-used.MemoryBytes || request.Resources.DiskBytes > h.Spec.Resources.DiskBytes-used.DiskBytes {
			return ErrNoCapacity
		}
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM app_host_ports WHERE host_id=$1 AND port=ANY($2)`, request.Host, []int{request.Port, request.AppPort}).Scan(&ports); err != nil {
			return err
		}
		if ports != 0 {
			return ErrNoCapacity
		}
		rows, err := tx.Query(ctx, `SELECT gpu_uuid FROM app_host_devices WHERE host_id=$1 AND allocation_id IS NULL ORDER BY gpu_uuid LIMIT $2`, request.Host, spec.GPU.Count)
		if err != nil {
			return err
		}
		devices := []string{}
		for rows.Next() {
			var d string
			if err := rows.Scan(&d); err != nil {
				rows.Close()
				return err
			}
			devices = append(devices, d)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(devices) != spec.GPU.Count {
			return ErrNoCapacity
		}
		var epoch int64
		if err := tx.QueryRow(ctx, `UPDATE app_worker_hosts SET assignment_sequence=assignment_sequence+1 WHERE host_id=$1 RETURNING assignment_sequence`, request.Host).Scan(&epoch); err != nil {
			return err
		}
		containerName := "sema-a-" + hostDigest(struct {
			Request HostAssignmentRequest
			Epoch   int64
		}{request, epoch})[:40]
		_, err = tx.Exec(ctx, `INSERT INTO app_host_assignments(allocation_id,host_id,host_epoch,assignment_epoch,request_sha256,state,cpu_milli,memory_bytes,disk_bytes,port,gpu_uuids,container_name) VALUES($1,$2,$3,$4,$5,'pending',$6,$7,$8,$9,$10,$11)`, request.Allocation, request.Host, request.HostEpoch, epoch, hostDigest(request), request.Resources.CPUMilli, request.Resources.MemoryBytes, request.Resources.DiskBytes, request.Port, devices, containerName)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_host_assignments SET app_port=$2 WHERE allocation_id=$1`, request.Allocation, request.AppPort); err != nil {
			return err
		}
		for role, port := range map[string]int{"ingress": request.Port, "app": request.AppPort} {
			if _, err := tx.Exec(ctx, `INSERT INTO app_host_ports(host_id,port,allocation_id,role) VALUES($1,$2,$3,$4)`, request.Host, port, request.Allocation, role); err != nil {
				return err
			}
		}
		for _, d := range devices {
			tag, err := tx.Exec(ctx, `UPDATE app_host_devices SET allocation_id=$3 WHERE host_id=$1 AND gpu_uuid=$2 AND allocation_id IS NULL`, request.Host, d, request.Allocation)
			if err != nil {
				return err
			}
			if tag.RowsAffected() != 1 {
				return ErrStateConflict
			}
		}
		result = HostAssignment{HostAssignmentRequest: request, Epoch: epoch, Devices: devices, State: "pending", ContainerName: containerName}
		return nil
	})
	return result, err
}

// RecoverHostOwner fences every old command after a controller incarnation change.
// Inventory and all assignment reservations remain held, quarantined for independent
// reconciliation. A new controller cannot silently adopt another controller's host.
func (s *Store) RecoverHostOwner(ctx context.Context, c Member, id string) error {
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		var owner string
		var epoch int64
		if err := tx.QueryRow(ctx, `SELECT controller_id,controller_epoch FROM app_worker_hosts WHERE host_id=$1 FOR UPDATE`, id).Scan(&owner, &epoch); err != nil {
			return err
		}
		if owner != c.ID || epoch >= c.Epoch {
			return ErrFenced
		}
		if _, err := tx.Exec(ctx, `UPDATE app_worker_hosts SET controller_epoch=$2,host_epoch=host_epoch+1,state='quarantined',updated_at=now() WHERE host_id=$1`, id, c.Epoch); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app_host_assignments SET state='quarantined',updated_at=now() WHERE host_id=$1 AND state<>'released'`, id)
		return err
	})
}

// AdoptHealthyHostOwner preserves the host and assignment epochs across a
// controller restart. Only the same controller ID's newer fenced incarnation may
// adopt, and the authenticated host incarnation must still be healthy/live.
// Lost/uncertain hosts use RecoverHostOwner's quarantine path instead.
func (s *Store) AdoptHealthyHostOwner(ctx context.Context, c Member, id string) error {
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		var owner, state string
		var oldEpoch, agentEpoch int64
		var raw []byte
		var digest string
		if err := tx.QueryRow(ctx, `SELECT controller_id,controller_epoch,COALESCE(agent_epoch,0),state,spec,intent_sha256 FROM app_worker_hosts WHERE host_id=$1 FOR UPDATE`, id).Scan(&owner, &oldEpoch, &agentEpoch, &state, &raw, &digest); err != nil {
			return err
		}
		if owner != c.ID || oldEpoch >= c.Epoch || (state != "ready" && state != "draining") {
			return ErrFenced
		}
		var spec HostSpec
		if json.Unmarshal(raw, &spec) != nil || spec.validate() != nil || spec.ID != id || hostDigest(spec) != digest {
			return ErrInvalid
		}
		if err := live(ctx, tx, Member{ID: id, Kind: KindHost, Epoch: agentEpoch}); err != nil {
			return err
		}
		if err := hostActor(ctx, tx, Member{ID: id, Kind: KindHost, Epoch: agentEpoch}, KindHost); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_allocations SET controller_epoch=$3,updated_at=now() WHERE controller_id=$1 AND controller_epoch=$2 AND allocation_id IN (SELECT allocation_id FROM app_host_assignments WHERE host_id=$4 AND state<>'released')`, c.ID, oldEpoch, c.Epoch, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE app_worker_hosts SET controller_epoch=$2,updated_at=now() WHERE host_id=$1`, id, c.Epoch)
		return err
	})
}

// ReadHostAssignments reconstructs durable reservations after restart. It is an
// internal controller read, never a tenant inventory or an authorization to run.
func (s *Store) ReadHostAssignments(ctx context.Context, c Member, id string) (WorkerHost, []HostAssignment, error) {
	var h WorkerHost
	var out []HostAssignment
	err := s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		var err error
		h, err = lockWorkerHost(ctx, tx, c, id)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT allocation_id,host_epoch,assignment_epoch,cpu_milli,memory_bytes,disk_bytes,port,gpu_uuids,state,container_name,COALESCE(app_port,0) FROM app_host_assignments WHERE host_id=$1 AND state<>'released' ORDER BY assignment_epoch LIMIT 1025`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		out = []HostAssignment{}
		for rows.Next() {
			a := HostAssignment{HostAssignmentRequest: HostAssignmentRequest{Host: id}}
			if err := rows.Scan(&a.Allocation, &a.HostEpoch, &a.Epoch, &a.Resources.CPUMilli, &a.Resources.MemoryBytes, &a.Resources.DiskBytes, &a.Port, &a.Devices, &a.State, &a.ContainerName, &a.AppPort); err != nil {
				return err
			}
			out = append(out, a)
			if len(out) > 1024 {
				return ErrInvalid
			}
		}
		return rows.Err()
	})
	if err != nil {
		return WorkerHost{}, nil, err
	}
	return h, out, nil
}

// DrainHost does not stop sessions, free devices or terminate the provider VM.
func (s *Store) DrainHost(ctx context.Context, c Member, id string) error {
	return s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		h, err := lockWorkerHost(ctx, tx, c, id)
		if err != nil {
			return err
		}
		if !slices.Contains([]string{"ready", "draining"}, h.State) {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app_worker_hosts SET state='draining',updated_at=now() WHERE host_id=$1`, id)
		return err
	})
}
