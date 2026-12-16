package appdir

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/semaphoreinf/platform/pkg/appspec"
)

// HostMachineAdapter owns provider-specific, independent image/project/network/
// shape/quota/stock checks. ValidateLaunch must use fresh qualified facts before
// dispatch. ObserveHost must inspect complete owned inventory and operations;
// an API error/partial list is an error, never authoritative absence. It may
// return an empty list while a create is unresolved; no reservation is released.
// Provider credentials stay in this controller/API adapter, never in a host.
type HostMachineAdapter interface {
	ValidateLaunch(context.Context, HostSpec) error
	CreateHost(context.Context, WorkerHost) (HostMachineReceipt, error)
	ObserveHost(context.Context, WorkerHost) ([]HostMachineResource, error)
}
type HostMachineReceipt struct{ Operation string }
type HostMachineResource struct{ Host, Ref, Profile, Placement string }
type HostCapacityNeed struct {
	Organization string
	GPUs         int
	Resources    HostResources
}
type HostCapacityRequester interface {
	HostPoolClass() (string, string)
	EnsureHostCapacity(context.Context, Member, HostCapacityNeed) error
	ReconcileHosts(context.Context, Member) error
}

// HostIntentBuilder is a pure offline function. It freezes the complete profile
// and host-bound launch config before a create. It must not perform I/O or insert
// credentials into a HostSpec. The provider-assigned ref is bound later.
type HostIntentBuilder func(host, organization string) (HostSpec, error)
type HostAcquirer struct {
	store   *Store
	pool    HostPoolConfig
	limits  HostLimits
	build   HostIntentBuilder
	adapter HostMachineAdapter
	slots   chan struct{}
	mu      sync.Mutex
	cursor  int
}

func NewHostAcquirer(s *Store, pool HostPoolConfig, limits HostLimits, build HostIntentBuilder, adapter HostMachineAdapter) (*HostAcquirer, error) {
	if s == nil || pool.Validate() != nil || !limits.valid() || build == nil || adapter == nil {
		return nil, ErrInvalid
	}
	return &HostAcquirer{store: s, pool: pool, limits: limits, build: build, adapter: adapter, slots: make(chan struct{}, 4)}, nil
}
func (a *HostAcquirer) HostPoolClass() (string, string) {
	return "hostpool:" + hostDigest(a.pool), a.pool.Placement + "/pool/" + a.pool.Pool
}

func (s *Store) ensureHostDemand(ctx context.Context, c Member, pool HostPoolConfig, limits HostLimits, need HostCapacityNeed, build HostIntentBuilder) (WorkerHost, error) {
	var result WorkerHost
	err := s.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "host-pool/"+pool.Pool); err != nil {
			return err
		}
		var caps string
		err := tx.QueryRow(ctx, `SELECT limits_sha256 FROM app_worker_host_pools WHERE pool=$1`, pool.Pool).Scan(&caps)
		if err == nil && caps != hostDigest(limits) {
			return ErrStateConflict
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var id string
		err = tx.QueryRow(ctx, `SELECT host_id FROM app_worker_hosts WHERE pool=$1 AND org_id=$2 AND controller_id=$3 AND state IN ('intent','unknown','booting') ORDER BY created_at,host_id LIMIT 1`, pool.Pool, need.Organization, c.ID).Scan(&id)
		if err == nil {
			var err error
			result, err = lockWorkerHost(ctx, tx, c, id)
			if err == nil && (result.Spec.Provider != pool.Provider || result.Spec.Profile != pool.PhysicalProfile || result.Spec.Placement != pool.Placement || result.Spec.GPUType != pool.GPUType) {
				return ErrStateConflict
			}
			if err == nil && (result.Spec.GPUs < need.GPUs || result.Spec.Resources.CPUMilli < need.Resources.CPUMilli || result.Spec.Resources.MemoryBytes < need.Resources.MemoryBytes || result.Spec.Resources.DiskBytes < need.Resources.DiskBytes) {
				return ErrPlacementUnavailable
			}
			return err
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var ordinal int64
		if err := tx.QueryRow(ctx, `SELECT count(*)+1 FROM app_worker_hosts WHERE pool=$1 AND org_id=$2 AND controller_id=$3`, pool.Pool, need.Organization, c.ID).Scan(&ordinal); err != nil {
			return err
		}
		id = "host-" + hostDigest(struct {
			Pool, Org, Controller string
			Ordinal               int64
		}{pool.Pool, need.Organization, c.ID, ordinal})[:48]
		spec, err := build(id, need.Organization)
		if err != nil {
			return err
		}
		if spec.validate() != nil || spec.ID != id || spec.Organization != need.Organization || spec.Pool != pool.Pool || spec.Provider != pool.Provider || spec.Profile != pool.PhysicalProfile || spec.Placement != pool.Placement || spec.GPUType != pool.GPUType || spec.GPUs < need.GPUs || spec.Resources.CPUMilli < need.Resources.CPUMilli || spec.Resources.MemoryBytes < need.Resources.MemoryBytes || spec.Resources.DiskBytes < need.Resources.DiskBytes || !hostDigestPattern.MatchString(spec.AgentSHA256) || !hostDigestPattern.MatchString(spec.LaunchConfigSHA256) || (spec.GPUs > 0 && !hostDigestPattern.MatchString(spec.RuntimeProfileSHA256)) {
			return ErrPlacementUnavailable
		}
		result, err = createHostIntentTx(ctx, tx, c, spec, limits)
		return err
	})
	return result, err
}

func (a *HostAcquirer) limited(ctx context.Context, fn func(context.Context) error) error {
	call, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	select {
	case a.slots <- struct{}{}:
		defer func() { <-a.slots }()
	case <-call.Done():
		return ErrUnavailable
	}
	return fn(call)
}
func (a *HostAcquirer) EnsureHostCapacity(ctx context.Context, c Member, need HostCapacityNeed) error {
	if !hostID.MatchString(need.Organization) || need.GPUs < 0 || need.GPUs > appspec.MaxGPUsPerReplica || !need.Resources.valid() {
		return ErrInvalid
	}
	h, err := a.store.ensureHostDemand(ctx, c, a.pool, a.limits, need, a.build)
	if err != nil {
		return err
	}
	if h.State != "intent" {
		return a.observe(ctx, c, h)
	}
	if err := a.limited(ctx, func(call context.Context) error { return a.adapter.ValidateLaunch(call, h.Spec) }); err != nil {
		return err
	}
	// The durable issued marker commits before leaving for a provider API. Racing
	// demand sees that uncertainty and reconciles; it cannot dispatch a second VM.
	if err := a.store.MarkHostCreateIssued(ctx, c, h.Spec.ID); err != nil {
		return err
	}
	h.State = "unknown"
	var receipt HostMachineReceipt
	err = a.limited(ctx, func(call context.Context) error {
		var err error
		receipt, err = a.adapter.CreateHost(call, h)
		return err
	})
	if receipt.Operation != "" {
		if recordErr := a.store.recordHostOperation(ctx, c, h.Spec.ID, receipt.Operation); recordErr != nil {
			return recordErr
		}
		h.Operation = receipt.Operation
	}
	if err != nil {
		return err
	}
	return a.observe(ctx, c, h)
}

func (s *Store) recordHostOperation(ctx context.Context, c Member, id, operation string) error {
	if operation == "" || len(operation) > 512 || strings.ContainsAny(operation, "\x00\r\n\t") {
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
		if (h.State != "unknown" && h.State != "booting" && h.State != "ready" && h.State != "draining") || (h.Operation != "" && h.Operation != operation) {
			return ErrStateConflict
		}
		_, err = tx.Exec(ctx, `UPDATE app_worker_hosts SET create_operation=$2,updated_at=now() WHERE host_id=$1`, id, operation)
		return err
	})
}
func (a *HostAcquirer) observe(ctx context.Context, c Member, h WorkerHost) error {
	if h.Spec.Pool != a.pool.Pool || h.Spec.Provider != a.pool.Provider || h.Spec.Profile != a.pool.PhysicalProfile || h.Spec.Placement != a.pool.Placement || h.Spec.GPUType != a.pool.GPUType {
		return ErrStateConflict
	}
	var resources []HostMachineResource
	if err := a.limited(ctx, func(call context.Context) error {
		var err error
		resources, err = a.adapter.ObserveHost(call, h)
		return err
	}); err != nil {
		return err
	}
	if len(resources) == 0 {
		return nil
	} // unknown, not absent or free
	if len(resources) != 1 {
		return fmt.Errorf("multiple physical hosts for one intent: %w", ErrStateConflict)
	}
	r := resources[0]
	if r.Host != h.Spec.ID || r.Ref == "" || r.Profile != h.Spec.Profile || r.Placement != h.Spec.Placement {
		return ErrInvalid
	}
	return a.store.ObserveHostCreated(ctx, c, h.Spec.ID, r.Ref, h.Operation)
}
func (a *HostAcquirer) ReconcileHosts(ctx context.Context, c Member) error {
	// This is a bounded selection of durable work, not an authoritative provider
	// absence scan. Adapter ObserveHost itself must read every relevant API page.
	rows, err := a.store.pool.Query(ctx, `SELECT host_id FROM app_worker_hosts WHERE pool=$1 AND controller_id=$2 AND controller_epoch=$3 AND state IN ('unknown','booting') ORDER BY host_id LIMIT 10001`, a.pool.Pool, c.ID, c.Epoch)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
		if len(ids) > 10000 {
			rows.Close()
			return ErrInvalid
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil || len(ids) == 0 {
		return err
	}
	a.mu.Lock()
	index := a.cursor % len(ids)
	a.cursor++
	a.mu.Unlock()
	var h WorkerHost
	err = a.store.inTx(ctx, c, func(tx pgx.Tx) error {
		if err := hostActor(ctx, tx, c, KindController); err != nil {
			return err
		}
		var err error
		h, err = lockWorkerHost(ctx, tx, c, ids[index])
		return err
	})
	if err != nil {
		return err
	}
	return a.observe(ctx, c, h)
}
